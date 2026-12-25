package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/TaoSama/duomu/internal/extproto"
)

// ContextScope identifies which message stream a context query targets.
type ContextScope string

const (
	ScopeChat  ContextScope = "chat"  // DM or ordinary group main timeline
	ScopeTopic ContextScope = "topic" // group topic root + comment replies
	ScopeDoc   ContextScope = "doc"   // Feishu doc comment thread
)

const (
	contextSourceSupplied    = "supplied"
	contextSourceLive        = "live"
	contextSourceLocal       = "local"
	contextSourceUnavailable = "unavailable"

	contextLiveTimeout = 2500 * time.Millisecond

	watchContextDMMaxMsgs    = 6
	watchContextGroupMaxMsgs = 8
	watchContextMaxChars     = 2000
	watchContextRowRunes     = 400
	watchContextMaxAge       = 12 * time.Hour

	watchClassifierContextMsgs     = 2
	watchClassifierContextChars    = 400
	watchClassifierContextRowRunes = 200
	watchClassifierContextMaxAge   = 15 * time.Minute
	watchClassifierContextTimeout  = 800 * time.Millisecond
)

// ContextQuery describes one unified context read across supplied, live, and
// local history sources.
type ContextQuery struct {
	ConvID           string                    // e.g. "larkx:chat_example_123"
	Conv             *InboxConv                // optional preloaded snapshot (avoids store.mu when caller already holds it)
	Scope            ContextScope              // ScopeChat | ScopeTopic | ScopeDoc
	TopicID          string                    // topic root message ID
	ThreadID         string                    // optional native Feishu thread ID for live topic reads
	TopicGroup       bool                      // group chat uses topic/thread mode
	AnchorMsgID      string                    // triggering message ID, excluded from results
	ExcludeIDs       []string                  // already-shown quote IDs or batch message IDs
	AnchorAt         time.Time                 // upper timestamp bound for live/local messages (zero = unbounded)
	BeforeCursor     string                    // pagination cursor for live reads (e.g. "m:120")
	MaxPages         int                       // live page fetch budget (default 1, hard-capped at contextMaxPages)
	MessageID        string                    // single referenced message ID for ResolveMessage
	MaxMsgs          int                       // primary message count limit
	TotalMaxMsgs     int                       // optional combined primary+timeline cap (primary prioritized)
	MaxChars         int                       // primary Unicode rune budget (strict, including newlines)
	RowRunes         int                       // per-line body rune clip for primary items
	UnboundedPrimary bool                      // preserve complete primary topic items without truncation
	IncludeTimeline  bool                      // include same-group nearby timeline for topic groups
	TimelineMaxMsgs  int                       // defaults to extGroupTimelineMsgs
	TimelineMaxChars int                       // defaults to extGroupTimelineChars
	TimelineRowRunes int                       // defaults to extGroupTimelineRow
	TimelineMaxAge   time.Duration             // defaults to MaxAge or 24h
	MaxAge           time.Duration             // max age relative to AnchorAt/now for primary/timeline items (0 = unbounded)
	Timeout          time.Duration             // live RPC & local read deadline (defaults to contextLiveTimeout when AllowLive)
	AllowLive        bool                      // must be false whenever holding sp.mu, store.mu, or an open DB tx
	MergeLocal       bool                      // merge local ext_msgs with live results by ID (e.g. inbox_draft when c.On)
	SkipLocal        bool                      // skip local ext_msgs fallback (e.g. inbox_draft when conversation is off)
	SkipOutbox          bool                      // skip local outbox rows (Ref != "")
	Supplied            []extproto.ContextMessage // source context attached on channel.receive
	SuppliedHasMore     bool                      // adapter reported omitted older history / upstream pages
	SuppliedUnavailable bool                      // adapter failed or timed out fetching source context
	MinTime             time.Time                 // optional hard lower timestamp bound
	Now              time.Time                 // optional clock override for tests
	AILabel          string                    // optional sender label for AI replies (e.g. aiSender)
	UnknownLabel     string                    // optional fallback sender label (defaults to "未知发送者")
}

// ContextItem is one sanitized, normalized message inside a ContextWindow.
type ContextItem struct {
	ID          string    `json:"id,omitempty"`
	SourceID    string    `json:"source_id,omitempty"`
	At          time.Time `json:"at,omitzero"`
	Sender      string    `json:"sender,omitempty"`
	SenderName  string    `json:"sender_name,omitempty"`
	Role        string    `json:"role"` // "user" | "self" | "ai"
	Text        string    `json:"text"`
	IsRoot      bool      `json:"is_root,omitempty"`
	Scope       string    `json:"scope,omitempty"` // "" = primary, "chat" = same-group nearby timeline
	Attachments []string  `json:"attachments,omitempty"`
}

// ContextWindow is the bounded, recall-filtered result of ContextResolver.
type ContextWindow struct {
	Items        []ContextItem `json:"items,omitempty"`
	Timeline     []ContextItem `json:"timeline,omitempty"`
	Source       string        `json:"source"` // supplied | live | local | unavailable
	HasMore      bool          `json:"has_more,omitempty"`
	NextCursor   string        `json:"next_cursor,omitempty"`
	PagesFetched int           `json:"pages_fetched,omitempty"`
	Truncated    bool          `json:"truncated,omitempty"`
}

// ContextResolver coordinates Priority 1 (supplied) -> Priority 2 (live RPC
// outside locks/tx) -> Priority 3 (local ext_msgs) history resolution with
// unified 48h recall suppression, deduplication, and rune budgeting.
type ContextResolver struct {
	ext *extHost
	now func() time.Time
}

func (h *extHost) contextResolver() *ContextResolver {
	var nowFn func() time.Time
	if h != nil && h.sp != nil {
		nowFn = h.sp.now
	}
	return &ContextResolver{ext: h, now: nowFn}
}

func (sp *Super) contextResolver() *ContextResolver {
	if sp == nil || sp.s == nil || sp.s.ext == nil {
		return &ContextResolver{now: sp.now}
	}
	return &ContextResolver{ext: sp.s.ext, now: sp.now}
}

func (r *ContextResolver) nowTime(override time.Time) time.Time {
	if !override.IsZero() {
		return override
	}
	if r != nil && r.now != nil {
		return r.now()
	}
	return time.Now()
}

