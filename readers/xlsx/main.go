// Package main implements tided-reader-xlsx, an isolated, zero-dependency external OOXML
// spreadsheet (.xlsx) reader speaking the tided.reader/v1 JSON stdin/stdout contract.
//
// It uses only Go stdlib (archive/zip + encoding/xml), enforces strict zip-bomb, sheet, row,
// and output-byte ceilings, resolves shared strings and sparse cell columns, extracts
// docProps/core.xml modification time as RFC3339 source_as_of, records per-sheet byte spans
// in sections[], and fails closed on encrypted OLE2 or malformed inputs.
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
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	schemaVersion       = "tided.reader/v1"
	maxStdinBytes       = 32 << 20
	defaultMaxBytes     = 1 << 20
	defaultMaxRows      = 5000
	maxEntryDecompBytes = 16 << 20
	maxTotalDecompBytes = 32 << 20
	maxSheets           = 64
	maxSharedStrings    = 250000
	maxColsPerRow       = 256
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
	maxRows := req.MaxRows
	if maxRows <= 0 {
		maxRows = defaultMaxRows
	}
	resp, err := extractXLSX(payload, maxBytes, maxRows)
	if err != nil {
		return Response{Schema: schemaVersion, Error: err.Error()}
	}
	return resp
}

type zipBudget struct {
	used int64
}

func (zb *zipBudget) readEntry(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	rem := int64(maxTotalDecompBytes) - zb.used
	if rem <= 0 {
		return nil, errors.New("xlsx decompressed size exceeds total budget")
	}
	lim := int64(maxEntryDecompBytes)
	if rem < lim {
		lim = rem
	}
	data, err := io.ReadAll(io.LimitReader(rc, lim+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > lim {
		return nil, fmt.Errorf("xlsx entry %q exceeds decompressed size ceiling", f.Name)
	}
	zb.used += int64(len(data))
	return data, nil
}

type sheetSpec struct {
	name   string
	target string
}

func extractXLSX(data []byte, maxBytes, maxRows int) (Response, error) {
	// Reject OLE2 compound binary files (encrypted .xlsx or legacy .xls) fail-closed.
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}) {
		return Response{}, errors.New("encrypted or legacy binary spreadsheet is not supported")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return Response{}, fmt.Errorf("invalid xlsx zip container: %w", err)
	}
	files := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(f.Name, "\\", "/")), "/")
		files[clean] = f
	}
	if _, ok := files["EncryptedPackage"]; ok {
		return Response{}, errors.New("encrypted xlsx workbook is not supported")
	}

	zb := &zipBudget{}
	sourceAsOf, basis := parseOOXMLCoreDate(files["docProps/core.xml"], zb)

	var shared []string
	if sf, ok := files["xl/sharedStrings.xml"]; ok {
		b, rerr := zb.readEntry(sf)
		if rerr != nil {
			return Response{}, rerr
		}
		shared, err = parseSharedStrings(b)
		if err != nil {
			return Response{}, err
		}
	}

	sheets, err := discoverSheets(files, zb)
	if err != nil {
		return Response{}, err
	}
	if len(sheets) == 0 {
		return Response{}, errors.New("xlsx workbook contains no worksheets")
	}

	var out bytes.Buffer
	var sections []Section
	rowsEmitted := 0
	truncated := false
	sheetLimit := min(len(sheets), maxSheets)
	if len(sheets) > maxSheets {
		truncated = true
	}

	for idx := 0; idx < sheetLimit; idx++ {
		sh := sheets[idx]
		wf, ok := files[sh.target]
		if !ok {
			continue
		}
		rawSheet, rerr := zb.readEntry(wf)
		if rerr != nil {
			return Response{}, rerr
		}
		rows, serr := parseWorksheet(rawSheet, shared, maxRows-rowsEmitted)
		if serr != nil {
			return Response{}, serr
		}
		start := out.Len()
		header := fmt.Sprintf("## Sheet: %s\n", sh.name)
		if out.Len()+len(header) > maxBytes {
			truncated = true
			break
		}
		out.WriteString(header)
		for _, row := range rows {
			if rowsEmitted >= maxRows {
				truncated = true
				break
			}
			line := strings.Join(row, "\t") + "\n"
			if out.Len()+len(line) > maxBytes {
				truncated = true
				break
			}
			out.WriteString(line)
			rowsEmitted++
		}
		if out.Len() < maxBytes {
			out.WriteByte('\n')
		}
		sections = append(sections, Section{
			ID:        fmt.Sprintf("sheet-%d", idx+1),
			Title:     sh.name,
			ByteStart: start,
			ByteEnd:   out.Len(),
		})
		if truncated {
			break
		}
	}

	covStatus := "complete"
	if truncated {
		covStatus = "partial"
	}
	return Response{
		Schema:          schemaVersion,
		Text:            strings.TrimRight(out.String(), "\n") + "\n",
		MIMEType:        "text/plain",
		SourceAsOf:      sourceAsOf,
		SourceAsOfBasis: basis,
		Truncated:       truncated,
		Sections:        sections,
		Coverage: map[string]string{
			"sheets": covStatus,
		},
		Metadata: map[string]any{
			"sheet_count":  len(sheets),
			"rows_emitted": rowsEmitted,
		},
	}, nil
}

