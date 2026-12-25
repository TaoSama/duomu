package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func explainQueryPlan(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN %q: %v", query, err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, " | ")
}

func TestBrowseSearchQueryPlansUseCompositeIndexesWithoutTempSort(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	t.Cleanup(func() { srv.stopSessionSearchIndexer() })

	baseTS := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC).UnixMilli()
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for sIdx := 0; sIdx < 4; sIdx++ {
		sessID := fmt.Sprintf("11111111-1111-4111-8111-00000000000%d", sIdx+1)
		sk := sessionKey("", "claude", sessID)
		for turn := 1; turn <= 5; turn++ {
			ts := baseTS + int64(sIdx*100+turn)*1000
			docID := fmt.Sprintf("session:%s:%06d", sk, turn)
			rt, _ := json.Marshal(sessionSearchRoute{
				SessionKey: sk,
				SourceType: "history",
				Machine:    "",
				Kind:       "claude",
				Session:    sessID,
				Title:      fmt.Sprintf("Session %d", sIdx+1),
				Role:       "assistant",
				Turn:       turn,
				At:         ts,
				MsgTS:      ts,
				TurnFP:     fmt.Sprintf("fp-%d-%d", sIdx, turn),
			})
			if _, err := tx.Exec(
				`INSERT INTO search_docs(doc_id,kind,title,body,meta,route_json,ts,boost,hash) VALUES(?,?,?,?,?,?,?,?,?)`,
				docID, "session_turn", fmt.Sprintf("Session %d", sIdx+1),
				fmt.Sprintf("turn %d content for session %d", turn, sIdx+1),
				"", string(rt), ts, 0, fmt.Sprintf("h-%d-%d", sIdx, turn),
			); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tx.Exec(
			`INSERT INTO search_session_state(session_key,machine,kind,session_id,source_type,title,doc_count,last_msg_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
			sk, "", "claude", sessID, "history", fmt.Sprintf("Session %d", sIdx+1), 5, baseTS+int64(sIdx*100+5)*1000, baseTS,
		); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// 1. Initial browse page must use search_docs_kind_ts_doc with zero TEMP B-TREE.
	planInitial := explainQueryPlan(t, sp.db,
		`SELECT d.doc_id,d.kind,d.title,d.body,d.meta,d.route_json,d.ts,d.boost,0.0 AS rank FROM search_docs d WHERE 1=1 AND d.kind = 'session_turn' AND COALESCE(json_extract(d.route_json, '$.machine'), '') = '' ORDER BY d.ts DESC, d.doc_id DESC LIMIT 21`,
	)
	if !strings.Contains(planInitial, "search_docs_kind_ts_doc") || strings.Contains(planInitial, "TEMP B-TREE") {
		t.Fatalf("initial browse plan must use search_docs_kind_ts_doc without temp sort; got: %s", planInitial)
	}

	// 2. Keyset browse page must use search_docs_kind_ts_doc with zero TEMP B-TREE.
	planKeyset := explainQueryPlan(t, sp.db,
		`SELECT d.doc_id,d.kind,d.title,d.body,d.meta,d.route_json,d.ts,d.boost,0.0 AS rank FROM search_docs d WHERE 1=1 AND d.kind = 'session_turn' AND COALESCE(json_extract(d.route_json, '$.machine'), '') = '' AND d.ts <= ? AND (d.ts < ? OR d.doc_id < ?) ORDER BY d.ts DESC, d.doc_id DESC LIMIT 21`,
		baseTS+305000, baseTS+305000, "session:z",
	)
	if !strings.Contains(planKeyset, "search_docs_kind_ts_doc") || strings.Contains(planKeyset, "TEMP B-TREE") {
		t.Fatalf("keyset browse plan must use search_docs_kind_ts_doc without temp sort; got: %s", planKeyset)
	}

	// 3. Browse GROUP BY session counts must use search_docs_session_browse without TEMP B-TREE.
	planGroup := explainQueryPlan(t, sp.db,
		`SELECT COALESCE(json_extract(d.route_json,'$.kind'),''), COALESCE(json_extract(d.route_json,'$.session'),''), COALESCE(json_extract(d.route_json,'$.session_key'),''), COUNT(*) FROM search_docs d WHERE 1=1 AND d.kind = 'session_turn' AND COALESCE(json_extract(d.route_json, '$.machine'), '') = '' GROUP BY 1, 2, 3`,
	)
	if !strings.Contains(planGroup, "search_docs_session_browse") || strings.Contains(planGroup, "TEMP B-TREE") {
		t.Fatalf("browse GROUP BY plan must use search_docs_session_browse without temp b-tree; got: %s", planGroup)
	}

	// 4. Single-node browse COUNT(*)/COUNT(DISTINCT) must use search_docs_session_browse.
	planCount := explainQueryPlan(t, sp.db,
		`SELECT COUNT(*), COUNT(DISTINCT COALESCE(json_extract(d.route_json, '$.session_key'), '')) FROM search_docs d WHERE 1=1 AND d.kind = 'session_turn' AND COALESCE(json_extract(d.route_json, '$.machine'), '') = ''`,
	)
	if !strings.Contains(planCount, "search_docs_session_browse") {
		t.Fatalf("browse count plan must use search_docs_session_browse; got: %s", planCount)
	}

	// 5. Functional parity: paginated browse returns all 20 rows newest-first with exact counts.
	seen := map[string]bool{}
	var after *searchKeysetBound
	var prevAt int64 = 1<<62 - 1
	for page := 0; page < 5; page++ {
		r, err := srv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Browse: true, Limit: 7}, localSearchOptions{
			IncludeMeta: true,
			After:       after,
		})
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		if r.Total != 20 || r.Coverage.MatchedSessions != 4 || len(r.MatchedSessionCounts) != 4 {
			t.Fatalf("page %d counts = total:%d matched:%d map:%d; want 20/4/4", page, r.Total, r.Coverage.MatchedSessions, len(r.MatchedSessionCounts))
		}
		for i, h := range r.Results {
			if seen[h.DocID] {
				t.Fatalf("page %d duplicate doc %s", page, h.DocID)
			}
			seen[h.DocID] = true
			if h.At > prevAt {
				t.Fatalf("page %d row %d out of order: %d > %d", page, i, h.At, prevAt)
			}
			prevAt = h.At
		}
		if !r.HasMore {
			break
		}
		last := r.Results[len(r.Results)-1]
		after = &searchKeysetBound{At: last.At, DocID: r.RawDocIDs[len(r.RawDocIDs)-1]}
	}
	if len(seen) != 20 {
		t.Fatalf("collected %d unique browse docs, want 20", len(seen))
	}

	// Single-node (IncludeMeta: false) also reports exact total and matched sessions.
	noMeta, err := srv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Browse: true, Limit: 5}, localSearchOptions{IncludeMeta: false})
	if err != nil {
		t.Fatal(err)
	}
	if noMeta.Total != 20 || noMeta.Coverage.MatchedSessions != 4 || len(noMeta.Results) != 5 || !noMeta.HasMore {
		t.Fatalf("noMeta browse unexpected: total=%d matched=%d len=%d hasMore=%v", noMeta.Total, noMeta.Coverage.MatchedSessions, len(noMeta.Results), noMeta.HasMore)
	}
}

type capturedSQLQuery struct {
	query string
	args  []any
}

type recordingSQLiteConnector struct {
	base driver.Driver
	dsn  string
	mu   sync.Mutex
	logs []capturedSQLQuery
}

func (c *recordingSQLiteConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.base.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &recordingSQLiteConn{Conn: conn, rec: c}, nil
}

func (c *recordingSQLiteConnector) Driver() driver.Driver { return c.base }

func (c *recordingSQLiteConnector) reset() {
	c.mu.Lock()
	c.logs = nil
	c.mu.Unlock()
}

func (c *recordingSQLiteConnector) snapshot() []capturedSQLQuery {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]capturedSQLQuery, len(c.logs))
	copy(out, c.logs)
	return out
}

func (c *recordingSQLiteConnector) record(query string, args []driver.NamedValue) {
	vals := make([]any, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	c.mu.Lock()
	c.logs = append(c.logs, capturedSQLQuery{query: query, args: vals})
	c.mu.Unlock()
}

type recordingSQLiteConn struct {
	driver.Conn
	rec *recordingSQLiteConnector
}

func (c *recordingSQLiteConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.rec.record(query, args)
	if qc, ok := c.Conn.(driver.QueryerContext); ok {
		return qc.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *recordingSQLiteConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if ec, ok := c.Conn.(driver.ExecerContext); ok {
		return ec.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *recordingSQLiteConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if bt, ok := c.Conn.(driver.ConnBeginTx); ok {
		return bt.BeginTx(ctx, opts)
	}
	return c.Conn.Begin()
}

func TestSearchSessionBrowseRemoteNodeUsesCompositeIndexWithoutTempBTree(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), nodeSessionSearchDBFilename)
	rawDB, err := openNodeSearchDB(dbPath)
	if err != nil {
		t.Fatalf("openNodeSearchDB: %v", err)
	}
	t.Cleanup(func() { _ = rawDB.Close() })

	baseTS := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC).UnixMilli()
	var sessIDs []string
	tx, err := rawDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for sIdx := 0; sIdx < 4; sIdx++ {
		sessID := fmt.Sprintf("22222222-2222-4222-8222-00000000000%d", sIdx+1)
		sessIDs = append(sessIDs, sessID)
		sk := sessionKey("", "claude", sessID)
		for turn := 1; turn <= 5; turn++ {
			ts := baseTS + int64(sIdx*100+turn)*1000
			docID := fmt.Sprintf("session:%s:%06d", sk, turn)
			rt, _ := json.Marshal(sessionSearchRoute{
				Scope:      searchScopeSession,
				SessionKey: sk,
				SourceType: "history",
				Machine:    "",
				Kind:       "claude",
				Session:    sessID,
				Title:      fmt.Sprintf("Node Session %d", sIdx+1),
				Role:       "assistant",
				Turn:       turn,
				At:         ts,
				MsgTS:      ts,
				TurnFP:     fmt.Sprintf("node-fp-%d-%d", sIdx, turn),
			})
			if _, err := tx.Exec(
				`INSERT INTO search_docs(doc_id,kind,title,body,meta,route_json,ts,boost,hash) VALUES(?,?,?,?,?,?,?,?,?)`,
				docID, searchKindSessionTurn, fmt.Sprintf("Node Session %d", sIdx+1),
				fmt.Sprintf("node turn %d content for session %d", turn, sIdx+1),
				"", string(rt), ts, 0, fmt.Sprintf("nh-%d-%d", sIdx, turn),
			); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tx.Exec(
			`INSERT INTO search_session_state(session_key,machine,kind,session_id,source_type,title,doc_count,last_msg_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
			sk, "", "claude", sessID, "history", fmt.Sprintf("Node Session %d", sIdx+1), 5, baseTS+int64(sIdx*100+5)*1000, baseTS,
		); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	rec := &recordingSQLiteConnector{
		base: rawDB.Driver(),
		dsn:  "file:" + dbPath + "?_pragma=busy_timeout(5000)",
	}
	recDB := sql.OpenDB(rec)
	recDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = recDB.Close() })

	nodeSrv := &Server{
		node:            true,
		home:            t.TempDir(),
		sessionSearchDB: recDB,
	}
	t.Cleanup(func() { nodeSrv.stopSessionSearchIndexer() })

	// 1. Remote node empty-state browse (IncludeMeta: true) must hit
	// search_docs_session_browse for GROUP BY counts with zero TEMP B-TREE,
	// and search_docs_kind_ts_doc for newest-first page ordering.
	rec.reset()
	browseMeta, err := nodeSrv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Browse: true, Limit: 7}, localSearchOptions{
		IncludeMeta: true,
	})
	if err != nil {
		t.Fatalf("node browse (IncludeMeta=true): %v", err)
	}
	if browseMeta.Total != 20 || browseMeta.Coverage.MatchedSessions != 4 || len(browseMeta.MatchedSessionCounts) != 4 || len(browseMeta.Results) != 7 {
		t.Fatalf("node browse (IncludeMeta=true) unexpected counts: total=%d matched=%d map=%d results=%d",
			browseMeta.Total, browseMeta.Coverage.MatchedSessions, len(browseMeta.MatchedSessionCounts), len(browseMeta.Results))
	}
	sawGroupBy := false
	sawOrderBy := false
	for _, q := range rec.snapshot() {
		if !strings.Contains(q.query, "FROM search_docs") {
			continue
		}
		if strings.Contains(q.query, "GROUP BY") {
			sawGroupBy = true
			plan := explainQueryPlan(t, rawDB, q.query, q.args...)
			t.Logf("node browse GROUP BY plan: %s", plan)
			if !strings.Contains(plan, "search_docs_session_browse (kind=? AND <expr>=?)") || strings.Contains(plan, "TEMP B-TREE") {
				t.Errorf("node browse GROUP BY must use search_docs_session_browse (kind+machine) without TEMP B-TREE; got: %s", plan)
			}
		} else if strings.Contains(q.query, "ORDER BY d.ts DESC, d.doc_id DESC") {
			sawOrderBy = true
			plan := explainQueryPlan(t, rawDB, q.query, q.args...)
			t.Logf("node browse ORDER BY plan: %s", plan)
			if !strings.Contains(plan, "search_docs_kind_ts_doc") || strings.Contains(plan, "TEMP B-TREE") {
				t.Errorf("node browse ORDER BY must use search_docs_kind_ts_doc without TEMP B-TREE; got: %s", plan)
			}
		}
	}
	if !sawGroupBy {
		t.Fatalf("expected node browse (IncludeMeta=true) to run GROUP BY query on search_docs")
	}
	if !sawOrderBy {
		t.Fatalf("expected node browse (IncludeMeta=true) to run ORDER BY query on search_docs")
	}

	// 2. Remote node empty-state browse (IncludeMeta: false) COUNT(*)/COUNT(DISTINCT)
	// must bind the (kind, machine) prefix on search_docs_session_browse.
	rec.reset()
	browseNoMeta, err := nodeSrv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Browse: true, Limit: 5}, localSearchOptions{
		IncludeMeta: false,
	})
	if err != nil {
		t.Fatalf("node browse (IncludeMeta=false): %v", err)
	}
	if browseNoMeta.Total != 20 || browseNoMeta.Coverage.MatchedSessions != 4 || len(browseNoMeta.Results) != 5 {
		t.Fatalf("node browse (IncludeMeta=false) unexpected counts: total=%d matched=%d results=%d",
			browseNoMeta.Total, browseNoMeta.Coverage.MatchedSessions, len(browseNoMeta.Results))
	}
	sawCountDistinct := false
	for _, q := range rec.snapshot() {
		if strings.Contains(q.query, "FROM search_docs") && strings.Contains(q.query, "COUNT(DISTINCT") {
			sawCountDistinct = true
			plan := explainQueryPlan(t, rawDB, q.query, q.args...)
			t.Logf("node browse COUNT(DISTINCT) plan: %s", plan)
			if !strings.Contains(plan, "search_docs_session_browse (kind=? AND <expr>=?)") {
				t.Errorf("node browse COUNT(DISTINCT) must bind (kind, machine) on search_docs_session_browse; got: %s", plan)
			}
		}
	}
	if !sawCountDistinct {
		t.Fatalf("expected node browse (IncludeMeta=false) to run COUNT(DISTINCT) query on search_docs")
	}

	// 3. Remote node Phase 2 KeysOnly dedup query with single-session SessionsFilter
	// must bind all 4 leading columns (kind, machine, $.kind, $.session) on
	// search_docs_session_browse without TEMP B-TREE.
	rec.reset()
	singleKeysRes, err := nodeSrv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Browse: true}, localSearchOptions{
		KeysOnly:       true,
		SessionsFilter: []string{"claude|" + sessIDs[0]},
	})
	if err != nil {
		t.Fatalf("node KeysOnly (1 session): %v", err)
	}
	if len(singleKeysRes.TurnKeys) != 5 {
		t.Fatalf("node KeysOnly (1 session) returned %d turn keys, want 5", len(singleKeysRes.TurnKeys))
	}
	sawSingleKeysSelect := false
	for _, q := range rec.snapshot() {
		if !strings.Contains(q.query, "FROM search_docs") {
			continue
		}
		plan := explainQueryPlan(t, rawDB, q.query, q.args...)
		t.Logf("node KeysOnly (1 session) plan (%s): %s", strings.TrimSpace(strings.SplitN(q.query, "FROM", 2)[0]), plan)
		if strings.Contains(q.query, "SELECT d.route_json, d.body") {
			sawSingleKeysSelect = true
		}
		if !strings.Contains(plan, "search_docs_session_browse (kind=? AND <expr>=? AND <expr>=? AND <expr>=?)") || strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("node KeysOnly (1 session) must bind 4 columns on search_docs_session_browse without TEMP B-TREE; got: %s", plan)
		}
	}
	if !sawSingleKeysSelect {
		t.Fatalf("expected node KeysOnly (1 session) to run SELECT d.route_json, d.body query on search_docs")
	}

	// 4. Remote node Phase 2 KeysOnly dedup query with multi-session SessionsFilter
	// must hit search_docs_session_browse (binding machine prefix) without TEMP B-TREE.
	rec.reset()
	keysRes, err := nodeSrv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Browse: true}, localSearchOptions{
		KeysOnly:       true,
		SessionsFilter: []string{"claude|" + sessIDs[0], "claude|" + sessIDs[1]},
	})
	if err != nil {
		t.Fatalf("node KeysOnly (2 sessions): %v", err)
	}
	if len(keysRes.TurnKeys) != 10 {
		t.Fatalf("node KeysOnly (2 sessions) returned %d turn keys, want 10", len(keysRes.TurnKeys))
	}
	sawKeysSelect := false
	for _, q := range rec.snapshot() {
		if !strings.Contains(q.query, "FROM search_docs") {
			continue
		}
		plan := explainQueryPlan(t, rawDB, q.query, q.args...)
		t.Logf("node KeysOnly (2 sessions) plan (%s): %s", strings.TrimSpace(strings.SplitN(q.query, "FROM", 2)[0]), plan)
		if strings.Contains(q.query, "SELECT d.route_json, d.body") {
			sawKeysSelect = true
		}
		if !strings.Contains(plan, "search_docs_session_browse (kind=? AND <expr>=?") || strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("node KeysOnly (2 sessions) must use search_docs_session_browse (kind+machine) without TEMP B-TREE; got: %s", plan)
		}
	}
	if !sawKeysSelect {
		t.Fatalf("expected node KeysOnly (2 sessions) to run SELECT d.route_json, d.body query on search_docs")
	}
}