// Resolve executes the three-tier context lookup for q.
// Callers holding sp.mu, store.mu, or an open SQLite transaction must set
// AllowLive=false and pass Conv (and must never call Resolve inside an open tx).
func (r *ContextResolver) Resolve(ctx context.Context, q ContextQuery) (ContextWindow, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if q.Scope == "" {
		q.Scope = ScopeChat
	}
	now := r.nowTime(q.Now)
	refTime := q.AnchorAt
	if refTime.IsZero() {
		refTime = now
	}

	rctx := ctx
	timeout := q.Timeout
	if timeout <= 0 && q.AllowLive {
		timeout = contextLiveTimeout
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		rctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	var conv InboxConv
	hasConv := false
	if q.Conv != nil {
		conv = *q.Conv
		hasConv = true
	} else if r != nil && r.ext != nil && r.ext.store != nil && q.ConvID != "" {
		c, ok, err := r.ext.store.convContext(rctx, q.ConvID)
		if err != nil {
			if q.AllowLive && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
				return ContextWindow{Source: contextSourceUnavailable}, nil
			}
			return ContextWindow{}, err
		}
		if ok {
			conv = c
			hasConv = true
		}
	}
	convID := q.ConvID
	if convID == "" && hasConv {
		convID = conv.ID
	}
	topicGroup := q.TopicGroup || (hasConv && conv.TopicGroup)

	exclude := make(map[string]bool, 1+len(q.ExcludeIDs))
	if q.AnchorMsgID != "" {
		exclude[q.AnchorMsgID] = true
	}
	for _, id := range q.ExcludeIDs {
		if id != "" {
			exclude[id] = true
		}
	}

	loadRecalled := func() (map[string]bool, error) {
		if r == nil || r.ext == nil || r.ext.store == nil || convID == "" {
			return nil, nil
		}
		return r.ext.store.recalledMsgIDsContext(rctx, convID, r.nowTime(q.Now))
	}
	recalled, err := loadRecalled()
	if err != nil {
		return ContextWindow{}, err
	}
	makeBlocked := func(rec map[string]bool) func(string) bool {
		return func(id string) bool {
			return id != "" && (exclude[id] || rec[id])
		}
	}
	isBlocked := makeBlocked(recalled)

	// Normalize budgets.
	maxMsgs := q.MaxMsgs
	if maxMsgs <= 0 && !q.UnboundedPrimary {
		maxMsgs = extContextMsgs
	}
	maxChars := q.MaxChars
	if maxChars <= 0 && !q.UnboundedPrimary {
		maxChars = extContextChars
	}
	rowRunes := q.RowRunes
	if rowRunes <= 0 && !q.UnboundedPrimary {
		rowRunes = extContextRowRunes
	}
	tlMaxMsgs := q.TimelineMaxMsgs
	if tlMaxMsgs <= 0 {
		tlMaxMsgs = extGroupTimelineMsgs
	}
	tlMaxChars := q.TimelineMaxChars
	if tlMaxChars <= 0 {
		tlMaxChars = extGroupTimelineChars
	}
	tlRowRunes := q.TimelineRowRunes
	if tlRowRunes <= 0 {
		tlRowRunes = extGroupTimelineRow
	}
	tlMaxAge := q.TimelineMaxAge
	if tlMaxAge <= 0 {
		if q.MaxAge > 0 {
			tlMaxAge = q.MaxAge
		} else {
			tlMaxAge = 24 * time.Hour
		}
	}

	primaryMinTime := q.MinTime
	if q.MaxAge > 0 {
		if bound := refTime.Add(-q.MaxAge); primaryMinTime.IsZero() || bound.After(primaryMinTime) {
			primaryMinTime = bound
		}
	}
	tlMinTime := q.MinTime
	if tlMaxAge > 0 {
		if bound := refTime.Add(-tlMaxAge); tlMinTime.IsZero() || bound.After(tlMinTime) {
			tlMinTime = bound
		}
	}

	// Priority 1: source context attached on channel.receive.
	topicUnavailable := q.Scope == ScopeTopic && q.SuppliedUnavailable
	var suppliedTimeline ContextWindow
	if len(q.Supplied) > 0 {
		win, ok := resolveSuppliedContext(q, isBlocked, maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes)
		if ok {
			if !topicUnavailable || len(win.Items) > 0 {
				win.HasMore = win.HasMore || q.SuppliedHasMore
				return win, nil
			}
			// The group timeline succeeded. Resolve only the missing topic locally.
			suppliedTimeline = win
		}
	}

	// Priority 2: live source RPC outside locks and transactions.
	liveUnavailable := false
	if q.AllowLive && hasConv && r != nil && r.ext != nil && conv.Kind != "doc" && conv.Ext != larkBotID {
		if m := r.ext.manifest(conv.Ext); m != nil && m.has(capInboxRecent) {
			run := r.ext.run(conv.Ext)
			if run == nil || !run.running() {
				liveUnavailable = true
			} else {
				win, ok := r.resolveLiveContext(rctx, run, conv, q, topicGroup, exclude,
					primaryMinTime, tlMinTime, maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes)
				if ok {
					return win, nil
				}
				liveUnavailable = true
			}
		}
	}

	// Priority 3: local ext_msgs fallback.
	unavailable := liveUnavailable || q.SuppliedUnavailable
	finishLocal := func(win ContextWindow) ContextWindow {
		if len(suppliedTimeline.Timeline) > 0 {
			primaryIDs := make(map[string]bool, len(win.Items))
			for _, item := range win.Items {
				primaryIDs[item.ID] = true
				primaryIDs[item.SourceID] = true
			}
			win.Timeline = filterContextWindowExcludes(suppliedTimeline, nil, primaryIDs).Timeline
			win.HasMore = win.HasMore || suppliedTimeline.HasMore
			win.Truncated = win.Truncated || suppliedTimeline.Truncated
		}
		win.HasMore = win.HasMore || q.SuppliedHasMore
		if topicUnavailable && len(win.Items) == 0 {
			win.Source = contextSourceUnavailable
			// The group timeline cursor cannot indicate older topic history.
			win.HasMore = false
		} else if unavailable && len(win.Items) == 0 && len(win.Timeline) == 0 {
			win.Source = contextSourceUnavailable
		}
		return win
	}
	if q.SkipLocal || r == nil || r.ext == nil || r.ext.store == nil || convID == "" {
		return finishLocal(ContextWindow{Source: contextSourceLocal}), nil
	}
	if rctx.Err() != nil {
		if unavailable {
			return finishLocal(ContextWindow{Source: contextSourceLocal}), nil
		}
		return ContextWindow{}, rctx.Err()
	}

	if liveUnavailable {
		// Re-check recalls after a failed live RPC in case a recall committed
		// while waiting on the extension.
		recalled, err = loadRecalled()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return ContextWindow{Source: contextSourceUnavailable}, nil
			}
			return ContextWindow{}, err
		}
		isBlocked = makeBlocked(recalled)
	}

	if len(suppliedTimeline.Timeline) > 0 {
		q.IncludeTimeline = false
	}
	since := localSinceForQuery(q, topicGroup, primaryMinTime, tlMinTime)
	localMsgs, err := r.ext.store.readMsgsUntilContext(rctx, convID, localSinceQuery(since), q.AnchorAt)
	if err != nil {
		if liveUnavailable && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
			return ContextWindow{Source: contextSourceUnavailable}, nil
		}
		return ContextWindow{}, err
	}
	outMap, _ := r.ext.store.outboxNativeIDMapContext(rctx, convID)
	win := resolveLocalContext(conv, localMsgs, q, topicGroup, isBlocked, outMap,
		primaryMinTime, tlMinTime, maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes)
	if !win.HasMore && !since.IsZero() && (q.MinTime.IsZero() || since.After(q.MinTime)) {
		olderUntil := localSinceQuery(since)
		if !q.AnchorAt.IsZero() && q.AnchorAt.Before(olderUntil) {
			olderUntil = q.AnchorAt
		}
		if olderMsgs, err := r.ext.store.readMsgsUntilContext(rctx, convID, localSinceQuery(q.MinTime), olderUntil); err == nil {
			if hasOlderLocalContext(conv, localMsgs, olderMsgs, win, q, topicGroup, primaryMinTime, tlMinTime, isBlocked, outMap) {
				win.HasMore = true
			}
		}
	}
	return finishLocal(win), nil
}

func localSinceQuery(minAt time.Time) time.Time {
	if minAt.IsZero() {
		return time.Time{}
	}
	return minAt.Add(-time.Millisecond)
}

func earliestTime(a, b time.Time) time.Time {
	if a.IsZero() || b.IsZero() {
		return time.Time{}
	}
	if a.Before(b) {
		return a
	}
	return b
}

func localSinceForQuery(q ContextQuery, topicGroup bool, primaryMinTime, tlMinTime time.Time) time.Time {
	if q.Scope == ScopeTopic {
		if q.IncludeTimeline && topicGroup {
			return earliestTime(primaryMinTime, tlMinTime)
		}
		return primaryMinTime
	}
	if topicGroup && q.IncludeTimeline {
		return tlMinTime
	}
	return primaryMinTime
}

func resolveSuppliedContext(
	q ContextQuery,
	isBlocked func(string) bool,
	maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes int,
) (ContextWindow, bool) {
	seen := map[string]bool{}
	var primaryRaw, timelineRaw []ContextItem
	omittedOlder := false
	// Collect primary context first so a same-ID timeline entry can never shadow a primary row.
	for _, x := range q.Supplied {
		if x.Scope == "chat" {
			continue
		}
		if isBlocked(x.ID) || (x.ID != "" && seen[x.ID]) {
			continue
		}
		text := strings.TrimSpace(larkPromptData(x.Text))
		if text == "" {
			continue
		}
		at := parseAt(x.At)
		if !q.MinTime.IsZero() && !at.IsZero() && at.Before(q.MinTime) {
			omittedOlder = true
			continue
		}
		if x.ID != "" {
			seen[x.ID] = true
		}
		role := "user"
		if x.Owner {
			role = "self"
		}
		primaryRaw = append(primaryRaw, ContextItem{
			ID:         x.ID,
			At:         at,
			Sender:     strings.TrimSpace(larkPromptData(x.Sender)),
			SenderName: strings.TrimSpace(larkPromptData(x.SenderName)),
			Role:       role,
			Text:       text,
			IsRoot:     q.Scope == ScopeTopic && q.TopicID != "" && x.ID == q.TopicID,
		})
	}
	for _, x := range q.Supplied {
		if x.Scope != "chat" {
			continue
		}
		if isBlocked(x.ID) || (x.ID != "" && seen[x.ID]) {
			continue
		}
		text := strings.TrimSpace(larkPromptData(x.Text))
		if text == "" {
			continue
		}
		at := parseAt(x.At)
		if !q.MinTime.IsZero() && !at.IsZero() && at.Before(q.MinTime) {
			omittedOlder = true
			continue
		}
		if x.ID != "" {
			seen[x.ID] = true
		}
		role := "user"
		if x.Owner {
			role = "self"
		}
		timelineRaw = append(timelineRaw, ContextItem{
			ID:         x.ID,
			At:         at,
			Sender:     strings.TrimSpace(larkPromptData(x.Sender)),
			SenderName: strings.TrimSpace(larkPromptData(x.SenderName)),
			Role:       role,
			Text:       text,
			Scope:      "chat",
		})
	}
	if len(primaryRaw) == 0 && len(timelineRaw) == 0 {
		return ContextWindow{}, false
	}

	var primary []ContextItem
	var truncPrimary, truncTimeline bool
	primaryOpts := contextFormatOpts{includeRootTag: q.Scope == ScopeTopic, aiLabel: q.AILabel, unknownLabel: q.UnknownLabel}
	tlOpts := contextFormatOpts{aiLabel: q.AILabel, unknownLabel: q.UnknownLabel}
	if q.UnboundedPrimary && q.Scope == ScopeTopic {
		primary = primaryRaw
	} else {
		primary, truncPrimary = boundContextItems(primaryRaw, maxMsgs, maxChars, rowRunes, primaryOpts)
	}
	timeline, truncTimeline := boundContextItems(timelineRaw, tlMaxMsgs, tlMaxChars, tlRowRunes, tlOpts)
	if len(primary) == 0 && len(timeline) == 0 {
		return ContextWindow{}, false
	}
	hasMore := omittedOlder || len(primary) < len(primaryRaw) || len(timeline) < len(timelineRaw)
	return ContextWindow{
		Items:     primary,
		Timeline:  timeline,
		Source:    contextSourceSupplied,
		HasMore:   hasMore,
		Truncated: truncPrimary || truncTimeline,
	}, true
}

