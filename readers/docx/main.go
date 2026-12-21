// Package main implements tided-reader-docx, an isolated, zero-dependency external OOXML
// Word document (.docx) reader speaking the tided.reader/v1 JSON stdin/stdout contract.
//
// It uses only Go stdlib (archive/zip + encoding/xml), extracts headings, paragraphs, and
// tables from word/document.xml in exact document order, extracts docProps/core.xml
// modification time as RFC3339 source_as_of, records section byte spans, enforces zip-bomb
// and byte ceilings, and fails closed on encrypted OLE2 or malformed packages.
package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"
)

const (
	schemaVersion       = "tided.reader/v1"
	maxStdinBytes       = 32 << 20
	defaultMaxBytes     = 1 << 20
	maxEntryDecompBytes = 16 << 20
	maxTotalDecompBytes = 32 << 20
)

type Request struct {
	Schema        string         `json:"schema"`
	Reader        string         `json:"reader"`
	URL           string         `json:"url,omitempty"`
	MIMEType      string         `json:"mime_type,omitempty"`
	ContentBase64 string         `json:"content_base64"`
	MaxBytes      int            `json:"max_bytes,omitempty"`
	MaxPages      int            `json:"max_pages,omitempty"`
	MaxRows       int            `json:"max_rows,omitempty"`
	Options       map[string]any `json:"options,omitempty"`
}

type Section struct {
	ID        string `json:"id"`
	Title     string `json:"title,omitempty"`
	ByteStart int    `json:"byte_start"`
	ByteEnd   int    `json:"byte_end"`
}

type Response struct {
	Schema          string            `json:"schema"`
	Text            string            `json:"text"`
	MIMEType        string            `json:"mime_type"`
	SourceAsOf      string            `json:"source_as_of,omitempty"`
	SourceAsOfBasis string            `json:"source_as_of_basis,omitempty"`
	Truncated       bool              `json:"truncated,omitempty"`
	Sections        []Section         `json:"sections,omitempty"`
	Coverage        map[string]string `json:"coverage,omitempty"`
	Metadata        map[string]any    `json:"metadata,omitempty"`
	Error           string            `json:"error,omitempty"`
}

func main() {
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, maxStdinBytes+1))
	if err != nil {
		writeErr(fmt.Errorf("read stdin: %w", err))
		os.Exit(1)
	}
	if len(raw) > maxStdinBytes {
		writeErr(fmt.Errorf("stdin request exceeds %d bytes", maxStdinBytes))
		os.Exit(1)
	}
	var req Request
	if err := json.Unmarshal(raw, &req); err != nil {
		writeErr(fmt.Errorf("decode request: %w", err))
		os.Exit(1)
	}
	resp := handleRequest(req)
	out, err := json.Marshal(resp)
	if err != nil {
		writeErr(fmt.Errorf("encode response: %w", err))
		os.Exit(1)
	}
	_, _ = os.Stdout.Write(out)
}

func writeErr(err error) {
	b, _ := json.Marshal(Response{Schema: schemaVersion, Error: err.Error()})
	_, _ = os.Stdout.Write(b)
}

func handleRequest(req Request) Response {
	if req.Schema != "" && req.Schema != schemaVersion {
		return Response{Schema: schemaVersion, Error: fmt.Sprintf("unsupported schema %q", req.Schema)}
	}
	payload, err := base64.StdEncoding.DecodeString(req.ContentBase64)
	if err != nil {
		return Response{Schema: schemaVersion, Error: fmt.Sprintf("decode base64 content: %v", err)}
	}
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	resp, err := extractDOCX(payload, maxBytes)
	if err != nil {
		return Response{Schema: schemaVersion, Error: err.Error()}
	}
	return resp
}

func readZipBounded(f *zip.File, used *int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	rem := int64(maxTotalDecompBytes) - *used
	if rem <= 0 {
		return nil, errors.New("docx decompressed size exceeds total budget")
	}
	lim := int64(maxEntryDecompBytes)
	if rem < lim {
		lim = rem
	}
	b, err := io.ReadAll(io.LimitReader(rc, lim+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > lim {
		return nil, fmt.Errorf("docx entry %q exceeds decompressed size ceiling", f.Name)
	}
	*used += int64(len(b))
	return b, nil
}

func extractDOCX(data []byte, maxBytes int) (Response, error) {
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}) {
		return Response{}, errors.New("encrypted or legacy binary Word document is not supported")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return Response{}, fmt.Errorf("invalid docx zip container: %w", err)
	}
	files := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(f.Name, "\\", "/")), "/")
		files[clean] = f
	}
	if _, ok := files["EncryptedPackage"]; ok {
		return Response{}, errors.New("encrypted docx package is not supported")
	}
	docFile, ok := files["word/document.xml"]
	if !ok {
		return Response{}, errors.New("docx package missing word/document.xml")
	}

	var used int64
	sourceAsOf, basis := parseCoreDate(files["docProps/core.xml"], &used)
	docXML, err := readZipBounded(docFile, &used)
	if err != nil {
		return Response{}, err
	}

	text, sections, paraCount, tableCount, truncated, err := parseWordDocument(docXML, maxBytes)
	if err != nil {
		return Response{}, err
	}
	cov := "complete"
	if truncated {
		cov = "partial"
	}
	return Response{
		Schema:          schemaVersion,
		Text:            text,
		MIMEType:        "text/plain",
		SourceAsOf:      sourceAsOf,
		SourceAsOfBasis: basis,
		Truncated:       truncated,
		Sections:        sections,
		Coverage: map[string]string{
			"body": cov,
		},
		Metadata: map[string]any{
			"paragraphs": paraCount,
			"tables":     tableCount,
		},
	}, nil
}

