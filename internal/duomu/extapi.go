package duomu

import (
	"context"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
	"github.com/skip2/go-qrcode"
)

const (
	extActionsLegacy = "GET /api/ext-actions"
	extDoLegacy      = "POST /api/ext/{id}/do"
)

// Extension and inbox API routes and extension settings handlers.

func (s *Server) extRoutes(mux *http.ServeMux) {
	auth := func(h http.HandlerFunc) http.Handler {
		return s.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if s.ext == nil {
				writeJSON(w, 404, map[string]any{"error": "extensions run on the hub"})
				return
			}
			h(w, r)
		}))
	}
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, auth(h)) }
	api("GET /api/ext", s.extList)
	api("GET /api/ext/header-status", s.extHeaderStatus)
	api("POST /api/ext/settings", s.extSaveSettings)
	api("POST /api/ext/{id}", s.extConfigure)
	api("POST /api/ext/{id}/login", s.extLogin)
	api("POST /api/ext/{id}/login-avatar", s.extLoginWithAvatar)
	api("DELETE /api/ext/{id}/login-avatar/{step}", s.extCancelLoginAvatar)
	mux.HandleFunc("GET "+signupAvatarPath+"{token}/avatar.jpg", s.serveSignupAvatar)
	api("POST /api/ext/{id}/logout", s.extLogout)
	api("POST /api/ext/{id}/bot-profile", s.extBotProfile)
	api("POST /api/ext/{id}/bot-remove", s.extBotRemove)
	api("GET /api/ext/{id}/bot-avatar/{bot}", s.extBotAvatar)
	api("GET /api/ext/lark-bot/personal", s.larkBotPersonal)
	api("POST /api/ext/lark-bot/personal", s.larkBotPersonal)
	api("GET /api/ext/lark-bot/agent", s.larkBotAgent)
	api("POST /api/ext/lark-bot/agent", s.larkBotAgent)
	api("GET /api/ext/{id}/icon", s.extIcon)
	api("GET /api/ext/{id}/avatar", s.extAvatar)
	api("POST /api/ext/{id}/avatar", s.extSetAvatar)
	api("DELETE /api/ext/{id}/avatar", s.extClearAvatar)
	api(extActionsLegacy, s.extActions)
	api("GET /api/super/ext-actions", s.extActions)
	api("GET /api/ext-markets", s.extMarkets)
	api("POST /api/ext-markets", s.extAddMarket)
	api("POST /api/ext-markets/check", s.extCheckMarkets)
	api("POST /api/ext-markets/remove", s.extRemoveMarket)
	api("POST /api/ext-markets/state", s.extMarketState)
	api("POST /api/ext-markets/install", s.extInstall)
	api("POST /api/ext-markets/update-all", s.extUpdateAll)
	api("POST /api/ext-markets/auto-update", s.extAutoUpdate)
	api("POST /api/ext/{id}/uninstall", s.extUninstall)
	// Under /api/super/ so a node's own device token may fetch packages.
	api("GET /api/super/ext-pkg/{id}/{version}/{path...}", s.extPackageFile)
	api(extDoLegacy, s.extDo)
	extDo := auth(s.extDo)
	mux.HandleFunc("POST /api/super/ext/{id}/do", func(w http.ResponseWriter, r *http.Request) {
		// The ordinary node CLI can create and poll its own drafts.
		if r.PathValue("id") == larkxID && s.ext != nil && s.sup != nil {
			_, device := s.identity(r)
			if device != nil && device.Kind == "machine" {
				if _, bound, _ := s.boundCaller(r); !bound && !s.sup.isLegacyMachineRouter(r.Context(), device.ID, requestPane(r)) {
					s.extDoForMachine(w, r, device.ID)
					return
				}
			}
		}
		extDo.ServeHTTP(w, r)
	})
	api("GET /api/inbox", s.inboxList)
	api("POST /api/inbox/channel/{ext}/{op}", s.inboxItemChannel)
	api("GET /api/inbox/search", s.inboxSearch)
	api("GET /api/inbox/conv", s.inboxConv)
	api("POST /api/inbox/conv/open", s.inboxConv)
	api("GET /api/inbox/lark-thread", s.inboxLarkThread)
	api("POST /api/inbox/lark-doc", s.inboxLarkDoc)
	api("POST /api/inbox/lark-action", s.inboxLarkAction)
	api("GET /api/inbox/media", s.inboxMedia)
	api("POST /api/inbox/action", s.inboxAction)
	api("POST /api/inbox/conv", s.inboxSetConv)
	api("POST /api/inbox/read", s.inboxRead)
	api("POST /api/inbox/read-all", s.inboxRead)
	api("POST /api/inbox/read-through", s.inboxReadThrough)
	api("POST /api/inbox/read-seen", s.inboxReadSeen)
	api("POST /api/inbox/pin", s.inboxPin)
	api("POST /api/inbox/reply", s.inboxReply)
	api("POST /api/inbox/draft", s.inboxDraftStart)
	api("GET /api/inbox/draft", s.inboxDraftGet)
	api("GET /api/inbox/reminder", s.inboxReminderDraft)
	api("POST /api/inbox/reminder", s.inboxReminderEdit)
	api("GET /api/inbox/reminders", s.inboxReminderDrafts)
	api("GET /api/inbox/avatar", s.inboxAvatar)
	api("GET /api/ext/badge", s.extBadge)
	s.smallModelRoutes(api)
}