func collectLiveObservedRecalls(chat string, batches ...[]extproto.Message) []string {
	var ids []string
	for _, msgs := range batches {
		for _, m := range msgs {
			if m.ID == "" || (m.ChatID != "" && chat != "" && m.ChatID != chat) {
				continue
			}
			if m.View != nil && m.View.Kind == "recalled" {
				ids = append(ids, m.ID)
			}
		}
	}
	return ids
}

func (r *ContextResolver) persistLiveRecalls(ctx context.Context, convID string, qNow time.Time, observed []string) {
	if r.ext.store == nil || convID == "" || len(observed) == 0 {
		return
	}
	// Publish immediately and leave time for recall verification and fallback
	// if the store is busy. The writer keeps retrying after this wait ends.
	if dl, ok := ctx.Deadline(); ok {
		if wait := min(time.Until(dl)/3, 50*time.Millisecond); wait > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, wait)
			defer cancel()
		}
	}
	if err := r.ext.store.recordObservedRecalls(ctx, convID, observed, r.nowTime(qNow)); err != nil {
		log.Printf("context resolver: persist observed recalls %s: %v", convID, err)
	}
}

func (r *ContextResolver) reloadLiveRecalls(ctx context.Context, convID string, qNow time.Time, observed []string) (map[string]bool, error) {
	var recalled map[string]bool
	if r != nil && r.ext != nil && r.ext.store != nil && convID != "" {
		var err error
		recalled, err = r.ext.store.recalledMsgIDsContext(ctx, convID, r.nowTime(qNow))
		if err != nil {
			return nil, err
		}
	}
	for _, id := range observed {
		if id == "" {
			continue
		}
		if recalled == nil {
			recalled = map[string]bool{}
		}
		recalled[id] = true
	}
	return recalled, nil
}

// splitLiveContextBudget carves a sub-budget for live extension RPCs out of
// totalCtx so a live RPC timeout leaves headroom inside totalCtx for post-RPC
// recall verification and local ext_msgs fallback.
func splitLiveContextBudget(totalCtx context.Context) (context.Context, context.CancelFunc) {
	dl, ok := totalCtx.Deadline()
	if !ok {
		return context.WithCancel(totalCtx)
	}
	rem := time.Until(dl)
	if rem <= 0 {
		return context.WithCancel(totalCtx)
	}
	reserve := min(rem/5, 300*time.Millisecond)
	if minReserve := 50 * time.Millisecond; rem > 2*minReserve && reserve < minReserve {
		reserve = minReserve
	} else if reserve < 10*time.Millisecond && rem > 20*time.Millisecond {
		reserve = rem / 3
	}
	liveBudget := rem - reserve
	if liveBudget <= 0 {
		return context.WithCancel(totalCtx)
	}
	return context.WithTimeout(totalCtx, liveBudget)
}

// mergeLiveAndLocalInboxMsgs merges live extension messages onto persisted
// local InboxMsg rows using the same Text/View precedence as mergeInboxRecent:
// an un-updated live message without a View never overwrites an edited stored
// copy or its View, while recalled messages and explicit Updated edits take
// precedence.
func mergeLiveAndLocalInboxMsgs(c InboxConv, stored []InboxMsg, live []extproto.Message, outMap outboxIDMap, footer string) []InboxMsg {
	merged := slices.Clone(stored)
	ids := make(map[string]int, len(merged)*2)
	for i, m := range merged {
		if m.ID != "" {
			ids[m.ID] = i
		}
		if m.SourceID != "" {
			ids[m.SourceID] = i
		}
		if m.Ref != "" {
			if nativeID := outMap.refToNative[m.Ref]; nativeID != "" {
				ids[nativeID] = i
			}
		}
	}
	for _, m := range live {
		if m.ID == "" || (m.ChatID != "" && c.Chat != "" && m.ChatID != c.Chat) {
			continue
		}
		if i, ok := ids[m.ID]; ok {
			storedRecalled := merged[i].View != nil && merged[i].View.Kind == "recalled"
			incomingRecalled := m.View != nil && m.View.Kind == "recalled"
			if !storedRecalled || incomingRecalled {
				if m.Updated {
					if m.View != nil {
						merged[i].View = m.View
					} else if m.Text != "" && merged[i].View != nil && merged[i].View.Kind == "post" {
						merged[i].View = nil
					}
					if m.Text != "" {
						merged[i].Text = m.Text
					}
				} else if m.View != nil && (merged[i].Ref == "" || incomingRecalled) {
					merged[i].View = m.View
					if m.Text != "" {
						merged[i].Text = m.Text
					}
				}
			}
			if c.Ext == larkxID && merged[i].Ref == "" && m.SenderName != "" {
				merged[i].SenderName = m.SenderName
			}
			lm := m.LarkMessage
			if lm.ThreadID == "" && lm.RootID == "" {
				lm.ThreadID, lm.RootID = merged[i].ThreadID, merged[i].RootID
			}
			merged[i].LarkMessage = lm
			if c.Ext == larkxID && merged[i].ID != m.ID {
				merged[i].SourceID = m.ID
			}
			continue
		}
		at := parseAt(m.At)
		if at.IsZero() {
			continue
		}
		ids[m.ID] = len(merged)
		mine := m.Owner != nil && *m.Owner
		merged = append(merged, InboxMsg{
			ID:          m.ID,
			Conv:        c.ID,
			At:          at,
			Sender:      m.Sender,
			SenderName:  m.SenderName,
			Mine:        mine,
			AtMe:        m.AtMe,
			Bot:         mine && endsInFooter(m.Text, footer),
			Text:        m.Text,
			View:        m.View,
			LarkMessage: m.LarkMessage,
		})
	}
	return merged
}

