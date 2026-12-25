package duomu

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestExtReceiveContextEmptyAdapterPage(t *testing.T) {
	const localText = "窗口内已落库的私聊上文"
	for _, tc := range []struct {
		name      string
		hasMore   bool
		seedLocal bool
	}{
		{name: "empty_page_with_cursor", hasMore: true},
		{name: "partial_local_history_with_cursor", hasMore: true, seedLocal: true},
		{name: "empty_history_without_cursor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			now := time.Now()
			const chat = "oc_empty_page"
			if tc.seedLocal {
				if _, err := putInboxMsg(h.store.db, InboxMsg{
					ID: "om_local", Conv: convID(larkxID, chat), At: now.Add(-2 * time.Minute),
					SenderName: "同事甲", Text: localText,
				}); err != nil {
					t.Fatal(err)
				}
			}
			tr, prompt := receiveLarkContextDelivery(t, sp, h, map[string]any{
				"id": "om_request", "chat_id": chat, "chat": "私聊", "chat_kind": "dm",
				"owner": true, "at": now.Format(time.RFC3339), "text": "/ai 帮我核对上文",
				"context": []extproto.ContextMessage{}, "context_has_more": tc.hasMore,
			}, tc.hasMore, false)
			for _, text := range []string{tr.Text, prompt} {
				if hasContext := strings.Contains(text, extContextHeader); hasContext != tc.seedLocal {
					t.Fatalf("context header present = %v, want %v in:\n%s", hasContext, tc.seedLocal, text)
				}
				if hasLocal := strings.Contains(text, localText); hasLocal != tc.seedLocal {
					t.Fatalf("local history present = %v, want %v in:\n%s", hasLocal, tc.seedLocal, text)
				}
			}
		})
	}
}

func TestExtReceiveContextTopicFailureWithGroupTimeline(t *testing.T) {
	const (
		chat         = "oc_topic_group"
		root         = "om_topic_root"
		thread       = "omt_current_topic"
		localText    = "当前话题已落库的根帖"
		timelineText = "适配器返回的同群时间线"
	)
	for _, tc := range []struct {
		name           string
		seedTopic      bool
		timelineCount  int
		adapterHasMore bool
		wantHasMore    bool
	}{
		{name: "local_topic_history", seedTopic: true, timelineCount: 1},
		{name: "local_topic_history_with_truncated_timeline", seedTopic: true, timelineCount: extGroupTimelineMsgs + 1, wantHasMore: true},
		{name: "missing_local_topic_history", timelineCount: 1},
		{name: "missing_local_topic_history_with_timeline_cursor", timelineCount: 1, adapterHasMore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			now := time.Now()
			cid := convID(larkxID, chat)
			if _, err := putInboxMsg(h.store.db, InboxMsg{
				ID: "om_other_topic", Conv: cid, At: now.Add(-10 * time.Minute),
				SenderName: "同事乙", Text: "另一个话题已落库的根帖",
				LarkMessage: extproto.LarkMessage{RootID: "om_other_topic", ThreadID: "omt_other_topic"},
			}); err != nil {
				t.Fatal(err)
			}
			if tc.seedTopic {
				if _, err := putInboxMsg(h.store.db, InboxMsg{
					ID: root, Conv: cid, At: now.Add(-8 * time.Minute), SenderName: "同事甲", Text: localText,
					LarkMessage: extproto.LarkMessage{RootID: root, ThreadID: thread},
				}); err != nil {
					t.Fatal(err)
				}
			}
			timeline := make([]extproto.ContextMessage, 0, tc.timelineCount)
			for i := 0; i < tc.timelineCount; i++ {
				timeline = append(timeline, extproto.ContextMessage{
					ID: fmt.Sprintf("om_timeline_%d", i), SenderName: "同事丙", Scope: "chat",
					Text: fmt.Sprintf("%s %d", timelineText, i),
					At:   now.Add(-time.Duration(tc.timelineCount-i) * time.Minute).Format(time.RFC3339),
				})
			}
			tr, prompt := receiveLarkContextDelivery(t, sp, h, map[string]any{
				"id": "om_request", "chat_id": chat, "chat": "话题群", "chat_kind": chatGroup, "topic_group": true,
				"thread": root, "root_id": root, "thread_id": thread,
				"owner": true, "at": now.Format(time.RFC3339), "text": "/ai 帮我核对当前话题",
				"context": timeline, "context_unavailable": true, "context_has_more": tc.adapterHasMore,
			}, tc.wantHasMore, !tc.seedTopic)
			for _, text := range []string{tr.Text, prompt} {
				primary, timelineBlock, ok := strings.Cut(text, strings.TrimSpace(extGroupTimelineHeader))
				if latest := timeline[len(timeline)-1].Text; !ok || !strings.Contains(timelineBlock, latest) {
					t.Fatalf("group timeline missing latest item %q in:\n%s", latest, text)
				}
				if hasLocalTopic := strings.Contains(primary, localText); hasLocalTopic != tc.seedTopic {
					t.Fatalf("local topic history in primary = %v, want %v in:\n%s", hasLocalTopic, tc.seedTopic, text)
				}
				if strings.Contains(primary, "另一个话题已落库的根帖") || strings.Contains(timelineBlock, localText) {
					t.Fatalf("topic history rendered in the wrong section:\n%s", text)
				}
				if tc.timelineCount > extGroupTimelineMsgs && strings.Contains(timelineBlock, timeline[0].Text) {
					t.Fatalf("oldest group timeline row survived the cap:\n%s", text)
				}
			}
		})
	}
}

