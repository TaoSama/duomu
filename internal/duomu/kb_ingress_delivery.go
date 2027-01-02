package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const kbIngressBatchSize = 12
const kbIngressPagesPerTick = 4
const kbIngressMaxRows = 20000
const kbIngressMaxBytes = 32 << 20
const kbIngressPauseKey = "kb_source_delivery_paused"
const kbIngressGapKey = "kb_source_delivery_gaps"
const kbIngressPruneEvery = time.Minute

// kbIngressUndeliverable matches deliveries that expired or whose inbox message
// is gone. Both branches can use an index: the digest test is a range
// (greater than empty), which a not-equal test is not.
const kbIngressUndeliverable = `expires_at<=? OR (inbox_digest>'' AND NOT EXISTS(
	SELECT 1 FROM ext_msgs WHERE conv=kb_source_delivery.ref AND id=kb_source_delivery.locator))`

var errKBIngressFull = errors.New("知识库来源投递已积压，等运行电脑上线后重试")

const kbIngressDeliverySchema = `
CREATE TABLE IF NOT EXISTS kb_source_delivery (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	source TEXT NOT NULL,
	ref TEXT NOT NULL,
	locator TEXT NOT NULL,
	event TEXT NOT NULL,
	inbox_digest TEXT NOT NULL DEFAULT '',
	payload_bytes INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	UNIQUE(source, ref, locator)
);
CREATE TABLE IF NOT EXISTS kb_source_permit (
	source TEXT NOT NULL,
	ref TEXT NOT NULL,
	locator TEXT NOT NULL,
	expires_at INTEGER NOT NULL,
	PRIMARY KEY(source, ref, locator)
);
CREATE INDEX IF NOT EXISTS kb_source_delivery_expires ON kb_source_delivery(expires_at);
CREATE INDEX IF NOT EXISTS kb_source_delivery_digest ON kb_source_delivery(inbox_digest);
CREATE INDEX IF NOT EXISTS kb_source_permit_expires ON kb_source_permit(expires_at);
`

type kbIngressDelivery struct {
	Seq   int64   `json:"seq"`
	Event kbEvent `json:"event"`
}

