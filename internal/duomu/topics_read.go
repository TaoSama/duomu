package duomu

import (
	"database/sql"
	"slices"
	"strings"
)

func queryByIDChunks(db *sql.DB, ids []string, build func(placeholders string, chunk []string) (string, []any), into func(*Entry)) {
	if db == nil {
		return
	}
	for start := 0; start < len(ids); start += topicQueryBatch {
		chunk := ids[start:min(start+topicQueryBatch, len(ids))]
		ph := "?" + strings.Repeat(",?", len(chunk)-1)
		q, args := build(ph, chunk)
		_ = loadRows(db, q, into, args...)
	}
}

func idsToAny(ids []string, extra ...any) []any {
	args := make([]any, 0, len(ids)+len(extra))
	for _, id := range ids {
		args = append(args, id)
	}
	return append(args, extra...)
}

// scanDescendantTopics walks non-removed main-chat talk descendants reachable
// from rootID through untagged entries up to topicChainMaxHops edges.
// When otherThan != "", conflict is true if any explicit topic != otherThan
// is seen; when otherThan == "", unique holds the sole explicit topic found
// and conflict is true if two distinct explicit topics are seen. complete is
// true iff all untagged descendants were explored within the edge budget.
func scanDescendantTopics(db *sql.DB, mem map[string]*Entry, rootID, otherThan string) (unique string, conflict, complete bool) {
	if rootID == "" {
		return "", false, true
	}
	resolve := func(e *Entry) *Entry {
		if m := mem[e.ID]; m != nil {
			return m
		}
		return e
	}
	visited := map[string]bool{rootID: true}
	frontier := []string{rootID}
	for hop := 0; hop < topicChainMaxHops && len(frontier) > 0; hop++ {
		parentSet := make(map[string]bool, len(frontier))
		for _, id := range frontier {
			parentSet[id] = true
		}
		var next []string
		check := func(c *Entry) bool {
			c = resolve(c)
			if !isTopicTalkEntry(c) {
				return false
			}
			if c.Topic != "" {
				if otherThan != "" {
					return c.Topic != otherThan
				}
				if unique == "" {
					unique = c.Topic
				} else if unique != c.Topic {
					return true
				}
				return false
			}
			if !visited[c.ID] {
				visited[c.ID] = true
				next = append(next, c.ID)
			}
			return false
		}
		for _, m := range mem {
			if m.Re != nil && parentSet[m.Re.Entry] && check(m) {
				return "", true, true
			}
		}
		hit := false
		queryByIDChunks(db, frontier, func(ph string, chunk []string) (string, []any) {
			return `SELECT data FROM entries WHERE data->>'$.re.entry' IN (` + ph +
				`) AND (thread = ? OR thread = '') AND COALESCE(data->>'removed', 0) = 0`, idsToAny(chunk, mainThread)
		}, func(c *Entry) {
			if !hit && check(c) {
				hit = true
			}
		})
		if hit {
			return "", true, true
		}
		frontier = next
	}
	return unique, false, len(frontier) == 0
}

