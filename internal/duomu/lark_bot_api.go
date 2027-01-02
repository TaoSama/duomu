package duomu

import (
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

var botIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

type extBotTarget struct {
	extproto.Contribution
	BotID string `json:"bot_id,omitempty"`
}

func (b extBotTarget) validFor(m *ExtManifest) bool {
	return b.BotID == "" || (m != nil && m.ID == larkBotID && m.has(capMultiBot) && botIDPattern.MatchString(b.BotID))
}

type extLoginInput struct {
	extBotTarget
	Step   string          `json:"step"`
	Secret string          `json:"secret,omitempty"`
	Config *botLoginConfig `json:"config,omitempty"`
}

func (in extLoginInput) validFor(m *ExtManifest) bool {
	return in.extBotTarget.validFor(m) && (in.Config == nil || (in.BotID != "" && in.Step == ""))
}

type botLoginConfig struct {
	AppID        string `json:"app_id,omitempty"`
	LoginMethod  string `json:"login_method,omitempty"`
	SignupName   string `json:"signup_name,omitempty"`
	SignupAvatar string `json:"signup_avatar,omitempty"`
}

func (s *Server) extBotRemove(w http.ResponseWriter, r *http.Request) {
	run := s.ext.run(r.PathValue("id"))
	if run == nil || !run.running() || !run.man.has(capMultiBot) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "飞书机器人扩展未在运行或需要升级"})
		return
	}
	var target extBotTarget
	if !decode(w, r, &target) {
		return
	}
	if target.BotID == "" || !target.validFor(run.man) {
		writeJSON(w, 400, map[string]string{"error": "无效的机器人"})
		return
	}
	target.Contribution = run.contribution()
	var profileKey string
	for _, bot := range s.ext.larkBotStatus().Bots {
		if bot.ID == target.BotID && bot.Binding != nil {
			profileKey = botAgentKey(bot.ID, bot.Binding)
			break
		}
	}
	if err := run.call(r.Context(), "connector.bot.remove", target, nil); err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	s.signupAvatars.removeExtension(signupAvatarScope(larkBotID, target.BotID))
	run.refreshStatus(r.Context())
	if profileKey != "" {
		sup := s.currentSuper()
		sup.mu.Lock()
		if err := s.ext.store.deleteKV(profileKey); err != nil {
			log.Printf("lark-bot: remove agent settings: %v", err)
		} else {
			s.ext.mu.Lock()
			delete(s.ext.botAgents, profileKey)
			s.ext.mu.Unlock()
		}
		sup.mu.Unlock()
	}
	run.signalPull()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

const larkBotViewsKey = "lark_bot_views"

func (h *extHost) loadLarkBotViews() {
	var views map[string][]extproto.BotStatus
	if raw := h.store.kv(larkBotViewsKey); raw != "" {
		if err := json.Unmarshal([]byte(raw), &views); err != nil {
			log.Printf("lark-bot: read cached bot list: %v", err)
			views = nil
		}
	}
	h.mu.Lock()
	h.larkBotViews = views
	h.mu.Unlock()
}

func (h *extHost) saveLarkBotViewsLocked() {
	raw, err := json.Marshal(h.larkBotViews)
	if err != nil {
		log.Printf("lark-bot: encode cached bot list: %v", err)
		return
	}
	h.store.setKV(larkBotViewsKey, string(raw))
}

func (r *extRun) cacheLarkBotViews(bots []extproto.BotStatus, at time.Time) {
	h := r.h
	h.mu.Lock()
	defer h.mu.Unlock()
	r.mu.Lock()
	current := r.statusAt.Equal(at)
	r.mu.Unlock()
	if h.runs[larkBotID] != r || !current || reflect.DeepEqual(h.larkBotViews[r.set.Machine], bots) {
		return
	}
	ensureMap(&h.larkBotViews)
	h.larkBotViews[r.set.Machine] = bots
	h.saveLarkBotViewsLocked()
}

func (h *extHost) larkBotDisplayList(machine string) []extproto.BotStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.larkBotViews[machine]
}

func (h *extHost) projectLarkBotViews(v *extView) {
	if v.Status == nil {
		v.Status = &extproto.Status{}
	}
	live := v.Status.Bots != nil && v.Status.State != extproto.ErrNotReady
	bots := v.Status.Bots
	if !live {
		bots = h.larkBotDisplayList(v.Setting.Machine)
	}
	v.Status.Bots = slices.Clone(bots)
	for i := range v.Status.Bots {
		b := &v.Status.Bots[i]
		if !live {
			b.State = extproto.ErrNotReady
		}
		if _, err := avatarURL(v.Manifest, b.AvatarURL); err == nil && botIDPattern.MatchString(b.ID) {
			b.AvatarURL = "/api/ext/" + larkBotID + "/bot-avatar/" + url.PathEscape(b.ID) + "?v=" + avatarKey(b.AvatarURL)[:8]
		} else {
			b.AvatarURL = ""
		}
	}
}

func (s *Server) extBotAvatar(w http.ResponseWriter, r *http.Request) {
	id, bot := r.PathValue("id"), r.PathValue("bot")
	m := s.ext.manifest(id)
	if id != larkBotID || m == nil || !m.has(capMultiBot) || !botIDPattern.MatchString(bot) {
		http.NotFound(w, r)
		return
	}
	status := s.ext.larkBotStatus()
	bots := status.Bots
	if bots == nil || status.State == extproto.ErrNotReady {
		bots = s.ext.larkBotDisplayList(s.ext.setting(id).Machine)
	}
	for _, b := range bots {
		if b.ID == bot && b.AvatarURL != "" {
			serveInboxPicture(w, r, m, b.AvatarURL)
			return
		}
	}
	http.NotFound(w, r)
}
