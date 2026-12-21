package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func buildTestXLSX(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	entries := map[string]string{
		"docProps/core.xml": `<?xml version="1.0" encoding="UTF-8"?>
<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dcterms="http://purl.org/dc/terms/">
  <dcterms:modified>2026-12-10T14:30:00Z</dcterms:modified>
</cp:coreProperties>`,
		"xl/workbook.xml": `<?xml version="1.0" encoding="UTF-8"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets><sheet name="Quarterly" sheetId="1" r:id="rId1"/></sheets>
</workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Target="worksheets/sheet1.xml"/>
</Relationships>`,
		"xl/sharedStrings.xml": `<?xml version="1.0" encoding="UTF-8"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <si><t>Quarter</t></si>
  <si><t>Revenue</t></si>
  <si><t>Q4</t></si>
</sst>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetData>
    <row r="1">
      <c r="A1" t="s"><v>0</v></c>
      <c r="B1" t="s"><v>1</v></c>
      <c r="C1" t="inlineStr"><is><t>Active</t></is></c>
    </row>
    <row r="2">
      <c r="A2" t="s"><v>2</v></c>
      <c r="B2"><v>42500</v></c>
      <c r="C2" t="b"><v>1</v></c>
    </row>
  </sheetData>
</worksheet>`,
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

func TestXLSXExtractionAndFailClosed(t *testing.T) {
	raw := buildTestXLSX(t)
	resp := handleRequest(Request{
		Schema:        schemaVersion,
		Reader:        "xlsx",
		ContentBase64: base64.StdEncoding.EncodeToString(raw),
	})
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	if resp.SourceAsOf != "2026-12-10T14:30:00Z" || resp.SourceAsOfBasis != "ooxml_core_modified" {
		t.Fatalf("unexpected source_as_of: %q (%q)", resp.SourceAsOf, resp.SourceAsOfBasis)
	}
	if !strings.Contains(resp.Text, "## Sheet: Quarterly") || !strings.Contains(resp.Text, "Q4\t42500\tTRUE") {
		t.Fatalf("unexpected extracted text:\n%s", resp.Text)
	}
	if len(resp.Sections) != 1 || resp.Sections[0].Title != "Quarterly" {
		t.Fatalf("unexpected sections: %+v", resp.Sections)
	}

	// OLE2 encrypted/legacy header fails closed.
	ole2 := append([]byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}, []byte("encrypted")...)
	encResp := handleRequest(Request{
		Schema:        schemaVersion,
		Reader:        "xlsx",
		ContentBase64: base64.StdEncoding.EncodeToString(ole2),
	})
	if encResp.Error == "" {
		t.Fatalf("expected fail-closed error on encrypted OLE2 workbook")
	}
}
