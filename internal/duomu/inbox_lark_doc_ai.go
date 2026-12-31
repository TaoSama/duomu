package duomu

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	capLarkDocAI        = "lark_doc_ai"
	docPollInterval     = 45 * time.Second
	docPushInterval     = 5 * time.Second
	docPromptLimit      = 4500
	docWakeMaxFailures  = 4
	docActionEchoMarker = "AI 代发（Duomu）"
)

type docWakeEntry struct {
	hint string
	at   time.Time
}

type larkDocWatch struct {
	Target extproto.LarkDocTarget `json:"target"`
	Since  time.Time              `json:"since"`
}

type larkDocReplyRoute struct {
	Source  extproto.LarkDocSource `json:"source"`
	Watch   larkDocWatch           `json:"watch"`
	Comment string                 `json:"comment"`
	Reply   string                 `json:"reply"`
}

func (w larkDocWatch) matches(other larkDocWatch) bool {
	return w.Target == other.Target && w.Since.Equal(other.Since)
}

func (w larkDocWatch) key(account string) string {
	return larkDocChat(extproto.LarkDocSource{Account: account, Type: w.Target.Type, Token: w.Target.Token})
}

func larkDocPreview(raw string) string {
	u, err := url.Parse(larkDocURL(raw))
	if err != nil {
		return ""
	}
	value := u.Query().Get("preview_comment_id")
	if value == "" {
		fragment := u.Fragment
		if _, query, found := strings.Cut(fragment, "?"); found {
			fragment = query
		}
		if params, err := url.ParseQuery(fragment); err == nil {
			value = params.Get("preview_comment_id")
		}
	}
	if larkInboxID.MatchString(value) {
		return value
	}
	return ""
}

func (h *extHost) receiveLarkDocNotice(m extproto.Message) error {
	if err := h.store.receiveLarkDoc(m); err != nil {
		return err
	}
	if m.Doc != nil && m.Doc.Live {
		st := h.store
		otherActive := h.otherTriggerActive()
		wakeAt := h.sp.now()
		st.mu.Lock()
		id := convID(larkxID, m.ChatID)
		var chatName string
		if c := st.convs[id]; c != nil {
			chatName = c.Name
			if c.DocAI != nil || (otherActive && c.Doc != nil) {
				ensureMap(&st.docWake)
				hint := m.Doc.Notice.CommentID
				if !larkInboxID.MatchString(hint) {
					hint = larkDocPreview(m.Doc.Source.URL)
				}
				entry, exists := st.docWake[id]
				if !exists || entry.at.IsZero() || wakeAt.Before(entry.at) {
					entry.at = wakeAt
				}
				if hint != "" || entry.hint == "" {
					entry.hint = hint
				}
				st.docWake[id] = entry
			}
		}
		st.mu.Unlock()

		at := parseAt(m.At)
		if at.IsZero() {
			at = h.sp.now()
		}
		if chatName == "" {
			chatName = m.Chat
		}
		fromYou := m.Owner != nil && *m.Owner
		docActor := larkUnknown
		if fromYou {
			docActor = larkOwner
		} else if m.Sender != "" {
			docActor = larkMember
		}
		ev := IngressEvent{
			Channel:    larkxID,
			ConvID:     id,
			Chat:       m.ChatID,
			ChatName:   chatName,
			ChatKind:   "doc",
			Topic:      m.Doc.Notice.CommentID,
			Thread:     extThreadPrefix + id,
			MsgID:      m.ID,
			MsgKey:     id + ":" + m.ID,
			Sender:     m.Sender,
			SenderName: m.SenderName,
			Text:       m.Text,
			Preview:    m.Preview,
			AtMe:       m.AtMe,
			FromYou:    fromYou,
			Live:       true,
			At:         at,
			BotAllowed: true,
			LarkReq:    &larkRequest{Actor: docActor, Sender: m.Sender},
		}
		ev.InboxHref = inboxHrefForEvent(ev)
		h.evalDocIngress(ev)
	}
	return nil
}

