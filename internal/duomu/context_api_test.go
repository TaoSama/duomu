package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func attachContextFakeLarkx(t *testing.T, h *extHost, m *ExtManifest, handler func(ctx context.Context, method string, raw json.RawMessage) (any, error)) {
	t.Helper()
	hubConn, extConn := net.Pipe()
	t.Cleanup(func() {
		_ = hubConn.Close()
		_ = extConn.Close()
	})
	hubPeer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	extPeer := extproto.NewPeer(extConn, extConn, "p", handler, nil)
	go hubPeer.Serve(t.Context())
	go extPeer.Serve(t.Context())
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	h.runs[larkxID] = &extRun{h: h, man: m, peer: hubPeer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()
}

func newContextAPITestEnv(t *testing.T, handler func(ctx context.Context, method string, raw json.RawMessage) (any, error)) (*Super, *extHost, *fakeHerdr, *http.ServeMux, func(method, path, token, pane string) *httptest.ResponseRecorder) {
	t.Helper()
	sp, h, f := newExtActionCLITest(t)
	m := loadBuiltinLarkxManifest(t, h)
	if handler != nil {
		attachContextFakeLarkx(t, h, m, handler)
	} else {
		h.mu.Lock()
		h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
		h.mu.Unlock()
	}
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	sp.s.extRoutes(mux)

	call := func(method, path, token, pane string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		if token == "" {
			token = sp.s.token
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if pane != "" {
			req.Header.Set(watchPaneHeader, pane)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	return sp, h, f, mux, call
}

func TestContextCLIParsingAndHelp(t *testing.T) {
	t.Run("help exits cleanly", func(t *testing.T) {
		for _, flagArg := range []string{"--help", "-h"} {
			var out bytes.Buffer
			called := false
			err := runContextCLI([]string{flagArg}, &out, func(string) ([]byte, error) {
				called = true
				return nil, nil
			})
			if err != nil {
				t.Fatalf("%s returned error: %v", flagArg, err)
			}
			if called {
				t.Fatalf("%s should not invoke HTTP call", flagArg)
			}
			if !strings.Contains(out.String(), "usage: duomu context") {
				t.Fatalf("%s missing usage output: %q", flagArg, out.String())
			}
		}
	})

	t.Run("out-of-bounds and conflicting flags rejected", func(t *testing.T) {
		cases := [][]string{
			{"--pages", "0"},
			{"--pages", "3"},
			{"--days", "0"},
			{"--days", "8"},
			{"--limit", "0"},
			{"--limit", "41"},
			{"--scope", "invalid"},
			{"--msg", "m1", "--before", "ctx:2:m:10:deadbeef"},
			{"--msg", "m1", "--topic", "root_1"},
			{"--msg", "m1", "--pages", "2"},
			{"--topic", "root_1", "--scope", "chat"},
			{"unexpected-positional"},
		}
		for _, args := range cases {
			var out bytes.Buffer
			if _, err := parseContextCLI(args, &out); err == nil {
				t.Errorf("parseContextCLI(%v) = nil, want error", args)
			}
		}
	})

	t.Run("valid flags build expected request and render text/json", func(t *testing.T) {
		t.Setenv("HERDR_PANE_ID", "worker:p1")
		var gotPath string
		var out bytes.Buffer
		resp := contextAPIResponse{
			Conv:   "larkx:chat_example_dm",
			Scope:  ScopeChat,
			Source: contextSourceLive,
			Text:   "context larkx:chat_example_dm · scope=chat · source=live · items=1\n",
		}
		rawResp, _ := json.Marshal(resp)
		err := runContextCLI([]string{"--re", "#t123", "--scope", "chat", "--pages", "2", "--days", "5"}, &out, func(path string) ([]byte, error) {
			gotPath = path
			return rawResp, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(gotPath)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if u.Path != "/api/super/context" || q.Get("re") != "t123" || q.Get("scope") != "chat" ||
			q.Get("pages") != "2" || q.Get("days") != "5" || q.Get("pane") != "worker:p1" || q.Has("limit") {
			t.Fatalf("unexpected query: %s", gotPath)
		}
		if out.String() != resp.Text {
			t.Fatalf("rendered text = %q, want %q", out.String(), resp.Text)
		}

		var jsonOut bytes.Buffer
		if err := runContextCLI([]string{"--conv", "larkx:chat_example_dm", "--limit", "15", "--json"}, &jsonOut, func(path string) ([]byte, error) {
			gotPath = path
			return rawResp, nil
		}); err != nil {
			t.Fatal(err)
		}
		var decoded contextAPIResponse
		if err := json.Unmarshal(jsonOut.Bytes(), &decoded); err != nil || decoded.Conv != resp.Conv {
			t.Fatalf("json output = %q, err = %v", jsonOut.String(), err)
		}
	})
}

func TestContextAPIDMGroupAndTopicGroupDeepPull(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	ownerFalse := false
	ownerTrue := true

	var recentCalls atomic.Int32
	sp, h, _, _, call := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxRecent:
			recentCalls.Add(1)
			var req extproto.InboxRecentRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			switch req.ChatID {
			case "chat_example_dm":
				switch req.Before {
				case "":
					return extproto.InboxRecentResult{
						Messages: []extproto.Message{
							{ID: "dm_2", ChatID: "chat_example_dm", SenderName: "同事甲", Text: "第一页较早消息", Owner: &ownerFalse, At: now.Add(-2 * time.Hour).Format(time.RFC3339)},
							{ID: "dm_3", ChatID: "chat_example_dm", SenderName: "我", Text: "第一页最新消息", Owner: &ownerTrue, At: now.Add(-1 * time.Hour).Format(time.RFC3339)},
							{ID: "dm_anchor", ChatID: "chat_example_dm", SenderName: "同事甲", Text: "当前触发消息", Owner: &ownerFalse, At: now.Format(time.RFC3339)},
						},
						History: &extproto.InboxHistory{Next: "m:100"},
					}, nil
				case "m:100":
					return extproto.InboxRecentResult{
						Messages: []extproto.Message{
							{ID: "dm_0_too_old", ChatID: "chat_example_dm", SenderName: "同事甲", Text: "8天前超窗消息", Owner: &ownerFalse, At: now.Add(-8 * 24 * time.Hour).Format(time.RFC3339)},
							{ID: "dm_1", ChatID: "chat_example_dm", SenderName: "同事甲", Text: "第二页3天前消息", Owner: &ownerFalse, At: now.Add(-3 * 24 * time.Hour).Format(time.RFC3339)},
						},
						History: &extproto.InboxHistory{Next: "m:50"},
					}, nil
				}
			case "chat_example_deep":
				switch req.Before {
				case "":
					return extproto.InboxRecentResult{
						Messages: []extproto.Message{
							{ID: "d_p1", ChatID: "chat_example_deep", SenderName: "同事甲", Text: "深拉第一页", At: now.Add(-2 * time.Hour).Format(time.RFC3339)},
						},
						History: &extproto.InboxHistory{Next: "m:200"},
					}, nil
				case "m:200":
					return extproto.InboxRecentResult{
						Messages: []extproto.Message{
							{ID: "d_p2", ChatID: "chat_example_deep", SenderName: "同事甲", Text: "深拉第二页", At: now.Add(-24 * time.Hour).Format(time.RFC3339)},
						},
						History: &extproto.InboxHistory{Next: "m:100"},
					}, nil
				}
			case "chat_example_tg":
				switch req.Before {
				case "":
					return extproto.InboxRecentResult{
						Messages: []extproto.Message{
							{ID: "tg_root_1", ChatID: "chat_example_tg", SenderName: "同事甲", Text: "话题一根帖", At: now.Add(-30 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "tg_root_1", ThreadID: "th_1"}},
							{ID: "tg_reply_1", ChatID: "chat_example_tg", SenderName: "同事乙", Text: "话题一回复", At: now.Add(-20 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "tg_root_1", ThreadID: "th_1"}},
							{ID: "tg_other_1", ChatID: "chat_example_tg", SenderName: "同事丙", Text: "同群相邻话题最新进展", At: now.Add(-15 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "tg_root_2", ThreadID: "th_2"}},
						},
						History: &extproto.InboxHistory{Next: "t:10"},
					}, nil
				case "t:10":
					return extproto.InboxRecentResult{
						Messages: []extproto.Message{
							{ID: "tg_other_0", ChatID: "chat_example_tg", SenderName: "同事丙", Text: "同群更早第二页话题", At: now.Add(-48 * time.Hour).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "tg_root_0", ThreadID: "th_0"}},
						},
						History: &extproto.InboxHistory{Next: "t:5"},
					}, nil
				}
			}
		case extproto.MInboxLarkAction:
			var req extproto.InboxLarkActionRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if req.Action == "topic" && req.ChatID == "chat_example_tg" && (req.MessageID == "tg_root_1" || req.ThreadID == "th_1") {
				return extproto.InboxLarkActionResult{
					Messages: []extproto.Message{
						{ID: "tg_root_1", ChatID: "chat_example_tg", SenderName: "同事甲", Text: "话题一根帖", At: now.Add(-30 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "tg_root_1", ThreadID: "th_1"}},
						{ID: "tg_reply_1", ChatID: "chat_example_tg", SenderName: "同事乙", Text: "话题一回复", At: now.Add(-20 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "tg_root_1", ThreadID: "th_1"}},
						{ID: "tg_anchor", ChatID: "chat_example_tg", SenderName: "同事甲", Text: "当前锚点", At: now.Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "tg_root_1", ThreadID: "th_1"}},
					},
				}, nil
			}
			if req.Action == "read_message" && req.ChatID == "chat_example_dm" && req.MessageID == "dm_quote" {
				return extproto.InboxLarkActionResult{
					Messages: []extproto.Message{
						{ID: "dm_quote", ChatID: "chat_example_dm", SenderName: "同事甲", Text: "被引用的单条消息正文", At: now.Add(-4 * time.Hour).Format(time.RFC3339)},
					},
				}, nil
			}
		}
		return nil, errors.New("unexpected rpc " + method)
	})
	sp.nowFn = func() time.Time { return now }

	putLarkActionConv(t, sp, h, InboxConv{ID: "larkx:chat_example_dm", Ext: larkxID, Chat: "chat_example_dm", Name: "私聊示例", Kind: "dm", LastAt: now})
	putLarkActionConv(t, sp, h, InboxConv{ID: "larkx:chat_example_deep", Ext: larkxID, Chat: "chat_example_deep", Name: "普通群示例", Kind: chatGroup, LastAt: now})
	putLarkActionConv(t, sp, h, InboxConv{ID: "larkx:chat_example_tg", Ext: larkxID, Chat: "chat_example_tg", Name: "话题群示例", Kind: chatGroup, TopicGroup: true, LastAt: now})

	sp.mu.Lock()
	sp.st.Triggers = []*Trigger{
		{ID: "t_dm", Source: larkSource, Thread: "ext:larkx:chat_example_dm", Ref: "dm_anchor", At: now, Status: "delivered", LarkRequest: &larkRequest{Actor: larkOwner}},
		{ID: "t_tg", Source: larkSource, Thread: "ext:larkx:chat_example_tg#tg_root_1", Ref: "tg_anchor", At: now, Status: "delivered", LarkRequest: &larkRequest{Actor: larkOwner}},
	}
	sp.mu.Unlock()

	t.Run("DM 2-page cursor pagination and 7-day hard cutoff", func(t *testing.T) {
		rec1 := call(http.MethodGet, "/api/super/context?re=t_dm&pages=1", "", "")
		if rec1.Code != http.StatusOK {
			t.Fatalf("page 1 = %d %s", rec1.Code, rec1.Body)
		}
		var r1 contextAPIResponse
		if err := json.Unmarshal(rec1.Body.Bytes(), &r1); err != nil {
			t.Fatal(err)
		}
		if r1.Source != contextSourceLive || len(r1.Items) != 2 || !r1.HasMore ||
			!strings.HasPrefix(r1.NextCursor, contextCursorPrefix+"2:") || !strings.Contains(r1.NextCursor, ":m:100:") {
			t.Fatalf("unexpected page 1 response: %+v", r1)
		}
		if !strings.Contains(r1.Text, "older: duomu context --re t_dm --scope chat --before "+r1.NextCursor) {
			t.Fatalf("page 1 text missing pagination hint:\n%s", r1.Text)
		}

		// Unsigned raw cursor must be rejected even for trusted owner callers (P1-4).
		if rawBad := call(http.MethodGet, "/api/super/context?re=t_dm&before=m:100", "", ""); rawBad.Code != http.StatusBadRequest {
			t.Fatalf("owner unsigned raw cursor = %d %s, want 400", rawBad.Code, rawBad.Body)
		}

		// Expired signed cursor must be rejected (P1-4).
		sp.nowFn = func() time.Time { return now.Add(contextCursorTTL + time.Minute) }
		if expBad := call(http.MethodGet, "/api/super/context?re=t_dm&before="+url.QueryEscape(r1.NextCursor), "", ""); expBad.Code != http.StatusBadRequest || !strings.Contains(expBad.Body.String(), "过期") {
			t.Fatalf("expired cursor = %d %s, want 400 expired", expBad.Code, expBad.Body)
		}
		sp.nowFn = func() time.Time { return now }

		// Page 2 using signed cursor: 8-day-old message filtered out, 3-day-old kept,
		// and cursor stops because page 2 crossed 7-day hard cutoff (and hit 2-page cap).
		rec2 := call(http.MethodGet, "/api/super/context?re=t_dm&before="+url.QueryEscape(r1.NextCursor), "", "")
		if rec2.Code != http.StatusOK {
			t.Fatalf("page 2 = %d %s", rec2.Code, rec2.Body)
		}
		var r2 contextAPIResponse
		if err := json.Unmarshal(rec2.Body.Bytes(), &r2); err != nil {
			t.Fatal(err)
		}
		if len(r2.Items) != 1 || r2.Items[0].ID != "dm_1" || r2.HasMore || r2.NextCursor != "" {
			t.Fatalf("unexpected page 2 response: %+v", r2)
		}
		if strings.Contains(r2.Text, "8天前超窗消息") {
			t.Fatalf("8-day-old message leaked past 7-day cap:\n%s", r2.Text)
		}

		// Tampered cursor or page>2 on page-2 cursor must be rejected.
		if bad := call(http.MethodGet, "/api/super/context?re=t_dm&before="+url.QueryEscape(r1.NextCursor+"x"), "", ""); bad.Code != http.StatusBadRequest {
			t.Fatalf("tampered cursor = %d %s, want 400", bad.Code, bad.Body)
		}
		if over := call(http.MethodGet, "/api/super/context?re=t_dm&pages=2&before="+url.QueryEscape(r1.NextCursor), "", ""); over.Code != http.StatusBadRequest {
			t.Fatalf("pages=2 on page-2 cursor = %d %s, want 400", over.Code, over.Body)
		}
		// Cursor from chat_example_dm replayed against chat_example_deep must be rejected.
		if replay := call(http.MethodGet, "/api/super/context?conv=larkx:chat_example_deep&before="+url.QueryEscape(r1.NextCursor), "", ""); replay.Code != http.StatusBadRequest {
			t.Fatalf("cross-conv cursor replay = %d %s, want 400", replay.Code, replay.Body)
		}
	})

	t.Run("Single-call pages=2 hard limit caps at 2 pages and flags PageLimitReached", func(t *testing.T) {
		rec := call(http.MethodGet, "/api/super/context?conv=larkx:chat_example_deep&pages=2", "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("pages=2 = %d %s", rec.Code, rec.Body)
		}
		var r contextAPIResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if r.PagesFetched != 2 || len(r.Items) != 2 || r.Items[0].ID != "d_p2" || r.Items[1].ID != "d_p1" ||
			r.HasMore || r.NextCursor != "" || !r.PageLimitReached {
			t.Fatalf("unexpected pages=2 result: %+v", r)
		}
		if !strings.Contains(r.Text, "最多 2 页 / 7 天") {
			t.Fatalf("missing cap notice in text:\n%s", r.Text)
		}
		for _, badPath := range []string{
			"/api/super/context?conv=larkx:chat_example_deep&pages=3",
			"/api/super/context?conv=larkx:chat_example_deep&days=8",
			"/api/super/context?conv=larkx:chat_example_deep&limit=41",
			"/api/super/context?conv=larkx:chat_example_deep&limit=0",
		} {
			if bad := call(http.MethodGet, badPath, "", ""); bad.Code != http.StatusBadRequest {
				t.Fatalf("%s = %d %s, want 400", badPath, bad.Code, bad.Body)
			}
		}
	})

	t.Run("Topic group segmented dedup on scope=topic and L2 timeline pagination on scope=chat", func(t *testing.T) {
		recTopic := call(http.MethodGet, "/api/super/context?re=t_tg", "", "")
		if recTopic.Code != http.StatusOK {
			t.Fatalf("topic group scope=topic = %d %s", recTopic.Code, recTopic.Body)
		}
		var rt contextAPIResponse
		if err := json.Unmarshal(recTopic.Body.Bytes(), &rt); err != nil {
			t.Fatal(err)
		}
		if rt.Scope != ScopeTopic || !rt.TopicGroup || len(rt.Items) != 2 || len(rt.Timeline) != 1 {
			t.Fatalf("unexpected topic group response: %+v", rt)
		}
		if !rt.Items[0].IsRoot || rt.Items[0].ID != "tg_root_1" || rt.Items[1].ID != "tg_reply_1" || rt.Timeline[0].ID != "tg_other_1" {
			t.Fatalf("unexpected topic/timeline dedup: items=%+v timeline=%+v", rt.Items, rt.Timeline)
		}
		if !strings.Contains(rt.Text, "根帖 · 同事甲") || !strings.Contains(rt.Text, extGroupTimelineHeader) ||
			strings.Count(rt.Text, "话题一回复") != 1 {
			t.Fatalf("unexpected topic group rendered text:\n%s", rt.Text)
		}

		// Native thread_id query with On=true (MergeLocal=true) and cached local rows (P1-6):
		// must return actual topic body (root+reply) and keep topic replies out of timeline!
		putLarkActionConv(t, sp, h, InboxConv{
			ID: "larkx:chat_example_tg", Ext: larkxID, Chat: "chat_example_tg", Name: "话题群示例",
			Kind: chatGroup, TopicGroup: true, On: true, LastAt: now,
		})
		for _, loc := range []InboxMsg{
			{ID: "tg_root_1", Conv: "larkx:chat_example_tg", At: now.Add(-30 * time.Minute), SenderName: "同事甲", Text: "话题一根帖", LarkMessage: extproto.LarkMessage{RootID: "tg_root_1", ThreadID: "th_1"}},
			{ID: "tg_reply_1", Conv: "larkx:chat_example_tg", At: now.Add(-20 * time.Minute), SenderName: "同事乙", Text: "话题一回复", LarkMessage: extproto.LarkMessage{RootID: "tg_root_1", ThreadID: "th_1"}},
			{ID: "tg_other_1", Conv: "larkx:chat_example_tg", At: now.Add(-15 * time.Minute), SenderName: "同事丙", Text: "同群相邻话题最新进展", LarkMessage: extproto.LarkMessage{RootID: "tg_root_2", ThreadID: "th_2"}},
		} {
			if _, err := putInboxMsg(sp.db, loc); err != nil {
				t.Fatal(err)
			}
		}
		recByThread := call(http.MethodGet, "/api/super/context?conv=larkx:chat_example_tg&topic=th_1", "", "")
		if recByThread.Code != http.StatusOK {
			t.Fatalf("topic by thread_id = %d %s", recByThread.Code, recByThread.Body)
		}
		var rth contextAPIResponse
		if err := json.Unmarshal(recByThread.Body.Bytes(), &rth); err != nil {
			t.Fatal(err)
		}
		if len(rth.Items) != 3 || !rth.Items[0].IsRoot || rth.Items[0].ID != "tg_root_1" || rth.Items[1].ID != "tg_reply_1" || rth.Items[2].ID != "tg_anchor" {
			t.Fatalf("thread_id merged topic items = %+v, want [tg_root_1(root), tg_reply_1, tg_anchor]", rth.Items)
		}
		if len(rth.Timeline) != 1 || rth.Timeline[0].ID != "tg_other_1" {
			t.Fatalf("thread_id merged timeline = %+v, want only [tg_other_1]", rth.Timeline)
		}
		// With --re t_tg&topic=th_1, tg_anchor is excluded cleanly while root+reply remain intact.
		recByThreadRe := call(http.MethodGet, "/api/super/context?re=t_tg&topic=th_1", "", "")
		if recByThreadRe.Code != http.StatusOK {
			t.Fatalf("re+topic thread_id = %d %s", recByThreadRe.Code, recByThreadRe.Body)
		}
		var rthre contextAPIResponse
		if err := json.Unmarshal(recByThreadRe.Body.Bytes(), &rthre); err != nil {
			t.Fatal(err)
		}
		if len(rthre.Items) != 2 || !rthre.Items[0].IsRoot || rthre.Items[0].ID != "tg_root_1" || rthre.Items[1].ID != "tg_reply_1" ||
			len(rthre.Timeline) != 1 || rthre.Timeline[0].ID != "tg_other_1" {
			t.Fatalf("re+thread_id merged mismatch: items=%+v timeline=%+v", rthre.Items, rthre.Timeline)
		}

		// Single combined budget cap across topic Items + Timeline (P1-5):
		// limit=1 must return total 1 (current topic prioritized, 0 timeline).
		recLim1 := call(http.MethodGet, "/api/super/context?re=t_tg&limit=1", "", "")
		if recLim1.Code != http.StatusOK {
			t.Fatalf("topic group limit=1 = %d %s", recLim1.Code, recLim1.Body)
		}
		var rl1 contextAPIResponse
		if err := json.Unmarshal(recLim1.Body.Bytes(), &rl1); err != nil {
			t.Fatal(err)
		}
		if len(rl1.Items)+len(rl1.Timeline) != 1 || len(rl1.Items) != 1 || len(rl1.Timeline) != 0 || !rl1.Truncated {
			t.Fatalf("limit=1 total budget violated: items=%d timeline=%d truncated=%v", len(rl1.Items), len(rl1.Timeline), rl1.Truncated)
		}

		// Topic group --scope chat L2 deep-pull across 2 pages.
		recChat := call(http.MethodGet, "/api/super/context?re=t_tg&scope=chat&pages=2", "", "")
		if recChat.Code != http.StatusOK {
			t.Fatalf("topic group scope=chat = %d %s", recChat.Code, recChat.Body)
		}
		var rc contextAPIResponse
		if err := json.Unmarshal(recChat.Body.Bytes(), &rc); err != nil {
			t.Fatal(err)
		}
		if rc.Scope != ScopeChat || rc.PagesFetched != 2 || len(rc.Items) != 4 || rc.Items[0].ID != "tg_other_0" || rc.HasMore || !rc.PageLimitReached {
			t.Fatalf("unexpected topic group chat L2 response: %+v", rc)
		}
	})

	t.Run("Single referenced message via --msg", func(t *testing.T) {
		rec := call(http.MethodGet, "/api/super/context?re=t_dm&msg=dm_quote", "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("msg lookup = %d %s", rec.Code, rec.Body)
		}
		var r contextAPIResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if len(r.Items) != 1 || r.Items[0].ID != "dm_quote" || !strings.Contains(r.Text, "被引用的单条消息正文") {
			t.Fatalf("unexpected msg lookup result: %+v", r)
		}
	})
}

func TestContextAPIRecallSuppression48hAndPostRPC(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	var rpcGate chan struct{}
	var rpcStarted chan struct{}
	var mu sync.Mutex

	sp, h, _, _, call := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxRecent:
			mu.Lock()
			started, gate := rpcStarted, rpcGate
			mu.Unlock()
			if started != nil {
				close(started)
			}
			if gate != nil {
				<-gate
			}
			return extproto.InboxRecentResult{
				Messages: []extproto.Message{
					{ID: "m_keep", ChatID: "chat_example_rec", SenderName: "同事甲", Text: "保留的正常正文", At: now.Add(-10 * time.Minute).Format(time.RFC3339)},
					{ID: "m_live_rec", ChatID: "chat_example_rec", SenderName: "同事甲", Text: "撤回了一条消息", At: now.Add(-9 * time.Minute).Format(time.RFC3339),
						View: &extproto.MessageView{Kind: "recalled", Original: &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: "绝对不能泄露的撤回原文"}}}}},
					{ID: "m_tomb", ChatID: "chat_example_rec", SenderName: "同事甲", Text: "48h墓碑覆盖的旧缓存正文", At: now.Add(-8 * time.Minute).Format(time.RFC3339)},
					{ID: "m_out_native", ChatID: "chat_example_rec", SenderName: "我", Text: "已撤回的出箱原生消息正文", At: now.Add(-7 * time.Minute).Format(time.RFC3339)},
					{ID: "m_late_rec", ChatID: "chat_example_rec", SenderName: "同事乙", Text: "RPC飞行期间撤回的机密正文", At: now.Add(-6 * time.Minute).Format(time.RFC3339)},
				},
			}, nil
		case extproto.MInboxLarkAction:
			var req extproto.InboxLarkActionRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if req.Action == "read_message" {
				switch req.MessageID {
				case "m_feishu_recalled":
					return nil, extproto.Errorf(extproto.ErrMessageRecalled, "该消息已撤回或移除")
				case "m_feishu_notrace":
					return nil, extproto.Errorf(extproto.ErrMessageNotFound, "该消息不存在或已被移除")
				case "m_feishu_unreadable":
					return nil, extproto.Errorf(extproto.ErrMessageUnreadable, "该消息不可读取")
				case "m_transient_ok":
					return nil, extproto.Errorf(extproto.ErrInternal, "temporary gateway timeout")
				}
				return extproto.InboxLarkActionResult{
					Messages: []extproto.Message{
						{ID: req.MessageID, ChatID: "chat_example_rec", SenderName: "同事乙", Text: "单条读取不该吐出的撤回正文", At: now.Add(-5 * time.Minute).Format(time.RFC3339)},
					},
				}, nil
			}
		}
		return nil, errors.New("unexpected rpc " + method)
	})
	sp.nowFn = func() time.Time { return now }

	conv := InboxConv{ID: "larkx:chat_example_rec", Ext: larkxID, Chat: "chat_example_rec", Name: "撤回防泄露群", Kind: chatGroup, On: true, LastAt: now}
	putLarkActionConv(t, sp, h, conv)

	// Persist 48h tombstone for m_tomb, and an outbox mapping out:ref1 <-> m_out_native recalled via out:ref1.
	if _, err := sp.db.Exec(`INSERT INTO ext_msg_recalls(conv,id,at) VALUES(?,?,?)`, conv.ID, "m_tomb", now.Add(-2*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	h.store.putOut(&OutboxItem{Ref: "ref1", Conv: conv.ID, MessageID: "m_out_native", State: extproto.DeliverySent, At: now.Add(-7 * time.Minute)})
	if _, err := sp.db.Exec(`INSERT INTO ext_msg_recalls(conv,id,at) VALUES(?,?,?)`, conv.ID, "out:ref1", now.Add(-1*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}

	// Hold store.mu while RPC is in flight and enqueue an observed recall for m_late_rec
	// (tests both pending recall writer queue immediate visibility AND post-RPC recheck).
	started := make(chan struct{})
	gate := make(chan struct{})
	mu.Lock()
	rpcStarted, rpcGate = started, gate
	mu.Unlock()

	type resPair struct {
		rec *httptest.ResponseRecorder
	}
	done := make(chan resPair, 1)
	go func() {
		done <- resPair{call(http.MethodGet, "/api/super/context?conv=larkx:chat_example_rec", "", "")}
	}()

	<-started
	// Contend store.mu while enqueuing m_late_rec recall so it lives in memory queue first.
	h.store.mu.Lock()
	recCtx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
	_ = h.store.recordObservedRecalls(recCtx, conv.ID, []string{"m_late_rec"}, now)
	cancel()
	close(gate)
	// Wait briefly before unlocking store.mu so post-RPC check sees the pending recall immediately.
	time.Sleep(25 * time.Millisecond)
	h.store.mu.Unlock()

	rec := (<-done).rec
	if rec.Code != http.StatusOK {
		t.Fatalf("context recall test = %d %s", rec.Code, rec.Body)
	}
	var resp contextAPIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Items) != 1 || resp.Items[0].ID != "m_keep" {
		t.Fatalf("recalled messages were not fully suppressed: %+v", resp.Items)
	}
	for _, secret := range []string{"绝对不能泄露的撤回原文", "48h墓碑覆盖的旧缓存正文", "已撤回的出箱原生消息正文", "RPC飞行期间撤回的机密正文"} {
		if strings.Contains(resp.Text, secret) || strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("recalled payload leaked %q in %s", secret, rec.Body.String())
		}
	}

	// Single-message --msg lookup must also suppress recalled native & outbox-mapped IDs.
	mu.Lock()
	rpcStarted, rpcGate = nil, nil
	mu.Unlock()
	for _, id := range []string{"m_tomb", "m_out_native", "out:ref1", "m_late_rec", "m_live_rec"} {
		msgRec := call(http.MethodGet, "/api/super/context?conv=larkx:chat_example_rec&msg="+url.QueryEscape(id), "", "")
		if msgRec.Code != http.StatusOK {
			t.Fatalf("msg=%s status=%d %s", id, msgRec.Code, msgRec.Body)
		}
		var mr contextAPIResponse
		if err := json.Unmarshal(msgRec.Body.Bytes(), &mr); err != nil {
			t.Fatal(err)
		}
		if len(mr.Items) != 0 || strings.Contains(msgRec.Body.String(), "撤回正文") {
			t.Fatalf("recalled msg=%s leaked: %+v", id, mr)
		}
	}

	// P0-2: Hub has NOT yet received a recall push and still holds cached plaintext in ext_msgs,
	// while Feishu's authoritative read_message reports message_recalled / message_not_found / message_unreadable.
	// Must NEVER fall back to local cache plaintext, and must enqueue recall tombstones immediately!
	for _, cached := range []struct {
		id, text string
	}{
		{"m_feishu_recalled", "本地缓存旧正文-已撤回绝不能泄露"},
		{"m_feishu_notrace", "本地缓存旧正文-无痕移除绝不能泄露"},
		{"m_feishu_unreadable", "本地缓存旧正文-不可读取绝不能泄露"},
		{"m_transient_ok", "临时网络故障时允许回退的合法本地缓存"},
	} {
		if _, err := putInboxMsg(sp.db, InboxMsg{
			ID: cached.id, Conv: conv.ID, At: now.Add(-4 * time.Minute),
			SenderName: "同事甲", Text: cached.text,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"m_feishu_recalled", "m_feishu_notrace", "m_feishu_unreadable"} {
		msgRec := call(http.MethodGet, "/api/super/context?conv=larkx:chat_example_rec&msg="+url.QueryEscape(id), "", "")
		if msgRec.Code != http.StatusOK {
			t.Fatalf("authoritative removed msg=%s status=%d %s", id, msgRec.Code, msgRec.Body)
		}
		var mr contextAPIResponse
		if err := json.Unmarshal(msgRec.Body.Bytes(), &mr); err != nil {
			t.Fatal(err)
		}
		if mr.Source != contextSourceLive || len(mr.Items) != 0 || strings.Contains(msgRec.Body.String(), "绝不能泄露") {
			t.Fatalf("authoritative removed msg=%s fell back to local cache: %+v", id, mr)
		}
	}
	// Contrast: transient RPC error on a non-recalled message may still fall back to local cache.
	if okRec := call(http.MethodGet, "/api/super/context?conv=larkx:chat_example_rec&msg=m_transient_ok", "", ""); okRec.Code != http.StatusOK || !strings.Contains(okRec.Body.String(), "合法本地缓存") {
		t.Fatalf("transient RPC failure should still fall back to local cache: %d %s", okRec.Code, okRec.Body)
	}
	// Verify recall tombstones for m_feishu_recalled and m_feishu_notrace are now immediately active in store!
	recSet, err := h.store.recalledMsgIDsContext(t.Context(), conv.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if !recSet["m_feishu_recalled"] || !recSet["m_feishu_notrace"] {
		t.Fatalf("expected authoritative recall tombstones to be queued immediately, got %+v", recSet)
	}
}

func TestContextAPICallerScopeIsolation(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	openedAt := now.Add(-6 * time.Hour)

	sp, h, _, _, call := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxRecent:
			var req extproto.InboxRecentRequest
			_ = json.Unmarshal(raw, &req)
			switch req.ChatID {
			case "chat_example_tg":
				return extproto.InboxRecentResult{
					Messages: []extproto.Message{
						{ID: "pre_open", ChatID: "chat_example_tg", SenderName: "同事甲", Text: "公开前私密历史", At: now.Add(-24 * time.Hour).Format(time.RFC3339)},
						{ID: "post_open", ChatID: "chat_example_tg", SenderName: "同事乙", Text: "公开后群内时间线", At: now.Add(-1 * time.Hour).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "other_root", ThreadID: "other_th"}},
					},
					History: &extproto.InboxHistory{Next: "t:10"},
				}, nil
			case "chat_example_other":
				return extproto.InboxRecentResult{
					Messages: []extproto.Message{
						{ID: "secret_1", ChatID: "chat_example_other", SenderName: "老板", Text: "其他私聊机密", At: now.Add(-10 * time.Minute).Format(time.RFC3339)},
					},
				}, nil
			}
		case extproto.MInboxLarkAction:
			var req extproto.InboxLarkActionRequest
			_ = json.Unmarshal(raw, &req)
			if req.Action == "topic" && req.MessageID == "root_1" {
				return extproto.InboxLarkActionResult{
					Messages: []extproto.Message{
						{ID: "root_1", ChatID: req.ChatID, SenderName: "同事甲", Text: "本话题根帖", At: now.Add(-2 * time.Hour).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_1"}},
					},
				}, nil
			}
			if req.Action == "read_message" && req.MessageID == "other_topic_msg" {
				return extproto.InboxLarkActionResult{
					Messages: []extproto.Message{
						{ID: "other_topic_msg", ChatID: req.ChatID, SenderName: "同事乙", Text: "其他话题正文", At: now.Add(-1 * time.Hour).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "root_2", ThreadID: "th_2"}},
					},
				}, nil
			}
		}
		return nil, errors.New("unexpected rpc " + method)
	})
	sp.nowFn = func() time.Time { return now }

	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_example_tg", Ext: larkxID, Chat: "chat_example_tg", Name: "公开话题群", Kind: chatGroup,
		TopicGroup: true, On: true, Anyone: true, LarkPublicEpoch: 2, LarkPublicOpenedAt: openedAt, LastAt: now,
	})
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_example_grp", Ext: larkxID, Chat: "chat_example_grp", Name: "公开普通群", Kind: chatGroup,
		TopicGroup: false, On: true, Anyone: true, LarkPublicEpoch: 1, LarkPublicOpenedAt: openedAt, LastAt: now,
	})
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_example_other", Ext: larkxID, Chat: "chat_example_other", Name: "私人会话", Kind: "dm", LastAt: now,
	})

	const (
		tgWorkerPane    = "tg-worker:p1"
		grpWorkerPane   = "grp-worker:p1"
		endedWorkerPane = "ended-ext:p1"
		ownerWorkerPane = "owner-worker:p1"
	)
	sp.mu.Lock()
	sp.st.Triggers = []*Trigger{
		{ID: "t_tg", Source: larkSource, Thread: "ext:larkx:chat_example_tg#root_1", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 2}},
		{ID: "t_grp", Source: larkSource, Thread: "ext:larkx:chat_example_grp#root_1", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1}},
		{ID: "t_other", Source: larkSource, Thread: "ext:larkx:chat_example_other", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkOwner}},
		{ID: "t_revoked", Source: larkSource, Thread: "ext:larkx:chat_example_tg#root_1", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1}},
	}
	sp.st.Workers["tg-worker"] = &Worker{
		Name: "tg-worker", PaneID: tgWorkerPane, Thread: "ext:larkx:chat_example_tg#root_1",
		Conv: "larkx:chat_example_tg#root_1", ConvTrigger: "t_tg", Restricted: true,
	}
	sp.st.Workers["grp-worker"] = &Worker{
		Name: "grp-worker", PaneID: grpWorkerPane, Thread: "ext:larkx:chat_example_grp#root_1",
		Conv: "larkx:chat_example_grp#root_1", ConvTrigger: "t_grp", Restricted: true,
	}
	sp.st.Workers["ended-ext"] = &Worker{
		Name: "ended-ext", PaneID: endedWorkerPane, Thread: "ext:larkx:chat_example_tg#root_1",
		Conv: "larkx:chat_example_tg#root_1", ConvTrigger: "t_tg", Restricted: true, Ended: true,
	}
	sp.st.Workers["owner-worker"] = &Worker{
		Name: "owner-worker", PaneID: ownerWorkerPane, Thread: "ext:larkx:chat_example_other",
		Conv: "larkx:chat_example_other", ConvTrigger: "t_other",
	}
	sp.mu.Unlock()

	code, _ := sp.s.auths.newCode("machine")
	_, machineTok, err := sp.s.auths.redeem(code, "machine", "remote-node", "linux")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Topic-group restricted worker: default inferred from pane, LarkPublicOpenedAt hides pre_open,
	//    --scope chat allowed within same group, cross-conv/cross-topic/raw-before denied.
	rec := call(http.MethodGet, "/api/super/context", "", tgWorkerPane)
	if rec.Code != http.StatusOK {
		t.Fatalf("tg-worker default context = %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "公开前私密历史") || !strings.Contains(rec.Body.String(), "公开后群内时间线") {
		t.Fatalf("tg-worker LarkPublicOpenedAt boundary failed: %s", rec.Body.String())
	}
	recChat := call(http.MethodGet, "/api/super/context?re=t_tg&scope=chat", "", tgWorkerPane)
	if recChat.Code != http.StatusOK || strings.Contains(recChat.Body.String(), "公开前私密历史") || !strings.Contains(recChat.Body.String(), "公开后群内时间线") {
		t.Fatalf("tg-worker scope=chat failed: %d %s", recChat.Code, recChat.Body)
	}
	for _, path := range []string{
		"/api/super/context?conv=larkx:chat_example_other",
		"/api/super/context?re=t_other",
		"/api/super/context?re=t_tg&topic=other_root",
		"/api/super/context?re=t_tg&scope=chat&before=t:1",
		"/api/super/context?re=t_revoked",
	} {
		if bad := call(http.MethodGet, path, "", tgWorkerPane); bad.Code != http.StatusForbidden {
			t.Errorf("tg-worker %s = %d %s, want 403", path, bad.Code, bad.Body)
		}
	}

	// 2. Normal-group restricted topic worker: locked to own topic; --scope chat and --topic other denied;
	//    --msg for another topic yields 0 items.
	if okRec := call(http.MethodGet, "/api/super/context?re=t_grp", "", grpWorkerPane); okRec.Code != http.StatusOK {
		t.Fatalf("grp-worker own topic = %d %s", okRec.Code, okRec.Body)
	}
	for _, path := range []string{
		"/api/super/context?re=t_grp&scope=chat",
		"/api/super/context?re=t_grp&topic=root_2",
		"/api/super/context?conv=larkx:chat_example_other",
	} {
		if bad := call(http.MethodGet, path, "", grpWorkerPane); bad.Code != http.StatusForbidden {
			t.Errorf("grp-worker %s = %d %s, want 403", path, bad.Code, bad.Body)
		}
	}
	msgRec := call(http.MethodGet, "/api/super/context?re=t_grp&msg=other_topic_msg", "", grpWorkerPane)
	if msgRec.Code != http.StatusOK || strings.Contains(msgRec.Body.String(), "其他话题正文") {
		t.Fatalf("grp-worker --msg leaked cross-topic body: %d %s", msgRec.Code, msgRec.Body)
	}

	// 3. Owner-triggered external topic worker (P0-3) and owner conv worker:
	//    topic-bound owner worker is locked to its own topic (blocked on --topic other, --scope chat in normal group, cross-topic --msg).
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, &Trigger{
		ID: "t_grp_owner", Source: larkSource, Thread: "ext:larkx:chat_example_grp#root_1", At: now, Status: "delivered",
		LarkRequest: &larkRequest{Actor: larkOwner},
	})
	wOwnerTopic := &Worker{
		Name: "owner-topic-worker", PaneID: "owner-topic-worker:p1", Thread: "ext:larkx:chat_example_grp#root_1",
		Conv: "larkx:chat_example_grp#root_1", ConvTrigger: "t_grp_owner",
	}
	sp.st.Workers[wOwnerTopic.Name] = wOwnerTopic
	sp.mu.Unlock()
	tokOwnerTopic := issueWorkerTokenForTest(t, sp, wOwnerTopic)

	if okRec := call(http.MethodGet, "/api/super/context?re=t_grp_owner", tokOwnerTopic, ""); okRec.Code != http.StatusOK || !strings.Contains(okRec.Body.String(), "本话题根帖") {
		t.Fatalf("owner-topic-worker own topic = %d %s", okRec.Code, okRec.Body)
	}
	for _, path := range []string{
		"/api/super/context?re=t_grp_owner&topic=root_2",
		"/api/super/context?re=t_grp_owner&scope=chat",
		"/api/super/context?conv=larkx:chat_example_other",
	} {
		if bad := call(http.MethodGet, path, tokOwnerTopic, ""); bad.Code != http.StatusForbidden {
			t.Errorf("owner-topic-worker %s = %d %s, want 403", path, bad.Code, bad.Body)
		}
	}
	if msgRec := call(http.MethodGet, "/api/super/context?re=t_grp_owner&msg=other_topic_msg", tokOwnerTopic, ""); msgRec.Code != http.StatusOK || strings.Contains(msgRec.Body.String(), "其他话题正文") {
		t.Fatalf("owner-topic-worker --msg leaked cross-topic body: %d %s", msgRec.Code, msgRec.Body)
	}

	// Owner conv worker allowed on own conv, denied on other conv; human owner sees pre_open history.
	if okOwner := call(http.MethodGet, "/api/super/context?re=t_other", "", ownerWorkerPane); okOwner.Code != http.StatusOK || !strings.Contains(okOwner.Body.String(), "其他私聊机密") {
		t.Fatalf("owner-worker own conv = %d %s", okOwner.Code, okOwner.Body)
	}
	if crossOwner := call(http.MethodGet, "/api/super/context?conv=larkx:chat_example_tg", "", ownerWorkerPane); crossOwner.Code != http.StatusForbidden {
		t.Fatalf("owner-worker cross conv = %d %s, want 403", crossOwner.Code, crossOwner.Body)
	}
	if humanRec := call(http.MethodGet, "/api/super/context?conv=larkx:chat_example_tg&scope=chat", "", ""); humanRec.Code != http.StatusOK || !strings.Contains(humanRec.Body.String(), "公开前私密历史") {
		t.Fatalf("human owner should see pre-open history within 7 days: %d %s", humanRec.Code, humanRec.Body)
	}

	// 4. Ended external worker and unbound/unknown-pane machine token denied with 403.
	if ended := call(http.MethodGet, "/api/super/context?re=t_tg", "", endedWorkerPane); ended.Code != http.StatusForbidden {
		t.Fatalf("ended worker = %d %s, want 403", ended.Code, ended.Body)
	}
	if unbound := call(http.MethodGet, "/api/super/context?conv=larkx:chat_example_other", machineTok, ""); unbound.Code != http.StatusForbidden {
		t.Fatalf("unbound machine token = %d %s, want 403", unbound.Code, unbound.Body)
	}
	if unknownPane := call(http.MethodGet, "/api/super/context?conv=larkx:chat_example_other", machineTok, "unknown:p99"); unknownPane.Code != http.StatusForbidden {
		t.Fatalf("unknown-pane machine token = %d %s, want 403", unknownPane.Code, unknownPane.Body)
	}
}

