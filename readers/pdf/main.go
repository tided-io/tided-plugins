// Package main implements tided-reader-pdf, an isolated, zero-dependency external PDF reader
// speaking the tided.reader/v1 JSON stdin/stdout contract.
//
// It parses clean-room ISO 32000-1 PDF 1.x text streams (uncompressed, FlateDecode,
// ASCII85Decode, ASCIIHexDecode, and ordered filter pipelines) with bounded decompression
// against zip bombs, resolves per-page font /ToUnicode CMaps (beginbfchar and beginbfrange),
// extracts /Info ModDate/CreationDate as RFC3339 source_as_of, records per-page byte spans in
// sections[], and fails closed on encrypted or malformed inputs.
package main

import (
	"bytes"
	"compress/zlib"
	"encoding/ascii85"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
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
	maxCMapRangeSpan    = 65536   // ceiling on a single bfrange expansion
	maxTotalCMapBytes   = 4 << 20 // 4 MiB total decoded CMap budget per PDF
	maxTotalCMapEntries = 65536   // max total CMap entries across all fonts per PDF
	maxFonts            = 256     // max font /ToUnicode streams decoded per PDF
	maxPageContentRefs  = 256     // max /Contents stream references per page
	maxFilters          = 8       // max stacked /Filter entries per stream
	maxObjStms          = 256     // max PDF 1.5+ /ObjStm streams expanded per PDF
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
	num      int
	dict     string
	stream   []byte
	hasStrm  bool
	lenRef   int // indirect /Length N 0 R object number when present
	hasLenIn bool
}

var (
	objHeaderRE    = regexp.MustCompile(`(?m)(\d+)\s+(\d+)\s+obj\b`)
	refRE          = regexp.MustCompile(`(\d+)\s+\d+\s+R\b`)
	encryptRefRE   = regexp.MustCompile(`/Encrypt\s*(?:\d+\s+\d+\s+R|<<)`)
	typePageRE     = regexp.MustCompile(`/Type\s*/Page\b`)
	typePagesRE    = regexp.MustCompile(`/Type\s*/Pages\b`)
	contentsRE     = regexp.MustCompile(`/Contents\s*(?:(\d+)\s+\d+\s+R|\[([^\]]+)\])`)
	modDateRE      = regexp.MustCompile(`/ModDate\s*(\((?:\\.|[^\\)])*\)|<[0-9A-Fa-f\s]*>)`)
	creDateRE      = regexp.MustCompile(`/CreationDate\s*(\((?:\\.|[^\\)])*\)|<[0-9A-Fa-f\s]*>)`)
	titleRE        = regexp.MustCompile(`/Title\s*(\((?:\\.|[^\\)])*\)|<[0-9A-Fa-f\s]*>)`)
	lengthRefRE    = regexp.MustCompile(`/Length\s+(\d+)\s+\d+\s+R\b`)
	filterRE       = regexp.MustCompile(`/Filter\s*(?:/([A-Za-z0-9]+)|\[([^\]]+)\])`)
	nameTokenRE    = regexp.MustCompile(`/([A-Za-z0-9_.+-]+)`)
	toUnicodeRE    = regexp.MustCompile(`/ToUnicode\s+(\d+)\s+\d+\s+R\b`)
	fontDictRefRE  = regexp.MustCompile(`/Font\s+(\d+)\s+\d+\s+R\b`)
	fontDictInRE   = regexp.MustCompile(`/Font\s*<<([^>]*)>>`)
	fontEntryRE    = regexp.MustCompile(`/([A-Za-z0-9_.+-]+)\s+(\d+)\s+\d+\s+R\b`)
	fontNameRE     = regexp.MustCompile(`/Name\s*/([A-Za-z0-9_.+-]+)`)
	parentRefRE    = regexp.MustCompile(`/Parent\s+(\d+)\s+\d+\s+R\b`)
	resourcesRefRE = regexp.MustCompile(`/Resources\s+(\d+)\s+\d+\s+R\b`)
	intOnlyRE      = regexp.MustCompile(`^\s*(\d+)\s*$`)
	trailerRE      = regexp.MustCompile(`(?s)\btrailer\s*<<(.*?)>>`)
	typeXRefRE     = regexp.MustCompile(`/Type\s*/XRef\b`)
	typeObjStmRE   = regexp.MustCompile(`/Type\s*/ObjStm\b`)
	objStmNRE      = regexp.MustCompile(`/N\s+(\d+)\b`)
	objStmFirstRE  = regexp.MustCompile(`/First\s+(\d+)\b`)
)