func (h *extHost) docAIAccount() string {
	r := h.run(larkxID)
	if r == nil || !r.man.has(capLarkDocAI) {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proc.State != extRunning {
		return ""
	}
	return r.status.AccountID
}

func (st *extStore) docAIGranted(id string, route *larkDocReplyRoute) bool {
	c, ok := st.conv(id)
	return ok && c.DocAI != nil && c.DocAI.matches(route.Watch) && c.Doc != nil && c.Doc.Account == route.Source.Account
}

func (st *extStore) docSourceCurrent(id string, route *larkDocReplyRoute) bool {
	c, ok := st.conv(id)
	return ok && c.Kind == "doc" && c.Doc != nil && c.Doc.Account == route.Source.Account
}

type docSchedule struct {
	last, due time.Time
	since     time.Time
	failures  int
}

func (h *extHost) runDocAI(ctx context.Context) {
	started := h.sp.now()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	schedules := map[string]docSchedule{}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			h.stepDocAI(ctx, now, started, schedules)
		}
	}
}

func (h *extHost) stepDocAI(ctx context.Context, now, started time.Time, schedules map[string]docSchedule) bool {
	account := h.docAIAccount()
	if account == "" || h.s == nil {
		return false
	}
	c, wake := h.store.nextDocWatch(account, now, func(c InboxConv, wake bool) (time.Time, bool) {
		s := schedules[c.ID]
		if c.DocAI != nil && !s.since.Equal(c.DocAI.Since) {
			return time.Time{}, wake
		}
		urgent := wake && s.failures == 0 && s.last.Add(docPushInterval).Before(now)
		return s.due, urgent
	})
	if c.ID == "" || (c.DocAI == nil && !h.otherTriggerActive()) {
		return false
	}
	s := schedules[c.ID]
	var since time.Time
	if c.DocAI != nil {
		since = c.DocAI.Since
	}
	if !s.since.Equal(since) {
		s = docSchedule{since: since}
	}
	result, err := h.s.callLarkDoc(ctx, c, extproto.LarkDocRequest{Action: "snapshot"})
	if err == nil {
		err = h.fileDocSnapshotAt(c, result, started, wake.at, wake.hint, false, nil)
	}
	s.last = maxTime(now, h.sp.now())
	if err != nil {
		s.failures = min(s.failures+1, docWakeMaxFailures)
		s.due = s.last.Add(docPollInterval * time.Duration(1<<s.failures))
		if c.DocAI == nil && s.failures < docWakeMaxFailures {
			h.store.restoreDocWake(c.ID, wake)
		}
		log.Printf("larkx: refresh followed document %s: %v", c.ID, err)
	} else {
		s.failures = 0
		s.due = s.last.Add(docPollInterval)
	}
	schedules[c.ID] = s
	return true
}

func (st *extStore) restoreDocWake(id string, wake docWakeEntry) {
	st.mu.Lock()
	defer st.mu.Unlock()
	ensureMap(&st.docWake)
	current, exists := st.docWake[id]
	if !exists {
		st.docWake[id] = wake
		return
	}
	if current.hint == "" && wake.hint != "" {
		current.hint = wake.hint
	}
	if !wake.at.IsZero() && (current.at.IsZero() || wake.at.Before(current.at)) {
		current.at = wake.at
	}
	st.docWake[id] = current
}

func (st *extStore) nextDocWatch(account string, now time.Time, schedule func(InboxConv, bool) (time.Time, bool)) (InboxConv, docWakeEntry) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var chosen InboxConv
	var chosenDue time.Time
	priority := false
	for id, c := range st.convs {
		if c.Doc == nil || c.Doc.Account != account {
			continue
		}
		_, wake := st.docWake[id]
		if c.DocAI == nil && !wake {
			continue
		}
		due, urgent := schedule(*c, wake)
		if !urgent && due.After(now) {
			continue
		}
		if chosen.ID == "" || urgent && !priority || urgent == priority && due.Before(chosenDue) {
			chosen, chosenDue, priority = *c, due, urgent
		}
	}
	wake := st.docWake[chosen.ID]
	delete(st.docWake, chosen.ID)
	return chosen, wake
}

