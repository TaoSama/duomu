package duomu

import (
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// shows has the assistant's answer with one call go out for real; the hub books
// it by a clock that is off by skew.
func (d *directConfirm) shows(skew time.Duration) string {
	d.t.Helper()
	asked := d.says(true, "/ai 发给elsewhere群")
	d.do(assistantFor(asked), "send_message", sendElsewhere("一").args)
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
	if len(first.OwnerApproved) != 0 || !strings.Contains(first.PromptNote, "过一会儿再回一次") {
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
		f.send(f.assistant("mine", asked), map[string]any{"chat": "7000000000000000001", "text": "示例通知"})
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
