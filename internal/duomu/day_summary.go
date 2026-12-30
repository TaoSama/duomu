package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Day summary: the small model writes a short, kept summary of each day for
// the workbench's Today page. The hub decides when (docs/workbench/workbench.md),
// and a finished day is never rewritten.

const (
	// daySummaryCutHour is when one day ends and the next begins; it is the
	// only place that says so. It matches the page's yesterday/today/tomorrow.
	// daySummaryFinalHour then closes the day that ended.
	daySummaryCutHour   = 0
	daySummaryFinalHour = 4

	daySummaryExtraDone = 5                 // newly finished things that earn an extra write
	daySummaryExtraGap  = 150 * time.Minute // at least this long after the previous one
	daySummaryHold      = time.Hour         // no extra write this close to the next fixed hour
	daySummaryMaxAuto   = 5                 // automatic writes a day, the final one included

	daySummaryRetryAfter = 30 * time.Minute
	daySummaryMaxTries   = 3
	daySummaryManualGap  = 2 * time.Minute
	daySummaryMaxManual  = 10

	daySummaryCheckEvery = 30 * time.Second
	daySummaryDateLayout = "2006-01-02"
	daySummaryLangKV     = "day_summary_lang"
	daySummaryNoticeKV   = "day_summary_notice"
	daySummaryModelKV    = "day_summary_model"
	daySummaryRemindGap  = 30 * 24 * time.Hour

	daySummaryManualKey = "manual"
	daySummaryExtraKey  = "extra"
)

var daySummaryHours = [...]int{12, 18, 22}

const daySummarySchema = `
CREATE TABLE IF NOT EXISTS day_summaries (
    date  TEXT PRIMARY KEY,
    final INTEGER NOT NULL DEFAULT 0,
    data  TEXT NOT NULL
);
`

// errDaySummaryTaken means the stored day is not the one that was read:
// another hub wrote it meanwhile, or it is final.
var errDaySummaryTaken = errors.New("day summary was written by someone else or is final")

type daySummaryPoint struct {
	Kind  string `json:"kind"` // done | doing | blocked | decide
	Title string `json:"title"`
	Href  string `json:"href"`
	Text  string `json:"text"`
}

type daySummaryText struct {
	Lang   string            `json:"lang"`
	At     time.Time         `json:"at"` // it covers what happened up to here
	Text   string            `json:"text"`
	Points []daySummaryPoint `json:"points"`
}

// daySummaryAttempt is saved before the model is called, so a restart cannot
// start the same write over right away. It is cleared once a write succeeds.
type daySummaryAttempt struct {
	Key    string    `json:"key"`
	Tries  int       `json:"tries"`
	At     time.Time `json:"at"`
	Code   string    `json:"code,omitempty"` // why it failed; "" while running or cut off
	Config string    `json:"config"`
}

type daySummaryRow struct {
	Date        string             `json:"date"`
	Summary     *daySummaryText    `json:"summary,omitempty"`
	FinalizedAt time.Time          `json:"finalized_at,omitzero"` // without a Summary: a quiet day
	Auto        int                `json:"auto,omitempty"`
	Manual      int                `json:"manual,omitempty"`
	ManualAt    time.Time          `json:"manual_at,omitzero"`
	Attempt     *daySummaryAttempt `json:"attempt,omitempty"`

	stored string // as it is in the database, "" when it is not there yet
}

func (r *daySummaryRow) coveredTo() time.Time {
	if r.Summary == nil {
		return time.Time{}
	}
	return r.Summary.At
}

type daySummaryJob struct {
	day   daySummaryDay
	row   *daySummaryRow
	model daySummaryModel
	final bool
	auto  bool
	lang  string
}

// daySummaries is the in-memory side. mu may be held while taking Super.mu,
// never the other way round.
type daySummaries struct {
	mu        sync.Mutex
	busy      bool
	writing   string    // the date being written
	manual    string    // the date the human asked to update, until a tick takes it
	asked     time.Time // when they did
	lastCheck time.Time
	skipped   time.Time // the last fixed hour found to have nothing new
	config    string
	rev       atomic.Uint64
}

