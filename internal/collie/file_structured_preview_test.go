package collie

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func buildTestZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildTestTar(t *testing.T, entries map[string]string, useGzip bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	var tw *tar.Writer
	var gw *gzip.Writer
	if useGzip {
		gw = gzip.NewWriter(&buf)
		tw = tar.NewWriter(gw)
	} else {
		tw = tar.NewWriter(&buf)
	}
	for name, body := range entries {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(body)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if gw != nil {
		if err := gw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

func TestStructuredPreviewArchives(t *testing.T) {
	// Normal zip
	rawZip := buildTestZip(t, map[string]string{
		"dir/":          "",
		"dir/hello.txt": "hello world",
		"README.md":     "# hi",
	})
	w := httptest.NewRecorder()
	serveStructuredPreview(w, nil, rawZip, int64(len(rawZip)), "bundle.zip")
	if w.Code != http.StatusOK {
		t.Fatalf("zip code=%d body=%s", w.Code, w.Body.String())
	}
	var got structuredPreview
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != "archive" || got.Format != "zip" || got.Total != 3 || got.Truncated || len(got.Entries) != 3 {
		t.Fatalf("unexpected zip preview: %+v", got)
	}

	// Zip exceeding 500 entries truncates cleanly
	many := make(map[string]string, 520)
	for i := 0; i < 520; i++ {
		many[fmt.Sprintf("f%03d.txt", i)] = "x"
	}
	bigZip := buildTestZip(t, many)
	w = httptest.NewRecorder()
	serveStructuredPreview(w, nil, bigZip, int64(len(bigZip)), "many.zip")
	if w.Code != http.StatusOK {
		t.Fatalf("big zip code=%d", w.Code)
	}
	got = structuredPreview{}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if !got.Truncated || got.Total != 520 || len(got.Entries) != archivePreviewMaxEntries {
		t.Fatalf("expected truncated 500/520 entries, got trunc=%v total=%d len=%d", got.Truncated, got.Total, len(got.Entries))
	}

	// tar.gz
	rawTgz := buildTestTar(t, map[string]string{"a.txt": "alpha", "b/c.txt": "beta"}, true)
	w = httptest.NewRecorder()
	serveStructuredPreview(w, nil, rawTgz, int64(len(rawTgz)), "release.tar.gz")
	if w.Code != http.StatusOK {
		t.Fatalf("tgz code=%d body=%s", w.Code, w.Body.String())
	}
	got = structuredPreview{}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Kind != "archive" || got.Format != "tar.gz" || len(got.Entries) != 2 {
		t.Fatalf("unexpected tgz preview: %+v", got)
	}
}

func TestStructuredPreviewXLSXAndCSV(t *testing.T) {
	rawXlsx := buildTestZip(t, map[string]string{
		"xl/workbook.xml": `<?xml version="1.0" encoding="UTF-8"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Summary" sheetId="1" r:id="rId1"/>
    <sheet name="Details" sheetId="2" r:id="rId2"/>
  </sheets>
</workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Target="worksheets/sheet1.xml"/>
  <Relationship Id="rId2" Target="worksheets/sheet2.xml"/>
</Relationships>`,
		"xl/sharedStrings.xml": `<?xml version="1.0" encoding="UTF-8"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <si><t>Name</t></si>
  <si><t>Score</t></si>
  <si><t>Alice</t></si>
</sst>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetData>
    <row r="1">
      <c r="A1" t="s"><v>0</v></c>
      <c r="C1" t="s"><v>1</v></c>
    </row>
    <row r="2">
      <c r="A2" t="s"><v>2</v></c>
      <c r="B2" t="inlineStr"><is><t>Team A</t></is></c>
      <c r="C2"><v>98.5</v></c>
    </row>
  </sheetData>
</worksheet>`,
		"xl/worksheets/sheet2.xml": `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetData>
    <row r="1"><c r="A1" t="inlineStr"><is><t>Second</t></is></c></row>
  </sheetData>
</worksheet>`,
	})
	w := httptest.NewRecorder()
	serveStructuredPreview(w, nil, rawXlsx, int64(len(rawXlsx)), "report.xlsx")
	if w.Code != http.StatusOK {
		t.Fatalf("xlsx code=%d body=%s", w.Code, w.Body.String())
	}
	var got structuredPreview
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != "sheet" || got.Format != "xlsx" || len(got.Sheets) != 2 {
		t.Fatalf("unexpected xlsx preview: %+v", got)
	}
	if got.Sheets[0].Name != "Summary" || len(got.Sheets[0].Rows) != 2 || got.Sheets[0].Rows[0][2] != "Score" || got.Sheets[0].Rows[1][1] != "Team A" || got.Sheets[0].Rows[1][2] != "98.5" {
		t.Fatalf("unexpected sheet1 rows: %+v", got.Sheets[0])
	}
	if got.Sheets[1].Name != "Details" || got.Sheets[1].Rows[0][0] != "Second" {
		t.Fatalf("unexpected sheet2: %+v", got.Sheets[1])
	}

	// CSV with BOM + TSV
	csvBytes := append([]byte{0xef, 0xbb, 0xbf}, []byte("ColA,ColB\n1,2\n")...)
	w = httptest.NewRecorder()
	serveStructuredPreview(w, nil, csvBytes, int64(len(csvBytes)), "data.csv")
	if w.Code != http.StatusOK {
		t.Fatalf("csv code=%d", w.Code)
	}
	got = structuredPreview{}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Kind != "sheet" || got.Format != "csv" || got.Sheets[0].Rows[0][0] != "ColA" || got.Sheets[0].Rows[1][1] != "2" {
		t.Fatalf("unexpected csv preview: %+v", got)
	}

	tsvBytes := []byte("K\tV\nfoo\tbar\n")
	w = httptest.NewRecorder()
	serveStructuredPreview(w, nil, tsvBytes, int64(len(tsvBytes)), "data.tsv")
	got = structuredPreview{}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != http.StatusOK || got.Format != "tsv" || got.Sheets[0].Rows[1][1] != "bar" {
		t.Fatalf("unexpected tsv preview: code=%d %+v", w.Code, got)
	}
}

func TestStructuredPreviewDOCXAndPPTX(t *testing.T) {
	rawDocx := buildTestZip(t, map[string]string{
		"word/document.xml": `<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p>
      <w:pPr><w:pStyle w:val="Heading1"/></w:pPr>
      <w:r><w:t>Project Spec</w:t></w:r>
    </w:p>
    <w:p>
      <w:r><w:t>Hello </w:t></w:r>
      <w:r><w:t>Word</w:t></w:r>
    </w:p>
    <w:tbl>
      <w:tr>
        <w:tc><w:p><w:r><w:t>Item</w:t></w:r></w:p></w:tc>
        <w:tc><w:p><w:r><w:t>Status</w:t></w:r></w:p></w:tc>
      </w:tr>
    </w:tbl>
  </w:body>
</w:document>`,
	})
	w := httptest.NewRecorder()
	serveStructuredPreview(w, nil, rawDocx, int64(len(rawDocx)), "spec.docx")
	if w.Code != http.StatusOK {
		t.Fatalf("docx code=%d body=%s", w.Code, w.Body.String())
	}
	var got structuredPreview
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Kind != "docx" || len(got.Blocks) != 3 || got.Blocks[0].Type != "heading" || got.Blocks[0].Level != 1 || got.Blocks[0].Text != "Project Spec" {
		t.Fatalf("unexpected docx heading: %+v", got)
	}
	if got.Blocks[1].Type != "paragraph" || got.Blocks[1].Text != "Hello Word" || got.Blocks[2].Type != "table" || got.Blocks[2].Rows[0][1] != "Status" {
		t.Fatalf("unexpected docx blocks: %+v", got.Blocks)
	}

	rawPptx := buildTestZip(t, map[string]string{
		"ppt/slides/slide10.xml": `<p:sld xmlns:p="p" xmlns:a="a"><a:p><a:t>Slide Ten</a:t></a:p></p:sld>`,
		"ppt/slides/slide2.xml":  `<p:sld xmlns:p="p" xmlns:a="a"><a:p><a:t>Slide Two</a:t></a:p></p:sld>`,
		"ppt/slides/slide1.xml":  `<p:sld xmlns:p="p" xmlns:a="a"><a:p><a:t>Slide One</a:t></a:p></p:sld>`,
	})
	w = httptest.NewRecorder()
	serveStructuredPreview(w, nil, rawPptx, int64(len(rawPptx)), "deck.pptx")
	if w.Code != http.StatusOK {
		t.Fatalf("pptx code=%d body=%s", w.Code, w.Body.String())
	}
	got = structuredPreview{}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Kind != "pptx" || len(got.Slides) != 3 || got.Slides[0].Index != 1 || got.Slides[1].Index != 2 || got.Slides[2].Index != 10 {
		t.Fatalf("slides not numerically sorted: %+v", got.Slides)
	}
}

func TestStructuredPreviewErrorsAndReadFileAPI(t *testing.T) {
	// Oversized (>20 MiB) -> 413
	w := httptest.NewRecorder()
	serveStructuredPreview(w, nil, nil, structuredPreviewFileMax+1, "huge.xlsx")
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d", w.Code)
	}

	// Unsupported extension -> 415
	w = httptest.NewRecorder()
	serveStructuredPreview(w, nil, []byte("abc"), 3, "foo.bin")
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415, got %d", w.Code)
	}

	// Corrupt zip -> 415
	w = httptest.NewRecorder()
	serveStructuredPreview(w, nil, []byte("not a zip"), 9, "bad.zip")
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for corrupt zip, got %d", w.Code)
	}

	// Main chat /api/file?as=structured
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "sample.zip")
	rawZip := buildTestZip(t, map[string]string{"hello.txt": "world"})
	if err := os.WriteFile(zipPath, rawZip, 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Server{}
	req := httptest.NewRequest(http.MethodGet, "/api/file?as=structured&path="+url.QueryEscape(zipPath), nil)
	w = httptest.NewRecorder()
	s.readFile(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("readFile structured code=%d body=%s", w.Code, w.Body.String())
	}
	var got structuredPreview
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Kind != "archive" || len(got.Entries) != 1 || got.Entries[0].Path != "hello.txt" {
		t.Fatalf("unexpected readFile structured result: %+v", got)
	}
}

