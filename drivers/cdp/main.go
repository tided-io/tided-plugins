// Command tided-driver-cdp is a zero-dependency pure-Go external fetch-worker driver for TIDED.
// It speaks the Chrome DevTools Protocol over a minimal stdlib WebSocket client to render JS pages
// with real HTTP status detection, bounded render_wait_ms timers, optional CSS selector waiting,
// and viewport or full-page PNG snapshots.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	capturePackageSchema    = "tided.capture-package/v1"
	captureScreenshotSchema = "tided.capture-screenshot/v1"
)

type WorkerRequest struct {
	Source         string         `json:"source"`
	Shape          string         `json:"shape"`
	MaxBytes       int            `json:"max_bytes,omitempty"`
	HostIntervalMS int64          `json:"host_interval_ms,omitempty"`
	MaxConcurrent  int            `json:"max_concurrent,omitempty"`
	MaxPages       int            `json:"max_pages,omitempty"`
	Include        []string       `json:"include,omitempty"`
	Exclude        []string       `json:"exclude,omitempty"`
	Parsers        []string       `json:"parsers,omitempty"`
	Driver         string         `json:"driver,omitempty"`
	RenderWaitMS   int            `json:"render_wait_ms,omitempty"`
	Capture        string         `json:"capture,omitempty"`
	Tools          []string       `json:"tools,omitempty"`
	Render         bool           `json:"render,omitempty"`
	BrowserPath    string         `json:"browser_path,omitempty"`
	Reader         string         `json:"reader,omitempty"`
	ReaderOptions  map[string]any `json:"reader_options,omitempty"`
	KeepRaw        bool           `json:"keep_raw,omitempty"`
	ETag           string         `json:"etag,omitempty"`
	LastModified   string         `json:"last_modified,omitempty"`
}

type WorkerFile struct {
	Path     string `json:"path"`
	Content  []byte `json:"content"`
	MIMEType string `json:"mime_type"`
}

