package duomu

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

// Antigravity activity summaries can quote error text from the commands they
// ran or the work they inspected. The summary itself is not a stop diagnostic.
var agyActivityStart = regexp.MustCompile(`^[●○] (?:Ran|Explored|Edited|Called|Thought)\b`)

// agentStopLine scans a worker's terminal output after the last carry-on mark
// for an explicit CLI stop diagnostic, skipping indented tool output and
// non-fatal CLI warnings.
func agentStopLine(screen, summary string) string {
	if _, msg, _, _ := sendError(screen); msg != "" {
		return msg
	}
	lines := strings.Split(screen, "\n")
	start := 0
	for i, l := range lines {
		if strings.Contains(l, workerResumeMark) {
			start = i + 1 // what is above was handled when Collie said to carry on
		}
	}
	type candidate struct {
		idx          int
		msg          string
		explicitHTTP bool
	}
	var cands []candidate
	inTool, sawToolBody, afterBlank, nonEmpty := false, false, false, 0
	for i := start; i < len(lines); i++ {
		raw := strings.TrimRight(lines[i], " \t\r")
		line := strings.TrimSpace(raw)
		if line == "" {
			afterBlank = true
			continue
		}
		nonEmpty++
		topLevel := raw == line
		if topLevel {
			afterBlank = false
			if routerToolStart.MatchString(line) || agyActivityStart.MatchString(line) {
				inTool, sawToolBody = true, false
				cands = nil
				continue
			}
			inTool, sawToolBody = false, false
			if routerWarnRe.MatchString(line) && !isExplicitStopLine(line) {
				for i+1 < len(lines) {
					next := strings.TrimSpace(lines[i+1])
					if next == "" || !isWarnContinuation(next) || isExplicitStopLine(next) {
						break
					}
					i++
					nonEmpty++
				}
				continue
			}
		} else {
			if inTool && afterBlank && sawToolBody && isClaudeIndentedStop(raw, line) {
				inTool, sawToolBody = false, false
			}
			afterBlank = false
			if inTool || !isClaudeIndentedStop(raw, line) {
				inTool, sawToolBody = true, true
				continue
			}
		}
		if topLevel {
			if joined, consumed := joinWorkerJSONStop(line, lines[i+1:]); consumed > 0 {
				raw, line = joined, joined
				i += consumed
				nonEmpty += consumed
			}
		}
		if !isWorkerStopLine(raw, line) {
			if topLevel && isAssistantOutputLine(line) {
				cands = nil // newer assistant output supersedes an earlier stop
			}
			continue
		}
		head := strings.Trim(line, "⎿⏺●•✗✘⚠■│∷ ")
		if head == "" {
			continue
		}
		headKind := classifyStop(head)
		full := head
		if headKind.retryable() && canJoinDiagContinuation(raw, line) {
			parentCode, _ := extractExplicitHTTPStatus(head)
			bareCode := head == "401" || head == "403" || head == "429"
			for i+1 < len(lines) {
				if headKind == stopQuota {
					cand, consumed, ok := matchQuotaContinuation(lines, i+1, full, headKind, parentCode, bareCode)
					if !ok {
						break
					}
					full, bareCode = cand, false
					i += consumed
					nonEmpty += consumed
					continue
				}
				detail, indent, ok := diagContinuationLine(lines[i+1], headKind, parentCode)
				if !ok || indent >= 4 {
					break
				}
				cand := joinDiag(full, detail, bareCode)
				if classifyStop(cand) != headKind {
					break
				}
				full, bareCode = cand, false
				i++
				nonEmpty++
			}
		}
		trimmed := strings.Trim(full, "⎿⏺●•✗✘⚠■│∷ ")
		if trimmed == "" {
			continue
		}
		inSummary := strings.Contains(summary, trimmed)
		if !inSummary && isAssistantOutputLine(line) && !isExplicitStopLine(line) {
			// Only ordinary assistant prose needs normalization: the TUI strips
			// inline Markdown and soft-wraps prose while the JSONL summary keeps
			// the raw marks. An explicit diagnostic (any glyph plus an "API
			// Error:"/marker prefix) keeps the raw baseline match however it is
			// rendered, so a real 429 quoted with Markdown is not dismissed.
			inSummary = strings.Contains(normalizeStopProse(summary), normalizeStopProse(trimmed))
		}
		if inSummary {
			if topLevel && isAssistantOutputLine(line) {
				cands = nil
			}
			continue
		}
		_, hasHTTP := extractExplicitHTTPStatus(trimmed)
		cands = append(cands, candidate{idx: nonEmpty, msg: trimmed, explicitHTTP: hasHTTP})
	}
	cutoff := nonEmpty - 12
	for _, c := range cands {
		// Explicit HTTP diagnostics can sit above a long CLI footer; the tail
		// window only trims ambiguous prose candidates.
		if c.explicitHTTP || c.idx > cutoff {
			return c.msg
		}
	}
	return ""
}

