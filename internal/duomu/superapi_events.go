package duomu

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ---------------------------------------------------------------- timers

type timerSummary struct {
	Total  int `json:"total"`
	Active int `json:"active"`
	Paused int `json:"paused"`
	Closed int `json:"closed"`
}

func summarizeTimers(ts []*Timer) timerSummary {
	var s timerSummary
	s.Total = len(ts)
	for _, t := range ts {
		switch {
		case !t.Enabled:
			s.Closed++
		case t.Paused:
			s.Paused++
		default:
			s.Active++
		}
	}
	return s
}

func (s *Server) superTimers(w http.ResponseWriter, r *http.Request) {
	allowWatches := s.canAccessWatches(r)
	sp := s.currentSuper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	ts := sp.st.Timers
	if !allowWatches {
		filtered := make([]*Timer, 0, len(ts))
		for _, t := range ts {
			if isWatchTimer(t) {
				continue
			}
			filtered = append(filtered, t)
		}
		ts = filtered
	}
	sorted := sortedTimers(ts)
	out := make([]Timer, len(sorted))
	for i, t := range sorted {
		// Timers saved before titles existed show the one derived from their text.
		// Historical timers created by the Router may still store legacy "collie"/"router"
		// as owner in SQLite; normalize for display without mutating stored records.
		out[i] = *t
		out[i].Title = t.displayTitle()
		out[i].Owner = displayRouterActor(t.Owner)
	}
	writeJSON(w, 200, map[string]any{"timers": out, "summary": summarizeTimers(sorted)})
}

func sortedTimers(ts []*Timer) []*Timer {
	out := make([]*Timer, 0, len(ts))
	for _, timer := range ts {
		if timer.DecisionID == "" {
			out = append(out, timer)
		}
	}
	bucket := func(t *Timer) int {
		if !t.Enabled {
			return 2
		}
		if t.Paused {
			return 1
		}
		return 0
	}
	pausedAt := func(t *Timer) time.Time {
		if t.PausedAt != nil && !t.PausedAt.IsZero() {
			return *t.PausedAt
		}
		return time.Time{}
	}
	endAt := func(t *Timer) time.Time {
		if t.LastRun != nil && !t.LastRun.IsZero() {
			return *t.LastRun
		}
		return t.NextRun
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		ba, bb := bucket(a), bucket(b)
		if ba != bb {
			return ba < bb
		}
		switch ba {
		case 0:
			if a.NextRun.IsZero() != b.NextRun.IsZero() {
				return !a.NextRun.IsZero()
			}
			if !a.NextRun.Equal(b.NextRun) {
				return a.NextRun.Before(b.NextRun)
			}
			return idNum(a.ID) < idNum(b.ID)
		case 1:
			pa, pb := pausedAt(a), pausedAt(b)
			if pa.IsZero() != pb.IsZero() {
				return !pa.IsZero()
			}
			if !pa.Equal(pb) {
				return pa.After(pb)
			}
			return idNum(a.ID) > idNum(b.ID)
		default:
			ta, tb := endAt(a), endAt(b)
			if ta.IsZero() != tb.IsZero() {
				return !ta.IsZero()
			}
			if !ta.Equal(tb) {
				return ta.After(tb)
			}
			return idNum(a.ID) > idNum(b.ID)
		}
	})
	return out
}

