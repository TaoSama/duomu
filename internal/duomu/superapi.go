package duomu

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (s *Server) superRoutes(mux *http.ServeMux) {
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.auth(h)) }
	s.leaderRoutes(mux)
	api("GET /api/super", s.superSnapshot)
	api("GET /api/super/read", s.superRead)
	api("POST /api/super/read", s.superRead)
	api("POST /api/super/say", s.superSay)
	api("POST /api/super/feedback", s.superFeedback)
	api("POST /api/super/typing", s.superTyping)
	api("POST /api/super/receipts", s.superReceiptAction)
	api("POST /api/super/reply", s.superReply)
	api("POST /api/super/reply-files", s.stageReplyFile)
	api("POST "+replyFilesXferPath+"sessions", s.stageReplyFileXfer)
	api("GET "+replyFilesXferPath+"sessions/{id}", s.stageReplyFileXfer)
	api("PUT "+replyFilesXferPath+"sessions/{id}", s.stageReplyFileXfer)
	api("DELETE "+replyFilesXferPath+"sessions/{id}", s.stageReplyFileXfer)
	api("POST "+replyFilesXferPath+"sessions/{id}/commit", s.stageReplyFileXfer)
	api("POST /api/super/dismiss", s.superDismiss)
	api("POST /api/super/clear-pending", s.superClearPending)
	api("POST /api/super/unmute-ask", s.superUnmuteAsk)
	api("POST /api/super/restore-pending", s.superRestorePending)
	api("POST /api/super/pin", s.superPin)
	api("GET /api/super/bookmarks", s.superBookmarksList)
	api("POST /api/super/bookmarks", s.superBookmarkCreate)
	api("POST /api/super/bookmarks/{id}", s.superBookmarkUpdate)
	api("POST /api/super/bookmarks/{id}/delete", s.superBookmarkDelete)
	api("POST /api/super/spawn", s.superSpawn)
	api("POST /api/super/send", s.superSend)
	api("POST /api/super/aside", s.superAside)
	api("GET /api/super/report", s.superReportCapabilities)
	api("POST /api/super/report", s.superReport)
	api("POST /api/super/report/v2", s.superReportV2)
	api("POST /api/super/subscribe", s.superSubscribe)
	api("POST /api/super/stop", s.superStop)
	api("POST /api/super/answer", s.superAnswer)
	api("GET /api/super/decision", s.superDecision)
	api("POST /api/super/defer-pending", s.superDeferPending)
	api("POST /api/super/decide", s.superDecide)
	api("POST /api/super/decided", s.superDecided)
	api("POST /api/super/auto-pick/cancel", s.superCancelAutoPick)
	api("POST /api/super/auto-pick/correct", s.superCorrectAutoPick)
	api("GET /api/super/auto-picks", s.superAutoPickReceipts)
	api("GET /api/super/attention-summary", s.superAttentionSummary)
	api("GET /api/super/activity-logs", s.superActivityLogs)
	api("POST /api/super/resource-alert/mute", s.superMuteResourceAlert)
	api("POST /api/super/resource-alert/dismiss", s.superDismissResourceAlert)
	api("GET /api/super/show/{id}", s.superShow)
	api("GET /api/super/context", s.superContext)
	api("POST "+ledgerAliasesPath, s.superLedgerAliases)
	api("POST "+ledgerWritePath, s.superLedgerWrite)
	api("GET /api/super/worker/{name}", s.superWorkerDetail)
	api("GET /api/super/list", s.superList)
	api("GET /api/super/worktrees", s.superWorktreesList)
	api("POST /api/super/worktrees/prune", s.superWorktreesPrune)
	api("POST /api/super/uploads/gc", s.superUploadsGC)
	api("GET /api/super/task", s.superTaskList)
	api("GET /api/super/tasks/completed", s.superCompletedTasks)
	api("POST /api/super/task", s.superTask)
	api("POST /api/super/task/remind", s.superTaskRemind)
	api("GET /api/super/task/delivery", s.superTaskDelivery)
	api("POST /api/super/task/delivery", s.superTaskDelivery)
	api("GET /api/super/task/delivery/diff", s.superTaskDeliveryDiff)
	api("POST /api/super/lark-artifact/read", s.superLarkArtifactRead)
	api("POST /api/super/lark-artifact/apply-permission", s.superLarkArtifactApplyPerm)
	api("POST /api/super/lark-artifact/cards", s.superLarkArtifactCards)
	api("GET /api/super/lark-artifact/media", s.superLarkArtifactMedia)
	api("POST /api/super/lark-artifact/lookup", s.superLarkArtifactLookup)
	api("GET /api/super/lark-artifact/avatar", s.superLarkArtifactAvatar)
	api("GET /api/super/triggers", s.superTriggers)
	api("POST "+threadDeletePath, s.superDeleteThreads)
	api("GET /api/super/timers", s.superTimers)
	api("GET /api/super/timers/{id}/history", s.superTimerHistory)
	api("POST /api/super/timers", s.superAddTimer)
	api("POST /api/super/timers/{id}", s.superUpdateTimer)
	api("POST /api/super/timers/{id}/pause", s.superPauseTimer)
	api("POST /api/super/timers/{id}/resume", s.superResumeTimer)
	api("POST /api/super/timers/{id}/delete", s.superDeleteTimer)
	api("GET /api/super/watches", s.superWatches)
	api("GET /api/super/watches/{id}/hits", s.superWatchHits)
	api("POST /api/super/watches", s.superAddWatch)
	api("POST /api/super/watches/{id}", s.superUpdateWatch)
	api("POST /api/super/watches/{id}/delete", s.superDeleteWatch)
	api("GET /api/super/settings", s.superSettings)
	api("POST /api/super/settings", s.superSaveSettings)
	api("GET /api/super/project-scopes", s.superProjectScopes)
	api("POST /api/super/project-scopes", s.superSaveProjectScope)
	api("POST /api/super/project-scopes/delete", s.superDeleteProjectScope)
	api("GET /api/super/project-scopes/note", s.superProjectScopeNote)
	api("POST /api/super/project-scopes/note", s.superSaveProjectScopeNote)
	api("GET /api/super/command-families", s.superCommandFamilies)
	api("POST /api/super/command-families/delete", s.superCommandFamilyDelete)
	api("GET /api/super/prompt-history", s.superPromptHistoryGet)
	api("POST /api/super/prompt-history", s.superPromptHistorySave)
	api("GET /api/super/saved-prompts", s.superSavedPromptsGet)
	api("POST /api/super/saved-prompts", s.superSavedPrompts)
	api("GET /api/prompt-buttons", s.superPromptButtonsGet)
	api("POST /api/prompt-buttons", s.superPromptButtonsPost)
	api("POST /api/prompt-buttons/gif", s.superPromptButtonsGIF)
	api("POST /api/prompt-preview", s.superPromptPreview)
	api("GET /api/super/aliases", s.superAliases)
	api("POST /api/super/seen", s.superSeen)
	api("GET /api/super/lark", s.superLark)
	api("GET /api/super/earlier", s.superEarlier)
	api("GET /api/super/topic", s.superTopic)
	api("GET "+topicListPath, s.superTopicList)
	api("POST "+topicOrganizePath, s.superTopicOrganize)
	api("POST /api/super/topic/close", s.superTopicClose)
	api("POST /api/super/topic/reopen", s.superTopicReopen)
	api("POST /api/super/topic/undo-close", s.superTopicUndoClose)
	mux.HandleFunc("GET /api/super/search", s.superSearchAuth)
	mux.HandleFunc("POST /api/search/sessions", s.searchSessionsAuth)
	api("GET /api/super/memory", s.superMemory)
	api("GET /api/super/memory/search", s.superMemorySearch)
	api("POST /api/super/memory", s.superSaveMemory)
	api("POST /api/super/memory/delete", s.superDeleteMemory)
	api("POST /api/super/dream", s.superDream)
	api("POST /api/super/router/restart", s.superRestartRouter)
	api("POST /api/super/router/restart-with-handover", s.superRestartWithHandover)
	api("POST /api/super/router/cancel-startup", s.superCancelRouterStartup)
	api("POST /api/super/router/switch-agent", s.superSwitchAgent)
	api("POST /api/super/conv/retry-channel", s.superConvRetryChannel)
	s.routerFallbackRoutes(api)
	s.dispatchFallbackRoutes(api)
	mux.HandleFunc("POST /hooks/{source}", s.webhook)
	mux.HandleFunc("POST /hooks/managed/github/{instance}", s.managedGitHubWebhook)
	mux.HandleFunc("GET /dl/{ref}/{n}", s.serveDownload) // signed, no sign-in (ext_links.go)
}

