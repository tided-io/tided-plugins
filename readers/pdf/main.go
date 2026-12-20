// Package main implements tided-reader-pdf, an isolated, zero-dependency external PDF reader
// speaking the tided.reader/v1 JSON stdin/stdout contract (DR-009).
//
// It parses clean-room ISO 32000-1 PDF 1.x text streams (uncompressed and FlateDecode) with
// bounded decompression against zip bombs, extracts /Info ModDate/CreationDate as RFC3339
// source_as_of, records per-page byte spans in sections[], and fails closed on encrypted or
// malformed inputs.
package main

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	schemaVersion       = "tided.reader/v1"
	maxStdinBytes       = 32 << 20 // 32 MiB encoded JSON ceiling
	defaultMaxBytes     = 1 << 20  // 1 MiB extracted text default ceiling
	defaultMaxPages     = 200
	maxStreamDecompSize = 8 << 20 // 8 MiB per stream zip-bomb ceiling
)

type Request struct {
	Schema        string         `json:"schema"`
	Reader        string         `json:"reader"`
	URL           string         `json:"url,omitempty"`
	MIMEType      string         `json:"mime_type,omitempty"`
	ContentBase64 string         `json:"content_base64"`
	MaxBytes      int            `json:"max_bytes,omitempty"`
	MaxPages      int            `json:"max_pages,omitempty"`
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
	resp, err := HandleRequest(req, time.Now().UTC())
	if err != nil {
		resp.Schema = schemaVersion
		if resp.MIMEType == "" {
			resp.MIMEType = "text/plain"
		}
		resp.Error = err.Error()
		_ = json.NewEncoder(os.Stdout).Encode(resp)
		os.Exit(1)
	}
	if err := json.NewEncoder(os.Stdout).Encode(resp); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func writeErr(err error) {
	_ = json.NewEncoder(os.Stdout).Encode(Response{
		Schema:   schemaVersion,
		MIMEType: "text/plain",
		Error:    err.Error(),
	})
}

// HandleRequest decodes a tided.reader/v1 request and extracts bounded PDF text and metadata.
func HandleRequest(req Request, now time.Time) (Response, error) {
	if req.Schema != "" && req.Schema != schemaVersion {
		return Response{}, fmt.Errorf("unsupported schema %q: want %q", req.Schema, schemaVersion)
	}
	pdfBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(req.ContentBase64))
	if err != nil {
		return Response{}, fmt.Errorf("decode content_base64: %w", err)
	}
	maxPages := req.MaxPages
	if maxPages <= 0 {
		if v, ok := optInt(req.Options, "max_pages"); ok && v > 0 {
			maxPages = v
		} else {
			maxPages = defaultMaxPages
		}
	}
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		if v, ok := optInt(req.Options, "max_bytes"); ok && v > 0 {
			maxBytes = v
		} else {
			maxBytes = defaultMaxBytes
		}
	}
	return ExtractPDF(pdfBytes, maxPages, maxBytes, now)
}

func optInt(opts map[string]any, key string) (int, bool) {
	if opts == nil {
		return 0, false
	}
	v, ok := opts[key]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case json.Number:
		if iv, err := n.Int64(); err == nil {
			return int(iv), true
		}
	}
	return 0, false
}

type pdfObj struct {
	num     int
	dict    string
	stream  []byte
	hasStrm bool
}

var (
	objHeaderRE = regexp.MustCompile(`(?m)(\d+)\s+(\d+)\s+obj\b`)
	refRE       = regexp.MustCompile(`(\d+)\s+\d+\s+R\b`)
	encryptRE   = regexp.MustCompile(`/Encrypt\b`)
	typePageRE  = regexp.MustCompile(`/Type\s*/Page\b`)
	typePagesRE = regexp.MustCompile(`/Type\s*/Pages\b`)
	contentsRE  = regexp.MustCompile(`/Contents\s*(?:(\d+)\s+\d+\s+R|\[([^\]]+)\])`)
	modDateRE   = regexp.MustCompile(`/ModDate\s*(\((?:\\.|[^\\)])*\)|<[0-9A-Fa-f\s]*>)`)
	creDateRE   = regexp.MustCompile(`/CreationDate\s*(\((?:\\.|[^\\)])*\)|<[0-9A-Fa-f\s]*>)`)
	titleRE     = regexp.MustCompile(`/Title\s*(\((?:\\.|[^\\)])*\)|<[0-9A-Fa-f\s]*>)`)
	flateRE     = regexp.MustCompile(`/FlateDecode\b`)
	lengthRE    = regexp.MustCompile(`/Length\s+(\d+)\b`)
	otherFiltRE = regexp.MustCompile(`/Filter\s*/([A-Za-z0-9]+)`)
)