type extMachineView struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	OS     string   `json:"os,omitempty"`
	Agents []string `json:"agents"`
	Local  bool     `json:"local"`
	Online bool     `json:"online"`
}

// extMachineViews is the shared, non-sensitive shape for every computer picker.
func (s *Server) extMachineViews() []extMachineView {
	var out []extMachineView
	for _, m := range s.herdr.Machines() {
		id := m.ID
		if m.Local {
			id = ""
		}
		out = append(out, extMachineView{ID: id, Name: m.Name, OS: m.OS, Agents: m.Agents, Local: m.Local, Online: m.Online || m.Local})
	}
	return out
}

func (s *Server) extList(w http.ResponseWriter, r *http.Request) {
	sup := s.currentSuper()
	sup.mu.Lock()
	set := sup.st.Settings
	sup.mu.Unlock()
	writeExtView(w, r, map[string]any{
		"extensions": s.ext.views(), "machines": s.extMachineViews(),
		"webhook_cleanup": s.ext.gitHubWebhookFailures(""),
		"trigger":         set.ExtTrigger, "footer": set.ExtFooter, "footer_color": set.ExtFooterColor,
		"badge_app": set.ExtBadgeApp, "badge_name": set.ExtBadgeName,
		"other_trigger_enabled": set.ExtOtherTriggerEnabled, "other_trigger": set.ExtOtherTrigger,
		"working_reaction": set.ExtWorkingReaction,
		"default_trigger":  defaultTrigger, "default_other_trigger": defaultOtherTrigger,
		"default_working_reaction": defaultWorkingReaction, "default_footer": defaultFooter,
	})
}

func (s *Server) extHeaderStatus(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	fresh := q.Get("fresh") == "1" || (q.Has("fresh") && q.Get("fresh") == "")
	slots := s.ext.headerStatuses(r.Context(), strings.TrimSpace(q.Get("model")), fresh)
	if q.Has("fresh") {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"slots": slots})
		return
	}
	writeExtView(w, r, map[string]any{"slots": slots})
}

