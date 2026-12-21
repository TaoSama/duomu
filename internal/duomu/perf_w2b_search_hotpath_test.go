package duomu

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func TestSearchSessionsDoesNotBlockOnSlowRemoteHerdr(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	f := newFakeHerdr(t)
	h := newHerdr("", "hub", t.TempDir())
	h.local.conn.dial = f.dial
	srv.herdr = h

	var slowDials atomic.Int32
	addOnlineRemoteMachine(srv.herdr, "slow-peer", t.TempDir(), func(ctx context.Context) (net.Conn, error) {
		slowDials.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	})

	// Seed one already-indexed session in SQLite.
	now := time.Now()
	p := writeTempJSONL(t, "indexed.jsonl", []string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"preindexed_fast_path_token_42"}}`, now.UTC().Format(time.RFC3339)),
	})
	idx := srv.getSessionIndexer()
	cand := sessionIndexCandidate{
		SessionKey: "local:claude:sess-fast",
		Kind:       "claude",
		SessionID:  "sess-fast",
		SourceType: "history",
		HistoryID:  "h-fast",
		Title:      "Fast Indexed Session",
		Cwd:        "/tmp/project-fast",
		Path:       p,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     now.UnixMilli(),
	}
	if n, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false); err != nil || n == 0 {
		t.Fatalf("seed index: n=%d err=%v", n, err)
	}

	// Both opening the panel (empty query) and querying an already-indexed term
	// must return immediately without waiting on slow remote nodes.
	for _, q := range []string{"", "preindexed_fast_path_token_42"} {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		start := time.Now()
		res, err := srv.SearchSessions(ctx, sessionSearchRequest{Query: q})
		elapsed := time.Since(start)
		cancel()
		if err != nil {
			t.Fatalf("SearchSessions(q=%q) failed after %v: %v", q, elapsed, err)
		}
		if elapsed > 250*time.Millisecond {
			t.Fatalf("SearchSessions(q=%q) took %v (blocked on discovery/remote herdr)", q, elapsed)
		}
		if q != "" && len(res.Results) != 1 {
			t.Fatalf("SearchSessions(q=%q) hits = %d, want 1", q, len(res.Results))
		}
	}
	if dials := slowDials.Load(); dials != 0 {
		t.Fatalf("SearchSessions dialed unrelated remote machine %d times (want 0)", dials)
	}
}

func TestCompressedCodexYieldDoesNotSkipTail(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()

	zstPath := filepath.Join(t.TempDir(), "rollout-2026-12-21T00-00-00-sess-zst.jsonl.zst")
	f, err := os.Create(zstPath)
	if err != nil {
		t.Fatal(err)
	}
	zw, err := zstd.NewWriter(f)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for i := 0; i < 40; i++ {
		line := fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"compressed_turn_%02d"}]}}`, now, i)
		if _, err := zw.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	tailLine := fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"compressed_tail_unique_marker_99"}]}}`, now)
	if _, err := zw.Write([]byte(tailLine + "\n")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	cand := sessionIndexCandidate{
		SessionKey: "local:codex:sess-zst",
		Kind:       "codex",
		SessionID:  "sess-zst",
		SourceType: "history",
		HistoryID:  "h-zst",
		Title:      "Compressed Codex Session",
		Cwd:        "/tmp/project-zst",
		Path:       zstPath,
		Format:     "codex",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}

	// Simulate first pass yielding after committing a partial batch (positive offset).
	// Hold foreground busy so indexSessionCandidate yields mid-scan with positive reachedOffset.
	_, err = idx.indexSessionCandidate(context.Background(), sp.db, cand, time.Nanosecond, false)
	if err != errSessionIndexYielded {
		t.Fatalf("first compressed pass err = %v, want errSessionIndexYielded", err)
	}

	// Second pass with full budget must NOT treat the yielded compressed file as up-to-date.
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false); err != nil {
		t.Fatalf("second compressed pass err = %v", err)
	}

	res, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "compressed_tail_unique_marker_99"})
	if err != nil {
		t.Fatalf("SearchSessions compressed tail: %v", err)
	}
	if len(res.Results) != 1 {
		t.Fatalf("compressed codex tail skipped after yield: got %d hits, want 1", len(res.Results))
	}
}

func TestSearchScopedDoesNotBlockThreeSecondsOnSlowBackfill(t *testing.T) {
	_, sp := newTestSessionSearchServer(t)
	sp.mu.Lock()
	sp.addEntryLocked("user", mainThread, "already_indexed_fast_entry_77", "", "")
	sp.mu.Unlock()
	sp.syncPendingSearchDocs()

	// Simulate a slow cold backfill still in progress.
	stalled := make(chan struct{})
	sp.searchBackfillFirstDone = stalled

	start := time.Now()
	res, err := sp.SearchScoped(mainThread, "already_indexed_fast_entry_77", 10, searchScopeChat, "")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("SearchScoped: %v", err)
	}
	if len(res.Results) != 1 {
		t.Fatalf("SearchScoped hits = %d, want 1", len(res.Results))
	}
	if elapsed > 400*time.Millisecond {
		t.Fatalf("SearchScoped blocked %v waiting on slow cold backfill (want <400ms)", elapsed)
	}
}

// P1-5: Long compressed Codex logs must make monotonic resumable progress
// across 40ms background slices (positive offset, non-shrinking indexed prefix)
// and migrate/rebuild legacy pre-upgrade compressed rows with positive offset.
func TestCompressedCodexIncrementalSlicesMonotonicAndLegacyUpgrade(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()

	zstPath := filepath.Join(t.TempDir(), "rollout-2026-12-21T01-00-00-sess-zst-big.jsonl.zst")
	f, err := os.Create(zstPath)
	if err != nil {
		t.Fatal(err)
	}
	zw, err := zstd.NewWriter(f)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	pad := strings.Repeat("alpha_beta_gamma_delta_", 100) // ~2.3 KB per record -> ~6 MB total
	const totalTurns = 2500
	for i := 0; i < totalTurns; i++ {
		line := fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"zst_big_turn_%04d %s"}]}}`, now, i, pad)
		if _, err := zw.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	cand := sessionIndexCandidate{
		SessionKey: "local:codex:sess-zst-big",
		Kind:       "codex",
		SessionID:  "sess-zst-big",
		SourceType: "history",
		HistoryID:  "h-zst-big",
		Title:      "Big Compressed Codex Session",
		Cwd:        "/tmp/project-zst-big",
		Path:       zstPath,
		Format:     "codex",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}

	// Run 3 production-budget (40ms) slices: offset must advance past 0 and
	// committed doc_count must be monotonically non-decreasing without losing
	// previously searchable records.
	var prevOffset int64
	var prevDocs int
	var firstTurnSeen bool
	for slice := 0; slice < 3; slice++ {
		_, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, searchSessionBgSliceBudget, false)
		if err != nil && err != errSessionIndexYielded {
			t.Fatalf("slice %d unexpected err: %v", slice, err)
		}
		row, ok, lerr := loadSessionSearchState(sp.db, cand.SessionKey)
		if lerr != nil || !ok {
			t.Fatalf("slice %d load state: ok=%v err=%v", slice, ok, lerr)
		}
		if row.DocCount < prevDocs {
			t.Fatalf("slice %d shrank indexed doc_count: %d -> %d", slice, prevDocs, row.DocCount)
		}
		if row.IndexedOffset < prevOffset {
			t.Fatalf("slice %d regressed indexed_offset: %d -> %d", slice, prevOffset, row.IndexedOffset)
		}
		if row.DocCount > 0 {
			firstTurnSeen = true
			res, serr := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "zst_big_turn_0000"})
			if serr != nil || len(res.Results) != 1 {
				t.Fatalf("slice %d lost early turn 0000: hits=%d err=%v", slice, len(res.Results), serr)
			}
		}
		prevOffset = row.IndexedOffset
		prevDocs = row.DocCount
	}
	if !firstTurnSeen || prevOffset <= 0 {
		t.Fatalf("after 3 production slices, expected positive resumable offset & docs, got offset=%d docs=%d", prevOffset, prevDocs)
	}

	// Finish remaining slices under normal budget (or full budget) and verify full coverage + upToDate.
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false); err != nil {
		t.Fatalf("finish compressed index: %v", err)
	}
	row, ok, err := loadSessionSearchState(sp.db, cand.SessionKey)
	if err != nil || !ok {
		t.Fatalf("load completed state: ok=%v err=%v", ok, err)
	}
	if row.DocCount != totalTurns {
		t.Fatalf("completed doc_count = %d, want %d", row.DocCount, totalTurns)
	}
	resTail, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "zst_big_turn_2499"})
	if err != nil || len(resTail.Results) != 1 {
		t.Fatalf("tail turn missing after completion: hits=%d err=%v", len(resTail.Results), err)
	}
	if added, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false); err != nil || added != 0 {
		t.Fatalf("subsequent call on completed compressed session: added=%d err=%v, want 0, nil", added, err)
	}

	// Part B: Simulate a legacy pre-upgrade DB row (positive indexed_offset,
	// default indexed_eof=0, truncated docs) — must NOT be treated as upToDate.
	if err := deleteSessionSearchDocs(sp.db, cand.SessionKey); err != nil {
		t.Fatalf("clear session docs: %v", err)
	}
	gen, err := sourceGeneration(cand.Path, cand.Format)
	if err != nil {
		t.Fatalf("sourceGeneration: %v", err)
	}
	pathHash := hashTranscriptPath(resolveTranscriptPath(cand.Path, cand.Format))
	if _, err := sp.db.Exec(`INSERT INTO search_session_state(
		session_key, machine, kind, session_id, source_type, history_id, title, cwd,
		path_hash, format, generation, indexed_offset, last_turn, doc_count, last_msg_at, updated_at
	) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		cand.SessionKey, "", cand.Kind, cand.SessionID, cand.SourceType, cand.HistoryID,
		cand.Title, cand.Cwd, pathHash, cand.Format, gen, 12345, 5, 5, cand.LastAt, time.Now().UnixMilli(),
	); err != nil {
		t.Fatalf("seed legacy state: %v", err)
	}

	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false); err != nil {
		t.Fatalf("legacy compressed rebuild: %v", err)
	}
	resLegacyTail, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "zst_big_turn_2499"})
	if err != nil || len(resLegacyTail.Results) != 1 {
		t.Fatalf("legacy positive-offset compressed row was falsely skipped as upToDate: tail hits=%d err=%v", len(resLegacyTail.Results), err)
	}
}
