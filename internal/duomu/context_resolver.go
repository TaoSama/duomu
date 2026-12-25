package duomu

import (
	"context"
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
	ConvID           string                    // e.g. "larkx:7723141925339040748"
	Conv             *InboxConv                // optional preloaded snapshot (avoids store.mu when caller already holds it)
	Scope            ContextScope              // ScopeChat | ScopeTopic | ScopeDoc
	TopicID          string                    // topic root message ID
	ThreadID         string                    // optional native Feishu thread ID for live topic reads
	TopicGroup       bool                      // group chat uses topic/thread mode
	AnchorMsgID      string                    // triggering message ID, excluded from results
	ExcludeIDs       []string                  // already-shown quote IDs or batch message IDs
	AnchorAt         time.Time                 // upper timestamp bound for live/local messages (zero = unbounded)
	BeforeCursor     string                    // pagination cursor for live reads (e.g. "m:120")
	MaxMsgs          int                       // primary message count limit
	MaxChars         int                       // primary Unicode rune budget (strict, including newlines)
	RowRunes         int                       // per-line body rune clip for primary items
	UnboundedPrimary bool                      // preserve complete primary topic items without truncation
	IncludeTimeline  bool                      // include same-group nearby timeline for topic groups
	TimelineMaxMsgs  int                       // defaults to extGroupTimelineMsgs
	TimelineMaxChars int                       // defaults to extGroupTimelineChars
	TimelineRowRunes int                       // defaults to extGroupTimelineRow
	TimelineMaxAge   time.Duration             // defaults to MaxAge or 24h
	MaxAge           time.Duration             // max age relative to AnchorAt/now for chat/timeline items (0 = unbounded)
	Timeout          time.Duration             // live RPC timeout (defaults to contextLiveTimeout)
	AllowLive        bool                      // must be false whenever holding sp.mu, store.mu, or an open DB tx
	SkipLocal        bool                      // skip local ext_msgs fallback (e.g. inbox_draft when conversation is off)
	SkipOutbox       bool                      // skip local outbox rows (Ref != "")
	Supplied         []extproto.ContextMessage // source context attached on channel.receive
	MinTime          time.Time                 // optional hard lower timestamp bound
	Now              time.Time                 // optional clock override for tests
	AILabel          string                    // optional sender label for AI replies (e.g. aiSender)
	UnknownLabel     string                    // optional fallback sender label (defaults to "未知发送者")
}

