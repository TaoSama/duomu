package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	watchBatchStatusCollecting = "collecting"
	watchBatchStatusDone       = "done"
	watchBatchStatusBlocked    = "blocked_permission"
	watchBatchStatusCancelled  = "cancelled_disabled"
	watchBatchStatusQuota      = "quota_exceeded"

	watchBatchFlushQuiet   = "quiet"
	watchBatchFlushMaxWait = "max_wait"

	watchBatchDueLimit = 50
)

type watchBatchRecord struct {
	ID           string
	RuleID       string
	ScopeKey     string
	ConvID       string
	TargetThread string
	Target       string
	ReplyMode    string
	NoAIFooter   bool
	Rule         ExtWatchRule
	OpenedAt     time.Time
	LastAt       time.Time
	DueAt        time.Time
	Quiet        time.Duration
	MaxWait      time.Duration
	Status       string
	TriggerID    string
	FlushReason  string
	UpdatedAt    time.Time
}

type watchBatchItem struct {
	Seq     int64
	MsgKey  string
	Event   IngressEvent
	Summary string
	// FixedReply is this message's prepared direct send in a fixed auto-reply
	// batch. Preparation reads extension state, which must happen before the
	// hit transaction, so the flush only persists the latest item's send.
	FixedReply *OutboxItem
}

const watchBatchColumns = `id,rule_id,scope_key,conv_id,target_thread,target,reply_mode,no_ai_footer,
	rule_json,opened_at,last_at,due_at,quiet_ms,max_wait_ms,status,trigger_id,flush_reason,updated_at`

type watchBatchScanner interface {
	Scan(dest ...any) error
}

func scanWatchBatch(row watchBatchScanner) (*watchBatchRecord, error) {
	var b watchBatchRecord
	var ruleJSON string
	var opened, last, due, quietMS, maxWaitMS, updated int64
	var noFooter int
	if err := row.Scan(&b.ID, &b.RuleID, &b.ScopeKey, &b.ConvID, &b.TargetThread, &b.Target,
		&b.ReplyMode, &noFooter, &ruleJSON, &opened, &last, &due, &quietMS, &maxWaitMS,
		&b.Status, &b.TriggerID, &b.FlushReason, &updated); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(ruleJSON), &b.Rule); err != nil {
		return nil, fmt.Errorf("watch batch %s rule snapshot: %w", b.ID, err)
	}
	b.NoAIFooter = noFooter != 0
	b.OpenedAt = time.UnixMilli(opened)
	b.LastAt = time.UnixMilli(last)
	b.DueAt = time.UnixMilli(due)
	b.Quiet = time.Duration(quietMS) * time.Millisecond
	b.MaxWait = time.Duration(maxWaitMS) * time.Millisecond
	b.UpdatedAt = time.UnixMilli(updated)
	return &b, nil
}

func watchBatchSourceThread(ev IngressEvent) string {
	if ev.Thread != "" {
		return ev.Thread
	}
	return ev.Channel + ":" + ev.ConvID + ":" + ev.Topic
}

func watchBatchSourceScope(ev IngressEvent) string {
	// Lark gives every rootless group message its own source thread. Quiet
	// batching still belongs to the group; actual topic roots stay separate.
	if ev.Channel == larkxID && ev.ChatKind == chatGroup && ev.RootID == "" {
		if conv := watchBatchConvID(ev); conv != "" {
			return conv
		}
	}
	return watchBatchSourceThread(ev)
}

func watchBatchScopeKey(rule *ExtWatchRule, effectiveMode string, ev IngressEvent) string {
	actor := larkUnknown
	if ev.LarkReq != nil && ev.LarkReq.Actor != "" {
		actor = ev.LarkReq.Actor
	}
	return strings.Join([]string{rule.ID, ev.Channel, watchBatchSourceScope(ev), rule.TargetThread,
		rule.Target, effectiveMode, actor}, "\x1f")
}

func watchBatchConvID(ev IngressEvent) string {
	if ev.ConvID != "" {
		return ev.ConvID
	}
	if _, id, ok := channelOf(ev.Thread); ok {
		return id
	}
	return ""
}

func newWatchBatchID() (string, error) {
	ref, err := newRef()
	if err != nil {
		return "", err
	}
	return "wb_" + strings.TrimPrefix(ref, "o"), nil
}

