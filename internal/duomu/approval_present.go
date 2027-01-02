package duomu

import (
	"encoding/json"
	"slices"
	"strings"
)

const (
	commandBoundaryOutbound = "outbound"
	commandBoundaryUnknown  = "unknown"
)

// dialogOriginLocked freezes the best available source when the decision is
// first recorded. A reused worker name or trimmed history must not rewrite it.
func (sp *Super) dialogOriginLocked(w *Worker) *Quote {
	if w == nil {
		return nil
	}
	if q := sp.humanOriginQuoteLocked(w.Name); q != nil {
		return q
	}
	if strings.TrimSpace(w.Task) == "" {
		return nil
	}
	return &Quote{Worker: w.Name, Who: w.Name, Text: clip(humanText(w.Task), 600)}
}

func commandFamilyChoice(family string) Choice {
	domain := strings.TrimPrefix(family, "lark-cli:")
	return Choice{
		Label:  "允许，以后 lark-cli " + domain + " 命令不再问",
		Desc:   "可识别的非外发命令跨会话有效；其余仍会询问",
		Family: family,
	}
}

func commandFamilyLabelKey(label string) string {
	label = oneLine(label)
	rest, ok := strings.CutPrefix(label, "允许，以后 lark-cli ")
	if !ok {
		return ""
	}
	domain, ok := strings.CutSuffix(rest, " 命令不再问")
	if !ok {
		return ""
	}
	key := "lark-cli:" + domain
	if !validCommandFamilyKey(key) || commandFamilyChoice(key).Label != label {
		return ""
	}
	return key
}

func commandPresentation(a Approval) (family, boundary string) {
	decision := classifyLarkApproval(&a)
	switch decision.Class {
	case larkCommandGrantable:
		if _, ok := matchLarkAllowOnce(a); !ok {
			return "", ""
		}
		return decision.Family, ""
	case larkCommandOutbound:
		return "", commandBoundaryOutbound
	case larkCommandBlocked:
		return "", commandBoundaryUnknown
	default:
		return "", ""
	}
}

func isCommandNegativeChoice(c Choice) bool {
	return isNegativeChoice(c) || strings.HasPrefix(oneLine(c.Label), "不允许")
}

func presentedCommandChoices(choices []Choice, family, boundary string) []Choice {
	out := make([]Choice, 0, len(choices)+1)
	for _, c := range choices {
		if boundary != "" && isAlwaysAllowChoice(c) {
			continue
		}
		out = append(out, c)
	}
	if family != "" {
		at := slices.IndexFunc(out, isCommandNegativeChoice)
		if at < 0 {
			at = len(out)
		}
		out = slices.Insert(out, at, commandFamilyChoice(family))
	}
	return out
}

// configureDialogAsk records the raw-screen signature but presents the safe
// Duomu-managed choice set. Origin is not part of the signature.
func configureDialogAsk(ask *DialogAsk, a Approval) {
	ask.Sig = askSig(a)
	if a.foldedScreen != "" {
		ask.Folded = true
		return
	}
	ask.Family, ask.Boundary = commandPresentation(a)
	if ask.Family != "" || ask.Boundary != "" {
		a.Choices = presentedCommandChoices(a.Choices, ask.Family, ask.Boundary)
	}
	ask.Choices = choiceLabels(a)
}

func (sp *Super) frozenApprovalOriginLocked(pane, sig string) *Quote {
	last := sp.lastAskLocked(pane)
	if last == nil || last.Ask.Sig != sig || last.Ask.Origin == nil {
		return nil
	}
	origin := *last.Ask.Origin
	return &origin
}

// presentApproval adds authenticated-page-only context and command actions.
// The caller computes the signature from the raw approval before calling this.
func (s *Server) presentApproval(a Approval, pane string, observations ...routerLoginObservation) Approval {
	curSup := s.currentSuper()
	a.Mark = classifyApprovalForKind(a, a.paneKind)
	sig := askSig(a)
	family, boundary := commandPresentation(a)
	if family != "" || boundary != "" {
		a.Choices = presentedCommandChoices(a.Choices, family, boundary)
	}
	a.CommandBoundary = boundary
	if boundary == commandBoundaryOutbound {
		if p := outboundMessagePreview(&a); p != nil {
			s.enrichOutboundPreview(p)
			a.MessagePreview = p
		}
	}
	if curSup == nil {
		return a
	}
	sp := curSup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if len(observations) != 0 {
		observation := observations[0]
		if observation.pane != "" && observation.kind == normalizeAuthKind(a.paneKind) &&
			observation == sp.routerLoginObservationLocked(pane) {
			if !isLoginApprovalMark(a.Mark) {
				sp.clearRouterConfirmedLoginLocked(pane)
			} else if !s.dialogs.blocksObservation(pane, sig) {
				sp.noteRouterLoginPaneLocked(pane, observation.workspace, observation.session)
			}
		}
	}
	origin := sp.frozenApprovalOriginLocked(pane, sig)
	if origin == nil {
		return a
	}
	a.Origin = origin
	return a
}

// attachApprovalOrigin enriches a node response without dropping fields the
// hub does not know about. The hub also resolves the preview's recipient ids
// against its own extension data: the node has no such store, so without this
// step remote cards could only show raw ids. The frozen origin still requires
// the exact raw sig.
func (s *Server) attachApprovalOrigin(raw []byte, pane, sigKey string) ([]byte, error) {
	curSup := s.currentSuper()
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	approvalRaw := root["approval"]
	if len(approvalRaw) == 0 || string(approvalRaw) == "null" {
		return raw, nil
	}
	var approval map[string]json.RawMessage
	if err := json.Unmarshal(approvalRaw, &approval); err != nil {
		return nil, err
	}
	if previewRaw := approval["message_preview"]; len(previewRaw) > 0 && string(previewRaw) != "null" {
		var preview OutboundPreview
		if err := json.Unmarshal(previewRaw, &preview); err != nil {
			return nil, err
		}
		s.enrichOutboundPreview(&preview)
		encoded, err := json.Marshal(preview)
		if err != nil {
			return nil, err
		}
		approval["message_preview"] = encoded
	}
	if curSup != nil {
		var sig string
		sigRaw := root[sigKey]
		if len(sigRaw) != 0 {
			if err := json.Unmarshal(sigRaw, &sig); err != nil {
				return nil, err
			}
			sp := curSup
			sp.mu.Lock()
			origin := sp.frozenApprovalOriginLocked(pane, sig)
			sp.mu.Unlock()
			if origin != nil {
				originRaw, err := json.Marshal(origin)
				if err != nil {
					return nil, err
				}
				approval["origin"] = originRaw
			}
		}
	}
	approvalRaw, err := json.Marshal(approval)
	if err != nil {
		return nil, err
	}
	root["approval"] = approvalRaw
	return json.Marshal(root)
}

func matchLarkAllowOnce(a Approval) (Choice, bool) {
	for _, c := range a.Choices {
		if c.Family == "" && isAllowOnceChoice(c) && !isAlwaysAllowChoice(c) {
			return c, true
		}
	}
	return Choice{}, false
}