// ---------------------------------------------------------------- settings

func (s *Server) hookKey() string {
	h := sha256.Sum256([]byte("collie-hooks:" + s.token))
	return hex.EncodeToString(h[:12])
}

func (s *Server) superSettings(w http.ResponseWriter, r *http.Request) {
	sp := s.currentSuper()
	dir, bin := sp.routerTarget(sp.routerOn())
	if dir == "" {
		dir = sp.routerDir() // that computer not synced with yet
	}
	sp.mu.Lock()
	st := cloneSettings(sp.st.Settings)
	st.WorkerTitle = normalizeWorkerTitle(st.WorkerTitle)
	st.AutoArchiveHours = normalizeAutoArchiveHours(st.AutoArchiveHours)
	pol := clonePolicies(sp.st.Policies)
	leaders := sp.leaders.settings
	sp.mu.Unlock()
	writeJSON(w, 200, map[string]any{
		"settings": st, "policies": pol, "leader_mode": leaders,
		"hook_key": s.hookKey(), "router_dir": dir, "bin": bin,
	})
}

// superSeen: a page of Duomu is open in front of you. Its origin goes in
// the notifications' link.
func (s *Server) superSeen(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL  string `json:"url"`
		Page string `json:"page"` // which page, so it can say it went to the background
		Away bool   `json:"away"`
		Idle int    `json:"idle"` // seconds since you last used it
	}
	if !decode(w, r, &body) {
		return
	}
	if !strings.HasPrefix(body.URL, "http://") && !strings.HasPrefix(body.URL, "https://") || len(body.URL) > 200 {
		body.URL = ""
	}
	s.currentSuper().seenPage(clip(body.Page, 40), body.URL, body.Away, time.Duration(max(body.Idle, 0))*time.Second)
	writeJSON(w, 200, map[string]any{"ok": true})
}