// expandTopicQuoteChain fills in untagged (topic == "") main-chat entries
// connected by explicit re.entry quotes (ancestors and replies) so option
// picks and quoted replies never break a topic read. Both upward and downward
// adoption share resolveEntryTopic with the write path so cross-topic chains
// and chains whose ancestor exceeds topicChainMaxHops edges stay strictly excluded.
func expandTopicQuoteChain(sp *Super, name string, byID, mem map[string]*Entry, workerTopics map[string]string) {
	if len(byID) == 0 {
		return
	}
	resolve := func(e *Entry) *Entry {
		if m := mem[e.ID]; m != nil {
			return m
		}
		return e
	}
	cache := make(map[string]*Entry, len(byID)+len(mem))
	for id, e := range byID {
		cache[id] = e
	}
	for id, m := range mem {
		cache[id] = m
	}
	lookup := func(id string) *Entry {
		if id == "" {
			return nil
		}
		if e, ok := cache[id]; ok {
			return e
		}
		var found *Entry
		if sp.db != nil {
			_ = loadRows(sp.db, `SELECT data FROM entries WHERE id = ?`, func(e *Entry) { found = resolve(e) }, id)
		}
		cache[id] = found
		return found
	}
	workerTopic := func(w string) string { return workerTopics[w] }
	descCache := map[string]descTopicScan{}
	scanDesc := func(id string) descTopicScan {
		if r, ok := descCache[id]; ok {
			return r
		}
		u, conflict, complete := scanDescendantTopics(sp.db, mem, id, "")
		r := descTopicScan{unique: u, conflict: conflict, complete: complete}
		descCache[id] = r
		return r
	}
	topicCache := map[string]string{}
	canAdopt := func(e *Entry) bool {
		if !isTopicTalkEntry(e) {
			return false
		}
		if e.Topic != "" {
			return e.Topic == name
		}
		resolved, ok := topicCache[e.ID]
		if !ok {
			resolved = resolveEntryTopic(e, lookup, workerTopic, scanDesc)
			topicCache[e.ID] = resolved
		}
		return resolved == name
	}
	extra := 0
	frontier := make([]*Entry, 0, len(byID))
	for _, e := range byID {
		frontier = append(frontier, e)
	}
	for hop := 0; hop < topicChainMaxHops && len(frontier) > 0 && extra < topicReadLimit; hop++ {
		var need []string
		want := map[string]bool{}
		for _, e := range frontier {
			if e.Re == nil || e.Re.Entry == "" || byID[e.Re.Entry] != nil || want[e.Re.Entry] {
				continue
			}
			want[e.Re.Entry] = true
			need = append(need, e.Re.Entry)
		}
		if len(need) == 0 {
			break
		}
		var next []*Entry
		var dbIDs []string
		for _, id := range need {
			if m, ok := cache[id]; ok {
				if m != nil && byID[m.ID] == nil && canAdopt(m) && extra < topicReadLimit {
					byID[m.ID] = m
					next = append(next, m)
					extra++
				}
			} else {
				dbIDs = append(dbIDs, id)
			}
		}
		var loaded []*Entry
		queryByIDChunks(sp.db, dbIDs, func(ph string, chunk []string) (string, []any) {
			return `SELECT data FROM entries WHERE id IN (` + ph + `)`, idsToAny(chunk)
		}, func(e *Entry) {
			e = resolve(e)
			cache[e.ID] = e
			loaded = append(loaded, e)
		})
		for _, id := range dbIDs {
			if _, ok := cache[id]; !ok {
				cache[id] = nil
			}
		}
		for _, e := range loaded {
			if byID[e.ID] == nil && canAdopt(e) && extra < topicReadLimit {
				byID[e.ID] = e
				next = append(next, e)
				extra++
			}
		}
		frontier = next
	}
	type untaggedChatQuote struct {
		entry *Entry
		ids   []string
	}
	var dbChatQuotes []untaggedChatQuote
	if sp.db != nil {
		_ = loadRows(sp.db, `SELECT data FROM entries
			WHERE json_valid(data)
			  AND data->>'role' = 'user'
			  AND COALESCE(data->>'topic', '') = ''
			  AND COALESCE(json_extract(data, '$.removed'), 0) = 0
			  AND thread != 'workbench:asks'
			  AND substr(COALESCE(data->>'text', ''), 1, 4) = '[引用 '
			ORDER BY n DESC LIMIT ?`, func(e *Entry) {
			e = resolve(e)
			if !isTopicTalkEntry(e) || e.Topic != "" {
				return
			}
			if qIDs := chatQuoteEntryIDs(e.Text); len(qIDs) > 0 {
				cache[e.ID] = e
				dbChatQuotes = append(dbChatQuotes, untaggedChatQuote{entry: e, ids: qIDs})
			}
		}, topicReadLimit*2)
	}
	childFrontier := make([]string, 0, len(byID))
	for id := range byID {
		childFrontier = append(childFrontier, id)
	}
	for hop := 0; hop < topicChainMaxHops && len(childFrontier) > 0 && extra < topicReadLimit; hop++ {
		parentSet := make(map[string]bool, len(childFrontier))
		for _, id := range childFrontier {
			parentSet[id] = true
		}
		var next []string
		for _, m := range mem {
			if byID[m.ID] != nil || !isTopicTalkEntry(m) || m.Topic != "" {
				continue
			}
			matchesParent := (m.Re != nil && parentSet[m.Re.Entry]) ||
				(m.Role == "user" && slices.ContainsFunc(chatQuoteEntryIDs(m.Text), func(id string) bool { return parentSet[id] }))
			if !matchesParent || !canAdopt(m) {
				continue
			}
			byID[m.ID] = m
			next = append(next, m.ID)
			extra++
			if extra >= topicReadLimit {
				break
			}
		}
		if extra < topicReadLimit {
			for _, cq := range dbChatQuotes {
				e := cq.entry
				if byID[e.ID] != nil || !slices.ContainsFunc(cq.ids, func(id string) bool { return parentSet[id] }) {
					continue
				}
				if !canAdopt(e) {
					continue
				}
				byID[e.ID] = e
				next = append(next, e.ID)
				extra++
				if extra >= topicReadLimit {
					break
				}
			}
		}
		if extra < topicReadLimit {
			var loaded []*Entry
			queryByIDChunks(sp.db, childFrontier, func(ph string, chunk []string) (string, []any) {
				return `SELECT data FROM entries WHERE data->>'$.re.entry' IN (` + ph +
					`) AND (thread = ? OR thread = '') AND COALESCE(data->>'topic', '') = '' AND COALESCE(data->>'removed', 0) = 0 ORDER BY n DESC LIMIT ?`,
					idsToAny(chunk, mainThread, max(0, topicReadLimit-extra))
			}, func(e *Entry) {
				e = resolve(e)
				cache[e.ID] = e
				loaded = append(loaded, e)
			})
			for _, e := range loaded {
				if byID[e.ID] == nil && isTopicTalkEntry(e) && e.Topic == "" && canAdopt(e) && extra < topicReadLimit {
					byID[e.ID] = e
					next = append(next, e.ID)
					extra++
				}
			}
		}
		childFrontier = next
	}
}
