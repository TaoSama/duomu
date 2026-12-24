package duomu

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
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
	remind          string // the daily reminder: the oldest thing it lists
	reminderItems   []PendingItem
	reminderAt      time.Time
	channel         string // a disconnected inbox channel (browser push)
	channelDetected time.Time
	watchHash       string // direct inbox deep link for zero-token watch alerts
	watchTag        string // dedup tag for Web Push watch alerts
	watchTitle      string // custom title for zero-token watch alerts
	alertTag        string // a host resource guard alert (browser push + webhook/lark)
	alertHash       string // optional deep-link hash override for alertTag notices
	routerEntry     string // link to the channel transition in the main chat
	routerUrgent    bool   // exhausted channels also notify while the main chat is visible
}

func (n notice) needsYou() bool {
	return n.tone == "blocked" || len(n.options) > 0 || n.check || n.remind != "" || n.routerUrgent
}

func routerEntryHash(id string) string { return "#/collie?entry=" + url.QueryEscape(id) }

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
		if (n.watchTag != "" || n.routerEntry != "") && n.link != "" {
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

// sendNotificationsNow flushes urgent notices without waiting for the pacing window.
func (sp *Super) sendNotificationsNow() {
	sp.sendNotificationsForce(true)
}

const (
	notificationBatchNotices = 128
	notificationWebhookWait  = 10 * time.Second
	notificationLarkWait     = 35 * time.Second
	notificationPushWait     = time.Minute
	notificationDialogWait   = 5 * time.Second
)

func (sp *Super) sendNotificationsForce(force bool) {
	sp.notifications.collectMu.Lock()
	defer sp.notifications.collectMu.Unlock()
	sp.mu.Lock()
	sp.restoreDeferredQuotaPushesLocked()
	if (len(sp.notifyBuf) == 0 && !sp.push.dialogsDue() && !sp.apns.hasPendingAlerts()) ||
		(!force && time.Since(sp.notifyAt) < notifyEvery) {
		sp.mu.Unlock()
		return
	}
	webhook, toLark := sp.st.Settings.NotifyWebhook, sp.st.Settings.NotifyLark
	looking := sp.lookingLocked()
	base, subject := sp.linkBaseLocked(), sp.pushSubjectLocked()
	notices := sp.notifyBuf
	sp.notifyBuf, sp.notifyAt = nil, time.Now()
	// Take paced buffers while still under the same lock so a forced flush
	// cannot claim another batch's dialogs or alert extras.
	dialogs := sp.push.takeDialogs()
	apnsExtra := sp.apns.takePendingAlerts()
	sp.mu.Unlock()

	if len(notices) > notificationBatchNotices {
		log.Printf("notify: batch full, skipping %d oldest notices", len(notices)-notificationBatchNotices)
		notices = slices.Clone(notices[len(notices)-notificationBatchNotices:])
	}
	if looking {
		suppressed := len(dialogs) + len(apnsExtra)
		notices = slices.DeleteFunc(notices, func(n notice) bool {
			if n.watchTag != "" || n.routerUrgent {
				return false
			}
			if n.hasPushNote() {
				suppressed++
			}
			return true
		})
		if suppressed > 0 {
			log.Printf("push: %d not sent, a page of Duomu is in front of you", suppressed)
		}
		dialogs, apnsExtra = nil, nil
	}
	if toLark && len(notices) > 0 {
		sp.notifications.enqueue("lark", notificationLarkWait, func(ctx context.Context) error {
			sp.mu.Lock()
			enabled := sp.st.Settings.NotifyLark
			sp.mu.Unlock()
			if !enabled {
				return nil
			}
			ready := sp.readyNotices(notices, base, false)
			if len(ready) == 0 {
				return nil
			}
			link := ""
			if base != "" {
				link = strings.TrimRight(base, "/") + "/#/collie"
			}
			return larkSend(ctx, ready, link)
		})
	}
	if webhook != "" && len(notices) > 0 {
		sp.notifications.enqueue("webhook", notificationWebhookWait, func(ctx context.Context) error {
			sp.mu.Lock()
			enabled := webhook == sp.st.Settings.NotifyWebhook
			sp.mu.Unlock()
			if !enabled {
				return nil
			}
			return sendNoticeWebhook(ctx, webhook, sp.readyNotices(notices, base, false))
		})
	}
	pushes := func() []pushNote {
		ready := sp.readyNotices(notices, base, true)
		var out []pushNote
		for _, n := range ready {
			if p := noticeNote(n); p != nil {
				out = append(out, *p)
			}
		}
		return out
	}
	hasPushes := slices.ContainsFunc(notices, notice.hasPushNote)
	if hasPushes || len(apnsExtra) > 0 {
		sp.queueNotificationPushes(subject, pushes, hasPushes, apnsExtra)
	}
	if len(dialogs) > 0 && sp.hasPushTargets() {
		sp.notifications.enqueue("dialogs", notificationDialogWait, func(ctx context.Context) error {
			prepared := sp.dialogNotes(ctx, dialogs)
			if len(prepared) > 0 {
				sp.queueNotificationPushes(subject, func() []pushNote {
					return sp.readyDialogPushes(prepared)
				}, true, nil)
			}
			return ctx.Err()
		})
	}
}

func (sp *Super) queueNotificationPushes(subject string, prepare func() []pushNote, shared bool, extra []pushNote) {
	if shared && sp.push.has() {
		sp.notifications.enqueue("web push", notificationPushWait, func(ctx context.Context) error {
			if notes := prepare(); len(notes) > 0 {
				sp.push.broadcast(ctx, subject, notes)
			}
			return ctx.Err()
		})
	}
	if sp.apns.hasAlert() && (shared || len(extra) > 0) {
		sp.notifications.enqueue("APNs", notificationPushWait, func(ctx context.Context) error {
			notes := prepare()
			sp.mu.Lock()
			looking := sp.lookingLocked()
			sp.mu.Unlock()
			if !looking && len(extra) > 0 {
				notes = append(notes[:len(notes):len(notes)], extra...)
			}
			sp.apns.broadcastAlerts(ctx, notes)
			return ctx.Err()
		})
	}
}

func (n notice) hasPushNote() bool {
	return n.decision != "" || n.channel != "" || n.watchTag != "" || n.remind != "" || n.alertTag != "" || n.routerEntry != ""
}

func (sp *Super) readyDialogPushes(notes []pushNote) []pushNote {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.lookingLocked() {
		return nil
	}
	sp.push.mu.Lock()
	defer sp.push.mu.Unlock()
	var ready []pushNote
	for _, n := range notes {
		dialog := n.dialog
		if sp.push.pushed[n.Tag] != dialog || sp.push.status[n.Tag] != "blocked" ||
			sp.suppressAskNotifyLocked(n.Tag, dialog.sig) {
			continue
		}
		if (n.routerDialog && sp.routerSwitchingOldPaneLocked(n.Tag)) ||
			(n.routerAgyQuota && sp.suppressRouterQuotaDialogPushLocked(n.Tag)) {
			if n.routerAgyQuota && !dialog.attempted {
				dialog.deferred = true
			}
			continue
		}
		if dialog.deferred {
			dialog.at, dialog.deferred = time.Now(), false
			delete(sp.push.dialogs, n.Tag)
		}
		dialog.attempted = true
		ready = append(ready, n)
	}
	return ready
}

// A quota dialog can stay blocked through a failover protection window change.
// Once eligible again, read its current screen without requiring a new blocked edge.
func (sp *Super) restoreDeferredQuotaPushesLocked() {
	if sp.push == nil || sp.lookingLocked() {
		return
	}
	sp.push.mu.Lock()
	defer sp.push.mu.Unlock()
	for pane, dialog := range sp.push.pushed {
		if dialog.deferred && sp.push.status[pane] == "blocked" &&
			!sp.suppressAskNotifyLocked(pane, dialog.sig) && !sp.suppressRouterQuotaDialogPushLocked(pane) {
			sp.push.dialogs[pane] = time.Time{} // the original settle window has elapsed
		}
	}
}

// A channel may start later than its batch was collected. Recheck decisions,
// muted or recovered alerts, and whether someone is now looking at Duomu.
func (sp *Super) readyNotices(notices []notice, base string, toPush bool) []notice {
	sp.mu.Lock()
	looking := sp.lookingLocked()
	ready := make([]notice, 0, len(notices))
	for _, n := range notices {
		if (looking && n.watchTag == "" && !n.routerUrgent) || (n.channel != "" && !toPush) ||
			(n.pane != "" && sp.suppressAskNotifyLocked(n.pane, n.sig)) {
			continue
		}
		if slices.ContainsFunc(n.reminderItems, func(p PendingItem) bool { return sp.st.isDeferred(p.ID) }) {
			items := slices.DeleteFunc(slices.Clone(n.reminderItems), func(p PendingItem) bool { return sp.st.isDeferred(p.ID) })
			if len(items) == 0 {
				continue
			}
			n.remind = items[0].ID
			n.text = reminderText(items, slices.ContainsFunc(items, func(p PendingItem) bool {
				return n.reminderAt.Sub(p.At) < remindAge
			}))
		}
		if n.decision != "" {
			if !sp.decisionOpenLocked(n.decision) {
				continue
			}
			n.link = decisionLink(base, n.decision)
		} else if n.routerEntry != "" {
			if n.routerUrgent && !sp.routerRecoveryCardCurrentLocked(n.routerEntry) {
				continue
			}
			if base != "" {
				n.link = strings.TrimRight(base, "/") + "/" + routerEntryHash(n.routerEntry)
			}
		} else if hash := cmp.Or(n.watchHash, n.alertHash); base != "" && hash != "" {
			n.link = strings.TrimRight(base, "/") + "/" + hash
		}
		ready = append(ready, n)
	}
	sp.mu.Unlock()
	now := sp.now()
	return slices.DeleteFunc(ready, func(n notice) bool {
		if n.channel != "" {
			return sp.s == nil || sp.s.ext == nil || !sp.s.ext.inboxChannelStillDown(n.channel, n.channelDetected)
		}
		return n.alertTag != "" && !sp.alertTagStillLive(n.alertTag, now)
	})
}

func sendNoticeWebhook(ctx context.Context, target string, notices []notice) error {
	if len(notices) == 0 {
		return nil
	}
	text := noticesText(notices)
	payload := map[string]any{
		"msg_type": "text", "content": map[string]string{"text": text}, // Feishu/Lark bot
		"text": text, // Slack-style
	}
	if d := firstDecision(notices); d != nil {
		payload["link"] = d.link
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid notification Webhook URL")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		var requestErr *url.Error
		if errors.As(err, &requestErr) {
			return requestErr.Err // the URL may contain credentials
		}
		return err
	}
	closeErr := resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.Join(fmt.Errorf("Webhook returned HTTP %d", resp.StatusCode), closeErr)
	}
	return closeErr
}
