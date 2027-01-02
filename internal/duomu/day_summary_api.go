package duomu

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	daySummarySmallModelHref = "#/auto/hooks/ext/small-model"
	daySummaryChoiceHref     = "#/wb/_/settings"
)

var daySummaryReasons = map[string]map[string]string{
	"zh": {
		"unconfigured": "配置小模型后，可自动写简报",
		"no_model":     "选一个小模型，可自动写简报",
		"auth":         "小模型密钥失效或没有权限",
		"balance":      "小模型余额不足",
		"model":        "找不到配置的小模型",
		"rate":         "小模型限流或额度已用完",
		"timeout":      "小模型响应超时",
		"network":      "连不上小模型服务",
		"offline":      "运行小模型的电脑离线",
		"service":      "小模型服务出错",
		"reply":        "小模型返回的内容用不了",
		"other":        "小模型调用失败",
		"final":        "这天的简报已定稿或不在今天",
		"too_soon":     "刚更新过，稍后再试",
		"too_many":     "今天手动更新已达上限",
		"read_only":    "这台电脑当前只读，请到主服更新",
	},
	"en": {
		"unconfigured": "Set up a small model to get written briefs",
		"no_model":     "Choose a small model to get written briefs",
		"auth":         "The small model's key is invalid or lacks access",
		"balance":      "The small model account is out of balance",
		"model":        "The configured small model was not found",
		"rate":         "The small model is rate-limited or out of quota",
		"timeout":      "The small model timed out",
		"network":      "Can't reach the small model service",
		"offline":      "The computer running the small model is offline",
		"service":      "The small model service had an error",
		"reply":        "The small model's reply was unusable",
		"other":        "The small model call failed",
		"final":        "This brief is final or isn't today's",
		"too_soon":     "Just updated. Try again shortly",
		"too_many":     "Today's manual update limit is reached",
		"read_only":    "This hub is read-only. Update from the primary",
	},
}

type daySummaryNoticeView struct {
	Kind string `json:"kind"` // unconfigured | failed
	Code string `json:"code"`
	Text string `json:"text"`
	Href string `json:"href"`
}

type daySummaryView struct {
	Date        string                `json:"date"`
	State       string                `json:"state"` // none | writing | ready | final | quiet | unconfigured | failed
	Summary     *daySummaryText       `json:"summary"`
	FinalizedAt *time.Time            `json:"finalized_at"`
	Notice      *daySummaryNoticeView `json:"notice"`
	CanRefresh  bool                  `json:"can_refresh"`
}

// daySummaryState reads a day as the page shows it. code says why the state is
// unconfigured or failed.
func (sp *Super) daySummaryState(row *daySummaryRow, model daySummaryModel, now time.Time) (state, code string) {
	d := &sp.daySummary
	d.mu.Lock()
	writing := d.writing == row.Date || d.manual == row.Date
	d.mu.Unlock()
	writing = writing && sp.checkRouterWritable() == nil // a request left on a hub that stepped down never runs
	today := daySummaryDayAt(now)
	open := row.Date == today.date || row.Date == today.previous().date
	switch {
	case writing:
		return "writing", ""
	case !row.FinalizedAt.IsZero() && row.Summary == nil:
		return "quiet", ""
	case !row.FinalizedAt.IsZero():
		return "final", ""
	case open && model.missing != "":
		return "unconfigured", model.missing
	case open && row.Attempt.failure(model.configuration) != "":
		return "failed", row.Attempt.failure(model.configuration)
	case row.Summary != nil:
		return "ready", ""
	}
	return "none", ""
}

