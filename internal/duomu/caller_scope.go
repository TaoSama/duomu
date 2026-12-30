package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const errScopeRefused = "scope_refused"

type callerTier uint8

const (
	// callerTierOwner covers local hub human/browser requests, main-chat Router
	// turns without external events, ordinary main-chat workers, and local
	// unmanaged panes when the Router is not serving an external turn.
	callerTierOwner callerTier = iota
	// callerTierOwnerExt covers owner-authenticated Feishu turns (mode=owner)
	// on either a dedicated/dispatched worker or the Router.
	callerTierOwnerExt
	// callerTierScopedExt covers non-owner/restricted/allowed external workers
	// and Router turns carrying non-owner external events.
	callerTierScopedExt
	// callerTierUnboundNode covers paired machine tokens without a recognized
	// managed pane, or unknown panes while Router liveness is uncertain during
	// an external turn.
	callerTierUnboundNode
	// callerTierEndedWorker covers panes/tokens belonging to an ended or
	// superseded worker generation.
	callerTierEndedWorker
)

// extCallerScope captures the server-verified caller identity and session scope
// used by `duomu context`, `ext_actions`, and `superShow`.
type extCallerScope struct {
	Tier                   callerTier
	Who                    string
	WorkerInstance         string
	IsWorker               bool
	Restricted             bool
	External               bool // matches paneCaller(r, pane, true)
	HasNonOwnerLarkRequest bool
	OwnerRequest           string // the owner's own Feishu request it works on, see ownerFeishuRequestLocked
	OwnerThread            string // the conversation OwnerRequest came from
	OwnerTurn              bool   // it is the assistant answering OwnerRequest
	draftMachine           string
	draft                  *Trigger
	AllowedConvs           map[string]bool            // conv IDs e.g. "larkx:chat_example_123"
	AllowedThreads         map[string]bool            // exact thread IDs e.g. "ext:larkx:chat_example_123#root1"
	AllowedTopics          map[string]map[string]bool // convID -> set of allowed topic root IDs
	AllowedThreadIDs       map[string]map[string]bool // convID -> set of allowed native Feishu thread IDs
	AllowedTriggers        map[string]bool            // trigger IDs explicitly bound to this caller
	PublicEpochs           map[string]uint64          // convID -> anchored LarkPublicEpoch from non-owner request
	DefaultTrigger         string
	DefaultConv            string
	DefaultTopic           string
}

// enforceConvScope reports whether this caller is confined to AllowedConvs and
// AllowedTopics/AllowedThreadIDs across context, ext_actions, and superShow.
func (sc extCallerScope) enforceConvScope() bool {
	return sc.Tier == callerTierScopedExt || (sc.Tier == callerTierOwnerExt && sc.IsWorker)
}

func requestPane(r *http.Request) string {
	if r == nil {
		return ""
	}
	if p := strings.TrimSpace(r.URL.Query().Get("pane")); p != "" {
		return p
	}
	return strings.TrimSpace(getDualHeader(r.Header, watchPaneHeader))
}

func (sc *extCallerScope) allowThread(thread string) {
	if thread == "" {
		return
	}
	ensureMap(&sc.AllowedThreads)
	sc.AllowedThreads[thread] = true
	if _, conv, ok := channelOf(thread); ok {
		sc.allowConv(conv, topicOf(thread))
	}
}

func (sc *extCallerScope) allowConv(conv, topic string) {
	if conv == "" {
		return
	}
	ensureMap(&sc.AllowedConvs)
	sc.AllowedConvs[conv] = true
	if sc.DefaultConv == "" {
		sc.DefaultConv = conv
		sc.DefaultTopic = topic
	}
	if topic != "" {
		ensureMap(&sc.AllowedTopics)
		if sc.AllowedTopics[conv] == nil {
			sc.AllowedTopics[conv] = map[string]bool{}
		}
		sc.AllowedTopics[conv][topic] = true
	}
}

func (sc *extCallerScope) allowNativeThreadID(conv, threadID string) {
	if conv == "" || threadID == "" {
		return
	}
	ensureMap(&sc.AllowedThreadIDs)
	if sc.AllowedThreadIDs[conv] == nil {
		sc.AllowedThreadIDs[conv] = map[string]bool{}
	}
	sc.AllowedThreadIDs[conv][threadID] = true
}

func (sc *extCallerScope) allowTrigger(id string) {
	if id == "" {
		return
	}
	ensureMap(&sc.AllowedTriggers)
	sc.AllowedTriggers[id] = true
	if sc.DefaultTrigger == "" {
		sc.DefaultTrigger = id
	}
}

func (sc *extCallerScope) absorbTriggerLocked(sp *Super, t *Trigger) {
	if t == nil {
		return
	}
	sc.allowTrigger(t.ID)
	th := t.effectiveExtThread()
	if strings.HasPrefix(th, extThreadPrefix) {
		sc.allowThread(th)
		if _, conv, ok := channelOf(th); ok {
			if t.LarkRequest != nil && t.LarkRequest.Actor != larkOwner {
				sc.HasNonOwnerLarkRequest = true
				if !t.LarkRequest.OtherTrigger && t.WatchReplyMode == "" {
					ensureMap(&sc.PublicEpochs)
					sc.PublicEpochs[conv] = t.LarkRequest.PublicEpoch
				}
			}
			if t.WatchOriginTopic != "" {
				sc.allowConv(conv, t.WatchOriginTopic)
			}
			if t.WatchOriginRootID != "" {
				sc.allowConv(conv, t.WatchOriginRootID)
			}
		}
	}
	if t.LarkRequestTrigger != "" && t.LarkRequestTrigger != t.ID {
		if orig := sp.callerTriggerLocked(t.LarkRequestTrigger); orig != nil {
			sc.absorbTriggerLocked(sp, orig)
		} else {
			sc.allowTrigger(t.LarkRequestTrigger)
		}
	}
	if a := t.DraftAuthScope; a != nil {
		if a.Thread != "" {
			sc.allowThread(a.Thread)
		}
		if a.Conv != "" {
			topic := ""
			if a.TopicLocked {
				topic = a.TopicID
			}
			sc.allowConv(a.Conv, topic)
			if a.TopicLocked && a.ThreadID != "" {
				sc.allowNativeThreadID(a.Conv, a.ThreadID)
			}
			if callerTier(a.CallerTier) == callerTierScopedExt {
				sc.HasNonOwnerLarkRequest = true
				if a.HasPublicEpoch {
					ensureMap(&sc.PublicEpochs)
					sc.PublicEpochs[a.Conv] = a.PublicEpoch
				}
			}
		}
	}
	if t.DraftRequest != nil && t.DraftRequest.ID != "" && t.DraftRequest.ID != t.ID {
		if orig := sp.callerTriggerLocked(t.DraftRequest.ID); orig != nil {
			sc.absorbTriggerLocked(sp, orig)
		} else {
			sc.allowTrigger(t.DraftRequest.ID)
		}
	}
}

