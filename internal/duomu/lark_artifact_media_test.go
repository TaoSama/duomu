package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeLarkMediaDownload answers +media-download like lark-cli: it writes the
// file next to --output with the detected extension and reports where.
func fakeLarkMediaDownload(t *testing.T, contentType string, body []byte, savedPath func(output string) string) (larkCommandRunner, *[][]string) {
	t.Helper()
	var calls [][]string
	return func(_ context.Context, args []string) ([]byte, error) {
		calls = append(calls, slices.Clone(args))
		output := larkFlag(args, "--output")
		path := savedPath(output)
		if err := os.WriteFile(output+".png", body, 0o600); err != nil {
			t.Fatal(err)
		}
		return []byte(fakeLarkEnvelope(t, "user", map[string]any{"content_type": contentType, "saved_path": path, "size_bytes": len(body)})), nil
	}, &calls
}

func TestLarkMediaServesOnlyMediaFromDocumentsTheReaderRead(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	png := []byte("\x89PNG\r\n\x1a\nimage")
	run, calls := fakeLarkMediaDownload(t, "image/png", png, func(output string) string { return output + ".png" })
	sp.s.larkArtifactRun = run
	get := func(kind, token string) (int, string, http.Header) {
		rec := call("GET", "/api/super/lark-artifact/media?type="+kind+"&token="+token, nil)
		return rec.Code, rec.Body.String(), rec.Header()
	}

	if code, _, _ := get("image", "IMG1"); code != http.StatusNotFound || len(*calls) != 0 {
		t.Fatalf("ungranted image = %d, calls %v", code, *calls)
	}
	sp.s.larkMedia.grant(`<p>x</p><img id="b1" src="IMG1" caption="c"/><whiteboard id="w" token="WB1" width="1"></whiteboard><img src="../etc"/>`)
	code, body, header := get("image", "IMG1")
	if code != http.StatusOK || body != string(png) || header.Get("Content-Type") != "image/png" ||
		header.Get(larkMediaPreviewHeader) != "" ||
		!strings.Contains(header.Get("Cache-Control"), "private") || header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("granted image = %d %q %v", code, body, header)
	}
	args := (*calls)[0]
	if args[0] != "docs" || args[1] != "+media-download" || larkFlag(args, "--token") != "IMG1" ||
		larkFlag(args, "--type") != "media" || larkFlag(args, "--as") != "user" {
		t.Fatalf("download args = %v", args)
	}
	if code, _, _ := get("whiteboard", "WB1"); code != http.StatusOK || (*calls)[1][1] != "+media-download" || larkFlag((*calls)[1], "--type") != "whiteboard" {
		t.Fatalf("whiteboard = %d, args %v", code, (*calls)[1])
	}
	// A token granted as a whiteboard is not an image, and bad input never reaches lark-cli.
	before := len(*calls)
	for _, q := range [][2]string{{"image", "WB1"}, {"file", "IMG1"}, {"image", "a%2Fb"}} {
		if code, _, _ := get(q[0], q[1]); code == http.StatusOK {
			t.Fatalf("media %v served", q)
		}
	}
	if len(*calls) != before {
		t.Fatalf("rejected media reached lark-cli: %v", (*calls)[before:])
	}
}

func TestLarkMediaRejectsNonImagesAndFilesOutsideItsDirectory(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "elsewhere.png")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		contentType string
		saved       func(string) string
	}{
		"not an image":  {"text/html", func(o string) string { return o + ".png" }},
		"outside dir":   {"image/png", func(string) string { return outside }},
		"parent escape": {"image/png", func(o string) string { return filepath.Join(filepath.Dir(o), "..", "x.png") }},
	} {
		run, _ := fakeLarkMediaDownload(t, tc.contentType, []byte("data"), tc.saved)
		s := &Server{larkArtifactRun: run}
		if data, _, _, err := s.localLarkMedia(t.Context(), "image", "IMG1"); err == nil || larkErrorStatus(err) != http.StatusBadGateway {
			t.Fatalf("%s: got %q, %v", name, data, err)
		}
	}
}

func TestLarkMediaDownloadsOnTheFeishuExtensionsComputer(t *testing.T) {
	sp, h, call := newLarkArtifactReadAPI(t)
	sp.s.herdr = newHerdr("", "hub", sp.s.home)
	hubRun, hubCalls := fakeLarkMediaDownload(t, "image/png", []byte("hub"), func(o string) string { return o + ".png" })
	sp.s.larkArtifactRun = hubRun
	nodeRun, nodeCalls := fakeLarkMediaDownload(t, "image/png", []byte("node image"), func(o string) string { return o + ".png" })
	sp.s.herdr.attach(&Machine{ID: "node-a", Online: true,
		client: nodeThroughTunnel((&Server{larkArtifactRun: nodeRun}).NodeRoutes())})
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Machine: "node-a"}
	h.mu.Unlock()
	sp.s.larkMedia.grant(`<img src="IMG1"/>`)
	rec := call("GET", "/api/super/lark-artifact/media?type=image&token=IMG1", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "node image" || len(*nodeCalls) != 1 || len(*hubCalls) != 0 {
		t.Fatalf("media via node = %d %q, node %v hub %v", rec.Code, rec.Body, *nodeCalls, *hubCalls)
	}
	// A node without the media route is an older Collie, not a broken image.
	sp.s.herdr.attach(&Machine{ID: "node-b", Online: true, client: nodeThroughTunnel(http.NewServeMux())})
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Machine: "node-b"}
	h.mu.Unlock()
	if rec := call("GET", "/api/super/lark-artifact/media?type=image&token=IMG1", nil); rec.Code != http.StatusServiceUnavailable ||
		!strings.Contains(rec.Body.String(), "版本较旧") {
		t.Fatalf("old node = %d %s", rec.Code, rec.Body)
	}
}

func TestLarkMediaGrantsForgetTheOldestBeyondTheCap(t *testing.T) {
	var g larkMediaGrants
	var b strings.Builder
	for i := range maxLarkMediaGrants + 10 {
		b.WriteString(`<img src="T` + strconv.Itoa(i) + `"/>`)
	}
	g.grant(b.String())
	if len(g.tokens) != maxLarkMediaGrants {
		t.Fatalf("grants = %d", len(g.tokens))
	}
}

