package duomu

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const capLarkDoc = "lark_doc"

func larkDocChat(src extproto.LarkDocSource) string {
	hash := sha256.Sum256([]byte(src.Account + "\x00" + strconv.Itoa(src.Type) + "\x00" + src.Token))
	return fmt.Sprintf("doc:v1:%x", hash)
}

func (st *extStore) receiveLarkDoc(m extproto.Message) error {
	if m.Doc == nil {
		return st.receiveLegacyLarkDoc(m)
	}
	event := m.Doc
	src, notice := event.Source, event.Notice
	if notice.CommentID == "" {
		notice.CommentID = larkDocPreview(src.URL)
	}
	if src.Account == "" || !larkInboxNumericID.MatchString(src.FeedID) ||
		!larkInboxID.MatchString(src.Token) || src.Type < 1 ||
		!larkInboxNumericID.MatchString(notice.ID) || m.ID != "doc:"+notice.ID ||
		src.FeedID != notice.FeedID || m.ChatID != larkDocChat(src) {
		return extproto.Errorf(extproto.ErrInvalidParams, "invalid document notice")
	}
	if err := st.fileLarkDoc(m, &src, &notice); err != nil {
		log.Printf("ext larkx: cannot store document notice: %v", err)
		return extproto.Errorf(extproto.ErrHubUnavailable, "could not store document notice")
	}
	return nil
}

func (st *extStore) receiveLegacyLarkDoc(m extproto.Message) error {
	if !strings.HasPrefix(m.ChatID, "doc:") {
		return extproto.Errorf(extproto.ErrInvalidParams, "invalid document conversation")
	}
	if err := st.fileLarkDoc(m, nil, nil); err != nil {
		log.Printf("ext larkx: cannot store legacy document notice: %v", err)
		return extproto.Errorf(extproto.ErrHubUnavailable, "could not store document notice")
	}
	return nil
}

