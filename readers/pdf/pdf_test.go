package main

import (
	"bytes"
	"compress/zlib"
	"encoding/ascii85"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// buildTestPDF synthesizes a valid multi-page PDF 1.4 document with optional FlateDecode
// compression and /Info /ModDate metadata for deterministic offline tests.
func buildTestPDF(t *testing.T, pages []string, modDate string, compress bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	// Object 1: Catalog, Object 2: Pages, Object 3: Info
	nextObj := 4
	var pageNums []int
	var objs []string

	for _, p := range pages {
		streamObjNum := nextObj
		pageObjNum := nextObj + 1
		nextObj += 2
		pageNums = append(pageNums, pageObjNum)

		content := fmt.Sprintf("BT\n/F1 12 Tf\n72 720 Td\n(%s) Tj\nET\n", p)
		var streamBytes []byte
		filter := ""
		if compress {
			var zb bytes.Buffer
			zw := zlib.NewWriter(&zb)
			if _, err := zw.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
			if err := zw.Close(); err != nil {
				t.Fatal(err)
			}
			streamBytes = zb.Bytes()
			filter = " /Filter /FlateDecode"
		} else {
			streamBytes = []byte(content)
		}
		objs = append(objs, fmt.Sprintf("%d 0 obj\n<< /Length %d%s >>\nstream\n%s\nendstream\nendobj\n",
			streamObjNum, len(streamBytes), filter, string(streamBytes)))
		objs = append(objs, fmt.Sprintf("%d 0 obj\n<< /Type /Page /Parent 2 0 R /Contents %d 0 R >>\nendobj\n",
			pageObjNum, streamObjNum))
	}

	var kids []string
	for _, n := range pageNums {
		kids = append(kids, fmt.Sprintf("%d 0 R", n))
	}
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	buf.WriteString(fmt.Sprintf("2 0 obj\n<< /Type /Pages /Kids [%s] /Count %d >>\nendobj\n",
		strings.Join(kids, " "), len(pageNums)))
	if modDate != "" {
		buf.WriteString(fmt.Sprintf("3 0 obj\n<< /Title (Quarterly Report) /ModDate (%s) >>\nendobj\n", modDate))
	} else {
		buf.WriteString("3 0 obj\n<< /Title (Undated Report) >>\nendobj\n")
	}
	for _, o := range objs {
		buf.WriteString(o)
	}
	buf.WriteString("%%EOF\n")
	return buf.Bytes()
}

func TestExtractPDFFlateAndMetadata(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	pdf := buildTestPDF(t, []string{
		"Revenue Summary: USD 540M",
		"Guidance: Steady Growth",
	}, "D:20261219143000-05'00'", true)

	resp, err := HandleRequest(Request{
		Schema:        schemaVersion,
		Reader:        "pdf",
		MIMEType:      "application/pdf",
		ContentBase64: base64.StdEncoding.EncodeToString(pdf),
		MaxPages:      10,
		MaxBytes:      65536,
	}, now)
	if err != nil {
		t.Fatalf("HandleRequest: %v", err)
	}
	if resp.Schema != schemaVersion || resp.MIMEType != "text/plain" {
		t.Fatalf("unexpected header: %+v", resp)
	}
	if !strings.Contains(resp.Text, "Revenue Summary: USD 540M") || !strings.Contains(resp.Text, "Guidance: Steady Growth") {
		t.Fatalf("missing extracted text:\n%s", resp.Text)
	}
	if resp.SourceAsOf != "2026-12-19T19:30:00Z" || resp.SourceAsOfBasis != "reader-meta" {
		t.Fatalf("unexpected source_as_of: %q (%q)", resp.SourceAsOf, resp.SourceAsOfBasis)
	}
	if resp.Truncated {
		t.Fatalf("unexpected truncated=true")
	}
	if len(resp.Sections) != 2 {
		t.Fatalf("expected 2 sections, got %d: %+v", len(resp.Sections), resp.Sections)
	}
	// Verify section byte spans slice exact page content.
	s0 := resp.Text[resp.Sections[0].ByteStart:resp.Sections[0].ByteEnd]
	s1 := resp.Text[resp.Sections[1].ByteStart:resp.Sections[1].ByteEnd]
	if !strings.Contains(s0, "USD 540M") || !strings.Contains(s1, "Steady Growth") {
		t.Fatalf("bad section slices: s0=%q s1=%q", s0, s1)
	}
	if resp.Coverage["text"] != "complete" || resp.Coverage["metadata"] != "complete" {
		t.Fatalf("unexpected coverage: %+v", resp.Coverage)
	}
}

func TestExtractPDFCapsAndFailClosed(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	pdf := buildTestPDF(t, []string{"Page One Text", "Page Two Text", "Page Three Text"}, "", false)

	// 1. max_pages cap
	resp, err := ExtractPDF(pdf, 1, 65536, now)
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Truncated || resp.Coverage["text"] != "partial" || strings.Contains(resp.Text, "Page Two Text") {
		t.Fatalf("max_pages cap failed: %+v", resp)
	}
	if resp.SourceAsOf != "" || resp.SourceAsOfBasis != "none" {
		t.Fatalf("undated PDF should emit basis=none: %q %q", resp.SourceAsOf, resp.SourceAsOfBasis)
	}

	// 2. max_bytes cap
	resp2, err := ExtractPDF(pdf, 10, 20, now)
	if err != nil {
		t.Fatal(err)
	}
	if !resp2.Truncated || len(resp2.Text) > 20 {
		t.Fatalf("max_bytes cap failed: len=%d truncated=%v", len(resp2.Text), resp2.Truncated)
	}

	// 3. Encrypted PDF fails closed
	enc := append([]byte("%PDF-1.7\n1 0 obj << /Encrypt 2 0 R >> endobj\n"), []byte("%%EOF")...)
	if _, err := ExtractPDF(enc, 10, 65536, now); err == nil || !strings.Contains(err.Error(), "encrypted") {
		t.Fatalf("expected encrypted error, got %v", err)
	}

	// 4. Non-PDF fails closed
	if _, err := ExtractPDF([]byte("<html>not a pdf</html>"), 10, 65536, now); err == nil {
		t.Fatal("expected error for non-PDF input")
	}

	// 5. Future /ModDate is rejected honestly as basis=none
	futurePDF := buildTestPDF(t, []string{"Future Date"}, "D:20990101000000Z", false)
	respF, err := ExtractPDF(futurePDF, 10, 65536, now)
	if err != nil {
		t.Fatal(err)
	}
	if respF.SourceAsOf != "" || respF.SourceAsOfBasis != "none" {
		t.Fatalf("future date should be omitted, got %q (%q)", respF.SourceAsOf, respF.SourceAsOfBasis)
	}
}

func TestCLIStdioProtocol(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "tided-reader-pdf")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	pdf := buildTestPDF(t, []string{"Hello from isolated PDF plugin"}, "D:20261219120000Z", true)
	reqJSON, err := json.Marshal(Request{
		Schema:        schemaVersion,
		Reader:        "pdf",
		MIMEType:      "application/pdf",
		ContentBase64: base64.StdEncoding.EncodeToString(pdf),
	})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin)
	cmd.Stdin = bytes.NewReader(reqJSON)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run binary: %v\n%s", err, out)
	}
	var resp Response
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatalf("unmarshal response: %v\nraw=%s", err, out)
	}
	if !strings.Contains(resp.Text, "Hello from isolated PDF plugin") || resp.SourceAsOf != "2026-12-19T12:00:00Z" {
		t.Fatalf("unexpected CLI response: %+v", resp)
	}
}