const chatHistoryPageSize = 120

// superEarlier pages through Duomu's chat, oldest first. Around starts
// a bounded window at a jump target; before and after extend either edge.
func (s *Server) superEarlier(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	before, after, around := idNum(q.Get("before")), idNum(q.Get("after")), idNum(q.Get("around"))
	if before <= 0 && after <= 0 && around <= 0 {
		writeJSON(w, 400, map[string]string{"error": "before, after or around required"})
		return
	}
	sp := s.currentSuper()
	sp.flush() // what memory has but the DB not yet
	const contextRows = 24
	read := func(cursor int64, newer, inclusive bool, limit int) ([]*Entry, bool, error) {
		es, err := mainEntryPage(sp.db, cursor, newer, inclusive, limit+1)
		more := len(es) > limit
		if more {
			es = es[:limit]
		}
		if !newer {
			slices.Reverse(es)
		}
		return es, more, err
	}
	var es []*Entry
	var more, newer bool
	var err error
	switch {
	case around > 0:
		es, more, err = read(around, false, false, contextRows)
		if err == nil {
			var next []*Entry
			next, newer, err = read(around, true, true, contextRows+1)
			es = append(es, next...)
		}
	case after > 0:
		es, newer, err = read(after, true, false, chatHistoryPageSize)
	default:
		es, more, err = read(before, false, false, chatHistoryPageSize)
	}
	if err != nil {
		log.Printf("duomu: read chat history: %v", err)
		writeJSON(w, 500, map[string]string{"error": "读取聊天记录失败"})
		return
	}
	// Non-main chat cards also appear in the live tray. Include an explicit
	// jump target after it leaves the main chat's history window.
	if around > 0 {
		sp.mu.Lock()
		target, _, lookupErr := sp.lookupEntryLocked(q.Get("around"))
		sp.mu.Unlock()
		if lookupErr != nil {
			log.Printf("duomu: read chat jump target: %v", lookupErr)
			writeJSON(w, 500, map[string]string{"error": "读取聊天记录失败"})
			return
		}
		if askEntry(target) && !isMainThread(target.Thread) {
			at := slices.IndexFunc(es, func(e *Entry) bool { return idNum(e.ID) > around })
			if at < 0 {
				at = len(es)
			}
			es = slices.Insert(es, at, target)
		}
	}
	// Use the queried edges even if a private row is filtered out below.
	var first, last string
	if len(es) > 0 {
		first, last = es[0].ID, es[len(es)-1].ID
	}
	machines := s.receiptMachines()
	stored := sp.historicalReceiptTriggers(es)
	sp.mu.Lock()
	es = sp.receiptEntriesLocked(es, machines, stored)
	topicColors := sp.persistedTopicColorsForEntriesLocked(es)
	sp.mu.Unlock()
	resp := map[string]any{"entries": es, "more": more, "newer": newer, "before": first, "after": last}
	if len(topicColors) > 0 {
		resp["topic_colors"] = topicColors
	}
	writeJSON(w, 200, resp)
}

