package duomu

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestWorkbenchAskEndedTranscriptUsesTrustedRole(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	f := newFakeHerdr(t)
	node := &Server{node: true}
	h, machine := remoteNode(t, f, node.NodeRoutes(), false)
	sp.s.herdr = h
	history.Lock()
	oldList, oldLoaded := history.list, history.loaded
	history.list, history.loaded = nil, true
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = oldList, oldLoaded
		history.Unlock()
	})
	hub := http.NewServeMux()
	hub.Handle("GET /api/transcript", sp.s.routed(sp.s.getTranscript))
	for _, where := range []string{"", machine.ID} {
		for _, router := range []bool{false, true} {
			session := "ended-" + where + "-" + strconv.FormatBool(router)
			path, end := writeWBArchivedLog(t, sp, session, router)
			e := &Ended{Kind: "claude", Machine: where, Session: session, Cwd: "/ordinary", IsRouter: &router}
			sp.s.remember(e)
			p := url.Values{"kind": {"claude"}, "session": {session}, "cwd": {"/caller-supplied"}}
			if where != "" {
				p.Set("machine", where)
			}
			read := func() string {
				t.Helper()
				w := httptest.NewRecorder()
				r := httptest.NewRequest(http.MethodGet, "/api/transcript?"+p.Encode(), nil)
				r.Header.Set(endedTranscriptRoleHeader, endedTranscriptOrdinary)
				hub.ServeHTTP(w, r)
				if w.Code != http.StatusOK {
					t.Fatalf("ended transcript %s (%s): %d %s", where, filepath.Base(path), w.Code, w.Body)
				}
				body := w.Body.String()
				for _, content := range []string{"private archived prompt", wbAskTestRef} {
					if strings.Contains(body, content) {
						t.Fatalf("ended transcript exposed %q (machine=%s, router=%v)", content, where, router)
					}
				}
				return body
			}
			for _, mode := range []string{"", "1"} {
				p.Set("stream", mode)
				body := read()
				if strings.Contains(body, "archive compaction summary") == router || strings.Contains(body, "archived continuation") == router {
					t.Fatalf("tail lost or exposed archived rows (machine=%s, router=%v, stream=%s)", where, router, mode)
				}
			}
			p.Set("before", strconv.Itoa(end))
			body := read()
			if strings.Contains(body, "archive compaction summary") == router || strings.Contains(body, "archived continuation") == router {
				t.Fatalf("earlier page lost or exposed archived rows (machine=%s, router=%v)", where, router)
			}
		}
	}
}

func TestWorkbenchAskExternalTranscriptUsesDiscoveredSession(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	for _, router := range []bool{false, true} {
		id := "external-" + strconv.FormatBool(router)
		path, end := writeWBArchivedLog(t, sp, id, router)
		cwd := "/ordinary"
		if router {
			cwd = sp.routerDir()
		}
		e := &External{ID: id, Cwd: cwd, Kind: "claude", path: path, format: "claude", desktop: true}
		externalCache.Lock()
		oldList, oldAt := externalCache.list, externalCache.at
		externalCache.list = []*External{e}
		externalCache.at = time.Now()
		externalCache.Unlock()
		t.Cleanup(func() {
			externalCache.Lock()
			externalCache.list, externalCache.at = oldList, oldAt
			externalCache.Unlock()
		})
		api := http.NewServeMux()
		api.HandleFunc("GET /api/external/{id}/chat", sp.s.streamExternal)
		api.HandleFunc("GET /api/external/{id}/earlier", sp.s.externalEarlier)
		for _, endpoint := range []string{"chat", "earlier?before=" + strconv.Itoa(end)} {
			ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
			req := httptest.NewRequest(http.MethodGet, "/api/external/"+id+"/"+endpoint, nil).WithContext(ctx)
			w := httptest.NewRecorder()
			api.ServeHTTP(w, req)
			cancel()
			body := w.Body.String()
			if w.Code != http.StatusOK || strings.Contains(body, "archive compaction summary") == router || strings.Contains(body, "archived continuation") == router {
				t.Fatalf("external %s lost or exposed archived rows (router=%v, status=%d)", endpoint, router, w.Code)
			}
		}
	}
}

func writeWBArchivedLog(t *testing.T, sp *Super, session string, router bool) (path string, end int) {
	t.Helper()
	var log strings.Builder
	log.WriteString(`{"type":"user","message":{"content":"initial ordinary message"}}` + "\n")
	if router {
		ask := sp.wbAskDeliveryPrompt(&Trigger{ID: "t39", Source: wbAskSource, At: time.Now()}, "private archived prompt", wbAskTestRef, false)
		fmt.Fprintf(&log, `{"type":"user","message":{"content":%q}}`+"\n", ask)
	}
	for i := range 75 {
		fmt.Fprintf(&log, `{"type":"assistant","message":{"id":"m%d","content":[{"type":"text","text":%q}]}}`+"\n", i,
			"archived continuation "+strings.Repeat("a", 28<<10))
	}
	log.WriteString(`{"type":"user","isCompactSummary":true,"message":{"content":"archive compaction summary"}}` + "\n")
	path = filepath.Join(claudeRoot(sp.s.home), "projects", "archive", session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, log.Len()
}