func getActiveWatchBatchTx(tx *sql.Tx, ruleID, scopeKey string) (*watchBatchRecord, error) {
	row := tx.QueryRow(`SELECT `+watchBatchColumns+` FROM ext_watch_batches
		WHERE rule_id = ? AND scope_key = ? AND status = ?`, ruleID, scopeKey, watchBatchStatusCollecting)
	b, err := scanWatchBatch(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return b, err
}

func insertWatchBatchTx(tx *sql.Tx, b *watchBatchRecord) error {
	ruleJSON, err := json.Marshal(&b.Rule)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO ext_watch_batches(
		id,rule_id,scope_key,conv_id,target_thread,target,reply_mode,no_ai_footer,rule_json,
		opened_at,last_at,due_at,quiet_ms,max_wait_ms,status,trigger_id,flush_reason,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		b.ID, b.RuleID, b.ScopeKey, b.ConvID, b.TargetThread, b.Target, b.ReplyMode, b.NoAIFooter, string(ruleJSON),
		b.OpenedAt.UnixMilli(), b.LastAt.UnixMilli(), b.DueAt.UnixMilli(), b.Quiet.Milliseconds(), b.MaxWait.Milliseconds(),
		b.Status, b.TriggerID, b.FlushReason, b.UpdatedAt.UnixMilli())
	return err
}

func updateWatchBatchProgressTx(tx *sql.Tx, b *watchBatchRecord) error {
	_, err := tx.Exec(`UPDATE ext_watch_batches SET last_at=?, due_at=?, updated_at=? WHERE id=? AND status=?`,
		b.LastAt.UnixMilli(), b.DueAt.UnixMilli(), b.UpdatedAt.UnixMilli(), b.ID, watchBatchStatusCollecting)
	return err
}

func finishWatchBatchTx(tx *sql.Tx, id, status, triggerID, reason string, now time.Time) error {
	_, err := tx.Exec(`UPDATE ext_watch_batches SET status=?, trigger_id=?, flush_reason=?, updated_at=? WHERE id=?`,
		status, triggerID, reason, now.UnixMilli(), id)
	return err
}

// clearWatchBatchItemContent drops source text as soon as a trigger owns the
// assembled prompt. Message keys and size metadata remain for attribution.
func clearWatchBatchItemContentTx(tx *sql.Tx, batchID string) error {
	_, err := tx.Exec(`UPDATE ext_watch_batch_items SET event_json='',summary='',fixed_reply_json='' WHERE batch_id=?`, batchID)
	return err
}

func insertWatchBatchItemTx(tx *sql.Tx, batchID, ruleID string, ev IngressEvent, summary string, fixedReply *OutboxItem) error {
	ev = persistedIngressEvent(ev)
	eventJSON, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	fixedJSON := ""
	if fixedReply != nil {
		raw, err := json.Marshal(fixedReply)
		if err != nil {
			return err
		}
		fixedJSON = string(raw)
	}
	body := ingressEventBody(ev)
	chars := utf8.RuneCountInString(body) + utf8.RuneCountInString(ev.Quote)
	_, err = tx.Exec(`INSERT INTO ext_watch_batch_items(batch_id,rule_id,msg_key,event_json,summary,chars,fixed_reply_json)
		VALUES(?,?,?,?,?,?,?)`, batchID, ruleID, ev.MsgKey, string(eventJSON), clip(oneLine(summary), 200), chars, fixedJSON)
	return err
}

func loadWatchBatchItemsTx(tx *sql.Tx, batchID string) ([]watchBatchItem, error) {
	return loadWatchBatchItemsContext(context.Background(), tx, batchID)
}

func loadWatchBatchItemsContext(ctx context.Context, q rowContextQuerier, batchID string) ([]watchBatchItem, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := q.QueryContext(ctx, `SELECT seq,msg_key,event_json,summary,fixed_reply_json
		FROM ext_watch_batch_items WHERE batch_id=? ORDER BY seq`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []watchBatchItem
	for rows.Next() {
		var item watchBatchItem
		var eventJSON, fixedJSON string
		if err := rows.Scan(&item.Seq, &item.MsgKey, &eventJSON, &item.Summary, &fixedJSON); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(eventJSON), &item.Event); err != nil {
			return nil, fmt.Errorf("watch batch item %s: %w", item.MsgKey, err)
		}
		if fixedJSON != "" {
			if err := json.Unmarshal([]byte(fixedJSON), &item.FixedReply); err != nil {
				return nil, fmt.Errorf("watch batch item %s fixed reply: %w", item.MsgKey, err)
			}
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(items, func(i, j int) bool {
		left, right := items[i], items[j]
		if !left.Event.At.Equal(right.Event.At) {
			return left.Event.At.Before(right.Event.At)
		}
		if left.Seq != right.Seq {
			return left.Seq < right.Seq
		}
		return left.MsgKey < right.MsgKey
	})
	return items, nil
}

func (b *watchBatchRecord) flushReason(now time.Time) string {
	if !now.Before(b.OpenedAt.Add(b.MaxWait)) {
		return watchBatchFlushMaxWait
	}
	return watchBatchFlushQuiet
}

// watchFixedSend is a fixed direct reply persisted in the current transaction
// and published only after it commits.
type watchFixedSend struct {
	out  *OutboxItem
	text string
}

func (sp *Super) publishWatchFixedSends(sends []watchFixedSend) {
	if len(sends) == 0 || sp.s == nil || sp.s.ext == nil {
		return
	}
	for _, send := range sends {
		sp.s.ext.publishFixedWatchReply(send.out, send.text)
	}
}

// enqueueWatchBatchTx persists one already-classified hit. A batch that has
// reached its deadline closes before the new event is assigned to the next one.
// fixedReply is the prepared direct send of a fixed auto-reply rule, else nil.
func (sp *Super) enqueueWatchBatchTx(tx *sql.Tx, res *ingressEvalResult, staged map[string]*Thread,
	rule *ExtWatchRule, ev IngressEvent, summary string, latencyMs int64, effectiveMode string,
	fixedReply *OutboxItem, now time.Time, convSnapshot map[string]bool, batchCtx map[string]*ContextWindow) error {
	quiet, maxWait, ok := watchBatchTiming(rule)
	if !ok {
		return fmt.Errorf("watch %s is not eligible for quiet batching", rule.ID)
	}
	scope := watchBatchScopeKey(rule, effectiveMode, ev)
	batch, err := getActiveWatchBatchTx(tx, rule.ID, scope)
	if err != nil {
		return err
	}
	if batch != nil && !now.Before(batch.DueAt) {
		if err := sp.flushWatchBatchTx(tx, res, staged, batch, rule, now, batch.flushReason(now), convSnapshot, batchCtx); err != nil {
			return err
		}
		batch = nil
	}
	if batch == nil {
		id, err := newWatchBatchID()
		if err != nil {
			return err
		}
		targetThread := rule.TargetThread
		if targetThread == "" {
			targetThread = mainThread
		}
		batch = &watchBatchRecord{
			ID: id, RuleID: rule.ID, ScopeKey: scope, ConvID: watchBatchConvID(ev),
			TargetThread: targetThread, Target: rule.Target, ReplyMode: effectiveMode,
			NoAIFooter: !parseWatchSemanticConfig(rule.Semantic).includeAIFooter(),
			Rule:       *rule, OpenedAt: now, LastAt: now, Quiet: quiet, MaxWait: maxWait,
			Status: watchBatchStatusCollecting, UpdatedAt: now,
		}
		batch.DueAt = watchBatchDue(now, now, quiet, maxWait)
		if err := insertWatchBatchTx(tx, batch); err != nil {
			return err
		}
	}
	if err := insertWatchBatchItemTx(tx, batch.ID, rule.ID, ev, summary, fixedReply); err != nil {
		return err
	}
	if err := updateWatchHitMetadataTx(tx, rule.ID, ev.MsgKey, latencyMs, summary, ev, now); err != nil {
		return err
	}
	batch.LastAt = now
	batch.DueAt = watchBatchDue(batch.OpenedAt, now, batch.Quiet, batch.MaxWait)
	batch.UpdatedAt = now
	if err := updateWatchBatchProgressTx(tx, batch); err != nil {
		return err
	}
	return nil
}

func (sp *Super) watchBatchConversationAllowedLocked(b *watchBatchRecord, latest IngressEvent, snapshot map[string]bool) bool {
	probe := &Trigger{At: b.UpdatedAt, WatchReplyMode: b.ReplyMode}
	attachWatchOrigin(probe, latest)
	if probe.WatchOriginSource != larkSource {
		return true
	}
	_, ok := sp.larkDeliveryLockedWithSnapshot(probe, snapshot)
	return ok
}

// flushWatchBatchTx turns a whole batch into a single reply action, whatever
// the rule's execution mode: one model wake, one fixed direct send, or one
// fixed draft. current is the live rule whose reply quota applies. The caller
// commits, then applies res and publishes res.fixedSends.
func (sp *Super) flushWatchBatchTx(tx *sql.Tx, res *ingressEvalResult, staged map[string]*Thread,
	b *watchBatchRecord, current *ExtWatchRule, now time.Time, reason string, convSnapshot map[string]bool, batchCtx map[string]*ContextWindow) error {
	items, err := loadWatchBatchItemsTx(tx, b.ID)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return finishWatchBatchTx(tx, b.ID, watchBatchStatusDone, "", reason, now)
	}
	// Items are in event-time order, so the reply anchors on the message sent
	// last, not on the verdict that happened to finish last.
	latestItem := items[len(items)-1]
	latest := latestItem.Event
	if !sp.watchBatchConversationAllowedLocked(b, latest, convSnapshot) {
		log.Printf("watch batch %s: source conversation unavailable; blocking %d messages", b.ID, len(items))
		return finishWatchBatchTx(tx, b.ID, watchBatchStatusBlocked, "", reason, now)
	}
	keys := make([]string, len(items))
	for i, item := range items {
		keys[i] = item.MsgKey
	}
	rule := b.Rule
	if !rule.IncludeSelf {
		var kept []watchBatchItem
		var staleKeys []string
		for _, item := range items {
			if sp.isIngressEventSelfRepliedLocked(tx, item.Event) {
				staleKeys = append(staleKeys, item.MsgKey)
				continue
			}
			kept = append(kept, item)
		}
		if len(staleKeys) > 0 {
			if err := markWatchHitsSelfRepliedTx(tx, rule.ID, staleKeys...); err != nil {
				return err
			}
			if len(kept) == 0 {
				if err := finishWatchBatchTx(tx, b.ID, watchBatchStatusCancelled, "", watchBatchCancelSelfReplied, now); err != nil {
					return err
				}
				return clearWatchBatchItemContentTx(tx, b.ID)
			}
			if err := deleteWatchBatchItemsTx(tx, b.ID, staleKeys...); err != nil {
				return err
			}
			items = kept
			latestItem = items[len(items)-1]
			latest = latestItem.Event
			keys = make([]string, len(items))
			for i, item := range items {
				keys[i] = item.MsgKey
			}
		}
	}
	note, err := watchQuotaExceededTx(tx, current, now)
	if err != nil {
		return err
	}
	status, triggerID := watchBatchStatusDone, ""
	cfg := parseWatchSemanticConfig(rule.Semantic)
	switch {
	case note != "":
		status = watchBatchStatusQuota
		if err := markWatchQuotaExceededTx(tx, rule.ID, note, keys...); err != nil {
			return err
		}
		// The batch's first hit consumed a once rule; nothing was answered, so
		// give the rule back.
		if current.Once && !current.Enabled {
			cp := current.clone()
			cp.Enabled = true
			cp.UpdatedAt = now
			if err := writeWatchRule(tx, cp); err != nil {
				return err
			}
			if res.ruleUpdates == nil {
				res.ruleUpdates = map[string]*ExtWatchRule{}
			}
			res.ruleUpdates[cp.ID] = cp
		}
	case latestItem.FixedReply != nil:
		if err := putOut(tx, latestItem.FixedReply); err != nil {
			return err
		}
		res.fixedSends = append(res.fixedSends, watchFixedSend{out: latestItem.FixedReply, text: cfg.FixedReply})
	case cfg.isFixedReply():
		entry := sp.buildFixedReplyDraftEntryLocked(rule, latest, cfg, fmt.Sprintf("连发 %d 条合并为一次回复", len(items)), now)
		if err := writeStateSeq(tx, sp.st.Seq); err != nil {
			return err
		}
		if err := writeEntry(tx, entry); err != nil {
			return err
		}
		res.entries = append(res.entries, entry)
		res.notices = append(res.notices, buildFixedReplyDraftNotice(rule, latest, entry, cfg))
	default:
		trig, err := sp.flushWatchBatchTriggerTx(tx, staged, b, items, now, batchCtx[b.ID])
		if err != nil {
			return err
		}
		res.triggers = append(res.triggers, trig)
		triggerID = trig.ID
	}
	if err := finishWatchBatchTx(tx, b.ID, status, triggerID, reason, now); err != nil {
		return err
	}
	return clearWatchBatchItemContentTx(tx, b.ID)
}

func (sp *Super) flushWatchBatchTriggerTx(tx *sql.Tx, staged map[string]*Thread, b *watchBatchRecord, items []watchBatchItem, now time.Time, ctxWin *ContextWindow) (*Trigger, error) {
	rule := b.Rule
	latest := items[len(items)-1].Event
	prompt := snapshotWatchPrompt(rule)
	var filteredCtx *ContextWindow
	if ctxWin != nil {
		finalExcludes := make([]string, 0, len(items)*2)
		for _, item := range items {
			if item.Event.MsgID != "" {
				finalExcludes = append(finalExcludes, item.Event.MsgID)
			}
			if qid := ingressEventQuoteMsgID(item.Event); qid != "" {
				finalExcludes = append(finalExcludes, qid)
			}
		}
		filtered, err := filterWatchContextTx(tx, sp.extStore(), firstNonEmpty(b.ConvID, latest.ConvID), now, ctxWin, finalExcludes)
		if err != nil {
			return nil, err
		}
		filteredCtx = filtered
		prompt.Context = formatWatchContextBlock(filtered, latest.Topic != "" && latest.Topic != latest.MsgID)
	}
	text := prompt.formatBatch(rule.ID, b.ReplyMode, items)
	trig, th := sp.prepareTriggerLocked(watchSource, b.TargetThread, rule.ID, text,
		"watch-batch:"+b.ID, b.Target, rule.ID)
	if trig == nil {
		return nil, fmt.Errorf("watch batch %s: trigger idempotency key already exists", b.ID)
	}
	trig.Immediate = true
	applyTriggerContextWindow(trig, filteredCtx)
	attachWatchOrigin(trig, latest)
	if latest.Channel == larkxID {
		trig.LarkImages, trig.LarkFiles = collectWatchBatchAttachments(items)
		trig.LarkMediaRefs = collectWatchBatchMediaRefs(items, len(trig.LarkImages)+len(trig.LarkFiles))
	}
	trig.WatchRuleID = rule.ID
	trig.WatchMsgKey = latest.MsgKey
	trig.WatchReplyMode = b.ReplyMode
	trig.WatchNoAIFooter = b.NoAIFooter
	trig.WatchBatchID = b.ID
	trig.WatchPrompt = &prompt
	for _, item := range items {
		ev := item.Event
		trig.WatchBatchMsgs = append(trig.WatchBatchMsgs, WatchBatchMsgRef{
			MsgKey:      ev.MsgKey,
			MsgID:       ev.MsgID,
			RootID:      ev.RootID,
			Topic:       ev.Topic,
			Channel:     ev.Channel,
			Chat:        ev.Chat,
			ChatName:    ev.ChatName,
			ChatKind:    ev.ChatKind,
			Sender:      ev.Sender,
			SenderName:  ev.SenderName,
			Thread:      ev.Thread,
			InboxHref:   ev.InboxHref,
			Summary:     item.Summary,
			Quote:       ev.Quote,
			Body:        ingressEventBody(ev),
			Unsupported: slices.Clone(ev.Unsupported),
			Images:      slices.Clone(ev.Images),
			Files:       slices.Clone(ev.Files),
			MediaRefs:   slices.Clone(ev.MediaRefs),
			At:          ev.At,
		})
	}
	sp.stageTriggerThreadLocked(staged, trig, th)
	if err := writeStateSeq(tx, sp.st.Seq); err != nil {
		return nil, err
	}
	if err := writeTrigger(tx, trig); err != nil {
		return nil, err
	}
	for _, item := range items {
		if err := setWatchHitTrigger(tx, rule.ID, item.MsgKey, trig.ID); err != nil {
			return nil, err
		}
	}
	return trig, nil
}

const watchBatchMaxAttachments = 8

func collectWatchBatchAttachments(items []watchBatchItem) (images, files []string) {
	seen := map[string]bool{}
	total := 0
	for i := len(items) - 1; i >= 0 && total < watchBatchMaxAttachments; i-- {
		ev := items[i].Event
		for j := len(ev.Files) - 1; j >= 0 && total < watchBatchMaxAttachments; j-- {
			p := ev.Files[j]
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			files = append(files, p)
			total++
		}
		for j := len(ev.Images) - 1; j >= 0 && total < watchBatchMaxAttachments; j-- {
			p := ev.Images[j]
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			images = append(images, p)
			total++
		}
	}
	slices.Reverse(images)
	slices.Reverse(files)
	return images, files
}

func collectWatchBatchMediaRefs(items []watchBatchItem, already int) []extproto.MediaRef {
	if already >= watchBatchMaxAttachments {
		return nil
	}
	seen := map[larkMediaRefKey]bool{}
	var refs []extproto.MediaRef
	total := already
	for i := len(items) - 1; i >= 0 && total < watchBatchMaxAttachments; i-- {
		ev := items[i].Event
		for j := len(ev.MediaRefs) - 1; j >= 0 && total < watchBatchMaxAttachments; j-- {
			r := ev.MediaRefs[j]
			if r.MessageID == "" || r.Key == "" {
				continue
			}
			k := larkMediaRefKey{chatID: r.ChatID, msgID: r.MessageID, key: r.Key}
			if seen[k] {
				continue
			}
			seen[k] = true
			refs = append(refs, r)
			total++
		}
	}
	slices.Reverse(refs)
	return refs
}

// flushDueWatchBatches is driven by the independent deadline scheduler. Due
// work lives in SQLite, so a hub restart needs no in-memory timer reconstruction.
func (sp *Super) flushDueWatchBatches(now time.Time) (int, error) {
	return sp.flushDueWatchBatchesContext(context.Background(), now)
}

func (sp *Super) flushDueWatchBatchesContext(ctx context.Context, now time.Time) (int, error) {
	if sp == nil || sp.db == nil || sp.st == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dueRows, batchIDs, convs, err := sp.dueWatchBatchSnapshot(ctx, now)
	if err != nil {
		return 0, err
	}
	if len(batchIDs) == 0 {
		return 0, nil
	}
	snapshot := map[string]bool{}
	if sp.s != nil && sp.s.ext != nil && sp.s.ext.store != nil {
		for _, id := range convs {
			_, ok := sp.s.ext.store.conv(id)
			snapshot[id] = ok
		}
	}

	// Prefetch conversation context (and local batch item reads) outside sp.mu
	// and SQLite transactions under one shared 2.5s deadline so a slow or hung
	// extension degrades cleanly.
	var batchCtx map[string]*ContextWindow
	pctx, cancel := context.WithTimeout(ctx, contextLiveTimeout)
	var targets []watchBatchPrefetchTarget
	for _, r := range dueRows {
		if pctx.Err() != nil {
			break
		}
		target, err := sp.buildWatchBatchPrefetchTargetContext(pctx, r.id, r.convID, r.ruleJSON, now)
		if err != nil || target == nil {
			continue
		}
		if target.convID != "" {
			if _, ok := snapshot[target.convID]; !ok && sp.s != nil && sp.s.ext != nil && sp.s.ext.store != nil {
				_, exists := sp.s.ext.store.conv(target.convID)
				snapshot[target.convID] = exists
			}
		}
		targets = append(targets, *target)
	}
	if len(targets) > 0 && pctx.Err() == nil {
		var mu sync.Mutex
		var wg sync.WaitGroup
		sem := make(chan struct{}, 4)
		for _, target := range targets {
			if target.latest.Channel == larkxID && !snapshot[target.convID] {
				continue
			}
			wg.Add(1)
			go func(t watchBatchPrefetchTarget) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-pctx.Done():
					return
				}
				defer func() { <-sem }()
				if win := sp.prefetchWatchContext(pctx, t.latest, t.excludeIDs); win != nil {
					mu.Lock()
					if batchCtx == nil {
						batchCtx = map[string]*ContextWindow{}
					}
					batchCtx[t.batchID] = win
					mu.Unlock()
				}
			}(target)
		}
		wg.Wait()
	}
	cancel()

	sp.mu.Lock()
	prevSeq := sp.st.Seq
	tx, err := sp.db.Begin()
	if err != nil {
		sp.mu.Unlock()
		return 0, err
	}
	rollback := func() {
		_ = tx.Rollback()
		sp.st.Seq = prevSeq
	}
	// Restrict settlement strictly to the batch IDs snapshotted before prefetch:
	// a 51st batch sliding in after an earlier batch settled during the window
	// would lack a conversation snapshot and must wait for the next round.
	args := make([]any, 0, 2+len(batchIDs))
	args = append(args, watchBatchStatusCollecting, now.UnixMilli())
	for _, id := range batchIDs {
		args = append(args, id)
	}
	placeholders := "?" + strings.Repeat(",?", len(batchIDs)-1)
	rows, err := tx.Query(`SELECT `+watchBatchColumns+` FROM ext_watch_batches
		WHERE status=? AND due_at<=? AND id IN (`+placeholders+`) ORDER BY due_at,opened_at,rowid`,
		args...)
	if err != nil {
		rollback()
		sp.mu.Unlock()
		return 0, err
	}
	var batches []*watchBatchRecord
	for rows.Next() {
		b, err := scanWatchBatch(rows)
		if err != nil {
			rows.Close()
			rollback()
			sp.mu.Unlock()
			return 0, err
		}
		batches = append(batches, b)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		rollback()
		sp.mu.Unlock()
		return 0, err
	}
	if err := rows.Close(); err != nil {
		rollback()
		sp.mu.Unlock()
		return 0, err
	}
	if len(batches) == 0 {
		rollback()
		sp.mu.Unlock()
		return 0, nil
	}
	res := ingressEvalResult{}
	staged := map[string]*Thread{}
	for _, b := range batches {
		if b.Status != watchBatchStatusCollecting || b.DueAt.After(now) {
			continue
		}
		_, current := sp.watchByIDLocked(b.RuleID)
		cancelReason, cancelReplyKind := "", ""
		// A one-shot rule disables itself in the same transaction that accepts
		// its first hit. Only a later explicit disable cancels this batch.
		onceConsumed := current != nil && !current.Enabled && current.Once && b.Rule.Once
		switch {
		case watchRuleExpiryPassed(current, now):
			cancelReason, cancelReplyKind = watchBatchCancelExpired, watchReplyCancelledExpired
		case current == nil || (!current.Enabled && !onceConsumed):
			cancelReason, cancelReplyKind = watchBatchCancelDisabled, watchReplyCancelledDisabled
		case watchBatchExecutionPolicyChanged(current, &b.Rule):
			cancelReason, cancelReplyKind = watchBatchCancelExecutionChanged, watchReplyCancelledChanged
		}
		if cancelReason != "" {
			if err := cancelPendingWatchBatchesTx(tx, b.RuleID, cancelReason, cancelReplyKind, now); err != nil {
				rollback()
				sp.mu.Unlock()
				return 0, err
			}
			continue
		}
		if err := sp.flushWatchBatchTx(tx, &res, staged, b, current, now, b.flushReason(now), snapshot, batchCtx); err != nil {
			rollback()
			sp.mu.Unlock()
			return 0, err
		}
	}
	if err := persistStagedThreads(tx, staged); err != nil {
		rollback()
		sp.mu.Unlock()
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		_ = tx.Rollback()
		sp.st.Seq = prevSeq
		sp.mu.Unlock()
		return 0, err
	}
	prefetchIDs := collectPendingLarkMediaTriggerIDsLocked(res.triggers)
	wake, notify, _ := sp.applyIngressEvalLocked(res, staged)
	sp.mu.Unlock()
	for _, trigID := range prefetchIDs {
		go sp.prefetchTriggerMedia(trigID)
	}
	sp.publishWatchFixedSends(res.fixedSends)
	sp.dispatchIngressPostUnlock(wake, notify, nil)
	return len(res.triggers) + len(res.entries) + len(res.fixedSends), nil
}
