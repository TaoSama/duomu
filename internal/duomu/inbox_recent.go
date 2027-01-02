package duomu

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	capInboxRecent     = "inbox_recent"
	capInboxPrefetch   = "inbox_prefetch" // offered by the running program, not its manifest
	inboxRecentWait    = 8 * time.Second
	inboxOpenWait      = 12 * time.Second // the page waits a little longer: INBOX_CONV_TRY_MS
	inboxActionWait    = 15 * time.Second
	inboxMediaMost     = 20 << 20
	inboxHistoryCursor = "history_cursor"
)

type inboxRecentResult struct {
	msgs          []InboxMsg
	localized     bool
	chatName      string
	unavailable   bool
	connecting    bool
	cursorInvalid bool
	rateLimited   bool
	lark          *extproto.LarkInbox
	history       *extproto.InboxHistory
	connector     time.Duration
	extension     time.Duration
}

func (r *extRun) historyConnecting(err error, now time.Time) bool {
	if err != nil && extproto.IsCode(err, extproto.ErrNotReady) {
		return true
	}
	r.mu.Lock()
	proc, dialErr := r.proc, r.dialErr
	var status *extproto.Status
	if !r.statusAt.Before(r.channelAttachedAt) && r.status.State != "" {
		st := r.status
		status = &st
	}
	r.mu.Unlock()
	if proc.State == extStopped || channelHealth(true, &proc, status, dialErr, now) != channelPending {
		return false
	}
	if err == nil {
		return true
	}
	return extproto.IsCode(err, extproto.ErrHubUnavailable) ||
		extproto.IsCode(err, extproto.ErrClosed) ||
		extproto.IsCode(err, extproto.ErrNotRunning) ||
		extproto.IsCode(err, extproto.ErrNotSignedIn)
}

// prefetches reports whether the program now running can read a chat without
// writing it to its computer. After an upgrade an older one may still be running.
func (r *extRun) prefetches() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.proc.State == extRunning && slices.Contains(r.proc.Capabilities, capInboxPrefetch)
}

func (s *Server) inboxRecent(ctx context.Context, c *InboxConv, stored []InboxMsg, outs map[string]*OutboxItem) inboxRecentResult {
	return s.inboxRecentWindow(ctx, c, stored, outs, "", "", false)
}