// fontCMap holds a parsed ISO 32000-1 /ToUnicode CMap for one PDF font object.
type fontCMap struct {
	byWidth map[int]map[uint32]string // code byte width (1..4) -> code -> UTF-8 string
	widths  []int                     // sorted descending byte widths for greedy decode
}

func (cm *fontCMap) decodeBytes(raw []byte) string {
	if cm == nil || len(cm.widths) == 0 {
		return bytesToUTF8(raw)
	}
	var sb strings.Builder
	for i := 0; i < len(raw); {
		matched := false
		for _, w := range cm.widths {
			if i+w > len(raw) {
				continue
			}
			var code uint32
			for k := 0; k < w; k++ {
				code = (code << 8) | uint32(raw[i+k])
			}
			if s, ok := cm.byWidth[w][code]; ok {
				if s != "\x00" {
					sb.WriteString(s)
				}
				i += w
				matched = true
				break
			}
		}
		if !matched {
			b := raw[i]
			if b >= 0x20 && b < 0x7f {
				sb.WriteByte(b)
			} else if b == '\t' || b == '\n' || b == '\r' {
				sb.WriteByte(b)
			}
			i++
		}
	}
	return sb.String()
}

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

	objs := parseObjects(data)
	if isEncryptedPDF(data, objs) {
		resp.Coverage["text"] = "unsupported"
		return resp, errors.New("encrypted PDF is not supported")
	}
	if len(objs) == 0 {
		return resp, errors.New("malformed PDF: no indirect objects found")
	}

	// Build /ToUnicode CMap tables for all font objects.
	fontCMapsByObj, fontCMapsByName := buildFontCMaps(objs)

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

	// Discover pages, their content stream references, and their font CMap mappings in document order.
	type pageEntry struct {
		refs  []int
		fonts map[string]*fontCMap
	}
	var pages []pageEntry
	for _, o := range sortedObjs(objs) {
		if typePageRE.MatchString(o.dict) && !typePagesRE.MatchString(o.dict) {
			pages = append(pages, pageEntry{
				refs:  parseContentsRefs(o.dict),
				fonts: resolvePageFonts(o, objs, fontCMapsByObj, fontCMapsByName),
			})
		}
	}
	// Fallback: if no /Type /Page dicts were found, scan stream objects in order.
	if len(pages) == 0 {
		for _, o := range sortedObjs(objs) {
			if o.hasStrm {
				pages = append(pages, pageEntry{
					refs:  []int{o.num},
					fonts: fontCMapsByName,
				})
			}
		}
	}

	totalPages := len(pages)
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

	decodedCache := map[int][]byte{}
	decodedErrCache := map[int]error{}

	for i, pg := range pages {
		if i >= maxPages {
			truncated = true
			break
		}
		var pageBuf strings.Builder
		refs := pg.refs
		if len(refs) > maxPageContentRefs {
			refs = refs[:maxPageContentRefs]
			truncated = true
		}
		for _, rnum := range refs {
			co, ok := objs[rnum]
			if !ok || !co.hasStrm {
				continue
			}
			decoded, cached := decodedCache[rnum]
			err := decodedErrCache[rnum]
			if !cached && err == nil {
				decoded, err = decodeStream(co)
				if err != nil {
					decodedErrCache[rnum] = err
				} else {
					decodedCache[rnum] = decoded
				}
			}
			if err != nil {
				unsupportedStreams++
				continue
			}
			txt := extractTextOperators(decoded, pg.fonts)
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

		// Split dictionary and optional stream payload safely past balanced << ... >> so
		// literal strings like /Title (Downstream Report) never false-match "stream".
		sIdx := findStreamKeyword(body)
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
				if lr := lengthRefRE.FindStringSubmatch(o.dict); len(lr) == 2 {
					if refNum, err := strconv.Atoi(lr[1]); err == nil {
						o.lenRef = refNum
					}
				} else if lm := parseDirectLength(o.dict); lm >= 0 && lm <= len(raw) {
					raw = raw[:lm]
					o.hasLenIn = true
				} else {
					raw = trimOneTrailingEOL(raw)
				}
				o.stream = raw
				o.hasStrm = true
			}
		} else {
			o.dict = string(body)
		}
		objs[num] = o
	}

	// Second pass: resolve indirect /Length N 0 R references cleanly.
	for num, o := range objs {
		if o.hasStrm && o.lenRef > 0 && !o.hasLenIn {
			if target, ok := objs[o.lenRef]; ok {
				if m := intOnlyRE.FindStringSubmatch(target.dict); len(m) == 2 {
					if wantLen, err := strconv.Atoi(m[1]); err == nil && wantLen >= 0 && wantLen <= len(o.stream) {
						o.stream = o.stream[:wantLen]
						o.hasLenIn = true
					}
				}
			}
			if !o.hasLenIn {
				o.stream = trimOneTrailingEOL(o.stream)
			}
			objs[num] = o
		}
	}

	// Third pass: expand PDF 1.5+ /ObjStm compressed object streams so modern PDFs from Chrome,
	// Word, LibreOffice, LaTeX, and Acrobat resolve pages, fonts, and /Info metadata cleanly.
	expandObjStms(objs)
	return objs
}

