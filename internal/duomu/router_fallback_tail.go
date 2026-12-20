package duomu

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	coldTailEntries    = 8
	coldTailEntryRunes = 500
	coldTailEntryLines = 8
	coldTailBytes      = 4 * 1024
	coldTailIntro      = "\n\nPrevious conversation excerpt (for context):\n"
	coldTailQuote      = "> "
)

type coldSwitchTailRef struct {
	Gen          uint64    `json:"gen"`
	CutoffEntryN int64     `json:"cutoff_entry_n"`
	CreatedAt    time.Time `json:"created_at"`
}

type coldDeliveryTail struct {
	gen  uint64
	text string
}

func (sp *Super) newColdSwitchTailLocked(gen uint64, now time.Time) *coldSwitchTailRef {
	return &coldSwitchTailRef{Gen: gen, CutoffEntryN: int64(sp.st.Seq), CreatedAt: now}
}

func publicColdTailTrigger(t *Trigger) bool {
	return t != nil && t.Thread == mainThread && t.Source == "chat" && !privateRouterEvent(t) &&
		t.LarkRequest == nil && t.DraftRequest == nil && coldTailOriginEntry(t) != ""
}

func coldTailOriginEntry(t *Trigger) string {
	if t.Receipt != nil && t.Receipt.EntryID != "" {
		return t.Receipt.EntryID
	}
	if t.Entry != "" {
		return t.Entry
	}
	return t.Ref
}

// Keep the exact reply origin. A displayed quote may have been inherited
// from a worker's task or from a topic and cannot establish provenance.
func (sp *Super) markColdSwitchReplyOriginLocked(e *Entry, ref, pane string) {
	turn := sp.routerTurn
	if e.Thread != mainThread || e.InboxReminder != nil || turn == nil || turn.RedactError ||
		pane == "" || pane != turn.Pane || sp.privateAskPane == pane {
		return
	}
	ref = strings.TrimPrefix(strings.TrimSpace(ref), "#")
	if !slices.Contains(turn.Triggers, ref) {
		return
	}
	t := sp.st.trigger(ref)
	if publicColdTailTrigger(t) {
		if source, _ := sp.entryLocked(coldTailOriginEntry(t)); source != nil && source.Role == "user" &&
			source.Thread == mainThread && source.TriggerID == t.ID && !source.Removed {
			e.TailSourceTrigger = t.ID
		}
	}
}

