package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

func (sp *Super) queueNotifyLocked(e *Entry) {
	if e.quietAsk() || (e.Ask != nil && sp.suppressAskNotifyLocked(e.Ask.Pane, e.Ask.Sig)) || sp.st.Settings.NotifyWebhook == "" && !sp.st.Settings.NotifyLark && !sp.hasPushTargets() {
		return
	}
	n := notice{tone: e.Tone, text: e.Text, re: e.Re, options: e.Options, check: e.Check}
	switch {
	case e.Ask != nil: // a dialog's screen stays on the page
		n.decision, n.task, n.options, n.pane, n.sig = e.ID, entryTask(e), e.Ask.Choices, e.Ask.Pane, e.Ask.Sig
	case isDecision(e):
		n.decision, n.task, n.summary = e.ID, entryTask(e), pendingSummary(e.Text, nil)
	case e.Tone == toneRemind:
		n.remind = e.Ref
	case e.Ref == resourceGuardRef:
		n.alertTag = resourceGuardRef
	case !n.needsYou() && sp.st.Settings.NotifyLevel == "quiet" && e.Role == "collie":
		return
	}
	sp.notifyBuf = append(sp.notifyBuf, n)
}

func (sp *Super) addResourceAlertEntryLocked(text, tag string) *Entry {
	e := &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Text: text, At: sp.now(), Ref: resourceGuardRef, Tone: "error"}
	sp.tagEntryLocked(e)
	sp.recordTopicChatEntryLocked(e)
	applyDone := sp.prepareEntryTopicDoneLocked(e)
	sp.st.Entries = append(sp.st.Entries, e)
	applyDone()
	if sp.st.Settings.NotifyWebhook != "" || sp.st.Settings.NotifyLark || sp.push.has() {
		if tag == "" {
			tag = resourceGuardRef
		}
		sp.notifyBuf = append(sp.notifyBuf, notice{tone: e.Tone, text: e.Text, alertTag: tag})
	}
	sp.changed()
	return e
}

// A notice is one thing to tell you: what Collie said (and what about), or
// what needs you. One that needs you is a decision: it says whose it is and
// what it needs (line), and links to it; the text stays on the page.
type notice struct {
	tone, text      string
	re              *Quote
	options         []string
	check           bool
	decision        string // the entry that announced it
	task            string // the worker it is about, or Collie
	link            string // set when it goes out
	summary         string // a --opt/--check message's first line
	pane            string // a dialog's pane
	sig             string // the dialog shown when the notice was made
	remind               string   // the daily reminder: the oldest thing it lists
	remindIDs            []string // exact entry IDs captured when the daily reminder was queued
	remindIncludesRecent bool     // mirrors reminderItemsLocked includesRecent for send-time rebuild
	channel         string // a disconnected inbox channel (browser push)
	channelDetected time.Time
	watchHash       string // direct inbox deep link for zero-token watch alerts
	watchTag        string // dedup tag for Web Push watch alerts
	watchTitle      string // custom title for zero-token watch alerts
	alertTag        string // a host resource guard alert (browser push + webhook/lark)
	alertHash       string // optional deep-link hash override for alertTag notices
}

func (n notice) needsYou() bool {
	return n.tone == "blocked" || len(n.options) > 0 || n.check || n.remind != ""
}

func (n notice) label() string {
	switch {
	case n.watchTitle != "":
		return n.watchTitle
	case n.needsYou():
		return "Duomu · 需要你"
	case n.tone == "error":
		return "Duomu · 出错了"
	}
	return "Duomu"
}