func TestLarkReaderAllowsOnlyTheReadersSheetStyleReads(t *testing.T) {
	ok := []string{"sheets", "+cells-get", "--url", "https://team.feishu.cn/sheets/s", "--sheet-id", "t", "--range", "A1:B2",
		"--include", larkCellsInclude, "--max-chars", larkCellsMaxChars, "--jq", larkCellsJQ, "--as", "user", "--format", "json"}
	if !larkReadAllowed(ok) {
		t.Fatal("styled cell read refused")
	}
	info := []string{"sheets", "+sheet-info", "--url", "u", "--sheet-id", "t", "--jq", larkSheetInfoJQ, "--as", "user", "--format", "json"}
	if !larkReadAllowed(info) {
		t.Fatal("sheet layout read refused")
	}
	other := slices.Clone(ok)
	other[len(other)-5] = ".data"
	if larkReadAllowed(other) {
		t.Fatal("a different jq program was allowed")
	}
}

func TestStyledRangesSplitsLargeAndSparseSheets(t *testing.T) {
	stringify := func(spans []larkRowRange) []string {
		out := make([]string, len(spans))
		for i, sp := range spans {
			out[i] = sp.String()
		}
		return out
	}
	if spans, capped := styledRanges("A1:U203", 21, nil); capped || !slices.Equal(stringify(spans), []string{"A1:U200", "A201:U203"}) {
		t.Fatalf("A1:U203 = %v capped=%v", stringify(spans), capped)
	}
	if spans, capped := styledRanges("B2:C3", 2, nil); capped || !slices.Equal(stringify(spans), []string{"B2:C3"}) {
		t.Fatalf("B2:C3 = %v capped=%v", stringify(spans), capped)
	}
	if spans, capped := styledRanges("A1:H1170", 8, nil); capped || !slices.Equal(stringify(spans), []string{
		"A1:H200", "A201:H400", "A401:H600", "A601:H800", "A801:H1000", "A1001:H1170",
	}) {
		t.Fatalf("A1:H1170 = %v capped=%v", stringify(spans), capped)
	}
	// Wide sheets size each chunk by maxLarkStyledChunkCells (4200 / 100 = 42 rows).
	if spans, capped := styledRanges("A1:CV500", 100, nil); capped || len(spans) != 12 ||
		spans[0].String() != "A1:CV42" || spans[1].String() != "A43:CV84" || spans[11].String() != "A463:CV500" {
		t.Fatalf("A1:CV500 = %v capped=%v", stringify(spans), capped)
	}
	// Sparse col_indices still respect the wider A1 column span (A..CV = 100 cols).
	if spans, capped := styledRanges("A1:CV100", 3, nil); capped || !slices.Equal(stringify(spans), []string{"A1:CV42", "A43:CV84", "A85:CV100"}) {
		t.Fatalf("sparse cols A1:CV100 = %v capped=%v", stringify(spans), capped)
	}
	// Sparse row_indices skip large empty gaps instead of issuing empty chunk calls.
	if spans, capped := styledRanges("A1:H950", 8, []int{1, 2, 50, 901, 950}); capped ||
		!slices.Equal(stringify(spans), []string{"A1:H50", "A901:H950"}) {
		t.Fatalf("sparse rows = %v capped=%v", stringify(spans), capped)
	}
	// Sheets exceeding maxLarkStyledChunks cap cleanly at the budget.
	if spans, capped := styledRanges("A1:H6000", 8, nil); !capped || len(spans) != maxLarkStyledChunks ||
		spans[0].String() != "A1:H200" || spans[len(spans)-1].String() != fmt.Sprintf("A%d:H%d", (maxLarkStyledChunks-1)*maxLarkStyledChunkRows+1, maxLarkStyledChunks*maxLarkStyledChunkRows) {
		t.Fatalf("A1:H6000 = len=%d capped=%v last=%v", len(spans), capped, spans[len(spans)-1])
	}
	for _, bad := range []string{"bad", "A0:B2", "C1:B5", "A5:B2", ""} {
		if spans, capped := styledRanges(bad, 2, nil); len(spans) != 0 || capped {
			t.Errorf("styledRanges(%q) = %v capped=%v; want empty", bad, spans, capped)
		}
	}
}

