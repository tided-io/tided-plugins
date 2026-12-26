package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	defaultUserAgent   = "TIDED/0.1 (+https://tided.io/bot)"
	defaultViewportW   = 1440
	defaultViewportH   = 900
	defaultRenderWait  = 5000
	maxRenderWaitMS    = 60000
	defaultMaxBytes    = 8 << 20
	errNoBrowserString = "errored: no browser"
)

type cdpCaptureOptions struct {
	URL          string
	BrowserPath  string
	CDPURL       string
	WaitMS       int
	WaitSelector string
	ViewportW    int
	ViewportH    int
	FullPage     bool
	WantDOM      bool
	WantPNG      bool
	MaxBytes     int
}

type cdpCaptureResult struct {
	FinalURL    string
	HTTPStatus  int
	ContentType string
	HTML        []byte
	PNG         []byte
}

func parseViewport(raw string) (int, int) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return defaultViewportW, defaultViewportH
	}
	sep := ","
	if strings.Contains(s, "x") && !strings.Contains(s, ",") {
		sep = "x"
	}
	parts := strings.Split(s, sep)
	if len(parts) != 2 {
		return defaultViewportW, defaultViewportH
	}
	w, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || w < 320 || h < 240 || w > 4096 || h > 4096 {
		return defaultViewportW, defaultViewportH
	}
	return w, h
}

func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return st.Mode()&0o111 != 0
}

func findBrowser(explicit string) (string, error) {
	cand := strings.TrimSpace(explicit)
	if cand == "" {
		cand = strings.TrimSpace(os.Getenv("TIDED_BROWSER"))
	}
	if cand != "" {
		lower := strings.ToLower(cand)
		if lower == "none" || lower == "disabled" || lower == "off" {
			return "", errors.New(errNoBrowserString)
		}
		if p, err := exec.LookPath(cand); err == nil {
			if abs, aerr := filepath.Abs(p); aerr == nil {
				return abs, nil
			}
			return p, nil
		}
		if isExecutableFile(cand) {
			if abs, aerr := filepath.Abs(cand); aerr == nil {
				return abs, nil
			}
			return cand, nil
		}
		return "", errors.New(errNoBrowserString)
	}

	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
			"google-chrome",
			"chromium",
		}
	case "windows":
		candidates = []string{
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
			"chrome.exe",
			"chromium.exe",
		}
	default:
		candidates = []string{
			"google-chrome",
			"google-chrome-stable",
			"chromium",
			"chromium-browser",
		}
	}
	for _, c := range candidates {
		if p, err := exec.LookPath(c); err == nil {
			return p, nil
		}
		if isExecutableFile(c) {
			return c, nil
		}
	}
	return "", errors.New(errNoBrowserString)
}

var devtoolsWSRE = regexp.MustCompile(`DevTools listening on (ws://127\.0\.0\.1:\d+/\S+)`)