type daySummaryDay struct {
	date string
	wbAgendaDay
}

// daySummaryDate is the day of the calendar date t falls on.
func daySummaryDate(t time.Time) daySummaryDay {
	at := func(offset int) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day()+offset, daySummaryCutHour, 0, 0, 0, t.Location())
	}
	return daySummaryDay{t.Format(daySummaryDateLayout), wbAgendaDay{at(0), at(1)}}
}

// daySummaryDayAt is the day now belongs to.
func daySummaryDayAt(now time.Time) daySummaryDay {
	day := daySummaryDate(now)
	if now.Before(day.from) {
		return day.previous()
	}
	return day
}

func (d daySummaryDay) previous() daySummaryDay {
	return daySummaryDate(time.Date(d.from.Year(), d.from.Month(), d.from.Day()-1, 12, 0, 0, 0, d.from.Location()))
}

func (d daySummaryDay) hour(h int) time.Time {
	return time.Date(d.from.Year(), d.from.Month(), d.from.Day(), h, 0, 0, 0, d.from.Location())
}

// lastHour is the latest fixed hour up to now, zero before the first.
func (d daySummaryDay) lastHour(now time.Time) (last time.Time) {
	for _, h := range daySummaryHours {
		if at := d.hour(h); !at.After(now) {
			last = at
		}
	}
	return last
}

func (d daySummaryDay) finalAt() time.Time {
	at := time.Date(d.to.Year(), d.to.Month(), d.to.Day(), daySummaryFinalHour, 0, 0, 0, d.to.Location())
	if at.Before(d.to) {
		at = at.AddDate(0, 0, 1)
	}
	return at
}

// due names the write the running day needs at now, "" for none. news tells
// whether anything happened after the last write and up to a time; done holds
// when things were finished that day.
func (d daySummaryDay) due(now time.Time, row *daySummaryRow, news func(until time.Time) bool, done []time.Time) string {
	if row.Auto >= daySummaryMaxAuto-1 { // the last one belongs to the final write
		return ""
	}
	last := d.lastHour(now)
	if last.IsZero() {
		return ""
	}
	written := row.coveredTo()
	if written.Before(last) && news(last) {
		return last.Format("15:04")
	}
	i := slices.IndexFunc(daySummaryHours[:], func(h int) bool { return d.hour(h).After(now) })
	if i < 0 {
		return ""
	}
	left := len(daySummaryHours) - i
	if now.After(d.hour(daySummaryHours[i]).Add(-daySummaryHold)) || row.Auto+1+left >= daySummaryMaxAuto {
		return ""
	}
	since := written
	if since.Before(last) { // that hour had nothing to write about; it still counts as a look
		since = last
	}
	finished := 0
	for _, at := range done {
		if at.After(written) && !at.After(now) {
			finished++
		}
	}
	if now.Sub(since) >= daySummaryExtraGap && finished >= daySummaryExtraDone {
		return daySummaryExtraKey
	}
	return ""
}

// running reports whether the model may still be answering, here or on the hub
// that was active before.
func (a *daySummaryAttempt) running(now time.Time) bool {
	return a != nil && a.Code == "" && now.Sub(a.At) < daySummaryTimeout
}

// next is the attempt that would write key now, nil while it has to wait. One
// that failed waits for the next fixed hour or changed settings; one that was
// cut off by a restart may go again after a while.
func (a *daySummaryAttempt) next(key, config string, now time.Time) *daySummaryAttempt {
	if a.running(now) {
		return nil
	}
	next := &daySummaryAttempt{Key: key, Tries: 1, At: now, Config: config}
	if a == nil || a.Config != config {
		return next
	}
	if key == daySummaryExtraKey {
		next.Key = a.Key // an extra write is no reason to go again early
	}
	if a.Key != next.Key {
		return next
	}
	if a.Code != "" || a.Tries >= daySummaryMaxTries || now.Sub(a.At) < daySummaryRetryAfter {
		return nil
	}
	next.Tries = a.Tries + 1
	return next
}