func TestLarkSheetStyleChunksBeyond200RowsAndMergesInOrder(t *testing.T) {
	var csvLines []string
	rowIndices := make([]int, 0, 1170)
	for r := 1; r <= 1170; r++ {
		csvLines = append(csvLines, fmt.Sprintf("[row=%d] @User%d,Plan,handle%d,row%d.example.com", r, r, r, r))
		rowIndices = append(rowIndices, r)
	}
	workbook := fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "sht1", "title": "Registry",
		"sheets": []map[string]any{{"sheet_id": "tab1", "title": "Main"}}})
	csv := fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "sht1", "sheet_id": "tab1",
		"annotated_csv": strings.Join(csvLines, "\n"), "actual_range": "A1:D1170",
		"row_indices": rowIndices, "col_indices": []string{"A", "B", "C", "D"}})
	layout := fakeLarkEnvelope(t, "user", map[string]any{"column_widths": []map[string]any{{"cols": "A:D", "width": 140}}})
	filter := fakeLarkEnvelope(t, "user", map[string]any{"sheets": []map[string]any{}})

	var mu sync.Mutex
	var requestedRanges []string
	s := &Server{larkArtifactRun: func(_ context.Context, args []string) ([]byte, error) {
		switch args[1] {
		case "+workbook-info":
			return []byte(workbook), nil
		case "+csv-get":
			return []byte(csv), nil
		case "+sheet-info":
			return []byte(layout), nil
		case "+filter-list":
			return []byte(filter), nil
		case "+cells-get":
			rng := larkFlag(args, "--range")
			mu.Lock()
			requestedRanges = append(requestedRanges, rng)
			mu.Unlock()
			from, to, _ := strings.Cut(rng, ":")
			_, startRow := splitA1(from)
			_, endRow := splitA1(to)
			// Return pretty-printed JSON like lark-cli does, covering startRow..endRow.
			rows := []int{startRow, endRow}
			cells := [][]map[string]any{
				{{"ha": "center", "rt": [][]any{{"mention", fmt.Sprintf("@User%d", startRow), nil}}}, {"ha": "center"}, {"ha": "center"},
					{"ha": "center", "rt": [][]any{{"link", fmt.Sprintf("row%d.example.com", startRow), fmt.Sprintf("https://row%d.example.com", startRow)}}}},
				{{"ha": "center", "rt": [][]any{{"mention", fmt.Sprintf("@User%d", endRow), nil}}}, {"ha": "center"}, {"ha": "center"},
					{"ha": "center", "rt": [][]any{{"link", fmt.Sprintf("row%d.example.com", endRow), fmt.Sprintf("https://row%d.example.com", endRow)}}}},
			}
			pretty, err := json.MarshalIndent(map[string]any{
				"ok": true, "identity": "user",
				"data": map[string]any{
					"has_more": false,
					"ranges": []map[string]any{{
						"actual_range": rng, "row_indices": rows, "col_indices": []string{"A", "B", "C", "D"}, "cells": cells,
					}},
				},
			}, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			return pretty, nil
		default:
			t.Fatalf("unexpected command: %v", args)
			return nil, nil
		}
	}}

	got, err := s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/sheets/sht1?sheet=tab1"))
	if err != nil || got.SheetStyle == nil || len(got.SheetStyle.Cells) == 0 {
		t.Fatalf("sheet read = %+v, %v", got.SheetStyle, err)
	}
	wantRanges := []string{"A1:D200", "A201:D400", "A401:D600", "A601:D800", "A801:D1000", "A1001:D1170"}
	slices.Sort(requestedRanges)
	wantSorted := slices.Clone(wantRanges)
	slices.Sort(wantSorted)
	if !slices.Equal(requestedRanges, wantSorted) {
		t.Fatalf("requested ranges = %v; want %v", requestedRanges, wantSorted)
	}
	// Merged ranges must preserve strict ascending row order and compact JSON (no pretty newlines).
	if strings.Contains(string(got.SheetStyle.Cells), "\n") {
		t.Fatalf("merged cells payload was not compacted: %s", string(got.SheetStyle.Cells)[:min(200, len(got.SheetStyle.Cells))])
	}
	var payload larkStyledCellsPayload
	if err := json.Unmarshal(got.SheetStyle.Cells, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.HasMore || len(payload.Ranges) != len(wantRanges) {
		t.Fatalf("merged payload = has_more:%v len:%d", payload.HasMore, len(payload.Ranges))
	}
	for i, want := range wantRanges {
		if payload.Ranges[i].ActualRange != want {
			t.Fatalf("range[%d] = %q; want %q", i, payload.Ranges[i].ActualRange, want)
		}
	}
	if !strings.Contains(string(got.SheetStyle.Cells), "@User201") ||
		!strings.Contains(string(got.SheetStyle.Cells), "https://row201.example.com") ||
		!strings.Contains(string(got.SheetStyle.Cells), "@User1170") {
		t.Fatalf("merged cells missing >200-row styles: %s", string(got.SheetStyle.Cells))
	}
}

func TestLarkSheetStyleContinuesHasMoreSplits413AndRespectsByteCap(t *testing.T) {
	// 1. has_more continuation + 413 halving within chunks.
	var mu sync.Mutex
	var calls []string
	s := &Server{larkArtifactRun: func(_ context.Context, args []string) ([]byte, error) {
		if args[1] != "+cells-get" {
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{})), nil
		}
		rng := larkFlag(args, "--range")
		mu.Lock()
		calls = append(calls, rng)
		mu.Unlock()
		switch rng {
		case "A1:D200":
			// Simulate lark-cli --max-chars truncation at row 120.
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{
				"has_more": true,
				"ranges": []map[string]any{{
					"actual_range": "A1:D120", "row_indices": []int{1, 120}, "col_indices": []string{"A"},
					"cells": [][]map[string]any{{{"ha": "center"}}, {{"ha": "center"}}},
				}},
			})), nil
		case "A121:D200":
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{
				"has_more": false,
				"ranges": []map[string]any{{
					"actual_range": "A121:D200", "row_indices": []int{121, 200}, "col_indices": []string{"A"},
					"cells": [][]map[string]any{{{"ha": "center"}}, {{"ha": "center"}}},
				}},
			})), nil
		case "A201:D300":
			// Simulate exceeding maxLarkArtifactOutput (413) on a dense chunk.
			return nil, larkReadError(http.StatusRequestEntityTooLarge, "too large")
		case "A201:D250", "A251:D300":
			from, to, _ := strings.Cut(rng, ":")
			_, startRow := splitA1(from)
			_, endRow := splitA1(to)
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{
				"has_more": false,
				"ranges": []map[string]any{{
					"actual_range": rng, "row_indices": []int{startRow, endRow}, "col_indices": []string{"A"},
					"cells": [][]map[string]any{{{"ha": "center"}}, {{"ha": "center"}}},
				}},
			})), nil
		default:
			t.Fatalf("unexpected range %q", rng)
			return nil, nil
		}
	}}

	raw := s.readLarkSheetCells(t.Context(), "https://team.feishu.cn/sheets/sht1", "tab1", "A1:D300", 4, nil)
	var payload larkStyledCellsPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal merged = %v (raw=%s)", err, raw)
	}
	gotRanges := make([]string, len(payload.Ranges))
	for i, r := range payload.Ranges {
		gotRanges[i] = r.ActualRange
	}
	wantRanges := []string{"A1:D120", "A121:D200", "A201:D250", "A251:D300"}
	if payload.HasMore || !slices.Equal(gotRanges, wantRanges) {
		t.Fatalf("ranges = %v has_more=%v; want %v (calls=%v)", gotRanges, payload.HasMore, wantRanges, calls)
	}

	// 2. has_more with zero row progress must terminate without looping.
	stuckCalls := 0
	stuck := &Server{larkArtifactRun: func(_ context.Context, args []string) ([]byte, error) {
		stuckCalls++
		return []byte(fakeLarkEnvelope(t, "user", map[string]any{
			"has_more": true,
			"ranges":   []map[string]any{},
		})), nil
	}}
	rawStuck := stuck.readLarkSheetCells(t.Context(), "https://team.feishu.cn/sheets/sht1", "tab1", "A1:D10", 4, nil)
	if stuckCalls != 1 || !strings.Contains(string(rawStuck), `"has_more":true`) {
		t.Fatalf("stuck has_more calls=%d raw=%s", stuckCalls, rawStuck)
	}

	// 3. Partial chunk failure preserves the successful chunks and marks has_more.
	partial := &Server{larkArtifactRun: func(_ context.Context, args []string) ([]byte, error) {
		if larkFlag(args, "--range") == "A201:D250" {
			return nil, larkReadError(http.StatusBadGateway, "transient")
		}
		return []byte(fakeLarkEnvelope(t, "user", map[string]any{
			"has_more": false,
			"ranges": []map[string]any{{
				"actual_range": "A1:D200", "row_indices": []int{1}, "col_indices": []string{"A"},
				"cells": [][]map[string]any{{{"ha": "center"}}},
			}},
		})), nil
	}}
	rawPartial := partial.readLarkSheetCells(t.Context(), "https://team.feishu.cn/sheets/sht1", "tab1", "A1:D250", 4, nil)
	var partialPayload larkStyledCellsPayload
	if err := json.Unmarshal(rawPartial, &partialPayload); err != nil || !partialPayload.HasMore || len(partialPayload.Ranges) != 1 {
		t.Fatalf("partial payload = %+v, err=%v", partialPayload, err)
	}

	// 4. Byte budget stops merging cleanly in row order instead of skipping a chunk,
	//    and strictly bounds the final serialized JSON length (including HTML escaping).
	big := json.RawMessage(`[[` + strings.Repeat(`{"ha":"center"},`, 10) + `{"ha":"center"}]]`)
	firstEncoded, err := json.Marshal(larkStyledCellsRange{ActualRange: "A1:D200", Cells: big})
	if err != nil {
		t.Fatal(err)
	}
	capBytes := len(larkStyledCellsPrefixFalse) + len(firstEncoded) + len(larkStyledCellsSuffix) + 16
	merged := mergeLarkStyledCells([]larkStyledChunkResult{
		{ok: true, ranges: []larkStyledCellsRange{{ActualRange: "A1:D200", Cells: big}}},
		{ok: true, ranges: []larkStyledCellsRange{{ActualRange: "A201:D400", Cells: big}}},
		{ok: true, ranges: []larkStyledCellsRange{{ActualRange: "A401:D401", Cells: json.RawMessage(`[[{"b":1}]]`)}}},
	}, false, capBytes)
	var cappedPayload larkStyledCellsPayload
	if len(merged) > capBytes || json.Unmarshal(merged, &cappedPayload) != nil || !cappedPayload.HasMore ||
		len(cappedPayload.Ranges) != 1 || cappedPayload.Ranges[0].ActualRange != "A1:D200" {
		t.Fatalf("byte-capped payload len=%d (cap=%d) payload=%+v", len(merged), capBytes, cappedPayload)
	}

	// 5. HTML-escaped characters (&, <, >) expand up to 6x during json.Marshal
	//    (\u0026 / \u003c / \u003e); mergeLarkStyledCells must cap by final encoded
	//    bytes so len(raw) <= maxLarkStyledBytes and has_more=true.
	linkWithAmps := "https://example.com/?" + strings.Repeat("a=1&", 200) + "x=2"
	rowJSON := `[{"rt":[["link","item","` + linkWithAmps + `"]]}]`
	chunkCells := json.RawMessage("[" + strings.Repeat(rowJSON+",", 199) + rowJSON + "]")
	ampChunks := make([]larkStyledChunkResult, 12)
	for i := range ampChunks {
		start := i*200 + 1
		end := start + 199
		rIdx := make([]int, 200)
		for j := range rIdx {
			rIdx[j] = start + j
		}
		ampChunks[i] = larkStyledChunkResult{
			ok: true,
			ranges: []larkStyledCellsRange{{
				ActualRange: fmt.Sprintf("A%d:A%d", start, end),
				RowIndices:  rIdx,
				ColIndices:  []string{"A"},
				Cells:       chunkCells,
			}},
		}
	}
	ampRaw := mergeLarkStyledCells(ampChunks, false, maxLarkStyledBytes)
	if len(ampRaw) == 0 || len(ampRaw) > maxLarkStyledBytes {
		t.Fatalf("amp-escaped merged size = %d; want 1..%d", len(ampRaw), maxLarkStyledBytes)
	}
	var ampPayload larkStyledCellsPayload
	if err := json.Unmarshal(ampRaw, &ampPayload); err != nil {
		t.Fatalf("amp-escaped merged invalid JSON: %v", err)
	}
	if !ampPayload.HasMore {
		t.Fatalf("amp-escaped merged expected has_more=true, got false (ranges=%d len=%d)", len(ampPayload.Ranges), len(ampRaw))
	}
	if len(ampPayload.Ranges) == 0 || len(ampPayload.Ranges) >= len(ampChunks) {
		t.Fatalf("amp-escaped merged kept %d ranges of %d", len(ampPayload.Ranges), len(ampChunks))
	}
	for i, r := range ampPayload.Ranges {
		wantRange := fmt.Sprintf("A%d:A%d", i*200+1, (i+1)*200)
		if r.ActualRange != wantRange {
			t.Fatalf("amp-escaped prefix range[%d] = %q; want %q", i, r.ActualRange, wantRange)
		}
	}
	// Re-encoding through json.NewEncoder (like writeJSON) must not exceed the cap either.
	var wireStyle bytes.Buffer
	if err := json.NewEncoder(&wireStyle).Encode(larkSheetStyle{Cells: ampRaw}); err != nil {
		t.Fatal(err)
	}
	var decodedStyle struct {
		Cells json.RawMessage `json:"cells"`
	}
	if err := json.Unmarshal(wireStyle.Bytes(), &decodedStyle); err != nil || len(decodedStyle.Cells) > maxLarkStyledBytes {
		t.Fatalf("wire-encoded cells len=%d (cap=%d), err=%v", len(decodedStyle.Cells), maxLarkStyledBytes, err)
	}
}

