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
	"testing/synctest"
	"time"

	"github.com/klauspost/compress/zstd"
)

// The limits below are on synctest's clock: it moves while the search waits for
// something, such as the remote that never answers, not while the computer is
// busy.
func TestSearchSessionsDoesNotBlockOnSlowRemoteHerdr(t *testing.T) {
	synctest.Test(t, testSearchSessionsDoesNotBlockOnSlowRemoteHerdr)
}

func testSearchSessionsDoesNotBlockOnSlowRemoteHerdr(t *testing.T) {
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

// P1-5 (R2): When a compressed Codex rollout exceeds codexCacheBudget (so every
// open decompresses afresh and takes longer than the 40ms indexing slice),
// normal slices must still advance past offset 0, and migrating a legacy
// positive-offset row (indexed_eof=0) must never wipe existing searchable FTS hits.
func TestCompressedCodexOversizedUnpackedReplayPreservesLegacyPrefixAndAdvances(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()

	origBudget := codexCacheBudget
	codexCacheBudget = 1 // force uncached replay (same path as >256 MiB rollouts)
	t.Cleanup(func() { codexCacheBudget = origBudget })

	zstPath := filepath.Join(t.TempDir(), "rollout-2026-12-21T02-00-00-sess-zst-uncached.jsonl.zst")
	f, err := os.Create(zstPath)
	if err != nil {
		t.Fatal(err)
	}
	zw, err := zstd.NewWriter(f)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	pad := strings.Repeat("uncached_codex_payload_", 160) // ~3.7 KB/line -> ~18 MB uncompressed so decode > 40ms
	const totalTurns = 5000
	for i := 0; i < totalTurns; i++ {
		line := fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"zst_uncached_turn_%04d %s"}]}}`, now, i, pad)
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
		SessionKey: "local:codex:sess-zst-uncached",
		Kind:       "codex",
		SessionID:  "sess-zst-uncached",
		SourceType: "history",
		HistoryID:  "h-zst-uncached",
		Title:      "Uncached Compressed Codex Session",
		Cwd:        "/tmp/project-zst-uncached",
		Path:       zstPath,
		Format:     "codex",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}

	// Part A: Fresh uncached zst under 40ms budget (even with tiny 20ms slice) must advance > 0.
	var prevOff int64
	var prevDocs int
	for slice := 0; slice < 3; slice++ {
		_, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 20*time.Millisecond, false)
		if err != nil && err != errSessionIndexYielded {
			t.Fatalf("uncached slice %d unexpected err: %v", slice, err)
		}
		row, ok, lerr := loadSessionSearchState(sp.db, cand.SessionKey)
		if lerr != nil || !ok {
			t.Fatalf("uncached slice %d load state: ok=%v err=%v", slice, ok, lerr)
		}
		if row.IndexedOffset <= prevOff || row.DocCount <= prevDocs {
			t.Fatalf("uncached slice %d failed to advance: offset %d->%d docs %d->%d eof=%d",
				slice, prevOff, row.IndexedOffset, prevDocs, row.DocCount, row.IndexedEOF)
		}
		prevOff, prevDocs = row.IndexedOffset, row.DocCount
	}

	// Part B: Legacy pre-upgrade row (positive offset 5747, indexed_eof=0) with 1
	// existing searchable FTS doc must NEVER drop hits from 1 -> 0 on first migration slice.
	if err := deleteSessionSearchDocs(sp.db, cand.SessionKey); err != nil {
		t.Fatalf("clear session docs: %v", err)
	}
	gen, err := sourceGeneration(cand.Path, cand.Format)
	if err != nil {
		t.Fatalf("sourceGeneration: %v", err)
	}
	pathHash := hashTranscriptPath(resolveTranscriptPath(cand.Path, cand.Format))
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	legacyDoc := searchDoc{
		DocID:     fmt.Sprintf("%s%s:0:0", searchSessionDocPrefix, cand.SessionKey),
		Kind:      searchKindSessionTurn,
		Title:     cand.Title,
		Body:      "legacy_searchable_prefix_marker_888",
		Meta:      "user",
		RouteJSON: fmt.Sprintf(`{"scope":"session","session_key":%q,"source_type":"history","kind":"codex","role":"user","turn":1}`, cand.SessionKey),
		TS:        cand.LastAt,
	}.withHash()
	if _, err := upsertSearchDocCounted(tx, legacyDoc); err != nil {
		tx.Rollback()
		t.Fatalf("seed legacy doc: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO search_session_state(
		session_key, machine, kind, session_id, source_type, history_id, title, cwd,
		path_hash, format, generation, indexed_offset, last_turn, doc_count, last_msg_at, updated_at, indexed_eof
	) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0)`,
		cand.SessionKey, "", cand.Kind, cand.SessionID, cand.SourceType, cand.HistoryID,
		cand.Title, cand.Cwd, pathHash, cand.Format, gen, 5747, 1, 1, cand.LastAt, time.Now().UnixMilli(),
	); err != nil {
		tx.Rollback()
		t.Fatalf("seed legacy row: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Even with a 1ns forced-yield slice, existing FTS hit MUST stay 1 (never wiped to 0!).
	_, _ = idx.indexSessionCandidate(context.Background(), sp.db, cand, time.Nanosecond, false)
	resAfter1ns, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "legacy_searchable_prefix_marker_888"})
	if err != nil || len(resAfter1ns.Results) != 1 {
		t.Fatalf("legacy FTS prefix wiped after 1ns migration yield: hits=%d err=%v", len(resAfter1ns.Results), err)
	}
	rowAfter1ns, ok, err := loadSessionSearchState(sp.db, cand.SessionKey)
	if err != nil || !ok || rowAfter1ns.IndexedOffset != 5747 {
		t.Fatalf("legacy offset regressed after 0-progress yield: ok=%v err=%v offset=%d want 5747", ok, err, rowAfter1ns.IndexedOffset)
	}

	// And a normal 20ms migration slice must preserve searchable hits (turn 0000 & prefix) while advancing > 0!
	_, err = idx.indexSessionCandidate(context.Background(), sp.db, cand, 20*time.Millisecond, false)
	if err != nil && err != errSessionIndexYielded {
		t.Fatalf("legacy 20ms migration slice err: %v", err)
	}
	rowAfterMig, ok, err := loadSessionSearchState(sp.db, cand.SessionKey)
	if err != nil || !ok || rowAfterMig.IndexedOffset <= 0 || rowAfterMig.DocCount < 1 {
		t.Fatalf("legacy 20ms migration slice did not advance: ok=%v err=%v offset=%d docs=%d",
			ok, err, rowAfterMig.IndexedOffset, rowAfterMig.DocCount)
	}
	resTurn0, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "zst_uncached_turn_0000"})
	if err != nil || len(resTurn0.Results) != 1 {
		t.Fatalf("turn 0000 not searchable after legacy migration slice: hits=%d err=%v", len(resTurn0.Results), err)
	}
}

