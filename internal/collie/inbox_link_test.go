package collie

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestShowInboxLink(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	for _, tc := range []struct{ source, thread, href string }{
		{"webhook:github", "github:owner/repo#42", "#/inbox/github/owner%2Frepo%2342"},
		{larkSource, "ext:larkx:oc_1", "#/inbox/larkx/oc_1"},
		{larkBotSource, "ext:lark-bot:oc_2", "#/inbox/lark-bot/oc_2"},
		{"webhook:github", "github:owner/repo", ""},
		{larkSource, "ext:larkx:oc_1#om_root", "#/inbox/larkx/oc_1/om_root"},
		{larkBotSource, "ext:lark-bot:oc_2#om_root", ""},
		{"ext:wechat", "ext:wechat:chat", ""},
	} {
		tr := sp.Ingest(tc.source, tc.thread, "", "inbox item", "", "", "")
		for _, id := range []string{tr.ID, tr.Thread} {
			got, ok := sp.Show(t.Context(), id, 0)
			_, reported, hasLink := strings.Cut(got, "\ninbox: ")
			if !ok || hasLink != (tc.href != "") || (hasLink && !strings.HasPrefix(reported, tc.href+"\n")) {
				t.Errorf("show %s got %q, want inbox link %q", id, got, tc.href)
			}
		}
	}
}

func TestSameInboxTarget(t *testing.T) {
	for _, tc := range []struct {
		left, right string
		want        bool
	}{
		{"#/inbox/larkx/oc_a", "#/inbox/larkx/oc_a", true},
		{"#/inbox/github/owner%2Frepo%2342", "#/inbox/github/owner/repo%2342", false},
		{"#/inbox/github/owner%2Frepo%2342", "#/inbox/github/owner%2Frepo%2342", true},
		{"#/inbox/larkx/oc_a/om_root", "#/inbox/larkx/oc_a/om_root", true},
		{"#/inbox/larkx/oc_a/om_root", "#/inbox/larkx/oc_a", false},
		{"#/inbox/larkx/oc_a", "#/inbox/larkx/oc_b", false},
		{"#/inbox/larkx/oc_a", "#/inbox/lark-bot/oc_a", false},
		{"#/inbox/larkx/oc_a", "#/inbox/larkx/oc_a?x=1", false},
		{"", "", false},
	} {
		if got := sameInboxTarget(tc.left, tc.right); got != tc.want {
			t.Errorf("sameInboxTarget(%q, %q)=%v, want %v", tc.left, tc.right, got, tc.want)
		}
	}
}

func TestInboxReminderDraftSurvivesWorkingSet(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	const href = "#/inbox/github/owner%2Frepo%2342"
	const draft = "Thanks!\nI can review tomorrow."
	body, err := parseReply([]string{"--inbox", href, "--draft", draft}, strings.NewReader("Please review this"), false)
	if err != nil {
		t.Fatal(err)
	}
	rec := call("POST", "/api/super/reply", body)
	var res struct{ Entry string }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &res) != nil || res.Entry == "" {
		t.Fatalf("reply: %d %s", rec.Code, rec.Body)
	}
	entry, _ := sp.entryLocked(res.Entry)
	if entry.Text != "Please review this" || entry.InboxReminder == nil || entry.InboxReminder.Draft != draft {
		t.Fatalf("unexpected reminder text %q", entry.Text)
	}

	sp.flush()
	sp.st.Entries = nil // force a recall from SQLite
	draftRec := httptest.NewRecorder()
	sp.s.inboxReminderDraft(draftRec, httptest.NewRequest("GET", "/api/inbox/reminder?id="+res.Entry, nil))
	var got inboxReminder
	if draftRec.Code != 200 || json.Unmarshal(draftRec.Body.Bytes(), &got) != nil || got.Href != href || got.Draft != draft {
		t.Fatalf("fetch draft: %d %s", draftRec.Code, draftRec.Body)
	}

	for _, args := range [][]string{
		{"--draft", draft},
		{"--inbox", href, "--thread", "ext:larkx:oc_1"},
		{"--inbox", href, "--to", "larkx"},
		{"--inbox", href + "?draft=e1"},
		{"--inbox", "#/inbox/larkx/%FF"},
		{"--inbox", "#/inbox/github/item/om_root"},
		{"--inbox", "#/inbox/lark-bot/oc_1/om_root"},
		{"--inbox", "#/inbox/larkx/oc_1/om_root?x=1"},
	} {
		if _, err := parseReply(args, strings.NewReader("Reminder"), false); err == nil {
			t.Errorf("parseReply(%q) accepted invalid flags", args)
		}
	}
}
