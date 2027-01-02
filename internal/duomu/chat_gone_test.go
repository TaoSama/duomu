package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// flakyDial fails the next `down` herdr calls, like a node link that stalls
// for a moment, and passes the rest to f.
type flakyDial struct {
	mu   sync.Mutex
	down int
	f    *fakeHerdr
}

func (d *flakyDial) dial(ctx context.Context) (net.Conn, error) {
	d.mu.Lock()
	if d.down > 0 {
		d.down--
		d.mu.Unlock()
		return nil, errors.New("stream open timeout")
	}
	d.mu.Unlock()
	return d.f.dial(ctx)
}

// paneChatEvents opens a pane's chat stream and returns the event names it sends
// within d; meta and startup events carry their data.
func paneChatEvents(t *testing.T, s *Server, pane string, d time.Duration) []string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/panes/{id}/chat", s.streamChat)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/panes/"+url.PathEscape(pane)+"/chat", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var evs []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if ev, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
			evs = append(evs, ev)
		} else if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok && (evs[len(evs)-1] == "meta" || evs[len(evs)-1] == "startup") {
			evs[len(evs)-1] += " " + data
		}
	}
	return evs
}

func chatServer(t *testing.T, down int, kind string) (*Server, *fakeHerdr, string) {
	f := newFakeHerdr(t)
	pane := f.add("w1", "worker", "worker", kind, "/tmp")
	f.panes[pane].screen = "$ "
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = (&flakyDial{down: down, f: f}).dial
	return &Server{herdr: h}, f, pane
}

func TestChatStreamSurvivesFailedReads(t *testing.T) {
	// agent.get and the pane probe both fail once: the pane is still there.
	s, _, pane := chatServer(t, 2, "")
	evs := paneChatEvents(t, s, pane, 1500*time.Millisecond)
	if strings.Contains(strings.Join(evs, ","), "gone") {
		t.Fatalf("a failed read closed the stream as gone: %v", evs)
	}
	if !strings.Contains(strings.Join(evs, ","), "log") {
		t.Fatalf("stream never recovered after the failed read: %v", evs)
	}
}

func TestChatStreamGoneWhenPaneClosed(t *testing.T) {
	s, f, pane := chatServer(t, 0, "")
	delete(f.panes, pane)
	evs := paneChatEvents(t, s, pane, 1500*time.Millisecond)
	if len(evs) != 1 || evs[0] != "gone" {
		t.Fatalf("closed pane: got %v, want [gone]", evs)
	}
}

func TestChatStreamKeepsAgentThroughFailedRead(t *testing.T) {
	// The agent lookup fails once: the header must not drop to a shell.
	s, f, pane := chatServer(t, 1, "claude")
	f.panes[pane].status = "working"
	evs := paneChatEvents(t, s, pane, 1500*time.Millisecond)
	all := strings.Join(evs, ",")
	if strings.Contains(all, "gone") || strings.Contains(all, `"shell"`) || !strings.Contains(all, `"status":"working"`) {
		t.Fatalf("failed agent lookup: got %v", evs)
	}
}