type docCandidate struct {
	comment                extproto.LarkDocComment
	reply                  extproto.LarkDocReply
	prompt, request, alias string
	owner, otherTrigger    bool
}

// docOwnerReply is what the account owner newly wrote in a comment thread,
// whether or not it asks the AI for something.
type docOwnerReply struct {
	floor  docFloorKey
	text   string
	at     time.Time
	agrees bool   // to the calls waiting in that thread
	said   string // text without the trigger word
	thread []extproto.LarkDocReply
}

func (h *extHost) docCandidates(c InboxConv, result extproto.LarkDocResult, unseen map[docFloorKey]struct{}, cutoff time.Time, hint string) ([]docCandidate, []docOwnerReply, error) {
	_, account, _ := strings.Cut(c.Doc.Account, ":")
	set := h.triggerSettings()
	word, other := set.triggerWords()
	otherActive := set.ExtOtherTriggerEnabled && other != ""
	docAIOn := c.DocAI != nil
	target := *result.Target
	if c.DocAI != nil {
		target = c.DocAI.Target
	}
	footer := h.footer()
	sends, err := h.docRecentOuts(c, result.Target, time.Now().Add(-outboxKeep))
	if err != nil {
		return nil, nil, err
	}
	var candidates []docCandidate
	var owned []docOwnerReply
	for _, comment := range result.Comments {
		for _, reply := range comment.Replies {
			floor := docFloorKey{comment.ID, reply.ID}
			owner := account != "" && reply.AuthorID == account
			// Our own reply is neither a request nor the owner agreeing to anything.
			if _, fresh := unseen[floor]; !fresh || docAIEcho(comment.ID, reply, owner, sends, footer) {
				continue
			}
			request, triggered := afterTrigger(trimLeadingLarkMedia(reply.Text), word)
			if owner {
				owned = append(owned, docOwnerReply{floor: floor, text: reply.Text, at: topicTime(reply.At), said: cmp.Or(request, reply.Text), thread: comment.Replies})
			}
			// Without a time it is as good as old, unless it agrees to a call waiting here:
			// the owner is told to say so again.
			undated := owner && reply.At == 0 && ownerApproves(request) && len(c.askOf(comment.ID).Confirms) > 0
			if reply.At <= cutoff.Unix() && !undated {
				continue
			}
			mentions := docReplyMentions(reply)
			otherTrigger := false
			switch {
			case !docAIOn:
				if owner || !otherActive {
					continue
				}
				request, triggered, otherTrigger = directedMentionRequest(reply.Text, mentions, word, other)
				if !triggered || !otherTrigger {
					continue
				}
			case c.DocAIAll:
				// Explicit full-document mode remains the highest-priority rule.
				if !owner && !c.Anyone {
					if !otherActive {
						continue
					}
					request, triggered, otherTrigger = directedMentionRequest(reply.Text, mentions, word, other)
					if !triggered || !otherTrigger {
						continue
					}
					break
				}
				if !triggered {
					request = strings.TrimSpace(reply.Text)
					if request == "" {
						continue
					}
				}
			case set.ExtOtherTriggerEnabled && !owner:
				request, triggered, otherTrigger = directedMentionRequest(reply.Text, mentions, word, other)
				if !triggered || (!c.Anyone && !otherTrigger) {
					continue
				}
			case set.ExtOtherTriggerEnabled && owner:
				if !triggered {
					continue
				}
				if mentionAfterTrigger(reply.Text, mentions, word, mentionTargetOther) {
					continue
				}
			case !owner && !c.Anyone:
				continue
			case !triggered:
				continue
			}
			var alias string
			if triggered && c.Handler == handlerAgent && (owner || c.AllowDangerous && reply.AuthorID != "") {
				in := incomingMsg{Chat: c.Chat, ChatKind: "doc", Text: reply.Text, Owner: owner, Mentions: mentions}
				var aliasWord, rest string
				alias, aliasWord, rest = h.resolveConvAliasRequest(h.manifest(larkxID), in, request, triggered)
				if first, _ := splitFirstWord(request); alias != "" && first == aliasWord {
					request = rest
				}
			}
			if owner {
				// Media before the trigger is something the words may be about instead.
				owned[len(owned)-1].agrees = trimLeadingLarkMedia(reply.Text) == reply.Text && ownerApproves(request)
			}
			candidates = append(candidates, docCandidate{comment, reply, docPrompt(c, target, comment, reply, request), request, alias, owner, otherTrigger})
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.comment.ID != b.comment.ID && (a.comment.ID == hint || b.comment.ID == hint) {
			return a.comment.ID == hint
		}
		return a.reply.At < b.reply.At
	})
	return candidates, owned, nil
}