// failure is why the last write did not work, "" once the settings changed.
func (a *daySummaryAttempt) failure(config string) string {
	if a == nil || a.Config != config {
		return ""
	}
	return a.Code
}

func (sp *Super) loadDaySummary(ctx context.Context, date string) (*daySummaryRow, error) {
	row := &daySummaryRow{Date: date}
	var raw string
	err := sp.db.QueryRowContext(ctx, `SELECT data FROM day_summaries WHERE date = ?`, date).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return row, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(raw), row); err != nil {
		return nil, fmt.Errorf("decode day summary %s: %w", date, err)
	}
	row.stored = raw
	return row, nil
}

// saveDaySummary replaces the day only as it was read, so of two writers the
// slower one is turned away.
func (sp *Super) saveDaySummary(row *daySummaryRow) error {
	if err := sp.checkRouterWritable(); err != nil {
		return err
	}
	raw, err := json.Marshal(row)
	if err != nil {
		return err
	}
	res, err := sp.db.Exec(`INSERT INTO day_summaries(date, final, data) VALUES(?, ?, ?)
		ON CONFLICT(date) DO UPDATE SET final = excluded.final, data = excluded.data WHERE final = 0 AND data = ?`,
		row.Date, !row.FinalizedAt.IsZero(), string(raw), row.stored)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return errDaySummaryTaken
	}
	row.stored = string(raw)
	return nil
}

func (sp *Super) daySummaryChanged() {
	sp.daySummary.rev.Add(1)
	sp.mu.Lock()
	sp.changed()
	sp.mu.Unlock()
}

// checkDaySummary runs every tick on the active hub and starts at most one write.
func (sp *Super) checkDaySummary(ctx context.Context) {
	if sp.checkRouterWritable() != nil {
		return
	}
	now := sp.now()
	d := &sp.daySummary
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.busy || d.manual == "" && now.Sub(d.lastCheck) < daySummaryCheckEvery {
		return
	}
	d.busy, d.lastCheck = true, now
	manual, asked := d.manual, d.asked
	d.writing, d.manual = manual, ""
	go func() {
		defer func() {
			d.mu.Lock()
			wrote := d.writing != ""
			d.busy, d.writing = false, ""
			d.mu.Unlock()
			if wrote {
				sp.daySummaryChanged()
			}
		}()
		job, err := sp.planDaySummary(ctx, now, manual, asked)
		if err != nil {
			log.Printf("day summary: %v", err)
			return
		}
		if job == nil {
			return
		}
		d.mu.Lock()
		d.writing = job.row.Date
		d.mu.Unlock()
		sp.daySummaryChanged()
		if err := sp.writeDaySummary(ctx, job); err != nil {
			log.Printf("day summary %s: %v", job.row.Date, err)
		}
	}()
}