// ExtractPDF parses PDF 1.x text streams and /Info dates cleanly using Go stdlib only.
func ExtractPDF(data []byte, maxPages, maxBytes int, now time.Time) (Response, error) {
	resp := Response{
		Schema:   schemaVersion,
		MIMEType: "text/plain",
		Coverage: map[string]string{
			"text":     "unavailable",
			"metadata": "none",
		},
	}
	hdrIdx := bytes.Index(data, []byte("%PDF-"))
	if hdrIdx < 0 || hdrIdx > 1024 {
		return resp, errors.New("input is not a valid PDF document (missing %PDF- header)")
	}
	if encryptRE.Match(data) {
		resp.Coverage["text"] = "unsupported"
		return resp, errors.New("encrypted PDF is not supported")
	}

	objs := parseObjects(data)
	if len(objs) == 0 {
		return resp, errors.New("malformed PDF: no indirect objects found")
	}

	// Extract /Info metadata (prefer /ModDate, fall back to /CreationDate).
	meta := map[string]any{}
	var sourceAsOf string
	for _, o := range sortedObjs(objs) {
		if m := titleRE.FindStringSubmatch(o.dict); len(m) == 2 {
			if t := strings.TrimSpace(decodePDFString(m[1])); t != "" {
				meta["title"] = t
			}
		}
		if m := modDateRE.FindStringSubmatch(o.dict); len(m) == 2 {
			if ts, ok := parsePDFDate(decodePDFString(m[1]), now); ok {
				sourceAsOf = ts
			}
		}
		if sourceAsOf == "" {
			if m := creDateRE.FindStringSubmatch(o.dict); len(m) == 2 {
				if ts, ok := parsePDFDate(decodePDFString(m[1]), now); ok {
					sourceAsOf = ts
				}
			}
		}
	}
	if sourceAsOf != "" {
		resp.SourceAsOf = sourceAsOf
		resp.SourceAsOfBasis = "reader-meta"
		resp.Coverage["metadata"] = "complete"
	} else {
		resp.SourceAsOfBasis = "none"
	}

	// Discover pages and their content stream references in document order.
	var pageContentRefs [][]int
	for _, o := range sortedObjs(objs) {
		if typePageRE.MatchString(o.dict) && !typePagesRE.MatchString(o.dict) {
			refs := parseContentsRefs(o.dict)
			pageContentRefs = append(pageContentRefs, refs)
		}
	}
	// Fallback: if no /Type /Page dicts were found, scan stream objects in order.
	if len(pageContentRefs) == 0 {
		for _, o := range sortedObjs(objs) {
			if o.hasStrm {
				pageContentRefs = append(pageContentRefs, []int{o.num})
			}
		}
	}

	totalPages := len(pageContentRefs)
	meta["pages_total"] = totalPages
	if totalPages == 0 {
		resp.Coverage["text"] = "empty"
		resp.Metadata = meta
		return resp, nil
	}

	var out bytes.Buffer
	var sections []Section
	pagesExtracted := 0
	truncated := false
	unsupportedStreams := 0

	for i, refs := range pageContentRefs {
		if i >= maxPages {
			truncated = true
			break
		}
		var pageBuf strings.Builder
		for _, rnum := range refs {
			co, ok := objs[rnum]
			if !ok || !co.hasStrm {
				continue
			}
			decoded, err := decodeStream(co)
			if err != nil {
				unsupportedStreams++
				continue
			}
			txt := extractTextOperators(decoded)
			if txt != "" {
				if pageBuf.Len() > 0 {
					pageBuf.WriteByte('\n')
				}
				pageBuf.WriteString(txt)
			}
		}
		pageText := strings.TrimSpace(pageBuf.String())
		block := fmt.Sprintf("## Page %d\n%s\n", i+1, pageText)
		if i > 0 {
			block = "\n" + block
		}
		if maxBytes > 0 && out.Len()+len(block) > maxBytes {
			rem := maxBytes - out.Len()
			if rem > 0 {
				cut := truncateUTF8(block, rem)
				start := out.Len()
				out.WriteString(cut)
				sections = append(sections, Section{
					ID:        fmt.Sprintf("page-%d", i+1),
					Title:     fmt.Sprintf("Page %d", i+1),
					ByteStart: start,
					ByteEnd:   out.Len(),
				})
				pagesExtracted++
			}
			truncated = true
			break
		}
		start := out.Len()
		out.WriteString(block)
		sections = append(sections, Section{
			ID:        fmt.Sprintf("page-%d", i+1),
			Title:     fmt.Sprintf("Page %d", i+1),
			ByteStart: start,
			ByteEnd:   out.Len(),
		})
		pagesExtracted++
	}

	meta["pages_extracted"] = pagesExtracted
	if unsupportedStreams > 0 {
		meta["unsupported_streams"] = unsupportedStreams
	}
	resp.Text = out.String()
	resp.Truncated = truncated
	resp.Sections = sections
	resp.Metadata = meta

	switch {
	case strings.TrimSpace(resp.Text) == "":
		resp.Coverage["text"] = "empty"
	case truncated || unsupportedStreams > 0:
		resp.Coverage["text"] = "partial"
	default:
		resp.Coverage["text"] = "complete"
	}
	return resp, nil
}