func docPrompt(c InboxConv, target extproto.LarkDocTarget, comment extproto.LarkDocComment, reply extproto.LarkDocReply, request string) string {
	if request == "" {
		request = "请结合这条评论串的上下文处理。"
	}
	var history []string
	for _, floor := range comment.Replies {
		if floor.ID == reply.ID {
			break
		}
		history = append(history, fmt.Sprintf("%s · %s\n%s", clip(floor.Author, 80),
			time.Unix(floor.At, 0).Format(time.RFC3339), floor.Text))
	}
	return fmt.Sprintf("本轮评论串：%s\n本轮请求\n%s\n\n文档及评论资料\n文档：%s（%s）\n来源：%s\n批注原文：%s\n\n触发楼层（%s）\n%s\n\n此前楼层\n%s",
		comment.ID, request, clip(c.Name, 160), target.Kind, docPromptURL(c.Doc.URL), comment.Quote,
		reply.ID, reply.Text, strings.Join(history, "\n\n"))
}

func docPromptURL(raw string) string {
	u, err := url.Parse(larkDocURL(raw))
	if err != nil {
		return ""
	}
	query := u.Query()
	query.Del("preview_comment_id")
	u.RawQuery = query.Encode()
	if strings.Contains(u.Fragment, "preview_comment_id") {
		u.Fragment, u.RawFragment = "", ""
	}
	return u.String()
}

func (h *extHost) docRecentOuts(c InboxConv, target *extproto.LarkDocTarget, since time.Time) ([]*OutboxItem, error) {
	convs := append([]string{c.ID}, docActionConvs(c, target)...)
	seen := make(map[string]bool)
	var out []*OutboxItem
	for _, conv := range convs {
		if conv == "" {
			continue
		}
		items, err := h.store.recentOuts(conv, since)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if item == nil || seen[item.Ref] {
				continue
			}
			seen[item.Ref] = true
			out = append(out, item)
		}
	}
	return out, nil
}

func docAIEcho(comment string, reply extproto.LarkDocReply, owner bool, sends []*OutboxItem, footer string) bool {
	// 1. Confirmed receipt ID from our own outbox always identifies our reply.
	for _, send := range sends {
		if route := send.DocReply; route != nil && route.Comment == comment &&
			reply.ID != "" && send.MessageID != "" && send.MessageID == reply.ID {
			return true
		}
	}
	// 2. Text/footer fallback applies only to replies authored by the owner.
	if !owner {
		return false
	}
	replyNorm := normalizeActionEchoText(reply.Text)
	sawDifferentID := false
	for _, send := range sends {
		if route := send.DocReply; route != nil && route.Comment == comment &&
			send.State != extproto.DeliveryFailed && send.State != extproto.DeliveryExpired {
			sendNorm := normalizeActionEchoText(send.Text)
			if reply.ID != "" && send.MessageID != "" && send.MessageID != reply.ID {
				if replyNorm != "" && sendNorm == replyNorm {
					sawDifferentID = true
				}
				continue
			}
			if replyNorm != "" && sendNorm == replyNorm {
				return true
			}
		}
	}
	if sawDifferentID {
		return false
	}
	return endsInAIFooter(reply.Text, footer)
}