// resolveCallerScope determines the authenticated caller's authority tier and
// allowed conversation/thread/trigger scope under a single lock acquisition.
//
// When a server-issued bound caller credential (wct.* for workers, rct.* for
// the Router) is presented, authorization is derived strictly from the bound
// credential and any client-supplied pane query/header is ignored.
func (s *Server) resolveCallerScope(r *http.Request, pane string) extCallerScope {
	if bc, isBound, valid := s.boundCaller(r); isBound {
		if !valid || s.sup == nil {
			return extCallerScope{Tier: callerTierUnboundNode, External: true}
		}
		sp := s.sup
		sp.mu.Lock()
		defer sp.mu.Unlock()
		switch bc.Kind {
		case "worker":
			w := sp.st.Workers[bc.WorkerName]
			if w == nil || w.Ended || w.InstanceID != bc.InstanceID || workerGeneration(w) != bc.Generation {
				return extCallerScope{Tier: callerTierEndedWorker, Who: bc.WorkerName, IsWorker: true, External: true}
			}
			return sp.workerCallerScopeLocked(w)
		case "router":
			return sp.routerCallerScopeLocked()
		default:
			return extCallerScope{Tier: callerTierUnboundNode, External: true}
		}
	}

	master, d := s.identity(r)
	machine := d != nil && d.Kind == "machine"
	browser := d != nil && d.Kind == "browser"
	pane = strings.TrimSpace(pane)
	if pane == "" {
		if machine {
			return extCallerScope{Tier: callerTierUnboundNode, External: true}
		}
		if master || browser || d == nil {
			return extCallerScope{Tier: callerTierOwner, Who: wbHuman}
		}
		return extCallerScope{Tier: callerTierUnboundNode, External: true}
	}
	if machine {
		pane = join(pane, d.ID)
	}
	sp := s.sup
	if sp == nil {
		if machine {
			return extCallerScope{Tier: callerTierUnboundNode, External: true}
		}
		return extCallerScope{Tier: callerTierOwner, Who: wbHuman}
	}
	agents, answered, listed := sp.agentsListed(withCachedLists(r.Context()))
	live := sp.byName(agents)
	sp.mu.Lock()
	defer sp.mu.Unlock()

	if name := sp.workerByPaneLocked(pane); name != "" {
		w := sp.st.Workers[name]
		return sp.workerCallerScopeLocked(w)
	}
	if live[routerName].Pane == pane {
		return sp.routerCallerScopeLocked()
	}
	if matched, ext := sp.endedWorkerOnPaneLocked(pane, true); matched {
		return extCallerScope{Tier: callerTierEndedWorker, IsWorker: true, External: ext}
	}
	if sp.routerTurn != nil && (sp.routerTurn.Pane == pane || sp.routerTurn.HandoffPane == pane) {
		return sp.routerCallerScopeLocked()
	}
	if t := sp.routerDraftLocked(); t != nil && t.Deliveries[routerName].Pane == pane {
		return sp.routerCallerScopeLocked()
	}
	if (!listed || !answered[sp.routerOnLocked()]) && sp.routerOnExternalLocked(true) {
		return extCallerScope{Tier: callerTierUnboundNode, External: true}
	}
	if machine {
		// Paired machine tokens with an unrecognized pane fail closed so an
		// unmanaged process on a remote node cannot escalate to owner.
		return extCallerScope{Tier: callerTierUnboundNode, External: true}
	}
	return extCallerScope{Tier: callerTierOwner}
}

func (sp *Super) workerCallerScopeLocked(w *Worker) extCallerScope {
	if w == nil {
		return extCallerScope{Tier: callerTierEndedWorker, IsWorker: true, External: true}
	}
	extWrite := sp.workerOnExternalLocked(w, true)
	sc := extCallerScope{
		Who:            w.Name,
		WorkerInstance: w.InstanceID,
		IsWorker:       true,
		Restricted:     w.Restricted,
		External:       extWrite,
	}
	hasExtContext := w.Restricted || w.Conv != "" || w.LarkRequestTrigger != "" || w.DraftTrigger != "" ||
		strings.HasPrefix(w.Thread, extThreadPrefix) || strings.HasPrefix(w.Thread, draftThreadPrefix)
	if !hasExtContext {
		for id, th := range sp.st.Threads {
			if strings.HasPrefix(id, extThreadPrefix) && slices.Contains(th.Subscribers, w.Name) {
				hasExtContext = true
				break
			}
		}
	}
	if !hasExtContext && !extWrite {
		sc.Tier = callerTierOwner
		return sc
	}
	if !extWrite {
		sc.Tier = callerTierOwnerExt
	} else {
		sc.Tier = callerTierScopedExt
	}
	if w.Conv != "" {
		conv, topic, _ := strings.Cut(w.Conv, extTopicSep)
		sc.allowConv(conv, topic)
		sc.allowThread(extThreadPrefix + w.Conv)
	}
	if strings.HasPrefix(w.Thread, extThreadPrefix) {
		sc.allowThread(w.Thread)
	}
	if w.ConvTrigger != "" {
		if t := sp.callerTriggerLocked(w.ConvTrigger); t != nil {
			sc.absorbTriggerLocked(sp, t)
		} else {
			sc.allowTrigger(w.ConvTrigger)
		}
	}
	if w.LarkRequestTrigger != "" {
		if t := sp.callerTriggerLocked(w.LarkRequestTrigger); t != nil {
			sc.absorbTriggerLocked(sp, t)
		} else {
			sc.allowTrigger(w.LarkRequestTrigger)
		}
	}
	for id, th := range sp.st.Threads {
		if strings.HasPrefix(id, extThreadPrefix) && slices.Contains(th.Subscribers, w.Name) {
			sc.allowThread(id)
		}
	}
	if t := sp.ownerFeishuRequestLocked(w); t != nil {
		sc.Tier, sc.OwnerRequest, sc.OwnerThread, sc.OwnerTurn = callerTierOwner, t.ID, t.Thread, w.ConvTrigger != ""
	}
	return sc
}