func (r *ContextResolver) resolveLiveContext(
	ctx context.Context,
	run *extRun,
	conv InboxConv,
	q ContextQuery,
	topicGroup bool,
	exclude map[string]bool,
	primaryMinTime, tlMinTime time.Time,
	maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes int,
) (ContextWindow, bool) {
	footer := r.ext.footer()
	liveCtx, cancelLive := splitLiveContextBudget(ctx)
	defer cancelLive()

	if q.Scope == ScopeTopic {
		canTopic := conv.Ext == larkxID && run.man.has(capLarkInbox) && (q.ThreadID != "" || q.TopicID != "")
		wantTimeline := q.IncludeTimeline && topicGroup
		if !canTopic && !wantTimeline {
			return ContextWindow{}, false
		}
		var (
			topicRes                  extproto.InboxLarkActionResult
			topicErr                  error
			topicMatchedByThreadID    bool
			chatRes                   extproto.InboxRecentResult
			chatErr                   error
			topicRecalls, chatRecalls []string
			wg                        sync.WaitGroup
		)
		if canTopic {
			wg.Add(1)
			go func() {
				defer wg.Done()
				reqThreadID := q.ThreadID
				if reqThreadID != "" && q.TopicID != "" && reqThreadID == q.TopicID {
					reqThreadID = ""
				}
				topicErr = run.call(liveCtx, extproto.MInboxLarkAction, extproto.InboxLarkActionRequest{
					ChatID:    conv.Chat,
					Action:    "topic",
					ThreadID:  reqThreadID,
					MessageID: q.TopicID,
				}, &topicRes)
				if topicErr != nil && reqThreadID != "" && q.TopicID != "" && liveCtx.Err() == nil {
					// Cached thread_id may be stale or a root placeholder; retry once by
					// root message_id alone so larkx re-resolves the authoritative thread_id.
					var retryRes extproto.InboxLarkActionResult
					if retryErr := run.call(liveCtx, extproto.MInboxLarkAction, extproto.InboxLarkActionRequest{
						ChatID:    conv.Chat,
						Action:    "topic",
						MessageID: q.TopicID,
					}, &retryRes); retryErr == nil {
						topicRes, topicErr = retryRes, nil
					}
				} else if topicErr != nil && reqThreadID == "" && q.TopicID != "" && liveCtx.Err() == nil {
					// Callers may pass a native Feishu thread_id via --topic; retry
					// once with ThreadID if MessageID lookup failed.
					var retryRes extproto.InboxLarkActionResult
					if retryErr := run.call(liveCtx, extproto.MInboxLarkAction, extproto.InboxLarkActionRequest{
						ChatID:   conv.Chat,
						Action:   "topic",
						ThreadID: q.TopicID,
					}, &retryRes); retryErr == nil {
						topicRes, topicErr = retryRes, nil
						topicMatchedByThreadID = true
					}
				}
				if topicErr == nil {
					topicRecalls = collectLiveObservedRecalls(conv.Chat, topicRes.Messages)
					r.persistLiveRecalls(ctx, conv.ID, q.Now, topicRecalls)
				}
			}()
		} else {
			topicErr = context.Canceled
		}
		if wantTimeline {
			wg.Add(1)
			go func() {
				defer wg.Done()
				chatErr = run.call(liveCtx, extproto.MInboxRecent, extproto.InboxRecentRequest{
					ChatID: conv.Chat,
				}, &chatRes)
				if chatErr == nil {
					chatRecalls = collectLiveObservedRecalls(conv.Chat, chatRes.Messages)
					r.persistLiveRecalls(ctx, conv.ID, q.Now, chatRecalls)
				}
			}()
		} else {
			chatErr = context.Canceled
		}
		wg.Wait()
		topicLiveOK := canTopic && topicErr == nil
		timelineLiveOK := wantTimeline && chatErr == nil
		if !topicLiveOK && !timelineLiveOK {
			if canTopic && topicErr != nil {
				log.Printf("context resolver: live topic %s: %v", conv.ID, topicErr)
			}
			if wantTimeline && chatErr != nil {
				log.Printf("context resolver: live timeline %s: %v", conv.ID, chatErr)
			}
			return ContextWindow{}, false
		}
		if canTopic && topicErr != nil {
			log.Printf("context resolver: live topic %s: %v", conv.ID, topicErr)
		}
		if wantTimeline && chatErr != nil {
			log.Printf("context resolver: live timeline %s: %v", conv.ID, chatErr)
		}

		// Re-check the shared recall set after both RPCs, including recalls from
		// other concurrent queries that arrived while these RPCs were in flight.
		recalled, recErr := r.reloadLiveRecalls(ctx, conv.ID, q.Now, append(topicRecalls, chatRecalls...))
		if recErr != nil {
			log.Printf("context resolver: post-rpc recall check %s: %v", conv.ID, recErr)
			return ContextWindow{}, false
		}
		isBlocked := func(id string) bool {
			return id != "" && (exclude[id] || recalled[id])
		}

		needLocalPrimary := (!topicLiveOK || q.MergeLocal) && !q.SkipLocal
		needLocalTimeline := wantTimeline && (!timelineLiveOK || q.MergeLocal) && !q.SkipLocal
		var localMsgs []InboxMsg
		var outMap outboxIDMap
		if r.ext.store != nil {
			outMap, _ = r.ext.store.outboxNativeIDMapContext(ctx, conv.ID)
		}
		if (needLocalPrimary || needLocalTimeline) && r.ext.store != nil {
			var localSince time.Time
			switch {
			case needLocalPrimary && needLocalTimeline:
				localSince = earliestTime(primaryMinTime, tlMinTime)
			case needLocalPrimary:
				localSince = primaryMinTime
			default:
				localSince = tlMinTime
			}
			var err error
			localMsgs, err = r.ext.store.readMsgsUntilContext(ctx, conv.ID, localSinceQuery(localSince), q.AnchorAt)
			if err != nil {
				log.Printf("context resolver: local topic fallback %s: %v", conv.ID, err)
			}
		}

		var liveTopicMsgs []extproto.Message
		if topicLiveOK {
			liveTopicMsgs = topicRes.Messages
		}
		q = normalizeTopicQuery(conv, q, localMsgs, liveTopicMsgs, topicMatchedByThreadID)

		seen := map[string]bool{}
		var primaryRaw []ContextItem
		if topicLiveOK && q.MergeLocal && !q.SkipLocal && len(localMsgs) > 0 {
			merged := mergeLiveAndLocalInboxMsgs(conv, localMsgs, topicRes.Messages, outMap, footer)
			primaryRaw = appendLocalTopicPrimary(conv, merged, q, primaryMinTime, isBlocked, seen, outMap, nil)
			slices.SortStableFunc(primaryRaw, func(a, b ContextItem) int {
				return a.At.Compare(b.At)
			})
		} else {
			if topicLiveOK {
				primaryRaw = convertLiveMessages(conv.Chat, topicRes.Messages, footer, q.AnchorAt, primaryMinTime, isBlocked, seen, outMap, func(m extproto.Message) (bool, bool) {
					isRoot := isTopicRootMsg(m.ID, m.RootID, q.TopicID, q.ThreadID)
					return true, isRoot
				})
			}
			if needLocalPrimary && len(localMsgs) > 0 {
				primaryRaw = appendLocalTopicPrimary(conv, localMsgs, q, primaryMinTime, isBlocked, seen, outMap, primaryRaw)
				slices.SortStableFunc(primaryRaw, func(a, b ContextItem) int {
					return a.At.Compare(b.At)
				})
			}
		}
		var timelineRaw []ContextItem
		if timelineLiveOK && q.MergeLocal && !q.SkipLocal && len(localMsgs) > 0 {
			merged := mergeLiveAndLocalInboxMsgs(conv, localMsgs, chatRes.Messages, outMap, footer)
			timelineRaw = appendLocalTopicTimeline(merged, q, tlMinTime, isBlocked, seen, outMap, nil)
			slices.SortStableFunc(timelineRaw, func(a, b ContextItem) int {
				return a.At.Compare(b.At)
			})
		} else {
			if timelineLiveOK {
				timelineRaw = convertLiveMessages(conv.Chat, chatRes.Messages, footer, q.AnchorAt, tlMinTime, isBlocked, seen, outMap, func(m extproto.Message) (bool, bool) {
					if sameTopicMessage(m.ID, m.RootID, m.ThreadID, q.TopicID, q.ThreadID) {
						return false, false
					}
					return true, false
				})
				for i := range timelineRaw {
					timelineRaw[i].Scope = "chat"
				}
			}
			if needLocalTimeline && len(localMsgs) > 0 {
				timelineRaw = appendLocalTopicTimeline(localMsgs, q, tlMinTime, isBlocked, seen, outMap, timelineRaw)
				slices.SortStableFunc(timelineRaw, func(a, b ContextItem) int {
					return a.At.Compare(b.At)
				})
			}
		}

		primary, timeline, trunc := boundTopicAndTimeline(primaryRaw, timelineRaw, q, maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes)
		hasMore := len(primary) < len(primaryRaw) || len(timeline) < len(timelineRaw)
		return ContextWindow{
			Items:        primary,
			Timeline:     timeline,
			Source:       contextSourceLive,
			HasMore:      hasMore,
			PagesFetched: 1,
			Truncated:    trunc,
		}, true
	}

	maxPages := q.MaxPages
	if maxPages <= 0 {
		maxPages = 1
	}
	if maxPages > contextMaxPages {
		maxPages = contextMaxPages
	}

	minAt := primaryMinTime
	if topicGroup && q.IncludeTimeline {
		minAt = tlMinTime
	}

	var (
		allMessages  []extproto.Message
		allObserved  []string
		pagesFetched int
		lastNext     string
		curBefore    = q.BeforeCursor
		seenCursors  = map[string]bool{}
	)
	if curBefore != "" {
		seenCursors[curBefore] = true
	}

	for page := 0; page < maxPages; page++ {
		var recent extproto.InboxRecentResult
		if err := run.call(liveCtx, extproto.MInboxRecent, extproto.InboxRecentRequest{
			ChatID: conv.Chat,
			Before: curBefore,
		}, &recent); err != nil {
			if pagesFetched == 0 {
				log.Printf("context resolver: live recent %s: %v", conv.ID, err)
				return ContextWindow{}, false
			}
			log.Printf("context resolver: live recent page %d %s: %v", page+1, conv.ID, err)
			break
		}
		pagesFetched++
		allMessages = append(allMessages, recent.Messages...)
		if obs := collectLiveObservedRecalls(conv.Chat, recent.Messages); len(obs) > 0 {
			allObserved = append(allObserved, obs...)
		}

		hitHardMinTime := false
		hitPageMinTime := false
		if (!q.MinTime.IsZero() || !minAt.IsZero()) && len(recent.Messages) > 0 {
			var oldestAt time.Time
			for _, m := range recent.Messages {
				if m.ChatID != "" && conv.Chat != "" && m.ChatID != conv.Chat {
					continue
				}
				if at := parseAt(m.At); !at.IsZero() && (oldestAt.IsZero() || at.Before(oldestAt)) {
					oldestAt = at
				}
			}
			if !oldestAt.IsZero() {
				if !q.MinTime.IsZero() && oldestAt.Before(q.MinTime) {
					hitHardMinTime = true
				}
				if !minAt.IsZero() && oldestAt.Before(minAt) {
					hitPageMinTime = true
				}
			}
		}

		next := ""
		if recent.History != nil {
			next = strings.TrimSpace(recent.History.Next)
		}
		if next == "" || seenCursors[next] || hitHardMinTime {
			lastNext = ""
			break
		}
		lastNext = next
		seenCursors[next] = true
		if hitPageMinTime {
			break
		}
		curBefore = next
	}

	r.persistLiveRecalls(ctx, conv.ID, q.Now, allObserved)
	recalled, recErr := r.reloadLiveRecalls(ctx, conv.ID, q.Now, allObserved)
	if recErr != nil {
		log.Printf("context resolver: post-rpc recall check %s: %v", conv.ID, recErr)
		return ContextWindow{}, false
	}
	isBlocked := func(id string) bool {
		return id != "" && (exclude[id] || recalled[id])
	}

	var outMap outboxIDMap
	if r.ext.store != nil {
		outMap, _ = r.ext.store.outboxNativeIDMapContext(ctx, conv.ID)
	}

	seen := map[string]bool{}
	var raw []ContextItem
	omittedByMaxAge := false
	liveCount := len(allMessages)
	if q.MergeLocal && !q.SkipLocal && r.ext.store != nil {
		localMsgs, err := r.ext.store.readMsgsUntilContext(ctx, conv.ID, localSinceQuery(minAt), q.AnchorAt)
		if err != nil {
			log.Printf("context resolver: merge local %s: %v", conv.ID, err)
			raw = convertLiveMessages(conv.Chat, allMessages, footer, q.AnchorAt, minAt, isBlocked, seen, outMap, nil)
		} else {
			merged := mergeLiveAndLocalInboxMsgs(conv, localMsgs, allMessages, outMap, footer)
			scope := ""
			if topicGroup && q.IncludeTimeline {
				scope = "chat"
			}
			for _, x := range merged {
				if !minAt.IsZero() && (x.At.IsZero() || x.At.Before(minAt)) {
					if !x.At.IsZero() && (q.MinTime.IsZero() || !x.At.Before(q.MinTime)) {
						if _, ok := convertLocalMsgItem(x, q, false, scope, isBlocked, map[string]bool{}, outMap); ok {
							omittedByMaxAge = true
						}
					}
					continue
				}
				if item, ok := convertLocalMsgItem(x, q, false, scope, isBlocked, seen, outMap); ok {
					raw = append(raw, item)
				}
			}
			slices.SortStableFunc(raw, func(a, b ContextItem) int {
				return a.At.Compare(b.At)
			})
		}
	} else {
		raw = convertLiveMessages(conv.Chat, allMessages, footer, q.AnchorAt, minAt, isBlocked, seen, outMap, nil)
		if !minAt.IsZero() && (q.MinTime.IsZero() || minAt.After(q.MinTime)) {
			allWithinHard := convertLiveMessages(conv.Chat, allMessages, footer, q.AnchorAt, q.MinTime, isBlocked, map[string]bool{}, outMap, nil)
			if len(allWithinHard) > len(raw) {
				omittedByMaxAge = true
			}
		}
	}

	var win ContextWindow
	win.Source = contextSourceLive
	win.PagesFetched = pagesFetched
	if liveCount == 0 && len(raw) > 0 {
		win.Source = contextSourceLocal
	}
	if lastNext != "" {
		win.HasMore = true
		win.NextCursor = lastNext
	}
	if omittedByMaxAge {
		win.HasMore = true
	}
	fmtOpts := contextFormatOpts{aiLabel: q.AILabel, unknownLabel: q.UnknownLabel}
	if topicGroup && q.IncludeTimeline {
		for i := range raw {
			raw[i].Scope = "chat"
		}
		win.Timeline, win.Truncated = boundContextItems(raw, tlMaxMsgs, tlMaxChars, tlRowRunes, fmtOpts)
		if len(win.Timeline) < len(raw) {
			win.HasMore = true
		}
		return win, true
	}
	win.Items, win.Truncated = boundContextItems(raw, maxMsgs, maxChars, rowRunes, fmtOpts)
	if len(win.Items) < len(raw) {
		win.HasMore = true
	}
	return win, true
}