// isEncryptedPDF reports whether any PDF trailer dictionary or object dictionary declares an
// /Encrypt entry (indirect ref or inline dictionary), ignoring raw stream payloads so prose
// mentioning "/Encrypt" never false-positives.
func isEncryptedPDF(data []byte, objs map[int]pdfObj) bool {
	for _, m := range trailerRE.FindAllSubmatch(data, -1) {
		if len(m) == 2 && encryptRefRE.Match(m[1]) {
			return true
		}
	}
	for _, o := range objs {
		if encryptRefRE.MatchString(o.dict) {
			return true
		}
	}
	return false
}

// findStreamKeyword locates the PDF `stream` keyword strictly after the object's top-level
// dictionary closes (`>>`), ignoring `(...)` literal strings (e.g. `/Title (Downstream Report)`).
func findStreamKeyword(body []byte) int {
	n := len(body)
	i := 0
	for i < n && isSpace(body[i]) {
		i++
	}
	if i+1 < n && body[i] == '<' && body[i+1] == '<' {
		depth := 0
		inParen := 0
		for i < n {
			b := body[i]
			if inParen > 0 {
				if b == '\\' {
					i += 2
					continue
				}
				if b == '(' {
					inParen++
				} else if b == ')' {
					inParen--
				}
				i++
				continue
			}
			if b == '(' {
				inParen = 1
				i++
				continue
			}
			if b == '<' && i+1 < n && body[i+1] == '<' {
				depth++
				i += 2
				continue
			}
			if b == '>' && i+1 < n && body[i+1] == '>' {
				depth--
				i += 2
				if depth == 0 {
					break
				}
				continue
			}
			i++
		}
	}
	for i < n && isSpace(body[i]) {
		i++
	}
	if i+len("stream") <= n && bytes.Equal(body[i:i+len("stream")], []byte("stream")) {
		after := i + len("stream")
		if after == n || body[after] == '\r' || body[after] == '\n' {
			return i
		}
	}
	return -1
}