func TestLarkWorksheetSwitchKeepsTheWorkbookAndDropsTheRange(t *testing.T) {
	ref := mustLarkRef(t, "https://team.feishu.cn/sheets/sht1?sheet=tab1&range=A1:C4")
	got, err := withLarkWorksheet(ref, "tab2")
	if err != nil || got.share.URL != "https://team.feishu.cn/sheets/sht1?sheet=tab2" || got.token != ref.token {
		t.Fatalf("switch = %+v, %v", got.share, err)
	}
	if !strings.Contains(got.share.BrowserURL, "sheet=tab2") || strings.Contains(got.share.BrowserURL, "tab1") ||
		got.share.DesktopAppURL != got.share.URL || !strings.Contains(got.share.AppURL, "sheet%3Dtab2") {
		t.Fatalf("open links still point at the first worksheet: %+v", got.share)
	}
	if _, err := withLarkWorksheet(ref, "../x"); err == nil {
		t.Fatal("bad sheet id accepted")
	}
	if _, err := withLarkWorksheet(mustLarkRef(t, "https://team.feishu.cn/docx/doc1"), "tab2"); err == nil {
		t.Fatal("document accepted a worksheet")
	}
}

func TestLarkSheetReadCarriesTabsAndStyleAndSurvivesStyleFailure(t *testing.T) {
	workbook := fakeLarkArtifactReply{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "sht1", "title": "Roadmap",
		"sheets": []map[string]any{{"sheet_id": "tab1", "title": "Overview"}, {"sheet_id": "hid", "title": "Hidden", "is_hidden": true},
			{"sheet_id": "tab2", "title": "Details"}}})}
	csv := fakeLarkArtifactReply{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "sht1", "sheet_id": "tab1",
		"annotated_csv": "[row=1] a,b", "actual_range": "A1:B1", "row_indices": []int{1}, "col_indices": []string{"A", "B"}})}
	layout := fakeLarkArtifactReply{raw: fakeLarkEnvelope(t, "user", map[string]any{"column_widths": []map[string]any{{"cols": "A:A", "width": 37}}})}
	cells := fakeLarkArtifactReply{raw: fakeLarkEnvelope(t, "user", map[string]any{"ranges": []any{}})}
	var mu sync.Mutex
	var cellArgs []string
	byCommand := func(replies map[string]fakeLarkArtifactReply) larkCommandRunner {
		return func(_ context.Context, args []string) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			if args[1] == "+cells-get" {
				cellArgs = slices.Clone(args)
			}
			r := replies[args[1]]
			return []byte(r.raw), r.err
		}
	}
	s := &Server{larkArtifactRun: byCommand(map[string]fakeLarkArtifactReply{
		"+workbook-info": workbook, "+csv-get": csv, "+sheet-info": layout, "+cells-get": cells})}
	got, err := s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/sheets/sht1?sheet=tab1"))
	if err != nil || len(got.Sheets) != 2 || got.Sheets[1].ID != "tab2" || got.SheetStyle == nil ||
		!strings.Contains(string(got.SheetStyle.Layout), `"width":37`) || got.SheetStyle.Cells == nil {
		t.Fatalf("sheet = %+v %+v, %v", got.Sheets, got.SheetStyle, err)
	}
	if larkFlag(cellArgs, "--range") != "A1:B1" || larkFlag(cellArgs, "--jq") != larkCellsJQ {
		t.Fatalf("styled read args = %v", cellArgs)
	}

	// Style reads failing (an older node) still return the plain sheet.
	s = &Server{larkArtifactRun: byCommand(map[string]fakeLarkArtifactReply{"+workbook-info": workbook, "+csv-get": csv,
		"+sheet-info": {raw: fakeLarkFailure("user", "api", "server_error", "boom")}, "+cells-get": {raw: "not json"}})}
	got, err = s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/sheets/sht1?sheet=tab1"))
	if err != nil || got.SheetStyle != nil || !strings.Contains(got.Content, "a,b") {
		t.Fatalf("degraded sheet = %+v, %v", got.SheetStyle, err)
	}
}

