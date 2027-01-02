package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	kbLaneGroupCheck = "group_check"

	kbGroupCheckBatch   = 40
	kbGroupCheckTimeout = 3 * time.Minute
	kbGroupCheckTokens  = 6000
	kbGroupCheckEvery   = 2 * time.Minute
	kbGroupCheckMaxWait = time.Hour
	// The model is unsure of a few entries and says one thing now and another
	// next time. Asked this often, it has to allow an entry every time.
	kbGroupCheckVotes = 4
	// An entry the model answers for every time but leaves out this often is
	// withheld for good, until its text, the list or the question changes.
	kbGroupCheckMisses = 3
	kbGroupUnanswered  = "unanswered" // kept like a category
	// Fewer at a time than votes: the rest of the knowledge base and the main
	// chat use the same model.
	kbGroupCheckParallel = 3
	kbGroupOtherReason   = "other"
	kbGroupAnyName       = "群"
)

var kbGroupCheckOutput = kbStrictOutput("knowledge_base_group_check", kbGroupCheckTokens, `{
    "type": "object", "additionalProperties": false, "required": ["items"],
    "properties": {
      "items": {
        "type": "array",
        "items": {
          "type": "object", "additionalProperties": false, "required": ["id", "reason"],
          "properties": {"id": {"type": "string"}, "reason": {"type": "string"}}
        }
      }
    }
  }`)

// kbGroupCategories names the categories of group_check.md for the owner's log.
var kbGroupCategories = map[string]string{
	"blocked": "名单里的事", "judgment": "对人的评价", "personnel": "人事", "private": "私事",
	"access": "账号密钥", "security": "安全", "verbatim": "群里原话", "confidential": "写明保密",
}

// kbGroupModelReason is what the log tells of a refusal by the model.
func kbGroupModelReason(reason string) string {
	if reason == kbGroupUnanswered {
		return kbGroupNoAnswer
	}
	if category := kbGroupCategories[reason]; category != "" {
		return kbGroupModelRefused + "：" + category
	}
	return kbGroupModelRefused
}

// kbGroupChecker has the model look at the entries the rules let through, ahead
// of any question. An entry without a current mark is never given, so a slow or
// failing model only delays what colleagues can find.
type kbGroupChecker struct {
	block   atomic.Pointer[kbGroupCheckList] // never nil
	wake    chan struct{}
	reading chan struct{} // serialize cache lookup and fill
	batch   chan struct{} // background marks and reads share the same three calls

	// By digest, only for the checking goroutine.
	retry  map[string]kbGroupRetry
	quoted map[string]bool // found in a conversation, which need not be read again
}

// kbGroupTodo is an entry waiting for a mark.
type kbGroupTodo struct {
	*kbGroupUnit
	digest string
	kbGroupRetry
}

type kbGroupRetry struct {
	failed int
	missed int // times the model answered, but not for this entry
	after  time.Time
}

func newKBGroupChecker() *kbGroupChecker {
	c := &kbGroupChecker{wake: make(chan struct{}, 1), batch: make(chan struct{}, 1), reading: make(chan struct{}, 1)}
	c.block.Store(&kbGroupCheckList{})
	return c
}

// Each revision owns its count. A check finishing after a relist can only
// write into the old list, never into the one a heartbeat now reports.
type kbGroupCheckList struct {
	lines    []kbGroupBlock
	revision string
	allowed  atomic.Pointer[int64]
	blocked  atomic.Pointer[int64]
	pending  atomic.Pointer[int64]
}

// setBlock takes the list from the hub; an empty one stops the checks.
func (c *kbGroupChecker) setBlock(block []kbGroupBlock, revision string) {
	last := c.block.Load()
	if last.revision == revision && slices.Equal(last.lines, block) {
		return
	}
	c.block.Store(&kbGroupCheckList{lines: block, revision: revision})
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (list *kbGroupCheckList) count(left int) {
	n := int64(left)
	list.pending.Store(&n)
}

func (list *kbGroupCheckList) countWithTotals(allowed, blocked, left int) {
	a, b, n := int64(allowed), int64(blocked), int64(left)
	list.allowed.Store(&a)
	list.blocked.Store(&b)
	list.pending.Store(&n)
}

func kbGroupBackoff(failed int) time.Duration {
	return min(kbGroupCheckEvery<<min(failed, 10), kbGroupCheckMaxWait)
}

func (e *kbEngine) runGroupChecks(ctx context.Context, wg *sync.WaitGroup) {
	defer wg.Done()
	timer := time.NewTimer(kbGroupCheckEvery)
	defer timer.Stop()
	failed := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.group.wake:
			failed = 0
		case <-timer.C:
		}
		if err := e.checkGroupEntries(ctx); err == nil {
			failed = 0
		} else if ctx.Err() == nil {
			failed++
			log.Printf("knowledge-base: check entries for colleagues: %v", err)
		}
		timer.Reset(kbGroupBackoff(failed))
	}
}

