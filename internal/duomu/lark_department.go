package duomu

import (
	"cmp"
	"context"
	"errors"
	"log"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	larkDepartmentWait = 8 * time.Second
	// larkDepartmentLife is how long after it was asked a question may still be
	// answered from the owner's own material. Later it is a no without a lookup,
	// so its answer need not be kept any longer.
	larkDepartmentLife = 2 * time.Hour
	larkClockSkew      = time.Minute
)

// larkDepartments holds each request to the first answer it got. Nothing is
// stored: a request from before this process started may have had an answer
// that is gone, so it is a no.
type larkDepartments struct {
	started time.Time
	wait    time.Duration // zero is larkDepartmentWait
	answers sync.Map      // larkDepartmentQuestion to *larkDepartmentAnswer
}

// larkDepartmentQuestion is what an answer holds for: a request, under one list
// of departments, since the last switch between the main and the standby hub.
type larkDepartmentQuestion struct {
	trigger, list string
	takeover      uint64
}

type larkDepartmentAnswer struct {
	asked   time.Time
	done    chan struct{}
	inside  bool        // once done is closed
	refused atomic.Bool // someone ran out of time and was told no
}

// asked reports whether a message really was sent while this process ran.
func (d *larkDepartments) asked(sent time.Time) bool {
	return sent.After(d.started) && time.Until(sent) < larkClockSkew
}

// fromColleague tells whether another person asked, by the word meant for
// others, and it is known who.
func (q *larkRequest) fromColleague() bool {
	return q != nil && q.Actor == larkMember && q.OtherTrigger && q.Doc == nil && q.Sender != ""
}

// askerInDepartment reports whether the person behind another person's request
// belongs to a department on the owner's list, given as it is stored and with
// the takeover it was read under. It is asked only when the answer decides
// something. Every doubt, failure and delay answers no, and that no also holds
// for the rest of the request.
func (h *extHost) askerInDepartment(t *Trigger, departments string, takeover uint64) bool {
	if h == nil || t == nil || t.ID == "" || t.LarkRequest == nil {
		return false
	}
	d, q := &h.departments, t.LarkRequest
	// Also for a request that has had its answer.
	list, err := decodeAskerDepartments(departments)
	if err != nil || len(list.Departments) == 0 {
		return false
	}
	if !d.asked(t.At) || time.Since(t.At) > larkDepartmentLife {
		return false
	}
	ext, conv, ok := channelOf(t.effectiveExtThread())
	if !ok || ext != larkxID || !q.fromColleague() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), cmp.Or(d.wait, larkDepartmentWait))
	defer cancel()
	question := larkDepartmentQuestion{trigger: t.ID, list: sha256Hex([]byte(departments)), takeover: takeover}
	answer := &larkDepartmentAnswer{asked: t.At, done: make(chan struct{})}
	if first, known := d.answers.LoadOrStore(question, answer); known {
		answer = first.(*larkDepartmentAnswer)
	} else {
		d.forgetOld()
		go func() {
			defer close(answer.done)
			inside, err := h.lookUpDepartment(ctx, conv, q.Sender, list)
			if err != nil {
				log.Printf("ext %s: department of the asker unknown: %s", larkxID, larkDepartmentFailure(err))
			}
			answer.inside = inside && err == nil
		}()
	}
	select {
	case <-answer.done:
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		answer.refused.Store(true)
		return false
	}
	return answer.inside && !answer.refused.Load()
}

func (d *larkDepartments) forgetOld() {
	d.answers.Range(func(id, answer any) bool {
		if time.Since(answer.(*larkDepartmentAnswer).asked) > larkDepartmentLife {
			d.answers.Delete(id)
		}
		return true
	})
}

func (h *extHost) lookUpDepartment(ctx context.Context, conv, sender string, list askerDepartmentList) (bool, error) {
	c, ok, err := h.store.convContext(ctx, conv)
	if err != nil {
		return false, err
	}
	r := h.run(larkxID)
	peer, proc := r.messageReadPeer()
	if !ok || c.Chat == "" || peer == nil {
		return false, extproto.Errorf(extproto.ErrNotRunning, "")
	}
	var res extproto.InboxLarkActionResult
	err = peer.Call(ctx, extproto.MInboxLarkAction, struct {
		extproto.InboxLarkActionRequest
		Generation string `json:"_proc_generation,omitempty"`
	}{extproto.InboxLarkActionRequest{
		Action: "asker_in_department", ChatID: c.Chat, UserIDs: []string{sender}, Departments: list.names(),
	}, proc.Generation}, &res)
	if err := cmp.Or(ctx.Err(), err); err != nil { // an answer after the deadline is none
		return false, err
	}
	// Neither is one from a program that was replaced meanwhile.
	if now, nowProc := r.messageReadPeer(); h.run(larkxID) != r || now != peer || nowProc.Generation != proc.Generation || nowProc.PID != proc.PID {
		return false, extproto.Errorf(extproto.ErrNotRunning, "")
	}
	return res.InDepartment, nil
}

// larkDepartmentFailure is what the log may say: the extension's own words can
// name people and departments.
func larkDepartmentFailure(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return extproto.ErrTimeout
	}
	var e *extproto.Error
	if errors.As(err, &e) && slices.Contains([]string{
		extproto.ErrTimeout, extproto.ErrClosed, extproto.ErrHubUnavailable, extproto.ErrNotRunning,
		extproto.ErrNotSignedIn, extproto.ErrUnknownMethod, extproto.ErrInvalidParams,
	}, e.Code) {
		return e.Code
	}
	return extproto.ErrInternal
}