func receiveLarkContextDelivery(t *testing.T, sp *Super, h *extHost, msg map[string]any, wantHasMore, wantUnavailable bool) (*Trigger, string) {
	t.Helper()
	man := fakeManifest(larkxID, "receive")
	man.Defaults.Conversations = ""
	payload, err := json.Marshal(map[string]any{"message": msg})
	if err != nil {
		t.Fatal(err)
	}
	r := &extRun{h: h, man: man}
	if _, err := r.handle(t.Context(), extproto.MChannelReceive, payload); err != nil {
		t.Fatal(err)
	}
	triggers := extTriggers(sp, "ext:"+larkxID)
	if len(triggers) != 1 {
		t.Fatalf("received %d triggers, want 1", len(triggers))
	}
	tr := triggers[0]
	reloaded, err := triggerByID(sp.db, tr.ID)
	if err != nil || reloaded == nil {
		t.Fatalf("triggerByID(%s) = %+v, %v", tr.ID, reloaded, err)
	}
	for _, trigger := range []*Trigger{tr, reloaded} {
		if trigger.ContextHasMore != wantHasMore || trigger.ContextUnavailable != wantUnavailable {
			t.Fatalf("trigger flags = (%v, %v), want (%v, %v)", trigger.ContextHasMore, trigger.ContextUnavailable, wantHasMore, wantUnavailable)
		}
	}
	prompt := sp.deliveryPrompt(routerName, "duomu", []*Trigger{reloaded}, larkDelivery{}, false, 120)
	var hint string
	switch {
	case wantHasMore:
		hint = fmt.Sprintf("  （以上为近期上文；需查更早记录运行：`duomu context --re %s`）\n", tr.ID)
	case wantUnavailable:
		hint = fmt.Sprintf("  （未能自动拉取近期上文；可稍后运行：`duomu context --re %s`）\n", tr.ID)
	}
	if hint == "" {
		if strings.Contains(prompt, "context --re") {
			t.Fatalf("expected no context hint lines:\n%s", prompt)
		}
	} else if strings.Count(prompt, "context --re") != 1 || !strings.Contains(prompt, hint) {
		t.Fatalf("expected exactly one context hint %q:\n%s", hint, prompt)
	}
	return reloaded, prompt
}