// stageIngress runs in the inbox transaction. Retained messages have a stable
// source reference, so the bounded payload spool is used only for content
// the inbox would otherwise discard.
func (p *kbPlacement) stageIngress(tx *sql.Tx, event kbEvent, rules kbRules) error {
	decision := newKBSelection(rules).Evaluate(event)
	if !decision.Store || event.MsgID == "" || event.Ref == "" {
		return nil
	}
	event.Text = truncateUTF8Bytes(event.Text, kbArchiveDocMaxBytes)
	digest, err := kbRetainedInboxDigest(tx, event)
	if err != nil {
		return err
	}
	if digest != "" {
		event.Text, event.View = "", nil
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if len(payload) > 1<<20 {
		event.View = nil
		payload, err = json.Marshal(event)
		if err != nil {
			return err
		}
	}
	now := time.Now()
	var duplicate bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM kb_source_permit
		WHERE source=? AND ref=? AND locator=? AND expires_at>?
		UNION ALL SELECT 1 FROM kb_source_delivery WHERE source=? AND ref=? AND locator=?)`,
		event.Source, event.Ref, event.MsgID, now.Unix(), event.Source, event.Ref, event.MsgID).Scan(&duplicate); err != nil || duplicate {
		return err
	}
	payloadBytes := 0
	if digest == "" {
		payloadBytes = len(payload)
		var paused bool
		var count, size int
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM kv WHERE k=?), count(*), COALESCE(sum(payload_bytes),0)
			FROM kb_source_delivery WHERE inbox_digest='' AND expires_at>?`,
			kbIngressPauseKey, now.Unix()).Scan(&paused, &count, &size); err != nil {
			return err
		}
		if paused || count >= kbIngressMaxRows || size+payloadBytes > kbIngressMaxBytes {
			if _, err := tx.Exec("INSERT OR IGNORE INTO kv(k,v) VALUES(?, '1')", kbIngressPauseKey); err != nil {
				return err
			}
			return addKBIngressGaps(tx, 1)
		}
	}
	days := decision.Days
	if days <= 0 {
		days = rules.Retention.TextDays
	}
	if days <= 0 {
		days = kbDefaultTextDays
	}
	expiry := now.AddDate(0, 0, days).Unix()
	if _, err := tx.Exec(`INSERT INTO kb_source_permit(source,ref,locator,expires_at) VALUES (?,?,?,?)
		ON CONFLICT(source,ref,locator) DO UPDATE SET expires_at=excluded.expires_at`, event.Source, event.Ref, event.MsgID, expiry); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO kb_source_delivery(source,ref,locator,event,inbox_digest,payload_bytes,expires_at) VALUES (?,?,?,?,?,?,?)`,
		event.Source, event.Ref, event.MsgID, string(payload), digest, payloadBytes, expiry)
	return err
}

func kbRetainedInboxDigest(tx *sql.Tx, event kbEvent) (string, error) {
	var raw string
	err := tx.QueryRow("SELECT data FROM ext_msgs WHERE conv=? AND id=?", event.Ref, event.MsgID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var msg InboxMsg
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		return "", err
	}
	archived, err := kbIngressContentDigest(event.Text, event.View)
	if err != nil {
		return "", err
	}
	retained, err := kbIngressContentDigest(truncateUTF8Bytes(msg.Text, kbArchiveDocMaxBytes), msg.View)
	if err != nil || archived != retained {
		return "", err
	}
	return retained, nil
}

func kbIngressContentDigest(text string, view any) (string, error) {
	body, err := json.Marshal(view)
	if err != nil {
		return "", err
	}
	return kbHash(text, string(body)), nil
}

func (p *kbPlacement) sourcePermitted(source, ref, locator string) (bool, error) {
	var allowed bool
	err := p.host.currentSuper().db.QueryRow(`SELECT EXISTS(SELECT 1 FROM kb_source_permit WHERE source=? AND ref=? AND locator=? AND expires_at>?)`,
		source, ref, locator, time.Now().Unix()).Scan(&allowed)
	return allowed, err
}

func (p *kbPlacement) ingressPage(ctx context.Context) ([]kbIngressDelivery, error) {
	tx, err := p.host.currentSuper().db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	var ceiling any
	if recovery := p.record.Recovery; recovery != nil {
		ceiling = recovery.Through
		// Read the gap counter and page from the same snapshot. Never cross an
		// expired item before the retention worker records it as a gap.
		var gaps int64
		var expired bool
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT v FROM kv WHERE k=?),0),
   EXISTS(SELECT 1 FROM kb_source_delivery WHERE seq<=? AND expires_at<=?)`,
			kbIngressGapKey, recovery.Through, now).Scan(&gaps, &expired); err != nil {
			return nil, err
		}
		if expired || gaps != recovery.GapBaseline {
			return nil, nil
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT d.seq,d.event,d.inbox_digest,m.data FROM kb_source_delivery d
		LEFT JOIN ext_msgs m ON d.inbox_digest<>'' AND m.conv=d.ref AND m.id=d.locator
		WHERE d.expires_at>? AND (? IS NULL OR d.seq<=?) ORDER BY d.seq LIMIT ?`, now, ceiling, ceiling, kbIngressBatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batch []kbIngressDelivery
	var missing []any
	for rows.Next() {
		var item kbIngressDelivery
		var raw, digest string
		var msgData sql.NullString
		if err := rows.Scan(&item.Seq, &raw, &digest, &msgData); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &item.Event); err != nil {
			return nil, err
		}
		if digest != "" {
			var msg InboxMsg
			var actual string
			if msgData.Valid {
				if err := json.Unmarshal([]byte(msgData.String), &msg); err != nil {
					return nil, err
				}
				item.Event.Text = truncateUTF8Bytes(msg.Text, kbArchiveDocMaxBytes)
				item.Event.View = msg.View
				actual, err = kbIngressContentDigest(item.Event.Text, item.Event.View)
				if err != nil {
					return nil, err
				}
			}
			if actual != digest {
				missing = append(missing, item.Seq)
				continue
			}
			if len(msgData.String) > 1<<20 {
				item.Event.View = nil
			}
		}
		batch = append(batch, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(missing) != 0 {
		if _, err := tx.ExecContext(ctx, "DELETE FROM kb_source_permit WHERE (source,ref,locator) IN (SELECT source,ref,locator FROM kb_source_delivery WHERE seq IN ("+placeholders(len(missing))+"))", missing...); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM kb_source_delivery WHERE seq IN ("+placeholders(len(missing))+")", missing...); err != nil {
			return nil, err
		}
		if p.record.Recovery != nil {
			batch = nil
		}
		if err := addKBIngressGaps(tx, int64(len(missing))); err != nil {
			return nil, err
		}
	}
	return batch, tx.Commit()
}

func (p *kbPlacement) deliverIngress(ctx context.Context) error {
	// A forget request must exclude delivery without delaying the next lease renewal.
	if !p.ingressMu.TryLock() {
		return nil
	}
	defer p.ingressMu.Unlock()
	for range kbIngressPagesPerTick {
		batch, err := p.ingressPage(ctx)
		if err != nil || len(batch) == 0 {
			return err
		}
		if err := p.deliverIngressBatch(ctx, batch); err != nil {
			return err
		}
		if len(batch) < kbIngressBatchSize {
			break
		}
	}
	return nil
}

func (p *kbPlacement) deliverIngressBatch(ctx context.Context, batch []kbIngressDelivery) error {
	var ack int64
	var err error
	if p.record.Machine == "" {
		ack, err = p.local.ingest(p.record.Epoch, batch)
	} else {
		err = p.nodeControl(ctx, p.record.Machine, "ingress", p.record.Epoch, batch, &ack)
	}
	if err != nil {
		return err
	}
	if ack != batch[len(batch)-1].Seq {
		return fmt.Errorf("unexpected delivery acknowledgement %d", ack)
	}
	seqs := make([]any, len(batch))
	for i, item := range batch {
		seqs[i] = item.Seq
	}
	_, err = p.host.currentSuper().db.ExecContext(ctx, "DELETE FROM kb_source_delivery WHERE seq IN ("+placeholders(len(seqs))+")", seqs...)
	return err
}

func (e *kbEngine) acceptIngress(batch []kbIngressDelivery) (int64, error) {
	if len(batch) > kbIngressBatchSize {
		return 0, errKBIngressFull
	}
	tx, err := e.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var cursor int64
	err = tx.QueryRow(`SELECT CAST(v AS INTEGER) FROM kv WHERE k='kb_source_cursor'`).Scan(&cursor)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	var ack int64
	for _, item := range batch {
		if item.Seq <= ack {
			return 0, errKBSourceReply
		}
		ack = item.Seq
		if ack <= cursor {
			continue
		}
		ev := item.Event
		raw, err := json.Marshal(ev)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_outbox(event_id,source,ref,payload_json,status,attempt,next_at,created_at)
			VALUES(?,?,?,?,'pending',0,0,?)`, ev.Source+":"+ev.Ref+":"+ev.MsgID, ev.Source, ev.Ref, string(raw), time.Now().Unix()); err != nil {
			return 0, err
		}
	}
	if ack > cursor {
		if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES('kb_source_cursor',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, ack); err != nil {
			return 0, err
		}
	}
	return ack, tx.Commit()
}