func (sp *Super) routerCallerScopeLocked() extCallerScope {
	if t := sp.routerDraftLocked(); t != nil {
		draft := *t
		sc := extCallerScope{Who: routerName, Tier: callerTierScopedExt, External: true, draft: &draft}
		sc.allowTrigger(t.ID)
		auth := t.DraftAuthScope
		sc.allowConv(auth.Conv, auth.TopicID)
		if auth.TopicLocked {
			sc.allowNativeThreadID(auth.Conv, auth.ThreadID)
		}
		if auth.HasPublicEpoch {
			sc.PublicEpochs = map[string]uint64{auth.Conv: auth.PublicEpoch}
		}
		return sc
	}

	extWrite := sp.routerOnExternalLocked(true)
	extRead := sp.routerOnExternalLocked(false)
	sc := extCallerScope{
		Who:      routerName,
		External: extWrite,
	}
	switch {
	case extWrite:
		sc.Tier = callerTierScopedExt
	case extRead:
		sc.Tier = callerTierOwnerExt
	default:
		sc.Tier = callerTierOwner
	}
	triggers := sp.routerUnsettledTriggersLocked()
	var extTriggerIDs []string
	for _, id := range triggers {
		if t := sp.callerTriggerLocked(id); t != nil {
			sc.absorbTriggerLocked(sp, t)
			if strings.HasPrefix(t.effectiveExtThread(), extThreadPrefix) {
				extTriggerIDs = append(extTriggerIDs, t.ID)
			}
		} else {
			sc.allowTrigger(id)
		}
	}
	if len(extTriggerIDs) == 1 {
		sc.DefaultTrigger = extTriggerIDs[0]
	} else if len(extTriggerIDs) > 1 {
		// Multiple external triggers in one turn: require explicit --re.
		sc.DefaultTrigger = ""
	}
	return sc
}

// resolvedAllowedTopics normalizes all allowed topic root IDs and native Feishu
// thread IDs for convID by cross-referencing conv.LatestTopic and local ext_msgs.
func (h *extHost) resolvedAllowedTopics(conv InboxConv, scope extCallerScope) (roots map[string]bool, threads map[string]bool) {
	rawTopics := scope.AllowedTopics[conv.ID]
	rawThreads := scope.AllowedThreadIDs[conv.ID]
	if len(rawTopics) == 0 && len(rawThreads) == 0 {
		return nil, nil
	}
	roots = make(map[string]bool, len(rawTopics))
	threads = make(map[string]bool, len(rawThreads))
	for k := range rawTopics {
		if k != "" {
			roots[k] = true
		}
	}
	for k := range rawThreads {
		if k != "" {
			threads[k] = true
		}
	}
	if conv.LatestTopic != nil {
		ltRoot := strings.TrimSpace(conv.LatestTopic.RootID)
		ltThread := strings.TrimSpace(conv.LatestTopic.ThreadID)
		ltReal := isRealNativeThreadID(ltThread, ltRoot, ltRoot)
		if (ltRoot != "" && roots[ltRoot]) || (ltReal && (threads[ltThread] || roots[ltThread])) {
			if ltRoot != "" {
				roots[ltRoot] = true
			}
			if ltReal {
				threads[ltThread] = true
			}
		}
	}
	if h != nil && h.store != nil {
		msgs := h.store.msgs(conv.ID, time.Time{})
		// Two passes handle bidirectional root_id <-> thread_id resolution.
		for pass := 0; pass < 2; pass++ {
			for _, m := range msgs {
				realTID := isRealNativeThreadID(m.ThreadID, m.ID, m.RootID)
				matched := (m.ID != "" && (roots[m.ID] || threads[m.ID])) ||
					(m.RootID != "" && (roots[m.RootID] || threads[m.RootID])) ||
					(realTID && (threads[m.ThreadID] || roots[m.ThreadID]))
				if !matched {
					continue
				}
				if m.RootID != "" {
					roots[m.RootID] = true
				} else if m.ID != "" && m.ThreadID != "" {
					roots[m.ID] = true
				}
				if realTID {
					threads[m.ThreadID] = true
				}
			}
		}
	}
	return roots, threads
}

func topicMatchesSets(msgID, rootID, threadID string, roots, threads map[string]bool) bool {
	if len(roots) == 0 && len(threads) == 0 {
		return true
	}
	if msgID != "" && (roots[msgID] || threads[msgID]) {
		return true
	}
	if rootID != "" && (roots[rootID] || threads[rootID]) {
		return true
	}
	if threadID != "" && (threads[threadID] || roots[threadID]) {
		return true
	}
	return false
}

func (h *extHost) localMsgTopicStatus(convID, msgID string, roots, threads map[string]bool) (found, allowed bool) {
	if h == nil || h.store == nil || convID == "" || msgID == "" {
		return false, false
	}
	for _, m := range h.store.msgs(convID, time.Time{}) {
		if m.ID == msgID || m.SourceID == msgID {
			return true, topicMatchesSets(m.ID, m.RootID, m.ThreadID, roots, threads)
		}
	}
	return false, false
}

func (h *extHost) localThreadConflictsWithAllowed(convID, threadID string, roots, threads map[string]bool) bool {
	if h == nil || h.store == nil || convID == "" || threadID == "" {
		return false
	}
	if threads[threadID] || roots[threadID] {
		return false
	}
	if c, ok := h.store.conv(convID); ok && c.LatestTopic != nil && c.LatestTopic.ThreadID == threadID {
		return !topicMatchesSets(c.LatestTopic.RootID, c.LatestTopic.RootID, c.LatestTopic.ThreadID, roots, threads)
	}
	for _, m := range h.store.msgs(convID, time.Time{}) {
		if m.ThreadID == threadID {
			return !topicMatchesSets(m.ID, m.RootID, m.ThreadID, roots, threads)
		}
	}
	return false
}

