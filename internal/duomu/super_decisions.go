package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// choicesText lists a dialog's choices for the router, numbered as `collie
// answer` takes them.
func choicesText(a *Approval) string {
	if a == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nChoices:")
	for i, c := range a.Choices {
		fmt.Fprintf(&b, "\n  %d. %s", i+1, c.Label)
	}
	return b.String()
}

// trustOwnDir handles the router's startup trust and CLI update dialogs. With
// automatic approval off, the legacy bypass can still trust the router's own
// directory; paused delivery disables every automatic submission.
func (sp *Super) trustOwnDir(ctx context.Context, pane string) {
	if sp.routerCwd(machineOf(pane)) == "" {
		return
	}
	rr, err := sp.s.herdr.Read(ctx, pane, "detection", "text", 0)
	if err != nil {
		return
	}
	if a, ok := visibleApproval(rr.Text); ok {
		if sp.autoApproveTrust(ctx, pane, nil, a) {
			return
		}
		sp.mu.Lock()
		legacyTrust := !sp.st.Settings.AutoApproveCommand && !sp.st.Settings.Paused
		sp.mu.Unlock()
		if legacyTrust && sp.answerTrust(ctx, pane, sp.routerCwd(machineOf(pane)), a) {
			return
		}
		if choice, ok := matchAutoSkipCLIUpdate(a); ok {
			sp.tryAutoDialog(ctx, pane, routerName, nil, a, autoDialogMatch{
				Action: autoDialogSkipUpdate,
				Choice: choice,
			})
		}
	}
}

func isTrustChoice(label string) bool {
	return strings.EqualFold(label, "Yes, I trust this folder") ||
		strings.EqualFold(label, "Yes, I trust this folder and its repository") ||
		strings.EqualFold(label, "Trust and continue") ||
		strings.EqualFold(label, "Yes, continue")
}

func (sp *Super) noteAnsweredLocked(w *Worker, quiet bool) {
	if sp.lastAnswer == nil {
		sp.lastAnswer = map[string]time.Time{}
	}
	if w != nil {
		w.dialogReadFailures = 0
		if w.PaneID != "" {
			sp.lastAnswer[w.PaneID] = time.Now()
			sp.clearMutedAskLocked(w.PaneID)
		}
		if w.Status == "blocked" {
			w.Status = "idle"
			if quiet {
				w.busyPhase = busyPhaseQuietResume
			} else {
				w.BusySince = time.Time{}
				w.busyPhase = busyPhaseHumanPaused
			}
		}
	}
}

// answerTrust submits the current folder's trust menu for the original
// bypass-permissions flow. Automatic approval uses isTrustDialog directly so
// Codex prompts that name a repository root are covered too.
func (sp *Super) answerTrust(ctx context.Context, pane, dir string, a Approval) bool {
	cands := trustDialogDirs(a)
	if !filepath.IsAbs(dir) || len(cands) == 0 {
		return false
	}
	sig := askSig(a)
	sp.mu.Lock()
	attempted := sp.lastTrust[pane] == sig
	sp.mu.Unlock()
	if attempted {
		return false
	}
	matched, ok := sp.s.matchTrustDialogDir(ctx, machineOf(pane), dir, cands)
	if !ok {
		return false
	}
	return sp.submitTrustGuarded(ctx, pane, a, matched, nil)
}

