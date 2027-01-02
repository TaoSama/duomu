package duomu

import (
	"context"
	"encoding/base64"
	"errors"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/TaoSama/duomu/internal/extproto"
)

// What becomes of extension messages (extensions/README.md §4): every chat
// shows in the inbox; only chats you opened hand messages to an agent, and
// only those that start with the trigger word (or every message from you, for
// extensions whose chats are yours alone). Answers go back where the request
// came from, with the footer.

const (
	extFresh        = 10 * time.Minute // older than this, history: it shows, it doesn't trigger
	extContextMsgs  = 10
	extContextChars = 4000
	// The account owner's own request carries as much chat as a topic does.
	extOwnerContextMsgs  = 50
	extOwnerContextChars = 20000
	extOwnerContextAge   = 7 * 24 * time.Hour
	defaultTrigger       = "/ai"
	defaultFooter        = "🤖 AI 代答，仅供参考 · {agent} · {model} · {elapsed}"
	// defaultWorkingReaction is Feishu's 「在做了」 reaction.
	defaultWorkingReaction = "OnIt"
	handlerCollie          = "collie"
	handlerAgent           = "agent"
	convsOwner             = "owner" // manifest defaults.conversations: the bound person's chat is on, no trigger word
	triggerMostLen         = 16
)

// incomingMsg is a message from either way in (archive or receive).
type incomingMsg struct {
	Chat, ChatName, ChatKind  string
	ID, Sender, SenderName    string
	Mine                      bool     // sent by the signed-in account
	Muted                     *bool    // the chat is muted in the chat app (nil: not known)
	Folded                    *bool    // folded away in the chat app's list (nil: not known)
	TopicGroup                *bool    // group chat uses topic/thread mode (nil: not known)
	Tags                      []string // what the chat is besides its kind (nil: not known)
	ChatLink                  string   // whitelisted project/issue link from group description
	AtMe                      bool     // someone else @-mentioned you, or everyone
	Avatar                    string   // the chat's picture ("" not known)
	SenderAvatar              string   // the sender's picture ("" not known), separate from the chat picture
	Owner                     bool     // sent by the person the bot is bound to
	Mention                   bool     // you @-mentioned yourself: a request like the trigger word
	Mentions                  []extproto.MessageMention
	BindingEpoch              uint64
	Addressed                 bool
	OtherMention, HumanSender *bool
	NotPerson                 bool
	SentAt                    time.Time // as the platform said it; zero when it didn't
	Topic                     string    // a group topic that is a conversation of its own ("" none)
	RootID                    string    // Lark topic root; empty outside a topic
	LarkMessage               extproto.LarkMessage
	Text, Quote               string
	Context                   []extproto.ContextMessage
	ContextHasMore            bool
	ContextUnavailable        bool
	Preview                   string
	View                      *extproto.MessageView
	At                        time.Time
	Live                      bool // not history being caught up
	Updated                   bool // in-place update of an existing message (e.g. card state changed)
	Unsupported               []string
	Files                     []string            // saved on the hub
	Images                    []string            // larkx request images saved on the hub
	MediaRefs                 []extproto.MediaRef // lazy larkx attachments fetched via connector.inbox.media
	rawImages                 []extproto.Blob     // inline images materialized lazily inside fileIncoming
	rawFiles                  []extproto.Blob     // inline files materialized lazily inside fileIncoming
	bypassActionEchoHold      bool                // true when replaying a released action-echo hold
}

func (in incomingMsg) hasAttachments() bool {
	return len(in.Files) > 0 || len(in.Images) > 0 || len(in.rawFiles) > 0 || len(in.rawImages) > 0 || len(in.MediaRefs) > 0
}

// extThreadPrefix starts the thread of every extension conversation:
// ext:<extension id>:<chat id>, and ext:<extension id>:<chat id>#<topic>
// for a group topic that is a conversation of its own.
const (
	extThreadPrefix = "ext:"
	extTopicSep     = "#"
)

func convID(ext, chat string) string { return ext + ":" + chat }

// channelOf splits a thread ext:<ext>:<chat> into the conversation id.
func channelOf(thread string) (ext, conv string, ok bool) {
	rest, found := strings.CutPrefix(thread, extThreadPrefix)
	if !found {
		return "", "", false
	}
	rest, _, _ = strings.Cut(rest, extTopicSep)
	ext, _, ok = strings.Cut(rest, ":")
	return ext, rest, ok && ext != ""
}