func parseTimerSchedule(spec, atRaw, tz string, offsetMin *int, now time.Time) (string, time.Time, string, error) {
	normSpec := strings.TrimSpace(spec)
	loc, zoneID, err := resolveTimerLocation(tz, offsetMin)
	if err != nil {
		return "", time.Time{}, "", err
	}
	f := strings.Fields(normSpec)
	atRaw = strings.TrimSpace(atRaw)
	if atRaw != "" {
		if len(f) < 2 || f[0] != "at" {
			return "", time.Time{}, "", fmt.Errorf("at timestamp is only valid for 'at' specs")
		}
		parsedAt, err := time.Parse(time.RFC3339, atRaw)
		if err != nil {
			return "", time.Time{}, "", fmt.Errorf("invalid at timestamp")
		}
		specRaw := strings.Join(f[1:], " ")
		if specTime, err := parseSpec(normSpec, now.In(loc)); err == nil && (strings.Contains(specRaw, "T") || strings.HasSuffix(specRaw, "Z") || strings.ContainsAny(specRaw[min(len(specRaw), 10):], "+-")) {
			if !specTime.Equal(parsedAt) {
				return "", time.Time{}, "", fmt.Errorf("at timestamp does not match spec %q", normSpec)
			}
			return normSpec, parsedAt, zoneID, nil
		}
		specWall, err := time.Parse("2006-01-02 15:04", specRaw)
		if err != nil || !sameWallClockMinute(parsedAt, specWall) {
			return "", time.Time{}, "", fmt.Errorf("at timestamp does not match spec %q", normSpec)
		}
		if strings.TrimSpace(tz) != "" || offsetMin != nil {
			if !sameWallClockMinute(parsedAt.In(loc), specWall) {
				return "", time.Time{}, "", fmt.Errorf("at time %q does not exist in %s", specRaw, loc)
			}
			parsedAt = parsedAt.In(loc)
		}
		return normSpec, parsedAt, zoneID, nil
	}
	next, err := parseSpec(normSpec, now.In(loc))
	if err != nil {
		return "", time.Time{}, "", err
	}
	if len(f) > 0 && (f[0] == "in" || f[0] == "every") {
		zoneID = ""
	}
	return normSpec, next, zoneID, nil
}

func shouldRecomputeTimerNext(t *Timer, spec string, next time.Time, hasExplicitTZ bool, zoneID string) bool {
	if spec != strings.TrimSpace(t.Spec) || !t.Enabled || t.NextRun.IsZero() {
		return true
	}
	if !hasExplicitTZ {
		return false
	}
	f := strings.Fields(spec)
	if len(f) == 0 {
		return false
	}
	switch f[0] {
	case "at":
		return !next.Equal(t.NextRun)
	case "daily", "weekdays", "weekly":
		if zoneID != t.Timezone {
			return true
		}
		_, oldOff := t.NextRun.Zone()
		_, newOff := next.Zone()
		return oldOff != newOff
	default:
		return false
	}
}

func (s *Server) superAddTimer(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	var body struct {
		Spec     string       `json:"spec"`
		At       string       `json:"at"`
		Text     string       `json:"text"`
		Thread   string       `json:"thread"`
		Target   string       `json:"target"`
		Topic    string       `json:"topic"`
		Title    string       `json:"title"`
		Owner    string       `json:"owner"`
		Timezone string       `json:"timezone"`
		TZOffset *int         `json:"tz_offset"`
		WakeOn   *WatchFilter `json:"wake_on"`
	}
	if !decode(w, r, &body) {
		return
	}
	owned, _ := s.ownerFeishuScope(r)
	if owned.OwnerRequest != "" {
		// Everyone else's assistant listens to the Feishu thread, so the main
		// chat runs it and answers the original request.
		body.Thread, body.Target = mainThread, ""
	}
	if !s.memberTurnMayUse(w, r, body.Thread) {
		return
	}
	spec, next, zoneID, err := parseTimerSchedule(body.Spec, body.At, body.Timezone, body.TZOffset, curSup.now())
	if err != nil || strings.TrimSpace(body.Text) == "" {
		msg := "text is required"
		if err != nil {
			msg = err.Error()
		}
		writeJSON(w, 400, map[string]any{"error": msg})
		return
	}
	var wakeOn *WatchFilter
	var wakeRe *regexp.Regexp
	owner := displayRouterActor(body.Owner)
	if body.WakeOn != nil {
		watchOwner, ok := s.authorizeWatch(w, r)
		if !ok {
			return
		}
		owner = displayRouterActor(watchOwner)
		if !isOneShotTimerSpec(spec) {
			writeJSON(w, 400, map[string]any{"error": "wake_on is only supported for one-shot timers (in <duration> or at <time>)"})
			return
		}
		norm, re, err := normalizeWatchFilter(*body.WakeOn)
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		wakeOn, wakeRe = &norm, re
	}
	actionScope := s.promiseActionScope(r)
	out, err := curSup.addTimerDurableWithTopic(spec, body.Thread, body.Target, body.Text, owner, zoneID, next, wakeOn, wakeRe, body.Topic, body.Title, owned.OwnerRequest)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	curSup.recordPromiseAction(actionScope, promiseActionTimer)
	writeJSON(w, 200, out)
}