// historyMinTime intersects the request budget, draft snapshot and live grant.
func (sc extCallerScope) historyMinTime(c InboxConv, minTime time.Time) time.Time {
	tier := sc.Tier
	if sc.draft != nil {
		auth := sc.draft.DraftAuthScope
		tier = callerTier(auth.CallerTier)
		if auth.MinTime.After(minTime) {
			minTime = auth.MinTime
		}
	}
	if tier == callerTierScopedExt {
		if c.Ext == larkxID && c.LarkPublicOpenedAt.After(minTime) {
			minTime = c.LarkPublicOpenedAt
		}
		if c.Ext == larkBotID && c.BotOpenedAt.After(minTime) {
			minTime = c.BotOpenedAt
		}
	}
	return minTime
}

func (h *extHost) checkExtActionScope(id, name string, args map[string]any, scope extCallerScope) error {
	if scope.draft != nil && (id != larkxID || (name != "read_message" && name != "read_topic" && name != "read_messages")) {
		return extproto.Errorf(errScopeRefused, "代拟草稿只能读取原会话消息")
	}
	if id != larkxID {
		return nil
	}
	switch scope.Tier {
	case callerTierOwner:
		return nil
	case callerTierOwnerExt:
		if !scope.IsWorker {
			return nil
		}
	}
	// get_personal_tone and list_emojis contain no chat messages or other chats' metadata.
	if name == larkActionGetTone || name == "list_emojis" {
		return nil
	}
	if scope.Tier == callerTierEndedWorker {
		return extproto.Errorf(errScopeRefused, "已结束的会话无权执行 %s.%s", id, name)
	}
	if scope.Tier == callerTierUnboundNode {
		// Preserve ordinary node CLI poll contract for draft_message/get_draft
		// when no managed worker pane is attached; block all inbox/chat reads.
		if name == larkActionDraftMessage || name == larkActionGetDraft {
			return nil
		}
		return extproto.Errorf(errScopeRefused, "未绑定受信任会话凭据，拒绝执行 %s.%s", id, name)
	}

	// Scoped external callers (callerTierScopedExt and owner-triggered external workers):
	// strictly lock actions to AllowedConvs and the unified topic boundary.
	switch name {
	case larkActionListChats, larkActionSearchMessages:
		return extproto.Errorf(errScopeRefused, "外部或受限会话不能执行跨会话动作 %s.%s", id, name)
	case "search_users":
		if scope.Tier == callerTierOwnerExt && !scope.HasNonOwnerLarkRequest {
			return nil
		}
		return extproto.Errorf(errScopeRefused, "外部或受限会话不能执行全员搜人动作 %s.%s", id, name)
	case larkActionGetDraft:
		draftID := strings.TrimSpace(actionString(args, "id"))
		if draftID == "" {
			return nil // let checkArgs return invalid_params
		}
		d, err := h.lookupDraft(draftID)
		if err != nil {
			return fmt.Errorf("读取草稿 %s: %w", draftID, err)
		}
		if err := h.checkScopedGetDraft(id, name, d, scope); err != nil {
			return err
		}
		return nil
	case larkActionDraftMessage:
		if scope.IsWorker || scope.HasNonOwnerLarkRequest {
			chat := strings.TrimSpace(actionString(args, "chat"))
			if chat == "" {
				return nil // let checkArgs return invalid_params
			}
			cid := convID(larkxID, chat)
			if !scope.AllowedConvs[cid] {
				return extproto.Errorf(errScopeRefused, "外部或受限会话不能跨会话执行 %s.%s", id, name)
			}
			if scope.Tier == callerTierScopedExt && h.store != nil {
				if c, ok := h.store.conv(cid); ok {
					if ep, hasEpoch := scope.PublicEpochs[cid]; hasEpoch && (!c.larkPublic() || c.LarkPublicEpoch != ep) {
						return extproto.Errorf(errScopeRefused, "当前公开会话授权已变更，拒绝执行 %s.%s", id, name)
					}
				}
			}
		}
		return nil
	case "read_messages", "read_message", "read_topic", "get_chat", "list_chat_members", "add_chat_members", "message_readers",
		"download_media", "send_message", "edit_message", "send_images", "send_files",
		"react_message", "recall_message", "urgent_message", "calendar_rsvp":
		if name == "add_chat_members" && (scope.Tier != callerTierOwnerExt || scope.HasNonOwnerLarkRequest) {
			return extproto.Errorf(errScopeRefused, "外部或受限会话不能执行拉人动作 %s.%s", id, name)
		}
		rawChat, hasChat := args["chat"].(string)
		chat := strings.TrimSpace(rawChat)
		if !hasChat {
			return nil // let checkArgs return invalid_params
		}
		cid := convID(larkxID, chat)
		if chat == "" || !scope.AllowedConvs[cid] {
			return extproto.Errorf(errScopeRefused, "外部或受限会话不能跨会话执行 %s.%s（目标会话不在当前作用域内）", id, name)
		}
		if h.store != nil {
			if c, ok := h.store.conv(cid); ok {
				if scope.Tier == callerTierScopedExt {
					if ep, hasEpoch := scope.PublicEpochs[cid]; hasEpoch && (!c.larkPublic() || c.LarkPublicEpoch != ep) {
						return extproto.Errorf(errScopeRefused, "当前公开会话授权已变更，拒绝执行 %s.%s", id, name)
					}
				}
				if name == "read_messages" && strings.TrimSpace(actionString(args, "before")) != "" {
					return extproto.Errorf(errScopeRefused, "外部或受限会话不能在 %s.%s 中使用历史翻页游标，请使用受控 duomu context", id, name)
				}
				roots, threads := h.resolvedAllowedTopics(c, scope)
				topicLocked := len(roots) > 0 || len(threads) > 0
				if topicLocked {
					switch name {
					case "read_messages":
						if !c.TopicGroup || scope.draft != nil {
							return extproto.Errorf(errScopeRefused, "普通群话题会话不能读取群主时间线 %s.%s", id, name)
						}
					case "read_topic":
						mid := strings.TrimSpace(actionString(args, "message_id"))
						tid := strings.TrimSpace(actionString(args, "thread_id"))
						if mid != "" && !topicMatchesSets(mid, mid, "", roots, threads) {
							return extproto.Errorf(errScopeRefused, "话题会话不能跨话题读取 %s.%s", id, name)
						}
						if mid == "" && tid != "" && h.localThreadConflictsWithAllowed(cid, tid, roots, threads) {
							return extproto.Errorf(errScopeRefused, "话题会话不能跨话题读取 %s.%s", id, name)
						}
					case "read_message", "message_readers", "download_media",
						"edit_message", "react_message", "recall_message", "urgent_message", "calendar_rsvp":
						mid := strings.TrimSpace(actionString(args, "message_id"))
						if mid != "" {
							if found, allowed := h.localMsgTopicStatus(cid, mid, roots, threads); found && !allowed {
								return extproto.Errorf(errScopeRefused, "话题会话不能跨话题访问消息 %s.%s", id, name)
							}
						}
					case "send_message", "send_images", "send_files":
						if !c.TopicGroup {
							replyTo := strings.TrimSpace(actionString(args, "reply_to"))
							if replyTo == "" {
								return extproto.Errorf(errScopeRefused, "普通群话题会话发送消息必须限定在当前话题内 %s.%s", id, name)
							}
							if found, allowed := h.localMsgTopicStatus(cid, replyTo, roots, threads); found && !allowed {
								return extproto.Errorf(errScopeRefused, "普通群话题会话不能跨话题回复 %s.%s", id, name)
							}
						}
					}
				}
			}
		}
		return nil
	case "read_doc_comments", "draft_doc_reply", "reply_doc_comment":
		token := strings.TrimSpace(actionString(args, "token"))
		feedID := strings.TrimSpace(actionString(args, "feed_id"))
		if token == "" || feedID == "" {
			return nil // let checkArgs return invalid_params
		}
		if h.store != nil {
			for cid := range scope.AllowedConvs {
				if c, ok := h.store.conv(cid); ok && c.Kind == "doc" && c.Doc != nil &&
					c.Doc.Token == token && c.Doc.FeedID == feedID {
					return nil
				}
			}
		}
		return extproto.Errorf(errScopeRefused, "外部或受限会话不能跨文档执行 %s.%s", id, name)
	case "mark_read":
		// mark_read takes a list of chats; ensure every target chat is in scope.
		if raw, ok := args["chats"].([]any); ok {
			for _, item := range raw {
				chat, _ := item.(string)
				cid := convID(larkxID, strings.TrimSpace(chat))
				if !scope.AllowedConvs[cid] {
					return extproto.Errorf(errScopeRefused, "外部或受限会话不能跨会话执行 %s.%s", id, name)
				}
			}
		}
		return nil
	default:
		return nil
	}
}

