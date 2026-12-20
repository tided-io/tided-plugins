package main

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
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