func launchChromeCDP(ctx context.Context, browserPath string) (pageWS string, cleanup func(), err error) {
	bin, err := findBrowser(browserPath)
	if err != nil {
		return "", nil, err
	}
	profileDir, err := os.MkdirTemp("", "tided-cdp-profile-*")
	if err != nil {
		return "", nil, fmt.Errorf("cdp profile dir: %w", err)
	}

	cmd := exec.CommandContext(ctx, bin,
		"--headless=new",
		"--disable-gpu",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-sync",
		"--metrics-recording-only",
		"--mute-audio",
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=0",
		"--user-data-dir="+profileDir,
		"about:blank",
	)
	configureChildProcess(cmd)
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = os.RemoveAll(profileDir)
		return "", nil, fmt.Errorf("cdp stderr pipe: %w", err)
	}
	cmd.Stdout = io.Discard

	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(profileDir)
		return "", nil, fmt.Errorf("start chrome cdp: %w", err)
	}
	doneCleanup := func() {
		killChildProcess(cmd)
		_ = cmd.Wait()
		_ = os.RemoveAll(profileDir)
	}

	wsCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(stderrPipe)
		var lastLines []string
		for sc.Scan() {
			line := sc.Text()
			if m := devtoolsWSRE.FindStringSubmatch(line); len(m) == 2 {
				wsCh <- m[1]
				_, _ = io.Copy(io.Discard, stderrPipe)
				return
			}
			if len(lastLines) < 6 {
				lastLines = append(lastLines, line)
			}
		}
		errCh <- fmt.Errorf("chrome exited before reporting DevTools endpoint: %s", strings.Join(lastLines, " | "))
	}()

	var browserWS string
	select {
	case browserWS = <-wsCh:
	case cerr := <-errCh:
		doneCleanup()
		return "", nil, cerr
	case <-time.After(15 * time.Second):
		doneCleanup()
		return "", nil, errors.New("timed out waiting for Chrome DevTools endpoint")
	case <-ctx.Done():
		doneCleanup()
		return "", nil, ctx.Err()
	}

	bu, err := url.Parse(browserWS)
	if err != nil {
		doneCleanup()
		return "", nil, fmt.Errorf("parse browser ws: %w", err)
	}
	pageWS, err = discoverPageWS(ctx, "http://"+bu.Host)
	if err != nil {
		doneCleanup()
		return "", nil, err
	}
	return pageWS, doneCleanup, nil
}

