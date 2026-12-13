package collie

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

const (
	dreamSkillCard      = "dream-skill"
	dreamSkillPersonal  = "做成个人 skill"
	dreamSkillProject   = "放到项目仓库"
	dreamSkillSkip      = "先不用"
	dreamSkillLanded    = "landed"
	dreamLandedPrefix   = "已落地 skill："
	dreamSkillStartHour = 9
	dreamSkillEndHour   = 18
)

const dreamSkillSchema = `
CREATE TABLE IF NOT EXISTS dream_skill_candidates (
    key TEXT PRIMARY KEY, title TEXT NOT NULL, journal TEXT NOT NULL,
    card TEXT NOT NULL DEFAULT '', card_day TEXT NOT NULL DEFAULT '',
    outcome TEXT NOT NULL DEFAULT '', closed_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS dream_skill_card ON dream_skill_candidates(card);
CREATE INDEX IF NOT EXISTS dream_skill_card_day ON dream_skill_candidates(card_day);
`

// The journal emits short titles separated by 、. Keep their display text and
// compare keys without case, spacing, or Markdown differences.
func dreamSkillItems(raw string) []string {
	var items []string
	for _, item := range strings.Split(raw, "、") {
		item = strings.Trim(strings.TrimSpace(item), " `*。.")
		if item != "" {
			items = append(items, item)
		}
	}
	return items
}

func dreamSkillKey(title string) string {
	return strings.ToLower(strings.Join(strings.Fields(title), ""))
}

