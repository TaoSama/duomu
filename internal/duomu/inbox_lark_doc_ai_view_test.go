package duomu

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLarkDocAIStatusUsesThreadIndex(t *testing.T) {
	_, h, _, c := docAIHub(t, nil)
	db := h.store.db
	thread := c.thread()
	plan, err := db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+docAIStatusQuery,
		time.Now().Add(-outboxKeep).Unix(), larkSource, thread, thread+extTopicSep, thread+"$")
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Close()
	var details []string
	for plan.Next() {
		var id, parent, unused int
		var detail string
		if err := plan.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	if err := plan.Err(); err != nil {
		t.Fatal(err)
	}
	t.Log(details)
	for _, want := range []string{
		"SEARCH t USING INDEX triggers_thread (thread=?)",
		"SEARCH t USING INDEX triggers_thread (thread>? AND thread<?)",
	} {
		if !slices.Contains(details, want) {
			t.Fatalf("expected %q in query plan", want)
		}
	}

	now := time.Now()
	for i, row := range []struct {
		thread, source string
		at             time.Time
		document       bool
	}{
		{thread + "#旧话题", larkSource, now, true},
		{thread, larkSource, now, true},
		{thread + "#", larkSource, now, true},
		{thread + "$", larkSource, now, true},
		{thread + "neighbor#topic", larkSource, now, true},
		{thread + "!#topic", larkSource, now, true},
		{thread + "#older", larkSource, now.Add(-2 * outboxKeep), true},
		{thread + "#other-source", "other", now, true},
		{thread + "#ordinary-chat", larkSource, now, false},
	} {
		id := fmt.Sprint(i)
		data := fmt.Sprintf(`{"ref":%q,"status":"pending"}`, id)
		if row.document {
			data = strings.TrimSuffix(data, "}") + `,"lark_request":{"doc":{"comment":"shared"}}}`
		}
		if _, err := db.Exec(`INSERT INTO triggers(id,n,at,status,source,thread,data) VALUES (?,?,?,?,?,?,?)`,
			id, i, row.at.Unix(), "pending", row.source, row.thread, data); err != nil {
			t.Fatal(err)
		}
	}
	view, err := h.docAIView(c, true)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, status := range view.Threads["shared"] {
		got = append(got, status.Reply)
	}
	if len(view.Threads) != 1 || !slices.Equal(got, []string{"0", "1", "2"}) {
		t.Fatalf("unexpected statuses: %+v", view.Threads)
	}
}
