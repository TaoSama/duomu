package duomu

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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

const (
	contextMaxPages     = 2
	contextMaxDays      = 7
	contextDefaultLimit = 20
	contextMaxLimit     = 40
	contextL2MaxChars   = 12000
	contextCursorPrefix = "ctx:"
	contextCursorTTL    = 15 * time.Minute
)

var contextL2Timeout = 5 * time.Second

var (
	rawContextCursorRe = regexp.MustCompile(`^[mt]:[0-9]{1,19}$`)
	contextTokenIDRe   = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
)

// contextAPIResponse is the structured payload returned by GET /api/super/context.
type contextAPIResponse struct {
	Conv             string        `json:"conv"`
	ConvName         string        `json:"conv_name,omitempty"`
	Scope            ContextScope  `json:"scope"`
	TopicID          string        `json:"topic_id,omitempty"`
	MessageID        string        `json:"message_id,omitempty"`
	TriggerID        string        `json:"trigger_id,omitempty"`
	TopicGroup       bool          `json:"topic_group,omitempty"`
	Source           string        `json:"source"` // live | local | unavailable
	Items            []ContextItem `json:"items,omitempty"`
	Timeline         []ContextItem `json:"timeline,omitempty"`
	HasMore          bool          `json:"has_more,omitempty"`
	NextCursor       string        `json:"next_cursor,omitempty"`
	PagesFetched     int           `json:"pages_fetched,omitempty"`
	MaxPages         int           `json:"max_pages"`
	MaxDays          int           `json:"max_days"`
	Truncated        bool          `json:"truncated,omitempty"`
	PageLimitReached bool          `json:"page_limit_reached,omitempty"`
	Text             string        `json:"text"`
}

func (s *Server) contextCursorMAC(convID string, scope ContextScope, topicID string, page int, expUnix int64, raw string) string {
	mac := hmac.New(sha256.New, []byte("duomu-context-cursor-v2\n"+s.token))
	fmt.Fprintf(mac, "%q %q %q %d %d %q", convID, string(scope), topicID, page, expUnix, raw)
	return hex.EncodeToString(mac.Sum(nil))[:16]
}

func (s *Server) encodeContextCursor(now time.Time, convID string, scope ContextScope, topicID string, nextPage int, raw string) string {
	if raw == "" || nextPage < 2 || nextPage > contextMaxPages {
		return ""
	}
	expUnix := now.Add(contextCursorTTL).Unix()
	sig := s.contextCursorMAC(convID, scope, topicID, nextPage, expUnix, raw)
	return fmt.Sprintf("%s%d:%d:%s:%s", contextCursorPrefix, nextPage, expUnix, raw, sig)
}

var (
	errContextCursorInvalid   = errors.New("无效或已失效的翻页游标")
	errContextCursorExpired   = errors.New("翻页游标已过期，请重新拉取第 1 页")
	errContextCursorPageLimit = errors.New("已超过最大翻页深度（最多 2 页）")
)

func (s *Server) decodeContextCursor(now time.Time, convID string, scope ContextScope, topicID, cursor string) (page int, raw string, err error) {
	rest, ok := strings.CutPrefix(cursor, contextCursorPrefix)
	if !ok {
		return 0, "", errContextCursorInvalid
	}
	pageStr, afterPage, ok := strings.Cut(rest, ":")
	if !ok {
		return 0, "", errContextCursorInvalid
	}
	expStr, tail, ok := strings.Cut(afterPage, ":")
	if !ok {
		return 0, "", errContextCursorInvalid
	}
	lastColon := strings.LastIndexByte(tail, ':')
	if lastColon <= 0 || lastColon+1 >= len(tail) {
		return 0, "", errContextCursorInvalid
	}
	raw = tail[:lastColon]
	sigHex := tail[lastColon+1:]
	n, convErr := strconv.Atoi(pageStr)
	expUnix, expErr := strconv.ParseInt(expStr, 10, 64)
	if convErr != nil || expErr != nil || n < 2 || expUnix <= 0 || !rawContextCursorRe.MatchString(raw) {
		return 0, "", errContextCursorInvalid
	}
	expected := s.contextCursorMAC(convID, scope, topicID, n, expUnix, raw)
	if !hmac.Equal([]byte(sigHex), []byte(expected)) {
		return 0, "", errContextCursorInvalid
	}
	if now.Unix() > expUnix {
		return 0, "", errContextCursorExpired
	}
	if n > contextMaxPages {
		return 0, "", errContextCursorPageLimit
	}
	return n, raw, nil
}