func convertLiveMessages(
	chat string,
	messages []extproto.Message,
	footer string,
	anchorAt, minAt time.Time,
	isBlocked func(string) bool,
	seen map[string]bool,
	outMap outboxIDMap,
	filter func(extproto.Message) (keep bool, isRoot bool),
) []ContextItem {
	var out []ContextItem
	for _, m := range messages {
		if m.ChatID != "" && chat != "" && m.ChatID != chat {
			continue
		}
		// Never leak recalled original payloads (View.Original) or system notices.
		if m.View != nil && (m.View.Kind == "recalled" || m.View.Kind == "system") {
			continue
		}
		outID := outMap.nativeToOut[m.ID]
		if isBlocked(m.ID) || (outID != "" && isBlocked(outID)) {
			continue
		}
		if (m.ID != "" && seen[m.ID]) || (outID != "" && seen[outID]) {
			continue
		}
		at := parseAt(m.At)
		if !anchorAt.IsZero() && (at.IsZero() || at.After(anchorAt)) {
			continue
		}
		if !minAt.IsZero() && (at.IsZero() || at.Before(minAt)) {
			continue
		}
		isRoot := false
		if filter != nil {
			var keep bool
			keep, isRoot = filter(m)
			if !keep {
				continue
			}
		}
		text, attachments := extractContextBody(m.Text, m.View)
		if text == "" {
			continue
		}
		if m.ID != "" {
			seen[m.ID] = true
		}
		if outID != "" {
			seen[outID] = true
		}
		mine := m.Owner != nil && *m.Owner
		role := "user"
		if mine && endsInFooter(m.Text, footer) {
			role = "ai"
		} else if mine {
			role = "self"
		}
		out = append(out, ContextItem{
			ID:          m.ID,
			At:          at,
			Sender:      strings.TrimSpace(larkPromptData(m.Sender)),
			SenderName:  strings.TrimSpace(larkPromptData(m.SenderName)),
			Role:        role,
			Text:        text,
			IsRoot:      isRoot,
			Attachments: attachments,
		})
	}
	slices.SortStableFunc(out, func(a, b ContextItem) int {
		return a.At.Compare(b.At)
	})
	return out
}

func convertLocalMsgItem(
	x InboxMsg,
	q ContextQuery,
	isRoot bool,
	scope string,
	isBlocked func(string) bool,
	seen map[string]bool,
	outMap outboxIDMap,
) (ContextItem, bool) {
	nativeID := x.SourceID
	if nativeID == "" && x.Ref != "" {
		nativeID = outMap.refToNative[x.Ref]
	}
	if isBlocked(x.ID) || (nativeID != "" && isBlocked(nativeID)) {
		return ContextItem{}, false
	}
	if q.SkipOutbox && x.Ref != "" {
		return ContextItem{}, false
	}
	if x.View != nil && (x.View.Kind == "recalled" || x.View.Kind == "system") {
		return ContextItem{}, false
	}
	if !q.AnchorAt.IsZero() && (x.At.IsZero() || x.At.After(q.AnchorAt)) {
		return ContextItem{}, false
	}
	if (x.ID != "" && seen[x.ID]) || (nativeID != "" && seen[nativeID]) {
		return ContextItem{}, false
	}
	text, attachments := extractContextBody(x.Text, x.View)
	if text == "" {
		return ContextItem{}, false
	}
	if x.ID != "" {
		seen[x.ID] = true
	}
	if nativeID != "" {
		seen[nativeID] = true
	}
	role := "user"
	if x.Mine && x.Human {
		role = "self"
	} else if x.Ref != "" || x.Bot {
		role = "ai"
	} else if x.Mine {
		role = "self"
	}
	sourceID := ""
	if nativeID != "" && nativeID != x.ID {
		sourceID = nativeID
	}
	return ContextItem{
		ID:          x.ID,
		SourceID:    sourceID,
		At:          x.At,
		Sender:      strings.TrimSpace(larkPromptData(x.Sender)),
		SenderName:  strings.TrimSpace(larkPromptData(x.SenderName)),
		Role:        role,
		Text:        text,
		IsRoot:      isRoot,
		Scope:       scope,
		Attachments: attachments,
	}, true
}

func appendLocalTopicPrimary(
	conv InboxConv,
	localMsgs []InboxMsg,
	q ContextQuery,
	primaryMinTime time.Time,
	isBlocked func(string) bool,
	seen map[string]bool,
	outMap outboxIDMap,
	dst []ContextItem,
) []ContextItem {
	hasTopicMeta := conv.Ext == larkxID
	if !hasTopicMeta {
		for _, x := range localMsgs {
			if x.RootID != "" || x.ThreadID != "" || (q.TopicID != "" && x.ID == q.TopicID) {
				hasTopicMeta = true
				break
			}
		}
	}
	for _, x := range localMsgs {
		if hasTopicMeta && !sameTopicMessage(x.ID, x.RootID, x.ThreadID, q.TopicID, q.ThreadID) {
			continue
		}
		if !primaryMinTime.IsZero() && (x.At.IsZero() || x.At.Before(primaryMinTime)) {
			continue
		}
		if item, ok := convertLocalMsgItem(x, q, isTopicRootMsg(x.ID, x.RootID, q.TopicID, q.ThreadID), "", isBlocked, seen, outMap); ok {
			dst = append(dst, item)
		}
	}
	return dst
}

func appendLocalTopicTimeline(
	localMsgs []InboxMsg,
	q ContextQuery,
	tlMinTime time.Time,
	isBlocked func(string) bool,
	seen map[string]bool,
	outMap outboxIDMap,
	dst []ContextItem,
) []ContextItem {
	for _, x := range localMsgs {
		if sameTopicMessage(x.ID, x.RootID, x.ThreadID, q.TopicID, q.ThreadID) {
			continue
		}
		if !tlMinTime.IsZero() && (x.At.IsZero() || x.At.Before(tlMinTime)) {
			continue
		}
		if item, ok := convertLocalMsgItem(x, q, false, "chat", isBlocked, seen, outMap); ok {
			dst = append(dst, item)
		}
	}
	return dst
}

func hasLocalTopicMeta(conv InboxConv, q ContextQuery, batches ...[]InboxMsg) bool {
	if conv.Ext == larkxID {
		return true
	}
	for _, msgs := range batches {
		for _, x := range msgs {
			if x.RootID != "" || x.ThreadID != "" || (q.TopicID != "" && x.ID == q.TopicID) {
				return true
			}
		}
	}
	return false
}

