package duomu

import (
	"database/sql"
	"log"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	agyStepTypeErrorMessage  = 17
	agyStepErrorPollInterval = 5 * time.Second
	agyStepErrorReadBackoff  = time.Minute
	agyStepErrorReadLimit    = 40
)

type agyExternalError struct {
	step int
	text string
	at   time.Time
}

// readAgyStepErrors reads ERROR_MESSAGE steps omitted from the JSONL transcript.
// The payload is protobuf, so ordinary user or assistant text is never searched.
func readAgyStepErrors(dbPath string, from int) ([]agyExternalError, error) {
	conn, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	rows, err := conn.Query(`SELECT idx, step_payload FROM steps WHERE step_type = ? AND idx >= ? ORDER BY idx LIMIT ?`, agyStepTypeErrorMessage, from, agyStepErrorReadLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []agyExternalError
	for rows.Next() {
		var item agyExternalError
		var payload []byte
		if err := rows.Scan(&item.step, &payload); err != nil {
			return nil, err
		}
		item.text, item.at = parseAgyStepError(payload)
		out = append(out, item)
	}
	return out, rows.Err()
}

// parseAgyStepError reads step_payload 24.3.1 (short diagnostic) and 5.1 (time).
// Field 1 value 17 is ERROR_MESSAGE; other step types can contain the same words
// in user input, tool output, or assistant prose and must not become errors.
// Real attempt errors often carry the text only in 24.3.2, so field 1 is
// preferred and a non-empty field 2 is the fallback within the same body.
func parseAgyStepError(payload []byte) (string, time.Time) {
	if pbVarint(payload, 1) != agyStepTypeErrorMessage {
		return "", time.Time{}
	}
	var text string
	for _, details := range pbBytes(payload, 24) {
		for _, body := range pbBytes(details, 3) {
			for _, field := range []int{1, 2} {
				for _, candidate := range pbBytes(body, field) {
					if utf8.Valid(candidate) && strings.TrimSpace(string(candidate)) != "" {
						text = strings.TrimSpace(string(candidate))
						break
					}
				}
				if text != "" {
					break
				}
			}
			if text != "" {
				break
			}
		}
		if text != "" {
			break
		}
	}
	if text == "" {
		return "", time.Time{}
	}
	var at time.Time
	for _, metadata := range pbBytes(payload, 5) {
		for _, stamp := range pbBytes(metadata, 1) {
			sec, nsec := pbVarint(stamp, 1), pbVarint(stamp, 2)
			if sec > 0 {
				at = time.Unix(int64(sec), int64(nsec))
				break
			}
		}
		if !at.IsZero() {
			break
		}
	}
	return text, at
}

// syncAgyStepErrors fills errors that Antigravity wrote only to SQLite. It is
// opt-in for external read-only streams: managed workers already settle from
// their live terminal and must not get a second, potentially conflicting view.
func (t *transcript) syncAgyStepErrors() bool {
	if t.format != "agy" || !t.includeAgyStepErrors || !t.agyHasStep {
		return false
	}
	now := time.Now()
	if now.Before(t.agyErrorNext) {
		return false
	}
	dbPath := agyDB(t.path)
	if !isFile(dbPath) {
		// Old sessions can have a transcript after their DB was cleaned up.
		t.agyErrorNext = now.Add(agyStepErrorReadBackoff)
		return false
	}
	items, err := readAgyStepErrors(dbPath, t.agyDBNextStep)
	if err != nil {
		t.agyErrorNext = now.Add(agyStepErrorReadBackoff)
		log.Printf("duomu: read Antigravity SQLite errors: %v", err)
		return false
	}
	t.agyErrorNext = now.Add(agyStepErrorPollInterval)
	lineAt, lineStep, lineHasStep := t.lineAt, t.agyLineStep, t.agyLineHasStep
	defer func() {
		t.lineAt, t.agyLineStep, t.agyLineHasStep = lineAt, lineStep, lineHasStep
	}()
	changed := false
	for _, item := range items {
		// Advance past unsupported schemas too, so one row cannot repeat forever.
		t.agyDBNextStep = item.step + 1
		if item.text == "" {
			continue
		}
		if _, alreadyRead := t.agyErrorSteps[item.step]; alreadyRead {
			continue
		}
		t.agyLineStep, t.agyLineHasStep = item.step, true
		added := false
		if item.step > t.agyStep {
			t.agyStep = item.step
			t.lineAt = t.offset
			added = t.addAgyError(item.text, item.at)
		} else {
			added = t.insertAgyExternalError(item)
		}
		if !added {
			continue
		}
		if t.agyErrorSteps == nil {
			t.agyErrorSteps = map[int]struct{}{}
		}
		t.agyErrorSteps[item.step] = struct{}{}
		changed = true
	}
	t.trimTail()
	return changed
}

// insertAgyExternalError overlays an error whose later JSONL steps were already
// parsed. It changes the view only; pending tools and timing belong to those
// later steps and cannot be settled retroactively.
func (t *transcript) insertAgyExternalError(item agyExternalError) bool {
	at := len(t.msgs)
	firstRetained := -1
	for i, m := range t.msgs {
		if !m.agyHasStep {
			continue
		}
		if firstRetained < 0 {
			firstRetained = m.agyStep
		}
		if m.agyStep > item.step {
			at = i
			break
		}
	}
	if t.dropped > 0 && firstRetained >= 0 && item.step < firstRetained {
		return false // older DB history is outside this bounded transcript window
	}
	m := &Message{Kind: "assistant", Text: "⚠ " + item.text, Error: true, TurnDone: quotaReachedRe.MatchString(item.text)}
	t.lineAt = t.offset
	if at < len(t.msgs) {
		t.lineAt = t.msgs[at].at
	}
	t.add(m)
	if at < len(t.msgs)-1 {
		copy(t.msgs[at+1:], t.msgs[at:len(t.msgs)-1])
		t.msgs[at] = m
		m.wbHidden = t.msgs[at+1].wbHidden
	}
	return true
}
