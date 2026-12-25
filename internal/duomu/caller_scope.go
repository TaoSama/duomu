package duomu

import (
	"context"
	"net/http"
	"slices"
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
	// callerTierEndedWorker covers panes still mapped to an ended worker.
	callerTierEndedWorker
)

// extCallerScope captures the server-verified caller identity and session scope
// used by `duomu context`, `ext_actions`, and `superShow`.
type extCallerScope struct {
	Tier                   callerTier
	Who                    string
	IsWorker               bool
	External               bool // matches paneCaller(r, pane, true)
	HasNonOwnerLarkRequest bool
	AllowedConvs           map[string]bool            // conv IDs e.g. "larkx:chat_example_123"
	AllowedThreads         map[string]bool            // exact thread IDs e.g. "ext:larkx:chat_example_123#root1"
	AllowedTopics          map[string]map[string]bool // convID -> set of allowed topic root IDs
	AllowedTriggers        map[string]bool            // trigger IDs explicitly bound to this caller
	PublicEpochs           map[string]uint64          // convID -> anchored LarkPublicEpoch from non-owner request
	DefaultTrigger         string
	DefaultConv            string
	DefaultTopic           string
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
	if sc.AllowedThreads == nil {
		sc.AllowedThreads = map[string]bool{}
	}
	sc.AllowedThreads[thread] = true
	if _, conv, ok := channelOf(thread); ok {
		sc.allowConv(conv, topicOf(thread))
	}
}

func (sc *extCallerScope) allowConv(conv, topic string) {
	if conv == "" {
		return
	}
	if sc.AllowedConvs == nil {
		sc.AllowedConvs = map[string]bool{}
	}
	sc.AllowedConvs[conv] = true
	if sc.DefaultConv == "" {
		sc.DefaultConv = conv
		sc.DefaultTopic = topic
	}
	if topic != "" {
		if sc.AllowedTopics == nil {
			sc.AllowedTopics = map[string]map[string]bool{}
		}
		if sc.AllowedTopics[conv] == nil {
			sc.AllowedTopics[conv] = map[string]bool{}
		}
		sc.AllowedTopics[conv][topic] = true
	}
}