func (s *Server) superUpdateTimer(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	id := r.PathValue("id")
	var body struct {
		Spec     *string       `json:"spec"`
		At       string        `json:"at"`
		Title    *string       `json:"title"`
		Text     *string       `json:"text"`
		Thread   *string       `json:"thread"`
		Target   *string       `json:"target"`
		Timezone string        `json:"timezone"`
		TZOffset *int          `json:"tz_offset"`
		WakeOn   *WatchFilter  `json:"wake_on"`
		IfMatch  *timerIfMatch `json:"if_match"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Text != nil && strings.TrimSpace(*body.Text) == "" {
		writeJSON(w, 400, map[string]any{"error": "text is required"})
		return
	}
	var (
		spec          string
		next          time.Time
		zoneID        string
		hasExplicitTZ = strings.TrimSpace(body.Timezone) != "" || body.TZOffset != nil || strings.TrimSpace(body.At) != ""
	)
	if body.Spec != nil {
		var err error
		spec, next, zoneID, err = parseTimerSchedule(*body.Spec, body.At, body.Timezone, body.TZOffset, curSup.now())
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
	} else if strings.TrimSpace(body.At) != "" {
		writeJSON(w, 400, map[string]any{"error": "spec is required with at"})
		return
	}
	watchOwner, watchStatus := s.watchCaller(r)
	if body.WakeOn != nil && watchStatus != http.StatusOK {
		writeWatchAuthError(w, watchStatus)
		return
	}
	var normWake *WatchFilter
	var wakeRe *regexp.Regexp
	if body.WakeOn != nil {
		norm, re, err := normalizeWatchFilter(*body.WakeOn)
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		normWake, wakeRe = &norm, re
	}
	if owned, _ := s.ownerFeishuScope(r); owned.OwnerRequest != "" && (body.Thread != nil || body.Target != nil || body.Text != nil || body.Title != nil) {
		// As in superAddTimer. Only a new schedule leaves it where it goes.
		thread, target := mainThread, ""
		body.Thread, body.Target = &thread, &target
	}
	turn, memberTurn := s.memberTurn(r)
	sp := curSup
	now := sp.now()
	sp.mu.Lock()
	for _, t := range sp.st.Timers {
		if t.ID == id && t.DecisionID == "" {
			if memberTurn && !turn.inTurn(orStr(deref(body.Thread), t.Thread)) {
				sp.mu.Unlock()
				refuseMemberTurn(w, errMemberTurnThread)
				return
			}
			if fields := body.IfMatch.changed(t); len(fields) > 0 {
				current := *t
				sp.mu.Unlock()
				writeTimerChanged(w, fields, current)
				return
			}
			nextSpec := t.Spec
			if body.Spec != nil {
				nextSpec = spec
			}
			hasWake := t.WakeOn != nil || normWake != nil || t.LinkedWatchID != ""
			if hasWake && watchStatus != http.StatusOK {
				sp.mu.Unlock()
				writeWatchAuthError(w, watchStatus)
				return
			}
			if hasWake && !isOneShotTimerSpec(nextSpec) {
				sp.mu.Unlock()
				writeJSON(w, 400, map[string]any{"error": "wake_on is only supported for one-shot timers (in <duration> or at <time>)"})
				return
			}
			cp := *t
			if hasWake && watchOwner != "" && normWake != nil {
				cp.Owner = displayRouterActor(watchOwner)
			}
			var linkedWatchIdx int = -1
			var linkedWatchCopy *ExtWatchRule
			if body.Spec != nil {
				if shouldRecomputeTimerNext(&cp, spec, next, hasExplicitTZ, zoneID) {
					cp.NextRun = next
					cp.Timezone = zoneID
				}
				cp.Spec = spec
				cp.Enabled = true
				if hasWake {
					cp.WakeGen++
					cp.CreatedAt = now
					if cp.LinkedWatchID != "" {
						if widx, wrule := sp.watchByIDLocked(cp.LinkedWatchID); widx >= 0 {
							wcp := wrule.clone()
							wcp.Enabled = true
							wcp.CreatedAt = now
							wcp.UpdatedAt = now
							wcp.ExpiresAt = cp.NextRun
							linkedWatchIdx = widx
							linkedWatchCopy = wcp
						}
					}
				}
			}
			if body.Thread != nil {
				if *body.Thread == "" {
					cp.Thread = mainThread
				} else {
					cp.Thread = *body.Thread
				}
			}
			if body.Target != nil {
				cp.Target = *body.Target
			}
			if body.Text != nil {
				if body.Title == nil {
					cp.Title = timerTitleAfterTextChange(cp.Title, cp.Text, *body.Text)
				}
				cp.Text = *body.Text
			}
			if body.Title != nil {
				// An empty title asks for one derived from the text again.
				cp.Title = orStr(cleanTimerTitle(*body.Title), autoTimerTitle(cp.Text))
			}
			if normWake != nil {
				cp.WakeOn = normWake
				cp.wakeOnRe = wakeRe
			}
			if linkedWatchCopy != nil {
				tx, err := sp.db.Begin()
				if err != nil {
					sp.mu.Unlock()
					writeJSON(w, 500, map[string]any{"error": err.Error()})
					return
				}
				if err := writeTimerRow(tx, &cp); err != nil {
					_ = tx.Rollback()
					sp.mu.Unlock()
					writeJSON(w, 500, map[string]any{"error": err.Error()})
					return
				}
				if err := writeWatchRule(tx, linkedWatchCopy); err != nil {
					_ = tx.Rollback()
					sp.mu.Unlock()
					writeJSON(w, 500, map[string]any{"error": err.Error()})
					return
				}
				if err := tx.Commit(); err != nil {
					_ = tx.Rollback()
					sp.mu.Unlock()
					writeJSON(w, 500, map[string]any{"error": err.Error()})
					return
				}
				sp.watches[linkedWatchIdx] = linkedWatchCopy
			} else if err := writeTimerRow(sp.db, &cp); err != nil {
				sp.mu.Unlock()
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
			*t = cp
			notifyReactionWatch := linkedWatchCopy != nil && watchRuleUsesReactionCount(linkedWatchCopy)
			if !notifyReactionWatch && cp.LinkedWatchID != "" {
				if _, w := sp.watchByIDLocked(cp.LinkedWatchID); watchRuleUsesReactionCount(w) {
					notifyReactionWatch = true
				}
			}
			sp.changed()
			out := *t
			out.Title = t.displayTitle()
			sp.mu.Unlock()
			if notifyReactionWatch {
				sp.notifyWatchSettingsChanged()
			}
			writeJSON(w, 200, &out)
			return
		}
	}
	sp.mu.Unlock()
	writeJSON(w, 404, map[string]any{"error": "no timer " + id})
}

func (s *Server) superPauseTimer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	_, watchStatus := s.watchCaller(r)
	sp := s.currentSuper()
	sp.mu.Lock()
	now := sp.now()
	for _, t := range sp.st.Timers {
		if t.ID == id && t.DecisionID == "" {
			if (t.WakeOn != nil || t.LinkedWatchID != "") && watchStatus != http.StatusOK {
				sp.mu.Unlock()
				writeWatchAuthError(w, watchStatus)
				return
			}
			if !t.Enabled {
				sp.mu.Unlock()
				writeJSON(w, 400, map[string]any{"error": "已关闭的定时无法暂停"})
				return
			}
			if t.Paused {
				out := *t
				out.Title = t.displayTitle()
				sp.mu.Unlock()
				writeJSON(w, 200, &out)
				return
			}
			cp := *t
			cp.Paused = true
			pausedAt := now
			cp.PausedAt = &pausedAt
			if sp.db != nil {
				if err := writeTimerRow(sp.db, &cp); err != nil {
					sp.mu.Unlock()
					writeJSON(w, 500, map[string]any{"error": err.Error()})
					return
				}
			}
			*t = cp
			notifyReactionWatch := false
			if cp.LinkedWatchID != "" {
				if _, wr := sp.watchByIDLocked(cp.LinkedWatchID); watchRuleUsesReactionCount(wr) {
					notifyReactionWatch = true
				}
			}
			sp.changed()
			out := *t
			out.Title = t.displayTitle()
			sp.mu.Unlock()
			if notifyReactionWatch {
				sp.notifyWatchSettingsChanged()
			}
			writeJSON(w, 200, &out)
			return
		}
	}
	sp.mu.Unlock()
	writeJSON(w, 404, map[string]any{"error": "no timer " + id})
}

func (s *Server) superResumeTimer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	_, watchStatus := s.watchCaller(r)
	sp := s.currentSuper()
	sp.mu.Lock()
	now := sp.now()
	for _, t := range sp.st.Timers {
		if t.ID == id && t.DecisionID == "" {
			if (t.WakeOn != nil || t.LinkedWatchID != "") && watchStatus != http.StatusOK {
				sp.mu.Unlock()
				writeWatchAuthError(w, watchStatus)
				return
			}
			if !t.Enabled {
				sp.mu.Unlock()
				writeJSON(w, 400, map[string]any{"error": "已关闭的定时无法恢复"})
				return
			}
			if !t.Paused {
				out := *t
				out.Title = t.displayTitle()
				sp.mu.Unlock()
				writeJSON(w, 200, &out)
				return
			}
			loc := t.location(now.Location())
			next, err := parseSpec(t.Spec, now.In(loc))
			if err != nil {
				sp.mu.Unlock()
				writeJSON(w, 400, map[string]any{"error": err.Error()})
				return
			}
			fields := strings.Fields(strings.TrimSpace(t.Spec))
			if len(fields) > 0 && fields[0] == "at" && !next.After(now) {
				sp.mu.Unlock()
				writeJSON(w, 400, map[string]any{"error": "原定时间已过，请编辑新时间后再恢复"})
				return
			}
			if next.IsZero() {
				sp.mu.Unlock()
				writeJSON(w, 400, map[string]any{"error": "无法计算下次触发时间"})
				return
			}
			cp := *t
			cp.Paused = false
			cp.PausedAt = nil
			cp.NextRun = next
			var linkedWatchIdx = -1
			var linkedWatchCopy *ExtWatchRule
			if cp.LinkedWatchID != "" {
				if widx, wrule := sp.watchByIDLocked(cp.LinkedWatchID); widx >= 0 && wrule.Enabled {
					wcp := wrule.clone()
					wcp.UpdatedAt = now
					wcp.ExpiresAt = cp.NextRun
					linkedWatchIdx = widx
					linkedWatchCopy = wcp
				}
			}
			if sp.db != nil {
				if linkedWatchCopy != nil {
					tx, err := sp.db.Begin()
					if err != nil {
						sp.mu.Unlock()
						writeJSON(w, 500, map[string]any{"error": err.Error()})
						return
					}
					if err := writeTimerRow(tx, &cp); err != nil {
						_ = tx.Rollback()
						sp.mu.Unlock()
						writeJSON(w, 500, map[string]any{"error": err.Error()})
						return
					}
					if err := writeWatchRule(tx, linkedWatchCopy); err != nil {
						_ = tx.Rollback()
						sp.mu.Unlock()
						writeJSON(w, 500, map[string]any{"error": err.Error()})
						return
					}
					if err := tx.Commit(); err != nil {
						_ = tx.Rollback()
						sp.mu.Unlock()
						writeJSON(w, 500, map[string]any{"error": err.Error()})
						return
					}
					sp.watches[linkedWatchIdx] = linkedWatchCopy
				} else if err := writeTimerRow(sp.db, &cp); err != nil {
					sp.mu.Unlock()
					writeJSON(w, 500, map[string]any{"error": err.Error()})
					return
				}
			} else if linkedWatchCopy != nil {
				sp.watches[linkedWatchIdx] = linkedWatchCopy
			}
			*t = cp
			notifyReactionWatch := linkedWatchCopy != nil && watchRuleUsesReactionCount(linkedWatchCopy)
			if !notifyReactionWatch && cp.LinkedWatchID != "" {
				if _, wr := sp.watchByIDLocked(cp.LinkedWatchID); watchRuleUsesReactionCount(wr) {
					notifyReactionWatch = true
				}
			}
			sp.changed()
			out := *t
			out.Title = t.displayTitle()
			sp.mu.Unlock()
			if notifyReactionWatch {
				sp.notifyWatchSettingsChanged()
			}
			writeJSON(w, 200, &out)
			return
		}
	}
	sp.mu.Unlock()
	writeJSON(w, 404, map[string]any{"error": "no timer " + id})
}

func (s *Server) superDeleteTimer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	_, watchStatus := s.watchCaller(r)
	sp := s.currentSuper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for i, t := range sp.st.Timers {
		if t.ID == id && t.DecisionID == "" {
			if (t.WakeOn != nil || t.LinkedWatchID != "") && watchStatus != http.StatusOK {
				writeWatchAuthError(w, watchStatus)
				return
			}
			linkedWatchID := t.LinkedWatchID
			tx, err := sp.db.Begin()
			if err != nil {
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
			if err := deleteTimerRow(tx, id); err != nil {
				_ = tx.Rollback()
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
			if err := deleteTimerRunsTx(tx, id); err != nil {
				_ = tx.Rollback()
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
			if linkedWatchID != "" {
				if err := deleteWatchRuleRow(tx, linkedWatchID); err != nil {
					_ = tx.Rollback()
					writeJSON(w, 500, map[string]any{"error": err.Error()})
					return
				}
			}
			if err := tx.Commit(); err != nil {
				_ = tx.Rollback()
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
			sp.st.Timers = append(sp.st.Timers[:i], sp.st.Timers[i+1:]...)
			sp.deletedTimers = append(sp.deletedTimers, id)
			notifyReactionWatch := false
			if linkedWatchID != "" {
				if widx, w := sp.watchByIDLocked(linkedWatchID); widx >= 0 {
					notifyReactionWatch = watchRuleUsesReactionCount(w)
					sp.watches = append(sp.watches[:widx], sp.watches[widx+1:]...)
				}
			}
			sp.changed()
			if notifyReactionWatch {
				go sp.notifyWatchSettingsChanged()
			}
			writeJSON(w, 200, map[string]any{"ok": true})
			return
		}
	}
	writeJSON(w, 404, map[string]any{"error": "no timer " + id})
}

// ---------------------------------------------------------------- webhooks

// webhook ingests external events (GitHub, Feishu/Lark, anything that can
// POST JSON). It acknowledges the stored event; delivery happens in the inbox.
func (s *Server) webhook(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	want := s.hookKey()
	if subtle.ConstantTimeCompare([]byte(key), []byte(want)) != 1 && !s.authed(r) {
		writeJSON(w, 401, map[string]any{"error": "bad hook key"})
		return
	}
	src := strings.ToLower(r.PathValue("source"))
	if !nameRe.MatchString(src) {
		writeJSON(w, 400, map[string]any{"error": "bad source name"})
		return
	}
	raw, _ := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	var payload map[string]any
	json.Unmarshal(raw, &payload)

	// Feishu/Lark URL verification handshake.
	if payload["type"] == "url_verification" {
		writeJSON(w, 200, map[string]any{"challenge": payload["challenge"]})
		return
	}

	thread, from, text, idem := genericEvent(src, payload, raw, r)
	switch {
	case r.Header.Get("X-GitHub-Event") != "":
		thread, from, text = githubEvent(r.Header.Get("X-GitHub-Event"), payload)
		idem = r.Header.Get("X-GitHub-Delivery")
	case payload["header"] != nil && payload["event"] != nil:
		thread, from, text, idem = feishuEvent(payload)
	}
	if text == "" {
		writeJSON(w, 202, map[string]any{"ok": true, "ignored": "empty event"})
		return
	}
	s.acceptWebhook(w, src, thread, from, text, idem)
}

func (s *Server) acceptWebhook(w http.ResponseWriter, src, thread, from, text, idem string) {
	t, err := s.currentSuper().ingestDurable("webhook:"+src, thread, from, text, idem, "", "")
	writeWebhookReceipt(w, t, err)
}

func writeWebhookReceipt(w http.ResponseWriter, t *Trigger, err error) {
	if err != nil {
		queuedWriteError(w, err)
		return
	}
	res := map[string]any{"ok": true}
	if t != nil {
		res["trigger"], res["action"] = t.ID, t.Action
	} else {
		res["duplicate"] = true
	}
	writeJSON(w, 202, res)
}

func queuedWriteError(w http.ResponseWriter, err error) {
	log.Printf("save queued event: %v", err)
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "could not save queued event", "code": "queue_write_failed"})
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return fmt.Sprintf("%.0f", x)
	}
	return ""
}

func dig(m map[string]any, path ...string) any {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[p]
	}
	return cur
}

func genericEvent(src string, p map[string]any, raw []byte, r *http.Request) (thread, from, text, idem string) {
	thread = getDualHeader(r.Header, "X-Duomu-Thread")
	if thread == "" {
		thread = str(p["thread"])
	}
	if thread == "" {
		thread = src
	}
	if !strings.Contains(thread, ":") {
		thread = src + ":" + thread
	}
	from = str(p["from"])
	text = str(p["text"])
	if text == "" {
		text = clip(string(raw), 4000)
	}
	idem = r.Header.Get("X-Idempotency-Key")
	if idem == "" {
		idem = str(p["id"])
	}
	return
}

// githubEvent formats manually configured hooks. The managed route filters by
// repository, action and verified reviewer before formatting the delivery.
func githubEvent(kind string, p map[string]any) (thread, from, text string) {
	repo := str(dig(p, "repository", "full_name"))
	num := str(dig(p, "issue", "number"))
	if num == "" {
		num = str(dig(p, "pull_request", "number"))
	}
	if num == "" {
		num = str(p["number"])
	}
	thread = "github:" + repo
	if num != "" {
		thread += "#" + num
	}
	from = str(dig(p, "sender", "login"))
	title := str(dig(p, "issue", "title"))
	if title == "" {
		title = str(dig(p, "pull_request", "title"))
	}
	body := str(dig(p, "comment", "body"))
	if body == "" {
		body = str(dig(p, "review", "body"))
	}
	if body == "" {
		body = str(dig(p, "issue", "body"))
	}
	if body == "" {
		body = str(dig(p, "pull_request", "body"))
	}
	url := str(dig(p, "comment", "html_url"))
	if url == "" {
		url = str(dig(p, "issue", "html_url"))
	}
	if url == "" {
		url = str(dig(p, "pull_request", "html_url"))
	}
	if kind == "check_run" || kind == "workflow_run" || kind == "check_suite" {
		name := str(dig(p, kind, "name"))
		concl := str(dig(p, kind, "conclusion"))
		branch := str(dig(p, kind, "head_branch"))
		url = str(dig(p, kind, "html_url"))
		if concl == "" {
			return thread, from, ""
		}
		return thread, from, fmt.Sprintf("GitHub %s %q on %s: %s\n%s", kind, name, branch, concl, url)
	}
	text = fmt.Sprintf("GitHub %s/%s on %s: %s\n%s\n%s", kind, str(p["action"]), thread, title, clip(body, 2500), url)
	return thread, from, strings.TrimSpace(text)
}

func feishuEvent(p map[string]any) (thread, from, text, idem string) {
	idem = str(dig(p, "header", "event_id"))
	msg, _ := dig(p, "event", "message").(map[string]any)
	if msg == nil {
		return "feishu:events", "", clip(fmt.Sprint(p["event"]), 2000), idem
	}
	chat := str(msg["chat_id"])
	root := str(msg["root_id"])
	if root == "" {
		root = str(msg["message_id"])
	}
	thread = "feishu:" + chat + ":" + root
	from = str(dig(p, "event", "sender", "sender_id", "open_id"))
	var content struct {
		Text string `json:"text"`
	}
	json.Unmarshal([]byte(str(msg["content"])), &content)
	text = content.Text
	if text == "" {
		text = "[" + str(msg["message_type"]) + " message]"
	}
	return thread, from, "Feishu message in " + chat + ":\n" + text, idem
}

// machineByName accepts a machine id or its display name ("" or "hub" = the
// hub's own machine).
