package duomu

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"time"
)

type kbProjectRefreshCursor struct {
	set       bool
	relevance int
	updatedAt int64
	objectID  string
}

// kbIngest is the deterministic, model-free pipeline. Every public entry
// point short-circuits while the experiment is off and never propagates an
// error to the originating transaction: a KB fault must not break the inbox.
type kbIngest struct {
	engine           *kbEngine
	refreshMu        sync.Mutex
	refreshCursor    kbProjectRefreshCursor
	refreshLoggedErr map[string]string
	refreshPassSeen  map[string]struct{}
}

const (
	// kbOutboxMaxAttempts bounds retries for one outbox row. Once exhausted
	// the row becomes a visible dead letter instead of silently dropping the
	// event or starving the queue forever.
	kbOutboxMaxAttempts = 8
	kbOutboxBackoff     = 30 * time.Second
	// kbAggregateMaxBytes bounds the rebuilt per-conversation search body.
	kbAggregateMaxBytes = 64 << 10
)

// Outbox lifecycle states. Only "stored" rows (and legacy "done" rows from
// earlier builds) may feed aggregate indexes and materialized files: a row
// the collection rules blocked ("skipped"), a dead letter ("failed") or a
// retention-purged generation ("expired") can never leak into the archive.
const (
	kbOutboxPending = "pending"
	kbOutboxStored  = "stored"
	kbOutboxSkipped = "skipped"
	kbOutboxFailed  = "failed"
	kbOutboxExpired = "expired"
	// kbOutboxLegacyDone is the terminal state written by earlier builds; it
	// meant "archived", so rebuild queries treat it identically to stored.
	kbOutboxLegacyDone = "done"
)

// kbProcessOutcome tells the drain how to settle one outbox row.
type kbProcessOutcome int

const (
	kbOutcomeRetry kbProcessOutcome = iota
	kbOutcomeStored
	kbOutcomeSkipped
	kbOutcomeFailed
)

// enqueue parks one normalized event. event_id is unique per external event,
// so redelivered events collapse instead of duplicating; line-level
// idempotency is enforced again by receipts when the row is processed.
func (in *kbIngest) enqueue(ev kbEvent) error {
	if in == nil || in.engine == nil || !in.engine.isOn() {
		return nil
	}
	if ev.Source == "" || ev.Ref == "" || ev.MsgID == "" {
		return nil
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return nil
	}
	eventID := ev.Source + ":" + ev.Ref + ":" + ev.MsgID
	_, err = in.engine.db.Exec(`INSERT OR IGNORE INTO kb_outbox(event_id,source,ref,payload_json,status,attempt,next_at,created_at)
		VALUES(?,?,?,?,'pending',0,0,?)`, eventID, ev.Source, ev.Ref, string(payload), time.Now().Unix())
	if err != nil {
		log.Printf("knowledge-base: enqueue failed (origin unaffected): %v", err)
	}
	return nil
}

// drainDue processes pending outbox events whose backoff has elapsed. The
// due-time filter and created_at ordering give every row a fair turn instead
// of letting a fixed set of poison rows occupy every batch.
func (in *kbIngest) drainDue(ctx context.Context, limit int) error {
	if in == nil || in.engine == nil || !in.engine.isOn() {
		return nil
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	now := time.Now().Unix()
	rows, err := in.engine.db.Query(`SELECT event_id,payload_json FROM kb_outbox
		WHERE status=? AND next_at<=? ORDER BY created_at LIMIT ?`, kbOutboxPending, now, limit)
	if err != nil {
		return err
	}
	type pending struct {
		id      string
		payload string
	}
	var items []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.id, &p.payload); err != nil {
			rows.Close()
			return err
		}
		items = append(items, p)
	}
	rows.Close()
	for _, item := range items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		outcome, err := in.process(item.id, item.payload)
		switch outcome {
		case kbOutcomeRetry:
			in.markAttempt(item.id, true, err)
		case kbOutcomeFailed:
			in.markTerminal(item.id, kbOutboxFailed, err)
		case kbOutcomeSkipped:
			in.markTerminal(item.id, kbOutboxSkipped, nil)
		case kbOutcomeStored:
			in.markTerminal(item.id, kbOutboxStored, nil)
		}
	}
	return nil
}