func anchorExcludeIDsForTrigger(t *Trigger) []string {
	if t == nil {
		return nil
	}
	var ids []string
	add := func(id string) {
		if id != "" {
			ids = append(ids, id)
		}
	}
	add(t.WatchOriginMsgID)
	for _, m := range t.WatchBatchMsgs {
		add(m.MsgID)
	}
	if strings.HasPrefix(t.Source, extThreadPrefix) && t.Ref != "" {
		add(t.Ref)
	}
	return ids
}

func parseContextIntParam(raw string, def, minVal, maxVal int, name string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s 必须是整数", name)
	}
	if n < minVal || n > maxVal {
		return 0, fmt.Errorf("%s 超出允许范围（%d–%d）", name, minVal, maxVal)
	}
	return n, nil
}

// superContext handles GET /api/super/context: controlled L2 deep-pull through
// the unified ContextResolver with strict 2-page / 7-day caps, 48h recall
// suppression, and server-side caller scope enforcement.
func (s *Server) superContext(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	extHost := s.currentExt()
	if extHost == nil || extHost.store == nil || curSup == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "extensions run on the hub"})
		return
	}

	caller := s.resolveCallerScope(r, requestPane(r))
	if caller.Tier == callerTierUnboundNode || caller.Tier == callerTierEndedWorker {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前会话无权拉取上下文"})
		return
	}

	q := r.URL.Query()
	reParam := strings.TrimPrefix(strings.TrimSpace(q.Get("re")), "#")
	convParam := strings.TrimSpace(q.Get("conv"))
	scopeParam := strings.ToLower(strings.TrimSpace(q.Get("scope")))
	beforeParam := strings.TrimSpace(q.Get("before"))
	topicParam := strings.TrimSpace(q.Get("topic"))
	msgParam := strings.TrimSpace(q.Get("msg"))

	pages, err := parseContextIntParam(q.Get("pages"), 1, 1, contextMaxPages, "pages")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	defaultLimit := min(contextDefaultLimit*pages, contextMaxLimit)
	limit, err := parseContextIntParam(q.Get("limit"), defaultLimit, 1, contextMaxLimit, "limit")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	days, err := parseContextIntParam(q.Get("days"), contextMaxDays, 1, contextMaxDays, "days")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if scopeParam != "" && scopeParam != string(ScopeTopic) && scopeParam != string(ScopeChat) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "scope 仅支持 topic 或 chat"})
		return
	}
	if topicParam != "" && !contextTokenIDRe.MatchString(topicParam) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "无效的 topic 参数"})
		return
	}
	if msgParam != "" {
		if !contextTokenIDRe.MatchString(msgParam) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "无效的 msg 参数"})
			return
		}
		if beforeParam != "" || topicParam != "" || pages > 1 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "--msg 不能与 --before、--topic 或 --pages>1 同时使用"})
			return
		}
	}
	if topicParam != "" && scopeParam == string(ScopeChat) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "--topic 不能与 --scope chat 同时使用"})
		return
	}

	if reParam == "" && convParam == "" {
		if caller.DefaultTrigger != "" {
			reParam = caller.DefaultTrigger
		} else if caller.DefaultConv != "" {
			convParam = caller.DefaultConv
		} else {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请提供 --re <事件ID> 或 --conv <会话ID>"})
			return
		}
	}

	var (
		anchorTrigger    *Trigger
		targetConv       string
		anchorTopic      string
		anchorExcludeIDs []string
	)
	if reParam != "" {
		sup := s.currentSuper()
		sup.mu.Lock()
		t := sup.lookupTriggerLocked(reParam)
		if t != nil {
			orig := t
			if !strings.HasPrefix(orig.effectiveExtThread(), extThreadPrefix) {
				if orig.LarkRequestTrigger != "" {
					if linked := sup.lookupTriggerLocked(orig.LarkRequestTrigger); linked != nil {
						orig = linked
					}
				} else if orig.DraftRequest != nil && orig.DraftRequest.ID != "" {
					if linked := sup.lookupTriggerLocked(orig.DraftRequest.ID); linked != nil {
						orig = linked
					}
				}
			}
			cp := *orig
			anchorTrigger = &cp
			if caller.enforceConvScope() && !sup.canScopeShowTriggerLocked(orig, caller) {
				sup.mu.Unlock()
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前会话无权读取该事件的上下文"})
				return
			}
		}
		sup.mu.Unlock()

		if anchorTrigger == nil {
			if caller.Tier == callerTierScopedExt || (caller.Tier == callerTierOwnerExt && caller.IsWorker) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前会话无权读取该事件的上下文"})
				return
			}
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "找不到触发事件 " + reParam})
			return
		}
		th := anchorTrigger.effectiveExtThread()
		if !strings.HasPrefix(th, extThreadPrefix) && anchorTrigger.DraftAuthScope != nil &&
			strings.HasPrefix(anchorTrigger.DraftAuthScope.Thread, extThreadPrefix) {
			th = anchorTrigger.DraftAuthScope.Thread
		}
		_, trigConv, ok := channelOf(th)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "该事件不属于外部会话，无法拉取聊天上下文"})
			return
		}
		if convParam != "" && convParam != trigConv {
			status := http.StatusBadRequest
			if caller.Tier == callerTierScopedExt {
				status = http.StatusForbidden
			}
			writeJSON(w, status, map[string]any{"error": "--conv 与事件所属会话不一致"})
			return
		}
		if (caller.Tier == callerTierScopedExt || (caller.Tier == callerTierOwnerExt && caller.IsWorker)) && !caller.AllowedConvs[trigConv] {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前会话无权跨会话读取上下文"})
			return
		}
		targetConv = trigConv
		anchorTopic = topicOf(th)
		if anchorTopic == "" {
			if anchorTrigger.WatchOriginTopic != "" {
				anchorTopic = anchorTrigger.WatchOriginTopic
			} else if anchorTrigger.WatchOriginRootID != "" {
				anchorTopic = anchorTrigger.WatchOriginRootID
			}
		}
		anchorExcludeIDs = anchorExcludeIDsForTrigger(anchorTrigger)
	} else {
		ext, chat, ok := strings.Cut(convParam, ":")
		if !ok || ext == "" || chat == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "conv 格式应为 <ext>:<chat>"})
			return
		}
		if (caller.Tier == callerTierScopedExt || (caller.Tier == callerTierOwnerExt && caller.IsWorker)) && !caller.AllowedConvs[convParam] {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前会话无权跨会话读取上下文"})
			return
		}
		targetConv = convParam
		if convParam == caller.DefaultConv {
			anchorTopic = caller.DefaultTopic
		}
	}

	conv, ok := extHost.store.conv(targetConv)
	if !ok {
		if caller.Tier == callerTierScopedExt || (caller.Tier == callerTierOwnerExt && caller.IsWorker) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前会话无权读取该会话上下文"})
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "找不到会话 " + targetConv})
		return
	}
	if conv.Kind == "doc" {
		msg := "文档评论会话不支持聊天上下文深拉"
		if conv.Doc != nil {
			msg += fmt.Sprintf("，请用 duomu ext do %s read_doc_comments --arg account=%s --arg token=%s --arg feed_id=%s 读取评论（加 --arg comment=ID 只读一条评论串）",
				conv.Ext, shellQuote(conv.Doc.Account), shellQuote(conv.Doc.Token), shellQuote(conv.Doc.FeedID))
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": msg})
		return
	}

	// Enforce LarkPublicEpoch revocation and opening time for scoped callers.
	if caller.Tier == callerTierScopedExt {
		if anchorTrigger != nil && anchorTrigger.LarkRequest != nil && anchorTrigger.LarkRequest.Actor != larkOwner &&
			!anchorTrigger.LarkRequest.OtherTrigger && anchorTrigger.WatchReplyMode == "" {
			if conv.Ext == larkxID && (!conv.larkPublic() || conv.LarkPublicEpoch != anchorTrigger.LarkRequest.PublicEpoch) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前公开会话授权已变更，无法拉取历史上下文"})
				return
			}
			if conv.Ext == larkBotID && (!conv.On || conv.LarkPublicEpoch != anchorTrigger.LarkRequest.PublicEpoch) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前公开会话授权已变更，无法拉取历史上下文"})
				return
			}
		} else if anchorTrigger != nil && anchorTrigger.DraftAuthScope != nil && anchorTrigger.DraftAuthScope.HasPublicEpoch {
			if conv.Ext == larkxID && (!conv.larkPublic() || conv.LarkPublicEpoch != anchorTrigger.DraftAuthScope.PublicEpoch) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前公开会话授权已变更，无法拉取历史上下文"})
				return
			}
			if conv.Ext == larkBotID && (!conv.On || conv.LarkPublicEpoch != anchorTrigger.DraftAuthScope.PublicEpoch) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前公开会话授权已变更，无法拉取历史上下文"})
				return
			}
		} else if ep, hasEpoch := caller.PublicEpochs[conv.ID]; hasEpoch {
			if conv.Ext == larkxID && (!conv.larkPublic() || conv.LarkPublicEpoch != ep) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前公开会话授权已变更，无法拉取历史上下文"})
				return
			}
			if conv.Ext == larkBotID && (!conv.On || conv.LarkPublicEpoch != ep) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前公开会话授权已变更，无法拉取历史上下文"})
				return
			}
		}
	}

	roots, threads := extHost.resolvedAllowedTopics(conv, caller)
	topicLocked := caller.enforceConvScope() && (len(roots) > 0 || len(threads) > 0)
	reqTopicID := anchorTopic
	if topicParam != "" {
		reqTopicID = topicParam
	}
	if topicLocked && reqTopicID != "" && !topicMatchesSets(reqTopicID, reqTopicID, reqTopicID, roots, threads) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前会话仅允许读取所属话题的上下文"})
		return
	}

	var reqScope ContextScope
	switch scopeParam {
	case string(ScopeTopic):
		reqScope = ScopeTopic
	case string(ScopeChat):
		reqScope = ScopeChat
	default:
		if reqTopicID != "" && msgParam == "" {
			reqScope = ScopeTopic
		} else {
			reqScope = ScopeChat
		}
	}

	if msgParam == "" && reqScope == ScopeTopic && reqTopicID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "--scope topic 需要指定 --topic 或话题内触发事件"})
		return
	}

	// Unified topic boundary: topic-bound callers (both restricted and owner-
	// triggered external workers) stay locked to their allowed topic for
	// explicit topic/message reads; in non-topic groups they also cannot switch
	// to --scope chat, while topic groups keep authorized same-group timeline.
	if topicLocked {
		if (!conv.TopicGroup || caller.draft != nil) && reqScope == ScopeChat && msgParam == "" {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "普通群话题会话不允许切换到群主时间线"})
			return
		}
		if msgParam != "" {
			reqScope = ScopeTopic
			if reqTopicID == "" {
				for tid := range roots {
					reqTopicID = tid
					break
				}
				if reqTopicID == "" {
					for tid := range threads {
						reqTopicID = tid
						break
					}
				}
			}
		}
	}

	if reqScope == ScopeChat && msgParam == "" {
		reqTopicID = ""
	}
	var reqThreadID string
	if reqTopicID != "" {
		var localHints []InboxMsg
		if extHost != nil && extHost.store != nil {
			localHints = extHost.store.msgs(conv.ID, time.Time{})
		}
		norm := normalizeTopicQuery(conv, ContextQuery{TopicID: reqTopicID}, localHints, nil, false)
		reqTopicID, reqThreadID = norm.TopicID, norm.ThreadID
		if reqThreadID == "" && len(threads) == 1 {
			for tid := range threads {
				if isRealNativeThreadID(tid, reqTopicID, reqTopicID) && !roots[tid] &&
					topicMatchesSets(reqTopicID, reqTopicID, tid, roots, threads) {
					reqThreadID = tid
				}
			}
		}
		if topicLocked && !topicMatchesSets(reqTopicID, reqTopicID, reqThreadID, roots, threads) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前会话仅允许读取所属话题的上下文"})
			return
		}
	}

	now := curSup.now()
	startPage := 1
	rawBefore := ""
	if beforeParam != "" {
		if reqScope == ScopeTopic {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "话题视图不支持 --before 翻页；话题群请使用 --scope chat --before"})
			return
		}
		if !strings.HasPrefix(beforeParam, contextCursorPrefix) {
			status := http.StatusBadRequest
			if caller.Tier == callerTierScopedExt {
				status = http.StatusForbidden
			}
			writeJSON(w, status, map[string]any{"error": "必须使用 duomu context 签发的翻页游标"})
			return
		}
		p, raw, decErr := s.decodeContextCursor(now, conv.ID, reqScope, "", beforeParam)
		if decErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": decErr.Error()})
			return
		}
		startPage, rawBefore = p, raw
	}
	if startPage+pages-1 > contextMaxPages {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("请求页数超出上限（最多 %d 页）", contextMaxPages)})
		return
	}

	minTime := caller.historyMinTime(conv, now.Add(-time.Duration(days)*24*time.Hour))
	var anchorAt time.Time
	if caller.draft != nil {
		anchorAt = now
	}

	resolver := extHost.contextResolver()
	var (
		win    ContextWindow
		resErr error
	)
	if msgParam != "" {
		win, resErr = resolver.ResolveMessage(r.Context(), ContextQuery{
			ConvID:    conv.ID,
			Conv:      &conv,
			Scope:     reqScope,
			TopicID:   reqTopicID,
			ThreadID:  reqThreadID,
			MessageID: msgParam,
			MaxChars:  contextL2MaxChars,
			RowRunes:  extContextRowRunes,
			MinTime:   minTime,
			AnchorAt:  anchorAt,
			Timeout:   contextL2Timeout,
			AllowLive: true,
			Now:       now,
		})
	} else {
		includeTimeline := reqScope == ScopeTopic && conv.TopicGroup && caller.draft == nil
		win, resErr = resolver.Resolve(r.Context(), ContextQuery{
			ConvID:           conv.ID,
			Conv:             &conv,
			Scope:            reqScope,
			TopicID:          reqTopicID,
			ThreadID:         reqThreadID,
			TopicGroup:       conv.TopicGroup,
			ExcludeIDs:       anchorExcludeIDs,
			BeforeCursor:     rawBefore,
			MaxPages:         pages,
			MaxMsgs:          limit,
			TotalMaxMsgs:     limit,
			MaxChars:         contextL2MaxChars,
			RowRunes:         extContextRowRunes,
			IncludeTimeline:  includeTimeline,
			TimelineMaxMsgs:  min(limit, extGroupTimelineMsgs),
			TimelineMaxChars: extGroupTimelineChars,
			TimelineRowRunes: extGroupTimelineRow,
			TimelineMaxAge:   time.Duration(days) * 24 * time.Hour,
			MinTime:          minTime,
			AnchorAt:         anchorAt,
			Timeout:          contextL2Timeout,
			AllowLive:        true,
			MergeLocal:       conv.On && rawBefore == "",
			SkipLocal:        rawBefore != "",
			Now:              now,
		})
	}
	if resErr != nil {
		if errors.Is(resErr, context.DeadlineExceeded) {
			win = ContextWindow{Source: contextSourceUnavailable}
		} else {
			log.Printf("superContext %s: %v", conv.ID, resErr)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "拉取会话上下文失败"})
			return
		}
	}

	if caller.draft != nil {
		live, ok := extHost.store.conv(conv.ID)
		epoch, public := caller.PublicEpochs[conv.ID]
		if !ok || public && (live.LarkPublicEpoch != epoch || live.Ext == larkxID && !live.larkPublic() || live.Ext == larkBotID && !live.On) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前公开会话授权已变更，无法拉取历史上下文"})
			return
		}
		bound := caller.historyMinTime(live, minTime)
		win.Items = slices.DeleteFunc(win.Items, func(item ContextItem) bool {
			return item.At.Before(bound) || item.At.After(now)
		})
	}

	pagesFetched := win.PagesFetched
	if pagesFetched == 0 && (len(win.Items) > 0 || len(win.Timeline) > 0) {
		pagesFetched = 1
	}
	nextCursor := ""
	hasMore := false
	pageLimitReached := false
	if msgParam == "" && reqScope == ScopeChat && win.HasMore && win.NextCursor != "" {
		nextPage := startPage + max(pagesFetched, 1)
		if nextPage <= contextMaxPages {
			nextCursor = s.encodeContextCursor(now, conv.ID, reqScope, "", nextPage, win.NextCursor)
			hasMore = nextCursor != ""
		} else {
			pageLimitReached = true
		}
	}

	resp := contextAPIResponse{
		Conv:             conv.ID,
		ConvName:         conv.Name,
		Scope:            reqScope,
		TopicID:          reqTopicID,
		MessageID:        msgParam,
		TriggerID:        reParam,
		TopicGroup:       conv.TopicGroup,
		Source:           win.Source,
		Items:            win.Items,
		Timeline:         win.Timeline,
		HasMore:          hasMore,
		NextCursor:       nextCursor,
		PagesFetched:     pagesFetched,
		MaxPages:         contextMaxPages,
		MaxDays:          days,
		Truncated:        win.Truncated,
		PageLimitReached: pageLimitReached,
	}
	resp.Text = formatContextAPIResponseText(resp, win)
	writeJSON(w, http.StatusOK, resp)
}