func parseCoreDate(f *zip.File, used *int64) (string, string) {
	if f == nil {
		return "", ""
	}
	b, err := readZipBounded(f, used)
	if err != nil {
		return "", ""
	}
	dec := xml.NewDecoder(bytes.NewReader(b))
	var modStr, createdStr string
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "modified":
			var v string
			if dec.DecodeElement(&v, &se) == nil {
				modStr = strings.TrimSpace(v)
			}
		case "created":
			var v string
			if dec.DecodeElement(&v, &se) == nil {
				createdStr = strings.TrimSpace(v)
			}
		}
	}
	nowLimit := time.Now().UTC().Add(24 * time.Hour)
	for _, cand := range []struct{ raw, basis string }{
		{modStr, "ooxml_core_modified"},
		{createdStr, "ooxml_core_created"},
	} {
		if cand.raw == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339, cand.raw); err == nil && !t.UTC().After(nowLimit) {
			return t.UTC().Format(time.RFC3339), cand.basis
		}
	}
	return "", ""
}

func headingPrefix(style string) string {
	low := strings.ToLower(strings.TrimSpace(style))
	if strings.HasPrefix(low, "heading") && len(low) == 8 {
		n := int(low[7] - '0')
		if n >= 1 && n <= 6 {
			return strings.Repeat("#", n) + " "
		}
	}
	if low == "title" {
		return "# "
	}
	return ""
}

func parseWordDocument(docXML []byte, maxBytes int) (string, []Section, int, int, bool, error) {
	dec := xml.NewDecoder(bytes.NewReader(docXML))
	var out bytes.Buffer
	var sections []Section
	paraCount, tableCount := 0, 0
	truncated := false

	appendLine := func(s string) bool {
		if out.Len()+len(s) > maxBytes {
			truncated = true
			return false
		}
		out.WriteString(s)
		return true
	}

	var inTbl, inRow, inCell, inPara, inText bool
	var curStyle string
	var paraBuf strings.Builder
	var cellBuf strings.Builder
	var rowCells []string

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", nil, 0, 0, false, fmt.Errorf("parse word/document.xml: %w", err)
		}
		switch v := tok.(type) {
		case xml.StartElement:
			switch v.Name.Local {
			case "tbl":
				inTbl = true
				tableCount++
			case "tr":
				if inTbl {
					inRow = true
					rowCells = nil
				}
			case "tc":
				if inRow {
					inCell = true
					cellBuf.Reset()
				}
			case "p":
				inPara = true
				curStyle = ""
				paraBuf.Reset()
			case "pStyle":
				if inPara {
					for _, a := range v.Attr {
						if a.Name.Local == "val" {
							curStyle = a.Value
						}
					}
				}
			case "t":
				if inPara {
					inText = true
				}
			case "tab":
				if inPara {
					paraBuf.WriteByte('\t')
				}
			case "br":
				if inPara {
					paraBuf.WriteByte('\n')
				}
			}
		case xml.EndElement:
			switch v.Name.Local {
			case "t":
				inText = false
			case "p":
				if inPara {
					txt := strings.TrimSpace(paraBuf.String())
					inPara = false
					if txt != "" {
						if inCell {
							if cellBuf.Len() > 0 {
								cellBuf.WriteByte(' ')
							}
							cellBuf.WriteString(strings.ReplaceAll(txt, "\n", " "))
						} else {
							paraCount++
							pref := headingPrefix(curStyle)
							start := out.Len()
							line := pref + txt + "\n\n"
							if !appendLine(line) {
								goto done
							}
							if pref != "" {
								sections = append(sections, Section{
									ID:        fmt.Sprintf("heading-%d", len(sections)+1),
									Title:     txt,
									ByteStart: start,
									ByteEnd:   out.Len(),
								})
							}
						}
					}
				}
			case "tc":
				if inCell {
					rowCells = append(rowCells, strings.TrimSpace(cellBuf.String()))
					inCell = false
				}
			case "tr":
				if inRow {
					if len(rowCells) > 0 {
						if !appendLine("| " + strings.Join(rowCells, " | ") + " |\n") {
							goto done
						}
					}
					inRow = false
				}
			case "tbl":
				if inTbl {
					if !appendLine("\n") {
						goto done
					}
					inTbl = false
				}
			}
		case xml.CharData:
			if inPara && inText {
				paraBuf.Write(v)
			}
		}
	}

done:
	if len(sections) == 0 && out.Len() > 0 {
		sections = append(sections, Section{
			ID:        "body",
			Title:     "Document",
			ByteStart: 0,
			ByteEnd:   out.Len(),
		})
	}
	res := strings.TrimRight(out.String(), "\n")
	if res != "" {
		res += "\n"
	}
	return res, sections, paraCount, tableCount, truncated, nil
}