func (in *kbIngest) process(eventID, payload string) (kbProcessOutcome, error) {
	var ev kbEvent
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		// A corrupt payload can never become valid: terminal dead letter.
		return kbOutcomeFailed, err
	}
	rules := in.currentRules()
	sel := newKBSelection(rules)
	decision := sel.Evaluate(ev)
	if ev.IsDoc {
		decision = sel.EvaluateDoc(ev)
	}
	if !decision.Store {
		return kbOutcomeSkipped, nil
	}

	lineHash := kbHash(ev.Source, ev.Ref, ev.MsgID, ev.Text)
	bodyHash := kbHash(ev.Text)
	store := &kbObjectStore{db: in.engine.db}
	rawObjectID := kbObjectIDFor(ev)
	objectID, err := in.currentObjectID(rawObjectID)
	if err != nil {
		return kbOutcomeRetry, err
	}
	rel := in.relPath(ev)
	var primary *kbObject
	if objectID != rawObjectID {
		primary, err = store.get(objectID)
		if err != nil {
			return kbOutcomeRetry, err
		}
		rel = primary.Path
	}
	seen, err := store.hasReceipt(ev.Source, ev.Ref, lineHash)
	if err != nil {
		// A transient database error must retry, never terminal-fail the row.
		return kbOutcomeRetry, err
	}
	if seen {
		// Replay keeps the pipeline idempotent, but a previous attempt may have
		// crashed between the DB commit and the file write, or a later write
		// failed against an older generation still on disk. Compare the actual
		// materialized content with the stored generation and rebuild instead
		// of trusting mere file existence.
		if err := in.ensureObjectFileCurrent(objectID); err != nil {
			return kbOutcomeRetry, err
		}
		return kbOutcomeStored, nil
	}

	now := in.engine.clock().Unix()
	kind := kbKindChat
	if ev.IsDoc {
		kind = kbKindDoc
	}
	title := kbTitle(ev)
	if primary != nil {
		kind, title = primary.Kind, primary.Title
	}
	obj := &kbObject{
		ID: objectID, Kind: kind, Path: rel, Title: title,
		Status: kbObjectActive, LastSeenAt: now, UpdatedAt: now,
		InputHash: lineHash, ExpireAt: in.expireAt(decision, now),
	}

	// Precompute HMAC handle hash before starting the SQLite transaction.
	var personHandleHash string
	if kind == kbKindChat && kbEligiblePersonEvent(ev) {
		h, hErr := in.engine.store.hashHandle(ev.Source, strings.TrimSpace(ev.SenderID))
		if hErr != nil {
			log.Printf("knowledge-base: hash sender handle: %v", hErr)
		} else {
			personHandleHash = h
		}
	}

	// One transaction covers object, receipt, provenance and both FTS docs,
	// so a crash can never leave a receipt without its index or an object
	// without the idempotency record.
	tx, err := in.engine.db.Begin()
	if err != nil {
		return kbOutcomeRetry, err
	}
	defer tx.Rollback()
	if err := store.upsertFromIngestTx(tx, obj); err != nil {
		return kbOutcomeRetry, err
	}
	inserted, err := store.addReceiptTx(tx, kbReceipt{
		Source: ev.Source, Ref: ev.Ref, ObjectID: objectID, Path: rel,
		LineHash: lineHash, BodyHash: bodyHash, RuleSet: decision.Rule, TS: now,
	})
	if err != nil {
		return kbOutcomeRetry, err
	}
	if !inserted {
		// A concurrent drain already archived this line; commit nothing.
		return kbOutcomeStored, nil
	}
	if err := store.addProvenanceTx(tx, objectID, ev.Source, ev.Ref, ev.MsgID, now); err != nil {
		return kbOutcomeRetry, err
	}
	// Mark this outbox row stored inside the same transaction, before the
	// aggregate rebuild: the row must already count as archived when the
	// aggregate and file materializations read the stored set. A rollback
	// leaves it pending, so the status can never lead the data.
	if _, err := tx.Exec(`UPDATE kb_outbox SET status=?, next_at=0 WHERE event_id=?`, kbOutboxStored, eventID); err != nil {
		return kbOutcomeRetry, err
	}
	if err := in.indexObjectTx(tx, obj, ev); err != nil {
		return kbOutcomeRetry, err
	}
	var ingestPersonID string
	if personHandleHash != "" {
		ingestPersonID, err = in.upsertIngestPersonTx(tx, ev, objectID, personHandleHash, now)
		if err != nil {
			return kbOutcomeRetry, err
		}
	}
	var ingestItemIDs []string
	if kind == kbKindChat {
		ingestItemIDs, err = in.upsertFeishuItemsTx(tx, ev, objectID, title, now, 0)
		if err != nil {
			return kbOutcomeRetry, err
		}
	}
	if err := tx.Commit(); err != nil {
		return kbOutcomeRetry, err
	}
	if ingestPersonID != "" {
		if err := in.engine.store.recordPersonHandle(ingestPersonID, ev.Source, personHandleHash); err != nil {
			log.Printf("knowledge-base: record ingest person handle %s: %v", ingestPersonID, err)
		}
		if err := in.writePersonSummary(ingestPersonID); err != nil {
			log.Printf("knowledge-base: write ingest person summary %s: %v", ingestPersonID, err)
		}
	}
	for _, itemID := range ingestItemIDs {
		if err := in.writeItemSummary(itemID); err != nil {
			log.Printf("knowledge-base: write ingest item summary %s: %v", itemID, err)
		}
	}

	// The file tree is a derived, rebuildable materialization. A write
	// failure is retryable: the database is already the source of truth and
	// the next pass rebuilds the same content idempotently. The row was
	// marked stored inside the committed transaction, so it must be moved
	// back to pending explicitly — otherwise the backoff would update a row
	// the drain never selects again and the stale file would live forever.
	if err := in.rebuildObjectFileForObject(objectID); err != nil {
		if resetErr := in.rollbackOutboxToPending(ev, lineHash); resetErr != nil {
			log.Printf("knowledge-base: requeue %s after file fault: %v", eventID, resetErr)
		}
		return kbOutcomeRetry, err
	}

	// Debounce chat compression: docs schedule immediately, while chats wait
	// until kbCompressBatchThreshold receipts accumulate or scheduleGeneration
	// observes kbCompressQuietWindow of silence.
	if obj.Kind == kbKindDoc || in.pendingReceiptsSinceCompress(objectID) >= kbCompressBatchThreshold {
		if err := in.enqueueJob(kbLaneCompress, objectID, obj.InputHash); err != nil {
			log.Printf("knowledge-base: enqueue compress job: %v", err)
		}
	}
	return kbOutcomeStored, nil
}

