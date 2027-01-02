package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

func testLarkInboxActions(t *testing.T, s *Server) {
	t.Helper()
	const group = "larkx:c_group"
	const topics = "larkx:c_topics"
	waitFor(t, "topic fixture in the inbox", func() bool {
		_, ok := s.currentExt().store.conv(topics)
		return ok
	})
	type detail struct {
		Msgs    []InboxMsg
		Lark    *extproto.LarkInbox
		History *extproto.InboxHistory
	}
	inbox := func(id string) detail {
		t.Helper()
		w := httptest.NewRecorder()
		s.inboxConv(w, httptest.NewRequest("GET", "/api/inbox/conv?id="+id, nil))
		var result detail
		if err := json.Unmarshal(w.Body.Bytes(), &result); w.Code != 200 || err != nil {
			t.Fatalf("detail HTTP %d: %s (%v)", w.Code, w.Body, err)
		}
		return result
	}
	post := func(handler http.HandlerFunc, path, body string, code int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest("POST", path, strings.NewReader(body)))
		if w.Code != code {
			t.Fatalf("POST %s HTTP %d, want %d: %s", path, w.Code, code, w.Body)
		}
		return w
	}
	action := func(body string, code int) *httptest.ResponseRecorder {
		return post(s.inboxLarkAction, "/api/inbox/lark-action", body, code)
	}
	reply := func(body string) string {
		t.Helper()
		w := post(s.inboxReply, "/api/inbox/reply", body, 200)
		var result struct {
			State string
			Ref   string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.State != extproto.DeliverySent || result.Ref == "" {
			t.Fatalf("reply not sent: %s (%v)", w.Body, err)
		}
		return "out:" + result.Ref
	}
	find := func(d detail, id string) InboxMsg {
		t.Helper()
		for _, m := range d.Msgs {
			if m.ID == id {
				return m
			}
		}
		t.Fatalf("missing message %q", id)
		return InboxMsg{}
	}

	g := inbox(group)
	if g.Lark == nil || g.Lark.TopicMode || len(g.Lark.Emoji) == 0 {
		t.Fatalf("ordinary group metadata: %+v", g.Lark)
	}
	if !find(g, "9002").CanRecall || find(g, "9001").CanRecall {
		t.Fatal("only the read-back own message should be recallable")
	}
	if !find(g, "9002").CanUrgent || find(g, "9001").CanUrgent {
		t.Fatal("only the read-back own message should be urgentable")
	}
	// Group member list (for @ mentions & CLI)
	membersResp := action(`{"id":"larkx:c_group","action":"members"}`, 200)
	var membersRes extproto.InboxLarkActionResult
	if err := json.Unmarshal(membersResp.Body.Bytes(), &membersRes); err != nil || !membersRes.CanAtAll || len(membersRes.Members) != 3 {
		t.Fatalf("group members: %s (%v)", membersResp.Body, err)
	}
	if membersRes.Members[1].Avatar != "" {
		t.Fatalf("non-HTTPS member avatar should be omitted: %q", membersRes.Members[1].Avatar)
	}
	mpic, err := url.Parse(membersRes.Members[0].Avatar)
	if err != nil || mpic.Path != "/api/inbox/avatar" || mpic.Query().Get("id") != group ||
		mpic.Query().Get("sig") != s.senderAvatarSig(group, mpic.Query().Get("u")) {
		t.Fatalf("invalid signed member avatar: %v (%v)", mpic, err)
	}
	action(`{"id":"larkx:c_dm","action":"members"}`, 400)
	action(`{"id":"larkx:c_group","action":"members","limit":201}`, 400)

	// Urgent targets & send (group + DM + uncertain)
	targetsResp := action(`{"id":"larkx:c_group","action":"urgent_targets","message_id":"9002"}`, 200)
	var targetsRes extproto.InboxLarkActionResult
	if err := json.Unmarshal(targetsResp.Body.Bytes(), &targetsRes); err != nil || targetsRes.UrgentTargets == nil {
		t.Fatalf("urgent targets missing: %s (%v)", targetsResp.Body, err)
	}
	if targetsRes.UrgentTargets.Kind != "group" || !targetsRes.UrgentTargets.ReadStateKnown || len(targetsRes.UrgentTargets.Members) != 3 ||
		!targetsRes.UrgentTargets.Members[0].Mentioned ||
		targetsRes.UrgentTargets.Members[0].Unread == nil || !*targetsRes.UrgentTargets.Members[0].Unread ||
		targetsRes.UrgentTargets.Members[1].Unread == nil || *targetsRes.UrgentTargets.Members[1].Unread ||
		targetsRes.UrgentTargets.Members[2].SMSPhone {
		t.Fatalf("unexpected urgent targets: %+v", targetsRes.UrgentTargets)
	}
	if !strings.Contains(targetsResp.Body.String(), `"unread":false`) {
		t.Fatalf("expected explicit unread=false in HTTP JSON response: %s", targetsResp.Body)
	}
	if targetsRes.UrgentTargets.Members[1].Avatar != "" {
		t.Fatalf("non-HTTPS urgent member avatar should be omitted: %q", targetsRes.UrgentTargets.Members[1].Avatar)
	}
	action(`{"id":"larkx:c_group","action":"urgent","message_id":"9002","urgent_type":"app"}`, 400)
	action(`{"id":"larkx:c_group","action":"urgent","message_id":"9002","urgent_type":"fax","user_ids":["700101"]}`, 400)
	action(`{"id":"larkx:c_group","action":"urgent","message_id":"9002","urgent_type":"app","user_ids":["bad"]}`, 400)
	ids201 := make([]string, larkUrgentUsersMax+1)
	for i := range ids201 {
		ids201[i] = fmt.Sprintf(`"%d"`, 700001+i)
	}
	overLimit := action(`{"id":"larkx:c_group","action":"urgent","message_id":"9002","urgent_type":"app","user_ids":[`+strings.Join(ids201, ",")+`]}`, 400)
	if !strings.Contains(overLimit.Body.String(), "200") {
		t.Fatalf("expected 200-recipient limit error, got: %s", overLimit.Body)
	}
	action(`{"id":"larkx:c_group","action":"urgent","message_id":"9002","urgent_type":"app","user_ids":["700101"]}`, 200)
	urgentUncertain := action(`{"id":"larkx:c_group","action":"urgent","message_id":"9002","urgent_type":"sms","user_ids":["700999"]}`, 502)
	var ufail struct{ Code, Error string }
	if err := json.Unmarshal(urgentUncertain.Body.Bytes(), &ufail); err != nil ||
		ufail.Code != extproto.ErrUncertain || ufail.Error != larkUrgentUncertain {
		t.Fatalf("ambiguous urgent lost its status: %s (%v)", urgentUncertain.Body, err)
	}
	dmTargets := action(`{"id":"larkx:c_dm","action":"urgent_targets","message_id":"9202"}`, 200)
	var dmRes extproto.InboxLarkActionResult
	if err := json.Unmarshal(dmTargets.Body.Bytes(), &dmRes); err != nil || dmRes.UrgentTargets == nil ||
		dmRes.UrgentTargets.Kind != "dm" || !dmRes.UrgentTargets.ReadStateKnown || dmRes.UrgentTargets.Peer == nil ||
		dmRes.UrgentTargets.Peer.ID != "700201" || dmRes.UrgentTargets.Peer.Unread == nil || !*dmRes.UrgentTargets.Peer.Unread {
		t.Fatalf("dm urgent targets: %s (%v)", dmTargets.Body, err)
	}
	action(`{"id":"larkx:c_dm","action":"urgent","message_id":"9202","urgent_type":"app"}`, 200)
	if g.History == nil {
		t.Fatal("group receipt history missing")
	}
	if read := g.History.GroupReads["9002"]; read == nil || read.Read != 1 || read.Unread != 1 {
		t.Fatalf("group receipt: %+v", read)
	}
	roster := action(`{"id":"larkx:c_group","action":"readers","message_id":"9002"}`, 200)
	var result extproto.InboxLarkActionResult
	if err := json.Unmarshal(roster.Body.Bytes(), &result); err != nil || result.GroupReaders == nil {
		t.Fatalf("reader list missing: %s (%v)", roster.Body, err)
	}
	readers := result.GroupReaders
	if len(readers.Read) != 1 || len(readers.Unread) != 1 || readers.Read[0].Name == "" {
		t.Fatalf("reader lists: %+v", readers)
	}
	if readers.Unread[0].Avatar != "" {
		t.Fatalf("non-HTTPS reader avatar should be omitted: %q", readers.Unread[0].Avatar)
	}
	pic, err := url.Parse(readers.Read[0].Avatar)
	if err != nil || pic.Path != "/api/inbox/avatar" || pic.Query().Get("id") != group ||
		pic.Query().Get("sig") != s.senderAvatarSig(group, pic.Query().Get("u")) {
		t.Fatalf("invalid signed reader avatar: %v (%v)", pic, err)
	}
	action(`{"id":"larkx:c_group","action":"readers","message_id":"9001"}`, 502)
	action(`{"id":"larkx:c_group","action":"readers","message_id":"9002","active":true}`, 400)
	action(`{"id":"larkx:c_group","action":"recall","message_id":"out:pending"}`, 400)
	action(`{"id":"larkx:c_group","action":"recall","message_id":"9001"}`, 502)
	action(`{"id":"larkx:c_group","action":"recall","message_id":"9002"}`, 200)
	action(`{"id":"larkx:c_group","action":"recall","message_id":"9002"}`, 200)
	if row := find(inbox(group), "9002"); row.CanRecall || row.View == nil || row.View.Kind != "recalled" || row.Text != "撤回了一条消息" {
		t.Fatalf("recall did not appear in the inbox: %+v", row)
	}
	if before := find(g, "9001").Reactions; len(before) < 1 || before[0].Count != 2 || before[0].Mine {
		t.Fatalf("original reactions: %+v", before)
	}
	action(`{"id":"larkx:c_group","action":"reaction","message_id":"9001","key":"THUMBSUP","active":true}`, 200)
	action(`{"id":"larkx:c_group","action":"reaction","message_id":"9001","key":"THUMBSUP","active":true}`, 200)
	if after := find(inbox(group), "9001").Reactions[0]; after.Count != 3 || !after.Mine {
		t.Fatalf("adding the reaction twice: %+v", after)
	}
	action(`{"id":"larkx:c_group","action":"reaction","message_id":"9001","key":"THUMBSUP","active":false}`, 200)
	if after := find(inbox(group), "9001").Reactions[0]; after.Count != 2 || after.Mine {
		t.Fatalf("removing the reaction: %+v", after)
	}
	action(`{"id":"larkx:c_topics","action":"reaction","message_id":"9001","key":"THUMBSUP","active":true}`, 502)
	action(`{"id":"larkx:c_group","action":"reaction","message_id":"9001","key":"THUMBSUP"}`, 400)
	if q := inbox(topics); q.Lark == nil || !q.Lark.TopicMode || find(q, "9101").ThreadID != "9101" {
		t.Fatalf("topic group metadata: %+v", q)
	}

	action(`{"id":"larkx:c_topics","action":"reaction","message_id":"9101","key":"THUMBSUP","active":true}`, 200)
	action(`{"id":"larkx:c_topics","action":"subscribe","thread_id":"9101","message_id":"9101","active":true}`, 200)
	root := find(inbox(topics), "9101")
	if root.Subscribed == nil || !*root.Subscribed || root.Reactions[0].Count != 4 {
		t.Fatalf("topic state: %+v", root)
	}
	action(`{"id":"larkx:c_topics","action":"subscribe","thread_id":"9101","message_id":"9101","active":false}`, 200)
	if subscribed := find(inbox(topics), "9101").Subscribed; subscribed == nil || *subscribed {
		t.Fatalf("unsubscribe state: %v", subscribed)
	}
	reply(`{"id":"larkx:c_topics","reply_mode":"comment","reply_to":"9101","text":"评论测试"}`)
	thread := action(`{"id":"larkx:c_topics","action":"topic","thread_id":"9101","message_id":"9101"}`, 200)
	if !strings.Contains(thread.Body.String(), "评论测试") {
		t.Fatal("the comment did not appear in the topic")
	}
	newRoot := reply(`{"id":"larkx:c_topics","reply_mode":"publish","text":"发布话题测试"}`)
	if published := find(inbox(topics), newRoot); published.ThreadID == "" || published.SourceID == "" || published.ThreadID != published.SourceID {
		t.Fatalf("local outbox post and topic root did not merge: %+v", published)
	}
	reply(`{"id":"larkx:c_group","reply_mode":"quote","reply_to":"9001","text":"引用回复测试"}`)
	reply(`{"id":"larkx:c_group","reply_mode":"create_topic","reply_to":"9001","text":"创建话题测试"}`)
	if created := find(inbox(group), "9001"); created.ThreadID != "9001" || created.ReplyCount != 1 {
		t.Fatalf("the topic was not linked to its original message: %+v", created)
	}
	action(`{"id":"larkx:c_topics","action":"forward","thread_id":"9101","message_id":"9101","target":"larkx:c_group"}`, 200)
	action(`{"id":"larkx:c_group","action":"forward","message_id":"9001","target":"larkx:c_topics"}`, 200)
	uncertain := action(`{"id":"larkx:c_group","action":"forward","message_id":"9001","target":"larkx:c_self"}`, 502)
	var failed struct{ Code, Error string }
	if err := json.Unmarshal(uncertain.Body.Bytes(), &failed); err != nil ||
		failed.Code != extproto.ErrUncertain || failed.Error != larkForwardUncertain {
		t.Fatalf("ambiguous forward lost its status: %s (%v)", uncertain.Body, err)
	}
}

