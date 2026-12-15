package duomu

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWorkbenchAskRouterFallbackAfterPrivateTurn(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	pane := f.add("router-log", routerLabel, routerName, "claude", sp.routerCwd(""))
	a := f.panes[pane]
	a.status, a.screen = "working", "public terminal log"
	get := func() string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
		defer cancel()
		r := httptest.NewRequest(http.MethodGet, "/api/panes/"+pane+"/chat", nil).WithContext(ctx)
		r.SetPathValue("id", pane)
		w := httptest.NewRecorder()
		sp.s.streamChat(w, r)
		return w.Body.String()
	}
	if body := get(); !strings.Contains(body, "public terminal log") {
		t.Fatalf("Router without a transcript lost terminal fallback: %s", body)
	}
	if err := sp.setPrivateAskPaneLocked(pane); err != nil {
		t.Fatal(err)
	}
	if err := sp.setPrivateAskPaneLocked(""); err != nil {
		t.Fatal(err)
	}
	a.screen = "older private scrollback"
	if body := get(); !strings.Contains(body, "event: live") || strings.Contains(body, "older private scrollback") {
		t.Fatalf("Router fallback exposed earlier private text: %s", body)
	}
}

func TestWorkbenchAskHubFiltersRemoteFallbackDuringStream(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	pr, pw := io.Pipe()
	t.Cleanup(func() { pr.Close(); pw.Close() })
	node := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		buf := make([]byte, 32)
		for {
			n, err := pr.Read(buf)
			if err != nil {
				return
			}
			if _, err := w.Write(buf[:n]); err != nil {
				return
			}
			flusher.Flush()
		}
	})
	herdr, machine := remoteNode(t, nil, node, false)
	sp.s.herdr = herdr
	mux := http.NewServeMux()
	mux.Handle(paneChatRoute, sp.s.routed(sp.s.streamChat))
	remotePane := join("router:p1", machine.ID)
	server := httptest.NewServer(mux)
	defer func() { pw.Close(); server.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	const publicFrame = "event: log\ndata: {\"text\":\"public output\"}\n\n"
	go func() {
		if _, err := io.WriteString(pw, publicFrame); err != nil {
			pw.CloseWithError(err)
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/panes/"+remotePane+"/chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	public := make([]byte, len(publicFrame))
	if _, err := io.ReadFull(resp.Body, public); err != nil || string(public) != publicFrame {
		t.Fatalf("remote Router lost public fallback: %q, %v", public, err)
	}
	sp.mu.Lock()
	err = sp.setPrivateAskPaneLocked(remotePane)
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, err := io.WriteString(pw, "event: log\ndata: {\"text\":\"remote private scrollback\"}\n\n"+
			"event: live\ndata: {\"status\":\"working\",\"tail\":\"remote private live text\"}\n\n"+
			"event: patch\ndata: {\"msgs\":[]}\n\n")
		if err != nil {
			pw.CloseWithError(err)
			return
		}
		pw.Close()
	}()
	rest, err := io.ReadAll(resp.Body)
	if err != nil || strings.Contains(string(rest), "remote private") || !strings.Contains(string(rest), "event: patch") ||
		!strings.Contains(string(rest), "event: live\ndata: {\"status\":\"working\"}\n\n") {
		t.Fatalf("bad remote stream after private delivery: %s, %v", rest, err)
	}
}

func TestWorkbenchAskHubChecksRemoteTerminalReplySource(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	node := http.NewServeMux()
	node.HandleFunc(paneLastRoute, func(w http.ResponseWriter, r *http.Request) {
		text := "public structured reply"
		if r.URL.Query().Get("screen") != "0" {
			w.Header().Set(nodeTerminalFallbackHeader, "1")
			text = "unstructured terminal output"
		}
		writeJSON(w, http.StatusOK, map[string]string{"text": text})
	})
	herdr, machine := remoteNode(t, nil, node, false)
	sp.s.herdr = herdr
	mux := http.NewServeMux()
	mux.Handle(paneLastRoute, sp.s.routed(sp.s.lastMessage))
	pane := join("router:p1", machine.ID)
	get := func(query string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/panes/"+pane+"/last"+query, nil))
		return w
	}
	if w := get(""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "unstructured terminal output") {
		t.Fatalf("public fallback = %d %s", w.Code, w.Body)
	}
	if err := sp.setPrivateAskPaneLocked(pane); err != nil {
		t.Fatal(err)
	}
	if err := sp.setPrivateAskPaneLocked(""); err != nil {
		t.Fatal(err)
	}
	if w := get(""); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "unstructured terminal output") {
		t.Fatalf("remote private terminal output = %d %s", w.Code, w.Body)
	}
	if w := get("?screen=0"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "public structured reply") {
		t.Fatalf("public structured reply = %d %s", w.Code, w.Body)
	}
}