func TestAgyDualTranscriptStaysIdle(t *testing.T) {
	s, f, pane := chatServer(t, 0, "agy")
	s.home = t.TempDir()
	const id = "11111111-1111-4111-8111-111111111111"
	short := filepath.Join(s.agyCLIHome(), "brain", id, agyTranscriptRelPath)
	if err := os.MkdirAll(filepath.Dir(short), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(short, []byte(`{"type":"USER_INPUT","content":"short"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(filepath.Dir(short), "transcript_full.jsonl")
	if err := os.WriteFile(full, []byte(`{"type":"USER_INPUT","content":"full"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.panes[pane].log = id

	events := paneChatEvents(t, s, pane, 2*time.Second)
	if polls := f.count("agent.get"); polls < 2 {
		t.Fatalf("need at least two idle polls, got %d", polls)
	}
	var historyEvents []string
	for _, event := range events {
		if event == "reset" || event == "patch" {
			historyEvents = append(historyEvents, event)
		}
	}
	if !slices.Equal(historyEvents, []string{"reset", "patch"}) {
		t.Fatalf("idle conversation sent history events %v, want one reset and one patch", historyEvents)
	}
}

func TestPaneEarlierRejectsReplacedTranscript(t *testing.T) {
	for _, rewrite := range []bool{false, true} {
		t.Run("in_place="+strconv.FormatBool(rewrite), func(t *testing.T) {
			paneEarlierRejectsReplacement(t, rewrite)
		})
	}
}

func paneEarlierRejectsReplacement(t *testing.T, rewrite bool) {
	t.Helper()
	s, f, pane := chatServer(t, 0, "claude")
	s.home = t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(s.home, ".claude"))
	logPath := filepath.Join(claudeRoot(s.home), "projects", "test", "id.jsonl")
	must(t, os.MkdirAll(filepath.Dir(logPath), 0o700))
	log := `{"type":"user","message":{"content":"same"}}` + "\n"
	must(t, os.WriteFile(logPath, []byte(log), 0o600))
	f.panes[pane].log = logPath

	tr := newTranscript(logPath, "claude")
	must(t, tr.load(t.Context(), nil, true))
	var sync msgSync
	first := sync.patch(tr)
	if first.Generation == "" {
		t.Fatal("live snapshot has no transcript generation")
	}
	page := func(generation string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/?before=40&generation="+generation, nil)
		req.SetPathValue("id", pane)
		w := httptest.NewRecorder()
		s.paneEarlier(w, req)
		return w
	}
	w := page(first.Generation)
	var body transcriptPage
	must(t, json.Unmarshal(w.Body.Bytes(), &body))
	if w.Code != 200 || body.Generation != first.Generation {
		t.Fatalf("page = %d %s", w.Code, w.Body)
	}
	appendFile, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
	must(t, err)
	_, err = appendFile.WriteString(log)
	closeErr := appendFile.Close()
	must(t, err)
	must(t, closeErr)
	if got := page(first.Generation).Code; got != 200 {
		t.Fatalf("page after append = %d, want 200", got)
	}

	if rewrite {
		// WriteFile truncates the existing file without replacing its inode.
		log = strings.Replace(log, "same", "new", 1)
	} else {
		must(t, os.Rename(logPath, logPath+".old"))
	}
	must(t, os.WriteFile(logPath, []byte(log), 0o600))
	if got := page(first.Generation).Code; got != 409 {
		t.Fatalf("stale page status = %d, want 409", got)
	}
	if !tr.update() {
		t.Fatal("replacing the log did not mark it changed")
	}
	if next := sync.patch(tr); next == nil || next.Generation == first.Generation || next.From != next.Base {
		t.Fatalf("replacement patch = %+v", next)
	}
}

func TestCodexLastReplyUsesUniqueTitleAndRejectsDuplicates(t *testing.T) {
	s, f, pane := chatServer(t, 0, "codex")
	s.home = t.TempDir()
	t.Setenv("CODEX_HOME", s.home)
	log := strings.Replace(zstRollout, `"payload":{}`, `"payload":{"cwd":"/tmp"}`, 1)
	writeFiles(t, s.home, map[string]string{
		"session_index.jsonl":                       `{"id":"id","thread_name":"Topic"}` + "\n",
		"sessions/2026/11/26/rollout-date-id.jsonl": log,
	})
	f.panes[pane].title = "Topic | me"
	w := &Worker{Name: "worker", PaneID: pane}
	sp := &Super{s: s, transcripts: map[string]*transcript{}}
	remote := func(query string) (int, string) {
		req := httptest.NewRequest("GET", "/?"+query, nil)
		req.SetPathValue("id", pane)
		out := httptest.NewRecorder()
		s.lastMessage(out, req)
		var body struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(out.Body.Bytes(), &body)
		return out.Code, body.Text
	}
	// Unique non-generic title + matching cwd resolves even when herdr does not report agent_session.
	if code, text := remote("screen=0"); code != 200 || text != "Two files." {
		t.Fatalf("unique-title remote reply = (%d, %q), want (200, Two files.)", code, text)
	}
	if got := sp.lastReply(t.Context(), w, 0, false, ""); got != "Two files." {
		t.Fatalf("unique-title local reply = %q, want Two files.", got)
	}

	// Duplicate title in session_index.jsonl must NOT guess when agent_session is absent.
	writeFiles(t, s.home, map[string]string{
		"session_index.jsonl": `{"id":"id","thread_name":"Topic"}` + "\n" + `{"id":"id2","thread_name":"Topic"}` + "\n",
	})
	if code, _ := remote("screen=0"); code != 404 {
		t.Fatalf("duplicate-title remote reply status = %d, want 404", code)
	}
	if got := sp.lastReply(t.Context(), w, 0, false, ""); got != "" {
		t.Fatalf("duplicate-title local reply = %q, want empty", got)
	}

	// Persisted session fallback (query param / w.Session) or herdr-reported session still resolves.
	if code, text := remote("screen=0&session=id"); code != 200 || text != "Two files." {
		t.Fatalf("session-fallback remote reply = (%d, %q), want (200, Two files.)", code, text)
	}
	f.panes[pane].log = "id.jsonl"
	if code, text := remote("screen=0"); code != 200 || text != "Two files." {
		t.Fatalf("reported-session remote reply = (%d, %q), want (200, Two files.)", code, text)
	}
	if got := sp.lastReply(t.Context(), w, 0, false, ""); got != "Two files." {
		t.Fatalf("reported-session local reply = %q, want Two files.", got)
	}
}

func TestStreamChatCodexWorkingSpinner(t *testing.T) {
	s, f, pane := chatServer(t, 0, "codex")
	s.home = t.TempDir()
	t.Setenv("CODEX_HOME", s.home)
	log := strings.Replace(zstRollout, `"payload":{}`, `"payload":{"cwd":"/tmp"}`, 1)
	writeFiles(t, s.home, map[string]string{
		"session_index.jsonl":                       `{"id":"id","thread_name":"Topic"}` + "\n",
		"sessions/2026/11/26/rollout-date-id.jsonl": log,
	})
	f.panes[pane].status = "working"
	f.panes[pane].title = "⠋ Topic | me"
	evs := paneChatEvents(t, s, pane, 500*time.Millisecond)
	joined := strings.Join(evs, ",")
	if !strings.Contains(joined, `"structured":true`) || !slices.Contains(evs, "patch") {
		t.Fatalf("streamChat fell back instead of streaming structured Codex transcript: %v", evs)
	}
	if slices.Contains(evs, "log") {
		t.Fatalf("unexpected log fallback in streamChat: %v", evs)
	}
}

func TestStreamChatCodexQueued(t *testing.T) {
	s, f, pane := chatServer(t, 0, "codex")
	s.home = t.TempDir()
	t.Setenv("CODEX_HOME", s.home)
	logRel := "sessions/2026/11/26/rollout-date-codexq.jsonl"
	logPath := filepath.Join(s.home, logRel)
	initialLog := strings.Join([]string{
		`{"type":"session_meta","payload":{"cwd":"/tmp"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"text":"run tests"}]}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"shell","call_id":"c1","arguments":"{\"cmd\":\"sleep 10\"}"}}`,
	}, "\n") + "\n"
	writeFiles(t, s.home, map[string]string{
		"session_index.jsonl": `{"id":"codexq","thread_name":"QueueTopic"}` + "\n",
		logRel:                initialLog,
	})
	f.panes[pane].log = "codexq.jsonl"
	f.panes[pane].status = "working"
	f.panes[pane].screen = strings.Join([]string{
		"• Working (4s • esc to interrupt)",
		"",
		"• Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
		"  ↳ [collie] 1 new event",
		"  ↳ 检查失败的用例",
		"",
		"› Ask Codex to do anything",
	}, "\n")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/panes/{id}/chat", s.streamChat)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/panes/"+url.PathEscape(pane)+"/chat", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	type liveEvent struct {
		Status string   `json:"status"`
		Tail   string   `json:"tail"`
		Meta   string   `json:"meta"`
		Queued []string `json:"queued"`
	}
	sc := bufio.NewScanner(resp.Body)
	readLive := func() liveEvent {
		t.Helper()
		ev := ""
		for sc.Scan() {
			line := sc.Text()
			if name, ok := strings.CutPrefix(line, "event: "); ok {
				ev = name
			} else if data, ok := strings.CutPrefix(line, "data: "); ok && ev == "live" {
				var l liveEvent
				if err := json.Unmarshal([]byte(data), &l); err != nil {
					t.Fatal(err)
				}
				return l
			}
		}
		t.Fatalf("stream ended before live event (err=%v)", sc.Err())
		return liveEvent{}
	}

	// 1. First load shows queued human message (internal [collie] filtered) and keeps Working tail.
	first := readLive()
	if !slices.Equal(first.Queued, []string{"检查失败的用例"}) {
		t.Fatalf("first live queued = %q, want [检查失败的用例]", first.Queued)
	}
	if first.Tail != "Working" || first.Meta != "4s" {
		t.Fatalf("first live tail/meta = (%q, %q), want (Working, 4s)", first.Tail, first.Meta)
	}

	// 2. Second message queued updates live.
	f.mu.Lock()
	f.panes[pane].screen = strings.Join([]string{
		"• Working (6s • esc to interrupt)",
		"",
		"• Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
		"  ↳ 检查失败的用例",
		"",
		"• Queued follow-up inputs",
		"  ↳ 第一行",
		"    第二行",
		"    第三行",
		"    …",
		"    alt + ↑ edit last queued message",
		"",
		"› Ask Codex to do anything",
	}, "\n")
	f.mu.Unlock()
	s.wakes.wake(pane)
	second := readLive()
	if !slices.Equal(second.Queued, []string{"检查失败的用例", "第一行\n第二行\n第三行\n…"}) {
		t.Fatalf("second live queued = %q", second.Queued)
	}

	// 3. Brief duplicate when rollout JSONL records the first message before
	// the screen refreshes: server reports what the screen shows, then clears
	// as soon as the next screen read removes it.
	appendUser := func(text string) {
		t.Helper()
		fh, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
		must(t, err)
		b, err := json.Marshal(text)
		must(t, err)
		_, err = fh.WriteString(`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"text":` + string(b) + `}]}}` + "\n")
		must(t, err)
		must(t, fh.Close())
	}
	setQueueScreen := func(sec string, items ...string) {
		lines := []string{
			"• Working (" + sec + " • esc to interrupt)",
			"",
			"• Queued follow-up inputs",
		}
		for _, item := range items {
			parts := strings.Split(item, "\n")
			lines = append(lines, "  ↳ "+parts[0])
			for _, cont := range parts[1:] {
				lines = append(lines, "    "+cont)
			}
		}
		lines = append(lines, "    alt + ↑ edit last queued message", "", "› Ask Codex to do anything")
		f.mu.Lock()
		f.panes[pane].screen = strings.Join(lines, "\n")
		f.mu.Unlock()
	}

	appendUser("检查失败的用例")
	f.mu.Lock()
	f.panes[pane].screen = strings.Replace(f.panes[pane].screen, "Working (6s", "Working (7s", 1)
	f.mu.Unlock()
	s.wakes.wake(pane)
	briefDup := readLive()
	if briefDup.Meta != "7s" || !slices.Equal(briefDup.Queued, []string{"检查失败的用例", "第一行\n第二行\n第三行\n…"}) {
		t.Fatalf("brief duplicate frame = %+v", briefDup)
	}
	setQueueScreen("8s", "第一行\n第二行\n第三行\n…")
	s.wakes.wake(pane)
	afterScreenRefresh := readLive()
	if !slices.Equal(afterScreenRefresh.Queued, []string{"第一行\n第二行\n第三行\n…"}) {
		t.Fatalf("after screen refresh = %q, want only second item", afterScreenRefresh.Queued)
	}

	// 4. [A, A] -> [A] (screen updates first) -> late transcript line for A
	// arrives -> waiting A stays visible, and queuing C shows [A, C].
	setQueueScreen("9s", "A", "A")
	s.wakes.wake(pane)
	if got := readLive().Queued; !slices.Equal(got, []string{"A", "A"}) {
		t.Fatalf("[A,A] frame = %q", got)
	}
	setQueueScreen("10s", "A")
	s.wakes.wake(pane)
	if got := readLive().Queued; !slices.Equal(got, []string{"A"}) {
		t.Fatalf("[A] before late transcript = %q", got)
	}
	appendUser("A")
	setQueueScreen("11s", "A")
	s.wakes.wake(pane)
	if got := readLive().Queued; !slices.Equal(got, []string{"A"}) {
		t.Fatalf("[A] after late transcript = %q, want [A]", got)
	}
	setQueueScreen("12s", "A", "C")
	s.wakes.wake(pane)
	if got := readLive().Queued; !slices.Equal(got, []string{"A", "C"}) {
		t.Fatalf("[A,C] frame = %q, want [A C]", got)
	}

	// 5. [A, B] -> [B, A] with A landing in transcript still shows both [B, A].
	setQueueScreen("13s", "A", "B")
	s.wakes.wake(pane)
	if got := readLive().Queued; !slices.Equal(got, []string{"A", "B"}) {
		t.Fatalf("[A,B] frame = %q", got)
	}
	appendUser("A")
	setQueueScreen("14s", "B", "A")
	s.wakes.wake(pane)
	if got := readLive().Queued; !slices.Equal(got, []string{"B", "A"}) {
		t.Fatalf("[B,A] frame = %q, want [B A]", got)
	}

	// 6. Same-text swap within one tick stays visible, then clears when screen clears.
	setQueueScreen("15s", "ping")
	s.wakes.wake(pane)
	if got := readLive().Queued; !slices.Equal(got, []string{"ping"}) {
		t.Fatalf("[ping] frame = %q", got)
	}
	appendUser("ping")
	setQueueScreen("16s", "ping")
	s.wakes.wake(pane)
	if got := readLive().Queued; !slices.Equal(got, []string{"ping"}) {
		t.Fatalf("same-text swap frame = %q, want [ping]", got)
	}

	// 7. Queue drains and Codex goes idle: queued clears.
	f.mu.Lock()
	f.panes[pane].status = "idle"
	f.panes[pane].screen = "› Ask Codex to do anything\n"
	f.mu.Unlock()
	s.wakes.wake(pane)
	fourth := readLive()
	if fourth.Status != "idle" || len(fourth.Queued) != 0 {
		t.Fatalf("idle live = %+v, want idle with empty queued", fourth)
	}
}
