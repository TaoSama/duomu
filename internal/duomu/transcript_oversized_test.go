package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestOversizedJSONStreamSyntax(t *testing.T) {
	const depth = 10000
	cases := []struct {
		name string
		line string
	}{
		{"valid scalars", `{"items":[0,-0,-12,0.1,-0.01,1e-2,2E+3,4e5,true,false,null,{},[]]}`},
		{"valid escapes", `{"text":"\uD83D\uDE00\uD800\uDC00\uFFFF\uD800x\uDC00\n\t\/\\\""}`},
		{"valid whitespace", " \r\t { \"key\" : { } } \r\n"},
		{"truncated string", `{"text":"open`},
		{"truncated escape", `{"text":"\u02`},
		{"truncated object", `{"items":[]`},
		{"invalid escape", `{"text":"\q"}`},
		{"invalid hex", `{"text":"\u+001"}`},
		{"unescaped control", "{\"text\":\"\t\"}"},
		{"missing colon", `{"key" "value"}`},
		{"missing comma", `{"key":1 "more":2}`},
		{"array trailing comma", `{"items":[1,]}`},
		{"object trailing comma", `{"items":1,}`},
		{"wrong closing delimiter", `{"items":[1}}`},
		{"extra root", `{"items":1} {}`},
		{"garbage after root", `{"items":1} x`},
		{"invalid literal", `{"items":true12345678901234567890}`},
		{"truncated literal", `{"items":tru}`},
		{"leading zero", `{"items":01}`},
		{"missing integer", `{"items":-.1}`},
		{"missing fraction", `{"items":1.}`},
		{"missing exponent", `{"items":1e+}`},
		{"depth limit", `{"items":` + strings.Repeat("[", depth-1) + strings.Repeat("]", depth-1) + "}"},
		{"excess depth", `{"items":` + strings.Repeat("[", depth) + strings.Repeat("]", depth) + "}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			line := []byte(tc.line)
			stream := newOversizedJSONStream()
			for i := range line {
				stream.Write(line[i : i+1])
			}
			if got, want := stream.Finish() != nil, json.Valid(line); got != want {
				t.Fatalf("accepted=%t, encoding/json accepted=%t", got, want)
			}
		})
	}
}

func TestOversizedJSONStreamSampleBoundaries(t *testing.T) {
	for _, text := range []string{"首标第末尾", "𠮷野家𠮷野", "端点abcd😄"} {
		data := []byte(text)
		for headCap := 1; headCap <= utf8.UTFMax*2; headCap++ {
			for tailCap := 1; tailCap <= utf8.UTFMax*2; tailCap++ {
				sampler := boundedStringSampler{headCap: headCap, tailCap: tailCap}
				for i := range data {
					sampler.writeBytes(data[i : i+1])
				}
				headEnd := headCap
				for !utf8.RuneStart(data[headEnd]) {
					headEnd--
				}
				tailStart := max(headCap, len(data)-tailCap)
				for tailStart < len(data) && !utf8.RuneStart(data[tailStart]) {
					tailStart++
				}
				head, tail := text[:headEnd], text[tailStart:]
				want := head + tail
				if head != "" && tail != "" {
					want = head + "\n…\n" + tail
				}
				if got := sampler.String(); got != want {
					t.Fatalf("text=%q head cap=%d tail cap=%d: got %q, want %q", text, headCap, tailCap, got, want)
				}
			}
		}
	}
}