func (h *extHost) checkScopedGetDraft(id, name string, d *inboxDraft, scope extCallerScope) error {
	if d == nil || d.continuation == nil || d.authScope == nil || scope.Who == "" ||
		d.continuation.Target != scope.Who {
		return extproto.Errorf(errScopeRefused, "外部或受限会话不能读取不属于当前会话的草稿 %s.%s", id, name)
	}
	auth := d.authScope
	if scope.IsWorker {
		if scope.WorkerInstance == "" || auth.WorkerInstance == "" || auth.WorkerInstance != scope.WorkerInstance {
			return extproto.Errorf(errScopeRefused, "外部或受限会话不能读取不属于当前实例的草稿 %s.%s", id, name)
		}
	} else {
		if auth.WorkerInstance != "" || d.continuation.Request == nil || !scope.AllowedTriggers[d.continuation.Request.ID] {
			return extproto.Errorf(errScopeRefused, "外部或受限会话不能读取不属于当前回合的草稿 %s.%s", id, name)
		}
	}
	if auth.Conv == "" || auth.Conv != d.Conv || !scope.AllowedConvs[auth.Conv] ||
		auth.Thread == "" || auth.Thread != d.continuation.Thread || !scope.AllowedThreads[auth.Thread] {
		return extproto.Errorf(errScopeRefused, "外部或受限会话不能读取不属于当前会话的草稿 %s.%s", id, name)
	}
	switch callerTier(auth.CallerTier) {
	case callerTierScopedExt:
		if auth.MinTime.IsZero() {
			return extproto.Errorf(errScopeRefused, "受限草稿缺少有效时间范围证明，拒绝执行 %s.%s", id, name)
		}
	case callerTierOwnerExt:
		if !scope.IsWorker || scope.Restricted || scope.HasNonOwnerLarkRequest {
			return extproto.Errorf(errScopeRefused, "受限会话不能读取主人权限生成的草稿 %s.%s", id, name)
		}
	default:
		return extproto.Errorf(errScopeRefused, "草稿缺少受限来源证明，拒绝执行 %s.%s", id, name)
	}
	if h.store == nil {
		return extproto.Errorf(errScopeRefused, "无法核验会话实时授权，拒绝执行 %s.%s", id, name)
	}
	c, ok := h.store.conv(auth.Conv)
	if !ok {
		return extproto.Errorf(errScopeRefused, "目标会话授权已缺失，拒绝执行 %s.%s", id, name)
	}
	if auth.HasPublicEpoch {
		if c.Ext == larkxID && (!c.larkPublic() || c.LarkPublicEpoch != auth.PublicEpoch) {
			return extproto.Errorf(errScopeRefused, "当前公开会话授权已变更，拒绝执行 %s.%s", id, name)
		}
		if c.Ext == larkBotID && (!c.On || c.LarkPublicEpoch != auth.PublicEpoch) {
			return extproto.Errorf(errScopeRefused, "当前公开会话授权已变更，拒绝执行 %s.%s", id, name)
		}
		if ep, hasCurrent := scope.PublicEpochs[auth.Conv]; hasCurrent && ep != auth.PublicEpoch {
			return extproto.Errorf(errScopeRefused, "当前公开会话授权已变更，拒绝执行 %s.%s", id, name)
		}
	} else if ep, hasCurrent := scope.PublicEpochs[auth.Conv]; hasCurrent {
		if c.Ext == larkxID && (!c.larkPublic() || c.LarkPublicEpoch != ep) {
			return extproto.Errorf(errScopeRefused, "当前公开会话授权已变更，拒绝执行 %s.%s", id, name)
		}
		if callerTier(auth.CallerTier) == callerTierScopedExt {
			return extproto.Errorf(errScopeRefused, "草稿缺少公开授权代次证明，拒绝执行 %s.%s", id, name)
		}
	}
	if callerTier(auth.CallerTier) == callerTierScopedExt {
		if c.Ext == larkxID && !c.LarkPublicOpenedAt.IsZero() && auth.MinTime.Before(c.LarkPublicOpenedAt) {
			return extproto.Errorf(errScopeRefused, "公开会话开放时间已更新，拒绝执行 %s.%s", id, name)
		}
		if c.Ext == larkBotID && !c.BotOpenedAt.IsZero() && auth.MinTime.Before(c.BotOpenedAt) {
			return extproto.Errorf(errScopeRefused, "公开会话开放时间已更新，拒绝执行 %s.%s", id, name)
		}
	}
	roots, threads := h.resolvedAllowedTopics(c, scope)
	if len(roots) > 0 || len(threads) > 0 {
		if !auth.TopicLocked || (auth.TopicID == "" && auth.ThreadID == "") ||
			!topicMatchesSets(auth.TopicID, auth.TopicID, auth.ThreadID, roots, threads) {
			return extproto.Errorf(errScopeRefused, "话题会话不能读取超出当前话题范围的草稿 %s.%s", id, name)
		}
	}
	return nil
}