func parseObjects(data []byte) map[int]pdfObj {
	locs := objHeaderRE.FindAllSubmatchIndex(data, -1)
	objs := make(map[int]pdfObj, len(locs))
	for i, loc := range locs {
		num, err := strconv.Atoi(string(data[loc[2]:loc[3]]))
		if err != nil {
			continue
		}
		bodyStart := loc[1]
		searchEnd := len(data)
		if i+1 < len(locs) {
			searchEnd = locs[i+1][0]
		}
		endIdx := bytes.Index(data[bodyStart:searchEnd], []byte("endobj"))
		if endIdx < 0 {
			endIdx = searchEnd - bodyStart
		}
		body := data[bodyStart : bodyStart+endIdx]
		o := pdfObj{num: num}

		// Split dictionary and optional stream payload.
		sIdx := bytes.Index(body, []byte("stream"))
		if sIdx >= 0 {
			o.dict = string(body[:sIdx])
			stStart := sIdx + len("stream")
			if stStart < len(body) && body[stStart] == '\r' {
				stStart++
			}
			if stStart < len(body) && body[stStart] == '\n' {
				stStart++
			}
			eIdx := bytes.LastIndex(body[stStart:], []byte("endstream"))
			if eIdx >= 0 {
				raw := body[stStart : stStart+eIdx]
				if lm := lengthRE.FindStringSubmatch(o.dict); len(lm) == 2 {
					if wantLen, err := strconv.Atoi(lm[1]); err == nil && wantLen >= 0 && wantLen <= len(raw) {
						raw = raw[:wantLen]
					}
				} else {
					if bytes.HasSuffix(raw, []byte("\r\n")) {
						raw = raw[:len(raw)-2]
					} else if bytes.HasSuffix(raw, []byte("\n")) || bytes.HasSuffix(raw, []byte("\r")) {
						raw = raw[:len(raw)-1]
					}
				}
				o.stream = raw
				o.hasStrm = true
			}
		} else {
			o.dict = string(body)
		}
		objs[num] = o
	}
	return objs
}