func (sp *Super) submitTrustGuarded(ctx context.Context, pane string, a Approval, trustedDir string, beforeSend func() error) bool {
	sig := askSig(a)
	sp.mu.Lock()
	attempted := sp.lastTrust[pane] == sig
	sp.mu.Unlock()
	if attempted {
		return false
	}
	for _, c := range a.Choices {
		if !isTrustChoice(c.Label) {
			continue
		}
		_, err := sp.answerPane(ctx, pane, byCollie, dialogSelection{
			Sig: sig, Choice: oneLine(c.Label), NoUnfold: true, beforeSend: beforeSend,
		})
		if err != nil {
			if errors.Is(err, errNotAsking) {
				return true
			}
			if !errors.Is(err, errAutoApproveStopped) {
				// The outcome is unknown (keys may already have been written),
				// so pin this signature to stop the next tick from resending.
				// Non-worker panes also advance the redraw gate; worker dialog
				// timing stays owned by the worker state machine.
				sp.mu.Lock()
				if sp.lastTrust == nil {
					sp.lastTrust = map[string]string{}
				}
				sp.lastTrust[pane] = sig
				if sp.workerByPaneLocked(pane) == "" {
					if sp.lastAnswer == nil {
						sp.lastAnswer = map[string]time.Time{}
					}
					sp.lastAnswer[pane] = sp.now()
				}
				sp.mu.Unlock()
			}
			log.Printf("trust directory in pane %s: %v", pane, err)
			return false
		}
		sp.mu.Lock()
		if sp.lastTrust == nil {
			sp.lastTrust = map[string]string{}
		}
		sp.lastTrust[pane] = sig
		worker := sp.workerByPaneLocked(pane)
		sp.mu.Unlock()
		if trustedDir == "" {
			trustedDir = trustDialogDir(a)
		}
		if worker == "" {
			worker = pane
		}
		_, machine := split(pane)
		text := fmt.Sprintf("自动信任工作目录并继续执行（%s）：%s", worker, oneLine(c.Label))
		if err := sp.recordActivityLog(ActivityLogInput{
			Category: "saved", Kind: "auto_trust", Severity: "ok", Machine: orStr(machine, "hub"),
			Session: worker, Summary: text, Surfaced: "仅留痕（未唤醒 Duomu）",
			RefID: "trust:" + pane + ":" + sig,
			Detail: map[string]string{
				"source": "目录自动信任", "action": "已选择「" + oneLine(c.Label) + "」",
				"basis": "确认终端提交成功后记录", "raw": trustedDir, "directory": trustedDir,
			},
		}); err != nil {
			log.Printf("record directory trust: %v", err)
		}
		log.Printf("pane %s: trusted folder %s", pane, trustedDir)
		return true
	}
	return false
}

func isTrustDialog(a Approval) bool {
	for _, c := range a.Choices {
		if isTrustChoice(c.Label) {
			return len(trustDialogDirs(a)) > 0
		}
	}
	return false
}

// chooseDialog answers a dialog in pane with one of its choices: cursor movement and
// Enter when the menu has a cursor, else its digit for a cursorless numbered menu.
func (h *Herdr) chooseDialog(ctx context.Context, pane string, c Choice) error {
	if len(c.Keys) > 0 {
		return h.SendKeys(ctx, pane, c.Keys...)
	}
	if c.Text != "" {
		return h.SendText(ctx, pane, c.Text)
	}
	return h.SendKeys(ctx, pane, "enter")
}

// pickChoice finds the choice the router named: its number as shown ("3"),
// its position, or words of its label.
func pickChoice(a Approval, want string) (Choice, bool) {
	want = strings.TrimSpace(want)
	for _, c := range a.Choices {
		if c.Text != "" && c.Text == want {
			return c, true
		}
	}
	if n, err := strconv.Atoi(want); err == nil && n >= 1 && n <= len(a.Choices) {
		return a.Choices[n-1], true
	}
	var hit []Choice
	for _, c := range a.Choices {
		if want != "" && strings.Contains(strings.ToLower(c.Label), strings.ToLower(want)) {
			hit = append(hit, c)
		}
	}
	if len(hit) == 1 {
		return hit[0], true
	}
	return Choice{}, false
}

var codexTrustRootMarker = regexp.MustCompile(`(?i)apply to the repository root:`)

// trustDialogDir reads the folder or repository root receiving trust.
func trustDialogDir(a Approval) string {
	if cands := trustDialogDirs(a); len(cands) > 0 {
		return cands[0]
	}
	return ""
}

func cutCodexYouAreIn(line string) (rawPath string, ok bool) {
	trimmed := strings.TrimLeft(line, " ")
	leading := len(line) - len(trimmed)
	for _, prefix := range []string{"> You are in", "› You are in"} {
		rest, found := strings.CutPrefix(trimmed, prefix)
		if !found || (rest != "" && rest[0] != ' ') {
			continue
		}
		if strings.TrimSpace(rest) == "" {
			return "", true
		}
		return strings.Repeat(" ", leading+cells(prefix)) + rest, true
	}
	return "", false
}