// checkGroupEntries marks every entry that has no current mark. The first
// failing call ends the round.
func (e *kbEngine) checkGroupEntries(ctx context.Context) error {
	block := e.group.block.Load()
	if len(block.lines) == 0 {
		return nil
	}
	policy, err := newKBGroupPolicy(block.lines)
	if err != nil {
		return err
	}
	todo, allowed, blocked, unreadable, err := e.kbGroupUnchecked(ctx, policy)
	if err != nil {
		return err
	}
	left := len(todo) + unreadable
	block.countWithTotals(allowed, blocked, left)
	if e.recovery.active() != nil || !e.dedupeModelReady() {
		return nil
	}
	now := e.clock()
	todo = slices.DeleteFunc(todo, func(u kbGroupTodo) bool { return now.Before(u.after) })
	slices.SortStableFunc(todo, func(a, b kbGroupTodo) int { return cmp.Compare(a.failed, b.failed) })
	missed, asked := 0, 0
	defer func() {
		if missed > 0 {
			log.Printf("knowledge-base: check entries for colleagues: the model left out %d of %d", missed, asked)
		}
	}()
	for len(todo) > 0 && ctx.Err() == nil && e.canRun() && e.group.block.Load() == block {
		// One bad entry must not keep the others waiting: what failed together
		// is asked again in smaller batches.
		failed := todo[0].failed
		batch := todo[:min(len(todo), max(kbGroupCheckBatch>>failed, 1))]
		if n := slices.IndexFunc(batch, func(u kbGroupTodo) bool { return u.failed != failed }); n > 0 {
			batch = batch[:n]
		}
		todo = todo[len(batch):]
		reasons, err := e.askGroupReasons(ctx, policy, batch)
		// After a channel failure the entries wait for the next channel.
		if errors.Is(err, errKBModelUnbound) || kbWaitsForChannel(err) || ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			asked += len(batch)
			for i, u := range batch {
				if _, ok := reasons[u.ref]; ok {
					continue
				}
				missed++
				if batch[i].missed++; batch[i].missed >= kbGroupCheckMisses {
					reasons[u.ref] = kbGroupUnanswered
				}
			}
		}
		if err := e.saveGroupMarks(ctx, batch, reasons); err != nil {
			return err
		}
		for _, reason := range reasons {
			if reason == "" {
				allowed++
			} else {
				blocked++
			}
		}
		left -= len(reasons)
		block.countWithTotals(allowed, blocked, left)
		if err != nil {
			return errors.New(summarizeSmallModelErrorForNotice(err, "", ""))
		}
	}
	return ctx.Err()
}

// kbGroupUnchecked lists what the rules allow but the model has not seen in its
// current form, counts already-decided entries, and drops the marks of entries that are gone.
func (e *kbEngine) kbGroupUnchecked(ctx context.Context, policy *kbGroupPolicy) ([]kbGroupTodo, int, int, int, error) {
	// Whether a group has a name, and which, is settled when somebody asks.
	units, err := kbGroupUnits(ctx, e.db, e.clock(), policy, func(string) string { return kbGroupAnyName })
	if err != nil {
		return nil, 0, 0, 0, err
	}
	marks, err := kbGroupMarks(ctx, e.db)
	if err != nil {
		return nil, 0, 0, 0, err
	}
	archives := newKBGroupArchives(e.store)
	retry := map[string]kbGroupRetry{}
	quoted := map[string]bool{}
	var todo []kbGroupTodo
	allowed, blocked, unreadable := 0, 0, 0
	for i := range units {
		if err := ctx.Err(); err != nil {
			return nil, 0, 0, 0, err
		}
		u := &units[i]
		digest := u.digest(policy)
		mark, known := marks[u.ref]
		delete(marks, u.ref)
		// Current rules win before any stored model mark (matches kbGroupVerdict),
		// without changing u.digest(policy) so by-name edits need no model calls.
		if policy.withhold(u) != "" {
			blocked++
			continue
		}
		if known && mark.digest == digest {
			if mark.reason != "" {
				blocked++
				continue
			}
			if e.group.quoted[digest] {
				quoted[digest] = true
				blocked++
				continue
			}
			if reason := archives.quotedReason(u); reason != "" {
				if reason == kbGroupQuoted {
					quoted[digest] = true
				}
				blocked++
				continue
			}
			allowed++
			continue
		}
		if e.group.quoted[digest] {
			quoted[digest] = true
			blocked++
			continue
		}
		if reason := archives.quotedReason(u); reason != "" {
			if reason == kbGroupQuoted {
				quoted[digest] = true
				blocked++
			} else {
				// Temporarily unreadable source on an unjudged entry: retry next round
				// and keep it pending so summary never reports 0 before it is judged.
				unreadable++
			}
			continue
		}
		r, ok := e.group.retry[digest]
		if ok {
			retry[digest] = r
		}
		todo = append(todo, kbGroupTodo{u, digest, r})
	}
	e.group.retry, e.group.quoted = retry, quoted
	return todo, allowed, blocked, unreadable, e.dropGroupMarks(ctx, marks)
}