// ContextItem is one sanitized, normalized message inside a ContextWindow.
type ContextItem struct {
	ID          string    `json:"id,omitempty"`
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
	Items      []ContextItem `json:"items,omitempty"`
	Timeline   []ContextItem `json:"timeline,omitempty"`
	Source     string        `json:"source"` // supplied | live | local | unavailable
	HasMore    bool          `json:"has_more,omitempty"`
	NextCursor string        `json:"next_cursor,omitempty"`
	Truncated  bool          `json:"truncated,omitempty"`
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
	if q.Scope == "" {
		q.Scope = ScopeChat
	}
	now := r.nowTime(q.Now)
	refTime := q.AnchorAt
	if refTime.IsZero() {
		refTime = now
	}

	var conv InboxConv
	hasConv := false
	if q.Conv != nil {
		conv = *q.Conv
		hasConv = true
	} else if r != nil && r.ext != nil && r.ext.store != nil && q.ConvID != "" {
		if c, ok := r.ext.store.conv(q.ConvID); ok {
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

	var recalled map[string]bool
	if r != nil && r.ext != nil && r.ext.store != nil && convID != "" {
		var err error
		recalled, err = r.ext.store.recalledMsgIDs(convID, now)
		if err != nil {
			return ContextWindow{}, err
		}
	}
	isBlocked := func(id string) bool {
		return id != "" && (exclude[id] || recalled[id])
	}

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

	chatMinTime := q.MinTime
	if q.MaxAge > 0 {
		if bound := refTime.Add(-q.MaxAge); chatMinTime.IsZero() || bound.After(chatMinTime) {
			chatMinTime = bound
		}
	}
	tlMinTime := q.MinTime
	if tlMaxAge > 0 {
		if bound := refTime.Add(-tlMaxAge); tlMinTime.IsZero() || bound.After(tlMinTime) {
			tlMinTime = bound
		}
	}

	// Priority 1: source context attached on channel.receive.
	if len(q.Supplied) > 0 {
		win, ok := resolveSuppliedContext(q, isBlocked, maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes)
		if ok {
			return win, nil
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
				win, ok := r.resolveLiveContext(ctx, run, conv, q, topicGroup, isBlocked,
					chatMinTime, tlMinTime, maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes)
				if ok {
					return win, nil
				}
				liveUnavailable = true
			}
		}
	}

	// Priority 3: local ext_msgs fallback.
	if q.SkipLocal || r == nil || r.ext == nil || r.ext.store == nil || convID == "" {
		if liveUnavailable {
			return ContextWindow{Source: contextSourceUnavailable}, nil
		}
		return ContextWindow{Source: contextSourceLocal}, nil
	}

	since := chatMinTime
	if q.Scope == ScopeTopic {
		since = q.MinTime
	}
	localMsgs, err := r.ext.store.readMsgsUntil(convID, since, q.AnchorAt)
	if err != nil {
		return ContextWindow{}, err
	}
	win := resolveLocalContext(conv, localMsgs, q, topicGroup, isBlocked,
		chatMinTime, tlMinTime, maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes)
	if len(win.Items) == 0 && len(win.Timeline) == 0 && liveUnavailable {
		win.Source = contextSourceUnavailable
	}
	return win, nil
}

func resolveSuppliedContext(
	q ContextQuery,
	isBlocked func(string) bool,
	maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes int,
) (ContextWindow, bool) {
	seen := map[string]bool{}
	var primaryRaw, timelineRaw []ContextItem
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
	return ContextWindow{
		Items:     primary,
		Timeline:  timeline,
		Source:    contextSourceSupplied,
		Truncated: truncPrimary || truncTimeline,
	}, true
}

func (r *ContextResolver) resolveLiveContext(
	ctx context.Context,
	run *extRun,
	conv InboxConv,
	q ContextQuery,
	topicGroup bool,
	isBlocked func(string) bool,
	chatMinTime, tlMinTime time.Time,
	maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes int,
) (ContextWindow, bool) {
	timeout := q.Timeout
	if timeout <= 0 {
		timeout = contextLiveTimeout
	}
	lctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	footer := r.ext.footer()

	if q.Scope == ScopeTopic {
		canTopic := conv.Ext == larkxID && run.man.has(capLarkInbox) && (q.ThreadID != "" || q.TopicID != "")
		wantTimeline := q.IncludeTimeline && topicGroup
		if !canTopic && !wantTimeline {
			return ContextWindow{}, false
		}
		var (
			topicRes extproto.InboxLarkActionResult
			topicErr error
			chatRes  extproto.InboxRecentResult
			chatErr  error
			wg       sync.WaitGroup
		)
		if canTopic {
			wg.Add(1)
			go func() {
				defer wg.Done()
				topicErr = run.call(lctx, extproto.MInboxLarkAction, extproto.InboxLarkActionRequest{
					ChatID:    conv.Chat,
					Action:    "topic",
					ThreadID:  q.ThreadID,
					MessageID: q.TopicID,
				}, &topicRes)
			}()
		} else {
			topicErr = context.Canceled
		}
		if wantTimeline {
			wg.Add(1)
			go func() {
				defer wg.Done()
				chatErr = run.call(lctx, extproto.MInboxRecent, extproto.InboxRecentRequest{
					ChatID: conv.Chat,
				}, &chatRes)
			}()
		} else {
			chatErr = context.Canceled
		}
		wg.Wait()
		if topicErr != nil && chatErr != nil {
			if canTopic && topicErr != nil {
				log.Printf("context resolver: live topic %s: %v", conv.ID, topicErr)
			}
			if wantTimeline && chatErr != nil {
				log.Printf("context resolver: live timeline %s: %v", conv.ID, chatErr)
			}
			return ContextWindow{}, false
		}

		seen := map[string]bool{}
		var primaryRaw []ContextItem
		if topicErr == nil {
			primaryRaw = convertLiveMessages(conv.Chat, topicRes.Messages, footer, q.AnchorAt, q.MinTime, isBlocked, seen, func(m extproto.Message) (bool, bool) {
				isRoot := q.TopicID != "" && m.ID == q.TopicID
				return true, isRoot
			})
		}
		var timelineRaw []ContextItem
		if chatErr == nil {
			timelineRaw = convertLiveMessages(conv.Chat, chatRes.Messages, footer, q.AnchorAt, tlMinTime, isBlocked, seen, func(m extproto.Message) (bool, bool) {
				if sameTopicMessage(m.ID, m.RootID, m.ThreadID, q.TopicID, q.ThreadID) {
					return false, false
				}
				return true, false
			})
			for i := range timelineRaw {
				timelineRaw[i].Scope = "chat"
			}
		}

		var primary []ContextItem
		var truncPrimary, truncTimeline bool
		primaryOpts := contextFormatOpts{includeRootTag: true, aiLabel: q.AILabel, unknownLabel: q.UnknownLabel}
		tlOpts := contextFormatOpts{aiLabel: q.AILabel, unknownLabel: q.UnknownLabel}
		if q.UnboundedPrimary {
			primary = primaryRaw
		} else {
			primary, truncPrimary = boundContextItems(primaryRaw, maxMsgs, maxChars, rowRunes, primaryOpts)
		}
		timeline, truncTimeline := boundContextItems(timelineRaw, tlMaxMsgs, tlMaxChars, tlRowRunes, tlOpts)
		if topicErr != nil && len(timeline) == 0 {
			return ContextWindow{}, false
		}
		return ContextWindow{
			Items:     primary,
			Timeline:  timeline,
			Source:    contextSourceLive,
			Truncated: truncPrimary || truncTimeline,
		}, true
	}

	var recent extproto.InboxRecentResult
	if err := run.call(lctx, extproto.MInboxRecent, extproto.InboxRecentRequest{
		ChatID: conv.Chat,
		Before: q.BeforeCursor,
	}, &recent); err != nil {
		log.Printf("context resolver: live recent %s: %v", conv.ID, err)
		return ContextWindow{}, false
	}

	seen := map[string]bool{}
	minAt := chatMinTime
	if topicGroup && q.IncludeTimeline {
		minAt = tlMinTime
	}
	raw := convertLiveMessages(conv.Chat, recent.Messages, footer, q.AnchorAt, minAt, isBlocked, seen, nil)

	var win ContextWindow
	win.Source = contextSourceLive
	if recent.History != nil && recent.History.Next != "" && recent.History.Next != q.BeforeCursor {
		win.HasMore = true
		win.NextCursor = recent.History.Next
	}
	fmtOpts := contextFormatOpts{aiLabel: q.AILabel, unknownLabel: q.UnknownLabel}
	if topicGroup && q.IncludeTimeline {
		for i := range raw {
			raw[i].Scope = "chat"
		}
		win.Timeline, win.Truncated = boundContextItems(raw, tlMaxMsgs, tlMaxChars, tlRowRunes, fmtOpts)
		return win, true
	}
	win.Items, win.Truncated = boundContextItems(raw, maxMsgs, maxChars, rowRunes, fmtOpts)
	return win, true
}

func convertLiveMessages(
	chat string,
	messages []extproto.Message,
	footer string,
	anchorAt, minAt time.Time,
	isBlocked func(string) bool,
	seen map[string]bool,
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
		if isBlocked(m.ID) || (m.ID != "" && seen[m.ID]) {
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

func resolveLocalContext(
	conv InboxConv,
	localMsgs []InboxMsg,
	q ContextQuery,
	topicGroup bool,
	isBlocked func(string) bool,
	chatMinTime, tlMinTime time.Time,
	maxMsgs, maxChars, rowRunes, tlMaxMsgs, tlMaxChars, tlRowRunes int,
) ContextWindow {
	seen := map[string]bool{}
	toItem := func(x InboxMsg, isRoot bool, scope string) (ContextItem, bool) {
		if isBlocked(x.ID) || (x.SourceID != "" && isBlocked(x.SourceID)) {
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
		if (x.ID != "" && seen[x.ID]) || (x.SourceID != "" && seen[x.SourceID]) {
			return ContextItem{}, false
		}
		text, attachments := extractContextBody(x.Text, x.View)
		if text == "" {
			return ContextItem{}, false
		}
		if x.ID != "" {
			seen[x.ID] = true
		}
		if x.SourceID != "" {
			seen[x.SourceID] = true
		}
		role := "user"
		if x.Mine && x.Human {
			role = "self"
		} else if x.Ref != "" || x.Bot {
			role = "ai"
		} else if x.Mine {
			role = "self"
		}
		return ContextItem{
			ID:          x.ID,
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

	if q.Scope == ScopeTopic {
		hasTopicMeta := conv.Ext == larkxID
		if !hasTopicMeta {
			for _, x := range localMsgs {
				if x.RootID != "" || x.ThreadID != "" || (q.TopicID != "" && x.ID == q.TopicID) {
					hasTopicMeta = true
					break
				}
			}
		}
		var primaryRaw, timelineRaw []ContextItem
		for _, x := range localMsgs {
			if hasTopicMeta && !sameTopicMessage(x.ID, x.RootID, x.ThreadID, q.TopicID, q.ThreadID) {
				continue
			}
			if !q.MinTime.IsZero() && !x.At.IsZero() && x.At.Before(q.MinTime) {
				continue
			}
			if item, ok := toItem(x, q.TopicID != "" && x.ID == q.TopicID, ""); ok {
				primaryRaw = append(primaryRaw, item)
			}
		}
		if q.IncludeTimeline && topicGroup {
			for _, x := range localMsgs {
				if sameTopicMessage(x.ID, x.RootID, x.ThreadID, q.TopicID, q.ThreadID) {
					continue
				}
				if !tlMinTime.IsZero() && (x.At.IsZero() || x.At.Before(tlMinTime)) {
					continue
				}
				if item, ok := toItem(x, false, "chat"); ok {
					timelineRaw = append(timelineRaw, item)
				}
			}
		}
		var primary []ContextItem
		var truncPrimary, truncTimeline bool
		primaryOpts := contextFormatOpts{includeRootTag: true, aiLabel: q.AILabel, unknownLabel: q.UnknownLabel}
		tlOpts := contextFormatOpts{aiLabel: q.AILabel, unknownLabel: q.UnknownLabel}
		if q.UnboundedPrimary {
			primary = primaryRaw
		} else {
			primary, truncPrimary = boundContextItems(primaryRaw, maxMsgs, maxChars, rowRunes, primaryOpts)
		}
		timeline, truncTimeline := boundContextItems(timelineRaw, tlMaxMsgs, tlMaxChars, tlRowRunes, tlOpts)
		return ContextWindow{
			Items:     primary,
			Timeline:  timeline,
			Source:    contextSourceLocal,
			Truncated: truncPrimary || truncTimeline,
		}
	}

	minAt := chatMinTime
	if topicGroup && q.IncludeTimeline {
		minAt = tlMinTime
	}
	var raw []ContextItem
	for _, x := range localMsgs {
		if !minAt.IsZero() && (x.At.IsZero() || x.At.Before(minAt)) {
			continue
		}
		scope := ""
		if topicGroup && q.IncludeTimeline {
			scope = "chat"
		}
		if item, ok := toItem(x, false, scope); ok {
			raw = append(raw, item)
		}
	}
	fmtOpts := contextFormatOpts{aiLabel: q.AILabel, unknownLabel: q.UnknownLabel}
	if topicGroup && q.IncludeTimeline {
		timeline, trunc := boundContextItems(raw, tlMaxMsgs, tlMaxChars, tlRowRunes, fmtOpts)
		return ContextWindow{Timeline: timeline, Source: contextSourceLocal, Truncated: trunc}
	}
	items, trunc := boundContextItems(raw, maxMsgs, maxChars, rowRunes, fmtOpts)
	return ContextWindow{Items: items, Source: contextSourceLocal, Truncated: trunc}
}

func sameTopicMessage(id, rootID, threadID, wantTopicID, wantThreadID string) bool {
	if wantTopicID != "" && (id == wantTopicID || rootID == wantTopicID) {
		return true
	}
	if wantThreadID != "" && threadID == wantThreadID {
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
// appears in excludeIDs. Used after locking to reconcile concurrent batch arrivals.
func filterContextWindowExcludes(win ContextWindow, excludeIDs []string) ContextWindow {
	if len(excludeIDs) == 0 || (len(win.Items) == 0 && len(win.Timeline) == 0) {
		return win
	}
	drop := make(map[string]bool, len(excludeIDs))
	for _, id := range excludeIDs {
		if id != "" {
			drop[id] = true
		}
	}
	if len(drop) == 0 {
		return win
	}
	filter := func(in []ContextItem) []ContextItem {
		if len(in) == 0 {
			return nil
		}
		out := make([]ContextItem, 0, len(in))
		for _, item := range in {
			if item.ID != "" && drop[item.ID] {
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