func (sp *Super) daySummaryView(ctx context.Context, day daySummaryDay, lang string) (daySummaryView, error) {
	row, err := sp.loadDaySummary(ctx, day.date)
	if err != nil {
		return daySummaryView{}, err
	}
	now, model := sp.now(), sp.s.daySummaryModel()
	state, code := sp.daySummaryState(row, model, now)
	v := daySummaryView{Date: row.Date, State: state, Summary: row.Summary,
		CanRefresh: row.FinalizedAt.IsZero() && day.date == daySummaryDayAt(now).date && model.missing == ""}
	if !row.FinalizedAt.IsZero() {
		v.FinalizedAt = &row.FinalizedAt
	}
	if v.Summary != nil {
		if v.FinalizedAt == nil { // a final one has them stored
			v.Summary = v.Summary.withDecisions(sp.daySummaryDecisions(day))
		}
		for i := range v.Summary.Points {
			v.Summary.Points[i].Href = sp.daySummaryHref(v.Summary.Points[i].Href)
		}
	}
	if code != "" && !sp.loadDaySummaryNotice().hides(state, code, model.configuration, now) {
		reason, href := code, daySummarySmallModelHref
		if code == "no_model" {
			href = daySummaryChoiceHref
		} else if state == "unconfigured" {
			reason = state
		}
		v.Notice = &daySummaryNoticeView{Kind: state, Code: code, Text: daySummaryReasons[lang][reason], Href: href}
	}
	return v, nil
}

// daySummaryHref follows a task that was archived after the summary named it.
func (sp *Super) daySummaryHref(href string) string {
	raw, ok := strings.CutPrefix(href, wbTaskMemoryLink(""))
	if !ok {
		return href
	}
	path, err := url.QueryUnescape(raw)
	if err != nil || !validTaskPath(path) || !taskArchivedOnDisk(sp.memDir(), path) {
		return href
	}
	return wbTaskMemoryLink(taskArchivePath(path))
}

func (s *Server) daySummaryDay(w http.ResponseWriter, date string) (daySummaryDay, bool) {
	at, err := time.ParseInLocation(daySummaryDateLayout, date, s.currentSuper().now().Location())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "date must be YYYY-MM-DD"})
		return daySummaryDay{}, false
	}
	return daySummaryDate(at), true
}

func (s *Server) writeDaySummaryView(w http.ResponseWriter, r *http.Request, status int, day daySummaryDay, lang string) {
	v, err := s.currentSuper().daySummaryView(r.Context(), day, lang)
	if err != nil {
		s.failDaySummary(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, v)
}

func (s *Server) failDaySummary(w http.ResponseWriter, err error) {
	log.Printf("day summary: %v", err)
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "无法读取简报"})
}

func (s *Server) wbDaySummary(w http.ResponseWriter, r *http.Request) {
	extHost := s.currentExt()
	day, ok := s.daySummaryDay(w, r.URL.Query().Get("date"))
	if !ok {
		return
	}
	lang := daySummaryLangOf(r.URL.Query().Get("lang"))
	// The language lives in the browser; automatic writes use the last one seen.
	if s.currentSuper().checkRouterWritable() == nil && extHost.store.kv(daySummaryLangKV) != lang {
		extHost.store.setKV(daySummaryLangKV, lang)
	}
	s.writeDaySummaryView(w, r, http.StatusOK, day, lang)
}

type daySummaryRequest struct {
	Date string `json:"date"`
	Lang string `json:"lang"`
	Kind string `json:"kind"`
}

// wbDaySummaryRefresh queues one manual write for the next tick. Manual writes
// have their own limits, so they never use up the automatic ones.
func (s *Server) wbDaySummaryRefresh(w http.ResponseWriter, r *http.Request) {
	var body daySummaryRequest
	if !decode(w, r, &body) {
		return
	}
	day, ok := s.daySummaryDay(w, body.Date)
	if !ok {
		return
	}
	lang := daySummaryLangOf(body.Lang)
	refuse := func(status int, code, reason string) {
		writeJSON(w, status, map[string]any{"code": code, "error": daySummaryReasons[lang][reason]})
	}
	sp := s.currentSuper()
	if sp.checkRouterWritable() != nil {
		refuse(http.StatusConflict, "read_only", "read_only")
		return
	}
	now, model := sp.now(), s.daySummaryModel()
	row, err := sp.loadDaySummary(r.Context(), day.date)
	if err != nil {
		s.failDaySummary(w, err)
		return
	}
	state, _ := sp.daySummaryState(row, model, now)
	switch {
	case day.date != daySummaryDayAt(now).date || !row.FinalizedAt.IsZero():
		refuse(http.StatusConflict, "final", "final")
		return
	case model.missing != "":
		refuse(http.StatusConflict, "unconfigured", "unconfigured")
		return
	case state == "writing":
		s.writeDaySummaryView(w, r, http.StatusAccepted, day, lang)
		return
	}
	s.currentExt().store.setKV(daySummaryLangKV, lang)
	items, err := sp.daySummaryItems(r.Context(), day)
	if err != nil {
		s.failDaySummary(w, err)
		return
	}
	if !daySummaryNews(items, row.coveredTo()) && (row.Summary == nil || row.Summary.Lang == lang) {
		s.writeDaySummaryView(w, r, http.StatusOK, day, lang)
		return
	}
	if row.Manual >= daySummaryMaxManual {
		refuse(http.StatusTooManyRequests, "too_soon", "too_many")
		return
	}
	last := row.ManualAt
	if row.coveredTo().After(last) {
		last = row.coveredTo()
	}
	if now.Sub(last) < daySummaryManualGap || row.Attempt.running(now) {
		refuse(http.StatusTooManyRequests, "too_soon", "too_soon")
		return
	}
	sp.daySummary.mu.Lock()
	sp.daySummary.manual, sp.daySummary.asked = day.date, now
	sp.daySummary.mu.Unlock()
	s.writeDaySummaryView(w, r, http.StatusAccepted, day, lang)
}

