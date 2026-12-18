package duomu

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestTopicCheckAckScope(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	add := func(topic string, opts []string, check bool) string {
		t.Helper()
		e, _, err := sp.reply(mainThread, "Review the result", "", opts, check, nil, nil, "", "", topic)
		if err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	same := add("Build", nil, true)
	other := add("Release", nil, true)
	untagged := add("", nil, true)
	combined := add("Build", []string{"Go", "Wait"}, true)
	option := add("Build", []string{"Go", "Wait"}, false)

	say := func(body map[string]any) {
		t.Helper()
		if rec := call(http.MethodPost, "/api/super/say", body); rec.Code != http.StatusOK {
			t.Fatalf("say = %d: %s", rec.Code, rec.Body.String())
		}
	}
	say(map[string]any{"text": "Go", "re": option, "pick": true})
	say(map[string]any{"text": "An unrelated update"})
	if got := pendingIDs(t, call); !slices.Equal(got, []string{same, other, untagged, combined}) {
		t.Fatalf("pending after option pick and untagged chat = %v", got)
	}
	say(map[string]any{"text": "Go", "topic": "Build"})
	if got := pendingIDs(t, call); !slices.Equal(got, []string{other, untagged, combined}) {
		t.Fatalf("pending after same-topic chat = %v", got)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if d := sp.decisionLocked(same); d.Status != decisionDone || d.Answer == nil || !d.Answer.Dismissed {
		t.Fatalf("pure check = %+v, want acknowledged", d)
	}
	if !sp.topicDoneAt["Build"].IsZero() {
		t.Fatal("topic got a completion time with a decision still pending")
	}
}

func TestTopicCheckAckPreservesQuotedReply(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	quoted, _, err := sp.reply(mainThread, "First result", "", nil, true, nil, nil, "", "", "Build")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := sp.reply(mainThread, "Second result", "", nil, true, nil, nil, "", "", "Build")
	if err != nil {
		t.Fatal(err)
	}

	rec := call(http.MethodPost, "/api/super/say", map[string]any{
		"text": "Reviewed", "re": quoted.ID, "topic": "Release",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("say = %d: %s", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	d := sp.decisionLocked(quoted.ID)
	if d.Status != decisionDone || d.Answer == nil || d.Answer.Dismissed || d.Answer.Choice != "Reviewed" || d.Answer.At.IsZero() {
		t.Fatalf("quoted decision = %+v, answer = %+v", d, d.Answer)
	}
	if !sp.st.Dismissed[other.ID] || !sp.topicDoneAt["Build"].Equal(d.Answer.At) {
		t.Fatalf("second check dismissed = %v, topic done at %v, want %v", sp.st.Dismissed[other.ID], sp.topicDoneAt["Build"], d.Answer.At)
	}
}

func TestTopicCheckAckHeldAtomic(t *testing.T) {
	for _, running := range []bool{false, true} {
		t.Run(fmt.Sprintf("running=%v", running), func(t *testing.T) {
			sp, db, call := newPendingTestEnv(t)
			now := time.Now()
			check, _, err := sp.reply(mainThread, "First result", "", nil, true, nil, nil, "", "", "Build")
			if err != nil {
				t.Fatal(err)
			}
			other, _, err := sp.reply(mainThread, "Another topic", "", nil, true, nil, nil, "", "", "Release")
			if err != nil {
				t.Fatal(err)
			}
			if running {
				sp.st.Workers["build"] = &Worker{Name: "build", Topic: "Build", Status: "running"}
			}
			sp.mu.Lock()
			for range keepEntries {
				sp.st.Entries = append(sp.st.Entries, &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "Update", At: now})
			}
			err = sp.flushLocked()
			sp.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if got := pendingIDs(t, call); !slices.Equal(got, []string{check.ID, other.ID}) {
				t.Fatalf("pending before reply = %v", got)
			}
			if sp.memEntryLocked(check.ID) != nil || sp.heldCache[check.ID] == nil {
				t.Fatal("expected a cached held entry outside the live window")
			}

			if _, err := db.Exec(`CREATE TEMP TRIGGER fail_held BEFORE INSERT ON kv WHEN NEW.k = 'held' BEGIN SELECT RAISE(ABORT, 'injected held write failure'); END`); err != nil {
				t.Fatal(err)
			}
			body := map[string]any{"text": "Reviewed", "topic": "Build", "client_id": "reply-1"}
			if rec := call(http.MethodPost, "/api/super/say", body); rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("failed say = %d, want 503: %s", rec.Code, rec.Body.String())
			}
			stored, err := loadState(db)
			if err != nil {
				t.Fatal(err)
			}
			for _, st := range []*State{stored, sp.st} {
				if !slices.Equal(st.Held, []string{check.ID, other.ID}) || st.Dismissed[check.ID] || st.Entries[len(st.Entries)-1].ClientID != "" || len(st.Triggers) != 0 {
					t.Fatalf("failed transaction leaked state: held=%v dismissed=%v triggers=%d last=%+v", st.Held, st.Dismissed, len(st.Triggers), st.Entries[len(st.Entries)-1])
				}
			}

			if _, err := db.Exec(`DROP TRIGGER temp.fail_held`); err != nil {
				t.Fatal(err)
			}
			rec := call(http.MethodPost, "/api/super/say", body)
			if rec.Code != http.StatusOK {
				t.Fatalf("say retry = %d: %s", rec.Code, rec.Body.String())
			}
			replay := call(http.MethodPost, "/api/super/say", body)
			if replay.Code != rec.Code || replay.Body.String() != rec.Body.String() {
				t.Fatalf("idempotent replay = %d: %s", replay.Code, replay.Body.String())
			}
			stored, err = loadState(db)
			if err != nil {
				t.Fatal(err)
			}
			for _, st := range []*State{stored, sp.st} {
				if !slices.Equal(st.Held, []string{other.ID}) || !st.Dismissed[check.ID] || len(st.Triggers) != 1 || st.Entries[len(st.Entries)-1].ClientID != "reply-1" {
					t.Fatalf("retry state: held=%v dismissed=%v triggers=%d last=%+v", st.Held, st.Dismissed, len(st.Triggers), st.Entries[len(st.Entries)-1])
				}
			}
			if sp.heldCache[check.ID] != nil {
				t.Fatal("dismissed held entry still in cache")
			}
			reloaded := &Super{st: stored, db: db}
			reloaded.loadTopicDoneAtLocked()
			var ids []string
			for _, item := range reloaded.pendingLocked(now) {
				ids = append(ids, item.ID)
			}
			if !slices.Equal(ids, []string{other.ID}) {
				t.Fatalf("reloaded pending = %v", ids)
			}
			if got := reloaded.topicDoneAt["Build"]; got.IsZero() != running || !got.Equal(sp.topicDoneAt["Build"]) {
				t.Fatalf("reloaded topic done at = %v, live = %v, running = %v", got, sp.topicDoneAt["Build"], running)
			}
		})
	}
}
