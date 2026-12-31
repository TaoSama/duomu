package duomu

import (
	"errors"
	"fmt"
	"net/http"
)

var errDialogNeedsHuman = errors.New("this command needs a human decision")

// errDialogTruncated: confirmation requires the full dialog text.
var errDialogTruncated = fmt.Errorf("the dialog is not fully readable: %w", errDialogNeedsHuman)

const (
	dialogNeedsHumanText  = "这条命令需要你逐次确认"
	dialogTruncatedText   = "内容没有显示完整，请在终端里确认"
	dialogTruncatedTextEN = "Not shown in full. Confirm in the terminal."
)

func writeDialogNeedsHuman(w http.ResponseWriter, err error) {
	writeDialogNeedsHumanLocalized(w, err, "")
}

func writeDialogNeedsHumanLocalized(w http.ResponseWriter, err error, lang string) {
	if errors.Is(err, errDialogTruncated) {
		message := dialogTruncatedText
		if lang == "en" {
			message = dialogTruncatedTextEN
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": message, "needs_human": true, "truncated": true})
		return
	}
	writeJSON(w, http.StatusConflict, map[string]any{"error": dialogNeedsHumanText, "needs_human": true})
}

func (sp *Super) canAutoApproveFamilyLocked(family string) bool {
	return !sp.st.Settings.Paused && sp.commandFamilyAllowedLocked(family)
}

func (sp *Super) canScanAutoDialogsLocked() bool {
	return !sp.st.Settings.Paused && (sp.st.Settings.AutoApproveCommand || len(sp.st.Settings.CommandFamilies) > 0)
}

func (sp *Super) canAutoDialogLocked(match autoDialogMatch) bool {
	if match.Action == autoDialogCommandFamily {
		return sp.canAutoApproveFamilyLocked(match.Family)
	}
	return sp.canAutoApproveLocked()
}

// matchDialogWithGrants keeps every lark-cli command out of the generic
// always-allow matcher. Only an explicit Duomu grant can automate it.
// Dialogs shown while Claude runs background agents always wait for an answer.
func (sp *Super) matchDialogWithGrants(a Approval) (autoDialogMatch, bool) {
	if _, agents := claudeKeyHint(a.Hint); agents {
		return autoDialogMatch{}, false
	}
	decision := classifyLarkApproval(&a)
	if decision.Class == larkCommandOther {
		return matchAutoDialog(a)
	}
	if decision.Class != larkCommandGrantable {
		return autoDialogMatch{}, false
	}
	sp.mu.Lock()
	allowed := sp.canAutoApproveFamilyLocked(decision.Family)
	sp.mu.Unlock()
	if !allowed {
		return autoDialogMatch{}, false
	}
	choice, ok := matchLarkAllowOnce(a)
	if !ok {
		return autoDialogMatch{}, false
	}
	return autoDialogMatch{Action: autoDialogCommandFamily, Choice: choice, Family: decision.Family}, true
}

func (sp *Super) autoDialogSendGuardForMatch(w *Worker, pane string, match autoDialogMatch) error {
	if match.Action != autoDialogCommandFamily {
		return sp.autoDialogSendGuard(w, pane)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !sp.canAutoApproveFamilyLocked(match.Family) {
		return errAutoApproveStopped
	}
	return sp.autoDialogTargetGuardLocked(w, pane)
}

// authorizeDialogPick runs after the latest screen has been read and the
// signature matched. It returns a newly-created family for rollback if keys
// are not successfully written.
func (sp *Super) authorizeDialogPick(by string, a Approval, picked *Choice) (string, error) {
	decision := classifyLarkApproval(&a)
	if decision.Class == larkCommandOther {
		return "", nil
	}
	if decision.Class != larkCommandGrantable {
		if by != byYou || picked.Family != "" || isAlwaysAllowChoice(*picked) {
			return "", errDialogNeedsHuman
		}
		return "", nil
	}
	if picked.Family != "" {
		if by != byYou || picked.Family != decision.Family {
			return "", errDialogNeedsHuman
		}
		once, ok := matchLarkAllowOnce(a)
		if !ok {
			return "", errDialogNeedsHuman
		}
		created, err := sp.addCommandFamily(picked.Family)
		if err != nil {
			return "", err
		}
		family := ""
		if created {
			family = picked.Family
		}
		*picked = once
		return family, nil
	}
	if by != byYou {
		sp.mu.Lock()
		allowed := sp.canAutoApproveFamilyLocked(decision.Family)
		sp.mu.Unlock()
		if !allowed || !isAllowOnceChoice(*picked) || isAlwaysAllowChoice(*picked) {
			return "", errDialogNeedsHuman
		}
	}
	return "", nil
}

// authorizeNodeDialogPick preserves ordinary human node submission while
// enforcing the outbound boundary without access to hub-persisted grants.
// Family automation and grant creation always take the hub-guarded route.
func authorizeNodeDialogPick(by string, a Approval, picked *Choice) error {
	decision := classifyLarkApproval(&a)
	if decision.Class == larkCommandOther {
		return nil
	}
	if by != byYou || picked.Family != "" {
		return errDialogNeedsHuman
	}
	if decision.Class != larkCommandGrantable && isAlwaysAllowChoice(*picked) {
		return errDialogNeedsHuman
	}
	return nil
}