func formatContextAPIResponseText(resp contextAPIResponse, win ContextWindow) string {
	var b strings.Builder
	where := resp.Conv
	if resp.ConvName != "" {
		where = fmt.Sprintf("%s (%s)", resp.Conv, resp.ConvName)
	}
	fmt.Fprintf(&b, "context %s · scope=%s", where, resp.Scope)
	if resp.TopicID != "" {
		fmt.Fprintf(&b, " topic=%s", resp.TopicID)
	}
	if resp.MessageID != "" {
		fmt.Fprintf(&b, " msg=%s", resp.MessageID)
	}
	fmt.Fprintf(&b, " · source=%s · items=%d", resp.Source, len(resp.Items))
	if len(resp.Timeline) > 0 {
		fmt.Fprintf(&b, " timeline=%d", len(resp.Timeline))
	}
	b.WriteByte('\n')

	block := formatContextWindowBlock(win, contextFormatOpts{
		includeRootTag: resp.Scope == ScopeTopic,
	})
	if block != "" {
		b.WriteString(block)
	} else if resp.Source == contextSourceUnavailable {
		b.WriteString("（扩展暂不可用或拉取超时，未获取到上下文）\n")
	} else {
		b.WriteString("（无匹配上下文）\n")
	}

	if resp.HasMore && resp.NextCursor != "" {
		anchor := "--conv " + resp.Conv
		if resp.TriggerID != "" {
			anchor = "--re " + resp.TriggerID
		}
		fmt.Fprintf(&b, "older: duomu context %s --scope %s --before %s\n", anchor, resp.Scope, resp.NextCursor)
	} else if resp.PageLimitReached {
		fmt.Fprintf(&b, "（已达到受控深拉上限：最多 %d 页 / %d 天）\n", resp.MaxPages, resp.MaxDays)
	}
	return b.String()
}