func TestSearchFanoutKeysOnlyBatchedAndGracefullyDegradesOverBudget(t *testing.T) {
	hubSrv, sp, hubHTTP := newR1TestHub(t)
	tok := addR1TestMachine(hubSrv, "m-sync", "node-sync", "tok-sync")

	baseTS := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC).UnixMilli()
	seedSynced := func(db *sql.DB, pathPrefix string) {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		for sIdx := 0; sIdx < 5; sIdx++ {
			id := fmt.Sprintf("99999999-9999-4999-8999-00000000000%d", sIdx+1)
			sk := sessionKey("", "claude", id)
			for turn := 1; turn <= 3; turn++ {
				ts := baseTS + int64(sIdx*10+turn)*60_000
				rt, _ := json.Marshal(sessionSearchRoute{
					Scope: searchScopeSession, SessionKey: sk, SessionRef: "#/h/" + lifecycleID(sk),
					SourceType: "history", HistoryID: lifecycleID(sk), Kind: "claude", Session: id,
					Title: fmt.Sprintf("Synced %d", sIdx+1), Cwd: pathPrefix + "/synced",
					At: int64(turn * 100), Role: "user", Turn: turn, MsgTS: ts,
					TurnFP: fmt.Sprintf("fp-sync-%d-%d", sIdx+1, turn),
				})
				if err := upsertSearchDoc(tx, searchDoc{
					DocID: fmt.Sprintf("%s%s:%s:%d:0", searchSessionDocPrefix, pathPrefix, sk, turn*100),
					Kind:  searchKindSessionTurn, Title: fmt.Sprintf("Synced %d", sIdx+1),
					Body:      fmt.Sprintf("synced_browse_token s%d t%d", sIdx+1, turn),
					RouteJSON: string(rt), TS: ts,
				}.withHash()); err != nil {
					tx.Rollback()
					t.Fatal(err)
				}
			}
			if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
				SessionKey: sk, Kind: "claude", SessionID: id, SourceType: "history",
				HistoryID: lifecycleID(sk), Title: fmt.Sprintf("Synced %d", sIdx+1), Cwd: pathPrefix + "/synced",
				DocCount: 3, LastMsgAt: baseTS + int64(sIdx*10+3)*60_000, UpdatedAt: baseTS + int64(sIdx*10+3)*60_000,
			}); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	seedSynced(sp.db, "hub")

	var keysOnlyCalls atomic.Int32
	var maxBatchMu sync.Mutex
	var maxBatchLen int
	var observedTiers []string
	_, stopNode := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-sync", "node-sync", tok, t.TempDir(), func(ns *Server) {
		seedSynced(ns.sessionSearchDB, "node")
	}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == nodeSessionSearchPath && req.Body != nil {
				bodyBytes, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
				var nr nodeSessionSearchRequest
				if json.Unmarshal(bodyBytes, &nr) == nil && nr.KeysOnly {
					keysOnlyCalls.Add(1)
					maxBatchMu.Lock()
					if len(nr.SessionsFilter) > maxBatchLen {
						maxBatchLen = len(nr.SessionsFilter)
					}
					observedTiers = append(observedTiers, nr.MatchTier)
					maxBatchMu.Unlock()
				}
			}
			next.ServeHTTP(w, req)
		})
	})
	defer stopNode()
	waitMachineSearchReady(t, hubSrv, "m-sync")

	origMaxTurns := searchSessionKeysOnlyMaxTurnsPerSource
	origMaxSess := searchSessionKeysOnlyMaxSessionsPerSource
	origBatch := searchSessionKeysOnlyBatchSessions
	origMaxKeys := searchSessionKeysOnlyMaxKeysPerCall
	t.Cleanup(func() {
		searchSessionKeysOnlyMaxTurnsPerSource = origMaxTurns
		searchSessionKeysOnlyMaxSessionsPerSource = origMaxSess
		searchSessionKeysOnlyBatchSessions = origBatch
		searchSessionKeysOnlyMaxKeysPerCall = origMaxKeys
	})

	t.Run("batched_within_budget_keeps_exact_counts", func(t *testing.T) {
		keysOnlyCalls.Store(0)
		maxBatchMu.Lock()
		maxBatchLen = 0
		observedTiers = nil
		maxBatchMu.Unlock()
		searchSessionKeysOnlyMaxTurnsPerSource = 100
		searchSessionKeysOnlyMaxSessionsPerSource = 20
		searchSessionKeysOnlyBatchSessions = 2
		searchSessionKeysOnlyMaxKeysPerCall = 100

		res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Browse: true, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 15 || len(res.Results) != 15 || res.Coverage.CountUncertain {
			t.Fatalf("within-budget browse = total:%d len:%d uncertain:%v; want 15/15/false", res.Total, len(res.Results), res.Coverage.CountUncertain)
		}
		if calls := keysOnlyCalls.Load(); calls != 3 {
			t.Fatalf("expected 3 batched KeysOnly RPCs for 5 sessions with batch=2, got %d", calls)
		}
		maxBatchMu.Lock()
		gotMaxBatch := maxBatchLen
		gotTiers := append([]string(nil), observedTiers...)
		maxBatchMu.Unlock()
		if gotMaxBatch > 2 {
			t.Fatalf("max SessionsFilter batch size = %d, want <= 2", gotMaxBatch)
		}
		for _, tier := range gotTiers {
			if tier != "browse" {
				t.Fatalf("browse KeysOnly batch MatchTier = %q, want browse", tier)
			}
		}

		// Non-browse query must forward the Phase 1 MatchTier ("fts_exact") on every batch.
		maxBatchMu.Lock()
		observedTiers = nil
		maxBatchMu.Unlock()
		qRes, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "synced_browse_token", Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if qRes.Total != 15 || len(qRes.Results) != 15 || qRes.Coverage.CountUncertain {
			t.Fatalf("within-budget query = total:%d len:%d uncertain:%v; want 15/15/false", qRes.Total, len(qRes.Results), qRes.Coverage.CountUncertain)
		}
		maxBatchMu.Lock()
		gotQueryTiers := append([]string(nil), observedTiers...)
		maxBatchMu.Unlock()
		if len(gotQueryTiers) != 3 {
			t.Fatalf("expected 3 batched query KeysOnly RPCs, got %d", len(gotQueryTiers))
		}
		for _, tier := range gotQueryTiers {
			if tier != "fts_exact" {
				t.Fatalf("query KeysOnly batch MatchTier = %q, want fts_exact", tier)
			}
		}
	})

	t.Run("over_turn_budget_skips_keysonly_and_dedups_pages_without_timeout", func(t *testing.T) {
		keysOnlyCalls.Store(0)
		searchSessionKeysOnlyMaxTurnsPerSource = 5 // 15 overlapping turns exceeds 5
		searchSessionKeysOnlyMaxSessionsPerSource = 64
		searchSessionKeysOnlyBatchSessions = 16
		searchSessionKeysOnlyMaxKeysPerCall = 5000

		seen := map[string]bool{}
		cursor := ""
		for page := 1; page <= 5; page++ {
			res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Browse: true, Limit: 6, Cursor: cursor})
			if err != nil {
				t.Fatalf("page %d: %v", page, err)
			}
			if !res.Coverage.CountUncertain {
				t.Fatalf("page %d: expected CountUncertain=true when KeysOnly budget skipped", page)
			}
			if res.Coverage.TimedOutMachines != 0 || res.Coverage.FailedMachines != 0 {
				t.Fatalf("page %d: healthy node must not be flagged timedOut/failed on budget degrade: %+v", page, res.Coverage)
			}
			for _, h := range res.Results {
				key := fmt.Sprintf("%s|%d|%s", h.Session, h.Turn, h.Snippet)
				if seen[key] {
					t.Fatalf("page %d duplicate hit %q across budget-degraded pages", page, key)
				}
				seen[key] = true
			}
			if !res.HasMore {
				break
			}
			cursor = res.NextCursor
		}
		if calls := keysOnlyCalls.Load(); calls != 0 {
			t.Fatalf("over-budget browse must skip remote KeysOnly RPCs, got %d calls", calls)
		}
		if len(seen) != 15 {
			t.Fatalf("collected %d unique turns across degraded pages, want 15", len(seen))
		}
	})

	t.Run("over_session_budget_skips_keysonly_cleanly", func(t *testing.T) {
		keysOnlyCalls.Store(0)
		searchSessionKeysOnlyMaxTurnsPerSource = 5000
		searchSessionKeysOnlyMaxSessionsPerSource = 3 // 5 overlapping sessions exceeds 3
		searchSessionKeysOnlyBatchSessions = 16
		searchSessionKeysOnlyMaxKeysPerCall = 5000

		res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Browse: true, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if calls := keysOnlyCalls.Load(); calls != 0 {
			t.Fatalf("over-session-budget browse must fire 0 KeysOnly RPCs, got %d", calls)
		}
		if !res.Coverage.CountUncertain || res.Coverage.TimedOutMachines != 0 || res.Coverage.FailedMachines != 0 {
			t.Fatalf("unexpected coverage on session-budget degrade: %+v", res.Coverage)
		}
		if len(res.Results) != 10 {
			t.Fatalf("got %d results, want 10", len(res.Results))
		}
	})

	t.Run("node_hard_cap_truncates_cleanly_without_marking_node_failed", func(t *testing.T) {
		keysOnlyCalls.Store(0)
		searchSessionKeysOnlyMaxTurnsPerSource = 5000
		searchSessionKeysOnlyMaxSessionsPerSource = 64
		searchSessionKeysOnlyBatchSessions = 16
		searchSessionKeysOnlyMaxKeysPerCall = 4 // 15 keys > 4 triggers node-side KeysTruncated

		res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Browse: true, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Coverage.CountUncertain || res.Coverage.TimedOutMachines != 0 || res.Coverage.FailedMachines != 0 {
			t.Fatalf("unexpected coverage on KeysTruncated degrade: %+v", res.Coverage)
		}
		if len(res.Results) != 10 {
			t.Fatalf("got %d results, want 10", len(res.Results))
		}
	})
}