// trustDialogDirs returns the candidate folder or repository root paths parsed
// from a trust dialog. More than one candidate is returned only when a wrapped
// line ends at a geometrically ambiguous boundary (full margin or before a
// double-width rune), where plain terminal text cannot distinguish a hard wrap
// from a wrap at a space.
func trustDialogDirs(a Approval) []string {
	lines := strings.Split(a.Question, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if rawPath, ok := cutCodexYouAreIn(lines[i]); ok {
			var dirLines []string
			if rawPath != "" {
				dirLines = append(dirLines, rawPath)
			}
			dirDone := false
			for j := i + 1; j < len(lines); j++ {
				t := strings.TrimSpace(lines[j])
				if t == "" {
					if len(dirLines) > 0 {
						dirDone = true
					}
					continue
				}
				if strings.HasPrefix(t, "Do you trust the contents of this directory?") {
					return joinWrappedDirCandidates(dirLines, lines[i:], a.width)
				}
				if dirDone {
					return nil
				}
				dirLines = append(dirLines, lines[j])
			}
			return nil
		}
		heading := strings.TrimSpace(lines[i])
		if heading != "Folder access" && heading != "Accessing workspace:" {
			continue
		}
		if heading == "Folder access" {
			body := strings.TrimSpace(strings.Join(lines[i+1:], "\n"))
			dir, question, ok := strings.Cut(body, "\n")
			if !ok {
				return nil
			}
			question = strings.TrimSpace(question)
			if strings.HasPrefix(question, "Trust this folder?") {
				if dir = strings.TrimSpace(dir); dir != "" {
					return []string{dir}
				}
				return nil
			}
			marker := codexTrustRootMarker.FindStringIndex(question)
			if marker == nil {
				return nil
			}
			root, trustQuestion, ok := strings.Cut(strings.TrimSpace(question[marker[1]:]), "\n")
			root = strings.TrimSpace(root)
			if !ok || root == "" || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(trustQuestion)), "trust this folder?") {
				return nil
			}
			return []string{root}
		}
		var dirLines []string
		dirDone := false
		for j := i + 1; j < len(lines); j++ {
			t := strings.TrimSpace(lines[j])
			if t == "" {
				if len(dirLines) > 0 {
					dirDone = true
				}
				continue
			}
			if strings.HasPrefix(t, "Quick safety check:") ||
				strings.HasPrefix(t, "Do you trust the contents of this project?") {
				return joinWrappedDirCandidates(dirLines, lines[i:], a.width)
			}
			if dirDone {
				return nil
			}
			dirLines = append(dirLines, lines[j])
		}
		return nil
	}
	return nil
}

const maxAmbiguousDirBoundaries = 6

// joinWrappedDirCandidates reassembles a workspace path wrapped across terminal
// lines. Word-wrapping at a space stops strictly before the wrap margin when
// the next word does not fit while its first rune still would. When the first
// rune of the next line could not fit (full line or 1 cell shy before a
// double-width rune), both unspaced and spaced joins are returned so callers
// with the pane cwd can disambiguate against canonical paths.
func joinWrappedDirCandidates(rawLines, dialogLines []string, screenWidth int) []string {
	if len(rawLines) == 0 {
		return nil
	}
	first := strings.TrimSpace(rawLines[0])
	if len(rawLines) == 1 {
		return []string{first}
	}
	indent := len(rawLines[0]) - len(strings.TrimLeft(rawLines[0], " "))
	wrapWidth := screenWidth - indent
	for _, l := range dialogLines {
		if w := cells(strings.TrimRight(l, " ")); w > wrapWidth {
			wrapWidth = w
		}
	}
	cands := []string{first}
	ambiguous := 0
	for k := 1; k < len(rawLines); k++ {
		prevRaw := rawLines[k-1]
		next := strings.TrimSpace(rawLines[k])
		firstRune, _ := utf8.DecodeRuneInString(next)
		firstWord := strings.Fields(next)[0]
		prevCells := cells(strings.TrimRight(prevRaw, " "))
		switch {
		case strings.HasSuffix(prevRaw, " ") ||
			(wrapWidth > 0 &&
				prevCells+cells(string(firstRune)) <= wrapWidth &&
				prevCells+1+cells(firstWord) > wrapWidth):
			for i := range cands {
				cands[i] += " " + next
			}
		case wrapWidth > 0 && prevCells+cells(string(firstRune)) > wrapWidth && ambiguous < maxAmbiguousDirBoundaries:
			ambiguous++
			expanded := make([]string, 0, len(cands)*2)
			for _, c := range cands {
				expanded = append(expanded, c+next, c+" "+next)
			}
			cands = expanded
		default:
			for i := range cands {
				cands[i] += next
			}
		}
	}
	return cands
}
