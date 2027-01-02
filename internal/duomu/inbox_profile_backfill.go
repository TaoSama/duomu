package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/TaoSama/duomu/internal/extproto"
)

type inboxIdentityTarget struct {
	rowID  string
	sender string
}

func inboxIdentityTargets(stored []InboxMsg, outs map[string]*OutboxItem) map[string]inboxIdentityTarget {
	targets := make(map[string]inboxIdentityTarget)
	for _, m := range stored {
		id, ok := inboxRecentIdentity(m, outs)
		if !ok {
			continue
		}
		// Prefer the native row when a late outbox mirror maps to the same id.
		if current, exists := targets[id]; !exists || m.ID == id && current.rowID != id {
			targets[id] = inboxIdentityTarget{rowID: m.ID, sender: m.Sender}
		}
	}
	return targets
}

func inboxRecentIdentity(m InboxMsg, outs map[string]*OutboxItem) (string, bool) {
	if m.Sender == "" || m.SenderName != "" && m.Avatar != "" {
		return "", false
	}
	id := recentNativeID(m, outs)
	return id, id != ""
}

// inboxRecentKnown picks locally saved messages whose sender name or avatar is
// missing. The extension can fill those identities from metadata APIs without
// reading group history bodies. Only rows that already carry a source open id
// are sent; message text never leaves the Hub in this field.
func inboxRecentKnown(stored []InboxMsg, outs map[string]*OutboxItem) []extproto.InboxRecentKnown {
	known := make([]extproto.InboxRecentKnown, 0, len(stored))
	for _, m := range stored {
		id, ok := inboxRecentIdentity(m, outs)
		if !ok {
			continue
		}
		known = append(known, extproto.InboxRecentKnown{ID: id, Sender: m.Sender})
	}
	return known
}

// recentNativeID resolves the id the extension uses for a stored row: an
// outbox row carries the native id returned when its send completed, and a
// SourceID may hold the native id matched during a previous merge.
func recentNativeID(m InboxMsg, outs map[string]*OutboxItem) string {
	if m.Ref != "" {
		if o := outs[m.Ref]; o != nil && o.MessageID != "" {
			return o.MessageID
		}
	}
	if m.SourceID != "" {
		return m.SourceID
	}
	return m.ID
}

// applyRecentChat saves non-empty session profile fields returned by
// inbox.recent and updates the caller's conversation so the current detail
// response uses the new name/avatar immediately.
func (s *Server) applyRecentChat(c *InboxConv, chat *extproto.InboxRecentChat) {
	if c == nil || chat == nil || (chat.Name == "" && chat.Avatar == "") {
		return
	}
	updated, changed, err := s.currentExt().store.backfillConvProfile(c.ID, chat.Name, chat.Avatar)
	if err != nil {
		log.Printf("ext %s: save chat profile from recent: %v", c.Ext, err)
		return
	}
	if changed {
		*c = updated
	}
}

func inboxIdentityPatchTarget(c InboxConv, targets map[string]inboxIdentityTarget, m extproto.Message) (inboxIdentityTarget, bool) {
	target, ok := targets[m.ID]
	if !ok || m.ChatID != c.Chat || m.Sender != target.sender {
		return inboxIdentityTarget{}, false
	}
	return target, true
}

// backfillInboxIdentities persists non-empty sender name/avatar returned for
// messages Hub explicitly requested. Both the native id and open id must match
// the local row. It mirrors mergeInboxRecent's native-id resolution so the
// atomic json_set update targets the local row. New messages from the response
// are inserted by the normal merge path, never here.
func (s *Server) backfillInboxIdentities(c InboxConv, stored []InboxMsg, outs map[string]*OutboxItem, msgs []extproto.Message) {
	targets := inboxIdentityTargets(stored, outs)
	for _, m := range msgs {
		if m.ID == "" || (m.SenderName == "" && m.SenderAvatar == "") {
			continue
		}
		target, wasRequested := inboxIdentityPatchTarget(c, targets, m)
		if !wasRequested {
			continue
		}
		if err := s.currentExt().store.backfillMsgIdentity(c.ID, target.rowID, m.SenderName, m.SenderAvatar); err != nil {
			log.Printf("ext %s: backfill message identity %s: %v", c.Ext, m.ID, err)
		}
	}
}

// mergeInboxIdentityPatches applies the same requested-id and sender checks as
// the persistent backfill. It never treats an identity echo as a full recent
// message, so local body, AtMe and Lark metadata remain authoritative.
func mergeInboxIdentityPatches(c InboxConv, stored []InboxMsg, outs map[string]*OutboxItem, msgs []extproto.Message) []InboxMsg {
	targets := inboxIdentityTargets(stored, outs)
	rows := make(map[string]int, len(stored))
	for i := range stored {
		rows[stored[i].ID] = i
	}
	for _, patch := range msgs {
		target, ok := inboxIdentityPatchTarget(c, targets, patch)
		if !ok {
			continue
		}
		i, ok := rows[target.rowID]
		if !ok {
			continue
		}
		if patch.SenderName != "" {
			stored[i].SenderName = patch.SenderName
		}
		if patch.SenderAvatar != "" {
			stored[i].Avatar = patch.SenderAvatar
		}
	}
	return stored
}

// backfillMsgIdentity merges non-empty name/avatar into one stored message via
// json_set. The current document is compared first so a repeat backfill performs
// no write; json_set only touches the identity paths, preserving text, view and
// any concurrent updates. A missing row is a no-op.
func (st *extStore) backfillMsgIdentity(conv, rowID, name, avatar string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	var raw string
	err := st.db.QueryRow(`SELECT data FROM ext_msgs WHERE conv = ? AND id = ?`, conv, rowID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var cur InboxMsg
	if err := json.Unmarshal([]byte(raw), &cur); err != nil {
		return fmt.Errorf("decode stored message %s/%s: %w", conv, rowID, err)
	}
	type patch struct{ path, value string }
	var patches []patch
	if name != "" && name != cur.SenderName {
		patches = append(patches, patch{"$.sender_name", name})
	}
	if avatar != "" && avatar != cur.Avatar {
		patches = append(patches, patch{"$.avatar", avatar})
	}
	if len(patches) == 0 {
		return nil
	}
	query := `UPDATE ext_msgs SET data = json_set(data`
	args := make([]any, 0, len(patches)*2+2)
	for _, p := range patches {
		query += `, ?, ?`
		args = append(args, p.path, p.value)
	}
	query += `) WHERE conv = ? AND id = ?`
	args = append(args, conv, rowID)
	if _, err := st.db.Exec(query, args...); err != nil {
		return err
	}
	return nil
}

// backfillConvProfile stores non-empty conversation name/avatar only when they
// differ from the saved values. It returns the resulting conversation and
// whether anything changed.
func (st *extStore) backfillConvProfile(id, name, avatar string) (InboxConv, bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	cur := st.conversationLocked(id)
	if cur == nil {
		return InboxConv{}, false, nil
	}
	if (name == "" || name == cur.Name && cur.Named) && (avatar == "" || avatar == cur.Avatar) {
		return *cur, false, nil
	}
	c := *cur
	if name != "" {
		c.Name, c.Named = name, true
	}
	if avatar != "" {
		c.Avatar = avatar
	}
	if err := st.putConvTxLocked(st.db, &c); err != nil {
		return InboxConv{}, false, err
	}
	st.convs[c.ID] = &c
	return c, true, nil
}
