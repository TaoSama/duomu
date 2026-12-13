package collie

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
)

// kbSourcesEnv is an ext hub with a running KB engine and one Feishu chat.
func kbSourcesEnv(t *testing.T) (*Super, *extHost, string) {
	t.Helper()
	sp, h, _ := newExtTestHub(t)
	if _, _, err := h.fileIncoming(fakeManifest(larkxID, "receive"), incomingMsg{Chat: "g1", ChatName: "发布群", ChatKind: "dm",
		ID: "seed", SenderName: "小林", At: time.Now(), Live: true, Text: "seed"}); err != nil {
		t.Fatal(err)
	}
	convID := larkxID + ":g1"
	if _, ok := h.store.conv(convID); !ok {
		t.Fatal("inbox conversation was not stored")
	}
	engine, err := newKBEngine(sp)
	if err != nil {
		t.Fatal(err)
	}
	sp.kb = engine
	startKBEngine(t, sp)
	return sp, h, convID
}

func archiveKBEvents(t *testing.T, sp *Super, events ...kbEvent) *kbObject {
	t.Helper()
	for _, ev := range events {
		if err := sp.kb.ingest.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	objs, err := (&kbObjectStore{db: sp.db}).list([]string{kbKindChat, kbKindDoc}, 10)
	if err != nil || len(objs) != 1 {
		t.Fatalf("archived raw objects: %d err=%v", len(objs), err)
	}
	return &objs[0]
}

func TestKBSourceViewsCarryInboxConversationAndMessage(t *testing.T) {
	sp, h, convID := kbSourcesEnv(t)
	sent := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	view := &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: "发布说明"}}}
	// Only some conversations keep their lines in ext_msgs; store this one.
	h.store.addMsg(InboxMsg{ID: "kept", Conv: convID, At: sent, SenderName: "小林", Text: "发布说明", View: view})
	listView := &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: "第一项"}}}
	src := "ext:" + larkxID
	obj := archiveKBEvents(t, sp,
		kbEvent{Source: src, Ref: convID, MsgID: "kept", Sender: "小林", ChatKind: "dm", Text: "发布说明"},
		kbEvent{Source: src, Ref: convID, MsgID: "aged", Sender: "小周", SenderID: "u2", At: sent.Add(-time.Hour), ChatKind: "dm", Text: "- 第一项\n- 第二项", View: listView},
		kbEvent{Source: src, Ref: convID, MsgID: "legacy", Sender: "小周", ChatKind: "dm", Text: "旧行"},
	)
	views, err := sp.s.kbSourceViews(obj)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 3 {
		t.Fatalf("source rows: %+v", views)
	}
	byMsg := map[string]kbSourceView{}
	for _, v := range views {
		if v.Conv == nil || v.Conv.ID != convID || v.Conv.Name != "发布群" || v.Conv.Ext != larkxID || v.Msg == nil {
			t.Fatalf("source %s lacks its inbox conversation or message: %+v", v.Locator, v)
		}
		byMsg[v.Locator] = v
	}
	if kept := byMsg["kept"]; kept.Msg.View == nil || !kept.Msg.At.Equal(sent) || kept.Recoverable {
		t.Fatalf("kept inbox message should keep its rich view and time: %+v", kept)
	}
	if aged := byMsg["aged"]; aged.Msg.View == nil || aged.Msg.Text != "- 第一项\n- 第二项" || aged.Msg.Sender != "u2" ||
		aged.Msg.SenderName != "小周" || !aged.Msg.At.Equal(sent.Add(-time.Hour)) || aged.Recoverable {
		t.Fatalf("a message no longer in the inbox falls back to the archived line, its view and send time: %+v", aged)
	}
	if legacy := byMsg["legacy"]; legacy.Msg.View != nil || legacy.Msg.Text != "旧行" || !legacy.Msg.At.IsZero() || !legacy.Recoverable {
		t.Fatalf("a text-only line keeps its text, claims no send time and can be read back: %+v", legacy)
	}
	if views[0].Locator != "aged" || views[1].Locator != "kept" {
		t.Fatalf("lines with a send time follow it, not archive order: %s, %s", views[0].Locator, views[1].Locator)
	}
}

