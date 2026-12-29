package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func watchFrameJSON(t *testing.T, panes []Pane, agents []Agent) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"workspace.list": map[string]any{"workspaces": []Workspace{{ID: "w2", Label: "rem", Number: 2}}},
		"pane.list":      map[string]any{"panes": panes},
		"agent.list":     map[string]any{"agents": agents},
	})
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func TestSeenPanesDelayedWatchFrameCannotRegressLiveSeenRound(t *testing.T) {
	codex := "codex"
	cases := []struct {
		name        string
		stalePanes  []Pane
		staleAgents []Agent
	}{
		{
			name:        "delayed-watch-empty-list",
			stalePanes:  []Pane{},
			staleAgents: []Agent{},
		},
		{
			name:        "delayed-watch-working-frame",
			stalePanes:  []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "working"}},
			staleAgents: []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "working", CompletionSeq: 6}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			db, err := openDB(filepath.Join(dir, "herd.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()

			var (
				mu          sync.Mutex
				now         = time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
				remoteState = "done"
				remoteSeq   = uint64(7)
				remoteEmpty bool
			)

			var connNum atomic.Int32
			conn1Opened := make(chan struct{}, 1)
			conn1Cancelled := make(chan struct{}, 1)
			conn2Opened := make(chan struct{}, 1)
			// Like a real node, every stream opens with the current lists and
			// sends them again when they change. A live fallback poll replaces
			// the stream, so a frame bound to one connection could be lost.
			var (
				frameMu      sync.Mutex
				frame        []byte
				frameChanged = make(chan struct{})
			)
			sendFrame := func(next []byte) {
				frameMu.Lock()
				defer frameMu.Unlock()
				frame = next
				close(frameChanged)
				frameChanged = make(chan struct{})
			}
			staleFrame := watchFrameJSON(t, tc.stalePanes, tc.staleAgents)

			watchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/watch" {
					http.NotFound(w, r)
					return
				}
				fl, ok := w.(http.Flusher)
				if !ok {
					http.Error(w, "no flusher", 500)
					return
				}
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.WriteHeader(200)
				fl.Flush()
				idx := connNum.Add(1)
				if idx == 1 {
					select {
					case conn1Opened <- struct{}{}:
					default:
					}
					<-r.Context().Done()
					// Attempt to flush stale pre-RPC frame as connection closes.
					_, _ = w.Write(staleFrame)
					fl.Flush()
					select {
					case conn1Cancelled <- struct{}{}:
					default:
					}
					return
				}
				if idx == 2 {
					select {
					case conn2Opened <- struct{}{}:
					default:
					}
				}
				for {
					frameMu.Lock()
					line, changed := frame, frameChanged
					frameMu.Unlock()
					if line != nil {
						_, _ = w.Write(line)
						fl.Flush()
					}
					select {
					case <-r.Context().Done():
						return
					case <-changed:
					}
				}
			}))
			t.Cleanup(watchSrv.Close)

			localDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
				switch method {
				case "workspace.list":
					return map[string]any{"type": "workspace_list", "workspaces": []Workspace{}}, nil
				case "pane.list":
					return map[string]any{"type": "pane_list", "panes": []Pane{}}, nil
				case "agent.list":
					return map[string]any{"type": "agent_list", "agents": []Agent{}}, nil
				default:
					return nil, &HerdrError{Code: "unsupported", Message: method}
				}
			})
			remoteDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
				mu.Lock()
				st := remoteState
				seq := remoteSeq
				empty := remoteEmpty
				mu.Unlock()
				switch method {
				case "workspace.list":
					return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w2", Label: "rem", Number: 2}}}, nil
				case "pane.list":
					if empty {
						return map[string]any{"type": "pane_list", "panes": []Pane{}}, nil
					}
					return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: st}}}, nil
				case "agent.list":
					if empty {
						return map[string]any{"type": "agent_list", "agents": []Agent{}}, nil
					}
					return map[string]any{"type": "agent_list", "agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: st, CompletionSeq: seq}}}, nil
				default:
					return nil, &HerdrError{Code: "unsupported", Message: method}
				}
			})

			herdr := newHerdr("", "hub", dir)
			herdr.local.conn.dial = localDial
			mc := &Machine{
				ID: "node-a", Name: "node-a", Online: true,
				conn: &herdrConn{dial: remoteDial},
				snap: &listSnap{},
				client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					r = r.Clone(r.Context())
					r.URL.Scheme = "http"
					r.URL.Host = watchSrv.Listener.Addr().String()
					r.RequestURI = ""
					return http.DefaultTransport.RoundTrip(r)
				})},
			}
			herdr.attach(mc)
			t.Cleanup(func() { herdr.detach("node-a", nil) })

			watchCtx, stopWatch := context.WithCancel(context.Background())
			watchDone := make(chan struct{})
			go func() {
				defer close(watchDone)
				herdr.watch(watchCtx, mc)
			}()
			t.Cleanup(func() {
				stopWatch()
				<-watchDone
			})

			select {
			case <-conn1Opened:
			case <-time.After(2 * time.Second):
				t.Fatal("initial watch stream did not open")
			}

			// Capture the pre-RPC watch stream generation.
			mc.snap.mu.Lock()
			preRPCGen := mc.snap.minGen
			mc.snap.mu.Unlock()

			s := &Server{
				herdr: herdr,
				home:  dir,
				sup:   &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
				seen:  seenPanes{now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now }},
			}
			herdr.RememberRun("w2:p1@node-a", "gpt-5", "high")

			// 1. Live RPC fallback observes done round 7 while watch conn1 has not delivered yet.
			st := s.state(context.Background())
			if !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "done" {
				t.Fatalf("live RPC state = %+v, want single done agent", st)
			}

			// Pre-RPC watch stream must be cancelled and replaced by post-RPC conn2.
			select {
			case <-conn1Cancelled:
			case <-time.After(2 * time.Second):
				t.Fatal("pre-RPC watch stream was not cancelled")
			}
			select {
			case <-conn2Opened:
			case <-time.After(2 * time.Second):
				t.Fatal("post-RPC watch stream did not reconnect")
			}

			// 2. Human opens pane -> HTTP 200 and SQLite records done=1, seen=1.
			rec := httptest.NewRecorder()
			s.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"w2:p1@node-a"}`)))
			if rec.Code != http.StatusOK {
				t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
			}

			// 3. Late delivery of the stale pre-RPC watch frame MUST be rejected.
			var rawLists map[string]json.RawMessage
			if err := json.Unmarshal(staleFrame, &rawLists); err != nil {
				t.Fatal(err)
			}
			for k, v := range rawLists {
				rawLists[k] = suffixIDs(v, "node-a")
			}
			if _, accepted := mc.snap.setFor(preRPCGen, rawLists); accepted {
				t.Fatalf("stale pre-RPC watch frame (gen=%d) was wrongly accepted", preRPCGen)
			}

			// 4. Subsequent state poll must preserve SQLite done=1,seen=1 and run metadata, and stay idle.
			st = s.state(context.Background())
			if !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "idle" {
				t.Fatalf("after rejected stale watch frame, state = %+v, want idle", st)
			}
			var doneFlag, seenFlag int
			if err := db.QueryRow(`SELECT done, seen FROM pane_seen WHERE pane = 'w2:p1@node-a'`).Scan(&doneFlag, &seenFlag); err != nil {
				t.Fatalf("pane_seen row damaged/pruned: %v", err)
			}
			if doneFlag != 1 || seenFlag != 1 {
				t.Fatalf("pane_seen = (done=%d, seen=%d), want (1, 1)", doneFlag, seenFlag)
			}
			if run, ok := herdr.Run("w2:p1@node-a"); !ok || *run != [2]string{"gpt-5", "high"} {
				t.Fatalf("run metadata pruned/corrupted: ok=%v run=%v", ok, run)
			}

			// 5. The post-RPC watch stream delivering round 7 stays idle; then a fresh empty list genuinely prunes.
			round7Frame := watchFrameJSON(t,
				[]Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done"}},
				[]Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", CompletionSeq: 7}},
			)
			woke, stopUpdates := herdr.listsUpdates()
			defer stopUpdates()
			sendFrame(round7Frame)
			select {
			case <-woke:
			case <-time.After(2 * time.Second):
				t.Fatal("post-RPC watch frame was not accepted")
			}
			st = s.state(context.Background())
			if !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "idle" {
				t.Fatalf("post-RPC round 7 watch state = %+v, want idle", st)
			}

			// Now genuine pane close on the post-RPC watch stream MUST prune both pane_seen and run metadata.
			sendFrame(watchFrameJSON(t, []Pane{}, []Agent{}))
			select {
			case <-woke:
			case <-time.After(2 * time.Second):
				t.Fatal("post-RPC close frame was not accepted")
			}
			st = s.state(context.Background())
			if !st.OK || len(st.Agents) != 0 {
				t.Fatalf("after genuine close, state = %+v, want 0 agents", st)
			}
			if err := db.QueryRow(`SELECT done, seen FROM pane_seen WHERE pane = 'w2:p1@node-a'`).Scan(&doneFlag, &seenFlag); err != sql.ErrNoRows {
				t.Fatalf("genuine close did not prune pane_seen: err=%v (%d,%d)", err, doneFlag, seenFlag)
			}
			if run, ok := herdr.Run("w2:p1@node-a"); ok {
				t.Fatalf("genuine close did not prune run metadata: %v", run)
			}
		})
	}
}

func TestSeenPanesDelayedLiveRPCCannotRegressNewerWatchSeenRound(t *testing.T) {
	codex := "codex"
	cases := []struct {
		name       string
		livePanes  []Pane
		liveAgents []Agent
	}{
		{
			name:       "delayed-live-empty-list",
			livePanes:  []Pane{},
			liveAgents: []Agent{},
		},
		{
			name:       "delayed-live-working-list",
			livePanes:  []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "working"}},
			liveAgents: []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "working", CompletionSeq: 6}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			db, err := openDB(filepath.Join(dir, "herd.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()

			var (
				mu             sync.Mutex
				now            = time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
				remotePaneRPCs atomic.Int32
				liveSampled    = make(chan struct{})
				releaseLive    = make(chan struct{})
				watchOpened    = make(chan struct{}, 1)
				watchFrames    = make(chan []byte, 4)
			)

			watchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/watch" {
					http.NotFound(w, r)
					return
				}
				fl, ok := w.(http.Flusher)
				if !ok {
					http.Error(w, "no flusher", 500)
					return
				}
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.WriteHeader(200)
				fl.Flush()
				select {
				case watchOpened <- struct{}{}:
				default:
				}
				for {
					select {
					case <-r.Context().Done():
						return
					case frame := <-watchFrames:
						_, _ = w.Write(frame)
						fl.Flush()
					}
				}
			}))
			t.Cleanup(watchSrv.Close)

			localDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
				switch method {
				case "workspace.list":
					return map[string]any{"type": "workspace_list", "workspaces": []Workspace{}}, nil
				case "pane.list":
					return map[string]any{"type": "pane_list", "panes": []Pane{}}, nil
				case "agent.list":
					return map[string]any{"type": "agent_list", "agents": []Agent{}}, nil
				default:
					return nil, &HerdrError{Code: "unsupported", Message: method}
				}
			})
			remoteDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
				switch method {
				case "workspace.list":
					return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w2", Label: "rem", Number: 2}}}, nil
				case "pane.list":
					if remotePaneRPCs.Add(1) == 1 {
						close(liveSampled)
						<-releaseLive
						return map[string]any{"type": "pane_list", "panes": tc.livePanes}, nil
					}
					return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done"}}}, nil
				case "agent.list":
					return map[string]any{"type": "agent_list", "agents": tc.liveAgents}, nil
				default:
					return nil, &HerdrError{Code: "unsupported", Message: method}
				}
			})

			herdr := newHerdr("", "hub", dir)
			herdr.local.conn.dial = localDial
			mc := &Machine{
				ID: "node-a", Name: "node-a", Online: true,
				conn: &herdrConn{dial: remoteDial},
				snap: &listSnap{},
				client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					r = r.Clone(r.Context())
					r.URL.Scheme = "http"
					r.URL.Host = watchSrv.Listener.Addr().String()
					r.RequestURI = ""
					return http.DefaultTransport.RoundTrip(r)
				})},
			}
			herdr.attach(mc)
			t.Cleanup(func() { herdr.detach("node-a", nil) })

			watchCtx, stopWatch := context.WithCancel(context.Background())
			watchDone := make(chan struct{})
			go func() {
				defer close(watchDone)
				herdr.watch(watchCtx, mc)
			}()
			t.Cleanup(func() {
				stopWatch()
				<-watchDone
			})

			select {
			case <-watchOpened:
			case <-time.After(2 * time.Second):
				t.Fatal("watch stream did not open")
			}

			s := &Server{
				herdr: herdr,
				home:  dir,
				sup:   &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
				seen:  seenPanes{now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now }},
			}

			// 1. Request A misses watch cache, samples stale live pane.list, and pauses before replying.
			reqADone := make(chan PaneState, 1)
			go func() { reqADone <- s.state(context.Background()) }()
			<-liveSampled

			// 2. Newer watch frame with round 7 arrives on the same stream; Request B consumes it without another live RPC.
			woke, stopUpdates := herdr.listsUpdates()
			defer stopUpdates()
			watchFrames <- watchFrameJSON(t,
				[]Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done"}},
				[]Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", CompletionSeq: 7}},
			)
			select {
			case <-woke:
			case <-time.After(2 * time.Second):
				t.Fatal("newer watch frame did not wake listsUpdates")
			}

			stB := s.state(context.Background())
			if !stB.OK || len(stB.Agents) != 1 || stB.Agents[0].Status != "done" {
				t.Fatalf("reqB state = %+v, want single done agent", stB)
			}
			if got := remotePaneRPCs.Load(); got != 1 {
				t.Fatalf("reqB triggered extra remote pane.list RPCs: got %d, want 1", got)
			}

			// 3. Human marks pane seen -> HTTP 200, SQLite done=1,seen=1, and run metadata recorded.
			rec := httptest.NewRecorder()
			s.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"w2:p1@node-a"}`)))
			if rec.Code != http.StatusOK {
				t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
			}
			herdr.RememberRun("w2:p1@node-a", "gpt-5", "high")

			// 4. Release A's earlier live response; it MUST NOT prune/overwrite SQLite or run metadata.
			close(releaseLive)
			<-reqADone

			var doneFlag, seenFlag int
			if err := db.QueryRow(`SELECT done, seen FROM pane_seen WHERE pane = 'w2:p1@node-a'`).Scan(&doneFlag, &seenFlag); err != nil {
				t.Fatalf("delayed live response pruned/damaged pane_seen: %v", err)
			}
			if doneFlag != 1 || seenFlag != 1 {
				t.Fatalf("pane_seen = (done=%d, seen=%d), want (1, 1)", doneFlag, seenFlag)
			}
			if run, ok := herdr.Run("w2:p1@node-a"); !ok || *run != [2]string{"gpt-5", "high"} {
				t.Fatalf("delayed live response pruned/corrupted run metadata: ok=%v run=%v", ok, run)
			}

			// 5. Subsequent state poll seeing round 7 MUST stay idle.
			stC := s.state(context.Background())
			if !stC.OK || len(stC.Agents) != 1 || stC.Agents[0].Status != "idle" {
				t.Fatalf("after delayed live response, round 7 resurrected: %+v", stC)
			}
		})
	}
}