func sortedObjs(objs map[int]pdfObj) []pdfObj {
	keys := make([]int, 0, len(objs))
	for k := range objs {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	out := make([]pdfObj, 0, len(keys))
	for _, k := range keys {
		out = append(out, objs[k])
	}
	return out
}

func parseContentsRefs(dict string) []int {
	m := contentsRE.FindStringSubmatch(dict)
	if len(m) == 0 {
		return nil
	}
	if m[1] != "" {
		if n, err := strconv.Atoi(m[1]); err == nil {
			return []int{n}
		}
	}
	if m[2] != "" {
		var refs []int
		for _, rm := range refRE.FindAllStringSubmatch(m[2], -1) {
			if n, err := strconv.Atoi(rm[1]); err == nil {
				refs = append(refs, n)
			}
		}
		return refs
	}
	return nil
}

func decodeStream(o pdfObj) ([]byte, error) {
	if flateRE.MatchString(o.dict) {
		zr, err := zlib.NewReader(bytes.NewReader(o.stream))
		if err != nil {
			return nil, fmt.Errorf("zlib open: %w", err)
		}
		defer zr.Close()
		b, err := io.ReadAll(io.LimitReader(zr, maxStreamDecompSize+1))
		if err != nil {
			return nil, fmt.Errorf("zlib read: %w", err)
		}
		if len(b) > maxStreamDecompSize {
			return nil, fmt.Errorf("stream exceeds %d byte decompression ceiling", maxStreamDecompSize)
		}
		return b, nil
	}
	if fm := otherFiltRE.FindStringSubmatch(o.dict); len(fm) == 2 {
		return nil, fmt.Errorf("unsupported stream filter /%s", fm[1])
	}
	return o.stream, nil
}

// extractTextOperators scans PDF content stream bytes for BT..ET text blocks and extracts
// literal/hex text operands from Tj, TJ, ', and " operators.
func extractTextOperators(stream []byte) string {
	var out strings.Builder
	tokens := tokenizeContentStream(stream)
	inText := false
	var operandStack []string
	var arrayBuf []string
	inArray := false

	appendText := func(s string) {
		if s == "" {
			return
		}
		out.WriteString(s)
	}
	ensureNewline := func() {
		if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
			out.WriteByte('\n')
		}
	}

	for _, tok := range tokens {
		switch tok {
		case "BT":
			inText = true
			operandStack = operandStack[:0]
			inArray = false
			arrayBuf = arrayBuf[:0]
		case "ET":
			if inText {
				ensureNewline()
			}
			inText = false
			operandStack = operandStack[:0]
			inArray = false
			arrayBuf = arrayBuf[:0]
		case "[":
			if inText {
				inArray = true
				arrayBuf = arrayBuf[:0]
			}
		case "]":
			if inText && inArray {
				inArray = false
			}
		case "Tj":
			if inText && len(operandStack) > 0 {
				appendText(decodePDFString(operandStack[len(operandStack)-1]))
				operandStack = operandStack[:0]
			}
		case "TJ":
			if inText {
				for _, item := range arrayBuf {
					if strings.HasPrefix(item, "(") || strings.HasPrefix(item, "<") {
						appendText(decodePDFString(item))
					} else if num, err := strconv.ParseFloat(item, 64); err == nil && num < -120 {
						appendText(" ")
					}
				}
				arrayBuf = arrayBuf[:0]
				operandStack = operandStack[:0]
			}
		case "'", `"`:
			if inText && len(operandStack) > 0 {
				ensureNewline()
				appendText(decodePDFString(operandStack[len(operandStack)-1]))
				operandStack = operandStack[:0]
			}
		case "T*":
			if inText {
				ensureNewline()
				operandStack = operandStack[:0]
			}
		case "Td", "TD":
			if inText && len(operandStack) >= 2 {
				if ty, err := strconv.ParseFloat(operandStack[len(operandStack)-1], 64); err == nil && ty != 0 {
					ensureNewline()
				}
			}
			operandStack = operandStack[:0]
		case "Tm":
			if inText {
				ensureNewline()
			}
			operandStack = operandStack[:0]
		default:
			if !inText {
				continue
			}
			if inArray {
				arrayBuf = append(arrayBuf, tok)
			} else {
				operandStack = append(operandStack, tok)
				if len(operandStack) > 16 {
					operandStack = operandStack[len(operandStack)-16:]
				}
			}
		}
	}
	return strings.TrimSpace(out.String())
}