func TestKBSourceViewsOrderBySendTimeNotMessageID(t *testing.T) {
	sp, _, convID := kbSourcesEnv(t)
	base := time.Date(2026, 12, 11, 23, 50, 0, 0, time.UTC)
	src := "ext:" + larkxID
	// Delivered late and in reverse: "a" sorts first by ID but was sent last,
	// across midnight; two senders share a display name.
	obj := archiveKBEvents(t, sp,
		kbEvent{Source: src, Ref: convID, MsgID: "b", Sender: "同名", SenderID: "u1", At: base, ChatKind: "dm", Text: "one"},
		kbEvent{Source: src, Ref: convID, MsgID: "a", Sender: "同名", SenderID: "u2", At: base.Add(20 * time.Minute), ChatKind: "dm", Text: "two"},
	)
	views, err := sp.s.kbSourceViews(obj)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 2 || views[0].Locator != "b" || views[1].Locator != "a" {
		t.Fatalf("send time orders the thread: %+v", views)
	}
	if views[0].Msg.Sender == views[1].Msg.Sender {
		t.Fatal("senders with the same name stay distinguishable by id")
	}
}

func TestKBSourceViewsFollowPromotedArchivesBackToTheirLines(t *testing.T) {
	sp, _, convID := kbSourcesEnv(t)
	raw := archiveKBEvents(t, sp, kbEvent{Source: "ext:" + larkxID, Ref: convID, MsgID: "m1", Sender: "小林", ChatKind: "dm", Text: "原话"})
	c := &kbCorrect{db: sp.db}
	for _, kind := range []string{kbKindTopic, kbKindProject, kbKindPerson} {
		derived, err := c.promoteObject(raw.ID, kind, "派生 "+kind)
		if err != nil {
			t.Fatal(err)
		}
		views, err := sp.s.kbSourceViews(derived)
		if err != nil {
			t.Fatal(err)
		}
		if len(views) != 1 || views[0].Conv == nil || views[0].Msg == nil || views[0].Msg.Text != "原话" {
			t.Fatalf("%s should show the raw line it was derived from: %+v", kind, views)
		}
	}
	derived, err := c.promoteObject(raw.ID, kbKindTopic, "after")
	if err != nil {
		t.Fatal(err)
	}
	if err := (&kbObjectStore{db: sp.db}).softDelete(raw.ID, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	views, err := sp.s.kbSourceViews(derived)
	if err != nil || len(views) != 1 || views[0].Msg != nil {
		t.Fatalf("a trashed raw archive no longer lends its lines: %+v err=%v", views, err)
	}
}

func TestKBSourceViewsNameTheWorkbenchModule(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.wb = newWorkbench(sp.db, sp.dir, sp.routerDir())
	sp.wb.mu.Lock()
	sp.wb.cfg = wbConfig{Modules: []WBModule{{ID: "books", Title: "读书", Icon: "B", Group: "g", Kind: "web", Share: wbShareKeep}}}
	sp.wb.mu.Unlock()
	dir := sp.wb.modDir("books")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "2026-12-10.md"), []byte("# 书单"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainWorkbenchDocs(context.Background()); err != nil {
		t.Fatal(err)
	}
	obj := archiveKBEvents(t, sp)
	res := call(http.MethodGet, "/api/kb/entries/"+obj.ID, nil)
	var wire struct {
		Provenance []kbSourceView `json:"provenance"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &wire); err != nil || len(wire.Provenance) != 1 {
		t.Fatalf("detail: %d %s", res.Code, res.Body)
	}
	if m := wire.Provenance[0].Module; m == nil || m.ID != "books" || m.Title != "读书" || m.Icon != "B" || m.Kind != "web" {
		t.Fatalf("a workbench snapshot should name its module: %+v", wire.Provenance[0])
	}
}

func TestKBRecoverSourcesKeepsOnlyMatchingOriginals(t *testing.T) {
	sp, h, convID := kbSourcesEnv(t)
	src := "ext:" + larkxID
	obj := archiveKBEvents(t, sp,
		kbEvent{Source: src, Ref: convID, MsgID: "same", Sender: "小林", ChatKind: "dm", Text: "发布 说明"},
		kbEvent{Source: src, Ref: convID, MsgID: "edited", Sender: "小林", ChatKind: "dm", Text: "旧版本"},
		kbEvent{Source: src, Ref: convID, MsgID: "moved", Sender: "小林", ChatKind: "dm", Text: "别处"},
	)
	listView := &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: "发布说明"}}}
	replies := map[string]kbRecoveredMessage{
		"same":   {ID: "same", ChatID: "g1", Sender: "u1", SenderName: "小林", Text: "发布\n说明", At: "2026-12-11T09:00:00Z", View: listView},
		"edited": {ID: "edited", ChatID: "g1", Text: "新版本", At: "2026-12-11T09:01:00Z", View: listView},
		"moved":  {ID: "moved", ChatID: "other", Text: "别处", At: "2026-12-11T09:02:00Z", View: listView},
	}
	serveReadMessage(t, h, func(id string) kbRecoveredMessage { return replies[id] })

	wire := recoverKBSources(t, sp, obj.ID, "")
	if wire.Recovered != 1 {
		t.Fatalf("only the unchanged message in the same chat is kept: %+v", wire)
	}
	views, err := sp.s.kbSourceViews(obj)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range views {
		switch v.Locator {
		case "same":
			if v.Msg.View == nil || v.Msg.Sender != "u1" || !v.Msg.At.Equal(time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)) || v.Recoverable || v.Msg.Text != "发布 说明" {
				t.Fatalf("the recovered original is cached with its send time, archived text unchanged: %+v", v.Msg)
			}
		default:
			if v.Msg.View != nil || !v.Recoverable {
				t.Fatalf("%s must keep its archived text: %+v", v.Locator, v.Msg)
			}
		}
	}
}

func TestKBIngressEventCarriesMessageView(t *testing.T) {
	view := &extproto.MessageView{Kind: "post"}
	ev := buildIngressEvent(InboxConv{ID: "larkx:g1", Ext: larkxID, Chat: "g1"}, incomingMsg{ID: "m1", Text: "x", View: view}, "", false, false, false, nil)
	if ev.View != view {
		t.Fatal("the ingress event should carry the rendered message view")
	}
}

// serveReadMessage runs a fake larkx extension answering read_message.
func serveReadMessage(t *testing.T, h *extHost, reply func(id string) kbRecoveredMessage) {
	t.Helper()
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, "actions")
	m.Contributes.Connector.Actions = []ExtAction{{Name: larkActionReadMessage, Readonly: true, Untrusted: true, Required: []string{"chat", "message_id"},
		Params: map[string]ExtConfigProp{"chat": {Type: "string"}, "message_id": {Type: "string"}}}}
	hubConn, extConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); extConn.Close() })
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var req extproto.ActionsDo
		if method != extproto.MActionsDo || json.Unmarshal(params, &req) != nil || req.Name != larkActionReadMessage || req.Args["chat"] != "g1" {
			t.Errorf("unexpected request %s %s", method, params)
			return nil, nil
		}
		item, _ := json.Marshal(reply(req.Args["message_id"].(string)))
		return extproto.ActionResult{Items: []json.RawMessage{item}}, nil
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}}
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	h.mu.Unlock()
}

type kbRecoverWire struct {
	Provenance []kbSourceView `json:"provenance"`
	Recovered  int            `json:"recovered"`
	Next       string         `json:"next"`
	code       int
}

func recoverKBSources(t *testing.T, sp *Super, id, after string) kbRecoverWire {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"after": after})
	req := httptest.NewRequest(http.MethodPost, "/api/kb/entries/"+id+"/sources/recover", bytes.NewReader(body))
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	sp.s.kbRecoverSources(rec, req)
	wire := kbRecoverWire{code: rec.Code}
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil {
			t.Fatalf("recover: %s", rec.Body)
		}
	}
	return wire
}

func TestKBRecoverSourcesResumesPastUnrecoveredBatches(t *testing.T) {
	sp, h, convID := kbSourcesEnv(t)
	var events []kbEvent
	for i := range kbRecoverMaxLines + 1 {
		id := fmt.Sprintf("m%02d", i)
		events = append(events, kbEvent{Source: "ext:" + larkxID, Ref: convID, MsgID: id, Sender: "小林", ChatKind: "dm", Text: "原文 " + id})
	}
	obj := archiveKBEvents(t, sp, events...)
	last := fmt.Sprintf("m%02d", kbRecoverMaxLines)
	view := &extproto.MessageView{Kind: "post"}
	serveReadMessage(t, h, func(id string) kbRecoveredMessage {
		text := "已编辑"
		if id == last {
			text = "原文 " + id
		}
		return kbRecoveredMessage{ID: id, ChatID: "g1", Text: text, View: view}
	})
	first := recoverKBSources(t, sp, obj.ID, "")
	if first.Recovered != 0 || first.Next == "" {
		t.Fatalf("the first batch is all edited and must hand back a cursor: %+v", first.Recovered)
	}
	second := recoverKBSources(t, sp, obj.ID, first.Next)
	if second.Recovered != 1 || second.Next != "" {
		t.Fatalf("the line behind the cursor is reached in the next batch: recovered=%d next=%q", second.Recovered, second.Next)
	}
}

func TestKBSourceViewsKeepTheArchivedLineOverAnEditedInboxCopy(t *testing.T) {
	sp, h, convID := kbSourcesEnv(t)
	sent := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	h.store.addMsg(InboxMsg{ID: "m1", Conv: convID, At: sent, Sender: "u1", SenderName: "小林", Avatar: "https://example.com/a.png", Text: "改过的", View: &extproto.MessageView{Kind: "post"}})
	saved := &extproto.MessageView{Kind: "post", Title: "归档时的样子"}
	h.store.addMsg(InboxMsg{ID: "m2", Conv: convID, At: sent, Text: "同文", View: &extproto.MessageView{Kind: "card"}})
	obj := archiveKBEvents(t, sp,
		kbEvent{Source: "ext:" + larkxID, Ref: convID, MsgID: "m1", Sender: "小林", ChatKind: "dm", Text: "原来的"},
		kbEvent{Source: "ext:" + larkxID, Ref: convID, MsgID: "m2", Sender: "小林", ChatKind: "dm", Text: "同文", View: saved},
	)
	views, err := sp.s.kbSourceViews(obj)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range views {
		switch v.Locator {
		case "m1":
			if v.Msg.Text != "原来的" || v.Msg.View != nil || !v.Msg.At.Equal(sent) || v.Msg.Sender != "u1" || v.Msg.Avatar == "" {
				t.Fatalf("an edited inbox copy must not replace the archived text, but lends time, sender and picture: %+v", v.Msg)
			}
		case "m2":
			if v.Msg.View == nil || v.Msg.View.Title != "归档时的样子" {
				t.Fatalf("the view saved with the archive comes first: %+v", v.Msg.View)
			}
		}
	}
}

func TestKBSourcesHideTrashedOrExpiredRawMaterial(t *testing.T) {
	sp, _, convID := kbSourcesEnv(t)
	obj := archiveKBEvents(t, sp, kbEvent{Source: "ext:" + larkxID, Ref: convID, MsgID: "m1", Sender: "小林", ChatKind: "dm", Text: "私密原文"})
	for name, hide := range map[string]string{
		"expired": `UPDATE kb_objects SET expire_at=1 WHERE object_id=?`,
		"trashed": `UPDATE kb_objects SET status='trashed', expire_at=0 WHERE object_id=?`,
	} {
		if _, err := sp.db.Exec(hide, obj.ID); err != nil {
			t.Fatal(err)
		}
		hidden, err := (&kbObjectStore{db: sp.db}).get(obj.ID)
		if err != nil {
			t.Fatal(err)
		}
		views, err := sp.s.kbSourceViews(hidden)
		if err != nil || len(views) != 1 || views[0].Msg != nil {
			t.Fatalf("%s raw material must not show its lines: %+v err=%v", name, views, err)
		}
		if got := recoverKBSources(t, sp, obj.ID, ""); got.code != http.StatusNotFound {
			t.Fatalf("%s raw material must not be read back: %d", name, got.code)
		}
	}
}

// Nothing that carries message text reaches an archive that may not be read:
// neither the line itself nor the conversation's own last-message preview.
func TestKBSourcesWithholdTextFromUnreadableArchives(t *testing.T) {
	sp, h, convID := kbSourcesEnv(t)
	c, _ := h.store.conv(convID)
	if c.Preview == "" {
		t.Fatal("the test conversation should carry a preview")
	}
	raw := archiveKBEvents(t, sp, kbEvent{Source: "ext:" + larkxID, Ref: convID, MsgID: "m1", Sender: "小林", ChatKind: "dm", Text: "私密原文"})
	store := &kbObjectStore{db: sp.db}
	promote := func(title string) *kbObject {
		derived, err := (&kbCorrect{db: sp.db}).promoteObject(raw.ID, kbKindTopic, title)
		if err != nil {
			t.Fatal(err)
		}
		return derived
	}
	check := func(name string, obj *kbObject, wantMsg bool) {
		t.Helper()
		fresh, err := store.get(obj.ID)
		if err != nil {
			t.Fatal(err)
		}
		views, err := sp.s.kbSourceViews(fresh)
		if err != nil || len(views) != 1 || views[0].Conv == nil || (views[0].Msg != nil) != wantMsg {
			t.Fatalf("%s: %+v err=%v", name, views, err)
		}
		b, err := json.Marshal(views)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), `"preview"`) || strings.Contains(string(b), c.Preview) {
			t.Fatalf("%s leaks the conversation preview: %s", name, b)
		}
	}

	check("active raw", raw, true)
	trashedTopic := promote("进回收站的主题")
	check("active topic", trashedTopic, true)
	if err := store.softDelete(trashedTopic.ID, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	check("trashed topic over an active raw", trashedTopic, false)

	topic := promote("活着的主题")
	if err := store.softDelete(raw.ID, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	check("trashed raw", raw, false)
	check("topic over a trashed raw", topic, false)
}