// precheckExtActionMessageTopic enforces the unified topic boundary BEFORE
// executing single-message actions (such as message_readers or message writes)
// whose result does not carry root_id/thread_id metadata. If the message is not
// cached locally, it queries the live message metadata and fails closed unless
// the message belongs to the caller's allowed topic.
func (h *extHost) precheckExtActionMessageTopic(ctx context.Context, r *extRun, id, name string, args map[string]any, scope extCallerScope) error {
	if id != larkxID || !scope.enforceConvScope() || h.store == nil {
		return nil
	}
	var midKey string
	switch name {
	case "message_readers", "download_media", "edit_message", "react_message", "recall_message", "urgent_message", "calendar_rsvp":
		midKey = "message_id"
	case "send_message", "send_images", "send_files":
		midKey = "reply_to"
	default:
		return nil
	}
	chat := strings.TrimSpace(actionString(args, "chat"))
	mid := strings.TrimSpace(actionString(args, midKey))
	if chat == "" || mid == "" {
		return nil
	}
	cid := convID(larkxID, chat)
	c, ok := h.store.conv(cid)
	if !ok {
		return extproto.Errorf(errScopeRefused, "无法校验目标消息所属话题，拒绝执行 %s.%s", id, name)
	}
	if midKey == "reply_to" && c.TopicGroup {
		return nil
	}
	roots, threads := h.resolvedAllowedTopics(c, scope)
	if len(roots) == 0 && len(threads) == 0 {
		return nil
	}
	if topicMatchesSets(mid, mid, "", roots, threads) {
		return nil
	}
	if found, allowed := h.localMsgTopicStatus(cid, mid, roots, threads); found {
		if allowed {
			return nil
		}
		return extproto.Errorf(errScopeRefused, "话题会话不能跨话题执行 %s.%s", id, name)
	}
	if r == nil || !r.running() || !r.man.has(capLarkInbox) {
		return extproto.Errorf(errScopeRefused, "无法核验消息所属话题，拒绝执行 %s.%s", id, name)
	}
	var res extproto.InboxLarkActionResult
	checkCtx, cancel := context.WithTimeout(ctx, contextLiveTimeout)
	err := r.call(checkCtx, extproto.MInboxLarkAction, extproto.InboxLarkActionRequest{
		ChatID:    c.Chat,
		Action:    "read_message",
		MessageID: mid,
	}, &res)
	cancel()
	if err != nil || len(res.Messages) == 0 {
		return extproto.Errorf(errScopeRefused, "无法核验消息所属话题，拒绝执行 %s.%s", id, name)
	}
	for _, m := range res.Messages {
		if m.ID == mid && topicMatchesSets(m.ID, m.RootID, m.ThreadID, roots, threads) {
			return nil
		}
	}
	return extproto.Errorf(errScopeRefused, "话题会话不能跨话题执行 %s.%s", id, name)
}

// stripViewOriginal recursively removes cached recalled originals
// (view.original) from decoded JSON message payloads so agents never receive
// human-only show_recalled content.
func stripViewOriginal(v any) {
	switch x := v.(type) {
	case map[string]any:
		if view, ok := x["view"].(map[string]any); ok {
			delete(view, "original")
		}
		for _, child := range x {
			stripViewOriginal(child)
		}
	case []any:
		for _, child := range x {
			stripViewOriginal(child)
		}
	}
}