func TestStructuredPreviewXLSXStreamingAndSharedStringsGuard(t *testing.T) {
	// Streaming reader truncates >500 rows cleanly without unmarshaling the whole sheet.
	var rows strings.Builder
	rows.WriteString(`<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	for r := 1; r <= 650; r++ {
		fmt.Fprintf(&rows, `<row r="%d"><c r="A%d"><v>%d</v></c></row>`, r, r, r)
	}
	rows.WriteString(`</sheetData></worksheet>`)
	rawXlsx := buildTestZip(t, map[string]string{
		"xl/worksheets/sheet1.xml": rows.String(),
	})
	w := httptest.NewRecorder()
	serveStructuredPreview(w, nil, rawXlsx, int64(len(rawXlsx)), "large.xlsx")
	if w.Code != http.StatusOK {
		t.Fatalf("large xlsx code=%d body=%s", w.Code, w.Body.String())
	}
	var got structuredPreview
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if !got.Truncated || len(got.Sheets) != 1 || !got.Sheets[0].Truncated ||
		len(got.Sheets[0].Rows) != sheetPreviewMaxRows || got.Sheets[0].TotalRows != 650 ||
		got.Sheets[0].Rows[499][0] != "500" {
		t.Fatalf("expected streaming 500-row truncation with TotalRows=650, got trunc=%v rows=%d total=%d",
			got.Truncated, len(got.Sheets[0].Rows), got.Sheets[0].TotalRows)
	}

	// Corrupt sharedStrings.xml fails explicitly rather than leaving string cells blank.
	corruptXlsx := buildTestZip(t, map[string]string{
		"xl/sharedStrings.xml":     `<sst><si><t>broken`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c></row></sheetData></worksheet>`,
	})
	w = httptest.NewRecorder()
	serveStructuredPreview(w, nil, corruptXlsx, int64(len(corruptXlsx)), "corrupt.xlsx")
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for corrupt sharedStrings.xml, got %d", w.Code)
	}

	// trimUTF8 never splits multi-byte runes.
	s := "你好世界"
	cut := trimUTF8(s, 5)
	if !utf8.ValidString(cut) || cut != "你" {
		t.Fatalf("trimUTF8(%q, 5) = %q, want valid UTF-8 %q", s, cut, "你")
	}
}