type WorkerResponse struct {
	Files           []WorkerFile `json:"files,omitempty"`
	FinalURL        string       `json:"final_url,omitempty"`
	ContentType     string       `json:"content_type,omitempty"`
	RawBytes        int          `json:"raw_bytes,omitempty"`
	NotModified     bool         `json:"not_modified,omitempty"`
	ETag            string       `json:"etag,omitempty"`
	LastModified    string       `json:"last_modified,omitempty"`
	SourceAsOf      string       `json:"source_as_of,omitempty"`
	SourceAsOfBasis string       `json:"source_as_of_basis,omitempty"`
	ReaderTruncated bool         `json:"reader_truncated,omitempty"`
	// Status is the HTTP status of the document the browser loaded, when it saw one. The keeper
	// reads a status of 400 or above as that failure, and after a failed plain fetch it adopts
	// a browser result only with a 2xx status of its own.
	Status int    `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

type artifactEntry struct {
	Path     string `json:"path"`
	MIMEType string `json:"mime_type"`
	Bytes    int    `json:"bytes"`
	SHA256   string `json:"sha256"`
}

type screenshotManifest struct {
	Schema       string        `json:"schema"`
	Capture      string        `json:"capture"`
	FinalURL     string        `json:"final_url"`
	Viewport     string        `json:"viewport"`
	FullPage     bool          `json:"full_page,omitempty"`
	RenderWaitMS int           `json:"render_wait_ms,omitempty"`
	Driver       string        `json:"driver"`
	Screenshot   artifactEntry `json:"screenshot"`
}

type packageFeatures struct {
	HTTPStatus         int    `json:"http_status"`
	RawBytes           int    `json:"raw_bytes"`
	CoverageStatus     string `json:"coverage_status"`
	ScreenshotCaptured bool   `json:"screenshot_captured"`
}

type packageManifest struct {
	Schema         string          `json:"schema"`
	Capture        string          `json:"capture"`
	FinalURL       string          `json:"final_url"`
	Representation string          `json:"representation"`
	ContentType    string          `json:"content_type"`
	HTTPStatus     int             `json:"http_status"`
	RenderWaitMS   int             `json:"render_wait_ms,omitempty"`
	Driver         string          `json:"driver"`
	Tools          []string        `json:"tools"`
	Artifacts      []artifactEntry `json:"artifacts"`
	Features       packageFeatures `json:"features"`
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func canonicalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func hasTool(tools []string, name string) bool {
	for _, t := range tools {
		if strings.EqualFold(strings.TrimSpace(t), name) {
			return true
		}
	}
	return false
}

var (
	stripBlocksRE = regexp.MustCompile(`(?is)<(script|style|noscript|svg)[^>]*>.*?</(script|style|noscript|svg)>`)
	stripTagsRE   = regexp.MustCompile(`<[^>]+>`)
	multiSpaceRE  = regexp.MustCompile(`[ \t\r\f\v]+`)
	multiNLRE     = regexp.MustCompile(`\n{3,}`)
)

func htmlToText(raw []byte) []byte {
	s := stripBlocksRE.ReplaceAllString(string(raw), "\n")
	s = stripTagsRE.ReplaceAllString(s, "\n")
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	var out []string
	for _, line := range lines {
		line = strings.TrimSpace(multiSpaceRE.ReplaceAllString(line, " "))
		if line != "" {
			out = append(out, line)
		}
	}
	text := strings.Join(out, "\n")
	if text != "" {
		text += "\n"
	}
	return []byte(multiNLRE.ReplaceAllString(text, "\n\n"))
}

func handleRequest(ctx context.Context, req WorkerRequest) WorkerResponse {
	if _, err := validateTargetURL(ctx, req.Source); err != nil {
		return WorkerResponse{Error: err.Error()}
	}
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	waitMS := req.RenderWaitMS
	if waitMS < 0 {
		return WorkerResponse{Error: "render_wait_ms must be non-negative"}
	}
	if waitMS > maxRenderWaitMS {
		waitMS = maxRenderWaitMS
	}

	captureMode := strings.TrimSpace(req.Capture)
	if captureMode == "" {
		captureMode = "snapshot"
	}
	if captureMode != "snapshot" && captureMode != "package" && captureMode != "screenshot" {
		return WorkerResponse{Error: fmt.Sprintf("capture %q: want snapshot, package, or screenshot", captureMode)}
	}

	wantPNG := captureMode == "screenshot" || hasTool(req.Tools, "screenshot")
	wantDOM := captureMode != "screenshot"

	vpW, vpH := parseViewport(os.Getenv("TIDED_VIEWPORT"))
	fullPage := strings.EqualFold(strings.TrimSpace(os.Getenv("TIDED_FULL_PAGE")), "1") ||
		strings.EqualFold(strings.TrimSpace(os.Getenv("TIDED_FULL_PAGE")), "true")

	driverName := strings.TrimSpace(req.Driver)
	if driverName == "" {
		driverName = "cdp"
	}

	capRes, err := runCDPCapture(ctx, cdpCaptureOptions{
		URL:          req.Source,
		BrowserPath:  req.BrowserPath,
		CDPURL:       os.Getenv("TIDED_CDP_URL"),
		WaitMS:       waitMS,
		WaitSelector: os.Getenv("TIDED_WAIT_SELECTOR"),
		ViewportW:    vpW,
		ViewportH:    vpH,
		FullPage:     fullPage,
		WantDOM:      wantDOM,
		WantPNG:      wantPNG,
		MaxBytes:     maxBytes,
	})
	if err != nil {
		var refused *httpStatusError
		if errors.As(err, &refused) {
			return WorkerResponse{Error: err.Error(), Status: refused.Status}
		}
		return WorkerResponse{Error: err.Error()}
	}

	viewportStr := fmt.Sprintf("%d,%d", vpW, vpH)

	if captureMode == "screenshot" {
		manifest := screenshotManifest{
			Schema:       captureScreenshotSchema,
			Capture:      "screenshot",
			FinalURL:     capRes.FinalURL,
			Viewport:     viewportStr,
			FullPage:     fullPage,
			RenderWaitMS: waitMS,
			Driver:       driverName,
			Screenshot: artifactEntry{
				Path:     "screenshot.png",
				MIMEType: "image/png",
				Bytes:    len(capRes.PNG),
				SHA256:   sha256Hex(capRes.PNG),
			},
		}
		idxJSON, err := canonicalJSON(manifest)
		if err != nil {
			return WorkerResponse{Error: err.Error()}
		}
		return WorkerResponse{
			Files: []WorkerFile{
				{Path: "index", Content: idxJSON, MIMEType: "application/json"},
				{Path: "screenshot.png", Content: capRes.PNG, MIMEType: "image/png"},
			},
			FinalURL:    capRes.FinalURL,
			ContentType: "application/json",
			RawBytes:    len(capRes.PNG),
			Status:      capRes.HTTPStatus,
		}
	}

	if captureMode == "package" {
		siblings := []WorkerFile{
			{Path: "raw.html", Content: capRes.HTML, MIMEType: capRes.ContentType},
			{Path: "text.txt", Content: htmlToText(capRes.HTML), MIMEType: "text/plain"},
		}
		if len(capRes.PNG) > 0 {
			siblings = append(siblings, WorkerFile{Path: "screenshot.png", Content: capRes.PNG, MIMEType: "image/png"})
		}
		sort.Slice(siblings, func(i, j int) bool { return siblings[i].Path < siblings[j].Path })
		entries := make([]artifactEntry, 0, len(siblings))
		for _, f := range siblings {
			entries = append(entries, artifactEntry{
				Path:     f.Path,
				MIMEType: f.MIMEType,
				Bytes:    len(f.Content),
				SHA256:   sha256Hex(f.Content),
			})
		}
		tools := req.Tools
		if tools == nil {
			tools = []string{}
		}
		manifest := packageManifest{
			Schema:         capturePackageSchema,
			Capture:        "package",
			FinalURL:       capRes.FinalURL,
			Representation: "rendered_dom",
			ContentType:    capRes.ContentType,
			HTTPStatus:     capRes.HTTPStatus,
			RenderWaitMS:   waitMS,
			Driver:         driverName,
			Tools:          tools,
			Artifacts:      entries,
			Features: packageFeatures{
				HTTPStatus:         capRes.HTTPStatus,
				RawBytes:           len(capRes.HTML),
				CoverageStatus:     "complete",
				ScreenshotCaptured: len(capRes.PNG) > 0,
			},
		}
		idxJSON, err := canonicalJSON(manifest)
		if err != nil {
			return WorkerResponse{Error: err.Error()}
		}
		files := make([]WorkerFile, 0, len(siblings)+1)
		files = append(files, WorkerFile{Path: "index", Content: idxJSON, MIMEType: "application/json"})
		files = append(files, siblings...)
		return WorkerResponse{
			Files:       files,
			FinalURL:    capRes.FinalURL,
			ContentType: "application/json",
			RawBytes:    len(capRes.HTML),
			Status:      capRes.HTTPStatus,
		}
	}

	// Default snapshot capture: shape rendered DOM according to req.Shape.
	var body []byte
	var mime string
	switch strings.TrimSpace(req.Shape) {
	case "raw":
		body = capRes.HTML
		mime = capRes.ContentType
	case "json":
		var v any
		if err := json.Unmarshal(htmlToText(capRes.HTML), &v); err == nil {
			if pretty, perr := canonicalJSON(v); perr == nil {
				body = pretty
				mime = "application/json"
			}
		}
		if body == nil {
			body = capRes.HTML
			mime = capRes.ContentType
		}
	default: // "page" or fallback text
		body = htmlToText(capRes.HTML)
		mime = "text/plain"
	}

	files := []WorkerFile{{Path: "index", Content: body, MIMEType: mime}}
	if len(capRes.PNG) > 0 {
		files = append(files, WorkerFile{Path: "screenshot.png", Content: capRes.PNG, MIMEType: "image/png"})
	}
	return WorkerResponse{
		Files:       files,
		FinalURL:    capRes.FinalURL,
		ContentType: mime,
		RawBytes:    len(capRes.HTML),
		Status:      capRes.HTTPStatus,
	}
}

func main() {
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4<<20))
	if err != nil {
		_ = json.NewEncoder(os.Stdout).Encode(WorkerResponse{Error: "read stdin: " + err.Error()})
		return
	}
	var req WorkerRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		_ = json.NewEncoder(os.Stdout).Encode(WorkerResponse{Error: "invalid WorkerRequest JSON: " + err.Error()})
		return
	}
	timeout := 90*time.Second + time.Duration(min(req.RenderWaitMS, maxRenderWaitMS))*time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	resp := handleRequest(ctx, req)
	_ = json.NewEncoder(os.Stdout).Encode(resp)
}