// superSearchAuth enforces hub auth and explicitly rejects valid leader
// capability tokens with 403 Forbidden rather than 401 Unauthorized.
func (s *Server) superSearchAuth(w http.ResponseWriter, r *http.Request) {
	if status := s.authorizeRequest(r); status != 0 {
		if status == http.StatusServiceUnavailable {
			writeRouterAuthUnavailable(w)
			return
		}
		if status == http.StatusForbidden {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前会话无权检索历史与记忆"})
			return
		}
		if sup := s.currentSuper(); sup != nil {
			sup.mu.Lock()
			isLeader := sup.isLeaderCapabilityLocked(r)
			sup.mu.Unlock()
			if isLeader {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "此命令超出当前任务的范围"})
				return
			}
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	if !s.node {
		setDualHeader(w.Header(), "X-Duomu-Web", s.webBuild())
	}
	s.superSearch(w, r)
}

// superSearch searches the unified FTS5 index and preserves legacy workers=1
// task matching for main-chat search. task_q separates task terms from a status
// prefix in q; browse=1 lists recent main-chat messages and tasks when q is empty.
func (s *Server) superSearch(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	if !s.authorizeSuperSearch(w, r) {
		return
	}
	query := r.URL.Query()
	q := query.Get("q")
	thread := query.Get("thread")
	scope := query.Get("scope")
	cursor := query.Get("cursor")
	browse := query.Get("browse") == "1"
	limit := defaultSearchLimit
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if normalizeSearchScope(scope) == searchScopeSession {
		sessionRes, err := s.SearchSessions(r.Context(), sessionSearchRequest{
			Query:  q,
			Limit:  limit,
			Cursor: cursor,
		})
		if err != nil {
			log.Printf("search sessions: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "搜索失败，请稍后重试"})
			return
		}
		writeJSON(w, 200, sessionSearchToSuperResult(sessionRes))
		return
	}
	var (
		result SearchResult
		err    error
	)
	project := strings.TrimSpace(query.Get("project"))
	strictRaw := strings.ToLower(strings.TrimSpace(query.Get("strict_project_scope")))
	strict := strictRaw == "1" || strictRaw == "true"
	if strict && normalizeProjectName(project) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errInvalidStrictProject.Error()})
		return
	}
	opts := searchOptions{Project: project, StrictProjectScope: strict}
	if strings.TrimSpace(q) == "" && browse && normalizeSearchScope(scope) == searchScopeChat {
		result, err = curSup.BrowseChatWithOptions(thread, limit, cursor, opts)
	} else {
		result, err = curSup.SearchScopedWithOptions(thread, q, limit, scope, cursor, opts)
	}
	if err != nil {
		if errors.Is(err, errInvalidStrictProject) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		log.Printf("search: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "搜索失败，请稍后重试"})
		return
	}
	if query.Get("workers") == "1" && normalizeSearchScope(scope) == searchScopeChat && (thread == "" || thread == mainThread) {
		taskStatus := query.Get("task_status")
		switch {
		case query.Has("task_q"):
			result.Workers = s.searchWorkerTasksFiltered(query.Get("task_q"), workerSearchQuery, taskStatus, project, strict)
		case result.Query != "":
			result.Workers = s.searchWorkerTasksFiltered(result.Query, workerSearchQuery, taskStatus, project, strict)
		case browse:
			result.Workers = s.searchWorkerTasksFiltered("", workerSearchBrowse, taskStatus, project, strict)
		default:
			result.Workers = s.searchWorkerTasksFiltered("", workerSearchLegacyOnly, taskStatus, project, strict)
		}
	}
	writeJSON(w, 200, result)
}

