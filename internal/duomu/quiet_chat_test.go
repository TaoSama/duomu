package duomu

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestQuietChatSettingPersistsAndDefaultsOff(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	read := func() superView {
		t.Helper()
		res := call(http.MethodGet, "/api/super", nil)
		var view superView
		if res.Code != http.StatusOK {
			t.Fatalf("status %d: %s", res.Code, res.Body)
		}
		if err := json.Unmarshal(res.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	if read().QuietChat {
		t.Fatal("quiet chat enabled by default")
	}
	for _, enabled := range []bool{true, false} {
		settings := sp.st.Settings
		settings.QuietChat = enabled
		res := call(http.MethodPost, "/api/super/settings", map[string]any{"settings": settings})
		if res.Code != http.StatusOK {
			t.Fatalf("save setting: %d %s", res.Code, res.Body)
		}
		if err := sp.flushLocked(); err != nil {
			t.Fatal(err)
		}
		saved, err := loadState(db)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Settings.QuietChat != enabled || read().QuietChat != enabled {
			t.Fatalf("quiet chat setting %v was not saved and published", enabled)
		}
	}
}

func TestQuietChatSettleAndRetract(t *testing.T) {
	for _, tc := range []struct {
		name         string
		enabled      bool
		respond      string
		wantFirstAck bool
		wantLastAck  bool
	}{
		{name: "off"},
		{name: "silent", enabled: true, wantFirstAck: true, wantLastAck: true},
		{name: "explicit reply", enabled: true, respond: "reference", wantLastAck: true},
		{name: "unquoted reply", enabled: true, respond: "unquoted"},
		{name: "pending decision", enabled: true, respond: "pending"},
		{name: "provider error", enabled: true, respond: "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.QuietChat = tc.enabled
			pane := f.add("quiet", routerLabel, routerName, "claude", sp.routerDir())
			agent := f.panes[pane]
			agent.sim = true
			first, firstTrigger, err := sp.sayLocked("keep this note", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			last, lastTrigger, err := sp.sayLocked("one more note", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			sp.tick(t.Context())
			if sp.routerTurn == nil || firstTrigger.Status != "delivered" || lastTrigger.Status != "delivered" {
				t.Fatalf("batch was not delivered: %v, %s, %s", sp.routerTurn, firstTrigger.Status, lastTrigger.Status)
			}
			if tc.enabled {
				human, unanswered := sp.quietChatTurnLocked(sp.routerTurn)
				if !human || len(unanswered) != 2 {
					t.Fatalf("active chat batch = %v, %d unanswered", human, len(unanswered))
				}
			}
			switch tc.respond {
			case "reference":
				sp.Reply(mainThread, "First request answered", firstTrigger.ID, nil)
			case "unquoted":
				sp.Reply(mainThread, "I answered the requests", "", nil)
			case "pending":
				sp.Reply(mainThread, "Which one?", firstTrigger.ID, []string{"First", "Second"})
			}
			agent.sim, agent.status = false, "idle"
			agent.screen = agent.simScreen()
			if tc.respond == "error" {
				agent.screen += "\n429\n❯"
			}
			ageRouterTurn(t, sp, false)
			sp.routerSettled(t.Context(), pane)
			if tc.respond == "error" {
				if sp.routerTurn == nil || !sp.routerTurn.Failed {
					t.Fatal("provider error was not tracked")
				}
			} else if sp.routerTurn != nil {
				t.Fatal("clean turn did not settle")
			}
			lastID, firstID := last.ID, first.ID
			sp = reopenRouterHub(t, sp)
			for id, want := range map[string]bool{firstID: tc.wantFirstAck, lastID: tc.wantLastAck} {
				e, _ := sp.entryLocked(id)
				if e == nil || e.SilentAck != want {
					t.Fatalf("%s ack after restart = %v, want %v", id, e, want)
				}
			}
			if tc.wantLastAck {
				// Retract with the feature disabled and the original entry
				// already outside the in-memory window.
				sp.st.Settings.QuietChat = false
				sp.st.Entries = nil
				reply, warning, err := sp.reply(mainThread, "Now a full answer", lastTrigger.ID, nil, false, nil, nil, "", "", "")
				if err != nil || reply.ClearedAck != lastID || (reply.Re != nil && reply.Re.Entry != "") {
					t.Fatalf("late reply = %+v, warning=%q, error=%v", reply, warning, err)
				}
				entry, _ := sp.entryLocked(lastID)
				if entry == nil || entry.SilentAck {
					t.Fatalf("late reply did not retract persisted marker: %+v", entry)
				}
			}
		})
	}
}

func TestQuietChatDeliveredHumanOptionAndBackground(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.QuietChat = true
	pane := f.add("quiet", routerLabel, routerName, "claude", sp.routerDir())
	f.panes[pane].sim = true
	sp.Ingest("timer", mainThread, "timer", "routine", "", routerName, "")
	prompt, _, err := sp.reply(mainThread, "Keep the attachment?", "", []string{"Keep it"}, false, nil, []replyFile{{Name: "report.txt"}}, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	pick, _, err := sp.sayLocked("Keep it", prompt.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	// A queued human message cannot turn a background delivery into a human turn.
	background := &routerTurn{StartedAt: time.Now(), Pane: pane, Triggers: []string{sp.st.Triggers[0].ID}}
	if human, _ := sp.quietChatTurnLocked(background); human {
		t.Fatal("timer was counted as a human turn")
	}
	sp.tick(t.Context())
	human, unanswered := sp.quietChatTurnLocked(sp.routerTurn)
	if !human || len(unanswered) != 1 || unanswered[0].ID != pick.ID {
		t.Fatalf("delivered option in mixed batch = %v, %v", human, unanswered)
	}
	agent := f.panes[pane]
	agent.sim, agent.status = false, "idle"
	agent.screen = agent.simScreen()
	ageRouterTurn(t, sp, false)
	sp.routerSettled(t.Context(), pane)
	receipt, _ := sp.entryLocked(pick.ID)
	original, _ := sp.entryLocked(prompt.ID)
	if !receipt.SilentAck || len(original.Files) != 1 {
		t.Fatal("option receipt not marked or its prompt lost its attachment")
	}
}