func tokenizeContentStream(b []byte) []string {
	var toks []string
	n := len(b)
	for i := 0; i < n; {
		c := b[i]
		if isSpace(c) {
			i++
			continue
		}
		if c == '%' {
			for i < n && b[i] != '\n' && b[i] != '\r' {
				i++
			}
			continue
		}
		if c == '(' {
			start := i
			depth := 1
			i++
			for i < n && depth > 0 {
				if b[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if b[i] == '(' {
					depth++
				} else if b[i] == ')' {
					depth--
				}
				i++
			}
			toks = append(toks, string(b[start:i]))
			continue
		}
		if c == '<' && i+1 < n && b[i+1] != '<' {
			start := i
			i++
			for i < n && b[i] != '>' {
				i++
			}
			if i < n {
				i++
			}
			toks = append(toks, string(b[start:i]))
			continue
		}
		if c == '[' || c == ']' {
			toks = append(toks, string(c))
			i++
			continue
		}
		start := i
		for i < n && !isSpace(b[i]) && b[i] != '(' && b[i] != ')' && b[i] != '<' && b[i] != '>' && b[i] != '[' && b[i] != ']' && b[i] != '%' {
			i++
		}
		if i > start {
			toks = append(toks, string(b[start:i]))
		} else {
			i++
		}
	}
	return toks
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == 0
}

func decodePDFString(tok string) string {
	if len(tok) >= 2 && tok[0] == '(' && tok[len(tok)-1] == ')' {
		inner := tok[1 : len(tok)-1]
		var buf bytes.Buffer
		for i := 0; i < len(inner); i++ {
			if inner[i] != '\\' || i+1 >= len(inner) {
				buf.WriteByte(inner[i])
				continue
			}
			i++
			switch inner[i] {
			case 'n':
				buf.WriteByte('\n')
			case 'r':
				buf.WriteByte('\r')
			case 't':
				buf.WriteByte('\t')
			case 'b':
				buf.WriteByte('\b')
			case 'f':
				buf.WriteByte('\f')
			case '(', ')', '\\':
				buf.WriteByte(inner[i])
			case '\r':
				if i+1 < len(inner) && inner[i+1] == '\n' {
					i++
				}
			case '\n':
				// line continuation
			default:
				if inner[i] >= '0' && inner[i] <= '7' {
					end := i + 1
					for end < len(inner) && end < i+3 && inner[end] >= '0' && inner[end] <= '7' {
						end++
					}
					if v, err := strconv.ParseInt(inner[i:end], 8, 32); err == nil {
						buf.WriteByte(byte(v))
					}
					i = end - 1
				} else {
					buf.WriteByte(inner[i])
				}
			}
		}
		return bytesToUTF8(buf.Bytes())
	}
	if len(tok) >= 2 && tok[0] == '<' && tok[len(tok)-1] == '>' {
		clean := strings.Map(func(r rune) rune {
			if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
				return r
			}
			return -1
		}, tok[1:len(tok)-1])
		if len(clean)%2 == 1 {
			clean += "0"
		}
		raw, err := hex.DecodeString(clean)
		if err != nil {
			return ""
		}
		return bytesToUTF8(raw)
	}
	return tok
}

func bytesToUTF8(raw []byte) string {
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		u16 := make([]uint16, 0, (len(raw)-2)/2)
		for i := 2; i+1 < len(raw); i += 2 {
			u16 = append(u16, uint16(raw[i])<<8|uint16(raw[i+1]))
		}
		return string(utf16.Decode(u16))
	}
	if utf8.Valid(raw) {
		return string(raw)
	}
	// Interpret PDFDocEncoding / Latin-1 fallback cleanly.
	var sb strings.Builder
	for _, b := range raw {
		sb.WriteRune(rune(b))
	}
	return sb.String()
}

var pdfDateRE = regexp.MustCompile(`^(?:D:)?(\d{4})(\d{2})?(\d{2})?(\d{2})?(\d{2})?(\d{2})?(Z|[+-]\d{2}'?\d{2}'?)?$`)

// parsePDFDate parses ISO 32000-1 §7.9.4 date strings (D:YYYYMMDDHHmmSSOHH'mm') into RFC3339 UTC.
// Rejects malformed or future dates (> now + 5m).
func parsePDFDate(s string, now time.Time) (string, bool) {
	s = strings.TrimSpace(s)
	m := pdfDateRE.FindStringSubmatch(s)
	if len(m) == 0 {
		return "", false
	}
	year, _ := strconv.Atoi(m[1])
	month := atoiDefault(m[2], 1)
	day := atoiDefault(m[3], 1)
	hour := atoiDefault(m[4], 0)
	min := atoiDefault(m[5], 0)
	sec := atoiDefault(m[6], 0)
	loc := time.UTC
	if tz := m[7]; tz != "" && tz != "Z" {
		sign := 1
		if tz[0] == '-' {
			sign = -1
		}
		digits := strings.ReplaceAll(tz[1:], "'", "")
		if len(digits) == 4 {
			tzh, _ := strconv.Atoi(digits[:2])
			tzm, _ := strconv.Atoi(digits[2:])
			loc = time.FixedZone("", sign*(tzh*3600+tzm*60))
		}
	}
	t := time.Date(year, time.Month(month), day, hour, min, sec, 0, loc).UTC()
	if t.Year() != year || int(t.Month()) != month || t.Day() != day {
		return "", false
	}
	if !now.IsZero() && t.After(now.Add(5*time.Minute)) {
		return "", false
	}
	return t.Format(time.RFC3339), true
}

func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.ValidString(s[:maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}
