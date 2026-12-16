package duomu

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"os"
	"strings"
)

// kbCompressedPerson is one person entry returned by the compress schema.
type kbCompressedPerson struct {
	Name string `json:"name"`
	Note string `json:"note"`
}

type kbPersonHandle struct {
	Source string `json:"source"`
	Hash   string `json:"hash"`
}

type kbPersonHandlesFile struct {
	Handles []kbPersonHandle `json:"handles"`
}

// hashHandle derives a local HMAC-SHA256 digest of a sender identity so raw
// platform user IDs never appear in KB tables, handles.json, search or prompts.
func (s *kbStore) hashHandle(source, senderID string) (string, error) {
	key, err := s.handlesKey()
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(source))
	mac.Write([]byte{0})
	mac.Write([]byte(senderID))
	return hex.EncodeToString(mac.Sum(nil))[:32], nil
}

func kbPersonHandlesPath(personID string) string {
	return "people/" + kbSafeID(personID) + "/handles.json"
}

func (s *kbStore) recordPersonHandle(personID, source, handleHash string) error {
	if s == nil || personID == "" || handleHash == "" {
		return nil
	}
	rel := kbPersonHandlesPath(personID)
	var file kbPersonHandlesFile
	if err := s.readJSON(rel, &file); err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, h := range file.Handles {
		if h.Source == source && h.Hash == handleHash {
			return nil
		}
	}
	file.Handles = append(file.Handles, kbPersonHandle{Source: source, Hash: handleHash})
	return s.writeJSON(rel, file)
}

type kbSenderIdentity struct {
	Source   string
	SenderID string
	Name     string
}

// kbChatSenders indexes non-self senders with a non-empty SenderID from the
// archived messages of a conversation so compress people notes can bind to a
// hashed person identity without inventing handles.
func kbChatSenders(q kbQuerier, sourceID string) (map[string]kbSenderIdentity, error) {
	events, err := storedKBEventsForObject(q, sourceID)
	if err != nil {
		return nil, err
	}
	byNorm := map[string]kbSenderIdentity{}
	for _, ev := range events {
		if ev.Mine || ev.IsDoc {
			continue
		}
		sid := strings.TrimSpace(ev.SenderID)
		name := strings.TrimSpace(ev.Sender)
		if sid == "" || name == "" {
			continue
		}
		norm := kbNormName(name)
		if norm == "" {
			continue
		}
		byNorm[norm] = kbSenderIdentity{Source: ev.Source, SenderID: sid, Name: name}
	}
	return byNorm, nil
}

type kbPendingHandleWrite struct {
	personID   string
	source     string
	handleHash string
}

// applyKBCompressPeopleTx upserts person objects for compress people entries
// that match an archived sender in source, storing only the HMAC-hashed handle.
func (in *kbIngest) applyKBCompressPeopleTx(ctx context.Context, tx *sql.Tx, source *kbObject, inputHash string, people []kbCompressedPerson) ([]kbPendingHandleWrite, error) {
	if len(people) == 0 || source == nil || source.Kind != kbKindChat {
		return nil, nil
	}
	senders, err := kbChatSenders(tx, source.ID)
	if err != nil {
		return nil, err
	}
	if len(senders) == 0 {
		return nil, nil
	}
	now := in.engine.clock().Unix()
	var handleWrites []kbPendingHandleWrite
	var keptIDs []string
	seen := map[string]bool{}
	for _, item := range people {
		name := strings.TrimSpace(item.Name)
		note := kbOneLine(item.Note)
		if name == "" || note == "" {
			continue
		}
		norm := kbNormName(name)
		sender, ok := senders[norm]
		if !ok {
			continue
		}
		handleHash, err := in.engine.store.hashHandle(sender.Source, sender.SenderID)
		if err != nil {
			return nil, err
		}
		personID := "auto-person-" + handleHash
		if seen[personID] {
			continue
		}
		seen[personID] = true
		keptIDs = append(keptIDs, personID)
		path, err := kbDerivedObjectPath(kbKindPerson, personID)
		if err != nil {
			return nil, err
		}
		displayName := clip(sender.Name, 80)
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_objects
			(object_id, kind, path, title, private, last_seen_at, updated_at)
			VALUES(?,?,?,?,1,?,?) ON CONFLICT(object_id) DO UPDATE SET
			title=CASE WHEN kb_objects.title='' THEN excluded.title ELSE kb_objects.title END,
			last_seen_at=excluded.last_seen_at, updated_at=excluded.updated_at
			WHERE kb_objects.status<>?`,
			personID, kbKindPerson, path, displayName, now, now, kbObjectTrashed); err != nil {
			return nil, err
		}
		var eligible bool
		if err := tx.QueryRowContext(ctx, `SELECT status<>'trashed' AND sensitive=0
			FROM kb_objects WHERE object_id=?`, personID).Scan(&eligible); err != nil || !eligible {
			if err != nil {
				return nil, err
			}
			continue
		}
		if err := kbInsertGeneratedLink(ctx, tx, personID, source.ID, note); err != nil {
			return nil, err
		}
		var state string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM kb_links WHERE from_id=? AND to_id=? AND relation=?`,
			personID, source.ID, kbDerivedLinkRelation).Scan(&state); err != nil || state != kbLinkActive {
			if err != nil {
				return nil, err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_generated(node_id, source_id, input_hash, body, points)
			VALUES(?,?,?,?,?) ON CONFLICT(node_id, source_id) DO UPDATE SET
			input_hash=excluded.input_hash, body=excluded.body, points=''`,
			personID, source.ID, inputHash, note, ""); err != nil {
			return nil, err
		}
		meta, err := loadKBEntityMeta(tx, personID)
		if err != nil {
			return nil, err
		}
		if !meta.isLocked("note") {
			meta.Note = note
		}
		meta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return nil, err
		}
		doc := searchDoc{
			DocID: "kb:generated:" + source.ID + ":" + personID, Kind: searchKindKB,
			Title: displayName, Body: note, TS: now,
			RouteJSON: kbRouteJSON(&kbObject{ID: personID, Kind: kbKindPerson}, kbEvent{}),
		}.withHash()
		if err := upsertSearchDoc(tx, doc); err != nil {
			return nil, err
		}
		handleWrites = append(handleWrites, kbPendingHandleWrite{
			personID: personID, source: sender.Source, handleHash: handleHash,
		})
	}
	if err := kbReplaceLaneContributionsTx(ctx, tx, source.ID, inputHash, kbKindPerson, keptIDs); err != nil {
		return nil, err
	}
	return handleWrites, nil
}