func isClaudeIndentedStop(raw, line string) bool {
	return strings.HasPrefix(line, "⎿") && (raw == "  "+line || raw == " "+line)
}

func isAssistantOutputLine(line string) bool {
	return strings.HasPrefix(line, "⏺") || strings.HasPrefix(line, "●") || strings.HasPrefix(line, "•")
}

// normalizeStopProse strips inline Markdown marks and folds whitespace so a
// TUI-rendered line (which drops backticks and soft-wraps at the column width)
// can be aligned with the raw JSONL summary that kept the original marks.
func normalizeStopProse(s string) string {
	for _, mark := range []string{"`", "*", "_"} {
		s = strings.ReplaceAll(s, mark, "")
	}
	return strings.Join(strings.Fields(s), " ")
}

const (
	explicitStopMarkerCutset = "■∷⚠⎿✗✘"
	jsonStopPrefix           = `{"error":`
)

// Reassemble a soft-wrapped CLI error envelope before looking for its error type.
func joinWorkerJSONStop(line string, rest []string) (string, int) {
	const markers = "■∷⚠"
	head := strings.TrimLeft(line, markers)
	body := strings.TrimSpace(head)
	if head == line || !strings.HasPrefix(body, jsonStopPrefix) || json.Valid([]byte(body)) {
		return line, 0
	}
	for i, next := range rest {
		part := strings.TrimSpace(next)
		if part == "" || hasExplicitStopMarker(part) || isAssistantOutputLine(part) || isPromptLine(part) {
			break
		}
		body += part
		if strings.HasSuffix(part, "}") && json.Valid([]byte(body)) {
			return line[:len(line)-len(head)] + " " + body, i + 1
		}
	}
	return line, 0
}

func hasExplicitStopMarker(line string) bool {
	for _, marker := range explicitStopMarkerCutset {
		if strings.HasPrefix(line, string(marker)) {
			return true
		}
	}
	return false
}

func canJoinDiagContinuation(raw, line string) bool {
	if raw != line {
		return isClaudeIndentedStop(raw, line)
	}
	body := strings.TrimSpace(strings.TrimLeft(line, explicitStopMarkerCutset+"●⏺"))
	if strings.HasPrefix(strings.ToLower(body), "api error:") {
		return true
	}
	return hasExplicitStopMarker(line)
}

func joinDiag(full, detail string, bareCode bool) string {
	if bareCode {
		return full + " · " + detail
	}
	return full + " " + detail
}

func diagContinuationLine(nextRaw string, headKind agentStop, parentCode int) (string, int, bool) {
	next := strings.TrimRight(nextRaw, " \t\r")
	detail := strings.TrimSpace(next)
	indent := len(next) - len(strings.TrimLeft(next, " "))
	if detail == "" || indent < 2 || indent != len(next)-len(detail) || isWarnContinuation(detail) || routerToolStart.MatchString(detail) {
		return "", 0, false
	}
	for _, p := range []string{"■", "∷", "⚠", "⎿", "⏺", "●", "•", "✗", "✘", "✻", "✶", "─", "╭", "╮", "╯", "❯", "›", ">", "? ", "← "} {
		if strings.HasPrefix(detail, p) {
			return "", 0, false
		}
	}
	lower := strings.ToLower(detail)
	if strings.HasPrefix(lower, "api error:") || strings.HasPrefix(lower, "error:") || strings.HasPrefix(lower, "send message error") {
		return "", 0, false
	}
	code, hasHTTP := extractExplicitHTTPStatus(detail)
	if hasHTTP && (headKind == stopQuota || (parentCode != 0 && code != parentCode)) {
		return "", 0, false
	}
	return detail, indent, true
}

func hasExplicitResetClause(s string) bool {
	if resetUnixRe.MatchString(s) || resetRelativeDuration(s) > 0 {
		return true
	}
	m := resetAtRe.FindStringSubmatch(s)
	return m != nil && resetClockRe.MatchString(m[1])
}

func validResetAfterPrefix(prefix, rest string) bool {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(prefix)), "try again in") {
		return resetDurSuffixRe.MatchString(rest)
	}
	if !resetAtValueFullRe.MatchString(rest) {
		return false
	}
	_, ok := parseResetAt("resets "+rest, time.Time{}, time.Unix(0, 0).UTC(), 0)
	return ok
}

