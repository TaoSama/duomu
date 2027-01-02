package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

type dialogSelection struct {
	Sig          string `json:"sig,omitempty"`
	Choice       string `json:"choice"`
	NoUnfold     bool   `json:"no_unfold,omitempty"`
	decisionID   string
	reportWorker *Worker
	By           string `json:"by,omitempty"`
	forceHub     bool
	beforeSend   func() error
}

type dialogPick struct {
	Label string `json:"label"`
	Sig   string `json:"sig"`
}

type dialogSubmissions struct {
	mu    sync.Mutex
	panes map[string]dialogSubmission
}

type dialogSubmission struct {
	busy   bool
	redraw map[string]time.Time
}

// The agent may still show a submitted dialog until the next terminal redraw.
const dialogRedraw = 2 * time.Second

func (g *dialogSubmissions) blocksObservation(pane, sig string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	d := g.panes[pane]
	return d.busy || time.Now().Before(d.redraw[sig])
}

// claim serializes submissions on a pane. Each signature keeps its own
// redraw window, including when a later request has an uncertain outcome.
func (g *dialogSubmissions) claim(pane, skipSig string) (map[string]time.Time, func(string), error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	for id, d := range g.panes {
		if d.busy {
			continue
		}
		for sig, until := range d.redraw {
			if !now.Before(until) {
				delete(d.redraw, sig)
			}
		}
		if len(d.redraw) == 0 {
			delete(g.panes, id)
		}
	}
	d := g.panes[pane]
	if d.busy {
		return nil, nil, errDialogApplying
	}
	if _, guarded := d.redraw[skipSig]; guarded {
		return nil, nil, errNotAsking
	}
	ensureMap(&g.panes)
	d.busy = true
	g.panes[pane] = d

	// The claimant can read redraw until release. Other claims skip busy panes.
	return d.redraw, func(submittedSig string) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if !d.busy {
			return
		}
		d.busy = false
		if submittedSig != "" {
			ensureMap(&d.redraw)
			d.redraw[submittedSig] = time.Now().Add(dialogRedraw)
		}
		if len(d.redraw) == 0 {
			delete(g.panes, pane)
		} else {
			g.panes[pane] = d
		}
	}, nil
}

func (s *Server) submitDialog(ctx context.Context, pane string, selection dialogSelection, olderNode bool) (dialogPick, error) {
	curSup := s.currentSuper()
	redraw, release, err := s.dialogs.claim(pane, "")
	if err != nil {
		return dialogPick{}, err
	}
	submittedSig := ""
	defer func() { release(submittedSig) }()

	var screen string
	if selection.NoUnfold {
		var res ReadResult
		res, err = s.herdr.Read(ctx, pane, "detection", "text", 0)
		screen = res.Text
	} else {
		screen, err = s.herdr.ReadAsk(ctx, pane)
	}
	if notFound(err) {
		return dialogPick{}, errNotAsking
	}
	if err != nil {
		return dialogPick{}, err
	}
	a, asking := visibleApproval(screen)
	if !asking {
		return dialogPick{}, errNotAsking
	}
	sig := askSig(a)
	matches := selection.Sig == "" || selection.Sig == sig
	if !matches && olderNode {
		matches = selection.Sig == approvalSignature(a, false)
	}
	if _, guarded := redraw[sig]; guarded || !matches {
		return dialogPick{}, errNotAsking
	}
	if curSup != nil {
		a = s.presentApproval(a, pane)
	}
	c, ok := selection.pick(a)
	isEscape := slices.Equal(c.Keys, []string{"esc"})
	foldedRejection := a.foldedScreen != "" && selection.Sig != "" &&
		(isEscape || c.Reject)
	if a.foldedScreen != "" && !foldedRejection {
		return dialogPick{}, errDialogTruncated
	}
	if !ok {
		return dialogPick{}, noChoiceError{choiceLabels(a)}
	}
	if a.Truncated && a.foldedScreen == "" && !isEscape {
		return dialogPick{}, errDialogTruncated
	}
	label := oneLine(c.Label)
	createdFamily := ""
	if !foldedRejection {
		if curSup != nil {
			createdFamily, err = curSup.authorizeDialogPick(selection.By, a, &c)
			if err != nil {
				return dialogPick{}, err
			}
		} else if err := authorizeNodeDialogPick(selection.By, a, &c); err != nil {
			return dialogPick{}, err
		}
	}
	rollbackFamily := func(cause error) error {
		if createdFamily == "" {
			return cause
		}
		if rollbackErr := curSup.revokeCommandFamily(createdFamily); rollbackErr != nil {
			return fmt.Errorf("%w; rolling back command family %s: %v", cause, createdFamily, rollbackErr)
		}
		return cause
	}
	if selection.beforeSend != nil {
		if err := selection.beforeSend(); err != nil {
			return dialogPick{}, rollbackFamily(err)
		}
	}
	if foldedRejection {
		// Read again under the write lock. Moving the cursor can change which
		// keys mean No even though it does not change the dialog signature.
		ctx = context.WithValue(ctx, paneGuardKey{}, &paneGuard{pane: pane, check: func(ctx context.Context) error {
			read, err := s.herdr.ReadFresh(ctx, pane, "detection", "text", 0)
			if err != nil {
				return fmt.Errorf("%w: reading folded dialog before rejection: %v", errNotAsking, err)
			}
			live, visible := visibleApproval(read.Text)
			if !visible || askSig(live) != sig {
				return errNotAsking
			}
			if !isEscape && !slices.ContainsFunc(live.Choices, func(choice Choice) bool {
				return choice.Reject && slices.Equal(choice.Keys, c.Keys)
			}) {
				return errNotAsking
			}
			return nil
		}})
	}
	// If the response is lost after writing, the same screen may still be visible.
	err = s.herdr.chooseDialog(ctx, pane, c)
	if errors.Is(err, errNotAsking) {
		return dialogPick{}, rollbackFamily(err)
	}
	submittedSig = sig
	s.invalidateRouterLoginForDialogWrite(pane)
	if err != nil {
		return dialogPick{}, rollbackFamily(err)
	}
	s.wakes.wake(pane)
	return dialogPick{Label: label, Sig: sig}, nil
}