// expandObjStms decodes PDF 1.5+ /Type /ObjStm compressed object streams into objs.
func expandObjStms(objs map[int]pdfObj) {
	expanded := 0
	for _, o := range sortedObjs(objs) {
		if expanded >= maxObjStms {
			break
		}
		if !o.hasStrm || !typeObjStmRE.MatchString(o.dict) {
			continue
		}
		nm := objStmNRE.FindStringSubmatch(o.dict)
		fm := objStmFirstRE.FindStringSubmatch(o.dict)
		if len(nm) != 2 || len(fm) != 2 {
			continue
		}
		count, err1 := strconv.Atoi(nm[1])
		first, err2 := strconv.Atoi(fm[1])
		if err1 != nil || err2 != nil || count <= 0 || count > 4096 || first < 0 {
			continue
		}
		decoded, err := decodeStream(o)
		if err != nil || first > len(decoded) {
			continue
		}
		expanded++
		hdrFields := strings.Fields(string(decoded[:first]))
		if len(hdrFields) < count*2 {
			count = len(hdrFields) / 2
		}
		type pair struct {
			num int
			off int
		}
		pairs := make([]pair, 0, count)
		for idx := 0; idx < count; idx++ {
			onum, e1 := strconv.Atoi(hdrFields[idx*2])
			ooff, e2 := strconv.Atoi(hdrFields[idx*2+1])
			if e1 != nil || e2 != nil || ooff < 0 || first+ooff > len(decoded) {
				continue
			}
			pairs = append(pairs, pair{num: onum, off: ooff})
		}
		for idx, p := range pairs {
			start := first + p.off
			end := len(decoded)
			if idx+1 < len(pairs) && first+pairs[idx+1].off > start && first+pairs[idx+1].off <= len(decoded) {
				end = first + pairs[idx+1].off
			}
			if _, exists := objs[p.num]; exists {
				continue
			}
			objs[p.num] = pdfObj{
				num:  p.num,
				dict: string(decoded[start:end]),
			}
		}
	}
}

// parseDirectLength extracts `/Length <int>` (ignoring `/Length <int> <gen> R` indirect refs).
func parseDirectLength(dict string) int {
	// Look for `/Length` followed by whitespace and digits NOT followed by `<gen> R`.
	idx := strings.Index(dict, "/Length")
	for idx >= 0 {
		rest := dict[idx+len("/Length"):]
		// Ensure `/Length` is not `/Length1` or `/Length2`.
		if len(rest) > 0 && (rest[0] == ' ' || rest[0] == '\t' || rest[0] == '\r' || rest[0] == '\n') {
			fields := strings.Fields(rest)
			if len(fields) >= 1 {
				if len(fields) >= 3 && fields[2] == "R" {
					// indirect ref
				} else if n, err := strconv.Atoi(fields[0]); err == nil {
					return n
				}
			}
		}
		next := strings.Index(rest, "/Length")
		if next < 0 {
			break
		}
		idx = idx + len("/Length") + next
	}
	return -1
}

