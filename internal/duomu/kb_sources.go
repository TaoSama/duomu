package duomu

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
)

// kbSourceModule names the workbench module a snapshot came from, so the
// archive can draw it with the workbench's own icon, title and link.
// kbSourceConv is the inbox conversation a line came from, as much of it as
// the archive needs to draw and link the row. It carries no message text:
// the conversation's own preview would otherwise outlive the archive.
type kbSourceConv struct {
	ID      string `json:"id"`
	Ext     string `json:"ext"`
	Chat    string `json:"chat"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Label   string `json:"label,omitempty"`
	DocType string `json:"doc_type,omitempty"`
	Avatar  string `json:"avatar,omitempty"`
	Owner   bool   `json:"owner,omitempty"`
}

type kbSourceModule struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Icon  string `json:"icon,omitempty"`
	Kind  string `json:"kind"`
	URL   string `json:"url,omitempty"`
}

// kbSourceView is one provenance row as the archive shows it: the inbox
// conversation or workbench module the line came from and the original
// message, drawn in the browser with the inbox's own avatar, renderer and
// link. Recoverable marks a Feishu line kept only as text whose original
// can still be read back on demand.
type kbSourceView struct {
	Source      string          `json:"source"`
	Ref         string          `json:"ref"`
	Locator     string          `json:"locator"`
	Conv        *kbSourceConv   `json:"conv,omitempty"`
	Module      *kbSourceModule `json:"module,omitempty"`
	Msg         *InboxMsg       `json:"msg,omitempty"`
	Recoverable bool            `json:"recoverable,omitempty"`

	firstSeen int64
	line      *kbEvent // the archived line backing Msg
	owner     *kbObject
}

type kbSourceKey struct{ source, ref, msgID string }

// kbSourceOwners are the raw archives whose lines back an object's sources:
// the object itself, or for a promoted object the raw material it was
// derived from while that material is still visible. An object that is
// itself trashed or expired owns nothing.
func (s *Server) kbSourceOwners(obj *kbObject) ([]string, error) {
	if !obj.readable() {
		return nil, nil
	}
	if kbRawKinds[obj.Kind] {
		return []string{obj.ID}, nil
	}
	rows, err := s.kbResourceEngine().db.Query(`SELECT o.object_id FROM kb_links l JOIN kb_objects o ON o.object_id=l.to_id
		WHERE l.from_id=? AND l.relation=? AND l.state=? AND o.status<>? AND (o.expire_at=0 OR o.expire_at>unixepoch())`,
		obj.ID, kbDerivedLinkRelation, kbLinkActive, kbObjectTrashed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var owners []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		owners = append(owners, id)
	}
	return owners, rows.Err()
}

func (s *Server) kbProvenanceRows(objectID string) ([]kbSourceView, error) {
	rows, err := s.kbResourceEngine().db.Query(`SELECT source,ref,locator,first_seen_at FROM kb_provenance WHERE object_id=?`, objectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kbSourceView
	for rows.Next() {
		var v kbSourceView
		if err := rows.Scan(&v.Source, &v.Ref, &v.Locator, &v.firstSeen); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// kbSourceViews resolves provenance against data already on the hub: the
// inbox conversation, the message kept in ext_msgs, otherwise the archived
// line itself; workbench snapshots resolve to their module. No connector is
// called. Only lines a visible raw archive owns are filled in, so a message
// never shows more than the archive collected.
func (s *Server) kbSourceViews(obj *kbObject) ([]kbSourceView, error) {
	return s.kbSourceViewsContext(context.Background(), obj)
}

func (s *Server) kbSourceViewsContext(ctx context.Context, obj *kbObject) ([]kbSourceView, error) {
	out, err := s.kbProvenanceRows(obj.ID)
	if err != nil {
		return nil, err
	}
	owners, err := s.kbSourceOwners(obj)
	if err != nil {
		return nil, err
	}
	type archivedLine struct {
		event kbEvent
		owner *kbObject
	}
	archived := map[kbSourceKey]archivedLine{}
	store := &kbObjectStore{db: s.kbResourceEngine().db}
	for _, owner := range owners {
		raw := obj
		if owner != obj.ID {
			raw, err = store.get(owner)
			if err != nil {
				return nil, err
			}
		}
		if !raw.readable() {
			continue
		}
		events, err := storedKBEventsForObject(store.db, owner)
		if err != nil {
			return nil, err
		}
		for _, ev := range events {
			archived[kbSourceKey{ev.Source, ev.Ref, ev.MsgID}] = archivedLine{ev, raw}
		}
	}
	inputs := make([]kbSourceLookup, len(out))
	for i, row := range out {
		inputs[i] = kbSourceLookup{Source: row.Source, Ref: row.Ref, Locator: row.Locator}
		if line, ok := archived[kbSourceKey{row.Source, row.Ref, row.Locator}]; ok {
			inputs[i].Line = &line.event
		}
	}
	for start := 0; start < len(inputs); start += kbSourceLookupLimit {
		end := min(start+kbSourceLookupLimit, len(inputs))
		var enriched []kbSourceView
		var err error
		if s.kbRemoteSources != nil {
			enriched, err = s.kbRemoteSources.describe(ctx, inputs[start:end])
		} else {
			host := s
			if s.kbSourceHost != nil {
				host = s.kbSourceHost
			}
			enriched, err = host.describeKBSourceViews(inputs[start:end])
		}
		if err != nil {
			return nil, err
		}
		if len(enriched) != end-start {
			return nil, errKBSourceReply
		}
		for i, row := range enriched {
			input := inputs[start+i]
			if row.Source != input.Source || row.Ref != input.Ref || row.Locator != input.Locator {
				return nil, errKBSourceReply
			}
			row.firstSeen = out[start+i].firstSeen
			if row.Recoverable {
				row.line = input.Line
				row.owner = archived[kbSourceKey{row.Source, row.Ref, row.Locator}].owner
			}
			if ev := input.Line; row.Msg == nil && ev != nil && strings.HasPrefix(row.Source, "ext:") {
				row.Msg = &InboxMsg{ID: row.Locator, Conv: row.Ref, At: ev.At, Sender: ev.SenderID,
					SenderName: ev.Sender, Mine: ev.Mine, Text: ev.Text}
			}
			if row.Conv == nil && row.Ref != "" {
				if channel, ok := strings.CutPrefix(row.Source, "ext:"); ok {
					var name string
					chatObj, err := store.get(row.Ref)
					if errors.Is(err, sql.ErrNoRows) {
						chatObj, err = store.get(kbObjectIDFor(kbEvent{Source: row.Source, Ref: row.Ref}))
					}
					if err != nil && !errors.Is(err, sql.ErrNoRows) {
						return nil, err
					}
					if chatObj != nil && chatObj.Kind == kbKindChat && chatObj.Status != kbObjectTrashed {
						name = strings.TrimSpace(chatObj.Title)
					}
					if name == "" && obj != nil && obj.Kind == kbKindDoc {
						if err := store.db.QueryRow(`SELECT where_name FROM kb_items WHERE object_id=?`, obj.ID).Scan(&name); err != nil && !errors.Is(err, sql.ErrNoRows) {
							return nil, err
						}
						name = strings.TrimSpace(name)
					}
					if name != "" && name != row.Ref {
						convID := row.Ref
						if chatObj != nil {
							convID = chatObj.ID
						}
						row.Conv = &kbSourceConv{ID: convID, Ext: channel, Name: name}
					}
				}
			}
			out[start+i] = row
		}
	}
	// Original send time orders the thread; lines without one keep the
	// order they were archived in.
	slices.SortStableFunc(out, func(a, b kbSourceView) int {
		return cmp.Or(cmp.Compare(a.sortAt(), b.sortAt()), cmp.Compare(a.firstSeen, b.firstSeen))
	})
	return out, nil
}

func (v kbSourceView) sortAt() int64 {
	if v.Msg != nil && !v.Msg.At.IsZero() {
		return v.Msg.At.UnixMilli()
	}
	return v.firstSeen * 1000
}

// kbSameText compares message text the way chat apps vary it: whitespace
// and line breaks aside.
func kbSameText(a, b string) bool {
	return strings.Join(strings.Fields(a), " ") == strings.Join(strings.Fields(b), " ")
}

const kbSourceLookupLimit = 40

type kbSourceLookup struct {
	Source  string   `json:"source"`
	Ref     string   `json:"ref"`
	Locator string   `json:"locator"`
	Line    *kbEvent `json:"line,omitempty"`
}

func (s *Server) describeKBSourceViews(in []kbSourceLookup) ([]kbSourceView, error) {
	out := make([]kbSourceView, len(in))
	archived := map[kbSourceKey]kbEvent{}
	for i, lookup := range in {
		out[i] = kbSourceView{Source: lookup.Source, Ref: lookup.Ref, Locator: lookup.Locator}
		if ev := lookup.Line; ev != nil && ev.Source == lookup.Source && ev.Ref == lookup.Ref && ev.MsgID == lookup.Locator {
			archived[kbSourceKey{ev.Source, ev.Ref, ev.MsgID}] = *ev
		}
	}
	modules := map[string]*kbSourceModule{}
	if s.sup.wb != nil {
		for _, m := range s.sup.wb.config().Modules {
			if !m.Sensitive && m.Share == wbShareKeep {
				modules[m.ID] = &kbSourceModule{ID: m.ID, Title: m.Title, Icon: m.Icon, Kind: m.Kind, URL: m.URL}
			}
		}
	}
	convs := map[string]*kbSourceConv{}
	locators := map[string][]any{}
	for i := range out {
		v := &out[i]
		if id, ok := strings.CutPrefix(v.Source, kbWorkbenchSourcePrefix); ok {
			v.Module = modules[id]
			continue
		}
		channel, ok := strings.CutPrefix(v.Source, "ext:")
		if !ok || s.ext == nil || s.ext.store == nil {
			continue
		}
		if _, seen := convs[v.Ref]; !seen {
			var cv *kbSourceConv
			if c, found := s.ext.store.conv(v.Ref); found && c.Ext == channel {
				view := s.convView(c)
				cv = &kbSourceConv{ID: view.ID, Ext: view.Ext, Chat: view.Chat, Name: view.Name, Kind: view.Kind,
					Label: view.Label, DocType: view.DocType, Avatar: view.Avatar, Owner: view.Owner}
			}
			convs[v.Ref] = cv
		}
		v.Conv = convs[v.Ref]
		if v.Conv != nil && v.Conv.Ext != channel {
			continue
		}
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
		v.line = &ev
		m := kept[[2]string{v.Ref, v.Locator}]
		// The archived line is what the archive holds. The inbox copy stands
		// in only while its text is the same and the archive kept no view of
		// its own; an edited inbox copy still lends its time and picture.
		if m == nil || ev.View != nil || !kbSameText(m.Text, ev.Text) {
			line := &InboxMsg{ID: v.Locator, Conv: v.Ref, At: ev.At, Sender: ev.SenderID, SenderName: ev.Sender, Mine: ev.Mine, Text: ev.Text, View: ev.View}
			if m != nil {
				line.Avatar = m.Avatar
				if line.At.IsZero() {
					line.At = m.At
				}
				if line.Sender == "" {
					line.Sender = m.Sender
				}
			}
			m = line
			v.Recoverable = m.View == nil && v.Conv != nil && v.Conv.Ext == larkxID
		}
		s.inboxMessageURLs(v.Ref, m)
		v.Msg = m
	}
	return out, nil
}