// prefetch reads for a page that has not opened the conversation: the answer
// is the same, but the list and the read state stay as they were.
func (s *Server) inboxRecentWindow(ctx context.Context, c *InboxConv, stored []InboxMsg, outs map[string]*OutboxItem, before, lang string, prefetch bool) (result inboxRecentResult) {
	extHost := s.currentExt()
	result = inboxRecentResult{msgs: stored}
	if m := extHost.manifest(c.Ext); m == nil || !m.has(capInboxRecent) || c.Kind == "doc" {
		return result
	}
	run := extHost.run(c.Ext)
	if run == nil || !run.running() {
		result.unavailable = true
		if run != nil {
			result.connecting = run.historyConnecting(nil, time.Now())
		}
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, inboxOpenWait)
	defer cancel()
	var recent extproto.InboxRecentResult
	started := time.Now()
	var readErr error
	line, ahead := extHost.preloadLine(c.Ext), 0
	if !prefetch {
		ahead = line.ahead(c.ID)
	}
	defer func() {
		outcome := inboxReadOutcome(ctx, readErr)
		logInboxRead(c.Ext, before != "", time.Since(started), result, outcome)
		if before == "" {
			line.read(result, outcome, ahead)
		}
	}()
	// The extension writes nothing down for any chat read ahead: this one may be
	// switched off while the request is under way.
	req := extproto.InboxRecentRequest{ChatID: c.Chat, Before: before, Prefetch: prefetch}
	if c.Ext == larkxID {
		req.Lang = lang
	}
	if c.Ext == larkBotID {
		req.Known = inboxRecentKnown(stored, outs)
	}
	err := run.call(ctx, extproto.MInboxRecent, req, &recent)
	readErr = err
	result.connector = time.Since(started)
	if err != nil {
		var connectorErr *extproto.Error
		if before != "" && errors.As(err, &connectorErr) && connectorErr.Code == inboxHistoryCursor {
			result.cursorInvalid = true
			return result
		}
		if prefetch { // its text can quote the chat
			log.Printf("ext %s: inbox history read ahead failed", c.Ext)
		} else {
			log.Printf("ext %s: inbox history: %v", c.Ext, err)
		}
		result.unavailable = true
		result.connecting = run.historyConnecting(err, time.Now())
		return result
	}
	result.rateLimited = recent.RateLimited
	unopened := prefetch && !c.On // nothing of it is written down here either
	if prefetch && c.On {
		now, ok := extHost.store.conv(c.ID)
		unopened = !ok || !now.On
	}
	if recent.ProcessingMS > 0 && recent.ProcessingMS <= result.connector.Seconds()*1000 {
		result.extension = time.Duration(recent.ProcessingMS * float64(time.Millisecond))
	}
	if c.Ext == larkBotID {
		s.applyRecentChat(c, recent.Chat)
		s.backfillInboxIdentities(*c, stored, outs, recent.Messages)
	}
	canonical := recent.Messages
	if req.Lang != "" {
		if !unopened {
			s.syncRecentMessageViews(c, recent.Messages, false)
		}
		canonical = nil
		if before == "" && !prefetch {
			current := *c
			s.repairInboxPreview(&current, recent.Messages, true)
		}
		// The page shows what was just read. What is stored follows the
		// connector's source locale, and the page does not wait for that.
		if !prefetch && s.needsSourceInboxRecent(*c, stored, outs, recent.Messages, before != "") {
			s.syncSourceInboxRecent(ctx, run, line, *c, stored, outs, req, recent.Messages)
		}
	}
	if c.Ext != larkBotID && !unopened {
		s.syncRecentMessageViews(c, canonical, true)
	}
	if before != "" {
		// A legacy connector can ignore the cursor and return the newest page.
		if recent.History != nil && recent.History.Next != before {
			result.history = recent.History
			result.msgs = mergeInboxRecent(*c, nil, recent.Messages, nil, extHost.footer())
		}
		return result
	}
	if c.Ext == larkBotID {
		result.history = recent.History
		result.msgs = mergeInboxIdentityPatches(*c, stored, outs, recent.Messages)
		return result
	}
	result.history = recent.History
	if c.Ext == larkxID && recent.Lark != nil && run.man.has(capLarkInbox) {
		s.inboxEmojiURLs(*c, recent.Lark)
		result.lark = recent.Lark
	}
	result.msgs = mergeInboxRecent(*c, stored, recent.Messages, outs, extHost.footer())
	if req.Lang != "" {
		result.localized = true
		if recent.Chat != nil {
			result.chatName = recent.Chat.Name
		}
	} else if !prefetch {
		s.syncRecentInboxList(c, canonical, result.msgs)
	}
	return result
}

const inboxRecallText = "撤回了一条消息"

func (s *Server) syncRecentMessageViews(c *InboxConv, messages []extproto.Message, canonical bool) {
	extHost := s.currentExt()
	var recalledIDs []string
	for _, m := range messages {
		if m.ID == "" || m.ChatID != c.Chat {
			continue
		}
		if m.View != nil && m.View.Kind == "recalled" {
			recalledIDs = append(recalledIDs, m.ID)
		} else if canonical && m.Updated && (m.View != nil || m.Text != "") {
			extHost.store.updateMsgView(c.ID, m.ID, m.Text, m.View)
		}
	}
	if len(recalledIDs) > 0 {
		// Persist only the tombstone + redacted placeholder. The connector owns
		// the original and formats the recalled message for the browser's locale.
		if err := extHost.store.recordObservedRecalls(context.Background(), c.ID, recalledIDs, time.Now()); err != nil {
			log.Printf("ext: record observed recalls %s: %v", c.ID, err)
		}
	}
}