func discoverPageWS(ctx context.Context, httpBase string) (string, error) {
	httpBase = strings.TrimRight(httpBase, "/")
	hc := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, httpBase+"/json/list", nil)
		resp, err := hc.Do(req)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			var targets []struct {
				Type                 string `json:"type"`
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			if json.Unmarshal(body, &targets) == nil {
				for _, t := range targets {
					if t.Type == "page" && strings.HasPrefix(t.WebSocketDebuggerURL, "ws://") {
						return t.WebSocketDebuggerURL, nil
					}
				}
			}
		}
		// If no page target exists yet, open one.
		newReq, _ := http.NewRequestWithContext(ctx, http.MethodPut, httpBase+"/json/new?about:blank", nil)
		if nresp, nerr := hc.Do(newReq); nerr == nil {
			body, _ := io.ReadAll(io.LimitReader(nresp.Body, 1<<20))
			_ = nresp.Body.Close()
			var created struct {
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			if json.Unmarshal(body, &created) == nil && strings.HasPrefix(created.WebSocketDebuggerURL, "ws://") {
				return created.WebSocketDebuggerURL, nil
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return "", errors.New("no Chrome CDP page target available")
}

type cdpSession struct {
	ws         *wsConn
	nextID     int
	frameID    string
	httpStatus int
	mimeType   string
	respURL    string
	loaded     bool
}

type cdpEnvelope struct {
	ID     int             `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (s *cdpSession) handleEvent(ev cdpEnvelope) {
	switch ev.Method {
	case "Page.loadEventFired":
		s.loaded = true
	case "Network.responseReceived":
		var p struct {
			FrameID  string `json:"frameId"`
			Type     string `json:"type"`
			Response struct {
				URL      string `json:"url"`
				Status   int    `json:"status"`
				MIMEType string `json:"mimeType"`
			} `json:"response"`
		}
		if json.Unmarshal(ev.Params, &p) == nil {
			isDoc := strings.EqualFold(p.Type, "Document") || (s.frameID != "" && p.FrameID == s.frameID && s.httpStatus == 0)
			if isDoc && p.Response.Status > 0 {
				if s.frameID == "" || p.FrameID == "" || p.FrameID == s.frameID {
					s.httpStatus = p.Response.Status
					s.mimeType = p.Response.MIMEType
					s.respURL = p.Response.URL
				}
			}
		}
	}
}

func (s *cdpSession) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	s.nextID++
	id := s.nextID
	req := map[string]any{
		"id":     id,
		"method": method,
	}
	if params != nil {
		req["params"] = params
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if err := s.ws.WriteText(raw); err != nil {
		return nil, fmt.Errorf("cdp write %s: %w", method, err)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(30 * time.Second)
	}
	for {
		msg, err := s.ws.ReadText(deadline)
		if err != nil {
			return nil, fmt.Errorf("cdp read %s: %w", method, err)
		}
		var env cdpEnvelope
		if err := json.Unmarshal(msg, &env); err != nil {
			continue
		}
		if env.ID == 0 {
			s.handleEvent(env)
			continue
		}
		if env.ID != id {
			continue
		}
		if env.Error != nil {
			return nil, fmt.Errorf("cdp %s error %d: %s", method, env.Error.Code, env.Error.Message)
		}
		return env.Result, nil
	}
}

func (s *cdpSession) waitForLoad(ctx context.Context, timeout time.Duration) {
	if s.loaded {
		return
	}
	end := time.Now().Add(timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(end) {
		end = dl
	}
	for !s.loaded && time.Now().Before(end) {
		msg, err := s.ws.ReadText(end)
		if err != nil {
			return
		}
		var env cdpEnvelope
		if json.Unmarshal(msg, &env) == nil && env.ID == 0 {
			s.handleEvent(env)
		}
	}
}

func (s *cdpSession) evalString(ctx context.Context, expr string) (string, error) {
	res, err := s.call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
	})
	if err != nil {
		return "", err
	}
	var out struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", err
	}
	if str, ok := out.Result.Value.(string); ok {
		return str, nil
	}
	return "", nil
}

func (s *cdpSession) evalBool(ctx context.Context, expr string) bool {
	res, err := s.call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
	})
	if err != nil {
		return false
	}
	var out struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}
	if json.Unmarshal(res, &out) == nil {
		if b, ok := out.Result.Value.(bool); ok {
			return b
		}
	}
	return false
}

func runCDPCapture(ctx context.Context, opts cdpCaptureOptions) (cdpCaptureResult, error) {
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = defaultMaxBytes
	}
	if opts.WaitMS < 0 {
		opts.WaitMS = 0
	}
	if opts.WaitMS > maxRenderWaitMS {
		opts.WaitMS = maxRenderWaitMS
	}
	if opts.ViewportW <= 0 || opts.ViewportH <= 0 {
		opts.ViewportW, opts.ViewportH = defaultViewportW, defaultViewportH
	}

	var pageWS string
	var cleanup func()
	var err error
	if cdpURL := strings.TrimSpace(opts.CDPURL); cdpURL != "" {
		if strings.HasPrefix(cdpURL, "ws://") {
			pageWS = cdpURL
		} else if strings.HasPrefix(cdpURL, "http://") {
			pageWS, err = discoverPageWS(ctx, cdpURL)
			if err != nil {
				return cdpCaptureResult{}, err
			}
		} else {
			return cdpCaptureResult{}, fmt.Errorf("invalid TIDED_CDP_URL %q (want ws:// or http://)", cdpURL)
		}
	} else {
		pageWS, cleanup, err = launchChromeCDP(ctx, opts.BrowserPath)
		if err != nil {
			return cdpCaptureResult{}, err
		}
		defer cleanup()
	}

	// Allow room for base64 PNG / DOM over WebSocket.
	maxWSMsg := opts.MaxBytes*2 + (8 << 20)
	if maxWSMsg < 32<<20 {
		maxWSMsg = 32 << 20
	}
	ws, err := dialWS(pageWS, 10*time.Second, maxWSMsg)
	if err != nil {
		return cdpCaptureResult{}, err
	}
	defer ws.Close()

	sess := &cdpSession{ws: ws}
	if _, err := sess.call(ctx, "Page.enable", nil); err != nil {
		return cdpCaptureResult{}, err
	}
	if _, err := sess.call(ctx, "Network.enable", nil); err != nil {
		return cdpCaptureResult{}, err
	}
	_, _ = sess.call(ctx, "Network.setUserAgentOverride", map[string]any{"userAgent": defaultUserAgent})
	_, _ = sess.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             opts.ViewportW,
		"height":            opts.ViewportH,
		"deviceScaleFactor": 1,
		"mobile":            false,
	})

	navRaw, err := sess.call(ctx, "Page.navigate", map[string]any{"url": opts.URL})
	if err != nil {
		return cdpCaptureResult{}, err
	}
	var nav struct {
		FrameID   string `json:"frameId"`
		ErrorText string `json:"errorText"`
	}
	if json.Unmarshal(navRaw, &nav) == nil {
		if nav.ErrorText != "" {
			return cdpCaptureResult{}, fmt.Errorf("navigate %s: %s", opts.URL, nav.ErrorText)
		}
		sess.frameID = nav.FrameID
	}

	sess.waitForLoad(ctx, 20*time.Second)

	// Bounded render settle wait (either wait for CSS selector or fixed settle timer).
	if sel := strings.TrimSpace(opts.WaitSelector); sel != "" {
		waitDur := time.Duration(opts.WaitMS) * time.Millisecond
		if waitDur <= 0 {
			waitDur = time.Duration(defaultRenderWait) * time.Millisecond
		}
		selJSON, _ := json.Marshal(sel)
		expr := fmt.Sprintf("Boolean(document.querySelector(%s))", string(selJSON))
		deadline := time.Now().Add(waitDur)
		for time.Now().Before(deadline) {
			if sess.evalBool(ctx, expr) {
				break
			}
			select {
			case <-ctx.Done():
				return cdpCaptureResult{}, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	} else if opts.WaitMS > 0 {
		select {
		case <-ctx.Done():
			return cdpCaptureResult{}, ctx.Err()
		case <-time.After(time.Duration(opts.WaitMS) * time.Millisecond):
		}
	}

	finalURL := opts.URL
	if href, err := sess.evalString(ctx, "window.location.href"); err == nil && strings.HasPrefix(href, "http") {
		finalURL = href
	} else if sess.respURL != "" {
		finalURL = sess.respURL
	}
	ct := sess.mimeType
	if ct == "" {
		ct = "text/html"
	}

	if sess.httpStatus >= 400 {
		return cdpCaptureResult{}, &httpStatusError{URL: finalURL, Status: sess.httpStatus}
	}

	res := cdpCaptureResult{
		FinalURL:    finalURL,
		HTTPStatus:  sess.httpStatus,
		ContentType: ct,
	}

	if opts.WantDOM {
		htmlStr, err := sess.evalString(ctx, "document.documentElement ? document.documentElement.outerHTML : ''")
		if err != nil {
			return cdpCaptureResult{}, fmt.Errorf("extract rendered DOM: %w", err)
		}
		if len(htmlStr) > opts.MaxBytes {
			return cdpCaptureResult{}, fmt.Errorf("%s: rendered body exceeds bytes_per_fetch limit (%d bytes)", finalURL, opts.MaxBytes)
		}
		res.HTML = []byte(htmlStr)
	}

	if opts.WantPNG {
		shotParams := map[string]any{"format": "png"}
		if opts.FullPage {
			shotParams["captureBeyondViewport"] = true
		}
		shotRaw, err := sess.call(ctx, "Page.captureScreenshot", shotParams)
		if err != nil {
			return cdpCaptureResult{}, fmt.Errorf("cdp screenshot: %w", err)
		}
		var shot struct {
			Data string `json:"data"`
		}
		if err := json.Unmarshal(shotRaw, &shot); err != nil || shot.Data == "" {
			return cdpCaptureResult{}, errors.New("cdp screenshot returned empty image")
		}
		pngBytes, err := base64.StdEncoding.DecodeString(shot.Data)
		if err != nil {
			return cdpCaptureResult{}, fmt.Errorf("decode screenshot png: %w", err)
		}
		if len(pngBytes) > opts.MaxBytes {
			return cdpCaptureResult{}, fmt.Errorf("%s: screenshot exceeds bytes_per_fetch limit (%d bytes)", finalURL, opts.MaxBytes)
		}
		res.PNG = pngBytes
	}

	return res, nil
}

// httpStatusError is a document the server answered with a status of 400 or above. The status
// travels to the keeper as data, so it does not have to read it out of the message.
type httpStatusError struct {
	URL    string
	Status int
}

func (e *httpStatusError) Error() string { return fmt.Sprintf("%s: HTTP %d", e.URL, e.Status) }