func actionMsgTimestamp(m map[string]any) (time.Time, bool) {
	raw, _ := m["at"].(string)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func actionMsgIsRecalled(m map[string]any, recalled map[string]bool) bool {
	if id, _ := m["id"].(string); id != "" && recalled[id] {
		return true
	}
	if view, ok := m["view"].(map[string]any); ok {
		if kind, _ := view["kind"].(string); kind == "recalled" {
			return true
		}
	}
	return false
}

// verifyExtActionResultScope enforces authoritative post-RPC topic, time
// window, budget, pagination, and recall/view.original checks on read_messages,
// read_message, and read_topic results before returning them to a scoped caller.
func (h *extHost) verifyExtActionResultScope(ctx context.Context, id, name string, args map[string]any, scope extCallerScope, out *extproto.ActionResult) error {
	if id != larkxID || out == nil || !scope.enforceConvScope() || h.store == nil {
		return nil
	}
	if name != "read_message" && name != "read_topic" && name != "read_messages" {
		return nil
	}
	chat := strings.TrimSpace(actionString(args, "chat"))
	cid := convID(larkxID, chat)
	c, ok := h.store.conv(cid)
	if !ok {
		return extproto.Errorf(errScopeRefused, "目标会话不在当前作用域内，拒绝返回 %s.%s 结果", id, name)
	}
	now := time.Now()
	if h.s != nil && h.s.sup != nil {
		now = h.s.sup.now()
	}
	recalled, recErr := h.store.recalledMsgIDsContext(ctx, cid, now)
	if recErr != nil {
		return extproto.Errorf(errScopeRefused, "无法核验撤回状态，拒绝返回 %s.%s 结果", id, name)
	}
	roots, threads := h.resolvedAllowedTopics(c, scope)
	topicLocked := len(roots) > 0 || len(threads) > 0

	minTime := scope.historyMinTime(c, now.Add(-time.Duration(contextMaxDays)*24*time.Hour))
	inWindow := func(m map[string]any) bool {
		ts, ok := actionMsgTimestamp(m)
		return ok && !ts.Before(minTime) && !ts.After(now)
	}
	if scope.draft != nil {
		if ep, ok := scope.PublicEpochs[cid]; ok && (!c.larkPublic() || c.LarkPublicEpoch != ep) {
			return extproto.Errorf(errScopeRefused, "当前公开会话授权已变更")
		}
		if len(out.Items) == 0 {
			return extproto.Errorf(errScopeRefused, "无法核验草稿的消息范围")
		}
		out.Files = nil
		out.Items = out.Items[:1]
	}

	if name == "read_message" {
		if len(out.Items) == 0 {
			if topicLocked || scope.draft != nil {
				return extproto.Errorf(errScopeRefused, "无法核验消息所属话题，拒绝执行 %s.%s", id, name)
			}
			return nil
		}
		var msgMap map[string]any
		if err := json.Unmarshal(out.Items[0], &msgMap); err != nil {
			if topicLocked || scope.draft != nil {
				return extproto.Errorf(errScopeRefused, "无法核验消息所属话题，拒绝执行 %s.%s", id, name)
			}
			return nil
		}
		if actionMsgIsRecalled(msgMap, recalled) {
			return extproto.Errorf(extproto.ErrMessageRecalled, "该消息已撤回或移除")
		}
		msgID, _ := msgMap["id"].(string)
		rootID, _ := msgMap["root_id"].(string)
		threadID, _ := msgMap["thread_id"].(string)
		if topicLocked && !topicMatchesSets(msgID, rootID, threadID, roots, threads) {
			return extproto.Errorf(errScopeRefused, "话题会话不能跨话题读取消息 %s.%s", id, name)
		}
		if scope.draft != nil {
			if !inWindow(msgMap) || msgID != strings.TrimSpace(actionString(args, "message_id")) {
				return extproto.Errorf(errScopeRefused, "消息超出草稿的读取范围")
			}
			txt, _ := msgMap["text"].(string)
			if strings.TrimSpace(txt) == "" {
				txt, _ = msgMap["preview"].(string)
			}
			out.Text = clipRunes(txt, 500)
		}
		stripViewOriginal(msgMap)
		if sanitized, err := json.Marshal(msgMap); err == nil {
			out.Items[0] = sanitized
		}
		return nil
	}

	if name == "read_messages" {
		if len(out.Items) == 0 {
			return nil
		}
		var payload map[string]any
		if err := json.Unmarshal(out.Items[0], &payload); err != nil {
			return extproto.Errorf(errScopeRefused, "无法校验 %s.%s 返回内容", id, name)
		}
		rawMsgs, _ := payload["messages"].([]any)
		filtered := make([]any, 0, len(rawMsgs))
		for _, item := range rawMsgs {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if actionMsgIsRecalled(m, recalled) {
				continue
			}
			if !inWindow(m) {
				continue
			}
			stripViewOriginal(m)
			filtered = append(filtered, m)
		}
		if len(filtered) > contextDefaultLimit {
			filtered = filtered[len(filtered)-contextDefaultLimit:]
		}
		if scope.draft != nil {
			payload = map[string]any{}
		}
		payload["messages"] = filtered
		delete(payload, "before")
		delete(payload, "next_before")
		payload["has_more"] = false
		if sanitized, err := json.Marshal(payload); err == nil {
			out.Items[0] = sanitized
		}
		// Rebuild out.Text exclusively from the sanitized, in-window messages
		// so recalled or out-of-window previews can never leak through summary text.
		previews := make([]string, 0, 3)
		for i := 0; i < len(filtered) && len(previews) < 3; i++ {
			m, _ := filtered[i].(map[string]any)
			txt, _ := m["text"].(string)
			if strings.TrimSpace(txt) == "" {
				txt, _ = m["preview"].(string)
			}
			if txt = strings.TrimSpace(txt); txt != "" {
				previews = append(previews, clipRunes(txt, 60))
			}
		}
		summary := "会话 " + chat + " 近期 " + strconv.Itoa(len(filtered)) + " 条消息"
		if len(previews) > 0 {
			summary += "：" + strings.Join(previews, "；")
		}
		out.Text = summary
		return nil
	}

	// read_topic: verify returned topic membership (when topicLocked), filter
	// recalled messages, and strip view.original.
	if len(out.Items) == 0 {
		if topicLocked || scope.draft != nil {
			return extproto.Errorf(errScopeRefused, "无法核验话题归属，拒绝执行 %s.%s", id, name)
		}
		return nil
	}
	var payload map[string]any
	if err := json.Unmarshal(out.Items[0], &payload); err != nil {
		if topicLocked || scope.draft != nil {
			return extproto.Errorf(errScopeRefused, "无法核验话题归属，拒绝执行 %s.%s", id, name)
		}
		return nil
	}
	rawMsgs, _ := payload["messages"].([]any)
	if topicLocked && len(rawMsgs) == 0 {
		return extproto.Errorf(errScopeRefused, "无法核验话题归属，拒绝执行 %s.%s", id, name)
	}
	filtered := make([]any, 0, len(rawMsgs))
	for _, item := range rawMsgs {
		m, ok := item.(map[string]any)
		if !ok {
			if topicLocked {
				return extproto.Errorf(errScopeRefused, "无法核验话题归属，拒绝执行 %s.%s", id, name)
			}
			continue
		}
		msgID, _ := m["id"].(string)
		rootID, _ := m["root_id"].(string)
		threadID, _ := m["thread_id"].(string)
		if topicLocked && !topicMatchesSets(msgID, rootID, threadID, roots, threads) {
			return extproto.Errorf(errScopeRefused, "话题会话不能跨话题读取 %s.%s", id, name)
		}
		if actionMsgIsRecalled(m, recalled) || scope.draft != nil && !inWindow(m) {
			continue
		}
		stripViewOriginal(m)
		filtered = append(filtered, m)
	}
	if scope.draft != nil {
		payload = map[string]any{}
	}
	payload["messages"] = filtered
	if sanitized, err := json.Marshal(payload); err == nil {
		out.Items[0] = sanitized
	}
	tid := strings.TrimSpace(actionString(args, "thread_id"))
	if tid == "" {
		tid = strings.TrimSpace(actionString(args, "message_id"))
	}
	out.Text = "话题 " + tid + " 读取到 " + strconv.Itoa(len(filtered)) + " 条消息"
	return nil
}

// isPrivateAsk: questions asked privately in the workbench never leave it.
func (sp *Super) isPrivateAsk(id string) bool {
	if id == wbAskThread || strings.HasPrefix(id, wbAskIDPrefix) {
		return true
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	t := sp.lookupTriggerLocked(id)
	return t != nil && (t.Thread == wbAskThread || t.Source == wbAskSource)
}

// ShowForScope enforces caller session boundaries on GET /api/super/show/{id}.
// Returns (output, HTTP status code).
func (sp *Super) ShowForScope(ctx context.Context, id string, before int64, scope extCallerScope) (string, int) {
	if scope.OwnerRequest != "" && sp.isPrivateAsk(id) {
		return "", http.StatusForbidden
	}
	if scope.Tier == callerTierOwner || (scope.Tier == callerTierOwnerExt && !scope.IsWorker) {
		if out, ok := sp.Show(ctx, id, before); ok {
			return out, http.StatusOK
		}
		return "", http.StatusNotFound
	}
	if scope.Tier == callerTierEndedWorker || scope.Tier == callerTierUnboundNode {
		return "", http.StatusForbidden
	}

	sp.mu.Lock()
	t := sp.lookupTriggerLocked(id)
	if t != nil {
		allowed := sp.canScopeShowTriggerLocked(t, scope)
		if !allowed {
			sp.mu.Unlock()
			return "", http.StatusForbidden
		}
		out := sp.renderTriggerShowLocked(t)
		sp.mu.Unlock()
		return out, http.StatusOK
	}

	// Non-owner / restricted external callers may only show triggers in scope,
	// never full thread listings or arbitrary worker details.
	if scope.Tier == callerTierScopedExt {
		sp.mu.Unlock()
		return "", http.StatusForbidden
	}

	// callerTierOwnerExt worker: allow own thread listing or own worker detail.
	if scope.AllowedThreads[id] {
		if out, ok := sp.showThreadLocked(id, before); ok {
			sp.mu.Unlock()
			return out, http.StatusOK
		}
		sp.mu.Unlock()
		return "", http.StatusNotFound
	}
	if id == scope.Who {
		if w := sp.st.Workers[id]; w != nil {
			worker := *w
			lastActive := latestWorkerActivity(w.CreatedAt, w.ReportAt)
			sp.mu.Unlock()
			return sp.showWorker(ctx, worker, lastActive), http.StatusOK
		}
	}
	sp.mu.Unlock()
	return "", http.StatusForbidden
}

func (sp *Super) triggerMatchesAllowedTopicLocked(convID string, t *Trigger, scope extCallerScope) bool {
	if t == nil {
		return false
	}
	th := t.effectiveExtThread()
	if scope.AllowedThreads[th] {
		return true
	}
	topic := topicOf(th)
	if topic == "" {
		if t.WatchOriginTopic != "" {
			topic = t.WatchOriginTopic
		} else if t.WatchOriginRootID != "" {
			topic = t.WatchOriginRootID
		}
	}
	var c InboxConv
	if sp.s != nil && sp.s.ext != nil && sp.s.ext.store != nil {
		c, _ = sp.s.ext.store.conv(convID)
	}
	if c.ID == "" {
		c.ID = convID
	}
	var roots, threads map[string]bool
	if sp.s != nil && sp.s.ext != nil {
		roots, threads = sp.s.ext.resolvedAllowedTopics(c, scope)
	} else {
		roots = scope.AllowedTopics[convID]
		threads = scope.AllowedThreadIDs[convID]
	}
	if len(roots) == 0 && len(threads) == 0 {
		return true
	}
	if topic == "" {
		return false
	}
	return topicMatchesSets(topic, topic, topic, roots, threads)
}

func (sp *Super) canScopeShowTriggerLocked(t *Trigger, scope extCallerScope) bool {
	if t == nil {
		return false
	}
	if scope.AllowedTriggers[t.ID] {
		return true
	}
	if scope.draft != nil {
		return false
	}
	if scope.IsWorker && scope.Who != "" {
		if d, ok := t.Deliveries[scope.Who]; ok && d.Pane != "" {
			return true
		}
		if slices.Contains(t.Targets, scope.Who) {
			return true
		}
	}
	th := t.effectiveExtThread()
	if !strings.HasPrefix(th, extThreadPrefix) {
		return false
	}
	_, conv, ok := channelOf(th)
	if !ok || !scope.AllowedConvs[conv] {
		return false
	}
	if scope.Tier == callerTierOwnerExt {
		// Whole-chat owner workers may read triggers in their own chat;
		// topic-bound owner workers stay confined to their normalized topic.
		if len(scope.AllowedTopics[conv]) > 0 || len(scope.AllowedThreadIDs[conv]) > 0 {
			return sp.triggerMatchesAllowedTopicLocked(conv, t, scope)
		}
		return true
	}
	// callerTierScopedExt: must match the caller's allowed thread/topic, must not
	// be an owner trigger, and must match the conversation's active public epoch.
	if !scope.AllowedThreads[th] && !sp.triggerMatchesAllowedTopicLocked(conv, t, scope) {
		return false
	}
	if t.LarkRequest != nil && t.LarkRequest.Actor == larkOwner {
		return false
	}
	if sp.s != nil && sp.s.ext != nil && sp.s.ext.store != nil {
		if c, ok := sp.s.ext.store.conv(conv); ok && t.LarkRequest != nil && !t.LarkRequest.OtherTrigger && t.WatchReplyMode == "" {
			if c.LarkPublicEpoch > 0 && t.LarkRequest.PublicEpoch != c.LarkPublicEpoch {
				return false
			}
			if c.Ext == larkxID && !c.larkPublic() {
				return false
			}
		}
	}
	return true
}