type daySummaryOption struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Models []string `json:"models"`
}

type daySummaryModelView struct {
	daySummaryChoice
	State     string             `json:"state"` // unset | ready | unavailable
	Code      string             `json:"code"`  // why it is not ready, as in a notice
	Providers []daySummaryOption `json:"providers"`
}

func (s *Server) daySummaryModelView() daySummaryModelView {
	v := daySummaryModelView{daySummaryChoice: s.currentSuper().daySummaryChoice(), State: "ready", Code: s.daySummaryModel().missing, Providers: []daySummaryOption{}}
	switch {
	case v.daySummaryChoice == (daySummaryChoice{}):
		v.State = "unset"
	case v.Code != "":
		v.State = "unavailable"
	}
	for _, p := range s.currentExt().smallModel.listProviders() {
		if p.HasAPIKey && len(p.Models) > 0 {
			v.Providers = append(v.Providers, daySummaryOption{p.ID, p.Name, p.Models})
		}
	}
	return v
}

func (s *Server) wbDaySummaryModel(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.daySummaryModelView())
}

// wbDaySummarySetModel saves the choice; both fields empty clears it.
func (s *Server) wbDaySummarySetModel(w http.ResponseWriter, r *http.Request) {
	var choice daySummaryChoice
	if !decode(w, r, &choice) {
		return
	}
	offered := slices.ContainsFunc(s.daySummaryModelView().Providers, func(p daySummaryOption) bool {
		return p.ID == choice.ProviderID && slices.Contains(p.Models, choice.Model)
	})
	if choice != (daySummaryChoice{}) && !offered {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "所选模型不可用，请重新选择"})
		return
	}
	raw, err := json.Marshal(choice)
	if err == nil {
		err = s.currentExt().store.writeKV(daySummaryModelKV, string(raw))
	}
	if err != nil {
		log.Printf("day summary: save the chosen model: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "保存失败"})
		return
	}
	s.currentSuper().daySummaryChanged()
	writeJSON(w, http.StatusOK, s.daySummaryModelView())
}

func (s *Server) wbDaySummaryDismiss(w http.ResponseWriter, r *http.Request) {
	var body daySummaryRequest
	if !decode(w, r, &body) {
		return
	}
	day, ok := s.daySummaryDay(w, body.Date)
	if !ok {
		return
	}
	sp := s.currentSuper()
	row, err := sp.loadDaySummary(r.Context(), day.date)
	if err != nil {
		s.failDaySummary(w, err)
		return
	}
	now, model := sp.now(), s.daySummaryModel()
	state, code := sp.daySummaryState(row, model, now)
	notice := sp.loadDaySummaryNotice()
	if code != "" && state == body.Kind && !notice.hides(state, code, model.configuration, now) {
		notice.dismiss(state, code, model.configuration, now)
		if err := sp.saveDaySummaryNotice(notice); err != nil {
			s.failDaySummary(w, err)
			return
		}
		sp.daySummaryChanged()
	}
	s.writeDaySummaryView(w, r, http.StatusOK, day, daySummaryLangOf(body.Lang))
}