// noticesText is the plain form (webhooks, and the card's fallback).
func noticesText(ns []notice) string {
	var parts []string
	for _, n := range ns {
		if n.decision != "" {
			p := n.label() + "：" + n.line()
			if n.summary != "" {
				p += "\n" + n.summary
			}
			if n.link != "" {
				p += "\n去处理：" + n.link
			}
			parts = append(parts, p)
			continue
		}
		p := n.label() + "：" + clip(n.text, 400)
		if n.re != nil {
			p = "↩ " + n.re.line() + "\n" + p
		}
		if len(n.options) > 0 {
			p += "\n可选：" + strings.Join(n.options, " / ")
		}
		if n.watchTag != "" && n.link != "" {
			p += "\n去查看：" + n.link
		} else if n.alertHash != "" && n.link != "" {
			p += "\n去换模型：" + n.link
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, "\n\n")
}

// pageSeen is what a page in front of you last said: when, and when you
// last used it.
type pageSeen struct{ at, active time.Time }

// seenPage: page is in front of you, used idle ago, or (away) has just gone
// to the background. You stop looking when the last page in front of you
// leaves, not a minute later: a phone put away gets its notifications at once.
func (sp *Super) seenPage(page, url string, away bool, idle time.Duration) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.seenPages == nil {
		sp.seenPages = map[string]pageSeen{}
	}
	for p, s := range sp.seenPages {
		if time.Since(s.at) > lookingFor {
			delete(sp.seenPages, p)
		}
	}
	if url != "" {
		sp.seenURL = url
	}
	if !away {
		now := time.Now()
		sp.seenPages[page] = pageSeen{now, now.Add(-idle)}
	} else if _, ok := sp.seenPages[page]; ok {
		delete(sp.seenPages, page)
	} else {
		return
	}
	sp.seenAt, sp.activeAt = time.Time{}, time.Time{}
	for _, s := range sp.seenPages {
		if s.at.After(sp.seenAt) {
			sp.seenAt = s.at
		}
		if s.active.After(sp.activeAt) {
			sp.activeAt = s.active
		}
	}
}

// lookingFor: a page in front of you says so every 30 seconds.
const lookingFor = 75 * time.Second

// idleAfter: a page in front of you nobody has used for this long is a
// window left open on a desk; notifications go to your other devices.
const idleAfter = 120 * time.Second

// lookingLocked: a page of Collie is in front of you and you are using it.
func (sp *Super) lookingLocked() bool {
	return time.Since(sp.seenAt) < lookingFor && time.Since(sp.activeAt) < idleAfter
}

// notifyEvery paces notifications: what comes up in between goes out together.
const notifyEvery = 20 * time.Second

// sendNotifications paces outgoing notifications: messages are coalesced and
// sent at most every 20 seconds, and not at all while you are using Collie
// (you see them there).
func (sp *Super) sendNotifications() {
	sp.sendNotificationsForce(false)
}

// sendNotificationsNow flushes queued watch alerts without waiting for the 20s pacing window.
func (sp *Super) sendNotificationsNow() {
	sp.sendNotificationsForce(true)
}

// dropSettledAlertNotices removes alert notices whose tagged alert is no longer
// visible or has been muted at send time.
func (sp *Super) dropSettledAlertNotices(notices []notice, now time.Time) []notice {
	return slices.DeleteFunc(notices, func(n notice) bool {
		return n.alertTag != "" && !sp.alertTagStillLive(n.alertTag, now)
	})
}

// refreshQueuedReminderLocked re-filters a queued daily reminder against live
// non-deferred/non-dismissed/non-muted pending items at send time. It rebuilds
// n.text and n.remind for the remaining items, or returns false to drop the
// notice completely when every listed item has since been deferred or settled.
func (sp *Super) refreshQueuedReminderLocked(n *notice, now time.Time) bool {
	if n == nil || n.remind == "" {
		return true
	}
	if len(n.remindIDs) == 0 {
		if sp.st.Deferred[n.remind] {
			return false
		}
		if e, _ := sp.entryLocked(n.remind); e != nil && e.Ask != nil && sp.isAskMutedLocked(e.Ask.Pane, e.Ask.Sig) {
			return false
		}
		return true
	}
	liveByID := map[string]PendingItem{}
	for _, p := range sp.pendingLocked(now) {
		liveByID[p.ID] = p
	}
	kept := make([]PendingItem, 0, len(n.remindIDs))
	seen := map[string]bool{}
	for _, id := range n.remindIDs {
		if id == "" || seen[id] {
			continue
		}
		if p, ok := liveByID[id]; ok {
			kept = append(kept, p)
			seen[id] = true
			continue
		}
		if e, _ := sp.entryLocked(id); e != nil && e.Ask != nil && sp.decisionOpenLocked(id) {
			kept = append(kept, PendingItem{ID: e.ID, At: e.At, Summary: entryTask(e) + " 等你确认"})
			seen[id] = true
		}
	}
	if len(kept) == 0 {
		return false
	}
	n.remind = kept[0].ID
	n.text = formatReminderText(kept, n.remindIncludesRecent)
	return true
}

