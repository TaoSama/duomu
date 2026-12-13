package collie

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const kbIngressBatchSize = 12
const kbIngressMaxRows = 20000
const kbIngressMaxBytes = 32 << 20
const kbIngressGapKey = "kb_source_delivery_gaps"

var errKBIngressFull = errors.New("知识库来源投递已积压，等运行电脑上线后重试")

const kbIngressDeliverySchema = `
CREATE TABLE IF NOT EXISTS kb_source_delivery (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	ref TEXT NOT NULL,
	locator TEXT NOT NULL,
	event TEXT NOT NULL,
	payload_bytes INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	UNIQUE(ref, locator)
);
CREATE TABLE IF NOT EXISTS kb_source_permit (
	ref TEXT NOT NULL,
	locator TEXT NOT NULL,
	expires_at INTEGER NOT NULL,
	PRIMARY KEY(ref, locator)
);
`

type kbIngressDelivery struct {
	Seq   int64   `json:"seq"`
	Event kbEvent `json:"event"`
}

// stageIngress participates in the inbox commit, keeping its durable source
// reference even when a message is not retained in ext_msgs.
func (p *kbPlacement) stageIngress(tx *sql.Tx, event kbEvent, rules kbRules) error {
	decision := newKBSelection(rules).Evaluate(event)
	if !decision.Store || event.MsgID == "" || event.Ref == "" {
		return nil
	}
	event.Text = truncateUTF8Bytes(event.Text, kbArchiveDocMaxBytes)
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
	var duplicate, queued, queuedBytes int
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM kb_source_permit WHERE ref=? AND locator=? AND expires_at>?),
		(SELECT count(*) FROM kb_source_delivery WHERE expires_at>?),
		(SELECT COALESCE(sum(payload_bytes),0) FROM kb_source_delivery WHERE expires_at>?)`,
		event.Ref, event.MsgID, now.Unix(), now.Unix(), now.Unix()).Scan(&duplicate, &queued, &queuedBytes); err != nil {
		return err
	}
	if duplicate != 0 {
		return nil
	}
	if queued >= kbIngressMaxRows || queuedBytes+len(payload) > kbIngressMaxBytes {
		return addKBIngressGaps(tx, 1)
	}
	days := decision.Days
	if days <= 0 {
		days = rules.Retention.TextDays
	}
	if days <= 0 {
		days = kbDefaultTextDays
	}
	expiry := now.AddDate(0, 0, days).Unix()
	if _, err := tx.Exec(`INSERT INTO kb_source_permit VALUES (?,?,?)
		ON CONFLICT(ref,locator) DO UPDATE SET expires_at=excluded.expires_at`, event.Ref, event.MsgID, expiry); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT OR IGNORE INTO kb_source_delivery(ref,locator,event,payload_bytes,expires_at) VALUES (?,?,?,?,?)`,
		event.Ref, event.MsgID, string(payload), len(payload), expiry)
	return err
}

func (p *kbPlacement) sourcePermitted(ref, locator string) bool {
	var allowed bool
	if err := p.host.sup.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM kb_source_permit WHERE ref=? AND locator=? AND expires_at>?)`,
		ref, locator, time.Now().Unix()).Scan(&allowed); err != nil {
		p.log("source permit", err)
		return false
	}
	return allowed
}

func (p *kbPlacement) ingressPage(ctx context.Context) ([]kbIngressDelivery, error) {
	rows, err := p.host.sup.db.QueryContext(ctx, `SELECT seq,event FROM kb_source_delivery WHERE expires_at>? ORDER BY seq LIMIT ?`, time.Now().Unix(), kbIngressBatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batch []kbIngressDelivery
	for rows.Next() {
		var item kbIngressDelivery
		var raw string
		if err := rows.Scan(&item.Seq, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &item.Event); err != nil {
			return nil, err
		}
		batch = append(batch, item)
	}
	return batch, rows.Err()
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
	tx, err := p.host.sup.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	expired, err := tx.ExecContext(ctx, "DELETE FROM kb_source_delivery WHERE expires_at<=?", now)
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
	if _, err := tx.ExecContext(ctx, "DELETE FROM kb_source_permit WHERE expires_at<=?", now); err != nil {
		return err
	}
	return tx.Commit()
}

func (p *kbPlacement) sourceGaps() int64 {
	var count int64
	err := p.host.sup.db.QueryRow("SELECT CAST(v AS INTEGER) FROM kv WHERE k=?", kbIngressGapKey).Scan(&count)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		p.log("source gap counter", err)
	}
	return count
}
