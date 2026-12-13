package collie

import (
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestLarkArtifactReadEmbeddedSheetsPreserveABHAndCompoundAnchors(t *testing.T) {
	documentXML := `<h1 id="heading">分工</h1>` +
		`<sheet id="embed-one" token="embedded1" sheet-id="tab1" range="A1:H5"></sheet>` +
		`<p id="embed-two">后续 <cite type="doc" file-type="sheets" token="embedded2" sheet-id="tab2" cell="H5"></cite></p>`
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
			"document_id": "doc1", "revision_id": 12, "content": documentXML}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "embedded1", "title": "分工表", "sheets": []map[string]any{
			{"sheet_id": "tab1", "title": "分工"}}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "embedded1", "sheet_id": "tab1",
			"annotated_csv": "[row=1] 一级模块,需求,,,,,,状态\n[row=4] [模块3],[需求3],,,,,,H4完成\n[row=5] [模块4],[需求4],,,,,,H5完成",
			"actual_range":  "A1:H5", "row_indices": []int{1, 4, 5},
			"col_indices": []string{"A", "B", "C", "D", "E", "F", "G", "H"}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "embedded2", "sheets": []map[string]any{
			{"sheet_id": "tab2", "title": "后续"}}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "embedded2", "sheet_id": "tab2",
			"annotated_csv": "[row=5] H5后续", "actual_range": "H5", "row_indices": []int{5}, "col_indices": []string{"H"}})},
	}}
	s := &Server{larkArtifactRun: cli.run}
	parentRef := mustLarkRef(t, "https://team.feishu.cn/docx/doc1#embed-one")
	got, err := s.readLarkArtifact(t.Context(), parentRef)
	if err != nil || len(got.EmbeddedSheets) != 2 || got.Content != documentXML {
		t.Fatalf("embedded document = %+v, %v", got, err)
	}
	first := got.EmbeddedSheets[0]
	if first.Location.BlockID != "embed-one" || first.Location.SheetID != "tab1" || first.Location.RequestedRange != "A1:H5" ||
		first.Location.ActualRange != "A1:H5" || first.Parent == nil || first.Parent.ArtifactID != parentRef.id ||
		first.Parent.ShareID != parentRef.share.ID || first.Parent.BlockID != "embed-one" || first.Parent.URL != parentRef.share.URL {
		t.Fatalf("first embedded anchors = %+v parent=%+v", first.Location, first.Parent)
	}
	if !slices.Equal(first.ColIndices, []string{"A", "B", "C", "D", "E", "F", "G", "H"}) ||
		!strings.Contains(first.Content, "[模块3],[需求3],,,,,,H4完成") || !strings.Contains(first.Content, "[模块4],[需求4],,,,,,H5完成") {
		t.Fatalf("A/B/H sparse data = %+v, %s", first.ColIndices, first.Content)
	}
	app, err := url.Parse(first.AppURL)
	if err != nil || app.Query().Get("url") != first.URL {
		t.Fatalf("embedded app target = %q, %v", first.AppURL, err)
	}
	browser, err := url.Parse(first.BrowserURL)
	if err != nil || browser.Query().Get("sheet") != "tab1" || browser.Query().Get("range") != "A1:H5" ||
		browser.Query().Get("lk_jump_to_browser") != "true" {
		t.Fatalf("embedded browser target = %q, %v", first.BrowserURL, err)
	}
	second := got.EmbeddedSheets[1]
	if second.Location.BlockID != "embed-two" || second.Parent == nil || second.Parent.BlockID != "embed-two" ||
		second.Location.RequestedRange != "H5" || second.ShareID == first.ShareID || second.ArtifactID == first.ArtifactID {
		t.Fatalf("compound embedded anchors collided: first=%+v second=%+v", first, second)
	}
	secondWorkbook, err := url.Parse(larkFlag(cli.allCalls()[3], "--url"))
	if err != nil || secondWorkbook.Query().Get("sheet") != "tab2" ||
		larkFlag(cli.allCalls()[4], "--sheet-id") != "tab2" || larkFlag(cli.allCalls()[4], "--range") != "H5" {
		t.Fatalf("second embedded read arguments = %v", cli.allCalls())
	}
}

func TestLarkArtifactReadEmbeddedSheetPermissionFailureDropsDocument(t *testing.T) {
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
			"document_id": "doc1", "content": `<sheet id="embed" token="embedded1" sheet-id="tab1"></sheet>`}})},
		{raw: fakeLarkFailure("user", "api", "permission_denied", "private workbook details")},
	}}
	s := &Server{larkArtifactRun: cli.run}
	got, err := s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/docx/doc1"))
	if larkErrorStatus(err) != 403 || got.Content != "" || len(got.EmbeddedSheets) != 0 || strings.Contains(err.Error(), "private workbook") {
		t.Fatalf("embedded permission failure = %+v, %v", got, err)
	}
}

func TestLarkArtifactReadIgnoresEscapedEmbeddedSheetText(t *testing.T) {
	content := `<pre>&lt;sheet token="embedded1" sheet-id="tab1"&gt;&lt;/sheet&gt;</pre>`
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{{raw: fakeLarkEnvelope(t, "user", map[string]any{
		"document": map[string]any{"document_id": "doc1", "content": content}})}}}
	s := &Server{larkArtifactRun: cli.run}
	got, err := s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/docx/doc1"))
	if err != nil || got.Content != content || len(got.EmbeddedSheets) != 0 || len(cli.allCalls()) != 1 {
		t.Fatalf("escaped resource text triggered a child read: %+v, %v", got, err)
	}
}

func TestLarkArtifactReadRejectsForgedOrExcessiveEmbeddedReferences(t *testing.T) {
	for _, content := range []string{
		`<sheet id="embed" token="bad/token" sheet-id="tab1"></sheet>`,
		`<sheet id="embed" token="embedded1" sheet-id="tab1" range="tab1!A1:B2"></sheet>`,
		`<p id="parent"><cite file-type="sheets" token="" sheet-id="tab1"></cite></p>`,
	} {
		cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{{raw: fakeLarkEnvelope(t, "user", map[string]any{
			"document": map[string]any{"document_id": "doc1", "content": content}})}}}
		s := &Server{larkArtifactRun: cli.run}
		got, err := s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/docx/doc1"))
		if larkErrorStatus(err) != 502 || got.Content != "" || len(cli.allCalls()) != 1 {
			t.Fatalf("forged embedded reference %q = %+v, %v", content, got, err)
		}
	}
	content := strings.Repeat(`<sheet id="embed" token="embedded1" sheet-id="tab1"></sheet>`, maxLarkEmbeddedSheets+1)
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{{raw: fakeLarkEnvelope(t, "user", map[string]any{
		"document": map[string]any{"document_id": "doc1", "content": content}})}}}
	s := &Server{larkArtifactRun: cli.run}
	if got, err := s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/docx/doc1")); larkErrorStatus(err) != 413 || got.Content != "" || len(cli.allCalls()) != 1 {
		t.Fatalf("excessive embedded references = %+v, %v", got, err)
	}
}
