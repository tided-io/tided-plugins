package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func buildTestDOCX(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	entries := map[string]string{
		"docProps/core.xml": `<?xml version="1.0" encoding="UTF-8"?>
<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dcterms="http://purl.org/dc/terms/">
  <dcterms:modified>2026-12-12T09:15:00Z</dcterms:modified>
</cp:coreProperties>`,
		"word/document.xml": `<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p>
      <w:pPr><w:pStyle w:val="Heading1"/></w:pPr>
      <w:r><w:t>Release Advisory</w:t></w:r>
    </w:p>
    <w:p>
      <w:r><w:t>All endpoints migrated to v2.</w:t></w:r>
    </w:p>
    <w:tbl>
      <w:tr>
        <w:tc><w:p><w:r><w:t>Service</w:t></w:r></w:p></w:tc>
        <w:tc><w:p><w:r><w:t>Status</w:t></w:r></w:p></w:tc>
      </w:tr>
      <w:tr>
        <w:tc><w:p><w:r><w:t>API</w:t></w:r></w:p></w:tc>
        <w:tc><w:p><w:r><w:t>Active</w:t></w:r></w:p></w:tc>
      </w:tr>
    </w:tbl>
  </w:body>
</w:document>`,
	}
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestDOCXExtractionAndFailClosed(t *testing.T) {
	raw := buildTestDOCX(t)
	resp := handleRequest(Request{
		Schema:        schemaVersion,
		Reader:        "docx",
		ContentBase64: base64.StdEncoding.EncodeToString(raw),
	})
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	if resp.SourceAsOf != "2026-12-12T09:15:00Z" || resp.SourceAsOfBasis != "ooxml_core_modified" {
		t.Fatalf("unexpected source_as_of: %q (%q)", resp.SourceAsOf, resp.SourceAsOfBasis)
	}
	for _, want := range []string{"# Release Advisory", "All endpoints migrated to v2.", "| Service | Status |", "| API | Active |"} {
		if !strings.Contains(resp.Text, want) {
			t.Fatalf("missing %q in extracted docx:\n%s", want, resp.Text)
		}
	}
	if len(resp.Sections) != 1 || resp.Sections[0].Title != "Release Advisory" {
		t.Fatalf("unexpected sections: %+v", resp.Sections)
	}

	ole2 := append([]byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}, []byte("encrypted")...)
	encResp := handleRequest(Request{
		Schema:        schemaVersion,
		Reader:        "docx",
		ContentBase64: base64.StdEncoding.EncodeToString(ole2),
	})
	if encResp.Error == "" {
		t.Fatalf("expected fail-closed error on encrypted OLE2 document")
	}
}