func hasOlderLocalContext(
	conv InboxConv,
	localMsgs, olderMsgs []InboxMsg,
	win ContextWindow,
	q ContextQuery,
	topicGroup bool,
	primaryMinTime, tlMinTime time.Time,
	isBlocked func(string) bool,
	outMap outboxIDMap,
) bool {
	if len(olderMsgs) == 0 {
		return false
	}
	seen := make(map[string]bool, len(win.Items)+len(win.Timeline))
	for _, it := range win.Items {
		if it.ID != "" {
			seen[it.ID] = true
		}
		if it.SourceID != "" {
			seen[it.SourceID] = true
		}
	}
	for _, it := range win.Timeline {
		if it.ID != "" {
			seen[it.ID] = true
		}
		if it.SourceID != "" {
			seen[it.SourceID] = true
		}
	}
	if q.Scope == ScopeTopic {
		combined := make([]InboxMsg, 0, len(localMsgs)+len(olderMsgs))
		combined = append(combined, localMsgs...)
		combined = append(combined, olderMsgs...)
		normQ := normalizeTopicQuery(conv, q, combined, nil, false)
		topicMeta := hasLocalTopicMeta(conv, normQ, localMsgs, olderMsgs)
		if !primaryMinTime.IsZero() && (q.MinTime.IsZero() || primaryMinTime.After(q.MinTime)) {
			for _, x := range olderMsgs {
				if topicMeta && !sameTopicMessage(x.ID, x.RootID, x.ThreadID, normQ.TopicID, normQ.ThreadID) {
					continue
				}
				if !q.MinTime.IsZero() && (x.At.IsZero() || x.At.Before(q.MinTime)) {
					continue
				}
				if _, ok := convertLocalMsgItem(x, normQ, isTopicRootMsg(x.ID, x.RootID, normQ.TopicID, normQ.ThreadID), "", isBlocked, seen, outMap); ok {
					return true
				}
			}
		}
		if q.IncludeTimeline && topicGroup && !tlMinTime.IsZero() && (q.MinTime.IsZero() || tlMinTime.After(q.MinTime)) {
			if len(appendLocalTopicTimeline(olderMsgs, normQ, q.MinTime, isBlocked, seen, outMap, nil)) > 0 {
				return true
			}
		}
		return false
	}
	scope := ""
	if topicGroup && q.IncludeTimeline {
		scope = "chat"
	}
	for _, x := range olderMsgs {
		if !q.MinTime.IsZero() && (x.At.IsZero() || x.At.Before(q.MinTime)) {
			continue
		}
		if _, ok := convertLocalMsgItem(x, q, false, scope, isBlocked, seen, outMap); ok {
			return true
		}
	}
	return false
}

func resolveLocalContext(
	conv InboxConv,
	localMsgs []InboxMsg,
	q ContextQuery,
	topicGroup bool,
	isBlocked func(string) bool,
	outMap outboxIDMap,
	primaryMinTime, tlMinTime time.Time,
	maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes int,
) ContextWindow {
	seen := map[string]bool{}
	if q.Scope == ScopeTopic {
		q = normalizeTopicQuery(conv, q, localMsgs, nil, false)
		primaryRaw := appendLocalTopicPrimary(conv, localMsgs, q, primaryMinTime, isBlocked, seen, outMap, nil)
		var timelineRaw []ContextItem
		if q.IncludeTimeline && topicGroup {
			timelineRaw = appendLocalTopicTimeline(localMsgs, q, tlMinTime, isBlocked, seen, outMap, nil)
		}
		primary, timeline, trunc := boundTopicAndTimeline(primaryRaw, timelineRaw, q, maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes)
		hasMore := len(primary) < len(primaryRaw) || len(timeline) < len(timelineRaw)
		if !hasMore && !primaryMinTime.IsZero() && (q.MinTime.IsZero() || primaryMinTime.After(q.MinTime)) {
			topicMeta := hasLocalTopicMeta(conv, q, localMsgs)
			for _, x := range localMsgs {
				if x.At.IsZero() || !x.At.Before(primaryMinTime) {
					continue
				}
				if !q.MinTime.IsZero() && x.At.Before(q.MinTime) {
					continue
				}
				if topicMeta && !sameTopicMessage(x.ID, x.RootID, x.ThreadID, q.TopicID, q.ThreadID) {
					continue
				}
				if _, ok := convertLocalMsgItem(x, q, isTopicRootMsg(x.ID, x.RootID, q.TopicID, q.ThreadID), "", isBlocked, map[string]bool{}, outMap); ok {
					hasMore = true
					break
				}
			}
		}
		return ContextWindow{
			Items:     primary,
			Timeline:  timeline,
			Source:    contextSourceLocal,
			HasMore:   hasMore,
			Truncated: trunc,
		}
	}

	minAt := primaryMinTime
	if topicGroup && q.IncludeTimeline {
		minAt = tlMinTime
	}
	var raw []ContextItem
	omittedOlder := false
	for _, x := range localMsgs {
		scope := ""
		if topicGroup && q.IncludeTimeline {
			scope = "chat"
		}
		if !minAt.IsZero() && (x.At.IsZero() || x.At.Before(minAt)) {
			if !x.At.IsZero() && (q.MinTime.IsZero() || !x.At.Before(q.MinTime)) {
				if _, ok := convertLocalMsgItem(x, q, false, scope, isBlocked, map[string]bool{}, outMap); ok {
					omittedOlder = true
				}
			}
			continue
		}
		if item, ok := convertLocalMsgItem(x, q, false, scope, isBlocked, seen, outMap); ok {
			raw = append(raw, item)
		}
	}
	fmtOpts := contextFormatOpts{aiLabel: q.AILabel, unknownLabel: q.UnknownLabel}
	if topicGroup && q.IncludeTimeline {
		timeline, trunc := boundContextItems(raw, tlMaxMsgs, tlMaxChars, tlRowRunes, fmtOpts)
		return ContextWindow{Timeline: timeline, Source: contextSourceLocal, HasMore: omittedOlder || len(timeline) < len(raw), Truncated: trunc}
	}
	items, trunc := boundContextItems(raw, maxMsgs, maxChars, rowRunes, fmtOpts)
	return ContextWindow{Items: items, Source: contextSourceLocal, HasMore: omittedOlder || len(items) < len(raw), Truncated: trunc}
}

func boundTopicAndTimeline(
	primaryRaw, timelineRaw []ContextItem,
	q ContextQuery,
	maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes int,
) (primary, timeline []ContextItem, truncated bool) {
	primaryOpts := contextFormatOpts{includeRootTag: true, aiLabel: q.AILabel, unknownLabel: q.UnknownLabel}
	tlOpts := contextFormatOpts{aiLabel: q.AILabel, unknownLabel: q.UnknownLabel}
	pLimit := maxMsgs
	if q.TotalMaxMsgs > 0 && (pLimit <= 0 || q.TotalMaxMsgs < pLimit) {
		pLimit = q.TotalMaxMsgs
	}
	var truncPrimary, truncTimeline bool
	if q.UnboundedPrimary && q.TotalMaxMsgs <= 0 {
		primary = primaryRaw
	} else {
		primary, truncPrimary = boundContextItems(primaryRaw, pLimit, maxChars, rowRunes, primaryOpts)
	}
	tLimit := tlMaxMsgs
	if q.TotalMaxMsgs > 0 {
		rem := q.TotalMaxMsgs - len(primary)
		if rem <= 0 {
			return primary, nil, truncPrimary || len(timelineRaw) > 0
		}
		if tLimit <= 0 || rem < tLimit {
			tLimit = rem
		}
	}
	timeline, truncTimeline = boundContextItems(timelineRaw, tLimit, tlMaxChars, tlRowRunes, tlOpts)
	return primary, timeline, truncPrimary || truncTimeline
}

// isRealNativeThreadID distinguishes a genuine native Feishu thread_id from
// lark.py's root-message placeholder (where thread_id falls back to root_id).
func isRealNativeThreadID(threadID, msgID, rootID string) bool {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return false
	}
	if rootID != "" && threadID == rootID {
		return false
	}
	if msgID != "" && threadID == msgID {
		return false
	}
	return true
}

// normalizeTopicQuery reconciles a topic root ID and real native Feishu thread
// ID across conv metadata, live topic RPC results, and local ext_msgs before
// any local merge, topic-membership filter, root tagging, or timeline dedup.
// Root placeholders (thread_id == root_id or msg_id) never shadow a real native
// thread_id that appears later in cache or live results.
func normalizeTopicQuery(
	conv InboxConv,
	q ContextQuery,
	localMsgs []InboxMsg,
	liveMsgs []extproto.Message,
	matchedByThreadID bool,
) ContextQuery {
	topicID := strings.TrimSpace(q.TopicID)
	threadID := strings.TrimSpace(q.ThreadID)
	if !matchedByThreadID && threadID != "" && topicID != "" && threadID == topicID {
		threadID = ""
	}
	if matchedByThreadID && threadID == "" && topicID != "" {
		threadID = topicID
	}
	if conv.LatestTopic != nil {
		ltRoot := strings.TrimSpace(conv.LatestTopic.RootID)
		ltThread := strings.TrimSpace(conv.LatestTopic.ThreadID)
		ltReal := isRealNativeThreadID(ltThread, ltRoot, ltRoot)
		switch {
		case topicID != "" && ltReal && topicID == ltThread:
			threadID = ltThread
			if ltRoot != "" {
				topicID = ltRoot
			}
		case threadID != "" && ltReal && threadID == ltThread && ltRoot != "" && (topicID == "" || topicID == threadID):
			topicID = ltRoot
		case topicID != "" && ltRoot != "" && topicID == ltRoot && ltReal && (threadID == "" || threadID == topicID):
			threadID = ltThread
		}
	}
	if len(liveMsgs) > 0 {
		for _, m := range liveMsgs {
			realTID := isRealNativeThreadID(m.ThreadID, m.ID, m.RootID)
			if realTID && (m.ThreadID == threadID || m.ThreadID == topicID || (topicID != "" && (m.ID == topicID || m.RootID == topicID))) {
				if threadID == "" || threadID == topicID {
					threadID = m.ThreadID
				}
				if m.RootID != "" && (topicID == "" || topicID == threadID) {
					topicID = m.RootID
				}
			}
		}
		if (topicID == "" || topicID == threadID) && (matchedByThreadID || threadID != "") {
			for _, m := range liveMsgs {
				if m.RootID != "" && (matchedByThreadID || m.ThreadID == threadID) {
					topicID = m.RootID
					if (threadID == "" || threadID == topicID) && isRealNativeThreadID(m.ThreadID, m.ID, m.RootID) {
						threadID = m.ThreadID
					}
					break
				}
			}
		}
		if (topicID == "" || topicID == threadID) && (matchedByThreadID || threadID != "") {
			for _, m := range liveMsgs {
				if m.ID != "" && (m.RootID == "" || m.RootID == m.ID) && (matchedByThreadID || m.ThreadID == threadID) {
					topicID = m.ID
					if (threadID == "" || threadID == topicID) && isRealNativeThreadID(m.ThreadID, m.ID, m.RootID) {
						threadID = m.ThreadID
					}
					break
				}
			}
		}
	}
	if len(localMsgs) > 0 {
		for _, m := range localMsgs {
			realTID := isRealNativeThreadID(m.ThreadID, m.ID, m.RootID)
			if realTID && (m.ThreadID == topicID || m.ThreadID == threadID) {
				threadID = m.ThreadID
				if m.RootID != "" && (topicID == "" || topicID == threadID) {
					topicID = m.RootID
				}
			}
			if topicID != "" && (m.ID == topicID || m.RootID == topicID) && realTID && (threadID == "" || threadID == topicID) {
				threadID = m.ThreadID
			}
		}
		if threadID != "" && (topicID == "" || topicID == threadID) {
			for _, m := range localMsgs {
				if m.ThreadID == threadID && (m.RootID == "" || m.RootID == m.ID) && m.ID != "" {
					topicID = m.ID
					break
				}
			}
		}
	}
	if !matchedByThreadID && threadID != "" && topicID != "" && threadID == topicID {
		threadID = ""
	}
	q.TopicID = topicID
	q.ThreadID = threadID
	return q
}

