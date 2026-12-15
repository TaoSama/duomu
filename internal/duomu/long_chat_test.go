package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMainChatHistoryWindow(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	sp.s.herdr = newHerdr("", "test", sp.dir)
	sp.s.herdr.local.conn.dial = newFakeHerdr(t).dial
	tx, err := db.Begin()
	must(t, err)
	for i := 1; i <= 600; i++ {
		thread := mainThread
		switch i % 3 {
		case 1:
			thread = ""
		case 2:
			thread = "chat:elsewhere"
		}
		must(t, writeEntry(tx, &Entry{ID: fmt.Sprintf("e%d", i), Thread: thread, Role: "collie", At: time.Now()}))
	}
	must(t, tx.Commit())
	page := func(query string, count int, first, last string, more, newer bool) {
		t.Helper()
		r := call(http.MethodGet, "/api/super/earlier?"+query, nil)
		var data struct {
			Entries []*Entry
			More    bool
			Newer   bool
			Before  string
			After   string
		}
		if r.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", query, r.Code, r.Body)
		}
		must(t, json.Unmarshal(r.Body.Bytes(), &data))
		if len(data.Entries) != count || data.Before != first || data.After != last || data.More != more || data.Newer != newer {
			t.Fatalf("%s: %d entries, %s..%s, more=%t newer=%t", query, len(data.Entries), data.Before, data.After, data.More, data.Newer)
		}
		prev := int64(0)
		for _, entry := range data.Entries {
			if n := idNum(entry.ID); n <= prev || entry.Thread != mainThread && entry.Thread != "" {
				t.Fatalf("%s: wrong entry order or thread: %+v", query, entry)
			} else {
				prev = n
			}
		}
	}
	page("around=e300", 49, "e264", "e336", true, true)
	page("before=e264", 120, "e84", "e262", true, false)
	page("after=e336", 120, "e337", "e516", false, true)
	page("after=e516", 56, "e517", "e600", false, false)
}

func TestTranscriptTailAppend(t *testing.T) {
	tr := newTranscript("", "claude")
	tr.generation = "one"
	tail := &Message{Kind: "assistant", Text: strings.Repeat("previous output ", 1000)}
	tr.add(tail)
	m := msgSync{tailDelta: true}
	legacy := msgSync{}
	for _, sync := range []*msgSync{&m, &legacy} {
		if p := sync.patch(tr); len(p.Msgs) != 1 || p.AppendText != "" || p.From != p.Base {
			t.Fatalf("new connection must get a snapshot: %+v", p)
		}
	}
	tail.Text += "新文本"
	tr.add(&Message{Kind: "tool", Name: "Read"})
	if p := m.patch(tr); p.AppendText != "新文本" || p.From != 1 || len(p.Msgs) != 1 || p.Msgs[0].Kind != "tool" {
		t.Fatalf("want appended text followed by the new tool: %+v", p)
	}
	if p := legacy.patch(tr); p.AppendText != "" || p.From != 0 || len(p.Msgs) != 2 {
		t.Fatalf("legacy connection needs the full changed message: %+v", p)
	}
	tr.generation = "two"
	if p := m.patch(tr); p.AppendText != "" || p.From != p.Base || len(p.Msgs) != 2 {
		t.Fatalf("generation switch needs a snapshot: %+v", p)
	}
}

func TestTranscriptLongTurnLookback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "long.jsonl")
	const prefix = "{\"type\":\"user\",\"message\":{\"content\":\"start of turn\"}}\n"
	var rows strings.Builder
	for i := range 100 {
		fmt.Fprintf(&rows, "{\"type\":\"assistant\",\"message\":{\"id\":\"%d\",\"content\":[{\"type\":\"text\",\"text\":\"%s\"}]}}\n", i, strings.Repeat("x", 18000))
	}
	for _, tc := range []struct {
		name, content string
		firstKind     string
		length        int
	}{
		{"turn start inside lookback", prefix + rows.String(), "user", 101},
		{"turn start outside lookback", prefix + strings.Repeat(rows.String(), 3), "assistant", maxMessages},
	} {
		t.Run(tc.name, func(t *testing.T) {
			must(t, os.WriteFile(path, []byte(tc.content), 0o600))
			tr := newTranscript(path, "claude")
			tr.ordinary = true
			must(t, tr.load(t.Context(), nil, true))
			page, _ := tr.publicPage()
			if len(page.Messages) != tc.length || page.Messages[0].Kind != tc.firstKind {
				t.Fatalf("want %s first in %d messages; got %d", tc.firstKind, tc.length, len(page.Messages))
			}
			if tc.length == maxMessages && (page.Earlier == 0 || tr.began <= 0) {
				t.Fatalf("bounded read must leave an earlier cursor: began=%d cursor=%d", tr.began, page.Earlier)
			}
		})
	}
}

func TestPaneEarlierAgentGone(t *testing.T) {
	for _, tc := range []struct {
		name string
		down int
		want int
		code string
	}{
		{"closed", 0, 404, "pane_agent_gone"},
		{"connection stalled", 1, 503, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, pane := chatServer(t, tc.down, "")
			delete(f.panes, pane)
			req := httptest.NewRequest(http.MethodGet, "/?before=100", nil)
			req.SetPathValue("id", pane)
			w := httptest.NewRecorder()
			s.paneEarlier(w, req)
			var body map[string]string
			must(t, json.Unmarshal(w.Body.Bytes(), &body))
			if w.Code != tc.want || body["code"] != tc.code {
				t.Fatalf("got %d %v, want %d %s", w.Code, body, tc.want, tc.code)
			}
		})
	}
}