// syncSourceInboxRecent reads the window again in the source locale, for the
// stored messages and the list line only, after the page has its answer. One at
// a time for a conversation: what a skipped one would change, the next opening
// finds still different.
func (s *Server) syncSourceInboxRecent(ctx context.Context, run *extRun, line *preloadLine, c InboxConv, stored []InboxMsg, outs map[string]*OutboxItem, req extproto.InboxRecentRequest, shown []extproto.Message) {
	extHost := s.currentExt()
	if _, busy := extHost.sourceReads.LoadOrStore(c.ID, true); busy {
		return
	}
	stored = slices.Clone(stored) // the page's answer is merged into the other
	req.Lang = ""
	go func() {
		defer extHost.sourceReads.Delete(c.ID)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inboxOpenWait)
		defer cancel()
		var source extproto.InboxRecentResult
		if err := run.call(ctx, extproto.MInboxRecent, req, &source); err != nil {
			log.Printf("ext %s: sync source inbox history: %v", c.Ext, err)
			line.read(inboxRecentResult{}, inboxReadOutcome(ctx, err), 0)
			return
		}
		if source.RateLimited {
			line.read(inboxRecentResult{rateLimited: true}, "ok", 0)
		}
		retainRecentRecalls(c.Chat, source.Messages, shown)
		s.syncRecentMessageViews(&c, source.Messages, true)
		if req.Before == "" && len(source.Messages) > 0 {
			merged := mergeInboxRecent(c, stored, source.Messages, outs, extHost.footer())
			s.syncRecentInboxList(&c, source.Messages, merged)
		}
	}()
}

// needsSourceInboxRecent reports whether the source locale could still change
// what is stored: an edited message whose stored copy differs from the one just
// read, or a list line that is behind. Text that depends on the browser's
// language differs too, so it is read again.
func (s *Server) needsSourceInboxRecent(c InboxConv, stored []InboxMsg, outs map[string]*OutboxItem, messages []extproto.Message, older bool) bool {
	// The list keeps the time of a message Duomu sent as it was sent; the chat
	// app's is a little later, and is no newer message.
	sentAt := map[string]time.Time{}
	for _, m := range stored {
		if o := outs[m.Ref]; o != nil && o.MessageID != "" {
			sentAt[o.MessageID] = m.At
		}
	}
	for _, m := range messages {
		if m.ID == "" || m.ChatID != c.Chat {
			continue
		}
		if m.Updated && (m.View == nil || m.View.Kind != "recalled") && s.currentExt().store.msgViewDiffers(c.ID, m.ID, m.Text, m.View) {
			return true
		}
		if older {
			continue
		}
		at := parseAt(m.At)
		listAt := at
		if sent, ok := sentAt[m.ID]; ok {
			listAt = sent
		}
		mine := m.Owner != nil && *m.Owner
		listed := m.Preview != "" && c.Preview == inboxPreview(m.Preview, m.SenderName, mine)
		if listAt.After(c.LastAt) ||
			at.Equal(c.LastAt) && !listed && (m.PreviewFallback != "" || legacyInboxPreview.MatchString(c.Preview)) ||
			listAt.Equal(c.LastAt) && c.LatestTopic == nil && latestTopicTarget(m.ID, m.LarkMessage) != nil {
			return true
		}
	}
	return false
}

func retainRecentRecalls(chat string, source, localized []extproto.Message) {
	// The source-locale window may be cached independently. A recall
	// observed in the browser's window takes precedence over an old copy.
	var recalled map[string]bool
	for _, m := range localized {
		if m.ID != "" && m.ChatID == chat && m.View != nil && m.View.Kind == "recalled" {
			ensureMap(&recalled)
			recalled[m.ID] = true
		}
	}
	for i := range source {
		if m := &source[i]; m.ChatID == chat && recalled[m.ID] {
			m.Text, m.Preview, m.View = inboxRecallText, inboxRecallText, &extproto.MessageView{Kind: "recalled"}
		}
	}
}

func (s *Server) syncRecentInboxList(c *InboxConv, messages []extproto.Message, merged []InboxMsg) {
	extHost := s.currentExt()
	s.repairInboxPreview(c, messages, false)
	if len(merged) == 0 {
		return
	}
	last := merged[len(merged)-1]
	if c.Ext == larkxID && last.View != nil && last.View.Kind == "recalled" {
		last.Text = inboxRecallText
	}

	// The chat app may have a message newer than the list shows (one that
	// came while nothing passed it on): the list follows it.
	if at, preview := latestLine([]InboxMsg{last}); !at.IsZero() && !at.Before(c.LastAt) {
		var topic *inboxTopicTarget
		if c.Ext == larkxID {
			topic = latestTopicTarget(cmp.Or(last.SourceID, last.ID), last.LarkMessage)
		}
		// At the same timestamp, only repair topic metadata for the preview
		// already on the list. Native message timestamps have second precision.
		if at.After(c.LastAt) || c.LatestTopic == nil && topic != nil && preview == c.Preview {
			extHost.store.noteLatestTopic(c.ID, at, preview, topic)
			if cur, ok := extHost.store.conv(c.ID); ok {
				c.LastAt, c.Preview, c.LatestTopic = cur.LastAt, cur.Preview, cur.LatestTopic
			}
		}
	}
}