// P1-5 tail (R3): When a compressed Codex rollout starts with a huge non-indexed
// oversized record (e.g. >8 MiB session_meta), yielding right after that record
// still made real byte progress (reachedOffset > startOffset) even though 0 docs
// were emitted. The indexer must commit that safe byte checkpoint while keeping
// existing legacy FTS docs intact, so the next slice seeks past it and indexes
// the trailing user turns instead of re-scanning from 0 forever.
func TestCompressedCodexOversizedNonIndexedFirstRecordAdvancesCheckpointAndPreservesLegacyFTS(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()

	origBudget := codexCacheBudget
	codexCacheBudget = 1 // force uncached replay (same path as >256 MiB rollouts)
	t.Cleanup(func() { codexCacheBudget = origBudget })

	zstPath := filepath.Join(t.TempDir(), "rollout-2026-12-21T03-00-00-sess-zst-meta.jsonl.zst")
	f, err := os.Create(zstPath)
	if err != nil {
		t.Fatal(err)
	}
	zw, err := zstd.NewWriter(f)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	metaLine := fmt.Sprintf(`{"type":"session_meta","timestamp":%q,"payload":{"id":"sess-zst-meta","blob":"%s"}}`, now, strings.Repeat("m", (9<<20))) + "\n"
	turn1Line := fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"zst_after_oversized_meta_turn_001"}]}}`, now) + "\n"
	turn2Line := fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"zst_after_oversized_meta_turn_002"}]}}`, now) + "\n"
	for _, s := range []string{metaLine, turn1Line, turn2Line} {
		if _, err := zw.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	offsetAfterMeta := int64(len(metaLine))
	offsetAfterTurn1 := offsetAfterMeta + int64(len(turn1Line))

	cand := sessionIndexCandidate{
		SessionKey: "local:codex:sess-zst-meta",
		Kind:       "codex",
		SessionID:  "sess-zst-meta",
		SourceType: "history",
		HistoryID:  "h-zst-meta",
		Title:      "Oversized Meta Compressed Codex",
		Cwd:        "/tmp/project-zst-meta",
		Path:       zstPath,
		Format:     "codex",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}

	// Seed a legacy pre-upgrade row (indexed_eof=0, positive offset past turn 1)
	// with 1 real matching FTS document for turn 1.
	gen, err := sourceGeneration(cand.Path, cand.Format)
	if err != nil {
		t.Fatalf("sourceGeneration: %v", err)
	}
	pathHash := hashTranscriptPath(resolveTranscriptPath(cand.Path, cand.Format))
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	legacyDoc := searchDoc{
		DocID:     fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, cand.SessionKey, offsetAfterMeta),
		Kind:      searchKindSessionTurn,
		Title:     cand.Title,
		Body:      "zst_after_oversized_meta_turn_001",
		Meta:      "user",
		RouteJSON: fmt.Sprintf(`{"scope":"session","session_key":%q,"source_type":"history","kind":"codex","role":"user","turn":1}`, cand.SessionKey),
		TS:        cand.LastAt,
	}.withHash()
	if _, err := upsertSearchDocCounted(tx, legacyDoc); err != nil {
		tx.Rollback()
		t.Fatalf("seed legacy doc: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO search_session_state(
		session_key, machine, kind, session_id, source_type, history_id, title, cwd,
		path_hash, format, generation, indexed_offset, last_turn, doc_count, last_msg_at, updated_at, indexed_eof
	) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0)`,
		cand.SessionKey, "", cand.Kind, cand.SessionID, cand.SourceType, cand.HistoryID,
		cand.Title, cand.Cwd, pathHash, cand.Format, gen, offsetAfterTurn1, 1, 1, cand.LastAt, time.Now().UnixMilli(),
	); err != nil {
		tx.Rollback()
		t.Fatalf("seed legacy row: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Slice 1: yields right after skipping the 9 MiB non-indexed session_meta (0 docs emitted).
	// Must commit the safe byte checkpoint (offsetAfterMeta, indexed_eof=1) AND keep legacy FTS hit=1!
	_, err = idx.indexSessionCandidate(context.Background(), sp.db, cand, time.Nanosecond, false)
	if err != errSessionIndexYielded {
		t.Fatalf("slice 1 err = %v, want errSessionIndexYielded", err)
	}
	row1, ok, err := loadSessionSearchState(sp.db, cand.SessionKey)
	if err != nil || !ok {
		t.Fatalf("slice 1 load state: ok=%v err=%v", ok, err)
	}
	if row1.IndexedOffset != offsetAfterMeta || row1.IndexedEOF != searchSessionEOFPartial {
		t.Fatalf("slice 1 failed to commit byte checkpoint past oversized non-indexed record: offset=%d (want %d) eof=%d (want %d)",
			row1.IndexedOffset, offsetAfterMeta, row1.IndexedEOF, searchSessionEOFPartial)
	}
	res1, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "zst_after_oversized_meta_turn_001"})
	if err != nil || len(res1.Results) != 1 {
		t.Fatalf("slice 1 wiped legacy FTS hit: hits=%d err=%v", len(res1.Results), err)
	}

	// Slice 2: normal 40ms slice resumes from offsetAfterMeta (skipping the 9 MiB meta),
	// completes to EOF, and makes both turns searchable with accurate doc_count=2.
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, searchSessionBgSliceBudget, false); err != nil {
		t.Fatalf("slice 2 err = %v, want nil (EOF)", err)
	}
	row2, ok, err := loadSessionSearchState(sp.db, cand.SessionKey)
	if err != nil || !ok {
		t.Fatalf("slice 2 load state: ok=%v err=%v", ok, err)
	}
	if row2.IndexedEOF != searchSessionEOFComplete || row2.DocCount != 2 {
		t.Fatalf("slice 2 final state: eof=%d (want %d) docs=%d (want 2)",
			row2.IndexedEOF, searchSessionEOFComplete, row2.DocCount)
	}
	for _, q := range []string{"zst_after_oversized_meta_turn_001", "zst_after_oversized_meta_turn_002"} {
		res, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: q})
		if err != nil || len(res.Results) != 1 {
			t.Fatalf("slice 2 missing %s: hits=%d err=%v", q, len(res.Results), err)
		}
	}
}
