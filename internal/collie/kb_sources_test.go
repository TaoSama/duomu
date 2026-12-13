package collie

import (
	"context"
	"testing"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
)

func TestKBSourceViewsCarryInboxConversationAndMessage(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	engine, err := newKBEngine(sp)
	if err != nil {
		t.Fatal(err)
	}
	sp.kb = engine
	startKBEngine(t, sp)
	m := fakeManifest(larkxID, "receive")
	at := time.Now().Truncate(time.Second)
	view := &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: "发布说明"}}}
	if _, _, err := h.fileIncoming(m, incomingMsg{Chat: "g1", ChatName: "发布群", ChatKind: "dm", ID: "kept",
		SenderName: "小林", At: at, Live: true, Text: "发布说明", View: view}); err != nil {
		t.Fatal(err)
	}
	convID := larkxID + ":g1"
	listView := &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: "第一项"}}}
	if _, ok := h.store.conv(convID); !ok {
		t.Fatal("inbox conversation was not stored")
	}
	// Only some conversations keep their lines in ext_msgs; store this one.
	h.store.addMsg(InboxMsg{ID: "kept", Conv: convID, At: at, SenderName: "小林", Text: "发布说明", View: view})
	for _, ev := range []kbEvent{
		{Source: "ext:" + larkxID, Ref: convID, ChatName: "发布群", MsgID: "kept", Sender: "小林", ChatKind: "dm", Text: "发布说明"},
		{Source: "ext:" + larkxID, Ref: convID, ChatName: "发布群", MsgID: "aged", Sender: "小周", ChatKind: "dm", Text: "- 第一项\n- 第二项", View: listView},
		{Source: "ext:" + larkxID, Ref: convID, ChatName: "发布群", MsgID: "legacy", Sender: "小周", ChatKind: "dm", Text: "旧行"},
	} {
		if err := sp.kb.ingest.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	objs, err := (&kbObjectStore{db: sp.db}).list([]string{"chat"}, 10)
	if err != nil || len(objs) != 1 {
		t.Fatalf("archived chat objects: %d err=%v", len(objs), err)
	}
	views, err := sp.s.kbSourceViews(&objs[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 3 {
		t.Fatalf("source rows: %+v", views)
	}
	byMsg := map[string]kbSourceView{}
	for _, v := range views {
		if v.Conv == nil || v.Conv.ID != convID || v.Conv.Name != "发布群" || v.Conv.Ext != larkxID {
			t.Fatalf("source %s lacks its inbox conversation: %+v", v.Locator, v.Conv)
		}
		if v.Msg == nil {
			t.Fatalf("source %s lacks its message", v.Locator)
		}
		byMsg[v.Locator] = v
	}
	if kept := byMsg["kept"].Msg; kept.View == nil || kept.View.Kind != "post" || kept.SenderName != "小林" {
		t.Fatalf("kept inbox message should keep its rich view: %+v", kept)
	}
	if aged := byMsg["aged"].Msg; aged.View == nil || aged.View.Kind != "post" || aged.Text != "- 第一项\n- 第二项" || aged.SenderName != "小周" || aged.At.IsZero() {
		t.Fatalf("a message no longer in the inbox should fall back to the archived line and its view: %+v", aged)
	}
	if legacy := byMsg["legacy"].Msg; legacy.View != nil || legacy.Text != "旧行" {
		t.Fatalf("a line archived without a view keeps its text: %+v", legacy)
	}
}

func TestKBIngressEventCarriesMessageView(t *testing.T) {
	view := &extproto.MessageView{Kind: "post"}
	ev := buildIngressEvent(InboxConv{ID: "larkx:g1", Ext: larkxID, Chat: "g1"}, incomingMsg{ID: "m1", Text: "x", View: view}, "", false, false, false, nil)
	if ev.View != view {
		t.Fatal("the ingress event should carry the rendered message view")
	}
}
