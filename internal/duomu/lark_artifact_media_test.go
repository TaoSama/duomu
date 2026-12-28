package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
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
		!strings.Contains(header.Get("Cache-Control"), "private") || header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("granted image = %d %q %v", code, body, header)
	}
	args := (*calls)[0]
	if args[0] != "docs" || args[1] != "+media-download" || larkFlag(args, "--token") != "IMG1" ||
		larkFlag(args, "--type") != "media" || larkFlag(args, "--as") != "user" {
		t.Fatalf("download args = %v", args)
	}
	if code, _, _ := get("whiteboard", "WB1"); code != http.StatusOK || larkFlag((*calls)[1], "--type") != "whiteboard" {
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
		if data, _, err := s.localLarkMedia(t.Context(), "image", "IMG1"); err == nil || larkErrorStatus(err) != http.StatusBadGateway {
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