func (e *kbEngine) dropGroupMarks(ctx context.Context, gone map[string]kbGroupMark) error {
	if len(gone) == 0 {
		return nil
	}
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for ref := range gone {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kb_group_marks WHERE ref=?`, ref); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type kbGroupCheckItem struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Belongs []string `json:"belongs,omitempty"`
	Text    string   `json:"text,omitempty"`
}

// askGroupReasons returns the model's reason for each entry: one refusal
// decides, and only as many permissions as there are votes allow. After a
// failure no further votes are asked for; what has no answer stays withheld.
func (e *kbEngine) askGroupReasons(ctx context.Context, policy *kbGroupPolicy, batch []kbGroupTodo) (map[string]string, error) {
	select {
	case e.group.batch <- struct{}{}:
		defer func() { <-e.group.batch }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	system, err := RenderKBGroupCheckSystem(policy.words)
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	items := make([]kbGroupCheckItem, len(batch))
	for i, u := range batch {
		id := strconv.Itoa(i + 1)
		refs[id] = u.ref
		items[i] = kbGroupCheckItem{ID: id, Title: u.Title, Belongs: u.names, Text: strings.TrimSpace(u.heading + "\n" + u.Text)}
	}
	user, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	req := kbModelRequest{
		Lane: kbLaneGroupCheck, System: system, User: string(user),
		MaxTokens: kbGroupCheckTokens, responsesOutput: kbGroupCheckOutput, sideFailure: new(sync.Once),
	}
	votes, errs := make([]map[string]string, kbGroupCheckVotes), make([]error, kbGroupCheckVotes)
	var failed atomic.Bool
	var next atomic.Int64
	var wg sync.WaitGroup
	for range kbGroupCheckParallel {
		wg.Go(func() {
			for i := next.Add(1) - 1; i < kbGroupCheckVotes && !failed.Load(); i = next.Add(1) - 1 {
				if votes[i], errs[i] = e.askGroupReasonsOnce(ctx, req, refs); errs[i] != nil {
					failed.Store(true)
				}
			}
		})
	}
	wg.Wait()
	reasons := map[string]string{}
	for _, u := range batch {
		allowed := 0
		for _, vote := range votes {
			switch reason, ok := vote[u.ref]; {
			case reason != "":
				if reasons[u.ref] == "" || kbGroupWholeReason(reason) {
					reasons[u.ref] = reason
				}
			case ok:
				allowed++
			}
		}
		if allowed == kbGroupCheckVotes {
			reasons[u.ref] = ""
		}
	}
	return reasons, errors.Join(errs...)
}

func (e *kbEngine) askGroupReasonsOnce(ctx context.Context, req kbModelRequest, refs map[string]string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, kbGroupCheckTimeout)
	defer cancel()
	raw, err := e.executor.CompleteJSON(ctx, req)
	if err != nil {
		return nil, err
	}
	var out struct {
		Items []struct {
			ID     string  `json:"id"`
			Reason *string `json:"reason"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode the check: %w", err)
	}
	reasons := map[string]string{}
	for _, item := range out.Items {
		ref, ok := refs[strings.TrimSpace(item.ID)]
		if !ok || item.Reason == nil {
			continue
		}
		reason := *item.Reason
		if reason != "" && kbGroupCategories[reason] == "" {
			reason = kbGroupOtherReason // the model's own words are kept nowhere
		}
		// Of two answers for one entry, the one that withholds it counts.
		if reasons[ref] == "" || kbGroupWholeReason(reason) {
			reasons[ref] = reason
		}
	}
	return reasons, nil
}

// saveGroupMarks stores the answers and puts off the entries without one.
func (e *kbEngine) saveGroupMarks(ctx context.Context, batch []kbGroupTodo, reasons map[string]string) error {
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := e.clock()
	for _, u := range batch {
		reason, answered := reasons[u.ref]
		if !answered {
			e.group.retry[u.digest] = kbGroupRetry{failed: u.failed + 1, missed: u.missed, after: now.Add(kbGroupBackoff(u.failed))}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO kb_group_marks(ref,digest,reason,marked_at) VALUES(?,?,?,?)`,
			u.ref, u.digest, reason, now.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// A refusal for the whole document takes precedence over a local omission.
func kbGroupWholeReason(reason string) bool {
	return reason == "blocked" || reason == "confidential"
}