func TestStructuredPreviewTarGzAndDOCXStreamLimits(t *testing.T) {
	// tar.gz hitting decompressLimit marks Truncated=true instead of silently omitting entries.
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	payload := bytes.Repeat([]byte("A"), 4096)
	for i := 0; i < 4; i++ {
		name := fmt.Sprintf("item-%d.txt", i)
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(payload))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(payload); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	gotTar, err := parseTarGzPreview(bytes.NewReader(buf.Bytes()), 6000)
	if err != nil {
		t.Fatalf("parseTarGzPreview err=%v", err)
	}
	if !gotTar.Truncated || gotTar.Total == 0 || gotTar.Total >= 4 {
		t.Fatalf("expected tar.gz stream-limit truncation, got trunc=%v total=%d", gotTar.Truncated, gotTar.Total)
	}

	// docx XML exceeding xmlEntryStreamMax marks Truncated=true even when extracted text < 1 MiB.
	var docXML strings.Builder
	docXML.WriteString(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`)
	docXML.WriteString(`<w:p><w:r><w:t>Hello</w:t></w:r></w:p>`)
	docXML.WriteString(strings.Repeat(`<w:p><w:r><w:t>x</w:t></w:r></w:p>`, 120))
	docXML.WriteString(`</w:body></w:document>`)
	gotDoc := parseDOCXDocumentXML(strings.NewReader(docXML.String()), 512)
	if !gotDoc.Truncated || len(gotDoc.Blocks) == 0 {
		t.Fatalf("expected docx stream-limit truncation, got trunc=%v blocks=%d", gotDoc.Truncated, len(gotDoc.Blocks))
	}
}