func (sp *Super) ingestDreamSkillsLocked(journal, candidates, fixes, landed string, now time.Time) error {
	if candidates == "" && fixes == "" && landed == "" {
		return nil
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, title := range dreamSkillItems(candidates) {
		if _, err := tx.Exec(`INSERT INTO dream_skill_candidates(key,title,journal) VALUES(?,?,?)
			ON CONFLICT(key) DO NOTHING`, dreamSkillKey(title), title, journal); err != nil {
			return err
		}
	}
	// A title listed as an existing skill to fix also confirms it exists.
	for _, fix := range dreamSkillItems(fixes) {
		title, _, _ := strings.Cut(fix, "（")
		title, _, _ = strings.Cut(title, "(")
		landed += "、" + title
	}
	for _, title := range dreamSkillItems(landed) {
		if _, err := tx.Exec(`UPDATE dream_skill_candidates SET outcome=?,closed_at=?
			WHERE key=? AND outcome=''`, dreamSkillLanded, now.UnixMilli(), dreamSkillKey(title)); err != nil {
			return err
		}
	}
	var updated *Entry
	if len(dreamSkillItems(landed)) > 0 {
		updated, err = refreshOpenDreamSkillCard(tx)
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if updated != nil {
		if e, idx := sp.entryLocked(updated.ID); idx >= 0 {
			*e = *updated
		}
		if sp.heldLocked(updated.ID) {
			sp.cacheHeldEntryLocked(updated.ID, updated)
		}
	}
	return nil
}

// A partially landed batch keeps its current card and only offers the
// remaining titles. A fully landed batch keeps the historical card text.
func refreshOpenDreamSkillCard(tx *sql.Tx) (*Entry, error) {
	var raw string
	err := tx.QueryRow(`SELECT data FROM entries WHERE id=(
		SELECT card FROM dream_skill_candidates WHERE card<>'' AND outcome='' LIMIT 1
	)`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var e Entry
	if err := json.Unmarshal([]byte(raw), &e); err != nil {
		return nil, err
	}
	titles, err := openDreamSkillTitles(tx, e.ID)
	if err != nil {
		return nil, err
	}
	text := dreamSkillCardText(titles)
	if text == e.Text {
		return nil, nil
	}
	e.Text = text
	return &e, writeEntry(tx, &e)
}

type dreamSkillQuery interface {
	Query(string, ...any) (*sql.Rows, error)
}

func openDreamSkillTitles(db dreamSkillQuery, card string) ([]string, error) {
	return openDreamSkillTitlesByQuery(db, `SELECT title FROM dream_skill_candidates WHERE card=? AND outcome='' ORDER BY rowid`, card)
}

func openDreamSkillTitlesByQuery(db dreamSkillQuery, query string, args ...any) ([]string, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var titles []string
	for rows.Next() {
		var title string
		if err := rows.Scan(&title); err != nil {
			return nil, err
		}
		titles = append(titles, title)
	}
	return titles, rows.Err()
}

func (sp *Super) checkDreamSkillCard(now time.Time) {
	if now.Hour() < dreamSkillStartHour || now.Hour() >= dreamSkillEndHour {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.dream != nil || sp.st.Settings.Paused {
		return
	}
	if err := sp.publishDreamSkillCardLocked(now); err != nil {
		log.Printf("publish dream skill card: %v", err)
	}
}

// Save the card and bind its batch before making either visible.
func (sp *Super) publishDreamSkillCardLocked(now time.Time) error {
	day := now.Format("2006-01-02")
	var blocked bool
	err := sp.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM dream_skill_candidates WHERE card_day=?)
		OR EXISTS(SELECT 1 FROM dream_skill_candidates WHERE card<>'' AND outcome='')`, day).Scan(&blocked)
	if err != nil || blocked {
		return err
	}
	titles, err := openDreamSkillTitles(sp.db, "")
	if err != nil || len(titles) == 0 {
		return err
	}
	e := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Tone: dreamSkillCard, At: now,
		Text:    dreamSkillCardText(titles),
		Options: []string{dreamSkillPersonal, dreamSkillProject, dreamSkillSkip}}
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeStateSeq(tx, sp.st.Seq); err != nil {
		return err
	}
	if err := writeEntry(tx, e); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE dream_skill_candidates SET card=?,card_day=? WHERE card='' AND outcome=''`, e.ID, day); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	sp.appendEntryLocked(e)
	return nil
}

func dreamSkillCardText(titles []string) string {
	return "整理记忆时发现这些流程可以做成技能：\n\n- " + strings.Join(titles, "\n- ") +
		"\n\n放到项目仓库的话，再告诉我仓库名。"
}

// dreamSkillOutcomeLocked reports the card's decision state. Only a missing
// ledger row means the card is gone; any other storage error is returned so
// callers can keep the card pending and retry on the next tick instead of
// turning a transient read failure into a permanent eviction.
func (sp *Super) dreamSkillOutcomeLocked(id string) (string, *Answer, error) {
	var outcome string
	var closedAt int64
	err := sp.db.QueryRow(`SELECT outcome,closed_at FROM dream_skill_candidates WHERE card=?
		ORDER BY CASE outcome WHEN '' THEN 0 WHEN 'landed' THEN 2 ELSE 1 END, closed_at DESC LIMIT 1`, id).Scan(&outcome, &closedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return decisionGone, nil, nil
	}
	if err != nil {
		log.Printf("read dream skill card outcome: %v", err)
		return "", nil, err
	}
	switch outcome {
	case "":
		return decisionOpen, nil, nil
	case dreamSkillLanded:
		return decisionDone, &Answer{Choice: "已落地", By: byCollie, At: time.UnixMilli(closedAt)}, nil
	default:
		return decisionDone, &Answer{Choice: outcome, By: byYou, At: time.UnixMilli(closedAt)}, nil
	}
}

type dreamSkillChoice struct {
	card, choice string
	titles       []string
	at           time.Time
}

func (sp *Super) dreamSkillChoiceLocked(card, choice string, now time.Time) (*dreamSkillChoice, error) {
	titles, err := openDreamSkillTitles(sp.db, card)
	if err != nil {
		return nil, err
	}
	if len(titles) == 0 {
		return nil, &optionSettledError{decision: sp.decisionLocked(card)}
	}
	return &dreamSkillChoice{card: card, choice: choice, titles: titles, at: now}, nil
}

func (c *dreamSkillChoice) writeTx(tx *sql.Tx) error {
	if c == nil {
		return nil
	}
	result, err := tx.Exec(`UPDATE dream_skill_candidates SET outcome=?,closed_at=? WHERE card=? AND outcome=''`, c.choice, c.at.UnixMilli(), c.card)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count != int64(len(c.titles)) {
		return fmt.Errorf("dream skill card %s changed before the choice was saved", c.card)
	}
	return nil
}

func (sp *Super) openDreamSkillTitlesForInput() ([]string, error) {
	return openDreamSkillTitlesByQuery(sp.db, `SELECT title FROM dream_skill_candidates WHERE outcome='' ORDER BY rowid`)
}