func (st *extStore) fileLarkDoc(m extproto.Message, src *extproto.LarkDocSource, notice *extproto.LarkDocNotice) error {
	var notify bool
	defer func() {
		if notify {
			st.notifyPending()
		}
	}()
	st.mu.Lock()
	defer st.mu.Unlock()
	id := convID(larkxID, m.ChatID)
	if src == nil {
		if old := st.convs[id]; old != nil && old.DocAlias != "" {
			return nil
		}
	}
	c := InboxConv{ID: id, Ext: larkxID, Chat: m.ChatID, Kind: "doc", Handler: handlerCollie}
	var before *InboxConv
	if old := st.convs[id]; old != nil {
		cp := *old
		before = &cp
		c = cp
	}
	at := parseAt(m.At)
	if at.IsZero() {
		at = time.Now()
	}
	if c.LastAt.IsZero() || !at.Before(c.LastAt) {
		c.LastAt, c.Name = at, m.Chat
		c.Preview = inboxPreview(m.Text, m.SenderName, m.Owner != nil && *m.Owner)
	}
	if c.Name == "" {
		c.Name = "云文档"
	}
	c.On, c.Owner = false, false
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer rollbackLarkDoc(tx)
	var alias *InboxConv
	if src != nil {
		c.Doc = src
		if old := st.convs[convID(larkxID, "doc:"+src.FeedID)]; old != nil && old.DocAlias == "" && old.Doc == nil {
			copy := *old
			copy.DocAlias, copy.Folded = id, true
			alias = &copy
			c.Pinned = c.Pinned || old.Pinned
			if old.LastAt.After(c.LastAt) {
				c.LastAt, c.Preview = old.LastAt, old.Preview
			}
			if _, err := tx.Exec(`INSERT INTO ext_msgs(conv,id,at,data)
				SELECT ?,id,at,json_set(data,'$.conv',?) FROM ext_msgs WHERE conv=?
				ON CONFLICT(conv,id) DO NOTHING`, id, id, alias.ID); err != nil {
				return err
			}
			readAt := old.DocReadAt
			if old.Unread == 0 && old.LastAt.After(readAt) {
				readAt = old.LastAt
			}
			if readAt.After(c.DocReadAt) {
				c.DocReadAt = readAt
				if _, err := tx.Exec(`UPDATE ext_msgs SET data=json_set(data,'$.doc_notice.seen',json('true'))
					WHERE conv=? AND at<=? AND json_extract(data,'$.doc_notice.id') IS NOT NULL`, id, readAt.UnixMilli()); err != nil {
					return err
				}
			}
			if err := st.putConvTxLocked(tx, alias); err != nil {
				return err
			}
		}
	}
	msg := InboxMsg{ID: m.ID, Conv: id, At: at, Text: m.Text, SenderName: m.SenderName,
		Mine: m.Owner != nil && *m.Owner, AtMe: m.AtMe, DocNotice: notice, Avatar: m.SenderAvatar}
	if notice != nil {
		notice.Seen = notice.Seen || !at.After(c.DocReadAt)
		b, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO ext_msgs(conv,id,at,data) VALUES(?,?,?,?)
			ON CONFLICT(conv,id) DO UPDATE SET data=json_set(excluded.data,
				'$.doc_notice.seen', json(CASE WHEN json_extract(ext_msgs.data,'$.doc_notice.seen')=1 OR json_extract(excluded.data,'$.doc_notice.seen')=1 THEN 'true' ELSE 'false' END),
				'$.doc_notice.unread', json(CASE WHEN COALESCE(json_extract(ext_msgs.data,'$.doc_notice.unread'),1)=1 AND json_extract(excluded.data,'$.doc_notice.unread')=1 THEN 'true' ELSE 'false' END))`,
			id, m.ID, at.UnixMilli(), string(b)); err != nil {
			return err
		}
		if err := refreshLarkDocUnread(tx, &c); err != nil {
			return err
		}
	} else {
		added, err := putInboxMsg(tx, msg)
		if err != nil {
			return err
		}
		if added && at.After(c.DocReadAt) && !msg.Mine && time.Since(at) < extFresh {
			c.Unread++
			c.AppUnread++
			c.AtMe = c.AtMe || m.AtMe
		}
	}
	if err := st.putConvTxLocked(tx, &c); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	st.convs[id] = &c
	if alias != nil {
		st.convs[alias.ID] = alias
	}
	notify = larkPendingMaybeDiffers(before, &c)
	return nil
}

func rollbackLarkDoc(tx *sql.Tx) {
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		log.Printf("inbox: roll back document change: %v", err)
	}
}

func refreshLarkDocUnread(tx *sql.Tx, c *InboxConv) error {
	return tx.QueryRow(`SELECT count(*), count(*) FILTER (WHERE COALESCE(json_extract(data,'$.doc_notice.seen'),0)=0),
		COALESCE(max(CASE WHEN COALESCE(json_extract(data,'$.doc_notice.seen'),0)=0 THEN json_extract(data,'$.at_me') END),0)
		FROM ext_msgs WHERE conv=? AND json_extract(data,'$.doc_notice.unread')=1`, c.ID).Scan(&c.AppUnread, &c.Unread, &c.AtMe)
}

func (st *extStore) markLarkDoc(id, notice string, ifCurrent *inboxReadPosition) error {
	return st.updateLarkDocRead(id, notice, ifCurrent, false)
}

func (st *extStore) updateLarkDocRead(id, notice string, ifCurrent *inboxReadPosition, upstream bool) error {
	if upstream {
		return st.changeLarkDocRead(id, "", ifCurrent, []string{notice}, nil)
	}
	return st.changeLarkDocRead(id, notice, ifCurrent, nil, nil)
}

func (st *extStore) changeLarkDocRead(id, notice string, ifCurrent *inboxReadPosition, confirmed []string, pending map[string][]string) error {
	var notify bool
	defer func() {
		if notify {
			st.notifyPending()
		}
	}()
	st.mu.Lock()
	defer st.mu.Unlock()
	old := st.conversationLocked(id)
	if old == nil {
		return sql.ErrNoRows
	}
	before := *old
	c := before
	id = c.ID
	if ifCurrent != nil && (!c.LastAt.Equal(ifCurrent.LastAt) || c.Unread != ifCurrent.Unread || c.AppUnread != ifCurrent.AppUnread) {
		return errInboxReadChanged
	}
	if pending != nil && c.AppUnread > 0 {
		err := loadRows(st.db, `SELECT data FROM ext_msgs WHERE conv=? AND json_extract(data,'$.doc_notice.unread')=1 AND (?='' OR id=?) ORDER BY at,id`,
			func(m *InboxMsg) {
				n := m.DocNotice
				pending[n.FeedID] = append(pending[n.FeedID], n.ID)
			}, id, notice, "doc:"+notice)
		if err != nil {
			return err
		}
	}
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer rollbackLarkDoc(tx)
	if confirmed == nil && notice == "" && c.LastAt.After(c.DocReadAt) {
		c.DocReadAt = c.LastAt
	}
	if c.Doc == nil {
		c.markRead()
	} else {
		if confirmed == nil {
			_, err = tx.Exec(`UPDATE ext_msgs SET data=json_set(data,'$.doc_notice.seen',json('true'))
				WHERE conv=? AND json_extract(data,'$.doc_notice.unread')=1 AND (?='' OR id=?)`, id, notice, "doc:"+notice)
		} else {
			ids, marshalErr := json.Marshal(confirmed)
			if marshalErr != nil {
				return marshalErr
			}
			_, err = tx.Exec(`UPDATE ext_msgs SET data=json_set(data,'$.doc_notice.seen',json('true'),'$.doc_notice.unread',json('false'))
				WHERE conv=? AND id IN (SELECT 'doc:' || value FROM json_each(?))`, id, string(ids))
		}
		if err != nil {
			return err
		}
		if err := refreshLarkDocUnread(tx, &c); err != nil {
			return err
		}
	}
	if err := st.putConvTxLocked(tx, &c); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	st.convs[id] = &c
	notify = larkPendingMaybeDiffers(&before, &c)
	return nil
}