func TestExtractPDFChainedFiltersIndirectLengthAndToUnicodeCMap(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

	// Content stream uses subsetted font /F2+0 (glyph codes 0x01..0x05 via beginbfchar & beginbfrange)
	// and /F3 (2-byte CID hex string <00100011> via beginbfchar), encoded with FlateDecode -> ASCII85Decode!
	content := "BT\n/F2+0 12 Tf\n1 0 0 1 72 720 Tm\n(\x01\x02\x03\x04\x05) Tj\n/F3 10 Tf\n1 0 0 1 72 700 Tm\n<00100011> Tj\nET\n"
	var zb bytes.Buffer
	zw := zlib.NewWriter(&zb)
	_, _ = zw.Write([]byte(content))
	_ = zw.Close()

	var a85 bytes.Buffer
	aw := ascii85.NewEncoder(&a85)
	_, _ = aw.Write(zb.Bytes())
	_ = aw.Close()
	a85Bytes := append(a85.Bytes(), []byte("~>")...)

	// CMap for /F2+0: 0x01 -> 'T', 0x02 -> 'I', 0x03..0x05 -> 'D', 'E', 'D' (via beginbfrange!)
	cmap1 := `begincmap
1 begincodespacerange
<00> <7F>
endcodespacerange
2 beginbfchar
<01> <0054>
<02> <0049>
endbfchar
1 beginbfrange
<03> <05> [ <0044> <0045> <0044> ]
endbfrange
endcmap`
	var zc1 bytes.Buffer
	zw1 := zlib.NewWriter(&zc1)
	_, _ = zw1.Write([]byte(cmap1))
	_ = zw1.Close()

	// CMap for /F3: 2-byte codes <0010> -> 'O', <0011> -> 'K' via beginbfrange incrementing <004F> -> 'O', 'P' (use array for O, K).
	cmap2 := `begincmap
1 begincodespacerange
<0000> <FFFF>
endcodespacerange
2 beginbfchar
<0010> <004F>
<0011> <004B>
endbfchar
endcmap`
	hexCMap2 := hex.EncodeToString([]byte(cmap2)) + ">"

	// Build PDF with indirect /Font 1 0 R, indirect /Length 9 0 R, chained [ /ASCII85Decode /FlateDecode ], and /ASCIIHexDecode.
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n")
	pdf.WriteString("1 0 obj\n<< /F2+0 5 0 R /F3 7 0 R >>\nendobj\n")
	pdf.WriteString("2 0 obj\n<< /Type /Catalog /Pages 3 0 R >>\nendobj\n")
	pdf.WriteString("3 0 obj\n<< /Type /Pages /Kids [ 4 0 R ] /Count 1 >>\nendobj\n")
	pdf.WriteString("4 0 obj\n<< /Type /Page /Parent 3 0 R /Resources << /Font 1 0 R >> /Contents 8 0 R >>\nendobj\n")
	pdf.WriteString("5 0 obj\n<< /Type /Font /Subtype /TrueType /Name /F2+0 /ToUnicode 6 0 R >>\nendobj\n")
	pdf.WriteString(fmt.Sprintf("6 0 obj\n<< /Filter [ /FlateDecode ] /Length %d >>\nstream\n%sendstream\nendobj\n", zc1.Len(), zc1.String()))
	pdf.WriteString("7 0 obj\n<< /Type /Font /Subtype /Type0 /ToUnicode 10 0 R >>\nendobj\n")
	pdf.WriteString(fmt.Sprintf("8 0 obj\n<< /Filter [ /ASCII85Decode /FlateDecode ] /Length 9 0 R >>\nstream\n%sendstream\nendobj\n", string(a85Bytes)))
	pdf.WriteString(fmt.Sprintf("9 0 obj\n%d\nendobj\n", len(a85Bytes)))
	pdf.WriteString(fmt.Sprintf("10 0 obj\n<< /Filter /ASCIIHexDecode /Length %d >>\nstream\n%sendstream\nendobj\n", len(hexCMap2), hexCMap2))
	pdf.WriteString("%%EOF\n")

	resp, err := ExtractPDF(pdf.Bytes(), 10, 65536, now)
	if err != nil {
		t.Fatalf("ExtractPDF: %v", err)
	}
	if !strings.Contains(resp.Text, "TIDED") || !strings.Contains(resp.Text, "OK") {
		t.Fatalf("expected ToUnicode + chained filter extraction 'TIDED' and 'OK', got:\n%s", resp.Text)
	}
	if resp.Coverage["text"] != "complete" {
		t.Fatalf("expected complete coverage, got %+v (meta=%+v)", resp.Coverage, resp.Metadata)
	}
}