func (s *Server) extSaveSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Trigger             *string `json:"trigger"`
		OtherTriggerEnabled *bool   `json:"other_trigger_enabled"`
		OtherTrigger        *string `json:"other_trigger"`
		WorkingReaction     *string `json:"working_reaction"`
		Footer              *string `json:"footer"`
		FooterColor         *string `json:"footer_color"`
		BadgeApp            *string `json:"badge_app"` // "" turns 角标发送 off
	}
	if !decode(w, r, &body) {
		return
	}
	sp := s.sup
	var badge extproto.BadgeBot
	if body.BadgeApp != nil {
		var err error
		if badge, err = s.ext.pickBadgeApp(r.Context(), strings.TrimSpace(*body.BadgeApp)); err != nil {
			writeBadgeError(w, err)
			return
		}
	}
	sp.mu.Lock()
	next := sp.st.Settings
	if body.Trigger != nil {
		t := strings.TrimSpace(*body.Trigger)
		if t != "" && triggerWord(t) != t {
			sp.mu.Unlock()
			writeJSON(w, 400, map[string]any{"error": "触发词不能有空格，最长 16 个字"})
			return
		}
		next.ExtTrigger = t
	}
	if body.OtherTrigger != nil {
		t := strings.TrimSpace(*body.OtherTrigger)
		if t != "" && triggerWord(t) != t {
			sp.mu.Unlock()
			writeJSON(w, 400, map[string]any{"error": "他人唤起词不能有空格，最长 16 个字"})
			return
		}
		next.ExtOtherTrigger = t
	}
	if body.OtherTriggerEnabled != nil {
		next.ExtOtherTriggerEnabled = *body.OtherTriggerEnabled
	}
	if body.WorkingReaction != nil {
		r := strings.TrimSpace(*body.WorkingReaction)
		if r != "" && !validWorkingReaction(r) {
			sp.mu.Unlock()
			writeJSON(w, 400, map[string]any{"error": "回应表情 key 只能包含字母、数字和下划线，最长 64 位"})
			return
		}
		next.ExtWorkingReaction = r
	}
	if next.ExtOtherTriggerEnabled && otherTriggerWord(next.ExtOtherTrigger, next.ExtTrigger) == "" {
		sp.mu.Unlock()
		writeJSON(w, 400, map[string]any{"error": "他人唤起词不能与触发词相同，也不能以触发词加冒号开头"})
		return
	}
	if body.Footer != nil {
		next.ExtFooter = strings.TrimSpace(clip(*body.Footer, 200))
	}
	if body.FooterColor != nil {
		if *body.FooterColor != footerColorDefault && *body.FooterColor != footerColorRainbow {
			sp.mu.Unlock()
			writeJSON(w, 400, map[string]any{"error": "没有这个回复尾标颜色"})
			return
		}
		next.ExtFooterColor = *body.FooterColor
	}
	if body.BadgeApp != nil {
		next.ExtBadgeApp, next.ExtBadgeName = badge.App, badge.Name
	}
	recolored := next.ExtFooterColor != sp.st.Settings.ExtFooterColor
	sp.st.Settings = next
	set := next
	sp.changed()
	sp.mu.Unlock()
	if body.Trigger != nil || body.OtherTriggerEnabled != nil || body.OtherTrigger != nil || body.WorkingReaction != nil {
		s.ext.pushSettings()
	}
	if recolored {
		s.ext.pushFooterColor()
	}
	writeJSON(w, 200, map[string]any{"trigger": set.ExtTrigger, "other_trigger_enabled": set.ExtOtherTriggerEnabled, "other_trigger": set.ExtOtherTrigger, "working_reaction": set.ExtWorkingReaction, "footer": set.ExtFooter, "footer_color": set.ExtFooterColor, "badge_app": set.ExtBadgeApp, "badge_name": set.ExtBadgeName})
}