func (in *kbIngest) pendingReceiptsSinceCompress(objectID string) int {
	var count int
	err := in.engine.db.QueryRow(`SELECT count(*) FROM kb_receipts r
		WHERE r.object_id=? AND r.ts > COALESCE((
			SELECT MAX(j.updated_at) FROM kb_jobs j
			WHERE j.object_id=? AND j.lane='compress' AND j.status='done'), 0)`,
		objectID, objectID).Scan(&count)
	if err != nil {
		log.Printf("knowledge-base: count pending receipts for %s: %v", objectID, err)
		return 0
	}
	return count
}

// kbQuerier is the read side shared by *sql.DB and *sql.Tx.
type kbQuerier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// indexObjectTx writes one per-message search document plus the refreshed
// conversation aggregate inside the caller's transaction. Every message gets
// its own doc id, so older messages stay searchable after newer ones arrive.
// Raw material is private and never reaches the sanitized public index.
func (in *kbIngest) indexObjectTx(tx *sql.Tx, obj *kbObject, ev kbEvent) error {
	if err := upsertSearchDoc(tx, kbMessageDoc(obj, ev)); err != nil {
		return err
	}
	aggregate, err := in.aggregateDoc(tx, obj, ev)
	if err != nil {
		return err
	}
	return upsertSearchDoc(tx, aggregate)
}

func kbMessageDocID(obj *kbObject, ev kbEvent) string {
	return "kb:" + obj.Kind + ":" + obj.ID + ":m:" + kbHash(ev.MsgID, ev.Text)[:16]
}

func kbMessageDoc(obj *kbObject, ev kbEvent) searchDoc {
	return searchDoc{
		DocID: kbMessageDocID(obj, ev), Kind: searchKindKB, Title: obj.Title, Body: ev.Text,
		Meta: ev.Source + " · " + ev.Ref, RouteJSON: kbRouteJSON(obj, ev), TS: obj.UpdatedAt,
	}.withHash()
}

// storedOutboxClause is the filter that limits rebuilds to lines that
// actually passed the collection rules. Legacy "done" rows were written by
// builds whose stored state used that label.
const storedOutboxClause = `status IN ('` + kbOutboxStored + `','` + kbOutboxLegacyDone + `')`