func trimOneTrailingEOL(raw []byte) []byte {
	if bytes.HasSuffix(raw, []byte("\r\n")) {
		return raw[:len(raw)-2]
	}
	if bytes.HasSuffix(raw, []byte("\n")) || bytes.HasSuffix(raw, []byte("\r")) {
		return raw[:len(raw)-1]
	}
	return raw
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

// parseFilters returns the ordered /Filter pipeline declared on a stream dictionary.
func parseFilters(dict string) []string {
	m := filterRE.FindStringSubmatch(dict)
	if len(m) == 0 {
		return nil
	}
	if m[1] != "" {
		return []string{m[1]}
	}
	if m[2] != "" {
		var out []string
		for _, nm := range nameTokenRE.FindAllStringSubmatch(m[2], -1) {
			out = append(out, nm[1])
		}
		return out
	}
	return nil
}

func decodeStream(o pdfObj) ([]byte, error) {
	filters := parseFilters(o.dict)
	if len(filters) > maxFilters {
		return nil, fmt.Errorf("stream exceeds max filter chain depth (%d)", maxFilters)
	}
	cur := o.stream
	for _, f := range filters {
		var err error
		switch f {
		case "FlateDecode", "Fl":
			cur, err = decodeFlate(cur)
		case "ASCII85Decode", "A85":
			cur, err = decodeASCII85(cur)
		case "ASCIIHexDecode", "AHx":
			cur, err = decodeASCIIHex(cur)
		default:
			return nil, fmt.Errorf("unsupported stream filter /%s", f)
		}
		if err != nil {
			return nil, fmt.Errorf("filter /%s: %w", f, err)
		}
	}
	return cur, nil
}

func decodeFlate(in []byte) ([]byte, error) {
	zr, err := zlib.NewReader(bytes.NewReader(in))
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

func decodeASCII85(in []byte) ([]byte, error) {
	if eod := bytes.Index(in, []byte("~>")); eod >= 0 {
		in = in[:eod]
	}
	clean := make([]byte, 0, len(in))
	for _, b := range in {
		if !isSpace(b) {
			clean = append(clean, b)
		}
	}
	dec := ascii85.NewDecoder(bytes.NewReader(clean))
	b, err := io.ReadAll(io.LimitReader(dec, maxStreamDecompSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxStreamDecompSize {
		return nil, fmt.Errorf("stream exceeds %d byte decompression ceiling", maxStreamDecompSize)
	}
	return b, nil
}

func decodeASCIIHex(in []byte) ([]byte, error) {
	if eod := bytes.IndexByte(in, '>'); eod >= 0 {
		in = in[:eod]
	}
	clean := make([]byte, 0, len(in)+1)
	for _, b := range in {
		if !isSpace(b) {
			clean = append(clean, b)
		}
	}
	if len(clean)%2 == 1 {
		clean = append(clean, '0')
	}
	if len(clean)/2 > maxStreamDecompSize {
		return nil, fmt.Errorf("stream exceeds %d byte ceiling", maxStreamDecompSize)
	}
	return hex.DecodeString(string(clean))
}

func buildFontCMaps(objs map[int]pdfObj) (map[int]*fontCMap, map[string]*fontCMap) {
	byObj := map[int]*fontCMap{}
	byName := map[string]*fontCMap{}
	totalBytes := 0
	totalEntries := 0
	fontsDecoded := 0
	for _, o := range sortedObjs(objs) {
		if fontsDecoded >= maxFonts || totalBytes >= maxTotalCMapBytes || totalEntries >= maxTotalCMapEntries {
			break
		}
		m := toUnicodeRE.FindStringSubmatch(o.dict)
		if len(m) != 2 {
			continue
		}
		tuRef, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		tuObj, ok := objs[tuRef]
		if !ok || !tuObj.hasStrm {
			continue
		}
		raw, err := decodeStream(tuObj)
		if err != nil {
			continue
		}
		totalBytes += len(raw)
		if totalBytes > maxTotalCMapBytes {
			break
		}
		fontsDecoded++
		cm, added := parseToUnicodeCMapBounded(raw, maxTotalCMapEntries-totalEntries)
		totalEntries += added
		if cm == nil {
			continue
		}
		byObj[o.num] = cm
		if nm := fontNameRE.FindStringSubmatch(o.dict); len(nm) == 2 {
			byName["/"+nm[1]] = cm
		}
	}
	return byObj, byName
}

func resolvePageFonts(page pdfObj, objs map[int]pdfObj, byObj map[int]*fontCMap, byName map[string]*fontCMap) map[string]*fontCMap {
	fonts := make(map[string]*fontCMap, len(byName))
	for k, v := range byName {
		fonts[k] = v
	}
	// Walk page and up to 4 /Parent ancestors for /Resources -> /Font mappings.
	cur := page
	for depth := 0; depth < 5; depth++ {
		resDict := cur.dict
		if rr := resourcesRefRE.FindStringSubmatch(cur.dict); len(rr) == 2 {
			if rn, err := strconv.Atoi(rr[1]); err == nil {
				if ro, ok := objs[rn]; ok {
					resDict = ro.dict
				}
			}
		}
		var fontDictBody string
		if fr := fontDictRefRE.FindStringSubmatch(resDict); len(fr) == 2 {
			if fn, err := strconv.Atoi(fr[1]); err == nil {
				if fo, ok := objs[fn]; ok {
					fontDictBody = fo.dict
				}
			}
		} else if fi := fontDictInRE.FindStringSubmatch(resDict); len(fi) == 2 {
			fontDictBody = fi[1]
		}
		if fontDictBody != "" {
			for _, em := range fontEntryRE.FindAllStringSubmatch(fontDictBody, -1) {
				if fObj, err := strconv.Atoi(em[2]); err == nil {
					if cm, ok := byObj[fObj]; ok {
						fonts["/"+em[1]] = cm
					}
				}
			}
		}
		pm := parentRefRE.FindStringSubmatch(cur.dict)
		if len(pm) != 2 {
			break
		}
		pn, err := strconv.Atoi(pm[1])
		if err != nil {
			break
		}
		po, ok := objs[pn]
		if !ok {
			break
		}
		cur = po
	}
	return fonts
}

// parseToUnicodeCMap parses beginbfchar and beginbfrange mappings from a decoded CMap stream.
func parseToUnicodeCMap(raw []byte) *fontCMap {
	cm, _ := parseToUnicodeCMapBounded(raw, maxTotalCMapEntries)
	return cm
}

func parseToUnicodeCMapBounded(raw []byte, entryBudget int) (*fontCMap, int) {
	if entryBudget <= 0 {
		return nil, 0
	}
	toks := tokenizeContentStream(raw)
	cm := &fontCMap{byWidth: map[int]map[uint32]string{}}
	added := 0
	add := func(width int, code uint32, dst string) bool {
		if width < 1 || width > 4 || added >= entryBudget {
			return false
		}
		if cm.byWidth[width] == nil {
			cm.byWidth[width] = map[uint32]string{}
		}
		if _, exists := cm.byWidth[width][code]; !exists {
			added++
		}
		cm.byWidth[width][code] = dst
		return added < entryBudget
	}

	for i := 0; i < len(toks) && added < entryBudget; i++ {
		switch toks[i] {
		case "beginbfchar":
			i++
			for i+1 < len(toks) && toks[i] != "endbfchar" && added < entryBudget {
				srcRaw, ok1 := decodeHexToken(toks[i])
				dstRaw, ok2 := decodeHexToken(toks[i+1])
				if ok1 && ok2 && len(srcRaw) >= 1 && len(srcRaw) <= 4 {
					add(len(srcRaw), bigEndianUint32(srcRaw), decodeUTF16BE(dstRaw))
				}
				i += 2
			}
		case "beginbfrange":
			i++
			for i+2 < len(toks) && toks[i] != "endbfrange" && added < entryBudget {
				loRaw, ok1 := decodeHexToken(toks[i])
				hiRaw, ok2 := decodeHexToken(toks[i+1])
				if !ok1 || !ok2 || len(loRaw) == 0 || len(loRaw) != len(hiRaw) || len(loRaw) > 4 {
					i++
					continue
				}
				lo := bigEndianUint32(loRaw)
				hi := bigEndianUint32(hiRaw)
				w := len(loRaw)
				if toks[i+2] == "[" {
					j := i + 3
					code := lo
					for j < len(toks) && toks[j] != "]" && added < entryBudget {
						if dstRaw, ok := decodeHexToken(toks[j]); ok && code <= hi {
							add(w, code, decodeUTF16BE(dstRaw))
						}
						if code == hi {
							j++
							continue
						}
						code++
						j++
					}
					i = j + 1
				} else {
					if dstRaw, ok := decodeHexToken(toks[i+2]); ok && hi >= lo && hi-lo < maxCMapRangeSpan {
						curDst := append([]byte(nil), dstRaw...)
						for code := lo; added < entryBudget; code++ {
							add(w, code, decodeUTF16BE(curDst))
							if code == hi {
								break
							}
							incrementBigEndianBytes(curDst)
						}
					}
					i += 3
				}
			}
		}
	}

	if len(cm.byWidth) == 0 {
		return nil, added
	}
	for w := range cm.byWidth {
		cm.widths = append(cm.widths, w)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(cm.widths)))
	return cm, added
}

func decodeHexToken(tok string) ([]byte, bool) {
	if len(tok) < 2 || tok[0] != '<' || tok[len(tok)-1] != '>' {
		return nil, false
	}
	clean := strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			return r
		}
		return -1
	}, tok[1:len(tok)-1])
	if len(clean) == 0 {
		return nil, false
	}
	if len(clean)%2 == 1 {
		clean += "0"
	}
	b, err := hex.DecodeString(clean)
	return b, err == nil
}