func (sc *extCallerScope) allowTrigger(id string) {
	if id == "" {
		return
	}
	if sc.AllowedTriggers == nil {
		sc.AllowedTriggers = map[string]bool{}
	}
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
					if sc.PublicEpochs == nil {
						sc.PublicEpochs = map[string]uint64{}
					}
					sc.PublicEpochs[conv] = t.LarkRequest.PublicEpoch
				}
			}
		}
	}
	if t.WatchOriginTopic != "" {
		if _, conv, ok := channelOf(th); ok {
			sc.allowConv(conv, t.WatchOriginTopic)
		}
	} else if t.WatchOriginRootID != "" {
		if _, conv, ok := channelOf(th); ok {
			sc.allowConv(conv, t.WatchOriginRootID)
		}
	}
	if t.LarkRequestTrigger != "" && t.LarkRequestTrigger != t.ID {
		if orig := sp.callerTriggerLocked(t.LarkRequestTrigger); orig != nil {
			sc.absorbTriggerLocked(sp, orig)
		} else {
			sc.allowTrigger(t.LarkRequestTrigger)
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
func (s *Server) resolveCallerScope(r *http.Request, pane string) extCallerScope {
	master, d := s.identity(r)
	machine := d != nil && d.Kind == "machine"
	browser := d != nil && d.Kind == "browser"
	pane = strings.TrimSpace(pane)
	if pane == "" {
		if master || browser || d == nil {
			if machine {
				return extCallerScope{Tier: callerTierUnboundNode, External: true}
			}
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
	if (!listed || !answered[sp.routerOnLocked()]) && sp.routerOnExternalLocked(true) {
		return extCallerScope{Tier: callerTierUnboundNode, External: true}
	}
	if machine {
		return extCallerScope{Tier: callerTierUnboundNode, External: false}
	}
	return extCallerScope{Tier: callerTierOwner}
}

func (sp *Super) workerCallerScopeLocked(w *Worker) extCallerScope {
	if w == nil {
		return extCallerScope{Tier: callerTierEndedWorker, IsWorker: true, External: true}
	}
	extWrite := sp.workerOnExternalLocked(w, true)
	sc := extCallerScope{
		Who:      w.Name,
		IsWorker: true,
		External: extWrite,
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
	return sc
}

func (sp *Super) routerCallerScopeLocked() extCallerScope {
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

func (h *extHost) checkExtActionScope(id, name string, args map[string]any, scope extCallerScope) error {
	if id != larkxID {
		return nil
	}
	switch scope.Tier {
	case callerTierOwner, callerTierOwnerExt:
		return nil
	}
	// get_personal_tone and list_emojis contain no chat messages or other chats' metadata.
	if name == larkActionGetTone || name == "list_emojis" {
		return nil
	}
	if scope.Tier == callerTierEndedWorker {
		if !scope.External {
			return nil
		}
		return extproto.Errorf(errScopeRefused, "已结束的外部会话无权执行 %s.%s", id, name)
	}
	if scope.Tier == callerTierUnboundNode {
		// Preserve ordinary node CLI poll contract for draft_message/get_draft
		// when no managed worker pane is attached; block all inbox/chat reads.
		if name == larkActionDraftMessage || name == larkActionGetDraft {
			return nil
		}
		return extproto.Errorf(errScopeRefused, "未绑定受信任会话窗格，拒绝执行 %s.%s", id, name)
	}

	// callerTierScopedExt: strictly lock reads to the caller's own conversation/topic.
	switch name {
	case larkActionListChats, larkActionSearchMessages, larkActionGetDraft:
		return extproto.Errorf(errScopeRefused, "外部或受限会话不能执行跨会话只读动作 %s.%s", id, name)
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
		}
		return nil
	case "read_messages", "read_message", "read_topic", "get_chat", "list_chat_members", "message_readers":
		rawChat, hasChat := args["chat"].(string)
		chat := strings.TrimSpace(rawChat)
		if !hasChat {
			return nil // let checkArgs return invalid_params
		}
		cid := convID(larkxID, chat)
		if chat == "" || !scope.AllowedConvs[cid] {
			return extproto.Errorf(errScopeRefused, "外部或受限会话不能跨会话读取 %s.%s（目标会话不在当前作用域内）", id, name)
		}
		if h.store != nil {
			if c, ok := h.store.conv(cid); ok {
				if ep, hasEpoch := scope.PublicEpochs[cid]; hasEpoch && (!c.larkPublic() || c.LarkPublicEpoch != ep) {
					return extproto.Errorf(errScopeRefused, "当前公开会话授权已变更，拒绝执行 %s.%s", id, name)
				}
				if !c.TopicGroup {
					if allowed := scope.AllowedTopics[cid]; len(allowed) > 0 {
						switch name {
						case "read_messages":
							return extproto.Errorf(errScopeRefused, "普通群受限话题会话不能读取群主时间线 %s.%s", id, name)
						case "read_topic":
							mid := strings.TrimSpace(actionString(args, "message_id"))
							tid := strings.TrimSpace(actionString(args, "thread_id"))
							if mid != "" && !allowed[mid] {
								return extproto.Errorf(errScopeRefused, "普通群受限话题会话不能跨话题读取 %s.%s", id, name)
							}
							if mid == "" && tid != "" && !allowed[tid] && !h.threadMatchesAllowedTopic(cid, tid, allowed) {
								return extproto.Errorf(errScopeRefused, "普通群受限话题会话不能跨话题读取 %s.%s", id, name)
							}
						}
					}
				}
			}
		}
		return nil
	case "read_doc_comments", "draft_doc_reply":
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
		return extproto.Errorf(errScopeRefused, "外部或受限会话不能跨文档读取 %s.%s", id, name)
	default:
		return nil
	}
}

func (h *extHost) threadMatchesAllowedTopic(convID, threadID string, allowed map[string]bool) bool {
	if h == nil || h.store == nil || threadID == "" || len(allowed) == 0 {
		return false
	}
	if c, ok := h.store.conv(convID); ok && c.LatestTopic != nil &&
		c.LatestTopic.ThreadID == threadID && allowed[c.LatestTopic.RootID] {
		return true
	}
	for _, m := range h.store.msgs(convID, time.Time{}) {
		if m.ThreadID == threadID && (allowed[m.RootID] || allowed[m.ID]) {
			return true
		}
	}
	return false
}

// ShowForScope enforces caller session boundaries on GET /api/super/show/{id}.
// Returns (output, HTTP status code).
func (sp *Super) ShowForScope(ctx context.Context, id string, before int64, scope extCallerScope) (string, int) {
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

func (sp *Super) canScopeShowTriggerLocked(t *Trigger, scope extCallerScope) bool {
	if t == nil {
		return false
	}
	if scope.AllowedTriggers[t.ID] {
		return true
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
	if scope.Tier == callerTierOwnerExt {
		if scope.AllowedThreads[th] {
			return true
		}
		if _, conv, ok := channelOf(th); ok && scope.AllowedConvs[conv] {
			return true
		}
		return false
	}
	// callerTierScopedExt: must match an allowed ext:* thread, must not be an
	// owner trigger, and must match the conversation's active public epoch.
	if !scope.AllowedThreads[th] {
		return false
	}
	if t.LarkRequest != nil && t.LarkRequest.Actor == larkOwner {
		return false
	}
	if _, conv, ok := channelOf(th); ok && sp.s != nil && sp.s.ext != nil && sp.s.ext.store != nil {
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