func isAnchoredResetClause(s string) bool {
	if resetUnixRe.MatchString(s) || resetParenInRe.MatchString(s) {
		return true
	}
	if m := resetClauseSplitRe.FindStringSubmatch(s); m != nil {
		prefix := m[1]
		if prefix == "" {
			prefix = m[2]
		}
		return validResetAfterPrefix(prefix, m[3])
	}
	return false
}

func canOpenQuotaContinuation(full, acc string) bool {
	if !hasExplicitResetClause(full) && resetPrefixOnlyRe.MatchString(acc) {
		return true
	}
	if resetRelativeDuration(full) != 0 || !resetOpenParenTailRe.MatchString(acc) {
		return false
	}
	before := strings.TrimSpace(resetOpenParenTailRe.ReplaceAllString(acc, ""))
	return before == "" || completesQuotaReset(full, before)
}

func matchQuotaContinuation(lines []string, start int, full string, headKind agentStop, parentCode int, bareCode bool) (string, int, bool) {
	d1, _, ok := diagContinuationLine(lines[start], headKind, parentCode)
	if !ok {
		return "", 0, false
	}
	if completesQuotaReset(full, d1) {
		if cand := joinDiag(full, d1, bareCode); classifyStop(cand) == headKind {
			return cand, 1, true
		}
		return "", 0, false
	}
	if !canOpenQuotaContinuation(full, d1) {
		return "", 0, false
	}
	acc := d1
	for consumed := 2; consumed <= 3 && start+consumed-1 < len(lines); consumed++ {
		next, _, ok := diagContinuationLine(lines[start+consumed-1], headKind, parentCode)
		if !ok {
			return "", 0, false
		}
		acc += " " + next
		if completesQuotaReset(full, acc) {
			if cand := joinDiag(full, acc, bareCode); classifyStop(cand) == headKind {
				return cand, consumed, true
			}
			return "", 0, false
		}
		if !canOpenQuotaContinuation(full, acc) {
			return "", 0, false
		}
	}
	return "", 0, false
}

func completesQuotaReset(full, detail string) bool {
	if !hasExplicitResetClause(full) {
		if isAnchoredResetClause(detail) {
			return true
		}
		if m := resetTailPrefixRe.FindStringSubmatch(full); m != nil {
			return validResetAfterPrefix(m[1], detail)
		}
		return false
	}
	if !resetZoneRe.MatchString(full) && resetZoneSuffixRe.MatchString(detail) {
		return true
	}
	if resetRelativeDuration(full) == 0 && (resetParenInRe.MatchString(detail) || (resetOpenParenTailRe.MatchString(full) && resetCloseParenRe.MatchString(detail))) {
		return true
	}
	return resetRelativeDuration(full) > 0 && resetDurSuffixRe.MatchString(detail) && resetRelativeDuration(full+" "+detail) > resetRelativeDuration(full)
}

// isWorkerStopLine reports whether a terminal tail line is a provider stop
// diagnostic. Indented lines are rejected unless they are standalone Claude
// "  ⎿" error lines, and explicit CLI error markers (■, ∷, non-warning ⚠)
// only apply on unindented top-level lines.
func isWorkerStopLine(raw, line string) bool {
	if raw != line && !isClaudeIndentedStop(raw, line) {
		return false
	}
	if strings.HasPrefix(line, "⚠") && routerWarnRe.MatchString(line) && !isExplicitStopLine(line) {
		return false
	}
	if quotaReachedRe.MatchString(line) {
		if isAssistantOutputLine(line) {
			return false
		}
		if !workerHardQuotaContextRe.MatchString(line) && !hasExplicitStopMarker(line) {
			return false
		}
	}
	// Assistant bullets only carry a real stop when the CLI rendered an
	// explicit diagnostic; status codes mentioned inside ordinary prose are
	// the work talking about failures, not the agent stopping on one.
	if isAssistantOutputLine(line) && !isExplicitStopLine(line) {
		return false
	}
	if workerStopRe.MatchString(line) {
		return true
	}
	if raw != line {
		return false
	}
	for _, p := range []string{"■", "∷", "⚠"} {
		if strings.HasPrefix(line, p) {
			body := strings.TrimSpace(strings.TrimLeft(line, "■∷⚠ "))
			_, hasHTTP := extractExplicitHTTPStatus(body)
			value, envelope := strings.CutPrefix(body, jsonStopPrefix)
			jsonError := envelope && strings.HasPrefix(strings.TrimSpace(value), "{") && json.Valid([]byte(body))
			return hasHTTP || jsonError ||
				isRegionRestrictedError(body) || routerPermanentErrRe.MatchString(body)
		}
	}
	return false
}
