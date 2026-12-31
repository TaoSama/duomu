package duomu

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/TaoSama/duomu/internal/extproto"
)

// shows has the assistant's answer with one call go out for real; the hub books
// it by a clock that is off by skew.
func (d *directConfirm) shows(skew time.Duration) string {
	d.t.Helper()
	asked := d.says(true, "/ai 发给elsewhere群")
	d.asksFirst(assistantFor(asked), "send_message", sendElsewhere("一").args)
	o, err := d.h.sendOut(confirmThread, "准备好了", extproto.KindAnswer, runInfo{}, asked.ID)
	if err != nil {
		d.t.Fatal(err)
	}
	waitFor(d.t, "the answer", func() bool { return d.h.store.out(o.Ref).State == extproto.DeliverySent })
	if d.shownAt != "" {
		waitFor(d.t, "its time", func() bool { return !d.pending()[0].ShownAt.IsZero() })
	}
	booked := d.h.store.out(o.Ref)
	booked.DoneAt = booked.DoneAt.Add(skew)
	if err := d.h.store.putOut(booked); err != nil {
		d.t.Fatal(err)
	}
	return booked.MessageID
}

// A yes agrees only to what had reached the chat before it was sent, by the
// chat's own times. One that may be earlier runs nothing and drops nothing.
func TestOwnerConfirmYesBeforeTheAnswer(t *testing.T) {
	second := time.Now().Add(-20 * time.Second).Truncate(time.Second).UTC()
	const milli = "2006-01-02T15:04:05.000Z"
	shown := second.Add(900 * time.Millisecond)
	for _, tc := range []struct {
		name, shown string
		yes         time.Time
		quotes      bool
		want        int
	}{
		{"a second earlier", shown.Format(milli), shown.Add(-time.Second), false, 0},
		{"same second, earlier", shown.Format(milli), second, false, 0},
		{"just earlier", shown.Format(milli), shown.Add(-time.Millisecond), false, 0},
		{"same instant", shown.Format(milli), shown, false, 0},
		{"just later", shown.Format(milli), shown.Add(time.Millisecond), false, 1},
		{"time to the second, same second", second.Format(time.RFC3339), shown, false, 0},
		{"time to the second, next second", second.Format(time.RFC3339), second.Add(time.Second), false, 1},
		{"time unknown", "", time.Now(), false, 0},
		{"time unknown, quoted", "", time.Now(), true, 1},
		{"earlier, quoted", shown.Format(milli), second, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, skew := range []time.Duration{-time.Minute, time.Minute} {
				d := newDirectConfirm(t)
				d.shownAt = tc.shown
				answer := d.shows(skew)
				next := d.receives(true, "/ai 好", func(in *incomingMsg) {
					in.At = tc.yes
					if tc.quotes {
						in.LarkMessage.QuotedID = answer
					}
				})
				if len(next.OwnerApproved) != tc.want || len(d.pending()) != 1 {
					t.Errorf("hub clock off by %v: approved %d, want %d; %d left", skew, len(next.OwnerApproved), tc.want, len(d.pending()))
				}
			}
		})
	}
}

// Failing to learn the time costs the owner another yes, not the call.
func TestOwnerConfirmLearnsTheTimeOnTheNextYes(t *testing.T) {
	d := newDirectConfirm(t)
	d.shows(0)
	first := d.says(true, "/ai 确认")
	if len(first.OwnerApproved) != 0 || !strings.Contains(first.PromptNote, "请引用待确认的答复") {
		t.Fatalf("approved %d, note %q", len(first.OwnerApproved), first.PromptNote)
	}
	d.mu.Lock()
	d.shownAt = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	d.mu.Unlock()
	d.says(true, "/ai 确认")
	waitFor(t, "its time", func() bool { return !d.pending()[0].ShownAt.IsZero() })
	if again := d.says(true, "/ai 确认"); len(again.OwnerApproved) != 1 {
		t.Fatalf("approved %d", len(again.OwnerApproved))
	}
}

// One failed read is made up for before the owner says anything.
func TestOwnerConfirmReadsTheTimeAgain(t *testing.T) {
	d := newDirectConfirm(t)
	d.shownAt = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	d.reads = func() error {
		d.reads = nil
		return extproto.Errorf(extproto.ErrMessageNotFound, "not there yet")
	}
	d.shows(0)
	if yes := d.says(true, "/ai 确认"); len(yes.OwnerApproved) != 1 {
		t.Fatalf("approved %d", len(yes.OwnerApproved))
	}
}