func (s *Server) inboxEmojiURLs(c InboxConv, lark *extproto.LarkInbox) {
	ext := c.Ext
	if ext == "" {
		ext, _, _ = strings.Cut(c.ID, ":")
	}
	for i := range lark.Emoji {
		e := &lark.Emoji[i]
		switch {
		case c.Kind == "doc":
			e.URL = s.docAvatarPath(c.ID, e.URL)
		case ext != "" && strings.HasPrefix(e.URL, "https://"):
			e.URL = s.emojiAssetPath(ext, e.URL)
		case strings.HasPrefix(e.URL, "https://"):
			e.URL = s.senderAvatarPath(c.ID, e.URL)
		default:
			e.URL = ""
		}
	}
}

// latestLine is the newest message as the list shows it: who sent it (AI
// 代答 for Duomu's answers from your account) and its first words.
func latestLine(msgs []InboxMsg) (time.Time, string) {
	if len(msgs) == 0 {
		return time.Time{}, ""
	}
	last := msgs[len(msgs)-1]
	if !last.Human && (last.Ref != "" || last.Bot) {
		text := strings.TrimSpace(last.Text)
		if i := strings.LastIndex(text, "\n\n"); i > 0 {
			text = text[:i] // the footer, its last paragraph
		}
		return last.At, inboxPreview(text, aiSender, false)
	}
	return last.At, inboxPreview(last.Text, last.SenderName, last.Mine)
}

// Refresh a stored preview when history has newer information about that message.
func (s *Server) repairInboxPreview(c *InboxConv, messages []extproto.Message, recallOnly bool) {
	if c.Ext != larkxID {
		return
	}
	legacy := legacyInboxPreview.MatchString(c.Preview)
	latest := true
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.ChatID != c.Chat || !parseAt(m.At).Equal(c.LastAt) || (m.View != nil && m.View.Kind == "system") {
			continue
		}
		mine := m.Owner != nil && *m.Owner
		link := latest && m.PreviewFallback != "" && c.Preview == inboxPreview(m.PreviewFallback, m.SenderName, mine)
		recalled := latest && m.View != nil && m.View.Kind == "recalled"
		latest = false
		card := legacy && m.View != nil && (m.View.Kind == "card" || m.View.Kind == "calendar")
		if recalled {
			m.Preview = inboxRecallText
		}
		if recallOnly && !recalled {
			continue
		}
		if m.Preview == "" || (!link && !card && !recalled) {
			continue
		}
		preview := inboxPreview(m.Preview, m.SenderName, mine)
		if preview == c.Preview {
			return
		}
		current, ok := s.currentExt().store.update(c.ID, func(current *InboxConv) {
			if current.LastAt.Equal(c.LastAt) && current.Preview == c.Preview {
				current.Preview = preview
			}
		})
		if ok {
			c.Preview = current.Preview
		}
		return
	}
}

var legacyInboxPreview = regexp.MustCompile(`\[卡片\]$|\[(日历|分享日程)\] [\[{]`)

func clearRecalledLarkPerms(view *extproto.MessageView, lm *extproto.LarkMessage) {
	if view != nil && view.Kind == "recalled" {
		lm.ProfileSender = false
		lm.CanRecall = false
		lm.CanUrgent = false
	}
}

func mergeKnownInboxMsg(dst *InboxMsg, m extproto.Message, ext string) {
	storedRecalled := dst.View != nil && dst.View.Kind == "recalled"
	incomingRecalled := m.View != nil && m.View.Kind == "recalled"
	if !storedRecalled || incomingRecalled {
		if m.Updated {
			if m.View != nil {
				dst.View = m.View
			} else if m.Text != "" && dst.View != nil && dst.View.Kind == "post" {
				dst.View = nil
			}
			if m.Text != "" {
				dst.Text = m.Text
			}
		} else if m.View != nil && (dst.Ref == "" || incomingRecalled) {
			dst.View = m.View
			if m.Text != "" {
				dst.Text = m.Text
			}
		}
	}
	if ext == larkxID && dst.Ref == "" && m.SenderName != "" {
		dst.SenderName = m.SenderName
	}
	lm := m.LarkMessage
	if lm.ThreadID == "" && lm.RootID == "" {
		lm.ThreadID, lm.RootID = dst.ThreadID, dst.RootID
	}
	dst.LarkMessage = lm
	if ext == larkxID && dst.ID != m.ID {
		dst.SourceID = m.ID
	}
}

