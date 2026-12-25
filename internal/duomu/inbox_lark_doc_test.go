package duomu

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const fixtureDocNotice = "7000000000000000012"
const fixtureDocOtherNotice = "7000000000000000013"

func fixtureLarkDoc(at time.Time) extproto.Message {
	src := extproto.LarkDocSource{Account: "feishu:1001", FeedID: "1002", Token: "doc_example", Type: 8}
	return extproto.Message{
		ID: "doc:" + fixtureDocNotice, ChatID: larkDocChat(src), ChatKind: "doc", Chat: "示例发布文档",
		Text: "核对回滚阈值", SenderName: "示例作者", At: at.Format(time.RFC3339), AtMe: true,
		Doc: &extproto.LarkDocEvent{Source: src, Notice: extproto.LarkDocNotice{
			ID: fixtureDocNotice, Kind: "comment", FeedID: src.FeedID, CommentID: "example_comment", Unread: true,
		}},
	}
}

func TestLarkDocNoticePersistence(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	st := h.store
	now := time.Now().Truncate(time.Second)
	m := fixtureLarkDoc(now)
	legacy := m
	legacy.ChatID, legacy.Doc, legacy.At = "doc:"+m.Doc.Source.FeedID, nil, now.Add(-time.Minute).Format(time.RFC3339)
	for _, in := range []extproto.Message{legacy, m, m} {
		if err := st.receiveLarkDoc(in); err != nil {
			t.Fatal(err)
		}
	}
	id := convID(larkxID, m.ChatID)
	if c, _ := st.conv(convID(larkxID, legacy.ChatID)); c.ID != id || c.Unread != 1 || !c.AtMe {
		t.Fatalf("legacy alias or notification deduplication failed: %+v", c)
	}
	if err := st.markLarkDoc(id, fixtureDocNotice, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.receiveLarkDoc(m); err != nil {
		t.Fatal(err)
	}
	newer := fixtureLarkDoc(now.Add(time.Minute))
	newer.ID, newer.Doc.Notice.ID = "doc:"+fixtureDocOtherNotice, fixtureDocOtherNotice
	if err := st.receiveLarkDoc(newer); err != nil {
		t.Fatal(err)
	}
	c, _ := st.conv(id)
	if c.Unread != 1 || c.AppUnread != 2 {
		t.Fatalf("deduplication or local read regressed: %+v", c)
	}
	if rows := st.msgs(id, time.Time{}); len(rows) != 2 || rows[0].DocNotice == nil || !rows[0].DocNotice.Seen || rows[1].DocNotice.Seen {
		t.Fatalf("invalid persisted document messages: %+v", rows)
	}
	if err := st.updateLarkDocRead(id, fixtureDocNotice, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := st.receiveLarkDoc(m); err != nil {
		t.Fatal(err)
	}
	c, _ = st.conv(id)
	if c.Unread != 1 || c.AppUnread != 1 {
		t.Fatalf("read replay changed a newer notice: %+v", c)
	}
	matches, err := st.searchMessages(t.Context(), "示例作者", m.Doc.Source.Account)
	if err != nil || !slices.Contains(matches, id) {
		t.Fatalf("document author search = %v, %v", matches, err)
	}
}

func TestLarkDocNoticeQueries(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	st := h.store
	at := time.Now().UTC()
	event := fixtureLarkDoc(at)
	other := fixtureLarkDoc(at)
	other.Doc.Source.Account = "other"
	other.ChatID = larkDocChat(other.Doc.Source)
	other.Doc.Notice.CommentID = "other_comment"
	for _, m := range []extproto.Message{event, other} {
		if err := st.receiveLarkDoc(m); err != nil {
			t.Fatal(err)
		}
	}
	conv := convID(larkxID, event.ChatID)
	tx, err := st.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackLarkDoc(tx)
	insert := func(id string, at time.Time, notice *extproto.LarkDocNotice) {
		t.Helper()
		if _, err := putInboxMsg(tx, InboxMsg{ID: id, Conv: conv, At: at, DocNotice: notice}); err != nil {
			t.Fatal(err)
		}
	}
	legacy := "doc:" + fixtureDocOtherNotice
	insert(legacy, at.Add(-time.Minute), nil)
	for n := 38; n > 0; n-- {
		id := strconv.Itoa(n)
		insert("doc:"+id, at.Add(time.Duration(n)*time.Second), &extproto.LarkDocNotice{ID: id})
	}
	for n := range 960 {
		insert("doc-content:"+strconv.Itoa(n), at, nil)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	all, err := st.readMsgs(conv, time.Time{})
	if err != nil || len(all) != 1000 {
		t.Fatalf("full rows = %d, err = %v", len(all), err)
	}
	want := slices.DeleteFunc(all, func(m InboxMsg) bool { return strings.HasPrefix(m.ID, "doc-content:") })
	got := st.larkDocNotices(conv)
	if len(got) != 40 || got[0].ID != legacy || got[0].DocNotice != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("document rows = %d, expected 40 rows in the original time order including the legacy row", len(got))
	}
	for _, m := range []extproto.Message{event, other} {
		if notice := st.larkDocNotice(convID(larkxID, m.ChatID), fixtureDocNotice); !reflect.DeepEqual(notice, &m.Doc.Notice) {
			t.Fatalf("document notice = %+v, want %+v", notice, m.Doc.Notice)
		}
	}
	if st.larkDocNotice(conv, fixtureDocOtherNotice) != nil || st.larkDocNotice(convID(larkxID, other.ChatID), "1") != nil {
		t.Fatal("a legacy row or another conversation supplied structured notice details")
	}
}

func TestLarkDocReadBack(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	for _, tc := range []struct {
		name   string
		config map[string]any
		want   bool
	}{
		{name: "unset", want: true},
		{name: "off", config: map[string]any{"doc_read_back": false}, want: false},
		{name: "on", config: map[string]any{"doc_read_back": true}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.mu.Lock()
			h.sets[larkxID] = ExtSetting{ID: larkxID, Config: tc.config}
			h.mu.Unlock()
			if got := h.larkDocReadBack(); got != tc.want {
				t.Fatalf("larkDocReadBack() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestLarkDocActionBoundToStoredSourceAndConfirmation(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	sp.s.token = "fixture"
	m := fixtureLarkDoc(time.Now())
	const avatar = "https://images.feishucdn.com/fixture.png?access=fixture_secret"
	m.SenderAvatar = avatar
	m.Doc.Notice.Parts = []extproto.LarkDocReplyPart{{Text: "@你", Mention: "self"}}
	if err := h.store.receiveLarkDoc(m); err != nil {
		t.Fatal(err)
	}
	catalog := &extproto.LarkInbox{
		Emoji: []extproto.LarkEmoji{{Key: "FROWN", Label: "皱眉", URL: avatar}}, RecentEmoji: []string{"FROWN"},
	}
	hubConn, connectorConn := net.Pipe()
	defer hubConn.Close()
	defer connectorConn.Close()
	received := make(chan extproto.LarkDocRequest, 8)
	local := extproto.NewPeer(hubConn, hubConn, "hub", nil, nil)
	remote := extproto.NewPeer(connectorConn, connectorConn, "doc-test", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var req extproto.LarkDocRequest
		if err := json.Unmarshal(raw, &req); err != nil || method != extproto.MInboxLarkDoc {
			t.Errorf("unexpected connector call %s: %v", method, err)
		}
		received <- req
		switch req.Action {
		case "emoji":
			return extproto.LarkDocResult{Lark: catalog}, nil
		case "list":
			if strings.HasSuffix(req.Source.URL, "/unsupported") {
				return nil, extproto.Errorf("unsupported", "fixture")
			}
			if strings.HasSuffix(req.Source.URL, "/unavailable") {
				return nil, extproto.Errorf("web_unavailable", "fixture")
			}
			return extproto.LarkDocResult{CanReply: true, Lark: catalog, Comments: []extproto.LarkDocComment{
				{ID: "example_comment", Quote: "示例引用", Replies: []extproto.LarkDocReply{{ID: "r1", Text: "测试正文", At: time.Now().Unix(), Avatar: avatar},
					{ID: "r2", Text: "楼层回复", Avatar: "https://not-allowed.example/fixture.png"}}},
			}}, nil
		case "prepare_reply":
			return extproto.LarkDocResult{Account: "示例账号"}, nil
		case "reply":
			return extproto.LarkDocResult{Reply: &extproto.LarkDocReply{ID: "r2", Text: req.Text, At: time.Now().Unix(), Avatar: avatar}}, nil
		case "read":
			return extproto.LarkDocResult{Status: "read"}, nil
		}
		return nil, extproto.Errorf("unexpected", "unexpected action")
	}, nil)
	go local.Serve(t.Context())
	go remote.Serve(t.Context())
	manifest := fakeManifest(larkxID, "receive")
	manifest.Permissions.Network = []string{"*.feishucdn.com"}
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capLarkDoc)
	run := &extRun{h: h, man: manifest, peer: local, proc: extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK, AccountID: m.Doc.Source.Account}}
	h.mu.Lock()
	h.cat[larkxID], h.runs[larkxID] = manifest, run
	h.mu.Unlock()
	cid := convID(larkxID, m.ChatID)
	get := httptest.NewRecorder()
	sp.s.inboxConv(get, httptest.NewRequest("GET", "/api/inbox/conv?id="+url.QueryEscape(cid), nil))
	if get.Code != 200 || !strings.Contains(get.Body.String(), "示例引用") || strings.Contains(get.Body.String(), "doc_example") {
		t.Fatalf("document detail response %d: %s", get.Code, get.Body)
	}
	var view struct {
		Msgs []InboxMsg
		Lark *extproto.LarkInbox
		Doc  struct{ Result extproto.LarkDocResult }
	}
	if err := json.Unmarshal(get.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	reply := view.Doc.Result.Comments[0].Replies
	notice := view.Msgs[0]
	proxy := notice.Avatar
	if view.Lark == nil || len(view.Lark.Emoji) != 1 || view.Lark.Emoji[0].URL != proxy ||
		view.Lark.Emoji[0].Label != "皱眉" || !slices.Equal(view.Lark.RecentEmoji, []string{"FROWN"}) {
		t.Fatalf("missing proxied document emoji catalog: %+v", view.Lark)
	}
	if strings.Contains(get.Body.String(), "fixture_secret") || strings.Contains(get.Body.String(), "feishucdn.com") ||
		!strings.HasPrefix(proxy, "/api/inbox/avatar?") || reply[0].Avatar != proxy || reply[1].Avatar != "" ||
		!slices.Equal(notice.DocNotice.Parts, m.Doc.Notice.Parts) {
		t.Fatalf("unsafe or missing avatar/mention data: %s", get.Body.String())
	}
	if err := os.MkdirAll(avatarDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	picture := []byte("\x89PNG\r\n\x1a\nfixture")
	if err := os.WriteFile(filepath.Join(avatarDir(), avatarKey(avatar)), picture, 0o600); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]int{
		proxy: http.StatusOK, proxy + "x": http.StatusNotFound,
		strings.Replace(proxy, url.QueryEscape(cid), "different", 1): http.StatusNotFound,
	} {
		w := httptest.NewRecorder()
		sp.s.inboxAvatar(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want || want == http.StatusOK && w.Body.String() != string(picture) {
			t.Fatalf("document avatar endpoint: status %d want %d", w.Code, want)
		}
	}
	take := func(action string) extproto.LarkDocRequest {
		t.Helper()
		select {
		case got := <-received:
			if got.Action != action || got.Source != m.Doc.Source {
				t.Fatalf("request = %+v, expected %s for persisted source", got, action)
			}
			return got
		default:
			t.Fatalf("missing %s connector call", action)
			return extproto.LarkDocRequest{}
		}
	}
	take("list")
	for _, tt := range []struct{ path, status string }{
		{"unsupported", "unsupported"}, {"unavailable", "web_unavailable"},
		{"", "notifications_only"}, {"legacy", "notifications_only"},
	} {
		t.Run(tt.status+"/"+tt.path, func(t *testing.T) {
			c, _ := h.store.conv(cid)
			source := extproto.LarkDocSource{Account: m.Doc.Source.Account}
			c.Doc = nil
			if tt.path != "legacy" {
				source = m.Doc.Source
				source.Type, source.URL = 2, ""
				if tt.path != "" {
					source.URL = "https://example.feishu.cn/docx/" + tt.path
				}
				c.Doc = &source
			}
			w := httptest.NewRecorder()
			sp.s.inboxLarkDocDetail(w, httptest.NewRequest("GET", "/api/inbox/conv?id="+url.QueryEscape(cid), nil), c)
			var got struct {
				Lark *extproto.LarkInbox
				Doc  struct{ Result extproto.LarkDocResult }
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusOK || got.Doc.Result.Status != tt.status ||
				got.Lark == nil || len(got.Lark.Emoji) != 1 || got.Lark.Emoji[0].URL != proxy {
				t.Fatalf("fallback detail %d: %s", w.Code, w.Body)
			}
			actions := []string{"emoji"}
			if source.URL != "" {
				actions = append([]string{"list"}, actions...)
			}
			for _, action := range actions {
				select {
				case req := <-received:
					if req.Action != action || req.Source != source {
						t.Fatalf("unexpected connector request: %+v", req)
					}
				default:
					t.Fatalf("missing %s connector request", action)
				}
			}
		})
	}
	post := func(body map[string]any, code int) map[string]string {
		t.Helper()
		body["id"] = cid
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		sp.s.inboxLarkDoc(w, httptest.NewRequest(http.MethodPost, "/api/inbox/lark-doc", strings.NewReader(string(data))))
		if w.Code != code {
			t.Fatalf("status %d want %d: %s", w.Code, code, w.Body)
		}
		result := map[string]string{}
		if body["action"] == "prepare_reply" {
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		}
		if body["action"] == "reply" && code == http.StatusOK {
			var reply extproto.LarkDocResult
			if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Reply == nil || reply.Reply.Avatar != proxy {
				t.Fatalf("reply avatar: %s, %v", w.Body.String(), err)
			}
		}
		return result
	}
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Config: map[string]any{"doc_read_back": false}}
	h.mu.Unlock()
	post(map[string]any{"action": "read", "notice": fixtureDocNotice}, http.StatusConflict)
	post(map[string]any{"action": "read", "notice": fixtureDocOtherNotice}, http.StatusNotFound)
	prepared := post(map[string]any{"action": "prepare_reply", "comment": "example_comment", "text": "回复正文"}, http.StatusOK)
	take("prepare_reply")
	request := map[string]any{"action": "reply", "comment": "example_comment", "text": "修改过的正文",
		"ref": prepared["ref"], "proof": prepared["proof"], "source": map[string]string{"token": "untrusted"}}
	post(request, http.StatusBadRequest)
	request["text"] = "回复正文"
	post(request, http.StatusOK)
	take("reply")

	// prepare_reply with ai_footer=true renders and HMAC-binds the AI footer into prepared["text"].
	preparedFooter := post(map[string]any{"action": "prepare_reply", "comment": "example_comment", "text": "草稿正文", "ai_footer": true}, http.StatusOK)
	take("prepare_reply")
	if !strings.HasPrefix(preparedFooter["text"], "草稿正文\n\n") || !strings.Contains(preparedFooter["text"], "AI") {
		t.Fatalf("prepared footer text = %q, want AI footer appended", preparedFooter["text"])
	}
	post(map[string]any{"action": "reply", "comment": "example_comment", "text": "草稿正文",
		"ref": preparedFooter["ref"], "proof": preparedFooter["proof"]}, http.StatusBadRequest)
	post(map[string]any{"action": "reply", "comment": "example_comment", "text": preparedFooter["text"],
		"ref": preparedFooter["ref"], "proof": preparedFooter["proof"]}, http.StatusOK)
	if sentFooter := take("reply"); sentFooter.Text != preparedFooter["text"] {
		t.Fatalf("sent doc reply text = %q, want %q", sentFooter.Text, preparedFooter["text"])
	}

	// Extension NoFooter suppresses AI footer even if ai_footer=true is requested.
	h.cat[larkxID].Contributes.Channel.NoFooter = true
	preparedNoFooter := post(map[string]any{"action": "prepare_reply", "comment": "example_comment", "text": "无尾标正文", "ai_footer": true}, http.StatusOK)
	take("prepare_reply")
	if preparedNoFooter["text"] != "无尾标正文" {
		t.Fatalf("no_footer prepared text = %q, want raw text", preparedNoFooter["text"])
	}
	h.cat[larkxID].Contributes.Channel.NoFooter = false

	h.mu.Lock()
	delete(h.sets, larkxID)
	h.mu.Unlock()
	post(map[string]any{"action": "read", "notice": fixtureDocNotice}, http.StatusOK)
	if req := take("read"); req.Notice != fixtureDocNotice {
		t.Fatalf("unexpected document read scope: %+v", req)
	}
	run.mu.Lock()
	run.status.AccountID = "feishu:1009"
	run.mu.Unlock()
	post(map[string]any{"action": "list"}, http.StatusNotFound)
}

func TestLarkDocWatermarkAfterMigrationAndMarkAll(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	st := h.store
	at := time.Now().Truncate(time.Second)
	first := fixtureLarkDoc(at)
	legacy := first
	legacy.ChatID, legacy.Doc = "doc:"+first.Doc.Source.FeedID, nil
	if err := st.receiveLarkDoc(legacy); err != nil {
		t.Fatal(err)
	}
	legacyID := convID(larkxID, legacy.ChatID)
	if err := st.markLarkDoc(legacyID, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := st.receiveLarkDoc(first); err != nil {
		t.Fatal(err)
	}
	receive := func(id string, at time.Time) {
		t.Helper()
		event := fixtureLarkDoc(at)
		event.ID, event.Doc.Notice.ID = "doc:"+id, id
		if err := st.receiveLarkDoc(event); err != nil {
			t.Fatal(err)
		}
	}
	receive("7000000000000000021", at.Add(-time.Minute))
	id := convID(larkxID, first.ChatID)
	if c, _ := st.conv(id); c.Unread != 0 || !c.DocReadAt.Equal(at) {
		t.Fatalf("migrated watermark: %+v", c)
	}
	if c, ok := st.update(legacyID, func(c *InboxConv) { c.Pinned = true }); !ok || c.ID != id || !c.Pinned {
		t.Fatalf("pin changed the legacy alias instead of the canonical row: %+v", c)
	}
	receive("7000000000000000022", at.Add(time.Minute))
	if err := st.markLarkDoc(id, "", nil); err != nil {
		t.Fatal(err)
	}
	// A later delivery from the same time window stays read after a hub restart.
	st = newExtStore(h.store.db)
	receive("7000000000000000023", at.Add(30*time.Second))
	receive("7000000000000000024", at.Add(2*time.Minute))
	if c, _ := st.conv(id); c.Unread != 1 || c.AppUnread != 5 || !c.DocReadAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("local watermark after restart: %+v", c)
	}
}

func TestLarkDocSearchAccountIsolationAndPurge(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	first := fixtureLarkDoc(time.Now())
	second := fixtureLarkDoc(time.Now())
	second.Doc.Source.Account = "feishu:1009"
	second.Doc.Source.FeedID, second.Doc.Notice.FeedID = "1009", "1009"
	second.ChatID = larkDocChat(second.Doc.Source)
	for _, m := range []extproto.Message{first, second} {
		if err := h.store.receiveLarkDoc(m); err != nil {
			t.Fatal(err)
		}
	}
	run := &extRun{h: h, man: fakeManifest(larkxID, "receive")}
	h.mu.Lock()
	h.runs[larkxID] = run
	h.mu.Unlock()
	firstID, secondID := convID(larkxID, first.ChatID), convID(larkxID, second.ChatID)
	remember := func(account string) {
		run.rememberStatus(extproto.Status{State: extproto.StateOK, AccountID: account}, time.Now())
	}
	remember(first.Doc.Source.Account)
	for _, id := range []string{firstID, secondID} {
		if _, err := putInboxMsg(sp.db, InboxMsg{ID: "doc-content:example", Conv: id, At: time.Now(), Text: "示例讨论缓存"}); err != nil {
			t.Fatal(err)
		}
	}
	find := func(query string, want ...string) {
		t.Helper()
		w := httptest.NewRecorder()
		sp.s.inboxSearch(w, httptest.NewRequest("GET", "/api/inbox/search?q="+url.QueryEscape(query), nil))
		var response struct{ Matches []string }
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || !slices.Equal(response.Matches, want) {
			t.Fatalf("search = %s (%v), want %v", w.Body, err, want)
		}
	}
	find("示例讨论缓存", firstID)
	remember(second.Doc.Source.Account)
	find("示例讨论缓存", secondID)
	matches, err := h.store.searchMessages(t.Context(), "示例讨论缓存", first.Doc.Source.Account)
	if err != nil || len(matches) != 0 {
		t.Fatalf("switched-out cache was retained: %v, %v", matches, err)
	}
	run.rememberStatus(extproto.Status{State: extproto.StateNotSignedIn}, time.Now())
	find("示例讨论缓存")
	if matches, err := h.store.searchMessages(t.Context(), "示例讨论缓存", second.Doc.Source.Account); err != nil || len(matches) != 0 {
		t.Fatalf("signed-out cache was retained: %v, %v", matches, err)
	}
}