func (sp *Super) sendNotificationsForce(force bool) {
	sp.mu.Lock()
	if len(sp.notifyBuf) == 0 && !sp.push.dialogsDue() && !sp.apns.hasPendingAlerts() || (!force && time.Since(sp.notifyAt) < notifyEvery) {
		sp.mu.Unlock()
		return
	}
	url, toLark := sp.st.Settings.NotifyWebhook, sp.st.Settings.NotifyLark
	looking := sp.lookingLocked()
	base := sp.linkBaseLocked()
	subject := sp.pushSubjectLocked()
	// A decision settled while it waited here (Collie answered, you did on
	// the page) is no longer news.
	var notices, channelNotices []notice
	var pushes []pushNote
	for _, n := range sp.notifyBuf {
		if n.channel != "" {
			channelNotices = append(channelNotices, n)
			continue
		}
		if n.pane != "" && sp.suppressAskNotifyLocked(n.pane, n.sig) {
			continue
		}
		if n.decision != "" {
			if !sp.decisionOpenLocked(n.decision) {
				continue
			}
			n.link = decisionLink(base, n.decision)
		} else if n.remind != "" {
			if !sp.refreshQueuedReminderLocked(&n, sp.now()) {
				continue
			}
		} else if n.watchHash != "" && base != "" {
			n.link = strings.TrimRight(base, "/") + "/" + n.watchHash
		} else if n.alertHash != "" && base != "" {
			n.link = strings.TrimRight(base, "/") + "/" + n.alertHash
		}
		notices = append(notices, n)
	}
	sp.notifyBuf, sp.notifyAt = nil, time.Now()
	sp.mu.Unlock()
	// The 20s coalescing window may have outlived the alert: it could have
	// self-cleared (recovery/reconnect) or been muted. Drop those notices so
	// neither the webhook/lark text nor the push goes out.
	if len(notices) > 0 {
		kept := sp.dropSettledAlertNotices(notices, sp.now())
		notices = kept
		for _, n := range notices {
			if p := noticeNote(n); p != nil {
				pushes = append(pushes, *p)
			}
		}
	}
	for _, n := range channelNotices {
		if sp.s != nil && sp.s.ext != nil && sp.s.ext.inboxChannelStillDown(n.channel, n.channelDetected) {
			pushes = append(pushes, *noticeNote(n))
		}
	}
	dialogs := sp.push.takeDialogs()
	apnsExtra := sp.apns.takePendingAlerts()
	if looking {
		var watchPushes []pushNote
		var watchNotices []notice
		suppressed := len(dialogs) + len(apnsExtra)
		for _, p := range pushes {
			if p.Always {
				watchPushes = append(watchPushes, p)
			} else {
				suppressed++
			}
		}
		for _, n := range notices {
			if n.watchTag != "" {
				watchNotices = append(watchNotices, n)
			}
		}
		if suppressed > 0 {
			log.Printf("push: %d not sent, a page of Duomu is in front of you", suppressed)
		}
		if len(watchPushes) == 0 && len(watchNotices) == 0 {
			return
		}
		pushes, dialogs, apnsExtra, notices = watchPushes, nil, nil, watchNotices
	}
	hasWeb := sp.push.has()
	hasAPNS := sp.apns.hasAlert()
	if (hasWeb && (len(pushes) > 0 || len(dialogs) > 0)) || (hasAPNS && (len(pushes) > 0 || len(dialogs) > 0 || len(apnsExtra) > 0)) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			shared := append(pushes, sp.dialogNotes(ctx, dialogs)...)
			if hasWeb && len(shared) > 0 {
				sp.push.broadcast(ctx, subject, shared)
			}
			if hasAPNS {
				apnsNotes := make([]pushNote, 0, len(shared)+len(apnsExtra))
				apnsNotes = append(apnsNotes, shared...)
				apnsNotes = append(apnsNotes, apnsExtra...)
				if len(apnsNotes) > 0 {
					sp.apns.broadcastAlerts(ctx, apnsNotes)
				}
			}
		}()
	}
	if len(notices) == 0 || (url == "" && !toLark) {
		return
	}
	link := ""
	if base != "" {
		link = strings.TrimRight(base, "/") + "/#/collie"
	}
	if toLark {
		if err := larkSend(notices, link); err != nil {
			log.Printf("notify lark: %v", err)
		}
	}
	if url == "" {
		return
	}
	text := noticesText(notices)
	payload := map[string]any{
		"msg_type": "text", "content": map[string]string{"text": text}, // Feishu/Lark bot
		"text": text, // Slack-style
	}
	if d := firstDecision(notices); d != nil {
		payload["link"] = d.link
	}
	body, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if resp, err := http.DefaultClient.Do(req); err != nil {
		log.Printf("notify: %v", err)
	} else {
		resp.Body.Close()
	}
}