func TestContextAPIEmptyPageTimeoutAndFallback(t *testing.T) {
	now := time.Now().Truncate(time.Second)

	t.Run("empty live page and page-2 failure keeps page 1", func(t *testing.T) {
		sp, h, _, _, call := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			if method != extproto.MInboxRecent {
				return nil, errors.New("unexpected")
			}
			var req extproto.InboxRecentRequest
			_ = json.Unmarshal(raw, &req)
			switch req.ChatID {
			case "chat_empty":
				return extproto.InboxRecentResult{}, nil
			case "chat_partial":
				if req.Before == "" {
					return extproto.InboxRecentResult{
						Messages: []extproto.Message{{ID: "p1", ChatID: "chat_partial", SenderName: "甲", Text: "第一页内容", At: now.Add(-time.Hour).Format(time.RFC3339)}},
						History:  &extproto.InboxHistory{Next: "m:50"},
					}, nil
				}
				return nil, errors.New("page 2 rpc error")
			}
			return nil, errors.New("unknown chat")
		})
		sp.nowFn = func() time.Time { return now }
		putLarkActionConv(t, sp, h, InboxConv{ID: "larkx:chat_empty", Ext: larkxID, Chat: "chat_empty", Kind: "dm", LastAt: now})
		putLarkActionConv(t, sp, h, InboxConv{ID: "larkx:chat_partial", Ext: larkxID, Chat: "chat_partial", Kind: "dm", LastAt: now})

		recEmpty := call(http.MethodGet, "/api/super/context?conv=larkx:chat_empty", "", "")
		if recEmpty.Code != http.StatusOK {
			t.Fatalf("empty page = %d %s", recEmpty.Code, recEmpty.Body)
		}
		var re contextAPIResponse
		_ = json.Unmarshal(recEmpty.Body.Bytes(), &re)
		if re.Source != contextSourceLive || len(re.Items) != 0 || re.HasMore || !strings.Contains(re.Text, "无匹配上下文") {
			t.Fatalf("unexpected empty page response: %+v", re)
		}

		recPartial := call(http.MethodGet, "/api/super/context?conv=larkx:chat_partial&pages=2", "", "")
		if recPartial.Code != http.StatusOK {
			t.Fatalf("partial pages=2 = %d %s", recPartial.Code, recPartial.Body)
		}
		var rp contextAPIResponse
		_ = json.Unmarshal(recPartial.Body.Bytes(), &rp)
		if rp.PagesFetched != 1 || len(rp.Items) != 1 || rp.Items[0].ID != "p1" || !rp.HasMore || rp.NextCursor == "" {
			t.Fatalf("page-2 failure did not preserve page-1 gracefully: %+v", rp)
		}
	})

	t.Run("offline extension falls back to local on page 1 and unavailable on before cursor", func(t *testing.T) {
		sp, h, _, _, call := newContextAPITestEnv(t, nil)
		sp.nowFn = func() time.Time { return now }
		putLarkActionConv(t, sp, h, InboxConv{ID: "larkx:chat_offline", Ext: larkxID, Chat: "chat_offline", Kind: "dm", On: true, LastAt: now})
		if _, err := putInboxMsg(sp.db, InboxMsg{ID: "loc1", Conv: "larkx:chat_offline", At: now.Add(-30 * time.Minute), SenderName: "同事甲", Text: "本地兜底消息"}); err != nil {
			t.Fatal(err)
		}
		rec1 := call(http.MethodGet, "/api/super/context?conv=larkx:chat_offline", "", "")
		if rec1.Code != http.StatusOK {
			t.Fatalf("offline page 1 = %d %s", rec1.Code, rec1.Body)
		}
		var r1 contextAPIResponse
		_ = json.Unmarshal(rec1.Body.Bytes(), &r1)
		if r1.Source != contextSourceLocal || len(r1.Items) != 1 || r1.Items[0].ID != "loc1" {
			t.Fatalf("offline page 1 should fall back to local: %+v", r1)
		}

		// With signed --before cursor while offline, must return unavailable rather than page-1 local rows.
		signedCursor := sp.s.encodeContextCursor(now, "larkx:chat_offline", ScopeChat, "", 2, "m:10")
		rec2 := call(http.MethodGet, "/api/super/context?conv=larkx:chat_offline&before="+url.QueryEscape(signedCursor), "", "")
		if rec2.Code != http.StatusOK {
			t.Fatalf("offline page 2 = %d %s", rec2.Code, rec2.Body)
		}
		var r2 contextAPIResponse
		_ = json.Unmarshal(rec2.Body.Bytes(), &r2)
		if r2.Source != contextSourceUnavailable || len(r2.Items) != 0 {
			t.Fatalf("offline before page must return unavailable: %+v", r2)
		}

		// Offline native thread_id query in a topic group (P1-6): must return topic items and keep them out of timeline.
		putLarkActionConv(t, sp, h, InboxConv{
			ID: "larkx:chat_tg_offline", Ext: larkxID, Chat: "chat_tg_offline", Kind: chatGroup,
			TopicGroup: true, On: true, LastAt: now,
		})
		for _, loc := range []InboxMsg{
			{ID: "off_root_1", Conv: "larkx:chat_tg_offline", At: now.Add(-30 * time.Minute), SenderName: "甲", Text: "离线话题一根帖", LarkMessage: extproto.LarkMessage{RootID: "off_root_1", ThreadID: "off_th_1"}},
			{ID: "off_reply_1", Conv: "larkx:chat_tg_offline", At: now.Add(-20 * time.Minute), SenderName: "乙", Text: "离线话题一回复", LarkMessage: extproto.LarkMessage{RootID: "off_root_1", ThreadID: "off_th_1"}},
			{ID: "off_other_1", Conv: "larkx:chat_tg_offline", At: now.Add(-10 * time.Minute), SenderName: "丙", Text: "离线同群其他话题", LarkMessage: extproto.LarkMessage{RootID: "off_root_2", ThreadID: "off_th_2"}},
		} {
			if _, err := putInboxMsg(sp.db, loc); err != nil {
				t.Fatal(err)
			}
		}
		recOffTh := call(http.MethodGet, "/api/super/context?conv=larkx:chat_tg_offline&topic=off_th_1", "", "")
		if recOffTh.Code != http.StatusOK {
			t.Fatalf("offline thread_id = %d %s", recOffTh.Code, recOffTh.Body)
		}
		var roth contextAPIResponse
		_ = json.Unmarshal(recOffTh.Body.Bytes(), &roth)
		if roth.Source != contextSourceLocal || len(roth.Items) != 2 || !roth.Items[0].IsRoot ||
			roth.Items[0].ID != "off_root_1" || roth.Items[1].ID != "off_reply_1" ||
			len(roth.Timeline) != 1 || roth.Timeline[0].ID != "off_other_1" {
			t.Fatalf("offline native thread_id mismatch: %+v", roth)
		}
	})

	t.Run("topic group total budget cap at limit=40 never exceeds 40 combined items", func(t *testing.T) {
		var topicMsgs, recentMsgs []extproto.Message
		for i := 0; i < 38; i++ {
			id := "tm_" + string(rune('a'+i/26)) + string(rune('a'+i%26))
			topicMsgs = append(topicMsgs, extproto.Message{
				ID: id, ChatID: "chat_tg_cap40", SenderName: "甲", Text: "话题消息",
				At:          now.Add(-time.Duration(50-i) * time.Minute).Format(time.RFC3339),
				LarkMessage: extproto.LarkMessage{RootID: "tm_aa", ThreadID: "th_cap40"},
			})
		}
		for i := 0; i < 6; i++ {
			id := "tl_" + string(rune('a'+i))
			recentMsgs = append(recentMsgs, extproto.Message{
				ID: id, ChatID: "chat_tg_cap40", SenderName: "乙", Text: "同群时间线消息",
				At:          now.Add(-time.Duration(10-i) * time.Minute).Format(time.RFC3339),
				LarkMessage: extproto.LarkMessage{RootID: "other_root", ThreadID: "other_th"},
			})
		}
		sp, h, _, _, call := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case extproto.MInboxLarkAction:
				return extproto.InboxLarkActionResult{Messages: topicMsgs}, nil
			case extproto.MInboxRecent:
				return extproto.InboxRecentResult{Messages: recentMsgs}, nil
			}
			return nil, errors.New("unexpected")
		})
		sp.nowFn = func() time.Time { return now }
		putLarkActionConv(t, sp, h, InboxConv{
			ID: "larkx:chat_tg_cap40", Ext: larkxID, Chat: "chat_tg_cap40", Kind: chatGroup,
			TopicGroup: true, LastAt: now,
		})
		rec := call(http.MethodGet, "/api/super/context?conv=larkx:chat_tg_cap40&topic=tm_aa&limit=40", "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("limit=40 = %d %s", rec.Code, rec.Body)
		}
		var r40 contextAPIResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &r40); err != nil {
			t.Fatal(err)
		}
		if len(r40.Items) != 38 || len(r40.Timeline) != 2 || len(r40.Items)+len(r40.Timeline) != 40 || !r40.Truncated {
			t.Fatalf("limit=40 combined cap failed: items=%d timeline=%d truncated=%v", len(r40.Items), len(r40.Timeline), r40.Truncated)
		}
	})

	t.Run("slow RPC timeout falls back gracefully without 500", func(t *testing.T) {
		prevTimeout := contextL2Timeout
		contextL2Timeout = 120 * time.Millisecond
		t.Cleanup(func() { contextL2Timeout = prevTimeout })
		block := make(chan struct{})
		t.Cleanup(func() { close(block) })
		sp, h, _, _, call := newContextAPITestEnv(t, func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			select {
			case <-block:
				return extproto.InboxRecentResult{}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		sp.nowFn = func() time.Time { return now }
		putLarkActionConv(t, sp, h, InboxConv{ID: "larkx:chat_slow", Ext: larkxID, Chat: "chat_slow", Kind: "dm", LastAt: now})

		rec := call(http.MethodGet, "/api/super/context?conv=larkx:chat_slow", "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("timeout context = %d %s, want 200 unavailable fallback", rec.Code, rec.Body)
		}
		var r contextAPIResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &r)
		if r.Source != contextSourceUnavailable || !strings.Contains(r.Text, "不可用") {
			t.Fatalf("unexpected timeout response: %+v", r)
		}
	})
}
