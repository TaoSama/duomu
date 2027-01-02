package duomu

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

const watchPaneHeader = "X-Duomu-Pane"

// watchCaller resolves the trusted watch/wake-on authority for a request.
// Allowed callers:
//   - Hub master token (local CLI / hub operator / hub-hosted Router), except
//     when X-Collie-Pane identifies a worker pane or an external turn.
//   - Paired browser device (owner UI).
//   - Paired machine ONLY when X-Collie-Pane resolves to the live Router pane
//     on the Router's assigned machine and the Router is NOT handling an
//     external/restricted turn.
//   - The owner's Feishu assistant while it answers the owner. The rules
//     themselves are read-only to it, see bypassesOwnerConfirm.
//
// Any other paired machine or worker receives 403 Forbidden; unauthenticated
// callers receive 401 Unauthorized.
func (s *Server) watchCaller(r *http.Request) (owner string, status int) {
	curSup := s.currentSuper()
	if bc, isBound, valid := s.boundCaller(r); isBound {
		if !valid {
			return "", http.StatusUnauthorized
		}
		if bc.Kind == "worker" {
			if sc, ok := s.ownerFeishuScope(r); ok && sc.OwnerTurn {
				return sc.Who, http.StatusOK
			}
		}
		if bc.Kind != "router" || curSup == nil {
			return "", http.StatusForbidden
		}
		if bc.Machine != curSup.routerOn() {
			return "", http.StatusForbidden
		}
		who, external, worker := s.classifyPaneCaller(r, "", true)
		if who == routerName && !worker && !external {
			return routerName, http.StatusOK
		}
		return "", http.StatusForbidden
	}
	master, d := s.identity(r)
	pane := strings.TrimSpace(getDualHeader(r.Header, watchPaneHeader))
	if master {
		if pane != "" && curSup != nil {
			who, external, worker := s.classifyPaneCaller(r, pane, true)
			if worker || external {
				return "", http.StatusForbidden
			}
			if who == routerName {
				return routerName, http.StatusOK
			}
		}
		return "hub", http.StatusOK
	}
	if d == nil {
		return "", http.StatusUnauthorized
	}
	if d.Kind == "browser" {
		return "browser:" + d.ID, http.StatusOK
	}
	if d.Kind == "machine" && pane != "" && curSup != nil && d.ID == s.currentSuper().routerOn() {
		who, external, worker := s.classifyPaneCaller(r, pane, true)
		if who == routerName && !worker && !external {
			return routerName, http.StatusOK
		}
	}
	return "", http.StatusForbidden
}

func isWatchTimer(t *Timer) bool {
	return t != nil && (t.WakeOn != nil || t.LinkedWatchID != "")
}

func (s *Server) canAccessWatches(r *http.Request) bool {
	_, status := s.watchCaller(r)
	return status == http.StatusOK
}

func writeWatchAuthError(w http.ResponseWriter, status int) {
	if status == http.StatusUnauthorized {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden: watch access requires hub, browser, or router authority"})
}

func (s *Server) authorizeWatch(w http.ResponseWriter, r *http.Request) (string, bool) {
	owner, status := s.watchCaller(r)
	if status == http.StatusOK {
		return owner, true
	}
	writeWatchAuthError(w, status)
	return "", false
}

func (s *Server) superWatches(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	if _, ok := s.authorizeWatch(w, r); !ok {
		return
	}
	q := r.URL.Query()
	includeAll := q.Get("all") == "1" || q.Get("all") == "true"
	win := normalizeStatsWindow(q.Get("window"))
	watches, wakeTimers := curSup.listWatches(includeAll, q.Get("channel"), q.Get("kind"))
	if watches == nil {
		watches = []*ExtWatchRule{}
	}
	if wakeTimers == nil {
		wakeTimers = []*Timer{}
	}
	ruleIDs := make([]string, 0, len(watches))
	for _, item := range watches {
		ruleIDs = append(ruleIDs, item.ID)
	}
	perRule, totalStats, err := curSup.watchStatsByWindow(ruleIDs, win)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{
		"watches":            watches,
		"wake_timers":        wakeTimers,
		"window":             win,
		"stats":              perRule,
		"total_stats":        totalStats,
		"semantic_readiness": curSup.semanticReadiness(),
	})
}

