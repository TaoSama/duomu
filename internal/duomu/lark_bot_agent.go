package duomu

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/TaoSama/duomu/internal/extproto"
)

type larkBotAgentSettings struct {
	WorkerAgentSettings
	Enabled      bool   `json:"enabled"`
	LimitToCwd   bool   `json:"limit_to_cwd"`
	Instructions string `json:"instructions"`
}

const botAgentKeyPrefix = "lark_bot_agent:"

func botAgentKey(id string, binding *extproto.ChannelBinding) string {
	return botAgentKeyPrefix + sha256Hex([]byte(strings.Join([]string{id, binding.ID, binding.Owner}, "\x00")))
}

func (h *extHost) loadBotAgents() {
	if err := h.loadBotAgentsWithMode(false); err != nil {
		log.Printf("lark-bot: load agent settings: %v", err)
	}
}

func (h *extHost) loadBotAgentsWithMode(strictDecode bool) error {
	agents := make(map[string]larkBotAgentSettings)
	unreadable := make(map[string]string)
	rows, err := h.store.db.Query("SELECT k, v FROM kv WHERE k GLOB ?", botAgentKeyPrefix+"*")
	if err != nil {
		return fmt.Errorf("load %s*: %w", botAgentKeyPrefix, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, raw string
		var profile larkBotAgentSettings
		if err := rows.Scan(&key, &raw); err != nil {
			return fmt.Errorf("scan %s*: %w", botAgentKeyPrefix, err)
		}
		if err := json.Unmarshal([]byte(raw), &profile); err != nil {
			log.Printf("lark-bot: unreadable kv %q (preserving on disk): %v", key, err)
			if strictDecode {
				return fmt.Errorf("decode kv %q: %w", key, err)
			}
			unreadable[key] = err.Error()
			continue
		}
		agents[key] = profile
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate %s*: %w", botAgentKeyPrefix, err)
	}
	h.mu.Lock()
	h.botAgents = agents
	h.unreadableBotAgents = unreadable
	h.mu.Unlock()
	return nil
}

type larkBotRoute struct {
	machine string
	agent   bool
	profile larkBotAgentSettings
}

func (h *extHost) larkBotRoute(c InboxConv, set ExtSetting) larkBotRoute {
	route := larkBotRoute{machine: set.Machine, agent: c.Handler == handlerAgent}
	bot := botStatusForChat(h.larkBotStatus(), c.Chat)
	if b := verifiedBotBinding(bot); b != nil {
		h.mu.Lock()
		profile := h.botAgents[botAgentKey(bot.ID, b)]
		h.mu.Unlock()
		if profile.Enabled {
			route = larkBotRoute{machine: profile.WorkerMachine, agent: true, profile: profile}
		}
	}
	return route
}

// launchKey identifies the worker launch implied by the configured profile.
// Group chats reuse the same launch as every other worker, including the
// configured working directory.
func (route larkBotRoute) launchKey() string {
	if !route.profile.Enabled {
		return ""
	}
	raw, err := json.Marshal(route.profile.WorkerAgentSettings)
	if err != nil {
		log.Printf("lark-bot: encode launch settings: %v", err)
	}
	return sha256Hex(raw)
}

func (route larkBotRoute) matches(w *Worker) bool {
	// Workers left over from the old restricted sandbox launch must not be
	// reused by the ordinary launch, even when the launch key is empty.
	if w.Restricted || w.BotAgentLaunch != route.launchKey() {
		return false
	}
	if w.FollowedFallback {
		return !route.profile.LimitToCwd || w.Machine == route.machine
	}
	return w.Machine == route.machine
}

// syncLarkBotRouteLocked updates only unsent requests. The delivery journal
// keeps the original target once a terminal submission starts.
func (sp *Super) syncLarkBotRouteLocked(t *Trigger) {
	if t.Source != larkBotSource || len(t.Deliveries) != 0 {
		return
	}
	h := sp.extHost()
	_, id, _ := channelOf(t.Thread)
	if c, ok := h.store.conv(id); ok {
		route := h.larkBotRoute(c, h.setting(larkBotID))
		if t.WaitForConvWorker != route.agent {
			t.WaitForConvWorker, t.Targets = route.agent, nil
			if !route.agent {
				t.Targets = []string{routerName}
			}
			sp.changed()
		}
	}
}

func (s *Server) validBotAgentMachine(id string) bool {
	return id == "" || s != nil && s.auths != nil && s.auths.hasMachine(id)
}

// botRouteAccepts reports whether w still fits route and runs on a machine the
// bot may use. A fallback worker is judged by its own machine.
func (s *Server) botRouteAccepts(route larkBotRoute, w *Worker) bool {
	machine := route.machine
	if w.FollowedFallback {
		machine = w.Machine
	}
	return route.matches(w) && (!route.profile.Enabled || s.validBotAgentMachine(machine))
}

func (s *Server) larkBotAgent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.URL.Query().Get("bot_id")
	var input struct {
		BotID   string `json:"bot_id"`
		Binding string `json:"binding"`
		larkBotAgentSettings
	}
	if r.Method == http.MethodPost {
		if !decode(w, r, &input) {
			return
		}
		id = input.BotID
	}
	if !botIDPattern.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的机器人"})
		return
	}
	gen := s.currentGen()
	h, sup := gen.ext, gen.sup
	sup.mu.Lock()
	defer sup.mu.Unlock()
	status := h.larkBotStatus()
	for _, bot := range status.Bots {
		if bot.ID != id {
			continue
		}
		binding := verifiedBotBinding(&bot)
		if binding == nil || r.Method == http.MethodPost && binding.ID != input.Binding {
			break
		}
		key := botAgentKey(id, binding)
		var profile larkBotAgentSettings
		if r.Method == http.MethodGet {
			h.mu.Lock()
			var ok bool
			profile, ok = h.botAgents[key]
			h.mu.Unlock()
			if !ok {
				profile.WorkerAgentSettings = sup.st.Settings.WorkerAgentSettings
			}
			writeBotAgentSettings(w, binding.ID, profile)
			return
		}
		profile = input.larkBotAgentSettings
		profile.WorkerCwd = strings.TrimSpace(profile.WorkerCwd)
		profile.Instructions = strings.TrimSpace(profile.Instructions)
		if _, ok := kinds[profile.WorkerKind]; !ok || !modelNameRe.MatchString(profile.WorkerModel) ||
			!modelNameRe.MatchString(profile.WorkerEffort) ||
			profile.WorkerAlias != "" && !aliasNameRe.MatchString(profile.WorkerAlias) ||
			len([]rune(profile.Instructions)) > 2000 || strings.ContainsAny(profile.WorkerCwd, "\x00\r\n") ||
			profile.Enabled && (!s.validBotAgentMachine(profile.WorkerMachine) ||
				profile.LimitToCwd && profile.WorkerCwd == "") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请检查 Agent 选项、工作目录和附加指令"})
			return
		}
		profile.aliasOwnsModel()
		h.mu.Lock()
		badReason := h.unreadableBotAgents[key]
		h.mu.Unlock()
		if badReason != "" {
			log.Printf("lark-bot: refusing to overwrite unreadable kv %q (%s)", key, badReason)
			writeJSON(w, http.StatusConflict, map[string]string{"error": "专属 Agent 原配置记录已损坏，已保留原数据并阻止覆盖"})
			return
		}
		raw, err := json.Marshal(profile)
		if err == nil {
			err = h.store.writeKV(key, string(raw))
		}
		if err != nil {
			log.Printf("lark-bot: save agent settings: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "专属 Agent 配置暂时不可用"})
			return
		}
		h.mu.Lock()
		h.botAgents[key] = profile
		h.mu.Unlock()
		writeBotAgentSettings(w, binding.ID, profile)
		return
	}
	writeJSON(w, http.StatusConflict, map[string]string{"error": "机器人未连接或绑定已变更，请重新打开详情"})
}

func writeBotAgentSettings(w http.ResponseWriter, binding string, profile larkBotAgentSettings) {
	writeJSON(w, http.StatusOK, struct {
		Binding string `json:"binding"`
		larkBotAgentSettings
	}{binding, profile})
}