func isTopicRootMsg(id, rootID, wantTopicID, wantThreadID string) bool {
	if id == "" {
		return false
	}
	if wantTopicID != "" && wantTopicID != wantThreadID {
		return id == wantTopicID
	}
	if wantTopicID != "" && id == wantTopicID {
		return true
	}
	return rootID == "" && wantThreadID != ""
}

func sameTopicMessage(id, rootID, threadID, wantTopicID, wantThreadID string) bool {
	if wantTopicID != "" && (id == wantTopicID || rootID == wantTopicID || threadID == wantTopicID) {
		return true
	}
	if wantThreadID != "" && (threadID == wantThreadID || id == wantThreadID || rootID == wantThreadID) {
		return true
	}
	return false
}

func extractContextBody(rawText string, view *extproto.MessageView) (string, []string) {
	if view != nil && (view.Kind == "recalled" || view.Kind == "system") {
		return "", nil
	}
	text := strings.TrimSpace(larkPromptData(rawText))
	var attachments []string
	if view != nil {
		attachments = collectViewAttachmentLabels(view)
		if text == "" {
			if view.Kind == "card" {
				text = strings.TrimSpace(larkPromptData(extractCardViewText(view, extContextChars)))
			} else if len(attachments) > 0 {
				text = strings.Join(attachments, " ")
			}
		}
	}
	return text, attachments
}

func collectViewAttachmentLabels(view *extproto.MessageView) []string {
	if view == nil || view.Kind == "recalled" || view.Kind == "system" {
		return nil
	}
	var out []string
	var walk func([]extproto.MessageNode)
	walk = func(nodes []extproto.MessageNode) {
		for _, n := range nodes {
			if len(out) >= 4 {
				return
			}
			switch n.Kind {
			case "image":
				if n.Tone != "sticker" && n.Tone != "poster" {
					out = append(out, "[图片]")
				}
			case "file":
				name := strings.TrimSpace(larkPromptData(n.Text))
				if name != "" {
					out = append(out, "[文件 "+clipRunes(oneLine(name), 60)+"]")
				} else {
					out = append(out, "[文件]")
				}
			}
			walk(n.Children)
		}
	}
	walk(view.Nodes)
	return out
}

type contextFormatOpts struct {
	includeRootTag   bool
	unboundedPrimary bool
	rowRunes         int
	timelineRowRunes int
	aiLabel          string // defaults to "你" if empty (pass aiSender for draft/watch)
	unknownLabel     string // defaults to "未知发送者"
}

func formatContextSender(item ContextItem, opts contextFormatOpts) string {
	switch item.Role {
	case "self":
		return "你"
	case "ai":
		if opts.aiLabel != "" {
			return opts.aiLabel
		}
		if item.SenderName != "" {
			return item.SenderName
		}
		return "你"
	default:
		if item.SenderName != "" {
			return item.SenderName
		}
		if item.Sender != "" {
			return item.Sender
		}
		if opts.unknownLabel != "" {
			return opts.unknownLabel
		}
		return "未知发送者"
	}
}

func formatContextLinePrefix(item ContextItem, opts contextFormatOpts) string {
	kind := ""
	if opts.includeRootTag && item.IsRoot {
		kind = "根帖 · "
	}
	name := formatContextSender(item, opts)
	stamp := ""
	if !item.At.IsZero() {
		stamp = " " + item.At.Local().Format("15:04")
	}
	return fmt.Sprintf("- %s%s%s: ", kind, name, stamp)
}

func formatContextItemLine(item ContextItem, rowRunes int, preserveNewlines bool, opts contextFormatOpts) string {
	prefix := formatContextLinePrefix(item, opts)
	body := strings.TrimSpace(item.Text)
	if !preserveNewlines {
		body = oneLine(body)
	}
	if rowRunes > 0 {
		body = clipRunes(body, rowRunes)
	}
	return prefix + body
}

// boundContextItems selects the newest items that fit strictly inside maxMsgs
// and maxChars (Unicode runes, including newline separators), returning items
// in chronological (oldest-first) order.
func boundContextItems(items []ContextItem, maxMsgs, maxChars, rowRunes int, opts contextFormatOpts) ([]ContextItem, bool) {
	if len(items) == 0 {
		return nil, false
	}
	var rev []ContextItem
	used := 0
	truncated := false
	for i := len(items) - 1; i >= 0; i-- {
		if maxMsgs > 0 && len(rev) >= maxMsgs {
			truncated = true
			break
		}
		item := items[i]
		body := oneLine(item.Text)
		if rowRunes > 0 {
			clipped := clipRunes(body, rowRunes)
			if clipped != body {
				truncated = true
			}
			body = clipped
		}
		prefix := formatContextLinePrefix(item, opts)
		line := prefix + body
		sep := 0
		if len(rev) > 0 {
			sep = 1
		}
		cost := sep + utf8.RuneCountInString(line)
		if maxChars > 0 && used+cost > maxChars {
			truncated = true
			if len(rev) > 0 {
				break
			}
			avail := maxChars - utf8.RuneCountInString(prefix) - 2
			if avail < 1 {
				break
			}
			body = clipRunes(oneLine(item.Text), avail)
			cost = utf8.RuneCountInString(prefix + body)
		}
		item.Text = body
		used += cost
		rev = append(rev, item)
	}
	out := make([]ContextItem, len(rev))
	for i := range rev {
		out[i] = rev[len(rev)-1-i]
	}
	return out, truncated
}

// formatContextWindowBlock renders win under extContextHeader, separating
// primary items and same-group nearby timeline items with extGroupTimelineHeader.
func formatContextWindowBlock(win ContextWindow, opts contextFormatOpts) string {
	if len(win.Items) == 0 && len(win.Timeline) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(extContextHeader)
	for _, item := range win.Items {
		b.WriteString(formatContextItemLine(item, 0, opts.unboundedPrimary, opts) + "\n")
	}
	if len(win.Timeline) > 0 {
		b.WriteString(extGroupTimelineHeader)
		tlOpts := opts
		tlOpts.includeRootTag = false
		for _, item := range win.Timeline {
			b.WriteString(formatContextItemLine(item, 0, false, tlOpts) + "\n")
		}
	}
	return b.String()
}

// filterContextWindowExcludes removes any items or timeline entries whose ID
// or SourceID appears in excludeIDs or dropMap. Used inside lock/tx settlement
// to reconcile concurrent batch arrivals, expanded quote IDs, and late recalls.
func filterContextWindowExcludes(win ContextWindow, excludeIDs []string, dropMap map[string]bool) ContextWindow {
	if (len(excludeIDs) == 0 && len(dropMap) == 0) || (len(win.Items) == 0 && len(win.Timeline) == 0) {
		return win
	}
	var drop map[string]bool
	if len(excludeIDs) > 0 {
		drop = make(map[string]bool, len(excludeIDs))
		for _, id := range excludeIDs {
			if id != "" {
				drop[id] = true
			}
		}
	}
	shouldDrop := func(item ContextItem) bool {
		if item.ID != "" && (drop[item.ID] || dropMap[item.ID]) {
			return true
		}
		if item.SourceID != "" && (drop[item.SourceID] || dropMap[item.SourceID]) {
			return true
		}
		return false
	}
	filter := func(in []ContextItem) []ContextItem {
		if len(in) == 0 {
			return nil
		}
		out := make([]ContextItem, 0, len(in))
		for _, item := range in {
			if shouldDrop(item) {
				continue
			}
			out = append(out, item)
		}
		return out
	}
	win.Items = filter(win.Items)
	win.Timeline = filter(win.Timeline)
	return win
}