func TestHardeningObjStmDateTZEncryptTitleStreamAndCMapCap(t *testing.T) {
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)

	// 1. Non-UTC /ModDate rolling to next UTC day must parse cleanly.
	got, ok := parsePDFDate("D:20261220220000-07'00'", now)
	if !ok || got != "2026-12-21T05:00:00Z" {
		t.Fatalf("parsePDFDate non-UTC rollover = (%q, %v), want (2026-12-21T05:00:00Z, true)", got, ok)
	}

	// 2. PDF 1.5+ /ObjStm containing /Page + /Info with /Title (Downstream Report) and body mentioning /Encrypt.
	obj4 := "<< /Type /Page /Parent 3 0 R /Contents 6 0 R >> "
	obj5 := "<< /Title (Downstream Report) /ModDate (D:20261220220000-07'00') >>"
	hdr := fmt.Sprintf("4 0 5 %d ", len(obj4))
	objStmPlain := hdr + obj4 + obj5
	var zObjStm bytes.Buffer
	zw := zlib.NewWriter(&zObjStm)
	_, _ = zw.Write([]byte(objStmPlain))
	_ = zw.Close()

	contentPlain := "BT /F1 12 Tf (Mentioning /Encrypt in prose is not encrypted) Tj ET"
	var zContent bytes.Buffer
	zw2 := zlib.NewWriter(&zContent)
	_, _ = zw2.Write([]byte(contentPlain))
	_ = zw2.Close()

	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.5\n")
	pdf.WriteString("2 0 obj\n<< /Type /Catalog /Pages 3 0 R >>\nendobj\n")
	pdf.WriteString("3 0 obj\n<< /Type /Pages /Kids [ 4 0 R ] /Count 1 >>\nendobj\n")
	pdf.WriteString(fmt.Sprintf("6 0 obj\n<< /Filter /FlateDecode /Length %d >>\nstream\n%sendstream\nendobj\n", zContent.Len(), zContent.String()))
	pdf.WriteString(fmt.Sprintf("7 0 obj\n<< /Type /ObjStm /N 2 /First %d /Filter /FlateDecode /Length %d >>\nstream\n%sendstream\nendobj\n", len(hdr), zObjStm.Len(), zObjStm.String()))
	pdf.WriteString("trailer\n<< /Root 2 0 R /Info 5 0 R >>\n%%EOF\n")

	resp, err := ExtractPDF(pdf.Bytes(), 10, 65536, now)
	if err != nil {
		t.Fatalf("ExtractPDF on ObjStm + /Title (Downstream) + prose /Encrypt failed: %v", err)
	}
	if !strings.Contains(resp.Text, "Mentioning /Encrypt in prose is not encrypted") {
		t.Fatalf("ObjStm page text missing: %q", resp.Text)
	}
	if resp.Metadata["title"] != "Downstream Report" {
		t.Fatalf("title = %v, want Downstream Report", resp.Metadata["title"])
	}
	if resp.SourceAsOf != "2026-12-21T05:00:00Z" {
		t.Fatalf("source_as_of = %q, want 2026-12-21T05:00:00Z", resp.SourceAsOf)
	}

	// 3. Trailer /Encrypt MUST still fail closed.
	encPDF := "%PDF-1.4\n1 0 obj\n<< /Type /Catalog >>\nendobj\ntrailer\n<< /Root 1 0 R /Encrypt 9 0 R >>\n%%EOF\n"
	if _, err := ExtractPDF([]byte(encPDF), 10, 65536, now); err == nil {
		t.Fatalf("expected trailer /Encrypt PDF to fail closed")
	}

	// 4. Adversarial CMap bfrange bomb must respect entryBudget.
	var bomb strings.Builder
	bomb.WriteString("begincmap\n100 beginbfrange\n")
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&bomb, "<%04X> <%04X> <0041>\n", i*4096, i*4096+4095)
	}
	bomb.WriteString("endbfrange\nendcmap\n")
	_, added := parseToUnicodeCMapBounded([]byte(bomb.String()), 500)
	if added > 500 {
		t.Fatalf("CMap budget exceeded: added=%d > 500", added)
	}
}