func TestReadLarkMediaFileResolvesSymlinksAndCapsSize(t *testing.T) {
	real := t.TempDir()
	if err := os.WriteFile(filepath.Join(real, "media.png"), []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The temp dir reached through a link (macOS /var -> /private/var) and
	// lark-cli reporting the resolved path both still match.
	linked := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(real, linked); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{linked, filepath.Join(real, "media.png")}, {real, filepath.Join(linked, "media.png")}} {
		if body, err := readLarkMediaFile(c[0], c[1]); err != nil || string(body) != "png" {
			t.Fatalf("dir %s saved %s: %q, %v", c[0], c[1], body, err)
		}
	}

	// A link inside the directory cannot lead to a file elsewhere.
	outside := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(real, "escape.png")); err != nil {
		t.Fatal(err)
	}
	if body, err := readLarkMediaFile(real, filepath.Join(real, "escape.png")); err == nil {
		t.Fatalf("followed a link out of the directory: %q", body)
	}

	// Oversized files are refused before being read in.
	big, err := os.Create(filepath.Join(real, "big.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := big.Truncate(maxLarkMediaBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := big.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := readLarkMediaFile(real, filepath.Join(real, "big.png")); larkErrorStatus(err) != http.StatusBadGateway {
		t.Fatalf("oversized media: %v", err)
	}
}

