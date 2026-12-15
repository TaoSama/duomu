package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

func TestSlowRawAgentListDoesNotBlockLivePaneList(t *testing.T) {
	codex := "codex"
	dir := t.TempDir()
	var (
		holdAgent    atomic.Bool
		agentHeld    = make(chan struct{}, 1)
		releaseAgent = make(chan struct{})
		releaseOnce  sync.Once
	)
	holdAgent.Store(true)
	unlockAgent := func() { releaseOnce.Do(func() { close(releaseAgent) }) }
	t.Cleanup(unlockAgent)

	dial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w2", Label: "remote", Number: 2}}}, nil
		case "pane.list":
			return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done"}}}, nil
		case "agent.list":
			if holdAgent.Swap(false) {
				select {
				case agentHeld <- struct{}{}:
				default:
				}
				<-releaseAgent
			}
			return map[string]any{"type": "agent_list", "agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", CompletionSeq: 6}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	node := &Server{herdr: newHerdr("", "node-a", dir), node: true}
	node.herdr.local.conn.dial = dial
	srv := httptest.NewServer(node.NodeRoutes())
	t.Cleanup(srv.Close)

	frameDone := make(chan []byte, 1)
	go func() {
		_, line := node.herdr.listsFrame(context.Background())
		frameDone <- line
	}()

	select {
	case <-agentHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("listsFrame did not reach raw agent.list RPC")
	}

	reqCtx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.URL+nodeListsPath+"?method=pane.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("live pane.list blocked by slow raw agent.list: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/lists?method=pane.list status = %d, want 200", resp.StatusCode)
	}
	var body struct {
		Panes []Pane `json:"panes"`
		Seq   uint64 `json:"seq"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode live pane.list response: %v", err)
	}
	if len(body.Panes) != 1 || body.Seq == 0 {
		t.Fatalf("live pane.list body = %+v, want 1 pane and seq > 0", body)
	}

	unlockAgent()
	select {
	case line := <-frameDone:
		var frame map[string]json.RawMessage
		if err := json.Unmarshal(line, &frame); err != nil || frame["seq"] == nil || frame["agent_seq"] == nil {
			t.Fatalf("listsFrame output = %s (err=%v), want seq and agent_seq", line, err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("listsFrame did not complete after releasing raw agent.list")
	}
}

func TestCancelledLiveAgentListReleasesGateImmediately(t *testing.T) {
	codex := "codex"
	dir := t.TempDir()
	var (
		holdAgent     atomic.Bool
		agentHeld     = make(chan struct{}, 1)
		releaseAgent  = make(chan struct{})
		releaseOnce   sync.Once
		handlerExited = make(chan struct{}, 1)
		ctxCanceled   = make(chan struct{}, 1)
	)
	holdAgent.Store(true)
	unlockAgent := func() { releaseOnce.Do(func() { close(releaseAgent) }) }
	t.Cleanup(unlockAgent)

	dial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "pane.list":
			return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done"}}}, nil
		case "agent.list":
			if holdAgent.Swap(false) {
				select {
				case agentHeld <- struct{}{}:
				default:
				}
				<-releaseAgent
			}
			return map[string]any{"type": "agent_list", "agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", CompletionSeq: 7}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	node := &Server{herdr: newHerdr("", "node-a", dir), node: true}
	node.herdr.local.conn.dial = dial
	routes := node.NodeRoutes()
	var firstAgent atomic.Bool
	firstAgent.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == nodeListsPath && r.URL.Query().Get("method") == "agent.list" && firstAgent.Swap(false) {
			go func() {
				<-r.Context().Done()
				select {
				case ctxCanceled <- struct{}{}:
				default:
				}
			}()
			defer func() {
				select {
				case handlerExited <- struct{}{}:
				default:
				}
			}()
		}
		routes.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	// Start a live agent.list request with no deadline, then cancel once raw RPC is in flight.
	reqCtx, cancelReq := context.WithCancel(context.Background())
	reqDone := make(chan error, 1)
	go func() {
		req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.URL+nodeListsPath+"?method=agent.list", nil)
		resp, err := srv.Client().Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		reqDone <- err
	}()

	select {
	case <-agentHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("live agent.list did not enter raw RPC")
	}

	cancelReq()
	select {
	case <-reqDone:
	case <-time.After(time.Second):
		t.Fatal("cancelled HTTP client did not return")
	}
	select {
	case <-ctxCanceled:
	case <-time.After(time.Second):
		t.Fatal("server request context did not observe cancellation")
	}
	select {
	case <-handlerExited:
	case <-time.After(time.Second):
		t.Fatal("cancelled node agent.list handler stayed blocked in raw RPC instead of releasing gate")
	}

	// While the original fake herdr RPC goroutine is still unreleased, both pane.list and
	// a new agent.list MUST succeed immediately within 250ms.
	for _, method := range []string{"pane.list", "agent.list"} {
		checkCtx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		req, err := http.NewRequestWithContext(checkCtx, http.MethodGet, srv.URL+nodeListsPath+"?method="+method, nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		resp, err := srv.Client().Do(req)
		cancel()
		if err != nil {
			t.Fatalf("post-cancel %s failed: %v", method, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("post-cancel %s status = %d, want 200", method, resp.StatusCode)
		}
	}
}

func TestConcurrentAgentStartedBeforePaneChangeGetsLowerSeq(t *testing.T) {
	codex := "codex"
	dir := t.TempDir()
	var (
		mu          sync.Mutex
		status      = "working"
		compSeq     = uint64(6)
		holdPane    atomic.Bool
		paneHeld    = make(chan struct{}, 1)
		releasePane = make(chan struct{})
		releaseOnce sync.Once
	)
	holdPane.Store(true)
	unlockPane := func() { releaseOnce.Do(func() { close(releasePane) }) }
	t.Cleanup(unlockPane)

	dial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "pane.list":
			if holdPane.Swap(false) {
				select {
				case paneHeld <- struct{}{}:
				default:
				}
				<-releasePane
			}
			mu.Lock()
			st := status
			mu.Unlock()
			return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: st}}}, nil
		case "agent.list":
			mu.Lock()
			st, seq := status, compSeq
			mu.Unlock()
			return map[string]any{"type": "agent_list", "agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: st, CompletionSeq: seq}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	h := newHerdr("", "node-a", dir)
	h.local.conn.dial = dial

	// 1. Start pane.list and pause it before herdr switches to done.
	type paneRes struct {
		seq uint64
		err error
	}
	paneDoneCh := make(chan paneRes, 1)
	go func() {
		_, _, ver, _, err := h.PanesSnapshot(context.Background(), "")
		paneDoneCh <- paneRes{seq: ver[""].Seq, err: err}
	}()
	select {
	case <-paneHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("PanesSnapshot did not enter raw pane.list")
	}

	// 2. Concurrently sample agent.list while herdr is still working (round 6).
	staleAgents, staleAgentSeq, err := h.sampleLocalAgents(context.Background())
	if err != nil {
		t.Fatalf("concurrent sampleLocalAgents: %v", err)
	}
	if len(staleAgents) != 1 || staleAgents[0].CompletionSeq != 6 {
		t.Fatalf("staleAgents = %+v, want round 6", staleAgents)
	}

	// 3. Herdr finishes round 7; release pane.list so it observes done and finishes AFTER stale agent started.
	mu.Lock()
	status = "done"
	compSeq = 7
	mu.Unlock()
	unlockPane()
	pr := <-paneDoneCh
	if pr.err != nil {
		t.Fatalf("PanesSnapshot: %v", pr.err)
	}
	if staleAgentSeq >= pr.seq {
		t.Fatalf("concurrent pre-change agentSeq=%d >= paneSeq=%d, want strictly lower so pane change invalidates it", staleAgentSeq, pr.seq)
	}

	// 4. Verify hub listSnap rejects the concurrent pre-change agent sample after live pane eviction.
	snap := &listSnap{}
	wsRaw := []byte(`{"workspaces":[{"workspace_id":"w2@node-a","label":"remote"}]}`)
	paneWorking := []byte(`{"panes":[{"pane_id":"w2:p1@node-a","agent_status":"working"}]}`)
	paneDone := []byte(`{"panes":[{"pane_id":"w2:p1@node-a","agent_status":"done"}]}`)
	agentWorking := []byte(`{"agents":[{"pane_id":"w2:p1@node-a","agent_status":"working","completion_seq":6}]}`)
	snap.setForSeqs(0, map[string]json.RawMessage{
		"workspace.list": wsRaw,
		"pane.list":      paneWorking,
		"agent.list":     agentWorking,
	}, 1, 1)
	snap.reconcileLiveNodeSeq(pr.seq, "pane.list", paneDone, time.Now(), false)
	if _, ok := snap.get("agent.list"); ok {
		t.Fatal("agent.list should be evicted after live pane change")
	}
	snap.setForSeqs(0, map[string]json.RawMessage{
		"workspace.list": wsRaw,
		"pane.list":      paneDone,
		"agent.list":     agentWorking,
	}, pr.seq, staleAgentSeq)
	if _, ok := snap.get("agent.list"); ok {
		t.Fatal("pre-change concurrent agent sample wrongly re-entered cache after pane change")
	}

	// 5. Post-change agent sample gets a strictly higher sequence and is accepted.
	freshAgents, freshAgentSeq, err := h.sampleLocalAgents(context.Background())
	if err != nil {
		t.Fatalf("post-change sampleLocalAgents: %v", err)
	}
	if len(freshAgents) != 1 || freshAgents[0].CompletionSeq != 7 || freshAgentSeq <= pr.seq {
		t.Fatalf("post-change sample = (%+v, seq=%d), want round 7 and seq > %d", freshAgents, freshAgentSeq, pr.seq)
	}
}

type cancelBeforeInitDeadlineConn struct {
	net.Conn
	cancel             context.CancelFunc
	triggered          atomic.Bool
	cancelDeadlineSeen chan struct{}
}

func (c *cancelBeforeInitDeadlineConn) SetDeadline(t time.Time) error {
	if time.Until(t) > 10*time.Second && c.triggered.CompareAndSwap(false, true) {
		c.cancel()
		// If AfterFunc already registered before initial SetDeadline, wait for
		// its immediate SetDeadline(now) so this future deadline overwrites it.
		select {
		case <-c.cancelDeadlineSeen:
		case <-time.After(15 * time.Millisecond):
		}
		return c.Conn.SetDeadline(t)
	}
	err := c.Conn.SetDeadline(t)
	select {
	case c.cancelDeadlineSeen <- struct{}{}:
	default:
	}
	return err
}

func TestYamuxReadOnlyRPCCancelDuringDeadlineInitReturnsCanceled(t *testing.T) {
	cPipe, sPipe := net.Pipe()
	clientSess, err := yamux.Client(cPipe, nodeTunnelConfig())
	if err != nil {
		t.Fatal(err)
	}
	serverSess, err := yamux.Server(sPipe, nodeTunnelConfig())
	if err != nil {
		t.Fatal(err)
	}
	releasePending := make(chan struct{})
	var releaseOnce sync.Once
	unlockPending := func() { releaseOnce.Do(func() { close(releasePending) }) }
	t.Cleanup(func() {
		unlockPending()
		clientSess.Close()
		serverSess.Close()
		cPipe.Close()
		sPipe.Close()
	})

	inFlightReceived := make(chan struct{}, 1)
	go func() {
		for {
			stream, err := serverSess.Accept()
			if err != nil {
				return
			}
			go func(st net.Conn) {
				defer st.Close()
				r := bufio.NewReader(st)
				if _, err := r.ReadString('\n'); err != nil {
					return
				}
				line, err := r.ReadBytes('\n')
				if err != nil {
					return
				}
				var req struct {
					ID     string `json:"id"`
					Params struct {
						PaneID string `json:"pane_id"`
					} `json:"params"`
				}
				if json.Unmarshal(line, &req) != nil {
					return
				}
				switch req.Params.PaneID {
				case "w2:p1-overlap":
					<-releasePending
					return
				case "w2:p1-inflight":
					select {
					case inFlightReceived <- struct{}{}:
					default:
					}
					<-releasePending
					return
				}
				resp, _ := json.Marshal(map[string]any{
					"id":     req.ID,
					"result": map[string]any{"type": "pane_read", "text": "ok"},
				})
				_, _ = st.Write(append(resp, '\n'))
			}(stream)
		}
	}()

	baseDial := streamDialer(clientSess.Open, nodeStreamHerdr)

	// 1. Cancel overlapping initial SetDeadline must never let 30s deadline overwrite immediate cancel deadline.
	ctx1, cancel1 := context.WithCancel(context.Background())
	hc1 := &herdrConn{dial: func(ctx context.Context) (net.Conn, error) {
		conn, err := baseDial(ctx)
		if err != nil {
			return nil, err
		}
		return &cancelBeforeInitDeadlineConn{
			Conn:               conn,
			cancel:             cancel1,
			cancelDeadlineSeen: make(chan struct{}, 1),
		}, nil
	}}
	done1 := make(chan error, 1)
	go func() {
		_, err := hc1.call(ctx1, "pane.read", map[string]any{"pane_id": "w2:p1-overlap"})
		done1 <- err
	}()
	select {
	case err := <-done1:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("overlap cancel err = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("read-only yamux RPC hung after cancel overlapped SetDeadline init")
	}

	// 2. Normal in-flight cancellation also unblocks immediately while keeping the shared yamux tunnel alive.
	ctx2, cancel2 := context.WithCancel(context.Background())
	hc2 := &herdrConn{dial: baseDial}
	done2 := make(chan error, 1)
	go func() {
		_, err := hc2.call(ctx2, "pane.read", map[string]any{"pane_id": "w2:p1-inflight"})
		done2 <- err
	}()
	select {
	case <-inFlightReceived:
	case <-time.After(time.Second):
		t.Fatal("in-flight yamux RPC did not reach node side")
	}
	cancel2()
	select {
	case err := <-done2:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("in-flight cancel err = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("in-flight read-only yamux RPC did not return after cancel")
	}

	// 3. Subsequent RPC on the same yamux session succeeds cleanly.
	probeCtx, cancelProbe := context.WithTimeout(context.Background(), time.Second)
	defer cancelProbe()
	raw, err := hc2.call(probeCtx, "pane.read", map[string]any{"pane_id": "w2:p1-probe"})
	if err != nil {
		t.Fatalf("follow-up RPC on shared yamux tunnel failed: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("follow-up RPC returned empty payload")
	}
}