func mergeInboxRecent(c InboxConv, stored []InboxMsg, recent []extproto.Message, outs map[string]*OutboxItem, footer string) []InboxMsg {
	ids := make(map[string]int, len(stored))
	for i, m := range stored {
		ids[m.ID] = i
		if o := outs[m.Ref]; o != nil && o.MessageID != "" {
			ids[o.MessageID] = i
		}
	}
	for _, m := range recent {
		if m.ID == "" || m.ChatID != c.Chat {
			continue
		}
		if i, ok := ids[m.ID]; ok {
			mergeKnownInboxMsg(&stored[i], m, c.Ext)
			stored[i].AtMe = m.AtMe
			stored[i].Avatar = m.SenderAvatar
			clearRecalledLarkPerms(stored[i].View, &stored[i].LarkMessage)
			continue
		}
		at := parseAt(m.At)
		if at.IsZero() {
			continue
		}
		ids[m.ID] = len(stored)
		mine := m.Owner != nil && *m.Owner
		clearRecalledLarkPerms(m.View, &m.LarkMessage)
		stored = append(stored, InboxMsg{ID: m.ID, Conv: c.ID, At: at, Sender: m.Sender, SenderName: m.SenderName,
			Avatar: m.SenderAvatar, Mine: mine, AtMe: m.AtMe, Bot: mine && endsInAIFooter(m.Text, footer), Text: m.Text, View: m.View, LarkMessage: m.LarkMessage})
	}
	slices.SortStableFunc(stored, func(a, b InboxMsg) int { return a.At.Compare(b.At) })
	if len(stored) > inboxKeepMsgs {
		stored = stored[len(stored)-inboxKeepMsgs:]
	}
	return stored
}

var inboxMediaKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)

func (s *Server) inboxMediaSig(conv, mid, key, kind string) string {
	mac := hmac.New(sha256.New, []byte("collie-inbox-media\n"+s.token))
	fmt.Fprintf(mac, "%q %q %q %q", conv, mid, key, kind)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) inboxActionSig(conv, mid, kind, actionID string) string {
	mac := hmac.New(sha256.New, []byte("collie-inbox-action\n"+s.token))
	fmt.Fprintf(mac, "%q %q %q %q", conv, mid, kind, actionID)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) inboxMessageURLs(conv string, m *InboxMsg) {
	s.inboxMediaURLs(conv, m)
	m.Avatar = s.senderAvatarPath(conv, m.Avatar)
}

func (s *Server) inboxMediaURLs(conv string, m *InboxMsg) {
	s.inboxViewURLs(conv, m, true)
}