func TestLarkMediaDownloadFirstPreviewFallbackOn403Only(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	png := []byte("\x89PNG\r\n\x1a\npreview-image")
	var calls [][]string
	mode := "download_403_preview_ok"
	sp.s.larkArtifactRun = func(_ context.Context, args []string) ([]byte, error) {
		calls = append(calls, slices.Clone(args))
		out := larkFlag(args, "--output")
		switch mode {
		case "download_403_preview_ok":
			if args[1] == "+media-download" {
				return []byte(fakeLarkFailure("user", "authorization", "permission_denied", "export denied")), nil
			}
			if args[1] == "+media-preview" {
				if err := os.WriteFile(out+".png", png, 0o600); err != nil {
					t.Fatal(err)
				}
				return []byte(fakeLarkEnvelope(t, "user", map[string]any{"content_type": "image/png", "saved_path": out + ".png", "size_bytes": len(png)})), nil
			}
		case "both_403":
			return []byte(fakeLarkFailure("user", "authorization", "permission_denied", "no permission to view media")), nil
		case "download_404":
			return []byte(fakeLarkFailure("user", "not_found", "not_found", "media missing")), nil
		default:
			t.Fatalf("unexpected mode %s", mode)
		}
		return nil, nil
	}

	// Both <img src="..."> and <img token="..."> are granted.
	sp.s.larkMedia.grant(`<grid><column><img id="b1" src="IMG_SRC" caption="c1"/></column><column><img id="b2" token="IMG_TOK" caption="c2"/></column></grid><callout><img id="b3" src="IMG_DENY"/><img id="b4" src="IMG_404"/></callout>`)

	// 1. Download 403 + preview 200 -> falls back to +media-preview, sets preview-only & no-store headers.
	rec := call("GET", "/api/super/lark-artifact/media?type=image&token=IMG_SRC", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != string(png) {
		t.Fatalf("preview fallback = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get(larkMediaPreviewHeader) != "1" ||
		rec.Header().Get("Cache-Control") != "private, no-store" ||
		rec.Header().Get("Content-Disposition") != "inline" {
		t.Fatalf("preview headers = %v", rec.Header())
	}
	if len(calls) != 2 || calls[0][1] != "+media-download" || calls[1][1] != "+media-preview" {
		t.Fatalf("expected download then preview, got %v", calls)
	}

	// Second call for same principal hits short-term in-memory preview cache (0 extra lark-cli runs).
	rec = call("GET", "/api/super/lark-artifact/media?type=image&token=IMG_SRC", nil)
	if rec.Code != http.StatusOK || rec.Header().Get(larkMediaPreviewHeader) != "1" || len(calls) != 2 {
		t.Fatalf("cached preview = %d calls=%d headers=%v", rec.Code, len(calls), rec.Header())
	}

	// Token attribute image also works via 403 -> preview fallback.
	calls = nil
	rec = call("GET", "/api/super/lark-artifact/media?type=image&token=IMG_TOK", nil)
	if rec.Code != http.StatusOK || rec.Header().Get(larkMediaPreviewHeader) != "1" || len(calls) != 2 {
		t.Fatalf("token attr image = %d calls=%v", rec.Code, calls)
	}

	// 2. Both download and preview return 403 -> returns 403 + 1-sentence reason, stops after 2 calls.
	mode = "both_403"
	calls = nil
	rec = call("GET", "/api/super/lark-artifact/media?type=image&token=IMG_DENY", nil)
	if rec.Code != http.StatusForbidden || len(calls) != 2 || calls[0][1] != "+media-download" || calls[1][1] != "+media-preview" ||
		!strings.Contains(rec.Body.String(), "无权查看") {
		t.Fatalf("both 403 = %d %q, calls=%v", rec.Code, rec.Body.String(), calls)
	}

	// 3. Non-403 failure on download (e.g. 404) does NOT fall back to +media-preview.
	mode = "download_404"
	calls = nil
	rec = call("GET", "/api/super/lark-artifact/media?type=image&token=IMG_404", nil)
	if rec.Code != http.StatusNotFound || len(calls) != 1 || calls[0][1] != "+media-download" {
		t.Fatalf("download 404 = %d %q, calls=%v", rec.Code, rec.Body.String(), calls)
	}
}

func TestLarkMediaPreviewFlagPreservedAcrossNodeTunnel(t *testing.T) {
	sp, h, call := newLarkArtifactReadAPI(t)
	sp.s.herdr = newHerdr("", "hub", sp.s.home)
	png := []byte("\x89PNG\r\n\x1a\nnode-preview")
	nodeRun := func(_ context.Context, args []string) ([]byte, error) {
		if args[1] == "+media-download" {
			return []byte(fakeLarkFailure("user", "authorization", "permission_denied", "export denied")), nil
		}
		out := larkFlag(args, "--output")
		if err := os.WriteFile(out+".png", png, 0o600); err != nil {
			t.Fatal(err)
		}
		return []byte(fakeLarkEnvelope(t, "user", map[string]any{"content_type": "image/png", "saved_path": out + ".png"})), nil
	}
	sp.s.herdr.attach(&Machine{ID: "node-pv", Online: true,
		client: nodeThroughTunnel((&Server{larkArtifactRun: nodeRun}).NodeRoutes())})
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Machine: "node-pv"}
	h.mu.Unlock()
	sp.s.larkMedia.grant(`<img src="IMG_NODE_PV"/>`)
	rec := call("GET", "/api/super/lark-artifact/media?type=image&token=IMG_NODE_PV", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != string(png) ||
		rec.Header().Get(larkMediaPreviewHeader) != "1" ||
		rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("node preview = %d %q headers=%v", rec.Code, rec.Body.String(), rec.Header())
	}
}

func TestLarkMediaAuth401PerUserCacheIsolationAndTTL(t *testing.T) {
	sp, _, _ := newLarkArtifactReadAPI(t)
	sp.s.auths = &Auth{devices: map[string]*Device{
		hashToken("user-a"): {ID: "browser-a", Kind: "browser", Hash: hashToken("user-a")},
		hashToken("user-b"): {ID: "browser-b", Kind: "browser", Hash: hashToken("user-b")},
	}}
	routes := sp.s.Routes()
	const docURL = "https://team.feishu.cn/docx/DOC_ISO"
	putLarkArtifactMessage(t, sp, "larkx:chat1", "om_iso", "看文档 "+docURL, nil)

	var previewCount atomic.Int32
	sp.s.larkArtifactRun = func(_ context.Context, args []string) ([]byte, error) {
		switch args[1] {
		case "+fetch":
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{
				"document": map[string]any{"document_id": "DOC_ISO", "content": `<title id="t">隔离测试</title><img id="i1" src="IMG_ISO"/>`},
			})), nil
		case "+media-download":
			return []byte(fakeLarkFailure("user", "authorization", "permission_denied", "export disabled")), nil
		case "+media-preview":
			n := previewCount.Add(1)
			out := larkFlag(args, "--output")
			body := []byte(fmt.Sprintf("\x89PNG\r\n\x1a\npv-%d", n))
			if err := os.WriteFile(out+".png", body, 0o600); err != nil {
				t.Fatal(err)
			}
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{"content_type": "image/png", "saved_path": out + ".png"})), nil
		default:
			t.Fatalf("unexpected lark-cli call: %v", args)
			return nil, nil
		}
	}

	doReq := func(method, target, tok string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, target, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if tok != "" {
			req.Header.Set("Cookie", cookieName+"="+tok)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	// 1. Unauthenticated access to media URL MUST return 401.
	if rec := doReq("GET", "/api/super/lark-artifact/media?type=image&token=IMG_ISO", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated media = %d %s, want 401", rec.Code, rec.Body.String())
	}

	// 2. User A reads the document -> IMG_ISO is granted ONLY to User A.
	readBody := map[string]any{"conv": "larkx:chat1", "message_id": "om_iso", "url": docURL}
	if rec := doReq("POST", "/api/super/lark-artifact/read", "user-a", readBody); rec.Code != http.StatusOK {
		t.Fatalf("user-a read = %d %s", rec.Code, rec.Body.String())
	}
	// User B cannot access User A's granted token.
	if rec := doReq("GET", "/api/super/lark-artifact/media?type=image&token=IMG_ISO", "user-b", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("user-b before reading = %d, want 404", rec.Code)
	}
	// User A fetches preview-only image -> CLI runs once, cached for User A.
	recA1 := doReq("GET", "/api/super/lark-artifact/media?type=image&token=IMG_ISO", "user-a", nil)
	if recA1.Code != http.StatusOK || recA1.Header().Get(larkMediaPreviewHeader) != "1" || previewCount.Load() != 1 {
		t.Fatalf("user-a first fetch = %d count=%d", recA1.Code, previewCount.Load())
	}
	recA2 := doReq("GET", "/api/super/lark-artifact/media?type=image&token=IMG_ISO", "user-a", nil)
	if recA2.Code != http.StatusOK || recA2.Body.String() != recA1.Body.String() || previewCount.Load() != 1 {
		t.Fatalf("user-a cached fetch = %d count=%d", recA2.Code, previewCount.Load())
	}

	// 3. Even after User B reads the same doc, User B MUST NOT reuse User A's preview cache.
	if rec := doReq("POST", "/api/super/lark-artifact/read", "user-b", readBody); rec.Code != http.StatusOK {
		t.Fatalf("user-b read = %d %s", rec.Code, rec.Body.String())
	}
	recB := doReq("GET", "/api/super/lark-artifact/media?type=image&token=IMG_ISO", "user-b", nil)
	if recB.Code != http.StatusOK || previewCount.Load() != 2 || recB.Body.String() == recA1.Body.String() {
		t.Fatalf("user-b reused user-a cache! code=%d count=%d bodyB=%q bodyA=%q", recB.Code, previewCount.Load(), recB.Body.String(), recA1.Body.String())
	}

	// 4. Revoking User A discards User A's cache and grants without affecting User B.
	sp.s.revokeDevice(&Device{ID: "browser-a", Kind: "browser", Hash: hashToken("user-a")})
	if rec := doReq("GET", "/api/super/lark-artifact/media?type=image&token=IMG_ISO", "user-a", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("user-a after revoke = %d, want 404", rec.Code)
	}
	if rec := doReq("GET", "/api/super/lark-artifact/media?type=image&token=IMG_ISO", "user-b", nil); rec.Code != http.StatusOK || previewCount.Load() != 2 {
		t.Fatalf("user-b affected by user-a revoke = %d count=%d", rec.Code, previewCount.Load())
	}

	// 5. Short-term preview cache expires at larkMediaPreviewCacheTTL (5m).
	var g larkMediaGrants
	now := time.Now()
	key := larkMediaCacheKey{principal: "browser:x", kind: "image", token: "T1"}
	g.putPreview(g.cacheEpoch(), key, []byte("img"), "image/png", now)
	if _, ok := g.getPreview(key, now.Add(larkMediaPreviewCacheTTL-time.Nanosecond)); !ok {
		t.Fatal("preview cache expired before TTL")
	}
	if _, ok := g.getPreview(key, now.Add(larkMediaPreviewCacheTTL)); ok {
		t.Fatal("preview cache survived past TTL")
	}
}

func TestLarkMediaBoundsConcurrentCLIRuns(t *testing.T) {
	var inFlight atomic.Int32
	var maxSeen atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{}, 16)
	s := &Server{larkArtifactRun: func(_ context.Context, args []string) ([]byte, error) {
		cur := inFlight.Add(1)
		for {
			prev := maxSeen.Load()
			if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
				break
			}
		}
		started <- struct{}{}
		<-gate
		inFlight.Add(-1)
		out := larkFlag(args, "--output")
		if err := os.WriteFile(out+".png", []byte("png"), 0o600); err != nil {
			return nil, err
		}
		return []byte(fakeLarkEnvelope(t, "user", map[string]any{"content_type": "image/png", "saved_path": out + ".png"})), nil
	}}
	const total = larkMediaDownloadParallel * 2
	var wg sync.WaitGroup
	for i := range total {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if _, _, _, err := s.downloadLarkMedia(t.Context(), "image", fmt.Sprintf("IMG_%d", idx)); err != nil {
				t.Errorf("download %d: %v", idx, err)
			}
		}(i)
	}
	for range larkMediaDownloadParallel {
		<-started
	}
	time.Sleep(25 * time.Millisecond)
	if got := maxSeen.Load(); got != larkMediaDownloadParallel {
		close(gate)
		wg.Wait()
		t.Fatalf("concurrent media runs = %d, want %d", got, larkMediaDownloadParallel)
	}
	close(gate)
	wg.Wait()
	if got := maxSeen.Load(); got > larkMediaDownloadParallel {
		t.Fatalf("max concurrent media runs = %d, exceeded cap %d", got, larkMediaDownloadParallel)
	}
}

