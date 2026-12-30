package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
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

var errDaySummaryFinal = errors.New("day summary is final")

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
	writing   string // the date being written
	manual    string // the date the human asked to update, until a tick takes it
	lastCheck time.Time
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

func (d daySummaryDay) finalAt() time.Time {
	at := time.Date(d.to.Year(), d.to.Month(), d.to.Day(), daySummaryFinalHour, 0, 0, 0, d.to.Location())
	if at.Before(d.to) {
		at = at.AddDate(0, 0, 1)
	}
	return at
}

// due names the write the running day needs at now, "" for none. done holds
// when things were finished that day.
func (d daySummaryDay) due(now time.Time, row *daySummaryRow, done []time.Time) string {
	written := row.coveredTo()
	if row.Auto >= daySummaryMaxAuto-1 { // the last one belongs to the final write
		return ""
	}
	newUntil := func(until time.Time) (n int) {
		for _, at := range done {
			if at.After(written) && !at.After(until) {
				n++
			}
		}
		return n
	}
	left, last := 0, time.Time{}
	for _, h := range daySummaryHours {
		if at := d.hour(h); at.After(now) {
			if left == 0 && now.After(at.Add(-daySummaryHold)) {
				return ""
			}
			left++
		} else {
			last = at
		}
	}
	if last.IsZero() {
		return ""
	}
	if written.Before(last) && newUntil(last) > 0 {
		return last.Format("15:04")
	}
	if left > 0 && row.Auto+1+left < daySummaryMaxAuto && now.Sub(written) >= daySummaryExtraGap && newUntil(now) >= daySummaryExtraDone {
		return daySummaryExtraKey
	}
	return ""
}

// permanent failures wait for a changed configuration or the next fixed hour.
func daySummaryPermanent(code string) bool {
	return code == "auth" || code == "balance" || code == "model"
}

// next is the attempt that would write key now, nil while it has to wait.
func (a *daySummaryAttempt) next(key, config string, now time.Time) *daySummaryAttempt {
	next := &daySummaryAttempt{Key: key, Tries: 1, At: now, Config: config}
	if a == nil || a.Config != config {
		return next
	}
	if key == daySummaryExtraKey {
		next.Key = a.Key // an extra write is no reason to retry early
	}
	if a.Key != next.Key {
		return next
	}
	if daySummaryPermanent(a.Code) || a.Tries >= daySummaryMaxTries || now.Sub(a.At) < daySummaryRetryAfter {
		return nil
	}
	next.Tries = a.Tries + 1
	return next
}

// failure is the code to show, "" while the hub is still retrying by itself.
func (a *daySummaryAttempt) failure(config string) string {
	if a == nil || a.Config != config {
		return ""
	}
	if daySummaryPermanent(a.Code) || a.Tries >= daySummaryMaxTries || a.Key == daySummaryManualKey {
		return a.Code
	}
	return ""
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
	return row, nil
}

func (sp *Super) saveDaySummary(row *daySummaryRow) error {
	if err := sp.checkRouterWritable(); err != nil {
		return err
	}
	raw, err := json.Marshal(row)
	if err != nil {
		return err
	}
	res, err := sp.db.Exec(`INSERT INTO day_summaries(date, final, data) VALUES(?, ?, ?)
		ON CONFLICT(date) DO UPDATE SET final = excluded.final, data = excluded.data WHERE final = 0`,
		row.Date, !row.FinalizedAt.IsZero(), string(raw))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return errDaySummaryFinal
	}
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
	manual := d.manual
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
		job, err := sp.planDaySummary(ctx, now, manual)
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

// planDaySummary picks the write that is due and records the attempt.
func (sp *Super) planDaySummary(ctx context.Context, now time.Time, manual string) (*daySummaryJob, error) {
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
		if !job.row.FinalizedAt.IsZero() || now.Sub(job.row.coveredTo()) < daySummaryManualGap {
			return nil, nil // an automatic write got there first
		}
		job.row.Manual, job.row.ManualAt = job.row.Manual+1, now
		job.row.Attempt = &daySummaryAttempt{Key: daySummaryManualKey, Tries: 1, At: now, Config: model.configuration}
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
	key := today.due(now, job.row, sp.daySummaryDone(today))
	if key == "" {
		return nil, nil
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
	for _, h := range daySummaryHours {
		if at := today.hour(h); !at.After(now) {
			since = at
		}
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
			row.Summary.Points = daySummaryPick(row.Summary.Points, sp.daySummaryDecisions(day))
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
	row.Summary, row.Attempt = summary, nil
	if job.final {
		row.FinalizedAt = sp.now()
		summary.Points = daySummaryPick(summary.Points, sp.daySummaryDecisions(job.day))
	}
	return sp.saveDaySummary(row)
}