// inboxViewURLs signs a message's media and, when interactive, its actions.
// A recalled message's original is shown read-only: media only.
func (s *Server) inboxViewURLs(conv string, m *InboxMsg, interactive bool) {
	if m.View == nil {
		return
	}
	if m.View.Original != nil {
		original := InboxMsg{ID: m.ID, View: m.View.Original}
		s.inboxViewURLs(conv, &original, false)
		m.View.Original = original.View
	}
	if interactive && m.View.Kind == "calendar" && m.View.Action != "" {
		m.View.Sig = s.inboxActionSig(conv, m.ID, "calendar", m.View.Action)
	} else {
		m.View.Sig = ""
	}
	var walk func([]extproto.MessageNode, bool)
	walk = func(nodes []extproto.MessageNode, interactive bool) {
		for i := range nodes {
			n := &nodes[i]
			switch n.Kind {
			case "image", "file", "video", "audio":
				n.URL = ""
				if conv != "" && inboxMediaKey.MatchString(n.Key) {
					q := url.Values{"id": {conv}, "message": {m.ID}, "key": {n.Key}, "kind": {n.Kind},
						"name": {clip(n.Text, 240)}, "sig": {s.inboxMediaSig(conv, m.ID, n.Key, n.Kind)}}
					if n.Meta != "" {
						q.Set("mime", clip(n.Meta, 120))
					}
					n.URL = "/api/inbox/media?" + q.Encode()
				}
				n.Key = ""
			case "emoji":
				if ext, _, ok := strings.Cut(conv, ":"); ok && ext != "" && strings.HasPrefix(n.URL, "https://") {
					n.URL = s.emojiAssetPath(ext, n.URL)
				} else if conv != "" && strings.HasPrefix(n.URL, "https://") {
					n.URL = s.senderAvatarPath(conv, n.URL)
				} else {
					n.URL = ""
				}
			}
			if interactive && n.Action != "" && !n.Disabled {
				n.Sig = s.inboxActionSig(conv, m.ID, "card", n.Action)
			} else {
				n.Sig = ""
			}
			for j := range n.Options {
				opt := &n.Options[j]
				if interactive && opt.Action != "" && !opt.Disabled && !n.Disabled {
					opt.Sig = s.inboxActionSig(conv, m.ID, "card", opt.Action)
				} else {
					opt.Sig = ""
				}
			}
			walk(n.Children, interactive)
		}
	}
	walk(m.View.Nodes, interactive)
	if m.View.Forward != nil {
		// Sign the response copy so later reads still have the source URLs and keys.
		view, forward := *m.View, *m.View.Forward
		forward.Entries = slices.Clone(forward.Entries)
		for i := range forward.Entries {
			entry := &forward.Entries[i]
			if conv != "" && strings.HasPrefix(entry.SenderAvatar, "https://") {
				entry.SenderAvatar = s.senderAvatarPath(conv, entry.SenderAvatar)
			} else {
				entry.SenderAvatar = ""
			}
			if entry.View != nil {
				child := *entry.View
				child.Nodes = cloneInboxNodes(child.Nodes)
				walk(child.Nodes, false)
				entry.View = &child
			}
		}
		view.Forward = &forward
		m.View = &view
	}
}

func cloneInboxNodes(nodes []extproto.MessageNode) []extproto.MessageNode {
	nodes = slices.Clone(nodes)
	for i := range nodes {
		nodes[i].Children = cloneInboxNodes(nodes[i].Children)
		nodes[i].Options = slices.Clone(nodes[i].Options)
	}
	return nodes
}