func TestLarkMediaPreviewRejectsDirectNavigationAndAllowsImageFetch(t *testing.T) {
	sp, _, _ := newLarkArtifactReadAPI(t)
	sp.s.auths = &Auth{devices: map[string]*Device{
		hashToken("nav-user"): {ID: "browser-nav", Kind: "browser", Hash: hashToken("nav-user")},
	}}
	routes := sp.s.Routes()
	pvPNG := []byte("\x89PNG\r\n\x1a\npreview-only-bytes")
	dlPNG := []byte("\x89PNG\r\n\x1a\ndownloadable-bytes")
	sp.s.larkArtifactRun = func(_ context.Context, args []string) ([]byte, error) {
		tok := larkFlag(args, "--token")
		out := larkFlag(args, "--output")
		if tok == "IMG_PV_NAV" {
			if args[1] == "+media-download" {
				return []byte(fakeLarkFailure("user", "authorization", "permission_denied", "export disabled")), nil
			}
			if err := os.WriteFile(out+".png", pvPNG, 0o600); err != nil {
				return nil, err
			}
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{"content_type": "image/png", "saved_path": out + ".png"})), nil
		}
		if err := os.WriteFile(out+".png", dlPNG, 0o600); err != nil {
			return nil, err
		}
		return []byte(fakeLarkEnvelope(t, "user", map[string]any{"content_type": "image/png", "saved_path": out + ".png"})), nil
	}
	sp.s.larkMedia.grantFor("browser:"+hashToken("nav-user"), `<img src="IMG_PV_NAV"/><img src="IMG_DL_NAV"/>`)

	doReq := func(target string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", target, nil)
		req.Header.Set("Cookie", cookieName+"=nav-user")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	// Direct browser navigation (address bar / new tab) to a preview-only image must be rejected (403).
	for _, tc := range []struct {
		name    string
		headers map[string]string
	}{
		{"document+navigate", map[string]string{"Sec-Fetch-Dest": "document", "Sec-Fetch-Mode": "navigate"}},
		{"document-only", map[string]string{"Sec-Fetch-Dest": "document"}},
		{"iframe", map[string]string{"Sec-Fetch-Dest": "iframe"}},
		{"accept-html-fallback", map[string]string{"Accept": "text/html,application/xhtml+xml,*/*;q=0.8"}},
	} {
		rec := doReq("/api/super/lark-artifact/media?type=image&token=IMG_PV_NAV", tc.headers)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: direct open of preview-only image = %d, want 403 (body=%q)", tc.name, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "preview-only-bytes") {
			t.Fatalf("%s: leaked preview bytes on 403 response", tc.name)
		}
	}

	// Reader fetch (Sec-Fetch-Dest: empty) and <img> load (Sec-Fetch-Dest: image) succeed with inline no-filename no-store headers.
	for _, dest := range []string{"empty", "image"} {
		rec := doReq("/api/super/lark-artifact/media?type=image&token=IMG_PV_NAV", map[string]string{
			"Sec-Fetch-Dest": dest,
			"Sec-Fetch-Mode": "cors",
		})
		if rec.Code != http.StatusOK || rec.Body.String() != string(pvPNG) {
			t.Fatalf("dest=%s: got %d %q", dest, rec.Code, rec.Body.String())
		}
		disp := rec.Header().Get("Content-Disposition")
		if disp != "inline" || strings.Contains(strings.ToLower(disp), "filename") || strings.Contains(strings.ToLower(disp), "attachment") {
			t.Fatalf("dest=%s: unexpected Content-Disposition %q", dest, disp)
		}
		if rec.Header().Get(larkMediaPreviewHeader) != "1" || rec.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("dest=%s: unexpected headers %v", dest, rec.Header())
		}
	}

	// Normal downloadable image still allows direct open in new tab (Sec-Fetch-Dest: document)
	// and must not set Vary: Sec-Fetch-Dest/Sec-Fetch-Mode so fetch() and <img> lightbox share HTTP cache.
	rec := doReq("/api/super/lark-artifact/media?type=image&token=IMG_DL_NAV", map[string]string{
		"Sec-Fetch-Dest": "document",
		"Sec-Fetch-Mode": "navigate",
	})
	if rec.Code != http.StatusOK || rec.Body.String() != string(dlPNG) || rec.Header().Get(larkMediaPreviewHeader) != "" {
		t.Fatalf("downloadable direct open = %d %q headers=%v", rec.Code, rec.Body.String(), rec.Header())
	}
	if vary := rec.Header().Values("Vary"); len(vary) != 0 {
		t.Fatalf("downloadable response must not set Vary (breaks fetch/img lightbox cache sharing), got %v", vary)
	}

	// LRU touch in preview cache keeps recently accessed entries over newer unused ones.
	var g larkMediaGrants
	now := time.Now()
	ep := g.cacheEpoch()
	for i := range maxLarkMediaCacheEntries {
		g.putPreview(ep, larkMediaCacheKey{principal: "p", kind: "image", token: fmt.Sprintf("K%d", i)}, []byte("x"), "image/png", now.Add(time.Duration(i)*time.Millisecond))
	}
	// Touch K0 so K1 becomes the least-recently-used entry.
	if _, ok := g.getPreview(larkMediaCacheKey{principal: "p", kind: "image", token: "K0"}, now.Add(time.Second)); !ok {
		t.Fatal("expected K0 hit")
	}
	g.putPreview(ep, larkMediaCacheKey{principal: "p", kind: "image", token: "NEW"}, []byte("x"), "image/png", now.Add(2*time.Second))
	if _, ok := g.getPreview(larkMediaCacheKey{principal: "p", kind: "image", token: "K0"}, now.Add(3*time.Second)); !ok {
		t.Fatal("LRU touch should have kept K0 in cache")
	}
	if _, ok := g.getPreview(larkMediaCacheKey{principal: "p", kind: "image", token: "K1"}, now.Add(3*time.Second)); ok {
		t.Fatal("expected K1 to be evicted as LRU")
	}
}