func TestSessionSearchOversizedRecordBoundaries(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	ctx := context.Background()
	pad := strings.Repeat("z", 7<<20)
	trailing := strings.Repeat("z", 3<<20)
	metaLine := func(key, marker string) string {
		return fmt.Sprintf(`{"type":"user","message":{"content":"%s %s"},"%s":true,"padding":"%s"}`, marker, pad, key, trailing)
	}
	const afterMarker = "OversizedAfterBoundary"
	const headMarker = "独立首标"
	const tailMarker = "独立尾标"
	const nestedVisible = "NestedVisibilityControl"
	chinese := strings.Repeat("内", (9<<20)/len("内"))
	claudeLines := []string{
		metaLine("IsSidechain", "OversizedMixedSidechain"),
		metaLine("ISSIDECHAIN", "OversizedUpperSidechain"),
		metaLine(`i\u017fSidechain`, "OversizedFoldedSidechain"),
		metaLine("IsMETA", "OversizedMixedMeta"),
		metaLine("ISCOMPACTSUMMARY", "OversizedMixedCompact"),
		`{"type":"user","message":{"content":"OversizedTruncated ` + pad + trailing,
		`{"type":"user","message":{"content":"OversizedDamaged ` + pad + trailing + `"},"padding":[1,]}`,
		`{"type":"user","message":{"content":"` + headMarker + chinese + tailMarker + `"}}`,
		`{"type":"user","message":{"content":"` + nestedVisible + " " + pad + trailing + `","isSidechain":true}}`,
		`{"type":"user","message":{"content":"` + afterMarker + `"}}`,
	}
	codexLines := []string{
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"OversizedMixedCompaction ` +
			pad + `"}]},"Metadata":{"Compaction_OUTPUT":true},"padding":"` + trailing + `"}`,
		`{"TYPE":"response_item","PAYLOAD":{"TYPE":"message","ROLE":"developer","CONTENT":[{"TEXT":"OversizedMixedDeveloper ` +
			pad + trailing + `"}]}}`,
		`{"TYPE":"response_item","PAYLOAD":{"TYPE":"message","ROLE":"assistant","CONTENT":[{"TEXT":"OversizedMixedVisible ` +
			pad + trailing + `"}]},"metadata.compaction_output":true}`,
	}
	for _, tc := range []struct {
		format string
		lines  []string
		misses []string
		hits   []string
	}{
		{"claude", claudeLines, []string{"OversizedMixedSidechain", "OversizedUpperSidechain", "OversizedFoldedSidechain", "OversizedMixedMeta", "OversizedMixedCompact", "OversizedTruncated", "OversizedDamaged"}, []string{headMarker, tailMarker, nestedVisible, afterMarker}},
		{"codex", codexLines, []string{"OversizedMixedCompaction", "OversizedMixedDeveloper"}, []string{"OversizedMixedVisible"}},
	} {
		t.Run(tc.format, func(t *testing.T) {
			path := writeTempJSONL(t, tc.format+".jsonl", tc.lines)
			candidate := sessionIndexCandidate{
				SessionKey: "oversized:" + tc.format, SessionID: "oversized-" + tc.format,
				Kind: tc.format, Format: tc.format, SourceType: "pane", PaneID: "oversized-" + tc.format,
				Path: path, Ordinary: true,
			}
			if _, err := srv.getSessionIndexer().indexSessionCandidate(ctx, sp.db, candidate, 0, false, srv); err != nil {
				t.Fatal(err)
			}
			var afterOffset int64
			for _, line := range tc.lines[:len(tc.lines)-1] {
				afterOffset += int64(len(line) + 1)
			}
			check := func(query string, want int) {
				t.Helper()
				single, err := searchTranscriptFile(ctx, path, tc.format, true, transcriptSearchRequest{Query: query, CaseSensitive: true})
				if err != nil || len(single.Hits) != want {
					t.Fatalf("%q single: got %d, want %d, err=%v", query, len(single.Hits), want, err)
				}
				cross, err := srv.SearchSessions(ctx, sessionSearchRequest{Query: query, CaseSensitive: true, Session: candidate.SessionKey})
				if err != nil || len(cross.Results) != want {
					t.Fatalf("%q cross: got %d, want %d, err=%v", query, len(cross.Results), want, err)
				}
				if query == afterMarker && (single.Hits[0].Loc.At != afterOffset || cross.Results[0].Loc.At != afterOffset) {
					t.Fatalf("%q offset: single=%d cross=%d, want %d", query, single.Hits[0].Loc.At, cross.Results[0].Loc.At, afterOffset)
				}
			}
			for _, query := range tc.misses {
				check(query, 0)
			}
			for _, query := range tc.hits {
				check(query, 1)
			}
		})
	}
}