func bigEndianUint32(b []byte) uint32 {
	var v uint32
	for _, x := range b {
		v = (v << 8) | uint32(x)
	}
	return v
}

func incrementBigEndianBytes(b []byte) {
	for i := len(b) - 1; i >= 0; i-- {
		b[i]++
		if b[i] != 0 {
			return
		}
	}
}

func decodeUTF16BE(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) == 1 {
		return string(rune(raw[0]))
	}
	if len(raw)%2 == 1 {
		raw = append([]byte{0}, raw...)
	}
	u16 := make([]uint16, 0, len(raw)/2)
	for i := 0; i+1 < len(raw); i += 2 {
		u16 = append(u16, uint16(raw[i])<<8|uint16(raw[i+1]))
	}
	return string(utf16.Decode(u16))
}

// extractTextOperators scans PDF content stream bytes for BT..ET text blocks and extracts
// literal/hex text operands from Tj, TJ, ', and " operators, applying active Tf font CMaps.
func extractTextOperators(stream []byte, fonts map[string]*fontCMap) string {
	var out strings.Builder
	tokens := tokenizeContentStream(stream)
	inText := false
	var operandStack []string
	var arrayBuf []string
	inArray := false
	var activeFont *fontCMap
	hasLastY := false
	lastY := 0.0

	decodeOp := func(tok string) string {
		raw := decodePDFRawBytes(tok)
		if activeFont != nil {
			return activeFont.decodeBytes(raw)
		}
		return bytesToUTF8(raw)
	}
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
			hasLastY = false
			operandStack = operandStack[:0]
			inArray = false
			arrayBuf = arrayBuf[:0]
		case "ET":
			if inText {
				ensureNewline()
			}
			inText = false
			hasLastY = false
			operandStack = operandStack[:0]
			inArray = false
			arrayBuf = arrayBuf[:0]
		case "Tf":
			if len(operandStack) >= 2 {
				fontName := operandStack[len(operandStack)-2]
				if fonts != nil {
					activeFont = fonts[fontName]
				} else {
					activeFont = nil
				}
			}
			operandStack = operandStack[:0]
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
				appendText(decodeOp(operandStack[len(operandStack)-1]))
				operandStack = operandStack[:0]
			}
		case "TJ":
			if inText {
				for _, item := range arrayBuf {
					if strings.HasPrefix(item, "(") || strings.HasPrefix(item, "<") {
						appendText(decodeOp(item))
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
				appendText(decodeOp(operandStack[len(operandStack)-1]))
				operandStack = operandStack[:0]
			}
		case "T*":
			if inText {
				ensureNewline()
				operandStack = operandStack[:0]
			}
		case "Td", "TD":
			if inText && len(operandStack) >= 2 {
				ty, err := strconv.ParseFloat(operandStack[len(operandStack)-1], 64)
				if err == nil && ty != 0 {
					ensureNewline()
					if hasLastY {
						lastY += ty
					}
				}
			}
			operandStack = operandStack[:0]
		case "Tm":
			if inText && len(operandStack) >= 6 {
				if ty, err := strconv.ParseFloat(operandStack[len(operandStack)-1], 64); err == nil {
					if hasLastY && math.Abs(ty-lastY) > 1.0 {
						ensureNewline()
					}
					lastY = ty
					hasLastY = true
				}
			} else if inText {
				ensureNewline()
			}
			operandStack = operandStack[:0]
		default:
			if !inText {
				if strings.HasPrefix(tok, "/") || isNumberLike(tok) {
					operandStack = append(operandStack, tok)
					if len(operandStack) > 8 {
						operandStack = operandStack[len(operandStack)-8:]
					}
				}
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

func isNumberLike(s string) bool {
	if s == "" {
		return false
	}
	c := s[0]
	return (c >= '0' && c <= '9') || c == '-' || c == '+' || c == '.'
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

func decodePDFRawBytes(tok string) []byte {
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
		return buf.Bytes()
	}
	if raw, ok := decodeHexToken(tok); ok {
		return raw
	}
	return []byte(tok)
}

func decodePDFString(tok string) string {
	return bytesToUTF8(decodePDFRawBytes(tok))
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
	localT := time.Date(year, time.Month(month), day, hour, min, sec, 0, loc)
	if localT.Year() != year || int(localT.Month()) != month || localT.Day() != day {
		return "", false
	}
	t := localT.UTC()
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