func (s *Server) superAddWatch(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.authorizeWatch(w, r)
	if !ok {
		return
	}
	var body watchCreateSpec
	if !decode(w, r, &body) {
		return
	}
	body.Owner = owner
	rule, timer, err := s.currentSuper().addWatch(body)
	if err != nil {
		status := 400
		if errors.Is(err, errSemanticUnavailable) {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, map[string]any{"error": err.Error()})
		return
	}
	resp := map[string]any{"watch": rule}
	if timer != nil {
		resp["timer"] = timer
	}
	writeJSON(w, 200, resp)
}

func (s *Server) superUpdateWatch(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authorizeWatch(w, r); !ok {
		return
	}
	id := r.PathValue("id")
	var body watchUpdateSpec
	if !decode(w, r, &body) {
		return
	}
	rule, found, err := s.currentSuper().updateWatch(id, body)
	if !found {
		writeJSON(w, 404, map[string]any{"error": "no watch " + id})
		return
	}
	if err != nil {
		status := 400
		if errors.Is(err, errSemanticUnavailable) {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"watch": rule})
}

func (s *Server) superDeleteWatch(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authorizeWatch(w, r); !ok {
		return
	}
	id := r.PathValue("id")
	deletedTimer, found, err := s.currentSuper().deleteWatch(id)
	if !found {
		writeJSON(w, 404, map[string]any{"error": "no watch " + id})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	resp := map[string]any{"ok": true}
	if deletedTimer != "" {
		resp["deleted_timer"] = deletedTimer
	}
	writeJSON(w, 200, resp)
}

// ---------------------------------------------------------------- watch CRUD helpers

type watchCreateSpec struct {
	Kind         string           `json:"kind"`
	Name         string           `json:"name"`
	Filter       WatchFilter      `json:"filter"`
	Action       string           `json:"action"`
	Target       string           `json:"target"`
	TargetThread string           `json:"target_thread"`
	Note         string           `json:"note"`
	Once         bool             `json:"once"`
	IncludeSelf  bool             `json:"include_self"`
	Enabled      *bool            `json:"enabled,omitempty"`
	Expires      string           `json:"expires"`
	Timeout      string           `json:"timeout"`
	Timezone     string           `json:"timezone"`
	TZOffset     *int             `json:"tz_offset"`
	Owner        string           `json:"owner"`
	Semantic     map[string]any   `json:"semantic"`
	WakePolicy   *WatchWakePolicy `json:"wake_policy,omitempty"`
}

func normalizeWatchAction(action string) (string, error) {
	action = strings.ToLower(strings.TrimSpace(action))
	if action == "" {
		return watchActionWake, nil
	}
	switch action {
	case watchActionNotify, watchActionWake, watchActionSemantic, watchActionIgnore:
		return action, nil
	default:
		return "", fmt.Errorf("invalid watch action %q (want notify, wake, semantic, or ignore)", action)
	}
}

func normalizeWatchKind(kind string) (string, error) {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" {
		return watchKindWatch, nil
	}
	switch kind {
	case watchKindWatch, watchKindRule:
		return kind, nil
	default:
		return "", fmt.Errorf("invalid watch kind %q (want watch or rule)", kind)
	}
}