func TestValidLarkEmojiKey(t *testing.T) {
	for _, key := range []string{"THUMBSUP", "tenant.custom:表情", strings.Repeat("喜", 256)} {
		if !validLarkEmojiKey(key) {
			t.Errorf("rejected valid emoji key %q", key)
		}
	}
	for _, key := range []string{"", "with space", "line\nbreak", "invalid\xff", strings.Repeat("a", 257)} {
		if validLarkEmojiKey(key) {
			t.Errorf("accepted invalid emoji key %q", key)
		}
	}
}

func TestLarkUrgentJSONTriStateAndLimitBoundary(t *testing.T) {
	tr, fl := true, false
	targets := extproto.LarkUrgentTargets{
		Kind:           "group",
		CanUrgent:      true,
		ReadStateKnown: true,
		Members: []extproto.LarkChatMember{
			{ID: "101", Name: "未读", SMSPhone: true, Unread: &tr},
			{ID: "102", Name: "已读", SMSPhone: true, Unread: &fl},
			{ID: "103", Name: "未知", SMSPhone: true, Unread: nil},
		},
	}
	raw, err := json.Marshal(targets)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["read_state_known"] != true {
		t.Fatalf("read_state_known missing or false: %s", raw)
	}
	members := decoded["members"].([]any)
	m0 := members[0].(map[string]any)
	m1 := members[1].(map[string]any)
	m2 := members[2].(map[string]any)
	if v, ok := m0["unread"]; !ok || v != true {
		t.Fatalf("expected unread=true, got %v (present=%v)", v, ok)
	}
	if v, ok := m1["unread"]; !ok || v != false {
		t.Fatalf("expected explicit unread=false (P1-1), got %v (present=%v)", v, ok)
	}
	if _, ok := m2["unread"]; ok {
		t.Fatalf("expected unknown unread to be omitted, got %v", m2["unread"])
	}

	// P1-7: 0 confirmed must serialize as [] with unconfirmed_ids preserved
	res := extproto.LarkUrgentResult{
		Status:         "partial",
		Type:           "app",
		ChatterIDs:     []string{},
		UnconfirmedIDs: []string{"101"},
	}
	rRaw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rRaw), `"chatter_ids":[]`) || !strings.Contains(string(rRaw), `"unconfirmed_ids":["101"]`) {
		t.Fatalf("unexpected urgent result json: %s", rRaw)
	}

	// P1-8: 200 vs 201 boundary in validLarkUserIDs
	ids200 := make([]string, larkUrgentUsersMax)
	for i := range ids200 {
		ids200[i] = fmt.Sprintf("%d", 1000+i)
	}
	if !validLarkUserIDs(ids200) {
		t.Fatal("expected 200 valid user IDs to pass")
	}
	ids201 := append(append([]string{}, ids200...), "999999")
	if validLarkUserIDs(ids201) {
		t.Fatal("expected 201 user IDs to be rejected")
	}
}