// storedKBEventsForObject returns exactly the generations owned by the object.
// A source/ref may be split again after new messages arrive, so ownership is
// checked by the receipt's line hash rather than by the source/ref pair alone.
func storedKBEventsForObject(q kbQuerier, objectID string) ([]kbEvent, error) {
	receiptRows, err := q.Query(`SELECT source,ref,line_hash FROM kb_receipts WHERE object_id=?`, objectID)
	if err != nil {
		return nil, err
	}
	owned := map[kbReceiptKey]bool{}
	for receiptRows.Next() {
		var k kbReceiptKey
		if err := receiptRows.Scan(&k.Source, &k.Ref, &k.LineHash); err != nil {
			receiptRows.Close()
			return nil, err
		}
		owned[k] = true
	}
	receiptRows.Close()
	if err := receiptRows.Err(); err != nil {
		return nil, err
	}
	// Drive the lookup from the object's distinct source/ref pairs. Scanning
	// by status first visits every unrelated outbox row on a busy KB.
	rows, err := q.Query(`WITH owned_refs AS (
			SELECT DISTINCT source,ref FROM kb_receipts WHERE object_id=?
		)
		SELECT p.payload_json FROM owned_refs r
		JOIN kb_outbox p ON p.source=r.source AND p.ref=r.ref
		WHERE p.`+storedOutboxClause+` ORDER BY p.created_at, p.event_id`, objectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []kbEvent
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var stored kbEvent
		if err := json.Unmarshal([]byte(payload), &stored); err != nil {
			continue // a corrupt sibling row must not block indexing
		}
		key := kbReceiptKey{Source: stored.Source, Ref: stored.Ref, LineHash: kbHash(stored.Source, stored.Ref, stored.MsgID, stored.Text)}
		if owned[key] {
			events = append(events, stored)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

// aggregateDoc rebuilds the conversation-level search body from every stored
// outbox generation owned by the object, including generations folded in by a
// merge. It reads through the caller's querier: on the single-connection pool
// a second pool query inside an open transaction would deadlock.
func (in *kbIngest) aggregateDoc(q kbQuerier, obj *kbObject, ev kbEvent) (searchDoc, error) {
	events, err := storedKBEventsForObject(q, obj.ID)
	if err != nil {
		return searchDoc{}, err
	}
	lines := make([]string, 0, len(events))
	for _, stored := range events {
		lines = append(lines, strings.TrimSpace(stored.Text))
	}
	body := truncateUTF8Bytes(strings.Join(lines, "\n"), kbAggregateMaxBytes)
	return searchDoc{
		DocID:     "kb:" + obj.Kind + ":" + obj.ID,
		Kind:      searchKindKB,
		Title:     obj.Title,
		Body:      body,
		Meta:      ev.Source + " · " + ev.Ref,
		RouteJSON: kbRouteJSON(obj, ev),
		TS:        obj.UpdatedAt,
	}.withHash(), nil
}

// rebuildKBAggregateTx indexes an archive again from the lines it holds now and
// has it generated again. Callers that took lines away invalidate it first.
func (in *kbIngest) rebuildKBAggregateTx(tx *sql.Tx, obj *kbObject) error {
	if obj != nil && obj.Kind == kbKindTopic {
		_, _, err := kbRebuildTopicDerivedTx(context.Background(), tx, obj, in.engine.clock().Unix())
		return err
	}
	var ev kbEvent
	err := tx.QueryRow(`SELECT source,ref FROM kb_receipts WHERE object_id=? ORDER BY ts,source,ref LIMIT 1`, obj.ID).
		Scan(&ev.Source, &ev.Ref)
	if errors.Is(err, sql.ErrNoRows) {
		return in.reindexItemTx(tx, obj)
	}
	if err != nil {
		return err
	}
	doc, err := in.aggregateDoc(tx, obj, ev)
	if err != nil {
		return err
	}
	if err := upsertSearchDoc(tx, doc); err != nil {
		return err
	}
	return kbRestartGenerationTx(tx, obj)
}

func (in *kbIngest) expireAt(decision kbDecision, now int64) int64 {
	days := decision.Days
	if days <= 0 {
		days = in.currentRules().Retention.TextDays
	}
	if days <= 0 {
		return 0
	}
	return now + int64(days)*24*60*60
}

// markTerminal settles a row into one of the terminal states without touching
// its attempt counter.
func (in *kbIngest) markTerminal(id, status string, cause error) {
	if cause != nil {
		log.Printf("knowledge-base: outbox %s -> %s: %v", id, status, cause)
	}
	if _, err := in.engine.db.Exec(`UPDATE kb_outbox SET status=?, next_at=0 WHERE event_id=?`, status, id); err != nil {
		log.Printf("knowledge-base: mark %s: %v", status, err)
		return
	}
	if status == kbOutboxFailed {
		in.recordOutboxFailReason(id, kbClassifyOutboxError(cause))
	}
}

// markAttempt applies a bounded backoff; once the attempt cap is reached the
// row becomes a failed dead letter.
func (in *kbIngest) markAttempt(id string, retry bool, cause error) {
	log.Printf("knowledge-base: ingest %s failed (retry=%v): %v", id, retry, cause)
	var attempt int
	if err := in.engine.db.QueryRow(`SELECT attempt FROM kb_outbox WHERE event_id=?`, id).Scan(&attempt); err != nil {
		log.Printf("knowledge-base: read attempt: %v", err)
		return
	}
	if !retry || attempt+1 >= kbOutboxMaxAttempts {
		if _, err := in.engine.db.Exec(`UPDATE kb_outbox SET status=?, attempt=attempt+1, next_at=0 WHERE event_id=?`, kbOutboxFailed, id); err != nil {
			log.Printf("knowledge-base: dead-letter %s: %v", id, err)
			return
		}
		in.recordOutboxFailReason(id, kbClassifyOutboxError(cause))
		return
	}
	next := time.Now().Add(kbOutboxBackoff).Unix()
	if _, err := in.engine.db.Exec(`UPDATE kb_outbox SET attempt=attempt+1, next_at=? WHERE event_id=?`, next, id); err != nil {
		log.Printf("knowledge-base: mark attempt: %v", err)
	}
}

func (in *kbIngest) relPath(ev kbEvent) string {
	if ev.IsDoc {
		return "docs/" + kbSafeID(ev.Source) + "/" + kbSafeID(ev.Ref) + "/materials.md"
	}
	return "chats/" + kbSafeID(ev.Source) + "/" + kbSafeID(ev.Ref) + "/messages.md"
}

func (in *kbIngest) currentRules() kbRules {
	return in.engine.currentRules()
}

func (in *kbIngest) currentObjectID(id string) (string, error) {
	return kbCurrentObjectID(in.engine.db, id)
}

// kbCurrentObjectID follows live merge edges to the archive that owns new input.
func kbCurrentObjectID(q kbRowQuerier, id string) (string, error) {
	seen := map[string]bool{}
	for {
		if seen[id] {
			return "", errors.New("kb merge cycle detected")
		}
		seen[id] = true
		var primaryID string
		err := q.QueryRow(`SELECT primary_id FROM kb_merges WHERE merged_id=? AND split=0`, id).Scan(&primaryID)
		if errors.Is(err, sql.ErrNoRows) {
			return id, nil
		}
		if err != nil {
			return "", err
		}
		id = primaryID
	}
}

func kbObjectIDFor(ev kbEvent) string {
	return kbSafeID(ev.Source + "-" + ev.Ref)
}

func kbTitle(ev kbEvent) string {
	// Prefer the origin's human-readable conversation/document name so raw
	// archives never surface the internal protocol ref as their title.
	// Existing rows self-heal on the next ingest because upsert rewrites title.
	if name := strings.TrimSpace(ev.ChatName); name != "" {
		return clip(name, 80)
	}
	if ev.Ref != "" {
		return ev.Ref
	}
	return clip(ev.Text, 60)
}

func kbLineWithFallback(ev kbEvent, fallbackUnix int64) string {
	who := ev.Sender
	if ev.Mine {
		who = "me"
	}
	at := ev.At
	if at.IsZero() && fallbackUnix > 0 {
		at = time.Unix(fallbackUnix, 0)
	}
	text := strings.TrimSpace(ev.Text)
	if !at.IsZero() {
		return "- [" + at.Local().Format("2006-01-02 15:04") + "] " + who + ": " + text + "\n"
	}
	return "- " + who + ": " + text + "\n"
}

func kbRouteJSON(obj *kbObject, ev kbEvent) string {
	b, _ := json.Marshal(map[string]string{"kind": obj.Kind, "id": obj.ID, "source": ev.Source})
	return string(b)
}

func kbHash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}