// planDaySummary picks the write that is due and records the attempt. manual is
// the date the human asked for at asked, "" for an automatic check.
func (sp *Super) planDaySummary(ctx context.Context, now time.Time, manual string, asked time.Time) (*daySummaryJob, error) {
	model := sp.s.daySummaryModel()
	d := &sp.daySummary
	d.mu.Lock()
	changed := d.config != "" && d.config != model.configuration
	d.config = model.configuration
	d.mu.Unlock()
	if changed {
		sp.daySummaryChanged()
	}
	if model.missing != "" {
		return nil, nil
	}
	today := daySummaryDayAt(now)
	job := &daySummaryJob{day: today, model: model, lang: sp.daySummaryLang()}
	var err error
	if manual != "" {
		if manual != today.date { // the day ended before a tick took the request
			return nil, nil
		}
		if job.row, err = sp.loadDaySummary(ctx, today.date); err != nil {
			return nil, err
		}
		covered := job.row.coveredTo()
		if !job.row.FinalizedAt.IsZero() || !covered.IsZero() && !covered.Before(asked) || now.Sub(covered) < daySummaryManualGap || job.row.Attempt.running(now) {
			return nil, nil // another write got there first
		}
		job.row.Manual, job.row.ManualAt = job.row.Manual+1, now
		key := daySummaryManualKey
		if last := today.lastHour(now); !last.IsZero() {
			key = last.Format("15:04") // should it fail, the hub waits for the next hour as well
		}
		job.row.Attempt = &daySummaryAttempt{Key: key, Tries: 1, At: now, Config: model.configuration}
		return job, sp.saveDaySummary(job.row)
	}
	sp.mu.Lock()
	paused := sp.st.Settings.Paused
	sp.mu.Unlock()
	if paused {
		return nil, nil
	}
	job.auto = true
	if final, err := sp.planFinalDaySummary(ctx, now, today, job); err != nil || final {
		if err != nil || job.row == nil {
			return nil, err
		}
		return job, sp.saveDaySummary(job.row)
	}
	job.day = today
	if job.row, err = sp.loadDaySummary(ctx, today.date); err != nil {
		return nil, err
	}
	var newsErr error
	key := today.due(now, job.row, func(until time.Time) (found bool) {
		if job.row.Attempt.next(until.Format("15:04"), model.configuration, now) == nil {
			return false // it has to wait anyway: spare reading the whole day every check
		}
		found, newsErr = sp.daySummaryNewsAt(ctx, today, job.row.coveredTo(), until)
		return found
	}, sp.daySummaryDone(today))
	if newsErr != nil || key == "" {
		return nil, newsErr
	}
	next := job.row.Attempt.next(key, model.configuration, now)
	if next == nil {
		return nil, nil
	}
	job.row.Attempt = next
	return job, sp.saveDaySummary(job.row)
}

// planFinalDaySummary closes the previous day. It reports true when it used
// this check: job.row is then the day to write, or nil when closing it needed
// no model.
func (sp *Super) planFinalDaySummary(ctx context.Context, now time.Time, today daySummaryDay, job *daySummaryJob) (bool, error) {
	day := today.previous()
	if now.Before(day.finalAt()) {
		return false, nil
	}
	row, err := sp.loadDaySummary(ctx, day.date)
	if err != nil || !row.FinalizedAt.IsZero() {
		return false, err
	}
	// Failing for good, it gets another chance at every fixed hour.
	since := day.finalAt()
	if last := today.lastHour(now); last.After(since) {
		since = last
	}
	next := row.Attempt.next("final "+since.Format("15:04"), job.model.configuration, now)
	if next == nil {
		return false, nil
	}
	items, err := sp.daySummaryItems(ctx, day)
	if err != nil {
		return false, err
	}
	if !daySummaryNews(items, row.coveredTo()) {
		row.FinalizedAt, row.Attempt = now, nil
		if row.Summary != nil {
			row.Summary = row.Summary.withDecisions(sp.daySummaryDecisions(day))
		}
		if err := sp.saveDaySummary(row); err != nil {
			return false, err
		}
		sp.daySummaryChanged()
		return true, nil
	}
	row.Attempt = next
	job.day, job.row, job.final = day, row, true
	return true, nil
}

func (sp *Super) writeDaySummary(ctx context.Context, job *daySummaryJob) error {
	summary, err := sp.composeDaySummary(ctx, job)
	row := job.row
	if err != nil {
		if ctx.Err() != nil {
			return err // stopping: the saved attempt makes the next run wait
		}
		row.Attempt.Code = daySummaryFailure(err)
		reason := summarizeSmallModelErrorForNotice(err, job.model.key, job.model.provider.ProxyURL)
		return errors.Join(fmt.Errorf("small model failed (%s): %s", row.Attempt.Code, reason), sp.saveDaySummary(row))
	}
	if job.auto {
		row.Auto++
	}
	if job.final {
		row.FinalizedAt = sp.now()
		summary = summary.withDecisions(sp.daySummaryDecisions(job.day))
	}
	row.Summary, row.Attempt = summary, nil
	return sp.saveDaySummary(row)
}