// ResolveMessage fetches a single referenced message within q.ConvID through
// the same recall-suppression, outbox-ID-mapping, post-RPC recheck, and time-window
// gates as Resolve. Callers must not hold sp.mu, store.mu, or an open DB tx
// when q.AllowLive is true.
func (r *ContextResolver) ResolveMessage(ctx context.Context, q ContextQuery) (ContextWindow, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	msgID := strings.TrimSpace(q.MessageID)
	if msgID == "" {
		return ContextWindow{}, fmt.Errorf("message_id is required")
	}
	now := r.nowTime(q.Now)
	refTime := q.AnchorAt
	if refTime.IsZero() {
		refTime = now
	}
	rctx := ctx
	timeout := q.Timeout
	if timeout <= 0 && q.AllowLive {
		timeout = contextLiveTimeout
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		rctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	var conv InboxConv
	hasConv := false
	if q.Conv != nil {
		conv = *q.Conv
		hasConv = true
	} else if r != nil && r.ext != nil && r.ext.store != nil && q.ConvID != "" {
		c, ok, err := r.ext.store.convContext(rctx, q.ConvID)
		if err != nil {
			if q.AllowLive && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
				return ContextWindow{Source: contextSourceUnavailable}, nil
			}
			return ContextWindow{}, err
		}
		if ok {
			conv = c
			hasConv = true
		}
	}
	convID := q.ConvID
	if convID == "" && hasConv {
		convID = conv.ID
	}

	minTime := q.MinTime
	if q.MaxAge > 0 {
		if bound := refTime.Add(-q.MaxAge); minTime.IsZero() || bound.After(minTime) {
			minTime = bound
		}
	}
	maxChars := q.MaxChars
	if maxChars <= 0 {
		maxChars = extContextChars
	}
	rowRunes := q.RowRunes
	if rowRunes <= 0 {
		rowRunes = extContextRowRunes
	}

	var outMap outboxIDMap
	if r != nil && r.ext != nil && r.ext.store != nil && convID != "" {
		outMap, _ = r.ext.store.outboxNativeIDMapContext(rctx, convID)
	}
	nativeID := ""
	outID := ""
	if ref, ok := strings.CutPrefix(msgID, "out:"); ok {
		nativeID = outMap.refToNative[ref]
		outID = msgID
	} else {
		nativeID = msgID
		outID = outMap.nativeToOut[msgID]
	}

	loadRecalled := func() (map[string]bool, error) {
		if r == nil || r.ext == nil || r.ext.store == nil || convID == "" {
			return nil, nil
		}
		return r.ext.store.recalledMsgIDsContext(rctx, convID, r.nowTime(q.Now))
	}
	recalled, err := loadRecalled()
	if err != nil {
		return ContextWindow{}, err
	}
	isBlocked := func(rec map[string]bool) func(string) bool {
		return func(id string) bool {
			return id != "" && rec[id]
		}
	}
	if recalled[msgID] || (nativeID != "" && recalled[nativeID]) || (outID != "" && recalled[outID]) {
		return ContextWindow{Source: contextSourceLocal}, nil
	}

	requireTopic := q.Scope == ScopeTopic && (q.TopicID != "" || q.ThreadID != "")
	fmtOpts := contextFormatOpts{includeRootTag: requireTopic, aiLabel: q.AILabel, unknownLabel: q.UnknownLabel}

	liveUnavailable := false
	if q.AllowLive && hasConv && r != nil && r.ext != nil && conv.Kind != "doc" && conv.Ext == larkxID {
		run := r.ext.run(conv.Ext)
		peer, proc := run.messageReadPeer()
		if peer == nil {
			return ContextWindow{Source: contextSourceUnavailable}, nil
		}
		rpcMsgID := msgID
		if nativeID != "" {
			rpcMsgID = nativeID
		}
		liveCtx, cancelLive := splitLiveContextBudget(rctx)
		var res extproto.InboxLarkActionResult
		req := struct {
			extproto.InboxLarkActionRequest
			Generation string `json:"_proc_generation,omitempty"`
		}{extproto.InboxLarkActionRequest{ChatID: conv.Chat, Action: "read_message", MessageID: rpcMsgID}, proc.Generation}
		rpcErr := peer.Call(liveCtx, extproto.MInboxLarkAction, req, &res)
		cancelLive()
		authoritative := proc.Generation != "" && slices.Contains(proc.Capabilities, capLarkReadMessageStatus)
		if proc.PID == 0 { // In-process test peers have no supervisor.
			authoritative = run.man.has(capLarkReadMessageStatus)
		}
		if rpcErr == nil {
			var observed []string
			if authoritative {
				observed = collectLiveObservedRecalls(conv.Chat, res.Messages)
			}
			r.persistLiveRecalls(rctx, conv.ID, q.Now, observed)
			recalledPost, recErr := r.reloadLiveRecalls(rctx, conv.ID, q.Now, observed)
			if recErr != nil {
				log.Printf("context resolver: post-rpc recall check msg %s/%s: %v", conv.ID, msgID, recErr)
				return ContextWindow{Source: contextSourceUnavailable}, nil
			}
			if requireTopic {
				q = normalizeTopicQuery(conv, q, nil, nil, false)
			}
			seen := map[string]bool{}
			raw := convertLiveMessages(conv.Chat, res.Messages, r.ext.footer(), q.AnchorAt, minTime, isBlocked(recalledPost), seen, outMap, func(m extproto.Message) (bool, bool) {
				if m.ID != rpcMsgID && m.ID != msgID {
					return false, false
				}
				if requireTopic && !sameTopicMessage(m.ID, m.RootID, m.ThreadID, q.TopicID, q.ThreadID) {
					return false, false
				}
				return true, requireTopic && isTopicRootMsg(m.ID, m.RootID, q.TopicID, q.ThreadID)
			})
			items, trunc := boundContextItems(raw, 1, maxChars, rowRunes, fmtOpts)
			return ContextWindow{
				Items:        items,
				Source:       contextSourceLive,
				PagesFetched: 1,
				Truncated:    trunc,
			}, nil
		}
		if !authoritative {
			return ContextWindow{Source: contextSourceUnavailable}, nil
		}
		var protoErr *extproto.Error
		if errors.As(rpcErr, &protoErr) {
			switch protoErr.Code {
			case extproto.ErrNotRunning, extproto.ErrClosed, extproto.ErrHubUnavailable:
				return ContextWindow{Source: contextSourceUnavailable}, nil
			case extproto.ErrMessageRecalled, extproto.ErrMessageNotFound:
				var recallIDs []string
				for _, rid := range []string{rpcMsgID, msgID, outID} {
					if rid != "" && !slices.Contains(recallIDs, rid) {
						recallIDs = append(recallIDs, rid)
					}
				}
				r.persistLiveRecalls(rctx, conv.ID, q.Now, recallIDs)
				return ContextWindow{
					Source:       contextSourceLive,
					PagesFetched: 1,
				}, nil
			case extproto.ErrMessageUnreadable:
				return ContextWindow{
					Source:       contextSourceLive,
					PagesFetched: 1,
				}, nil
			}
		}
		log.Printf("context resolver: live read_message %s/%s: %v", conv.ID, msgID, rpcErr)
		currentPeer, currentProc := run.messageReadPeer()
		if currentPeer != peer || currentProc.Generation != proc.Generation {
			return ContextWindow{Source: contextSourceUnavailable}, nil
		}
		liveUnavailable = true
	}

	if q.SkipLocal || r == nil || r.ext == nil || r.ext.store == nil || convID == "" {
		if liveUnavailable {
			return ContextWindow{Source: contextSourceUnavailable}, nil
		}
		return ContextWindow{Source: contextSourceLocal}, nil
	}
	if rctx.Err() != nil {
		if liveUnavailable {
			return ContextWindow{Source: contextSourceUnavailable}, nil
		}
		return ContextWindow{}, rctx.Err()
	}
	if liveUnavailable {
		recalled, err = loadRecalled()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return ContextWindow{Source: contextSourceUnavailable}, nil
			}
			return ContextWindow{}, err
		}
		if recalled[msgID] || (nativeID != "" && recalled[nativeID]) || (outID != "" && recalled[outID]) {
			return ContextWindow{Source: contextSourceLocal}, nil
		}
	}

	localMsgs, err := r.ext.store.readMsgsUntilContext(rctx, convID, localSinceQuery(minTime), q.AnchorAt)
	if err != nil {
		if liveUnavailable && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
			return ContextWindow{Source: contextSourceUnavailable}, nil
		}
		return ContextWindow{}, err
	}
	if requireTopic {
		q = normalizeTopicQuery(conv, q, localMsgs, nil, false)
	}
	seen := map[string]bool{}
	blocked := isBlocked(recalled)
	var raw []ContextItem
	for _, x := range localMsgs {
		match := x.ID == msgID || x.SourceID == msgID ||
			(nativeID != "" && (x.ID == nativeID || x.SourceID == nativeID)) ||
			(x.Ref != "" && outMap.refToNative[x.Ref] == msgID)
		if !match {
			continue
		}
		if !minTime.IsZero() && (x.At.IsZero() || x.At.Before(minTime)) {
			continue
		}
		if requireTopic && !sameTopicMessage(x.ID, x.RootID, x.ThreadID, q.TopicID, q.ThreadID) {
			continue
		}
		isRoot := requireTopic && isTopicRootMsg(x.ID, x.RootID, q.TopicID, q.ThreadID)
		if item, ok := convertLocalMsgItem(x, q, isRoot, "", blocked, seen, outMap); ok {
			raw = append(raw, item)
			break
		}
	}
	items, trunc := boundContextItems(raw, 1, maxChars, rowRunes, fmtOpts)
	src := contextSourceLocal
	if len(items) == 0 && liveUnavailable {
		src = contextSourceUnavailable
	}
	return ContextWindow{
		Items:     items,
		Source:    src,
		Truncated: trunc,
	}, nil
}