// A document's times are to the second, from the same thread.
func TestOwnerDocConfirmYesBeforeTheAnswer(t *testing.T) {
	for after, want := range map[time.Duration]int{-time.Second: 0, 0: 0, time.Second: 1} {
		f := newOwnerDocFixture(t)
		asked := f.writes("first", true, "/ai 给另一个会话发通知")
		f.send(f.assistant("mine", asked), map[string]any{confirmArg: confirmAsk, "chat": "7000000000000000001", "text": "示例通知"})
		f.answers("请确认", asked.ID)
		th := f.threads["first"]
		answer := &th.Replies[len(th.Replies)-1]
		answer.At = time.Now().Add(10 * time.Second).Unix()
		th.Replies = append(th.Replies, docFloor("yes", "1001", "/ai 确认", time.Unix(answer.At, 0).Add(after)))
		c, _ := f.h.store.conv(f.c.ID)
		fileDocTurns(t, f.h, c, *th)
		yes := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
		if left := f.pending("first"); len(yes.OwnerApproved) != want || len(left) != 1 {
			t.Errorf("%v after the answer: approved %d, want %d; %d left", after, len(yes.OwnerApproved), want, len(left))
		}
	}
}

// A yes the document gave no time runs nothing and drops nothing, and the next
// one counts.
func TestOwnerDocConfirmYesWithoutATime(t *testing.T) {
	f := newOwnerDocFixture(t)
	asked := f.writes("first", true, "/ai 给另一个会话发通知")
	f.send(f.assistant("mine", asked), map[string]any{confirmArg: confirmAsk, "chat": "7000000000000000001", "text": "示例通知"})
	f.answers("请确认", asked.ID)
	th := f.threads["first"]
	undated := docFloor("undated", "1001", "/ai 确认", time.Now())
	undated.At = 0
	th.Replies = append(th.Replies, undated)
	c, _ := f.h.store.conv(f.c.ID)
	n := len(f.sp.st.Triggers)
	started := time.Now().Add(-time.Hour) // as the hub does: what is older than it is history
	snapshot := fixtureSnapshot()
	snapshot.Comments = []extproto.LarkDocComment{*th}
	if err := f.h.fileDocSnapshot(c, snapshot, started, "", false); err != nil {
		t.Fatal(err)
	}
	if left := f.pending("first"); len(left) != 1 || left[0].Approved {
		t.Fatalf("%d left after the yes without a time", len(left))
	}
	if len(f.sp.st.Triggers) != n+1 || len(f.sp.st.Triggers[n].OwnerApproved) != 0 || !strings.Contains(f.sp.st.Triggers[n].PromptNote, "过一会儿再回一次") {
		t.Fatalf("the owner is not told: %d new", len(f.sp.st.Triggers)-n)
	}
	if yes := f.writes("first", true, "/ai 确认"); yes == nil || len(yes.OwnerApproved) != 1 {
		t.Fatalf("the next yes: %+v", yes)
	}
}

// pushes hands the owner's message to the hub as the connector does.
func (d *directConfirm) pushes(text, at, quoted string) Trigger {
	d.t.Helper()
	no, yes := false, true
	t := receiveLarkxTrigger(d.t, d.sp, d.h, extproto.Message{ChatID: "group", ChatKind: chatGroup, ID: uuid.NewString(), Owner: &yes,
		SenderName: "示例本人", Thread: "root_1", Text: text, At: at, OtherMention: &no, HumanSender: &yes, LarkMessage: extproto.LarkMessage{QuotedID: quoted}})
	if t == nil {
		return Trigger{}
	}
	d.sp.mu.Lock() // the hub may be running it already
	defer d.sp.mu.Unlock()
	return *t
}

// A yes Feishu gave no usable time runs nothing and drops nothing, however late
// the hub got it.
func TestOwnerConfirmYesWithoutATime(t *testing.T) {
	for _, at := range []string{"", "昨天 10:00", "2026-13-45T00:00:00Z"} {
		d := newDirectConfirm(t)
		d.shownAt = time.Now().Add(-10 * time.Second).UTC().Format(time.RFC3339Nano)
		answer := d.shows(0)
		d.waitReply()
		d.forget()
		next := d.pushes("/ai 确认", at, "")
		if next.OwnerDirect || len(next.OwnerApproved) != 0 || !strings.Contains(next.PromptNote, "请引用待确认的答复") || len(d.pending()) != 1 || d.pending()[0].Approved {
			t.Errorf("%q: approved %d, note %q, %d left", at, len(next.OwnerApproved), next.PromptNote, len(d.pending()))
			continue
		}
		time.Sleep(100 * time.Millisecond)
		if got := d.texts(); len(got) != 0 {
			t.Errorf("%q: sent %v", at, got)
		}
		d.pushes("/ai 确认", at, answer)
		d.waitReply()
		if got := d.texts(); len(got) != 1 {
			t.Errorf("%q, quoted: sent %v", at, got)
		}
	}
}