func (d dialogSelection) pick(a Approval) (Choice, bool) {
	if a.TerminalOnly {
		return Choice{}, false
	}
	// The folded Claude menu also pins the CLI selection to an observed signature.
	if d.Sig == "" || (a.foldedScreen != "" && d.By == byCollie && !d.NoUnfold) {
		if strings.EqualFold(strings.TrimSpace(d.Choice), "esc") {
			return Choice{Label: "Esc", Keys: []string{"esc"}}, true
		}
		return pickChoice(a, d.Choice)
	}
	return exactChoice(a, d.Choice)
}

// exactChoice finds the only choice with this whole label.
func exactChoice(a Approval, label string) (Choice, bool) {
	var picked Choice
	found := false
	for _, c := range a.Choices {
		if strings.EqualFold(oneLine(c.Label), label) {
			if found {
				return Choice{}, false
			}
			picked, found = c, true
		}
	}
	return picked, found
}

// submitPaneDialog keeps ordinary human reads and writes on the pane's node.
// Auto-approve beforeSend gates and Duomu-family grant creation force the
// hub's final re-read. An older node's missing route falls back to routed calls.
func (s *Server) submitPaneDialog(ctx context.Context, pane string, selection dialogSelection) (dialogPick, error) {
	local, machine := split(pane)
	if machine != "" && selection.beforeSend == nil && !selection.forceHub {
		return s.submitRemotePaneDialog(ctx, pane, local, machine, selection)
	}
	return s.submitDialog(ctx, pane, selection, false)
}

func (s *Server) submitRemotePaneDialog(ctx context.Context, pane, local, machine string, selection dialogSelection) (dialogPick, error) {
	client, err := s.herdr.Client(machine)
	if err != nil {
		return dialogPick{}, err
	}
	_, release, err := s.dialogs.claim(pane, selection.Sig)
	if err != nil {
		return dialogPick{}, err
	}
	submittedSig := ""
	defer func() { release(submittedSig) }()

	var out dialogPick
	path := "/api/panes/" + url.PathEscape(local) + "/decide"
	err = nodeJSONWithStatusError(ctx, client, http.MethodPost, path, selection, &out, func(resp *http.Response) error {
		if resp.StatusCode == http.StatusConflict {
			var body struct {
				Choices    []string
				Applying   bool
				NeedsHuman bool `json:"needs_human"`
				Truncated  bool
			}
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
				return err
			}
			if body.Applying {
				return errDialogApplying
			}
			if body.Truncated {
				return errDialogTruncated
			}
			if body.NeedsHuman {
				return errDialogNeedsHuman
			}
			if len(body.Choices) != 0 {
				return noChoiceError{body.Choices}
			}
			return errNotAsking
		}
		return &nodeStatusError{Code: resp.StatusCode, msg: strings.TrimSpace(nodeErrorBody(resp, 512))}
	})
	var status *nodeStatusError
	if errors.As(err, &status) && status.Code == http.StatusNotFound {
		// Older node without /decide: release our hub-side reservation before
		// falling back to submitDialog, which claims the same pane slot itself.
		release("")
		return s.submitDialog(ctx, pane, selection, true)
	}
	if err == nil {
		s.invalidateRouterLoginForDialogWrite(pane)
		sig := out.Sig
		if sig == "" {
			sig = selection.Sig
		}
		submittedSig = sig
		return out, nil
	}
	// If the remote outcome is uncertain (e.g. transport error or 5xx after the
	// node may have sent keys), keep the redraw guard for selection.Sig so auto
	// failover does not immediately fire Esc over an in-progress human choice.
	if isUncertainDialogSubmitErr(err) {
		s.invalidateRouterLoginForDialogWrite(pane)
		submittedSig = selection.Sig
	}
	return out, err
}

func isUncertainDialogSubmitErr(err error) bool {
	if err == nil {
		return false
	}
	var none noChoiceError
	if errors.Is(err, errDialogApplying) || errors.Is(err, errDialogNeedsHuman) ||
		errors.Is(err, errNotAsking) || errors.As(err, &none) {
		return false
	}
	var status *nodeStatusError
	if errors.As(err, &status) && status.Code >= 400 && status.Code < 500 {
		return false
	}
	return true
}

// paneDecide is only available inside the node's tunnel.
func (s *Server) paneDecide(w http.ResponseWriter, r *http.Request) {
	var selection dialogSelection
	if !decode(w, r, &selection) {
		return
	}
	picked, err := s.submitDialog(r.Context(), r.PathValue("id"), selection, false)
	writeDialogPick(w, picked, err)
}

func writeDialogPick(w http.ResponseWriter, picked dialogPick, err error) {
	var none noChoiceError
	switch {
	case errors.As(err, &none):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "choices": none.choices})
	case errors.Is(err, errDialogApplying):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "applying": true})
	case errors.Is(err, errDialogNeedsHuman):
		writeDialogNeedsHuman(w, err)
	case errors.Is(err, errNotAsking):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
	case err != nil:
		// This route must never return 404 after it starts handling a write.
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
	default:
		writeJSON(w, http.StatusOK, picked)
	}
}