// superLark says whom the hub's lark-cli would write to.
func (s *Server) superLark(w http.ResponseWriter, r *http.Request) {
	_, _, who, problem := lark.get(r.Context(), r.URL.Query().Has("fresh"))
	writeJSON(w, 200, map[string]any{"ready": problem == "", "who": who, "problem": problem})
}

func (s *Server) superSaveSettings(w http.ResponseWriter, r *http.Request) {
	extHost := s.currentExt()
	var body struct {
		Settings *json.RawMessage `json:"settings"`
		Policies []Policy         `json:"policies"`
	}
	if !decode(w, r, &body) {
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	wasPaused := sp.st.Settings.Paused
	wasAutoApprove := sp.st.Settings.AutoApproveCommand
	wasNotifyStash := sp.st.Settings.NotifyStash
	wasStartupCancelled := sp.routerStartupCancelled
	if body.Settings != nil {
		ns := Settings{}
		if err := json.Unmarshal(*body.Settings, &ns); err != nil {
			sp.mu.Unlock()
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid settings: " + err.Error()})
			return
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(*body.Settings, &fields); err != nil {
			sp.mu.Unlock()
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid settings: " + err.Error()})
			return
		}
		if _, ok := fields["auto_approve_command"]; !ok {
			ns.AutoApproveCommand = sp.st.Settings.AutoApproveCommand
		}
		if _, ok := fields["router_failover"]; !ok {
			ns.RouterFailover = sp.st.Settings.RouterFailover.clone()
		} else if err := ns.RouterFailover.validate(); err != nil {
			sp.mu.Unlock()
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		for i := range ns.RouterFailover.Chain {
			ns.RouterFailover.Chain[i].Machine = s.machineByName(ns.RouterFailover.Chain[i].Machine)
		}
		if _, ok := fields["dispatch_failover"]; !ok {
			ns.DispatchFailover = sp.st.Settings.DispatchFailover.clone()
		} else if err := ns.DispatchFailover.validateDispatch(); err != nil {
			sp.mu.Unlock()
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		for i := range ns.DispatchFailover.Chain {
			ns.DispatchFailover.Chain[i].Machine = s.machineByName(ns.DispatchFailover.Chain[i].Machine)
		}
		if _, ok := fields["auto_memory_recall"]; !ok {
			ns.AutoMemoryRecall = sp.st.Settings.AutoMemoryRecall
		}
		if _, ok := fields["promise_check"]; !ok {
			ns.PromiseCheck = sp.st.Settings.PromiseCheck
		}
		if _, ok := fields["auto_pick_seconds"]; !ok {
			ns.AutoPickSeconds = sp.st.Settings.AutoPickSeconds
		} else if _, valid := autoPickDuration(ns.AutoPickSeconds); !valid {
			sp.mu.Unlock()
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid auto_pick_seconds"})
			return
		}
		if _, ok := kinds[ns.RouterKind]; !ok {
			ns.RouterKind = sp.st.Settings.RouterKind
		}
		if _, ok := kinds[ns.WorkerKind]; !ok {
			ns.WorkerKind = sp.st.Settings.WorkerKind
		}
		if ns.NotifyLevel != "normal" {
			ns.NotifyLevel = "quiet"
		}
		ns.WorkerTitle = normalizeWorkerTitle(ns.WorkerTitle)
		ns.AutoArchiveHours = normalizeAutoArchiveHours(ns.AutoArchiveHours)
		for _, p := range []*string{&ns.RouterModel, &ns.RouterEffort, &ns.WorkerModel, &ns.WorkerEffort} {
			if *p = strings.TrimSpace(*p); !modelNameRe.MatchString(*p) {
				*p = ""
			}
		}
		for _, p := range []*string{&ns.RouterAlias, &ns.WorkerAlias} {
			if *p = strings.TrimSpace(*p); !aliasNameRe.MatchString(*p) {
				*p = ""
			}
		}
		ns.aliasesOwnModels()
		if ns.RouterFailover.Enabled && ns.RouterAlias != "" {
			ns.RouterArgs = nil
		}
		ns.RouterMachine = s.machineByName(ns.RouterMachine)
		ns.migrateReply()
		if ns.DreamAt != "off" {
			var h, m int
			if _, err := fmt.Sscanf(ns.DreamAt, "%d:%d", &h, &m); err != nil || h < 0 || h > 23 || m < 0 || m > 59 {
				ns.DreamAt = ""
			} else {
				ns.DreamAt = fmt.Sprintf("%02d:%02d", h, m)
			}
		}
		if ns.RotatePct > 95 || (ns.RotatePct > 0 && ns.RotatePct < 20) {
			ns.RotatePct = 0
		} else if ns.RotatePct < 0 {
			ns.RotatePct = -1
		}
		if ns.WorkerCompactPct > 95 || (ns.WorkerCompactPct > 0 && ns.WorkerCompactPct < 20) {
			ns.WorkerCompactPct = 0
		} else if ns.WorkerCompactPct < 0 {
			ns.WorkerCompactPct = -1
		}
		ns.WorkerMachine = s.machineByName(ns.WorkerMachine)
		// Kept as written, "~" unless given: it is resolved on the computer
		// the work runs on, against that computer's home, so it still fits
		// when the work moves to another computer.
		if ns.WorkerCwd = strings.TrimSpace(ns.WorkerCwd); ns.WorkerMachine == "" {
			ns.WorkerCwd = s.tilde(ns.WorkerCwd)
		}
		if ns.WorkerCwd == "" {
			ns.WorkerCwd = "~"
		}
		if ns.MaxWorkersPerNode < 0 {
			ns.MaxWorkersPerNode = 0
		}
		if len(ns.MachineMaxWorkers) > 0 {
			cleaned := make(map[string]int, len(ns.MachineMaxWorkers))
			for k, v := range ns.MachineMaxWorkers {
				if k = strings.TrimSpace(k); k != "" && v > 0 {
					cleaned[k] = v
				}
			}
			if len(cleaned) > 0 {
				ns.MachineMaxWorkers = cleaned
			} else {
				ns.MachineMaxWorkers = nil
			}
		} else {
			ns.MachineMaxWorkers = nil
		}
		if ns.WorkerIdleGCMinutes < -1 {
			ns.WorkerIdleGCMinutes = -1
		}
		prev := sp.st.Settings
		// Grants are owned by the dedicated command-family API/CLI and the
		// human approval flow. A generic settings POST — even one carrying a
		// command_families field — can neither add nor remove grants.
		ns.CommandFamilies = slices.Clone(prev.CommandFamilies)
		resetFallback := !primaryRouterTarget(prev).sameLaunch(primaryRouterTarget(ns)) ||
			(prev.RouterFailover.Enabled && !ns.RouterFailover.Enabled)
		rt := sp.routerFallback
		retryableRecovery := sp.routerRecoveryRetryableLocked()
		recovering := sp.routerStartupCancelled || retryableRecovery
		permissionsChanged := prev.AskPermissions != ns.AskPermissions
		resetFallback = resetFallback || (retryableRecovery && permissionsChanged)
		if ((resetFallback || permissionsChanged) && sp.routerRestarting) ||
			(resetFallback && (rt.Phase != "" || rt.Intent != nil) &&
				(sp.routerLaunching || sp.routerSwitch != nil || sp.handover != nil || sp.dream != nil ||
					(!recovering && (rt.CascadeProbe || (rt.Intent != nil && rt.Intent.State != coldSwitchAwaitingReceipt))))) {
			sp.mu.Unlock()
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Duomu 正在切换或整理记忆，请稍后再试"})
			return
		}
		if !slices.Equal(prev.RouterArgs, ns.RouterArgs) || permissionsChanged {
			// Older launch records lack these options. Use the saved values
			// before the first edit until the next launch records fresh ones.
			if launch := sp.routerLaunchLocked(); launch.Options == nil {
				launch.Options = &routerLaunchOptions{Args: sp.effectiveRouterSettingsLocked().Args, AskPermissions: prev.AskPermissions}
				sp.saveRouterLaunchLocked(launch)
			}
		}
		if resetFallback && (sp.isFallbackExhaustedLocked() || sp.routerFallback.PendingTail != nil) {
			pane := sp.listedRouterPaneLocked()
			var planErr error
			if recovering {
				planErr = sp.planRouterPrimaryRecoveryLocked(ns, pane, sp.routerQuotaSessionLocked(pane))
			} else {
				planErr = sp.planRouterPrimarySettingsLocked(ns, pane, sp.routerQuotaSessionLocked(pane))
			}
			if planErr != nil {
				sp.mu.Unlock()
				queuedWriteError(w, planErr)
				return
			}
		} else if resetFallback {
			if err := sp.commitRouterPrimarySettingsLocked(ns); err != nil {
				sp.mu.Unlock()
				queuedWriteError(w, err)
				return
			}
		}
		if prev.AutoPickSeconds > 0 && ns.AutoPickSeconds == 0 {
			if err := sp.disableAllAutoPicksLocked(ns, sp.now()); err != nil {
				sp.mu.Unlock()
				queuedWriteError(w, err)
				return
			}
		} else {
			sp.st.Settings = ns
		}
		if resetFallback {
			sp.clearRouterStartupCancelledLocked()
			sp.routerProblem = ""
		} else if permissionsChanged {
			sp.advanceRouterLaunchGenLocked()
		}
		sp.invalidateRouterPrimaryProbeLocked()
		sp.syncNotifyStashSettingsLocked(ns.NotifyStash)
	}
	if body.Policies != nil {
		valid := []Policy{}
		for _, p := range body.Policies {
			if p.Source != "" && (p.Action == "respond" || p.Action == "candidate" || p.Action == "ignore") {
				valid = append(valid, p)
			}
		}
		sp.st.Policies = valid
	}
	sp.changed()
	settings, policies := cloneSettings(sp.st.Settings), clonePolicies(sp.st.Policies)
	unpaused := wasPaused && !settings.Paused
	startupResumed := wasStartupCancelled && !sp.routerStartupCancelled
	autoApproveOn := !wasAutoApprove && settings.AutoApproveCommand && !settings.Paused
	releaseStash := wasNotifyStash && !settings.NotifyStash
	sp.mu.Unlock()
	if unpaused || startupResumed || autoApproveOn || releaseStash {
		sp.wakeRouterLoop()
	}

	if body.Policies != nil && extHost != nil {
		extHost.pushSettings() // an ignored source has its requests no longer marked 在做了
	}
	if body.Settings != nil {
		sp.routerFilesWG.Add(1)
		go func() { // ROUTER.md quotes some settings (reply length, where workers go)
			defer sp.routerFilesWG.Done()
			if err := sp.writeRouterFiles(); err != nil {
				log.Printf("router files: %v", err)
			}
		}()
	}
	writeJSON(w, 200, map[string]any{"settings": settings, "policies": policies})
}

func (s *Server) superRestartRouter(w http.ResponseWriter, r *http.Request) {
	if err := s.currentSuper().RestartRouter(r.Context()); err != nil {
		var ce *cancelStartupError
		if errors.As(err, &ce) {
			writeJSON(w, ce.status, map[string]string{"error": ce.msg, "code": ce.code})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 202, map[string]any{"ok": true})
}

func (s *Server) superCancelRouterStartup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PaneID string `json:"pane_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "请求格式无效",
			"code":  "invalid_request",
		})
		return
	}
	if err := s.currentSuper().CancelRouterStartup(r.Context(), body.PaneID); err != nil {
		status := http.StatusInternalServerError
		code := "close_failed"
		msg := "未能关闭登录窗格，请稍后再试"
		var ce *cancelStartupError
		if errors.As(err, &ce) {
			status = ce.status
			if ce.code != "" {
				code = ce.code
			}
			if ce.msg != "" {
				msg = ce.msg
			}
		} else {
			log.Printf("cancel router startup: %v", err)
		}
		writeJSON(w, status, map[string]string{
			"error": msg,
			"code":  code,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) machineByName(n string) string {
	n = strings.TrimSpace(n)
	if n == "" || n == "hub" || n == "local" {
		return ""
	}
	for _, m := range s.herdr.Machines() {
		if m.ID == n || strings.EqualFold(m.Name, n) {
			return m.ID
		}
	}
	return n
}

// aliasesOwnModels: an alias brings its own model (the Router's, its own
// arguments too); the effort is still chosen with one.
func (ns *Settings) aliasesOwnModels() {
	if ns.RouterAlias != "" {
		ns.RouterArgs, ns.RouterModel = nil, ""
	}
	ns.WorkerAgentSettings.aliasOwnsModel()
}

// modelNameRe: model ids and effort names go onto a command line as one argument.
var modelNameRe = regexp.MustCompile(`^[A-Za-z0-9._:/@\[\]-]{0,120}$`)
