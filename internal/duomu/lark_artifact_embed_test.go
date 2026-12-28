package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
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
	layout := fakeLarkEnvelope(t, "user", map[string]any{"merged_cells": []map[string]string{{"range": "A4:B4"}}})
	cells := fakeLarkEnvelope(t, "user", map[string]any{"ranges": []map[string]any{{
		"row_indices": []int{1}, "col_indices": []string{"A"},
		"cells": [][]map[string]any{{{"bg": "#eef", "rt": [][]string{{"link", "module", "https://example.com"}}}}},
	}}})
	filter := fakeLarkEnvelope(t, "user", map[string]any{"sheets": []map[string]any{}})
	s := &Server{larkArtifactRun: func(ctx context.Context, args []string) ([]byte, error) {
		switch args[1] {
		case "+sheet-info":
			return []byte(layout), nil
		case "+cells-get":
			if larkFlag(args, "--sheet-id") != "tab1" || larkFlag(args, "--range") != "A1:H5" {
				t.Errorf("style arguments = %v", args)
			}
			return []byte(cells), nil
		case "+filter-list":
			return []byte(filter), nil
		default:
			return cli.run(ctx, args)
		}
	}}
	parentRef := mustLarkRef(t, "https://team.feishu.cn/docx/doc1#embed-one")
	got, err := s.readLarkArtifact(t.Context(), parentRef)
	if err != nil || len(got.EmbeddedSheets) != 2 || got.Content != documentXML {
		t.Fatalf("embedded document = %+v, %v", got, err)
	}
	first := got.EmbeddedSheets[0]
	if first.SheetStyle == nil || !strings.Contains(string(first.SheetStyle.Layout), "A4:B4") ||
		!strings.Contains(string(first.SheetStyle.Cells), "https://example.com") {
		t.Fatalf("embedded sheet format = %+v", first.SheetStyle)
	}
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

func TestLarkArtifactReadEmbeddedSheetPermissionFailureKeepsParent(t *testing.T) {
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
			"document_id": "doc1", "content": `<sheet id="embed" token="embedded1" sheet-id="tab1"></sheet>`}})},
		{raw: fakeLarkFailure("user", "api", "permission_denied", "private workbook details")},
	}}
	s := &Server{larkArtifactRun: cli.run}
	got, err := s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/docx/doc1"))
	if err != nil || !strings.Contains(got.Content, "embed") || len(got.EmbeddedSheets) != 0 {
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

func TestLarkArtifactReadEmbeddedSheetStylesBeyond200Rows(t *testing.T) {
	documentXML := `<h1 id="heading">Registry</h1><sheet id="embed-tall" token="embedded1" sheet-id="tab1"></sheet>`
	var csvLines []string
	rowIndices := make([]int, 0, 260)
	for r := 1; r <= 260; r++ {
		csvLines = append(csvLines, fmt.Sprintf("[row=%d] @Member%d,Tier,user%d,host%d.example.com", r, r, r, r))
		rowIndices = append(rowIndices, r)
	}
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
			"document_id": "doc1", "revision_id": 2, "content": documentXML}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "embedded1", "title": "Registry",
			"sheets": []map[string]any{{"sheet_id": "tab1", "title": "Sheet1"}}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "embedded1", "sheet_id": "tab1",
			"annotated_csv": strings.Join(csvLines, "\n"), "actual_range": "A1:D260",
			"row_indices": rowIndices, "col_indices": []string{"A", "B", "C", "D"}})},
	}}
	s := &Server{larkArtifactRun: func(ctx context.Context, args []string) ([]byte, error) {
		switch args[1] {
		case "+sheet-info":
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{"frozen_rows": 1})), nil
		case "+filter-list":
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{"sheets": []map[string]any{}})), nil
		case "+cells-get":
			rng := larkFlag(args, "--range")
			from, to, _ := strings.Cut(rng, ":")
			_, startRow := splitA1(from)
			_, endRow := splitA1(to)
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{
				"has_more": false,
				"ranges": []map[string]any{{
					"actual_range": rng,
					"row_indices":  []int{startRow, endRow},
					"col_indices":  []string{"A", "B", "C", "D"},
					"cells": [][]map[string]any{
						{{"ha": "center", "rt": [][]any{{"mention", fmt.Sprintf("@Member%d", startRow), nil}}}, {"ha": "center"}, {"ha": "center"},
							{"ha": "center", "rt": [][]any{{"link", fmt.Sprintf("host%d.example.com", startRow), fmt.Sprintf("https://host%d.example.com", startRow)}}}},
						{{"ha": "center", "rt": [][]any{{"mention", fmt.Sprintf("@Member%d", endRow), nil}}}, {"ha": "center"}, {"ha": "center"},
							{"ha": "center", "rt": [][]any{{"link", fmt.Sprintf("host%d.example.com", endRow), fmt.Sprintf("https://host%d.example.com", endRow)}}}},
					},
				}},
			})), nil
		default:
			return cli.run(ctx, args)
		}
	}}
	got, err := s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/docx/doc1"))
	if err != nil || len(got.EmbeddedSheets) != 1 || got.EmbeddedSheets[0].SheetStyle == nil {
		t.Fatalf("embedded tall sheet = %+v, %v", got.EmbeddedSheets, err)
	}
	var payload larkStyledCellsPayload
	if err := json.Unmarshal(got.EmbeddedSheets[0].SheetStyle.Cells, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Ranges) != 2 || payload.Ranges[0].ActualRange != "A1:D200" || payload.Ranges[1].ActualRange != "A201:D260" {
		t.Fatalf("embedded styled ranges = %+v", payload.Ranges)
	}
	if !strings.Contains(string(got.EmbeddedSheets[0].SheetStyle.Cells), "@Member201") ||
		!strings.Contains(string(got.EmbeddedSheets[0].SheetStyle.Cells), "https://host260.example.com") {
		t.Fatalf("embedded >200-row styles missing: %s", string(got.EmbeddedSheets[0].SheetStyle.Cells))
	}
}