func TestSearchKeysOnlyBatchPinsPhase1MatchTier(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	t.Cleanup(func() { srv.stopSessionSearchIndexer() })

	baseTS := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC).UnixMilli()
	sExact := "aaaaaaaa-1111-4111-8111-000000000001"
	sPrefix := "aaaaaaaa-1111-4111-8111-000000000002"
	seedTurn := func(tx *sql.Tx, sessID, body string, ts int64) {
		sk := sessionKey("", "claude", sessID)
		rt, _ := json.Marshal(sessionSearchRoute{
			Scope: searchScopeSession, SessionKey: sk, SessionRef: "#/h/" + lifecycleID(sk),
			SourceType: "history", HistoryID: lifecycleID(sk), Kind: "claude", Session: sessID,
			Title: "Tier Test", Cwd: "/proj/tier", At: 100, Role: "user", Turn: 1, MsgTS: ts,
			TurnFP: turnContentFingerprint("user", "", "", body),
		})
		if err := upsertSearchDoc(tx, searchDoc{
			DocID:     fmt.Sprintf("%s%s:100:0", searchSessionDocPrefix, sk),
			Kind:      searchKindSessionTurn,
			Title:     "Tier Test",
			Body:      body,
			RouteJSON: string(rt),
			TS:        ts,
		}.withHash()); err != nil {
			t.Fatal(err)
		}
		if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
			SessionKey: sk, Kind: "claude", SessionID: sessID, SourceType: "history",
			HistoryID: lifecycleID(sk), Title: "Tier Test", Cwd: "/proj/tier",
			DocCount: 1, LastMsgAt: ts, UpdatedAt: ts,
			TurnIDVer: searchSessionTurnIDVersion,
		}); err != nil {
			t.Fatal(err)
		}
	}

	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	seedTurn(tx, sExact, "alpha exact hit", baseTS+2000)
	seedTurn(tx, sPrefix, "alphabet prefix only hit", baseTS+1000)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Phase 1 picks fts_exact across the whole index (only sExact matches).
	phase1, err := srv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Query: "alpha", Limit: 10}, localSearchOptions{IncludeMeta: true})
	if err != nil {
		t.Fatal(err)
	}
	if phase1.MatchTier != "fts_exact" || phase1.Total != 1 {
		t.Fatalf("phase1 = tier:%q total:%d; want fts_exact/1", phase1.MatchTier, phase1.Total)
	}

	// Combined KeysOnly query over [sExact, sPrefix] returns 1 key (fts_exact).
	combined, err := srv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Query: "alpha"}, localSearchOptions{
		KeysOnly:       true,
		SessionsFilter: []string{"claude|" + sExact, "claude|" + sPrefix},
		MatchTier:      phase1.MatchTier,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(combined.TurnKeys) != 1 {
		t.Fatalf("combined KeysOnly returned %d keys, want 1", len(combined.TurnKeys))
	}

	// Split batches with pinned MatchTier MUST NOT fall back to fts_prefix on sPrefix.
	var splitKeys []string
	for _, sf := range []string{"claude|" + sExact, "claude|" + sPrefix} {
		r, err := srv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Query: "alpha"}, localSearchOptions{
			KeysOnly:       true,
			SessionsFilter: []string{sf},
			MatchTier:      phase1.MatchTier,
		})
		if err != nil {
			t.Fatal(err)
		}
		splitKeys = append(splitKeys, r.TurnKeys...)
	}
	if len(splitKeys) != 1 || splitKeys[0] != combined.TurnKeys[0] {
		t.Fatalf("pinned split KeysOnly = %v, want exact match with combined %v", splitKeys, combined.TurnKeys)
	}
}