func (sp *Super) addWatch(spec watchCreateSpec) (*ExtWatchRule, *Timer, error) {
	now := sp.now()
	kind, err := normalizeWatchKind(spec.Kind)
	if err != nil {
		return nil, nil, err
	}
	action, err := normalizeWatchAction(spec.Action)
	if err != nil {
		return nil, nil, err
	}
	if err := validateV7SemanticRule(kind, spec.Name, action, &spec.Filter, &spec.Semantic); err != nil {
		return nil, nil, err
	}
	if action == watchActionSemantic && kind == watchKindRule && isV7SemanticPayload(spec.Filter, spec.Semantic) &&
		sp.s != nil && sp.extHost() != nil && sp.extHost().smallModel != nil {
		cfg := parseWatchSemanticConfig(spec.Semantic)
		if cfg.ProviderID != "" {
			resolved, err := sp.extHost().smallModel.validateModelSelection(cfg.ProviderID, cfg.Model)
			if err != nil {
				return nil, nil, err
			}
			if resolved != cfg.Model {
				spec.Semantic["model"] = resolved
			}
		}
	}
	filter, re, err := normalizeWatchFilter(spec.Filter)
	if err != nil {
		return nil, nil, err
	}
	if err := normalizeWatchWakePolicy(spec.WakePolicy, kind, action, filter, spec.Semantic, spec.WakePolicy != nil); err != nil {
		return nil, nil, err
	}
	expiresAt, err := parseWatchExpiry(spec.Expires, spec.Timezone, spec.TZOffset, now)
	if err != nil {
		return nil, nil, err
	}

	var timeoutSpec, timeoutZone string
	var timeoutNext time.Time
	if strings.TrimSpace(spec.Timeout) != "" {
		if action != watchActionWake {
			return nil, nil, fmt.Errorf("timeout fallback requires action 'wake'")
		}
		norm, err := normalizeOneShotSchedule(spec.Timeout)
		if err != nil {
			return nil, nil, err
		}
		timeoutSpec, timeoutNext, timeoutZone, err = parseTimerSchedule(norm, "", spec.Timezone, spec.TZOffset, now)
		if err != nil {
			return nil, nil, err
		}
		spec.Once = true
		if expiresAt.IsZero() || expiresAt.After(timeoutNext) {
			expiresAt = timeoutNext
		}
	}

	fallback, err := semanticFallback(spec.Semantic)
	if err != nil {
		return nil, nil, err
	}

	targetThread := strings.TrimSpace(spec.TargetThread)
	if targetThread == "" {
		targetThread = mainThread
	}

	var notifySettings bool
	defer func() {
		if notifySettings {
			sp.notifyWatchSettingsChanged()
		}
	}()
	sp.mu.Lock()
	defer sp.mu.Unlock()

	if action == watchActionSemantic && kind != watchKindRule && sp.resolveSemanticHookLocked(nil) == nil && fallback == "" {
		return nil, nil, errSemanticUnavailable
	}

	enabled := true
	if spec.Enabled != nil {
		enabled = *spec.Enabled
	}
	prevSeq := sp.st.Seq
	rule := &ExtWatchRule{
		ID:                 sp.st.nextID("w"),
		Kind:               kind,
		Name:               strings.TrimSpace(spec.Name),
		Filter:             filter,
		Action:             action,
		Target:             strings.TrimSpace(spec.Target),
		TargetThread:       targetThread,
		Note:               strings.TrimSpace(spec.Note),
		Once:               spec.Once,
		IncludeSelf:        spec.IncludeSelf,
		Enabled:            enabled,
		Owner:              strings.TrimSpace(spec.Owner),
		CreatedAt:          now,
		UpdatedAt:          now,
		ExpiresAt:          expiresAt,
		Semantic:           spec.Semantic,
		WakePolicy:         spec.WakePolicy,
		compiledRe:         re,
		compiledDirectRe:   compileDirectFilterRe(spec.Semantic),
		compiledExactWants: compileExactFilterSet(spec.Semantic),
	}

	var linkedTimer *Timer
	if timeoutSpec != "" {
		note := rule.Note
		if note == "" {
			if rule.Name != "" {
				note = rule.Name
			} else {
				note = "等待外部回复超时（" + filter.summary() + "）"
			}
		}
		linkedTimer = &Timer{
			ID:            sp.st.nextID("m"),
			Spec:          timeoutSpec,
			Thread:        targetThread,
			Target:        rule.Target,
			Text:          note,
			NextRun:       timeoutNext,
			Enabled:       true,
			Owner:         rule.Owner,
			Timezone:      timeoutZone,
			CreatedAt:     now,
			LinkedWatchID: rule.ID,
		}
		rule.LinkedTimerID = linkedTimer.ID
	}

	tx, err := sp.db.Begin()
	if err != nil {
		sp.st.Seq = prevSeq
		return nil, nil, err
	}
	defer tx.Rollback()
	if err := writeStateSeq(tx, sp.st.Seq); err != nil {
		sp.st.Seq = prevSeq
		return nil, nil, err
	}
	if err := writeWatchRule(tx, rule); err != nil {
		sp.st.Seq = prevSeq
		return nil, nil, err
	}
	if linkedTimer != nil {
		if err := writeTimerRow(tx, linkedTimer); err != nil {
			sp.st.Seq = prevSeq
			return nil, nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		sp.st.Seq = prevSeq
		return nil, nil, err
	}

	sp.watches = append(sp.watches, rule)
	if linkedTimer != nil {
		sp.st.Timers = append(sp.st.Timers, linkedTimer)
	}
	notifySettings = watchRuleUsesReactionCount(rule)
	sp.changed()
	var timerOut *Timer
	if linkedTimer != nil {
		cp := *linkedTimer
		timerOut = &cp
	}
	return rule.clone(), timerOut, nil
}

func (sp *Super) listWatches(includeAll bool, channel, kind string) ([]*ExtWatchRule, []*Timer) {
	now := sp.now()
	channel = strings.ToLower(strings.TrimSpace(channel))
	kind = strings.ToLower(strings.TrimSpace(kind))
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var watches []*ExtWatchRule
	for _, r := range sp.watches {
		active := r.Enabled && (r.ExpiresAt.IsZero() || now.Before(r.ExpiresAt))
		if !includeAll && !active {
			continue
		}
		if channel != "" && !strings.EqualFold(r.Filter.Channel, channel) {
			continue
		}
		if kind != "" && r.Kind != kind {
			continue
		}
		watches = append(watches, r.clone())
	}
	sort.SliceStable(watches, func(i, j int) bool {
		if watches[i].Enabled != watches[j].Enabled {
			return watches[i].Enabled
		}
		return idNum(watches[i].ID) < idNum(watches[j].ID)
	})
	var wakeTimers []*Timer
	for _, t := range sp.st.Timers {
		if t.WakeOn == nil {
			continue
		}
		if !includeAll && !t.Enabled {
			continue
		}
		if channel != "" && !strings.EqualFold(t.WakeOn.Channel, channel) {
			continue
		}
		cp := *t
		wo := t.WakeOn.clone()
		cp.WakeOn = &wo
		wakeTimers = append(wakeTimers, &cp)
	}
	wakeTimers = sortedTimers(wakeTimers)
	return watches, wakeTimers
}

func (sp *Super) deleteWatch(id string) (deletedTimer string, found bool, err error) {
	var notifySettings bool
	defer func() {
		if notifySettings {
			sp.notifyWatchSettingsChanged()
		}
	}()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	idx, r := sp.watchByIDLocked(id)
	if idx < 0 {
		return "", false, nil
	}
	wasReactionCount := watchRuleUsesReactionCount(r)
	linkedTimerID := r.LinkedTimerID
	tx, err := sp.db.Begin()
	if err != nil {
		return "", true, err
	}
	defer tx.Rollback()
	if err := deleteWatchRuleRow(tx, id); err != nil {
		return "", true, err
	}
	if _, err := tx.Exec(`DELETE FROM ext_watch_hits WHERE rule_id = ?`, id); err != nil {
		return "", true, err
	}
	if _, err := tx.Exec(`DELETE FROM ext_watch_reply_counts WHERE rule_id = ?`, id); err != nil {
		return "", true, err
	}
	if err := deleteWatchBatchesForRuleTx(tx, id); err != nil {
		return "", true, err
	}
	if linkedTimerID != "" {
		if err := deleteTimerRow(tx, linkedTimerID); err != nil {
			return "", true, err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", true, err
	}
	sp.watches = append(sp.watches[:idx], sp.watches[idx+1:]...)
	notifySettings = wasReactionCount
	if linkedTimerID != "" {
		if tidx, _ := sp.timerByIDLocked(linkedTimerID); tidx >= 0 {
			sp.st.Timers = append(sp.st.Timers[:tidx], sp.st.Timers[tidx+1:]...)
			sp.deletedTimers = append(sp.deletedTimers, linkedTimerID)
			deletedTimer = linkedTimerID
		}
	}
	sp.changed()
	return deletedTimer, true, nil
}

type watchUpdateSpec struct {
	Name         *string          `json:"name"`
	Filter       *WatchFilter     `json:"filter"`
	Action       *string          `json:"action"`
	Target       *string          `json:"target"`
	TargetThread *string          `json:"target_thread"`
	Note         *string          `json:"note"`
	Once         *bool            `json:"once"`
	IncludeSelf  *bool            `json:"include_self"`
	Enabled      *bool            `json:"enabled"`
	Expires      *string          `json:"expires"`
	Timezone     string           `json:"timezone"`
	TZOffset     *int             `json:"tz_offset"`
	Semantic     map[string]any   `json:"semantic"`
	WakePolicy   *WatchWakePolicy `json:"wake_policy,omitempty"`
}

func (sp *Super) updateWatch(id string, spec watchUpdateSpec) (*ExtWatchRule, bool, error) {
	now := sp.now()
	var notifySettings bool
	defer func() {
		if notifySettings {
			sp.notifyWatchSettingsChanged()
		}
	}()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	idx, cur := sp.watchByIDLocked(id)
	if idx < 0 {
		return nil, false, nil
	}
	cp := cur.clone()
	if spec.Name != nil {
		cp.Name = strings.TrimSpace(*spec.Name)
	}
	if spec.Filter != nil {
		f, re, err := normalizeWatchFilter(*spec.Filter)
		if err != nil {
			return nil, true, err
		}
		cp.Filter = f
		cp.compiledRe = re
	}
	if spec.Action != nil {
		act, err := normalizeWatchAction(*spec.Action)
		if err != nil {
			return nil, true, err
		}
		if cp.LinkedTimerID != "" && act != watchActionWake {
			return nil, true, fmt.Errorf("cannot change action of a watch with a linked timeout timer")
		}
		cp.Action = act
	}
	if spec.Target != nil {
		cp.Target = strings.TrimSpace(*spec.Target)
	}
	if spec.TargetThread != nil {
		t := strings.TrimSpace(*spec.TargetThread)
		if t == "" {
			t = mainThread
		}
		cp.TargetThread = t
	}
	if spec.Note != nil {
		cp.Note = strings.TrimSpace(*spec.Note)
	}
	if spec.Once != nil {
		cp.Once = *spec.Once
	}
	if spec.IncludeSelf != nil {
		cp.IncludeSelf = *spec.IncludeSelf
	}
	if spec.Enabled != nil {
		if *spec.Enabled && cp.LinkedTimerID != "" {
			_, tm := sp.timerByIDLocked(cp.LinkedTimerID)
			if tm == nil || !tm.Enabled {
				return nil, true, fmt.Errorf("cannot re-enable watch %s while linked timer %s is disabled; reschedule the timer instead", cp.ID, cp.LinkedTimerID)
			}
		}
		cp.Enabled = *spec.Enabled
	}
	if spec.Expires != nil {
		exp, err := parseWatchExpiry(*spec.Expires, spec.Timezone, spec.TZOffset, now)
		if err != nil {
			return nil, true, err
		}
		cp.ExpiresAt = exp
	}
	if spec.Semantic != nil {
		cp.Semantic = spec.Semantic
		cp.compiledDirectRe = compileDirectFilterRe(cp.Semantic)
		cp.compiledExactWants = compileExactFilterSet(cp.Semantic)
	}
	if spec.WakePolicy != nil {
		cp.WakePolicy = spec.WakePolicy
	}
	if err := validateV7SemanticRule(cp.Kind, cp.Name, cp.Action, &cp.Filter, &cp.Semantic); err != nil {
		return nil, true, err
	}
	if cp.Action == watchActionSemantic && cp.Kind == watchKindRule && isV7SemanticPayload(cp.Filter, cp.Semantic) &&
		(spec.Semantic != nil || (spec.Enabled != nil && *spec.Enabled)) &&
		sp.s != nil && sp.extHost() != nil && sp.extHost().smallModel != nil {
		cfg := parseWatchSemanticConfig(cp.Semantic)
		if cfg.ProviderID != "" {
			resolved, err := sp.extHost().smallModel.validateModelSelection(cfg.ProviderID, cfg.Model)
			if err != nil {
				return nil, true, err
			}
			if resolved != cfg.Model {
				cp.Semantic["model"] = resolved
			}
		}
	}
	if err := normalizeWatchWakePolicy(cp.WakePolicy, cp.Kind, cp.Action, cp.Filter, cp.Semantic, spec.WakePolicy != nil); err != nil {
		return nil, true, err
	}
	fb, err := semanticFallback(cp.Semantic)
	if err != nil {
		return nil, true, err
	}
	if cp.Action == watchActionSemantic && cp.Kind != watchKindRule && cp.Enabled && sp.resolveSemanticHookLocked(nil) == nil && fb == "" {
		return nil, true, errSemanticUnavailable
	}
	cp.UpdatedAt = now
	executionChanged := watchBatchExecutionPolicyChanged(cur, cp)
	cancelReason, cancelReplyKind := "", ""
	switch {
	case watchRuleExpiryPassed(cur, now) || watchRuleExpiryPassed(cp, now):
		cancelReason, cancelReplyKind = watchBatchCancelExpired, watchReplyCancelledExpired
	case spec.Enabled != nil && !*spec.Enabled:
		// A consumed once rule disables itself; only an explicit false update is a stop.
		cancelReason, cancelReplyKind = watchBatchCancelDisabled, watchReplyCancelledDisabled
	case executionChanged:
		cancelReason, cancelReplyKind = watchBatchCancelExecutionChanged, watchReplyCancelledChanged
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := writeWatchRule(tx, cp); err != nil {
		return nil, true, err
	}
	if cancelReason != "" {
		if err := cancelPendingWatchBatchesTx(tx, cp.ID, cancelReason, cancelReplyKind, now); err != nil {
			return nil, true, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, true, err
	}
	if cancelReason != "" {
		sp.watchBatchWake()
	}
	notifySettings = watchRuleUsesReactionCount(cur) || watchRuleUsesReactionCount(cp)
	sp.watches[idx] = cp
	sp.changed()
	return cp.clone(), true, nil
}

// addTimerDurable persists a timer atomically to SQLite and appends it to sp.st.Timers.
func (sp *Super) addTimerDurable(spec, thread, target, text, owner, zoneID string, next time.Time, wakeOn *WatchFilter, wakeRe *regexp.Regexp) (*Timer, error) {
	return sp.addTimerDurableWithTopic(spec, thread, target, text, owner, zoneID, next, wakeOn, wakeRe, "", "", "")
}

func (sp *Super) addTimerDurableWithTopic(spec, thread, target, text, owner, zoneID string, next time.Time, wakeOn *WatchFilter, wakeRe *regexp.Regexp, topic, title, larkRequest string) (*Timer, error) {
	now := sp.now()
	if thread == "" {
		thread = mainThread
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	prevSeq := sp.st.Seq
	t := &Timer{
		ID:        sp.st.nextID("m"),
		Spec:      spec,
		Thread:    thread,
		Target:    target,
		Topic:     cleanTopic(topic),
		Title:     orStr(cleanTimerTitle(title), autoTimerTitle(text)),
		Text:      text,
		NextRun:   next,
		Enabled:   true,
		Owner:     owner,
		Timezone:  zoneID,
		CreatedAt: now,
		WakeOn:    wakeOn,
		wakeOnRe:  wakeRe,

		LarkRequestTrigger: larkRequest,
	}
	tx, err := sp.db.Begin()
	if err != nil {
		sp.st.Seq = prevSeq
		return nil, err
	}
	defer tx.Rollback()
	if err := writeStateSeq(tx, sp.st.Seq); err != nil {
		sp.st.Seq = prevSeq
		return nil, err
	}
	if err := writeTimerRow(tx, t); err != nil {
		sp.st.Seq = prevSeq
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		sp.st.Seq = prevSeq
		return nil, err
	}
	sp.st.Timers = append(sp.st.Timers, t)
	sp.changed()
	out := *t
	if t.WakeOn != nil {
		wo := t.WakeOn.clone()
		out.WakeOn = &wo
	}
	return &out, nil
}

type replyWakePlan struct {
	spec     string
	next     time.Time
	zoneID   string
	thread   string
	target   string
	text     string
	wakeOn   WatchFilter
	wakeOnRe *regexp.Regexp

	larkRequest string // see Timer.LarkRequestTrigger
}

func prepareReplyWakePlan(extThread, timeoutRaw string, senders, keywords []string, regex, note, target, targetThread string, now time.Time) (*replyWakePlan, error) {
	hasExtra := len(senders) > 0 || len(keywords) > 0 || strings.TrimSpace(regex) != "" ||
		strings.TrimSpace(note) != "" || strings.TrimSpace(target) != "" || strings.TrimSpace(targetThread) != ""
	timeoutRaw = strings.TrimSpace(timeoutRaw)
	if timeoutRaw == "" {
		if hasExtra {
			return nil, fmt.Errorf("wake_timeout is required with wake_* options")
		}
		return nil, nil
	}
	if _, _, ok := channelOf(extThread); !ok {
		return nil, fmt.Errorf("wake_timeout only applies to extension conversations")
	}
	normSpec, err := normalizeOneShotSchedule(timeoutRaw)
	if err != nil {
		return nil, err
	}
	spec, next, zoneID, err := parseTimerSchedule(normSpec, "", "", nil, now)
	if err != nil {
		return nil, err
	}
	f := WatchFilter{
		Thread:   extThread,
		Senders:  senders,
		Keywords: keywords,
		Regex:    regex,
	}
	normFilter, re, err := normalizeWatchFilter(f)
	if err != nil {
		return nil, err
	}
	text := strings.TrimSpace(note)
	if text == "" {
		text = "等待外部回复超时（" + extThread + "）"
	}
	wakeThread := strings.TrimSpace(targetThread)
	if wakeThread == "" {
		wakeThread = mainThread
	}
	return &replyWakePlan{
		spec:     spec,
		next:     next,
		zoneID:   zoneID,
		thread:   wakeThread,
		target:   strings.TrimSpace(target),
		text:     text,
		wakeOn:   normFilter,
		wakeOnRe: re,
	}, nil
}