func (s *Server) extConfigure(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled       *bool          `json:"enabled"`
		Machine       *string        `json:"machine"`
		Config        map[string]any `json:"config"`
		MergeConfig   bool           `json:"merge_config"`
		NoWrites      *bool          `json:"no_writes"`
		Proxy         *string        `json:"proxy"`
		MemoryLimitMB *int           `json:"memory_limit_mb"`
		AutoUpdate    *string        `json:"auto_update"`
		// ClearSecrets: x-secret fields to forget (an empty value keeps one).
		ClearSecrets []string `json:"clear_secrets"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.MemoryLimitMB != nil && (*body.MemoryLimitMB < -1 || *body.MemoryLimitMB > extMaxMemLimitMB) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "memory_limit_mb must be between -1 and 65536"})
		return
	}
	if body.AutoUpdate != nil && *body.AutoUpdate != "" && *body.AutoUpdate != "off" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "auto_update must be empty or off"})
		return
	}
	if body.Proxy != nil {
		proxy, err := normalizeExtProxy(*body.Proxy)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		body.Proxy = &proxy
	}
	id := r.PathValue("id")
	if id == featureKB {
		s.configureKBExtension(w, r, body.Enabled)
		return
	}
	if id == larkxID && body.Config != nil {
		if raw, ok := body.Config[larkPersonalToneKey]; ok {
			if _, ok := raw.(string); ok {
				if _, err := validateLarkPersonalTone(raw); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
			}
		}
		if raw, ok := body.Config[larkInstructionsKey]; ok {
			if _, err := validateLarkInstructions(raw); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
		}
	}
	if value, ok := body.Config[wbHomeAssistantWebURL]; ok && id == wbHomeAssistantExtension {
		webURL, err := normalizeWBWebURL(value)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": codeBadWebURL})
			return
		}
		body.Config[wbHomeAssistantWebURL] = webURL
	}
	lock := s.ext.updateLock(id)
	if !lock.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]any{"error": id + " 已有更新正在进行，请完成后再配置"})
		return
	}
	defer lock.Unlock()
	secretsChanged := false
	if m := s.ext.manifest(id); m != nil && (body.Config != nil || body.ClearSecrets != nil) {
		var err error
		secretsChanged, err = s.ext.setConfigSecrets(m, body.Config, body.ClearSecrets)
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
	}
	set, err := s.ext.configureWithRestart(id, secretsChanged, func(x *ExtSetting) {
		if body.Enabled != nil {
			x.Enabled = *body.Enabled
		}
		if body.Machine != nil {
			x.Machine, x.Chosen = s.machineByName(*body.Machine), true
		}
		if body.NoWrites != nil {
			x.NoWrites = *body.NoWrites
		}
		if body.Proxy != nil {
			x.Proxy = *body.Proxy
		}
		if body.MemoryLimitMB != nil {
			x.MemoryLimitMB = *body.MemoryLimitMB
		}
		if body.AutoUpdate != nil {
			x.AutoUpdate = *body.AutoUpdate
		}
		if body.Config != nil {
			if body.MergeConfig && x.Config != nil {
				x.Config = maps.Clone(x.Config)
				maps.Copy(x.Config, body.Config)
			} else {
				x.Config = body.Config
			}
		}
	})
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	if body.Enabled != nil {
		if !set.Enabled {
			s.signupAvatars.removeExtension(id)
		}
		s.sup.wb.refreshIndex()
		if id == featureWorkbench {
			s.workbenchToggled()
		}
		if id == featurePromptButtons {
			sup := s.currentSuper()
			sup.mu.Lock()
			sup.changed()
			sup.mu.Unlock()
		}
	}
	writeJSON(w, 200, map[string]any{"setting": set, "view": s.ext.view(id), "webhook_cleanup": s.ext.gitHubWebhookFailures(id)})
}

// extLogin takes one step of the sign-in: a QR code to scan, until done.
func (s *Server) extLogin(w http.ResponseWriter, r *http.Request) {
	// Secret: a key you pasted (kind "secret"). It goes to the extension,
	// which keeps it with connector.secrets; Duomu never logs or stores it.
	var body extLoginInput
	if !decode(w, r, &body) {
		return
	}
	s.extLoginStep(w, r, body, "")
}

func (s *Server) extLoginStep(w http.ResponseWriter, r *http.Request, input extLoginInput, avatarToken string) {
	id := r.PathValue("id")
	run := s.ext.run(id)
	keepAvatar := false
	if avatarToken != "" {
		defer func() {
			if !keepAvatar {
				s.signupAvatars.removeToken(avatarToken)
			}
		}()
	}
	if run == nil || !run.running() {
		writeJSON(w, 409, map[string]any{"error": "扩展还没在运行：先打开它，等状态变成运行中", "code": extproto.ErrNotRunning})
		return
	}
	if !input.validFor(run.man) {
		writeJSON(w, 400, map[string]any{"error": "无效的机器人设置"})
		return
	}
	scope := signupAvatarScope(id, input.BotID)
	s.ext.logins.Store(scope, struct{}{})
	defer s.ext.logins.Delete(scope)
	ctx, cancel := context.WithTimeout(r.Context(), extLoginWait)
	defer cancel()
	var step extproto.LoginStep
	args := map[string]any{"contribution": run.man.Contributes.Connector.ID, "step": input.Step}
	if input.Secret != "" {
		args["secret"] = input.Secret
	}
	if input.BotID != "" {
		args["bot_id"] = input.BotID
	}
	if input.Config != nil {
		args["config"] = input.Config
	}
	if avatarToken != "" {
		args["signup_avatar_url"] = s.signupAvatarURL(avatarToken)
	}
	if err := run.call(ctx, extproto.MLoginStep, args, &step); err != nil {
		body := map[string]any{"error": err.Error()}
		var protocolErr *extproto.Error
		if errors.As(err, &protocolErr) {
			body["code"] = protocolErr.Code
			if protocolErr.Code == extproto.ErrInvalidParams {
				s.signupAvatars.removeStep(scope, input.Step)
			}
		}
		writeJSON(w, 502, body)
		return
	}
	if input.Step == "" && (avatarToken == "" || step.Kind != "qr") {
		s.signupAvatars.removeExtension(scope)
	} else if step.Done || step.RegistrationComplete || step.Kind != "qr" {
		s.signupAvatars.removeStep(scope, input.Step)
	}
	res := map[string]any{"step": step}
	if step.Kind == "qr" && step.URL != "" {
		png, err := qrcode.Encode(step.URL, qrcode.Medium, 320)
		if err != nil {
			writeJSON(w, 502, map[string]any{"error": "无法生成登录二维码"})
			return
		}
		res["qr"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
		if avatarToken != "" && !step.RegistrationComplete && step.Step != "" && !step.Done {
			keepAvatar = s.signupAvatars.bind(avatarToken, scope, step.Step, step.RegistrationTTL)
			if !keepAvatar {
				writeJSON(w, 409, map[string]any{"error": "头像链接已过期，请重新开始扫码"})
				return
			}
		}
	}
	if step.Done {
		if input.BotID != "" {
			run.refreshStatus(ctx)
			run.signalPull()
		} else {
			go run.refreshStatus(context.Background())
		}
	}
	writeJSON(w, 200, res)
}

func (s *Server) extLogout(w http.ResponseWriter, r *http.Request) {
	run := s.ext.run(r.PathValue("id"))
	if run == nil || !run.running() {
		writeJSON(w, 409, map[string]any{"error": "扩展没在运行"})
		return
	}
	params := extBotTarget{Contribution: run.contribution()}
	if r.ContentLength != 0 && !decode(w, r, &params) {
		return
	}
	params.Contribution = run.contribution()
	if !params.validFor(run.man) {
		writeJSON(w, 400, map[string]any{"error": "无效的机器人"})
		return
	}
	if err := run.call(r.Context(), extproto.MLogout, params, nil); err != nil {
		writeJSON(w, 502, map[string]any{"error": err.Error()})
		return
	}
	if params.BotID != "" {
		s.signupAvatars.removeExtension(signupAvatarScope(larkBotID, params.BotID))
		run.refreshStatus(r.Context())
		run.signalPull()
	} else if run.man.ID == larkxID {
		run.rememberStatus(extproto.Status{State: extproto.StateNotSignedIn}, time.Now())
	} else {
		go run.refreshStatus(context.Background())
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