func TestLarkHTMLSidecarsResolveOnlyExportedFiles(t *testing.T) {
	dir := t.TempDir()
	resources := filepath.Join(dir, "doc-fetch-resources")
	if err := os.Mkdir(resources, 0700); err != nil {
		t.Fatal(err)
	}
	const html = "<svg><text>Timeline</text></svg>"
	if err := os.WriteFile(filepath.Join(resources, "block.html"), []byte(html), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.html")
	if err := os.WriteFile(outside, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(resources, "escape.html")); err != nil {
		t.Fatal(err)
	}
	content := `<html5-block id="block" data-ref="html5_1"></html5-block>`
	raw := fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
		"document_id": "doc1", "content": content, "revision_id": 3,
		"reference_map": map[string]any{"html5-block": map[string]larkHTMLBlockResource{
			"html5_1": {Path: "@doc-fetch-resources/block.html"},
			"html5_2": {Path: "@doc-fetch-resources/escape.html"},
			"html5_3": {Path: "@doc-fetch-resources/../outside.html"},
		}},
	}})
	resolved, err := resolveLarkHTMLSidecars([]byte(raw), dir)
	if err != nil || strings.Contains(string(resolved), "private") || !strings.Contains(string(resolved), html) {
		t.Fatalf("sidecar resolution: %s, %v", resolved, err)
	}
	var envelope struct {
		Data larkDocumentPayload `json:"data"`
	}
	if err := json.Unmarshal(resolved, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.Document.References.HTML["html5_1"].Data != html {
		t.Fatal("HTML sidecar was not forwarded")
	}
	s := &Server{larkArtifactRun: (&fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{{raw: string(resolved)}}}).run}
	got, err := s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/docx/doc1"))
	if err != nil || got.Content != content || got.RevisionID != 3 ||
		len(got.HTMLBlocks) != 1 || got.HTMLBlocks["html5_1"] != html {
		t.Fatalf("read result = %+v, %v", got, err)
	}
}