func TestSearchFanoutBudgetDegradedPreservesDivergedV2TurnsUnderLegacyKey(t *testing.T) {
	hubSrv, sp, hubHTTP := newR1TestHub(t)
	tok := addR1TestMachine(hubSrv, "m-div", "node-div", "tok-div")

	baseTS := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC).UnixMilli()
	sharedUUID := "dddd8888-4444-4444-8444-000000000401"
	sk := sessionKey("", "claude", sharedUUID)
	sharedBody := "budget_div_tok identical clipped content"

	type turnSpec struct {
		docSuffix string
		turn      int
		at        int64
		ts        int64
		body      string
		fp        string
		msgTS     int64
	}
	seedTurns := func(db *sql.DB, specs []turnSpec, ver int) {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		var maxTS int64
		for _, spc := range specs {
			if spc.ts > maxTS {
				maxTS = spc.ts
			}
			rt, _ := json.Marshal(sessionSearchRoute{
				Scope: searchScopeSession, SessionKey: sk, SessionRef: "#/h/" + lifecycleID(sk),
				SourceType: "history", HistoryID: lifecycleID(sk), Kind: "claude", Session: sharedUUID,
				Title: "Diverged Session", Cwd: "/proj/div", At: spc.at, Role: "user", Turn: spc.turn,
				MsgTS: spc.msgTS, TurnFP: spc.fp,
			})
			if err := upsertSearchDoc(tx, searchDoc{
				DocID:     fmt.Sprintf("%s%s:%s", searchSessionDocPrefix, sk, spc.docSuffix),
				Kind:      searchKindSessionTurn,
				Title:     "Diverged Session",
				Body:      spc.body,
				RouteJSON: string(rt),
				TS:        spc.ts,
			}.withHash()); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
		}
		if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
			SessionKey: sk, Kind: "claude", SessionID: sharedUUID, SourceType: "history",
			HistoryID: lifecycleID(sk), Title: "Diverged Session", Cwd: "/proj/div",
			DocCount: len(specs), LastMsgAt: maxTS, UpdatedAt: maxTS,
			TurnIDVer: ver,
		}); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	// Build 11 distinct turns total:
	// - 8 identical v2 turns on both Hub and Node (turns 10..17, exact duplicates -> 8)
	// - 1 legacy v1 turn on Hub (turn 1, compat C, newest so emitted on page 1)
	// - 2 distinct-fingerprint v2 turns on Node sharing compat C (turn 1, fp1 on page 2, fp2 on page 3)
	// Total distinct turns = 8 + 1 + 2 = 11.
	var hubSpecs, nodeSpecs []turnSpec
	hubSpecs = append(hubSpecs, turnSpec{
		docSuffix: "100:0", turn: 1, at: 100, ts: baseTS + 99_000,
		body: sharedBody, fp: "", msgTS: 0,
	})
	for i := 0; i < 8; i++ {
		ts := baseTS + int64(80-i*5)*1000
		body := fmt.Sprintf("budget_div_tok shared_turn_%d", i+1)
		fp := turnContentFingerprint("user", "", "", body)
		spec := turnSpec{
			docSuffix: fmt.Sprintf("%d:0", (i+10)*100), turn: i + 10, at: int64((i + 10) * 100),
			ts: ts, body: body, fp: fp, msgTS: ts,
		}
		hubSpecs = append(hubSpecs, spec)
		nodeSpecs = append(nodeSpecs, spec)
	}
	nodeSpecs = append(nodeSpecs,
		turnSpec{
			docSuffix: "100:0", turn: 1, at: 100, ts: baseTS + 30_000,
			body: sharedBody, fp: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", msgTS: baseTS + 30_000,
		},
		turnSpec{
			docSuffix: "200:0", turn: 1, at: 200, ts: baseTS + 10_000,
			body: sharedBody, fp: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", msgTS: baseTS + 10_000,
		},
	)

	seedTurns(sp.db, hubSpecs, searchSessionTurnIDLegacy)
	_, stopNode := startRealSearchNode(t, hubHTTP.URL, "m-div", "node-div", tok, t.TempDir(), func(ns *Server) {
		seedTurns(ns.sessionSearchDB, nodeSpecs, searchSessionTurnIDVersion)
	})
	defer stopNode()
	waitMachineSearchReady(t, hubSrv, "m-div")

	origMaxTurns := searchSessionKeysOnlyMaxTurnsPerSource
	t.Cleanup(func() { searchSessionKeysOnlyMaxTurnsPerSource = origMaxTurns })

	walkAll := func(t *testing.T, maxTurns int) int {
		t.Helper()
		searchSessionKeysOnlyMaxTurnsPerSource = maxTurns
		var total []sessionSearchHit
		seenDoc := map[string]bool{}
		cursor := ""
		for page := 1; page <= 10; page++ {
			res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
				Browse: true, Limit: 3, Cursor: cursor,
			})
			if err != nil {
				t.Fatalf("maxTurns=%d page %d: %v", maxTurns, page, err)
			}
			for _, h := range res.Results {
				if seenDoc[h.DocID] {
					t.Fatalf("maxTurns=%d page %d duplicate doc %s", maxTurns, page, h.DocID)
				}
				seenDoc[h.DocID] = true
				total = append(total, h)
			}
			if !res.HasMore {
				break
			}
			cursor = res.NextCursor
		}
		return len(total)
	}

	gotWithin := walkAll(t, 100)
	gotDegraded := walkAll(t, 4) // triggers KeysOnly budget skip on both sources
	if gotWithin != 11 {
		t.Fatalf("within-budget walk = %d hits, want 11", gotWithin)
	}
	if gotDegraded != 11 {
		t.Fatalf("budget-degraded walk = %d hits, want 11 (legacy key must not suppress distinct v2 turns across pages)", gotDegraded)
	}
}