// A change of mind drops what was asked even in the second the answer came, so
// a later yes does not bring the old text back.
func TestOwnerConfirmChangeOfMindThenYes(t *testing.T) {
	second := time.Now().Add(-20 * time.Second).Truncate(time.Second).UTC()
	at := func(d time.Duration) string { return second.Add(d).Format(time.RFC3339Nano) }
	for name, change := range map[string]time.Duration{"same second": 600 * time.Millisecond, "next second": 1200 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			d := newDirectConfirm(t)
			d.shownAt = at(0)
			d.shows(0)
			o := d.h.store.out(d.pending()[0].Answer)
			o.DoneAt = second.Add(90 * time.Millisecond)
			if err := d.h.store.putOut(o); err != nil {
				t.Fatal(err)
			}
			d.pushes("/ai 改成明天再发", at(change), "")
			if left := d.pending(); len(left) != 0 {
				t.Errorf("%d still waiting after the change", len(left))
			}
			if yes := d.pushes("/ai 好", at(2*time.Second), ""); yes.OwnerDirect || len(yes.OwnerApproved) != 0 {
				t.Errorf("the yes approved %d", len(yes.OwnerApproved))
			}
			time.Sleep(100 * time.Millisecond)
			if got := d.texts(); len(got) != 0 {
				t.Errorf("sent %v", got)
			}
		})
	}
}

// A plain stop heard while the call waits for Feishu keeps it from going out.
func TestOwnerConfirmStopsOnTheWayIn(t *testing.T) {
	for _, text := range []string{"停一下我看看", "/ai 别发了我改一下", "不要发给他", "/ai please don't send the message", "名字打错了，先别发"} {
		d := newDirectConfirm(t)
		d.shownAt = time.Now().Add(-10 * time.Second).UTC().Format(time.RFC3339Nano)
		d.shows(0)
		d.waitReply()
		d.forget()
		now := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }
		d.mu.Lock()
		d.refuses = extproto.Errorf(errNotConnected, "offline")
		attempted := make(chan struct{})
		d.beforeRun = func() { close(attempted) } // cleared once it ran
		d.mu.Unlock()
		call := d.pending()[0].ID
		yes := d.pushes("/ai 确认", now(), "")
		select {
		case <-attempted:
		case <-time.After(5 * time.Second):
			t.Fatalf("%q: the call was never tried", text)
		}
		waitFor(t, "the call to wait", func() bool {
			_, waits := findConfirmState(d.h.threadAsk(confirmThread).ConfirmStates, call)
			return !waits && len(d.h.threadAsk(confirmThread).Confirms) == 1
		})
		d.pushes(text, now(), "")
		d.mu.Lock()
		d.refuses = nil
		d.mu.Unlock()
		d.h.run(larkxID).refreshStatus(t.Context())
		waitFor(t, "the outcome", func() bool { return d.request(yes.Ref).Status == "delivered" })
		if got := d.texts(); len(got) != 0 {
			t.Errorf("%q: sent %v", text, got)
		}
	}
}

// Without the floor ID of the answer nothing else in the thread stands in for it.
func TestOwnerDocConfirmNeedsTheFloorOfTheAnswer(t *testing.T) {
	const old = "上次的结果在这里\n\n🤖 AI 代答，仅供参考"
	for _, author := range []string{"1001", "2002"} {
		for _, sameText := range []bool{false, true} {
			f := newOwnerDocFixture(t)
			asked := f.writes("first", true, "/ai 给另一个会话发通知")
			f.send(f.assistant("mine", asked), map[string]any{confirmArg: confirmAsk, "chat": "7000000000000000001", "text": "示例通知"})
			shown := f.answers("请确认", asked.ID).Text
			o := f.h.store.out(f.pending("first")[0].Answer)
			o.MessageID = "" // sent, but Feishu did not return the floor
			if err := f.h.store.putOut(o); err != nil {
				t.Fatal(err)
			}
			text := old
			if sameText {
				text = shown
			}
			th := f.threads["first"]
			th.Replies[len(th.Replies)-1] = docFloor("other", author, text, time.Now().Add(-time.Minute))
			yes := f.writes("first", true, "/ai 确认")
			if left := f.pending("first"); yes == nil || len(yes.OwnerApproved) != 0 || !strings.Contains(yes.PromptNote, "过一会儿再回一次") || len(left) != 1 || left[0].Approved {
				t.Errorf("by %s, same text %v: %+v, %d left", author, sameText, yes, len(left))
			}
		}
	}
}
