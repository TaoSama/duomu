package collie

import (
	"strings"
	"time"
)

// kbSourceView is one provenance row as the archive shows it: the inbox
// conversation the line came from and the original message, so the browser
// can draw it with the inbox's own avatar, renderer and link.
type kbSourceView struct {
	Source  string    `json:"source"`
	Ref     string    `json:"ref"`
	Locator string    `json:"locator"`
	At      time.Time `json:"at"`
	Conv    *convView `json:"conv,omitempty"`
	Msg     *InboxMsg `json:"msg,omitempty"`
}

type kbSourceKey struct{ source, ref, msgID string }

// kbSourceViews resolves provenance against data already on the hub: the
// inbox conversation, the message kept in ext_msgs, and otherwise the
// archived line itself. No connector is called. Only lines the archive owns
// are filled in, so a message never shows more than the archive collected.
func (s *Server) kbSourceViews(obj *kbObject) ([]kbSourceView, error) {
	rows, err := s.sup.db.Query(`SELECT source,ref,locator,first_seen_at FROM kb_provenance
		WHERE object_id=? ORDER BY first_seen_at, locator`, obj.ID)
	if err != nil {
		return nil, err
	}
	var out []kbSourceView
	for rows.Next() {
		var v kbSourceView
		var at int64
		if err := rows.Scan(&v.Source, &v.Ref, &v.Locator, &at); err != nil {
			rows.Close()
			return nil, err
		}
		v.At = time.Unix(at, 0)
		out = append(out, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !kbRawKinds[obj.Kind] || len(out) == 0 {
		return out, nil
	}
	events, err := storedKBEventsForObject(s.sup.db, obj.ID)
	if err != nil {
		return nil, err
	}
	archived := map[kbSourceKey]kbEvent{}
	for _, ev := range events {
		archived[kbSourceKey{ev.Source, ev.Ref, ev.MsgID}] = ev
	}
	convs := map[string]*convView{}
	locators := map[string][]any{}
	for i := range out {
		v := &out[i]
		channel, ok := strings.CutPrefix(v.Source, "ext:")
		if !ok || s.ext == nil || s.ext.store == nil {
			continue
		}
		if _, seen := convs[v.Ref]; !seen {
			var cv *convView
			if c, found := s.ext.store.conv(v.Ref); found && c.Ext == channel {
				view := s.convView(c)
				cv = &view
			}
			convs[v.Ref] = cv
		}
		v.Conv = convs[v.Ref]
		if _, owned := archived[kbSourceKey{v.Source, v.Ref, v.Locator}]; owned {
			locators[v.Ref] = append(locators[v.Ref], v.Locator)
		}
	}
	kept := map[[2]string]*InboxMsg{}
	for ref, ids := range locators {
		query := `SELECT data FROM ext_msgs WHERE conv=? AND id IN (?` + strings.Repeat(",?", len(ids)-1) + `)`
		if err := loadRows(s.ext.store.db, query, func(m *InboxMsg) { kept[[2]string{ref, m.ID}] = m },
			append([]any{ref}, ids...)...); err != nil {
			return nil, err
		}
	}
	for i := range out {
		v := &out[i]
		_, external := locators[v.Ref]
		ev, owned := archived[kbSourceKey{v.Source, v.Ref, v.Locator}]
		if !external || !owned {
			continue
		}
		m := kept[[2]string{v.Ref, v.Locator}]
		if m == nil {
			m = &InboxMsg{ID: v.Locator, Conv: v.Ref, At: v.At, SenderName: ev.Sender, Mine: ev.Mine, Text: ev.Text, View: ev.View}
		}
		s.inboxMessageURLs(v.Ref, m)
		v.Msg = m
	}
	return out, nil
}