func addKBIngressGaps(tx *sql.Tx, count int64) error {
	_, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?)
		ON CONFLICT(k) DO UPDATE SET v=CAST(v AS INTEGER)+excluded.v`, kbIngressGapKey, count)
	return err
}

func (p *kbPlacement) pruneIngress(ctx context.Context) error {
	tx, err := p.host.currentSuper().db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, `DELETE FROM kb_source_permit WHERE (source,ref,locator) IN
		(SELECT source,ref,locator FROM kb_source_delivery WHERE `+kbIngressUndeliverable+`)`, now); err != nil {
		return err
	}
	expired, err := tx.ExecContext(ctx, "DELETE FROM kb_source_delivery WHERE "+kbIngressUndeliverable, now)
	if err != nil {
		return err
	}
	count, err := expired.RowsAffected()
	if err != nil {
		return err
	}
	if count > 0 {
		if err := addKBIngressGaps(tx, count); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM kv WHERE k=? AND NOT EXISTS(SELECT 1 FROM kb_source_delivery WHERE inbox_digest='')", kbIngressPauseKey); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM kb_source_permit WHERE expires_at<=?", now); err != nil {
		return err
	}
	return tx.Commit()
}

func (p *kbPlacement) sourceGaps() int64 {
	var count int64
	err := p.host.currentSuper().db.QueryRow("SELECT CAST(v AS INTEGER) FROM kv WHERE k=?", kbIngressGapKey).Scan(&count)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		p.log("source gap counter", err)
	}
	return count
}

func ensureKBIngressDeliverySchema(db *sql.DB) error {
	_, err := db.Exec(kbIngressDeliverySchema)
	return err
}