func (sp *Super) coldSwitchTranscriptTailLocked(ref *coldSwitchTailRef, list []*Trigger) (string, error) {
	replaying := make(map[string]bool, len(list))
	for _, t := range list {
		replaying[t.ID] = true
	}
	if sp.routerTurn != nil {
		for _, id := range sp.routerTurn.Triggers {
			replaying[id] = true
		}
		for _, id := range sp.routerTurn.Rejected {
			replaying[id] = true
		}
	}
	rows, err := sp.db.Query(`SELECT e.data, t.data FROM entries AS e
		JOIN triggers AS t ON t.id = CASE json_extract(e.data, '$.role')
			WHEN 'user' THEN json_extract(e.data, '$.trigger_id')
			WHEN 'collie' THEN json_extract(e.data, '$.tail_source_trigger') END
		JOIN entries AS origin ON origin.id = coalesce(nullif(json_extract(t.data, '$.delivery_receipt.entry_id'), ''),
			nullif(json_extract(t.data, '$.entry'), ''), json_extract(t.data, '$.ref'))
		WHERE e.thread = ? AND e.n <= ? AND t.thread = ? AND t.source = 'chat'
			AND origin.thread = e.thread AND origin.n <= e.n
			AND json_extract(origin.data, '$.role') = 'user' AND json_extract(origin.data, '$.trigger_id') = t.id
			AND coalesce(json_extract(origin.data, '$.removed'), 0) = 0
		ORDER BY e.n DESC LIMIT ?`, mainThread, ref.CutoffEntryN, mainThread, superSnapshotEntries)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var lines []string
	used := len(coldTailIntro)
	for rows.Next() && len(lines) < coldTailEntries {
		var entryData, triggerData []byte
		if err := rows.Scan(&entryData, &triggerData); err != nil {
			return "", err
		}
		var e Entry
		var t Trigger
		if err := json.Unmarshal(entryData, &e); err != nil {
			return "", err
		}
		if err := json.Unmarshal(triggerData, &t); err != nil {
			return "", err
		}
		if e.Removed || e.Thread != mainThread || e.InboxReminder != nil ||
			!publicColdTailTrigger(&t) || replaying[t.ID] || (e.Role == "user" && coldTailOriginEntry(&t) != e.ID) {
			continue
		}
		text := coldTailEntryText(e.Text)
		if text == "" {
			continue
		}
		speaker := "Duomu"
		if e.Role == "user" {
			speaker = "Human"
		}
		line := fmt.Sprintf("%s: %s", speaker, text)
		quoteBytes := len(coldTailQuote) * (1 + strings.Count(line, "\n"))
		budget := coldTailBytes - used - quoteBytes
		if budget <= len(speaker)+2 {
			break
		}
		if len(line) > budget {
			for !utf8.RuneStart(line[budget]) {
				budget--
			}
			line = line[:budget]
		}
		lines = append(lines, line)
		used += len(line) + quoteBytes + 1
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	slices.Reverse(lines)
	return strings.Join(lines, "\n"), nil
}

var coldTailApproval = regexp.MustCompile(`(?i)(\bapproval[ _-]*(?:token|code|key|id)|审批[ _-]*(?:令牌|口令|密钥|码))\s*(?:[:=：]\s*|\s+)(?:"[^"]*"|'[^']*'|[^\s,;，；]+)`)

func coldTailEntryText(text string) string {
	text = larkPromptData(text)
	text = feedbackCookie.ReplaceAllString(text, "[redacted cookie]")
	text = feedbackAuthorization.ReplaceAllString(text, "$1[redacted]")
	text = feedbackQuery.ReplaceAllString(text, "$1")
	text = feedbackUserinfo.ReplaceAllString(text, "$1[redacted]@")
	text = feedbackBearer.ReplaceAllString(text, "Bearer [redacted]")
	text = feedbackSecret.ReplaceAllString(text, "$1$2[redacted]")
	text = secretPrefixRe.ReplaceAllString(text, "[redacted]")
	text = coldTailApproval.ReplaceAllString(text, "$1 [redacted]")
	lines := strings.SplitN(strings.TrimSpace(text), "\n", coldTailEntryLines+1)
	return clipRunesPreserveLines(strings.Join(lines[:min(len(lines), coldTailEntryLines)], "\n"), coldTailEntryRunes)
}

func (sp *Super) coldRouterHandoffTextLocked(turn *routerTurn) (string, error) {
	rows, err := sp.db.Query(`SELECT DISTINCT json_extract(data, '$.tail_source_trigger')
		FROM entries WHERE thread = ? AND at >= ? AND json_extract(data, '$.tail_source_trigger') IS NOT NULL
		AND coalesce(json_extract(data, '$.removed'), 0) = 0`, mainThread, turn.StartedAt.Unix())
	if err != nil {
		return "", err
	}
	defer rows.Close()
	replied := make(map[string]bool, len(turn.Triggers))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", err
		}
		if slices.Contains(turn.Triggers, id) {
			replied[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	for _, e := range sp.st.Entries {
		if e.Thread == mainThread && e.Role == routerName && !e.Removed && !e.At.Before(turn.StartedAt) &&
			slices.Contains(turn.Triggers, e.TailSourceTrigger) {
			replied[e.TailSourceTrigger] = true
		}
	}
	var unhandled strings.Builder
	var answered []string
	for _, id := range turn.Triggers {
		t, err := sp.deliveryTriggerLocked(id)
		if err != nil {
			return "", err
		}
		if t == nil || t.Thread != mainThread || t.Source == wbAskSource || privateRouterEvent(t) ||
			t.LarkRequest != nil || t.DraftRequest != nil {
			continue
		}
		switch t.Source {
		case "chat", "worker", "timer", "system":
		default:
			continue
		}
		if replied[id] {
			answered = append(answered, "#"+id)
			continue
		}
		fmt.Fprintf(&unhandled, "- #%s", id)
		text := ""
		if t.Source == "chat" {
			if e, _ := sp.entryLocked(coldTailOriginEntry(t)); e != nil && e.Thread == mainThread && e.Role == "user" && !e.Removed {
				text = e.Text
			}
		}
		if text := clip(firstLine(coldTailEntryText(text)), 90); text != "" {
			fmt.Fprintf(&unhandled, " · %s", text)
		}
		unhandled.WriteByte('\n')
	}
	var b strings.Builder
	b.WriteString("The previous Router left the turn unsettled. Check task progress before taking any action or replying again.\n")
	if len(answered) > 0 {
		fmt.Fprintf(&b, "Already replied to: %s.\n", strings.Join(answered, ", "))
	}
	if unhandled.Len() > 0 {
		b.WriteString("Awaiting a reply or completion:\n")
		b.WriteString(unhandled.String())
	}
	return b.String(), nil
}

func (sp *Super) consumeColdTailLocked(progress *routerProgress, attempt deliveryAttempt, evidence deliveryReceipt) *routerProgress {
	current := sp.routerFallback
	tail, intent := current.PendingTail, current.Intent
	if tail == nil || intent == nil || intent.State != coldSwitchAwaitingReceipt || tail.Gen != intent.Gen ||
		!attempt.SessionStart || attempt.TailGen == 0 || attempt.TailGen != tail.Gen ||
		evidence.Confirmed == nil || evidence.PaneID == "" || evidence.PaneID != attempt.Pane || attempt.Pane != intent.NewPane {
		return progress
	}
	current.PendingTail, current.Intent = nil, nil
	if progress == nil {
		progress = &routerProgress{turn: sp.routerTurn}
	}
	progress.fallback, progress.fresh = &current, false
	return progress
}

func (sp *Super) routerAttemptProgressCurrentLocked(attempt deliveryAttempt) bool {
	current := sp.routerFallback
	if attempt.TailGen != 0 && attempt.TailGen != current.SwitchGen {
		return false
	}
	intent := current.Intent
	return intent == nil || intent.State == coldSwitchAwaitingReceipt && attempt.Pane == intent.NewPane
}