// topicOf is the group topic of a thread, "" for the chat as a whole.
func topicOf(thread string) string {
	if _, _, ok := channelOf(thread); !ok {
		return ""
	}
	_, topic, _ := strings.Cut(thread, extTopicSep)
	return topic
}

const wechatConversationNameKey = "conversation_name"

func (m *ExtManifest) wechatConversationName(cfg map[string]any) string {
	if name, _ := cfg[wechatConversationNameKey].(string); strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	prop, _ := m.Configuration.propertyOK(wechatConversationNameKey)
	name, _ := prop.Default.(string)
	return name
}

// Conversation names use the current setting even for messages received
// before it was added.
func (h *extHost) displayConversation(c InboxConv) InboxConv {
	if c.Ext == larkBotID && c.Kind == "dm" {
		if bot := botStatusForChat(h.larkBotStatus(), c.Chat); bot != nil && bot.Name != "" {
			c.Name = bot.Name
		}
	}
	if c.Ext == "wechat" {
		h.mu.Lock()
		defer h.mu.Unlock()
		if m := h.cat[c.Ext]; m != nil && m.Runtime.Builtin == "wechat" {
			c.Name = m.wechatConversationName(h.sets[c.Ext].Config)
		}
	}
	return c
}

func parseAt(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func (h *extHost) archived(r *extRun, b extproto.ArchiveBatch, baseline bool) error {
	if h.isStopped() {
		return extproto.Errorf(extproto.ErrHubUnavailable, "extension host stopped; retry later")
	}
	msgs := append([]extproto.ArchiveMessage(nil), b.Messages...)
	sort.SliceStable(msgs, func(i, j int) bool { return parseAt(msgs[i].At).Before(parseAt(msgs[j].At)) })
	for _, m := range msgs {
		if err := h.incoming(r.man, incomingMsg{
			Chat: b.Chat.ID, ChatName: b.Chat.Name, ChatKind: b.Chat.Kind, Muted: b.Chat.Muted,
			ID: m.ID, Sender: m.SenderID, SenderName: m.SenderName, Mine: m.Mine, Owner: m.Mine,
			Text: m.Text, At: parseAt(m.At), Live: !baseline,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (h *extHost) received(ctx context.Context, r *extRun, m extproto.Message) error {
	if h.isStopped() {
		return extproto.Errorf(extproto.ErrHubUnavailable, "extension host stopped; retry later")
	}
	if m.ID == "" || m.ChatID == "" {
		return extproto.Errorf(extproto.ErrInvalidParams, "a message needs id and chat_id")
	}
	if r.man.ID == larkxID && m.ChatKind == "doc" {
		return h.receiveLarkDocNotice(m)
	}
	at := parseAt(m.At)
	sentAt := at
	var bindingEpoch uint64
	if r.man.ID == larkBotID {
		if at.IsZero() {
			return extproto.Errorf(extproto.ErrInvalidParams, "a bot message needs its original timestamp")
		}
		binding, err := r.larkBotBinding(ctx, m.ChatID)
		if extproto.IsCode(err, extproto.ErrCannotSend) {
			return nil
		}
		if err != nil {
			return err
		}
		id, chat, ok := strings.Cut(m.ChatID, "/")
		if !ok || chat == "" || id != binding.ID {
			return nil
		}
		owner := m.Sender == binding.Owner
		m.Owner = &owner
		bindingEpoch = r.set.BindingEpoch
		m.Images, m.Files = nil, nil
	} else if at.IsZero() {
		at = time.Now()
	}
	var mediaRefs []extproto.MediaRef
	if r.man.ID == larkxID && len(m.MediaRefs) > 0 {
		mediaRefs = make([]extproto.MediaRef, 0, len(m.MediaRefs))
		for _, ref := range m.MediaRefs {
			if ref.MessageID == "" || ref.Key == "" || (ref.Kind != "image" && ref.Kind != "file") {
				continue
			}
			if ref.ChatID == "" {
				ref.ChatID = m.ChatID
			}
			mediaRefs = append(mediaRefs, ref)
		}
	}
	in := incomingMsg{Chat: m.ChatID, ChatName: m.Chat, ChatKind: m.ChatKind, Muted: m.Muted, Folded: m.Folded, TopicGroup: m.TopicGroup, Tags: m.ChatTags, ChatLink: sanitizeChatLink(m.ChatLink), AtMe: m.AtMe, Avatar: m.ChatAvatar, SenderAvatar: m.SenderAvatar, ID: m.ID, Sender: m.Sender,
		SenderName: m.SenderName, Owner: m.Owner != nil && *m.Owner, Mention: m.Mention, Mentions: m.Mentions, Topic: m.Thread, RootID: m.RootID, LarkMessage: m.LarkMessage, Text: m.Text, Quote: m.Quote, Context: m.Context, ContextHasMore: m.ContextHasMore, ContextUnavailable: m.ContextUnavailable, At: at, Live: true, Updated: m.Updated,
		BindingEpoch: bindingEpoch, Addressed: m.Addressed, OtherMention: m.OtherMention, HumanSender: m.HumanSender, NotPerson: m.NotPerson, SentAt: sentAt,
		Unsupported: m.Unsupported, Preview: m.Preview, View: m.View, MediaRefs: mediaRefs, rawImages: m.Images, rawFiles: m.Files}
	if r.man.ID == larkBotID && h.acceptLarkBotPersonalChallenge(in) {
		return nil
	}
	if err := h.incoming(r.man, in); err != nil {
		var protoErr *extproto.Error
		if errors.As(err, &protoErr) {
			return protoErr
		}
		log.Printf("ext %s: receive: %v", r.man.ID, err)
		return extproto.Errorf(extproto.ErrHubUnavailable, "could not store incoming message; retry later")
	}
	return nil
}

func (h *extHost) receivedReaction(_ context.Context, r *extRun, react extproto.ReactionEvent) error {
	if h.isStopped() {
		return extproto.Errorf(extproto.ErrHubUnavailable, "extension host stopped; retry later")
	}
	if react.ChatID == "" || react.MessageID == "" || react.Key == "" || react.Count <= 0 {
		return extproto.Errorf(extproto.ErrInvalidParams, "a reaction event needs chat_id, message_id, key, and positive count")
	}
	if h.sp == nil {
		return nil
	}
	at := parseAt(react.At)
	if at.IsZero() {
		at = time.Now()
	}
	id := convID(r.man.ID, react.ChatID)
	c, ok := h.store.conv(id)
	if !ok {
		handler := r.man.Defaults.Handler
		if handler != handlerAgent {
			handler = handlerCollie
		}
		seed := InboxConv{
			ID:      id,
			Ext:     r.man.ID,
			Chat:    react.ChatID,
			Name:    react.Chat,
			Named:   strings.TrimSpace(react.Chat) != "",
			Kind:    react.ChatKind,
			Handler: handler,
			Tags:    slices.Clone(react.ChatTags),
		}
		if react.Muted != nil {
			seed.Muted = *react.Muted
		}
		if react.Folded != nil {
			seed.Folded = *react.Folded
		}
		if react.TopicGroup != nil {
			seed.TopicGroup = *react.TopicGroup
		}
		var err error
		c, err = h.store.ensureConv(seed)
		if err != nil {
			var protoErr *extproto.Error
			if errors.As(err, &protoErr) {
				return protoErr
			}
			log.Printf("ext %s: receive reaction: %v", r.man.ID, err)
			return extproto.Errorf(extproto.ErrHubUnavailable, "could not store reaction conversation; retry later")
		}
	}
	evConv := c
	if react.Chat != "" {
		evConv.Name = react.Chat
	}
	if react.ChatKind != "" {
		evConv.Kind = react.ChatKind
	}
	if react.Muted != nil {
		evConv.Muted = *react.Muted
	}
	if react.Folded != nil {
		evConv.Folded = *react.Folded
	}
	if react.TopicGroup != nil {
		evConv.TopicGroup = *react.TopicGroup
	}
	if len(react.ChatTags) > 0 {
		evConv.Tags = slices.Clone(react.ChatTags)
	}
	in := incomingMsg{
		Chat:       react.ChatID,
		ChatName:   evConv.Name,
		ChatKind:   evConv.Kind,
		Muted:      &evConv.Muted,
		Folded:     &evConv.Folded,
		TopicGroup: &evConv.TopicGroup,
		Tags:       evConv.Tags,
		ID:         react.MessageID,
		Sender:     react.Sender,
		SenderName: react.SenderName,
		Owner:      react.MessageOwner,
		Topic:      react.Thread,
		RootID:     react.RootID,
		Text:       react.Preview,
		Preview:    react.Preview,
		At:         at,
		Live:       true,
	}
	var larkReq *larkRequest
	if r.man.ID == larkxID {
		larkReq = newLarkRequest(evConv, in)
	}
	ev := buildIngressEvent(evConv, in, react.Thread, false, false, false, larkReq)
	h.sp.dispatchReactionEvent(ev, react)
	return nil
}

// fromYou: sent by the signed-in account or the person the bot is bound to.
func (in incomingMsg) fromYou() bool { return in.Mine || in.Owner }

// incoming files one message: the conversation's line in the inbox always;
// the message itself and maybe a trigger when the conversation is open.
func (h *extHost) incoming(m *ExtManifest, in incomingMsg) error {
	_, t, err := h.fileIncoming(m, in)
	if err != nil {
		return err
	}
	// The "working" hint is owned solely by the durable PendingWorking flusher:
	// ordinary queued triggers flush now, held triggers wait for their release.
	// Never read t.Status here directly — an async verdict flips it concurrently.
	if t != nil {
		h.flushPendingWorking()
		h.startOwnerConfirms(t)
	}
	return nil
}

// requestsIgnored: 来源策略 drops your requests from this extension, as the
// trigger it would make would be (prepareTriggerLocked).
func (h *extHost) requestsIgnored(ext string) bool {
	h.sp.mu.Lock()
	defer h.sp.mu.Unlock()
	pol := h.sp.st.policyFor("ext:" + ext)
	return pol.Action == "ignore" || len(pol.Allow) > 0 && !slices.Contains(pol.Allow, "you")
}

func inboxConversation(m *ExtManifest, in incomingMsg, previous *InboxConv) InboxConv {
	c := InboxConv{ID: convID(m.ID, in.Chat), Ext: m.ID, Chat: in.Chat, Handler: m.Defaults.Handler}
	if previous != nil {
		c = *previous
	} else {
		if c.Handler != handlerAgent {
			c.Handler = handlerCollie
		}
		if in.Owner && ((m.ID == larkBotID && in.ChatKind == "dm") || (m.ID != larkBotID && m.Defaults.Conversations == convsOwner)) {
			c.On, c.Owner = true, true
		}
	}
	// A message that comes without the chat's name leaves the old one to be
	// shown, but nobody can tell any more whether it still is the name.
	if c.Named = strings.TrimSpace(in.ChatName) != ""; c.Named {
		c.Name = in.ChatName
	}
	if c.Name == "" {
		c.Name = in.SenderName
	}
	if in.ChatKind != "" && (m.ID != larkBotID || c.Kind == "") {
		c.Kind = in.ChatKind
	}
	if in.Muted != nil {
		c.Muted = *in.Muted
	}
	if in.Folded != nil {
		c.Folded = *in.Folded
	}
	if in.TopicGroup != nil {
		c.TopicGroup = *in.TopicGroup
	}
	if in.Tags != nil {
		c.Tags = in.Tags
	}
	if c.Kind == chatGroup {
		if link := sanitizeChatLink(in.ChatLink); link != "" {
			c.ChatLink = link
		}
	}
	if in.Avatar != "" {
		c.Avatar = in.Avatar
	}
	if !in.At.Before(c.LastAt) {
		c.LastAt = in.At
		if m.ID == larkxID {
			c.lastLarkMessageID = in.ID
			c.LatestTopic = latestTopicTarget(in.ID, in.LarkMessage)
		}
		preview := in.Preview
		if preview == "" {
			preview = in.Text
		}
		if strings.TrimSpace(preview) == "" && in.hasAttachments() {
			preview = "[附件]"
		}
		if line := inboxPreview(preview, in.SenderName, in.fromYou()); line != "" {
			c.Preview = line
		}
	}
	if !in.Updated && !in.fromYou() && in.Live && time.Since(in.At) < extFresh {
		c.Unread++    // history caught up on isn't news
		c.AppUnread++ // until the app says how many it counts
		c.AtMe = c.AtMe || in.AtMe
		c.noteIncomingUnread(in)
	}
	return c
}

// aiSender names Duomu's answers, sent from your account, in previews.
const (
	aiSender        = "AI 代答"
	inboxSelfSender = "你"
)

func inboxPreview(text, sender string, mine bool) string {
	text = oneLine(text)
	if text == "" {
		return ""
	}
	if mine {
		sender = inboxSelfSender
	}
	if sender != "" {
		text = sender + ": " + text
	}
	return clip(text, inboxPreviewMost)
}

func (in incomingMsg) triggerRequest(m *ExtManifest, conv InboxConv, request string, triggered, otherWake bool) (string, bool) {
	if !in.Live || time.Since(in.At) > extFresh || (!in.fromYou() && !conv.Anyone && !otherWake) {
		return "", false
	}
	switch {
	case triggered && request == "":
		request = "（只发了触发词：看上文和引用，判断要做什么。）"
	case !triggered && m.Defaults.Conversations == convsOwner:
		request = in.Text // the bot's own chat needs no trigger word
	case !triggered:
		return "", false
	}
	return request, request != "" || in.hasAttachments() || len(in.Unsupported) > 0
}

const (
	outboxEchoTextWindow = 5 * time.Minute
	outboxEchoClockSkew  = 15 * time.Second
)

// ours: a message Duomu itself sent there, by its confirmed message id, by
// matching text of an outbox item that has actually been attempted and is still
// plausibly producing an echo (never a failed, expired, or unattempted pending
// send, nor a send already confirmed with a different message id), or by the
// footer's fixed start as its last line.
func (h *extHost) ours(conv, id, text, footer string) (bool, error) {
	return h.oursAt(conv, id, text, footer, time.Time{})
}

func (h *extHost) oursAt(conv, id, text, footer string, msgAt time.Time) (bool, error) {
	norm := normalizeActionEchoText(text)
	refNow := time.Now()
	since := refNow.Add(-24 * time.Hour)
	if !msgAt.IsZero() && msgAt.Add(-24*time.Hour).Before(since) {
		since = msgAt.Add(-24 * time.Hour)
	}
	outs, err := h.store.recentOuts(conv, since)
	if err != nil {
		return false, err
	}
	checkAt := msgAt
	if checkAt.IsZero() {
		checkAt = refNow
	}
	// Pass 1: exact confirmed receipt message_id match always wins.
	if id != "" {
		for _, o := range outs {
			if o.MessageID != "" && o.MessageID == id {
				return true, nil
			}
		}
	}
	// Pass 2: when message_id is unavailable on either side, allow whole-message
	// verbatim match (body + footer) within the delivery time window. Never match
	// by last-line footer alone, and if both IDs exist and differ, skip the row
	// and never fall back to text matching for that identical content.
	sawDifferentIDForSameText := false
	for _, o := range outs {
		if o.State == extproto.DeliveryFailed || o.State == extproto.DeliveryExpired {
			continue
		}
		if id != "" && o.MessageID != "" && o.MessageID != id {
			if outboxMatchesNorm(o, norm) {
				sawDifferentIDForSameText = true
			}
			continue
		}
		if !outboxMatchesNorm(o, norm) {
			continue
		}
		// Pending rows require an active connector send, including the interval
		// before its receipt is persisted. Older settled rows lack AttemptAt.
		refStart := o.AttemptAt
		if o.State == outPending {
			started, inFlight := h.sendAttempts.Load(o.Ref)
			if !inFlight {
				continue
			}
			refStart = started.(time.Time)
		} else if refStart.IsZero() {
			refStart = o.At
			if !o.DoneAt.IsZero() && (refStart.IsZero() || o.DoneAt.Before(refStart)) {
				refStart = o.DoneAt
			}
		}
		refEnd := refStart
		if o.DoneAt.After(refEnd) {
			refEnd = o.DoneAt
		}
		if !refStart.IsZero() {
			if checkAt.Before(refStart.Add(-outboxEchoClockSkew)) || checkAt.After(refEnd.Add(outboxEchoTextWindow)) {
				continue
			}
		}
		return true, nil
	}
	if sawDifferentIDForSameText {
		return false, nil
	}
	return endsInAIFooter(text, footer), nil
}

func lastPlainFooterLine(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	lines := strings.Split(trimmed, "\n")
	end := len(lines) - 1
	for end >= 0 && strings.TrimSpace(lines[end]) == "" {
		end--
	}
	if end < 0 {
		return ""
	}
	// Do not touch lines inside an unclosed fenced code block or markdown quote.
	rawLast := lines[end]
	if strings.HasPrefix(strings.TrimLeft(rawLast, " \t"), ">") {
		return ""
	}
	fence := ""
	for i := 0; i < end; i++ {
		s := strings.TrimLeft(lines[i], " \t")
		if fence == "" {
			if strings.HasPrefix(s, "```") {
				fence = "```"
			} else if strings.HasPrefix(s, "~~~") {
				fence = "~~~"
			}
		} else if strings.HasPrefix(s, fence) {
			fence = ""
		}
	}
	if fence != "" {
		return ""
	}
	return strings.TrimSpace(rawLast)
}

// endsInAIFooter reports whether text ends with one of Duomu's built-in fixed
// AI footers (never guessing from custom templates or matching quotes/code).
func endsInAIFooter(text, _ string) bool {
	last := lastPlainFooterLine(text)
	if last == "" {
		return false
	}
	return isBuiltinAIFooterLine(last)
}

func (h *extHost) trigger() string {
	return triggerWord(h.triggerSettings().ExtTrigger)
}

func triggerWord(s string) string {
	if s = strings.TrimSpace(s); s == "" || strings.ContainsFunc(s, unicode.IsSpace) || len([]rune(s)) > triggerMostLen {
		return defaultTrigger
	}
	return s
}

// workingReaction is the Feishu reaction key sent to larkx. An absent or
// invalid stored value keeps the original 「在做了」 behavior.
func (s Settings) workingReaction() string {
	if r := strings.TrimSpace(s.ExtWorkingReaction); validWorkingReaction(r) {
		return r
	}
	return defaultWorkingReaction
}

func validWorkingReaction(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' {
			continue
		}
		return false
	}
	return true
}

func (h *extHost) footer() string {
	h.sp.mu.Lock()
	defer h.sp.mu.Unlock()
	return h.footerLocked()
}

func (h *extHost) footerLocked() string {
	if t := strings.TrimSpace(h.sp.st.Settings.ExtFooter); t != "" {
		return t
	}
	return defaultFooter
}

// afterTrigger is the request when text starts with the trigger word (case
// aside) and then a space, a colon or nothing: "/ai x" and "/AI：x", not "/aide".
func afterTrigger(text, word string) (string, bool) {
	s := strings.TrimLeftFunc(text, unicode.IsSpace)
	if len(s) < len(word) || !strings.EqualFold(s[:len(word)], word) {
		return "", false
	}
	rest := s[len(word):]
	if rest != "" {
		r := []rune(rest)[0]
		if !isTriggerSeparator(r) {
			return "", false
		}
	}
	return strings.TrimSpace(strings.TrimLeft(strings.TrimLeftFunc(rest, unicode.IsSpace), ":：")), true
}

func extLabel(m *ExtManifest) string {
	if m.Label != "" {
		return m.Label
	}
	return m.Name
}

// markWorking tells the extension a request was taken, for the chat app
// to show it (only extensions with the working capability).
func (h *extHost) markWorking(conv InboxConv, msg string) {
	r := h.run(conv.Ext)
	if r == nil || !r.man.has(capWorking) || !r.running() {
		return
	}
	args := extproto.Working{Contribution: r.man.Contributes.Connector.ID, Chat: conv.Chat, MessageID: msg}
	if err := r.call(context.Background(), extproto.MChannelWorking, args, nil); err != nil {
		log.Printf("ext %s: working on %s: %v", conv.Ext, msg, err)
	}
}

// flushPendingWorking is the single exit for the extension "working" hint. It
// drains every trigger that still owes one, keyed on request acceptance rather
// than router state: queued, delivered and failed triggers each fire
// markWorking once, while an ignored/revoked trigger only clears its durable
// debt without sending. The PendingWorking flag is cleared and persisted only
// after that decision, so the hint fires exactly once; a connector that is
// absent or stopped leaves the flag set for the connector-ready transition (or
// a later flush) to retry, including wakes recovered after a hub restart.
// Held wakes stay parked until their release or revoke settles them. It never
// nests sp.mu with the store/extension locks.
func (h *extHost) flushPendingWorking() {
	sp := h.sp
	if sp == nil {
		return
	}
	type candidate struct {
		id, ext, convID, ref string
		send                 bool
	}
	sp.mu.Lock()
	cands := make([]candidate, 0)
	for _, t := range sp.st.Triggers {
		if !t.PendingWorking || t.Ref == "" {
			continue
		}
		ext, convID, ok := channelOf(t.Thread)
		if !ok {
			continue
		}
		switch {
		case triggerAcceptsWorkingHint(t.Status):
			cands = append(cands, candidate{t.ID, ext, convID, t.Ref, true})
		case t.Status == "ignored":
			// Ignored/revoked requests never show a hint: just drop the durable debt.
			cands = append(cands, candidate{t.ID, ext, convID, t.Ref, false})
		}
		// Any other status (held) stays parked for release or revoke to settle.
	}
	sp.mu.Unlock()

	for _, c := range cands {
		var conv InboxConv
		if c.send {
			var ok bool
			conv, ok = h.store.conv(c.convID)
			if !ok {
				continue
			}
			// Readiness gate without holding sp.mu: when the connector is not running
			// the owed hint stays durable and is retried once it becomes ready.
			r := h.run(c.ext)
			if r == nil || !r.man.has(capWorking) || !r.running() {
				continue
			}
		}
		sp.mu.Lock()
		cur := sp.triggerInMemoryLocked(c.id)
		if cur == nil || !cur.PendingWorking {
			sp.mu.Unlock()
			continue
		}
		// Re-classify under the lock: a status change since the snapshot must
		// neither send a hint for a now-ignored request nor clear a debt that
		// became sendable; such a candidate is retried on the next flush.
		if c.send {
			if !triggerAcceptsWorkingHint(cur.Status) {
				sp.mu.Unlock()
				continue
			}
		} else if cur.Status != "ignored" {
			sp.mu.Unlock()
			continue
		}
		cur.PendingWorking = false
		if err := sp.persistTriggerOnlyLocked(cur); err != nil {
			// Keep the hint owed: a later flush or the connector-ready retry sends it.
			cur.PendingWorking = true
			sp.mu.Unlock()
			log.Printf("ext %s: persist working flag for %s: %v", c.ext, c.ref, err)
			continue
		}
		sp.mu.Unlock()
		if c.send {
			h.markWorking(conv, c.ref)
		}
	}
}

// saveBlob writes an attachment into the hub's uploads, where the agent reads it.
func saveBlob(b extproto.Blob) (string, error) {
	data, err := base64.StdEncoding.DecodeString(b.Data)
	if err != nil {
		return "", err
	}
	name := b.Name
	if name == "" {
		ext := imageExt[b.Mime]
		if ext == "" {
			ext = imageExt[http.DetectContentType(data)]
		}
		if ext != "" {
			name = "image" + ext
		} else {
			name = "file"
		}
	}
	f, err := newUpload(name)
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return f.Name(), err
}

// housekeep: drop expired records; stop conversation agents idle for long (the
// next request resumes them).
func (h *extHost) housekeep() {
	h.store.trimOutbox(time.Now())
	h.store.trimRecallTombstones(time.Now())
	h.store.trimProgressRecalls(time.Now().Add(-outboxGiveUp))
	h.store.trimProgressReceipts(time.Now().Add(-24 * time.Hour))
	h.trimStaged(time.Now())
	for _, expired := range h.store.expireStale(time.Now().Add(-outboxGiveUp)) {
		h.handleLarkProgressOutboxTerminal(expired)
	}
	h.store.expireWatchDeferred(time.Now().Add(-watchDeferredGiveUp))
	for _, c := range h.store.list("") {
		asks := []ConvAsk{c.askOf("")}
		for _, a := range c.Topics {
			asks = append(asks, *a)
		}
		for _, a := range asks {
			for _, name := range []string{a.Worker, a.OwnerWorker} {
				h.stopIdleConvWorker(name, a.AskAt)
			}
		}
	}
}

func (h *extHost) stopIdleConvWorker(name string, askedAt time.Time) {
	h.sp.mu.Lock()
	w := h.sp.st.Workers[name]
	idle := w != nil && !w.Ended && (w.Status == "idle" || w.Status == "done") && time.Since(askedAt) > convWorkerIdle
	h.sp.mu.Unlock()
	if !idle {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := h.s.stopWorkerWithReason(ctx, name, false, time.Time{}, workerStopReasonIdle); err != nil {
		log.Printf("ext: stop idle %s: %v", name, err)
	}
}

const convWorkerIdle = 12 * time.Hour