func TestSessionSearchOversizedEscapedLinesAdvanceSQLite(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	ctx := context.Background()
	escapedChunk := strings.Repeat("a", 62) + `\n`
	body := strings.Repeat(escapedChunk, (10<<20)/len(escapedChunk))
	budgets := []time.Duration{searchSessionBgSliceBudget, searchSessionQuickSyncBudget, searchSessionQuickSyncBudget}
	var lines []string
	var total int64
	ends := map[int64]int{}
	for i := range len(budgets) + 1 {
		line := fmt.Sprintf(`{"type":"user","message":{"content":"oversized escaped line %d %s"}}`, i, body)
		lines = append(lines, line)
		total += int64(len(line) + 1)
		ends[total] = len(lines)
	}
	path := writeTempJSONL(t, "oversized-escaped.jsonl", lines)
	candidate := sessionIndexCandidate{
		SessionKey: "oversized-escaped", SessionID: "oversized-escaped", Kind: "claude",
		Format: "claude", SourceType: "pane", PaneID: "oversized-escaped", Path: path, Ordinary: true,
	}
	var offset int64
	for _, budget := range budgets {
		if offset == total {
			break
		}
		start := time.Now()
		_, err := srv.getSessionIndexer().indexSessionCandidate(ctx, sp.db, candidate, budget, false, srv)
		if err != nil && !errors.Is(err, errSessionIndexYielded) {
			t.Fatalf("index with %v: %v", budget, err)
		}
		state, ok, err := loadSessionSearchState(sp.db, candidate.SessionKey)
		if err != nil || !ok {
			t.Fatalf("load index state: ok=%t err=%v", ok, err)
		}
		t.Logf("budget %v, elapsed %v, offset %d -> %d, docs %d", budget, time.Since(start), offset, state.IndexedOffset, state.DocCount)
		if count, boundary := ends[state.IndexedOffset]; state.IndexedOffset <= offset || !boundary || state.DocCount != count {
			t.Fatalf("index did not commit the matching complete lines: offset=%d previous=%d docs=%d", state.IndexedOffset, offset, state.DocCount)
		}
		offset = state.IndexedOffset
	}
	// Exercise a deterministic timeout even if faster hosts finish all records
	// under the normal budgets. Only the first oversized line may be committed.
	forced := candidate
	forced.SessionKey += "-forced"
	forced.SessionID += "-forced"
	forced.PaneID += "-forced"
	forced.Path = writeTempJSONL(t, "oversized-forced.jsonl", lines[:2])
	_, err := srv.getSessionIndexer().indexSessionCandidate(ctx, sp.db, forced, time.Nanosecond, false, srv)
	if !errors.Is(err, errSessionIndexYielded) {
		t.Fatalf("expected forced yield, got %v", err)
	}
	forcedState, ok, err := loadSessionSearchState(sp.db, forced.SessionKey)
	wantOffset := int64(len(lines[0]) + 1)
	if err != nil || !ok || forcedState.IndexedOffset != wantOffset || forcedState.DocCount != 1 {
		t.Fatalf("forced yield: offset=%d, want %d, docs=%d, ok=%t, err=%v", forcedState.IndexedOffset, wantOffset, forcedState.DocCount, ok, err)
	}

	if _, err := srv.getSessionIndexer().indexSessionCandidate(ctx, sp.db, candidate, 0, false, srv); err != nil {
		t.Fatal(err)
	}
	state, ok, err := loadSessionSearchState(sp.db, candidate.SessionKey)
	if err != nil || !ok || state.IndexedOffset != total || state.DocCount != len(lines) {
		t.Fatalf("resume did not reach EOF: ok=%t offset=%d of %d, docs=%d of %d, err=%v", ok, state.IndexedOffset, total, state.DocCount, len(lines), err)
	}
}