func TestSearchFanoutDegradedThenRecoveredKeysOnlyNeverDuplicatesLegacyKey(t *testing.T) {
	hubSrv, sp, hubHTTP := newR1TestHub(t)
	tokA := addR1TestMachine(hubSrv, "m-leg-a", "node-leg-a", "tok-leg-a")
	tokB := addR1TestMachine(hubSrv, "m-v2-b", "node-v2-b", "tok-v2-b")

	baseTS := time.Date(2026, 12, 24, 12, 30, 0, 0, time.UTC).UnixMilli()
	sharedUUID := "eeee9999-5555-4555-8555-000000000501"
	sk := sessionKey("", "claude", sharedUUID)
	sharedBody := "degraded_to_recovered_tok identical clipped body"

	type turnSpec struct {
		docSuffix string
		turn      int
		at        int64
		ts        int64
		body      string
		fp        string
		msgTS     int64
	}
	seedTurns := func(db *sql.DB, specs []turnSpec, ver int) {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		var maxTS int64
		for _, spc := range specs {
			if spc.ts > maxTS {
				maxTS = spc.ts
			}
			rt, _ := json.Marshal(sessionSearchRoute{
				Scope: searchScopeSession, SessionKey: sk, SessionRef: "#/h/" + lifecycleID(sk),
				SourceType: "history", HistoryID: lifecycleID(sk), Kind: "claude", Session: sharedUUID,
				Title: "Recovery Transition Session", Cwd: "/proj/rec-trans", At: spc.at, Role: "user", Turn: spc.turn,
				MsgTS: spc.msgTS, TurnFP: spc.fp,
			})
			if err := upsertSearchDoc(tx, searchDoc{
				DocID:     fmt.Sprintf("%s%s:%s", searchSessionDocPrefix, sk, spc.docSuffix),
				Kind:      searchKindSessionTurn,
				Title:     "Recovery Transition Session",
				Body:      spc.body,
				RouteJSON: string(rt),
				TS:        spc.ts,
			}.withHash()); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
		}
		if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
			SessionKey: sk, Kind: "claude", SessionID: sharedUUID, SourceType: "history",
			HistoryID: lifecycleID(sk), Title: "Recovery Transition Session", Cwd: "/proj/rec-trans",
			DocCount: len(specs), LastMsgAt: maxTS, UpdatedAt: maxTS,
			TurnIDVer: ver,
		}); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	// Hub (legacy) emits exact raw legacy turn on Page 1 (newest ts=baseTS+99s).
	// Node A (legacy) carries the EXACT same legacy turn key at an older ts=baseTS+5s
	// so it surfaces on Page 4 (limit=3).
	// Node B (v2) carries 8 shared v2 turns + 2 distinct-fingerprint v2 turns sharing
	// the legacy compat bucket (at baseTS+30s and baseTS+10s).
	// Total distinct turns = 8 shared + 1 legacy + 2 diverged v2 = 11.
	var hubSpecs, nodeASpecs, nodeBSpecs []turnSpec
	hubSpecs = append(hubSpecs, turnSpec{
		docSuffix: "100:0", turn: 1, at: 100, ts: baseTS + 99_000,
		body: sharedBody, fp: "", msgTS: 0,
	})
	nodeASpecs = append(nodeASpecs, turnSpec{
		docSuffix: "100:0", turn: 1, at: 100, ts: baseTS + 5_000,
		body: sharedBody, fp: "", msgTS: 0,
	})
	for i := 0; i < 8; i++ {
		ts := baseTS + int64(80-i*5)*1000
		body := fmt.Sprintf("degraded_to_recovered_tok shared_turn_%d", i+1)
		fp := turnContentFingerprint("user", "", "", body)
		spec := turnSpec{
			docSuffix: fmt.Sprintf("%d:0", (i+10)*100), turn: i + 10, at: int64((i + 10) * 100),
			ts: ts, body: body, fp: fp, msgTS: ts,
		}
		hubSpecs = append(hubSpecs, spec)
		nodeBSpecs = append(nodeBSpecs, spec)
	}
	// Hub carries an older legacy alias of the first shared v2 turn. Full
	// KeysOnly emits Node B's v2 key, but later pages may expose the alias.
	hubSpecs[1].ts, hubSpecs[1].fp, hubSpecs[1].msgTS = baseTS+7_000, "", 0
	nodeBSpecs = append(nodeBSpecs,
		turnSpec{
			docSuffix: "100:0", turn: 1, at: 100, ts: baseTS + 30_000,
			body: sharedBody, fp: "cccccccccccccccccccccccccccccccc", msgTS: baseTS + 30_000,
		},
		turnSpec{
			docSuffix: "200:0", turn: 1, at: 200, ts: baseTS + 10_000,
			body: sharedBody, fp: "dddddddddddddddddddddddddddddddd", msgTS: baseTS + 10_000,
		},
	)

	var failA atomic.Bool
	seedTurns(sp.db, hubSpecs, searchSessionTurnIDLegacy)
	_, stopA := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-leg-a", "node-leg-a", tokA, t.TempDir(), func(ns *Server) {
		seedTurns(ns.sessionSearchDB, nodeASpecs, searchSessionTurnIDLegacy)
	}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if failA.Load() && r.URL.Path == nodeSessionSearchPath {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node A down"})
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	defer stopA()
	_, stopB := startRealSearchNode(t, hubHTTP.URL, "m-v2-b", "node-v2-b", tokB, t.TempDir(), func(ns *Server) {
		seedTurns(ns.sessionSearchDB, nodeBSpecs, searchSessionTurnIDVersion)
	})
	defer stopB()
	waitMachineSearchReady(t, hubSrv, "m-leg-a")
	waitMachineSearchReady(t, hubSrv, "m-v2-b")

	origMaxTurns := searchSessionKeysOnlyMaxTurnsPerSource
	t.Cleanup(func() { searchSessionKeysOnlyMaxTurnsPerSource = origMaxTurns })

	t.Run("page1_degraded_then_recovered_keysonly", func(t *testing.T) {
		failA.Store(false)
		var collected []sessionSearchHit
		legacyHits := 0
		cursor := ""
		for page := 1; page <= 10; page++ {
			if page == 1 {
				searchSessionKeysOnlyMaxTurnsPerSource = 4 // Page 1 degraded
			} else {
				searchSessionKeysOnlyMaxTurnsPerSource = 100 // Later pages recover full KeysOnly
			}
			res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
				Browse: true, Limit: 3, Cursor: cursor,
			})
			if err != nil {
				t.Fatalf("page %d: %v", page, err)
			}
			for _, h := range res.Results {
				collected = append(collected, h)
				if h.Turn == 1 && (h.Machine == "" || h.Machine == "m-leg-a") {
					legacyHits++
				}
			}
			if !res.HasMore {
				break
			}
			cursor = res.NextCursor
		}
		if legacyHits != 1 {
			t.Fatalf("legacy turn appeared %d times across degraded->recovered walk, want 1", legacyHits)
		}
		if len(collected) != 11 {
			t.Fatalf("degraded->recovered walk collected %d hits, want 11", len(collected))
		}
	})

	for _, tc := range []struct {
		name  string
		failA bool
	}{
		{name: "page1_recovered_ambig_then_later_degraded", failA: true},
		{name: "page1_healthy_keysonly_then_later_degraded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The first page uses full KeysOnly on the available nodes. Later
			// pages degrade to raw keys while all nodes are healthy.
			failA.Store(tc.failA)
			searchSessionKeysOnlyMaxTurnsPerSource = 100
			seen := make(map[string]int)
			total := 0
			cursor := ""
			for page := 1; page <= 10; page++ {
				res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
					Browse: true, Limit: 3, Cursor: cursor,
				})
				if err != nil {
					t.Fatalf("page %d: %v", page, err)
				}
				if page == 1 {
					wantFailed := 0
					if tc.failA {
						wantFailed = 1
					}
					if res.Coverage.FailedMachines != wantFailed || res.Coverage.TimedOutMachines != 0 {
						t.Fatalf("unexpected first-page coverage: %+v", res.Coverage)
					}
					failA.Store(false)
					searchSessionKeysOnlyMaxTurnsPerSource = 4
				}
				for _, h := range res.Results {
					identity := h.DocID // Distinct v2 turns in the legacy compat bucket.
					if h.Turn == 1 && h.Machine != "m-v2-b" {
						identity = "legacy turn"
					} else if h.Turn >= 10 {
						identity = fmt.Sprintf("shared turn %d", h.Turn)
					}
					if earlierPage := seen[identity]; earlierPage != 0 {
						t.Errorf("page %d repeated %s from page %d", page, identity, earlierPage)
					}
					seen[identity] = page
					total++
				}
				if !res.HasMore {
					break
				}
				cursor = res.NextCursor
			}
			if total != 11 || len(seen) != 11 {
				t.Fatalf("full-to-degraded walk collected %d hits (%d distinct), want 11", total, len(seen))
			}
		})
	}
}