func parseOOXMLCoreDate(f *zip.File, zb *zipBudget) (string, string) {
	if f == nil {
		return "", ""
	}
	b, err := zb.readEntry(f)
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

func parseSharedStrings(b []byte) ([]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(b))
	var out []string
	var inSI, inT bool
	var cur strings.Builder
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse sharedStrings.xml: %w", err)
		}
		switch v := tok.(type) {
		case xml.StartElement:
			if v.Name.Local == "si" {
				inSI = true
				cur.Reset()
			} else if inSI && v.Name.Local == "t" {
				inT = true
			}
		case xml.EndElement:
			if v.Name.Local == "t" {
				inT = false
			} else if v.Name.Local == "si" {
				inSI = false
				if len(out) < maxSharedStrings {
					out = append(out, cur.String())
				}
			}
		case xml.CharData:
			if inSI && inT {
				cur.Write(v)
			}
		}
	}
	return out, nil
}

func discoverSheets(files map[string]*zip.File, zb *zipBudget) ([]sheetSpec, error) {
	rels := map[string]string{}
	if rf, ok := files["xl/_rels/workbook.xml.rels"]; ok {
		b, err := zb.readEntry(rf)
		if err != nil {
			return nil, err
		}
		type relItem struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		}
		type relsDoc struct {
			Rels []relItem `xml:"Relationship"`
		}
		var doc relsDoc
		if xml.Unmarshal(b, &doc) == nil {
			for _, r := range doc.Rels {
				t := strings.TrimPrefix(path.Clean("/xl/"+strings.TrimPrefix(r.Target, "/")), "/")
				if strings.HasPrefix(strings.TrimPrefix(r.Target, "/"), "xl/") {
					t = strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(r.Target, "/")), "/")
				}
				rels[r.ID] = t
			}
		}
	}

	var specs []sheetSpec
	if wb, ok := files["xl/workbook.xml"]; ok {
		b, err := zb.readEntry(wb)
		if err != nil {
			return nil, err
		}
		dec := xml.NewDecoder(bytes.NewReader(b))
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			se, ok := tok.(xml.StartElement)
			if !ok || se.Name.Local != "sheet" {
				continue
			}
			var name, rid string
			for _, attr := range se.Attr {
				switch attr.Name.Local {
				case "name":
					name = attr.Value
				case "id":
					rid = attr.Value
				}
			}
			if tgt, ok := rels[rid]; ok && tgt != "" {
				if name == "" {
					name = path.Base(tgt)
				}
				specs = append(specs, sheetSpec{name: name, target: tgt})
			}
		}
	}
	if len(specs) > 0 {
		return specs, nil
	}
	// Fallback: sorted xl/worksheets/sheet*.xml entries.
	var names []string
	for k := range files {
		if strings.HasPrefix(k, "xl/worksheets/") && strings.HasSuffix(k, ".xml") {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	for i, k := range names {
		specs = append(specs, sheetSpec{name: fmt.Sprintf("Sheet%d", i+1), target: k})
	}
	return specs, nil
}

func colIndexFromRef(ref string) int {
	col := 0
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if c >= 'A' && c <= 'Z' {
			col = col*26 + int(c-'A'+1)
		} else if c >= 'a' && c <= 'z' {
			col = col*26 + int(c-'a'+1)
		} else {
			break
		}
	}
	return col - 1
}

func sanitizeCell(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	return strings.TrimSpace(s)
}

func parseWorksheet(b []byte, shared []string, maxRows int) ([][]string, error) {
	if maxRows <= 0 {
		return nil, nil
	}
	dec := xml.NewDecoder(bytes.NewReader(b))
	var rows [][]string
	var curRow map[int]string
	var maxCol int
	var inRow, inCell, inV, inIS, inT bool
	var cellType string
	var cellCol int
	var cellBuf strings.Builder

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse worksheet xml: %w", err)
		}
		switch v := tok.(type) {
		case xml.StartElement:
			switch v.Name.Local {
			case "row":
				inRow = true
				curRow = map[int]string{}
				maxCol = -1
			case "c":
				if inRow {
					inCell = true
					cellType = ""
					cellCol = maxCol + 1
					cellBuf.Reset()
					for _, attr := range v.Attr {
						switch attr.Name.Local {
						case "t":
							cellType = attr.Value
						case "r":
							if idx := colIndexFromRef(attr.Value); idx >= 0 {
								cellCol = idx
							}
						}
					}
				}
			case "v":
				if inCell {
					inV = true
				}
			case "is":
				if inCell {
					inIS = true
				}
			case "t":
				if inIS {
					inT = true
				}
			}
		case xml.EndElement:
			switch v.Name.Local {
			case "v":
				inV = false
			case "t":
				inT = false
			case "is":
				inIS = false
			case "c":
				if inCell {
					val := cellBuf.String()
					switch cellType {
					case "s":
						if idx, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && idx >= 0 && idx < len(shared) {
							val = shared[idx]
						}
					case "b":
						if strings.TrimSpace(val) == "1" {
							val = "TRUE"
						} else {
							val = "FALSE"
						}
					}
					val = sanitizeCell(val)
					if val != "" && cellCol >= 0 && cellCol < maxColsPerRow {
						curRow[cellCol] = val
						if cellCol > maxCol {
							maxCol = cellCol
						}
					}
					inCell = false
				}
			case "row":
				if inRow && maxCol >= 0 {
					line := make([]string, maxCol+1)
					for c, txt := range curRow {
						line[c] = txt
					}
					rows = append(rows, line)
					if len(rows) >= maxRows {
						return rows, nil
					}
				}
				inRow = false
			}
		case xml.CharData:
			if inV || (inIS && inT) {
				cellBuf.Write(v)
			}
		}
	}
	return rows, nil
}