func (s *Server) inboxAction(w http.ResponseWriter, r *http.Request) {
	extHost := s.currentExt()
	var body struct {
		ID        string            `json:"id"`
		MessageID string            `json:"message_id"`
		Kind      string            `json:"kind"`
		ActionID  string            `json:"action_id"`
		Sig       string            `json:"sig"`
		Value     string            `json:"value"`
		Params    map[string]string `json:"params"`
	}
	if !decode(w, r, &body) {
		return
	}
	c, ok := extHost.store.conv(body.ID)
	if !ok || (body.Kind != "card" && body.Kind != "calendar") || body.MessageID == "" || body.ActionID == "" ||
		!hmac.Equal([]byte(body.Sig), []byte(s.inboxActionSig(body.ID, body.MessageID, body.Kind, body.ActionID))) {
		writeJSON(w, 403, map[string]any{"error": "无效的卡片操作"})
		return
	}
	run := extHost.run(c.Ext)
	if run == nil || !run.man.has(capInboxRecent) || !run.running() {
		writeJSON(w, 503, map[string]any{"error": "扩展暂不可用"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), inboxActionWait)
	defer cancel()
	var res extproto.InboxActionResult
	req := extproto.InboxActionRequest{
		ChatID: c.Chat, MessageID: body.MessageID, ActionID: body.ActionID,
		Kind: body.Kind, Value: body.Value, Params: body.Params,
	}
	if err := run.call(ctx, extproto.MInboxAction, req, &res); err != nil {
		log.Printf("ext %s: inbox action: %v", c.Ext, err)
		writeJSON(w, 502, map[string]any{"error": err.Error()})
		return
	}
	out := map[string]any{"ok": true}
	if res.Toast != "" {
		out["toast"] = res.Toast
	}
	if res.Message != nil && res.Message.ID != "" {
		m := res.Message
		if c.On {
			extHost.store.updateMsgView(c.ID, m.ID, m.Text, m.View)
		}
		mine := m.Owner != nil && *m.Owner
		im := InboxMsg{
			ID: m.ID, Conv: c.ID, At: parseAt(m.At), Sender: m.Sender, SenderName: m.SenderName,
			Avatar: m.SenderAvatar, Mine: mine, Text: m.Text, View: m.View,
		}
		s.inboxMessageURLs(c.ID, &im)
		out["msg"] = im
	}
	writeJSON(w, 200, out)
}

func (s *Server) inboxMedia(w http.ResponseWriter, r *http.Request) {
	extHost := s.currentExt()
	q := r.URL.Query()
	id, mid, key, kind := q.Get("id"), q.Get("message"), q.Get("key"), q.Get("kind")
	c, ok := extHost.store.conv(id)
	validKind := kind == "image" || kind == "file" || kind == "video" || kind == "audio"
	if !ok || !validKind || !inboxMediaKey.MatchString(key) ||
		!hmac.Equal([]byte(q.Get("sig")), []byte(s.inboxMediaSig(id, mid, key, kind))) {
		http.NotFound(w, r)
		return
	}
	run := extHost.run(c.Ext)
	f, mem, hintMIME, status, errMsg := s.inboxMediaOpen(r.Context(), c, run, mid, key, kind)
	if status != http.StatusOK {
		http.Error(w, errMsg, status)
		return
	}
	var (
		size int64
		rs   io.ReadSeeker
		head []byte
	)
	if f != nil {
		defer f.Close()
		fi, err := f.Stat()
		if err != nil || fi.Size() <= 0 {
			log.Printf("ext %s: inbox media (%s): empty or invalid cached file", c.Ext, kind)
			http.Error(w, "附件内容无效", http.StatusBadGateway)
			return
		}
		size = fi.Size()
		rs = f
	} else {
		size = int64(len(mem))
		rs = bytes.NewReader(mem)
	}
	name := strings.TrimSpace(clip(q.Get("name"), 240))
	if name == "" {
		name = "飞书附件"
	}
	download := q.Get("download") == "1"
	if !download && q.Get("structured") == "1" && kind == "file" {
		w.Header().Set("X-File-Size", strconv.FormatInt(size, 10))
		serveStructuredPreview(w, f, mem, size, name)
		return
	}
	if f != nil {
		buf := make([]byte, 8192)
		n, readErr := io.ReadFull(f, buf)
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			http.Error(w, "无法读取附件", http.StatusBadGateway)
			return
		}
		if _, seekErr := f.Seek(0, io.SeekStart); seekErr != nil {
			http.Error(w, "无法读取附件", http.StatusBadGateway)
			return
		}
		head = buf[:n]
	} else {
		head = mem[:min(len(mem), 8192)]
	}
	inline := !download && (q.Get("inline") == "1" || kind == "video" || kind == "audio")
	var mime, category string
	switch {
	case kind == "image":
		mime = http.DetectContentType(head)
		if _, ok := imageExt[mime]; !ok {
			log.Printf("ext %s: inbox media (%s): unsupported image mime %q", c.Ext, kind, mime)
			http.Error(w, "无法显示此图片格式", http.StatusUnsupportedMediaType)
			return
		}
		category = "image"
	case inline:
		hint := q.Get("mime")
		if hint == "" {
			hint = hintMIME
		}
		mime, category = detectPreviewMIME(head, name, hint)
		w.Header().Set("X-File-Kind", category)
		w.Header().Set("X-File-Size", strconv.FormatInt(size, 10))
		if category == "binary" {
			w.Header().Set("Content-Disposition", attachmentDisposition(name))
		} else {
			w.Header().Set("Content-Disposition", inlineDisposition(name))
		}
	default:
		mime = "application/octet-stream"
		category = "download"
		w.Header().Set("Content-Disposition", attachmentDisposition(name))
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", mediaCSP(mime))
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	if kind == "image" || (inline && (category == "image" || category == "video" || category == "audio")) {
		cacheExtResponse(w.Header(), privateRevalidate)
		if mem != nil {
			w.Header().Set("ETag", extAssetTag(mem))
		} else {
			w.Header().Set("ETag", fmt.Sprintf("\"%s-%d\"", inboxMediaCacheKey(c.ID, mid, key)[:16], size))
		}
	} else {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	http.ServeContent(w, r, "", time.Time{}, rs)
}
