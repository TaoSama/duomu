package duomu

import (
	"database/sql"
	"encoding/json"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"
)

const (
	// recentMessages is how many recent human+Duomu conversation turns
	// messages.md keeps so a fresh session preserves multi-turn context;
	// older history stays in SQLite.
	recentMessages = 10
	// recentMessagesSQLPage / recentMessagesMaxSQLPages bound indexed SQLite
	// cursor pagination when backfilling older turns outside Super.mu.
	recentMessagesSQLPage     = 64
	recentMessagesMaxSQLPages = 32
)

const recentConvPageQuery = `SELECT n, data FROM entries
	WHERE n < ?
	  AND json_valid(data)
	  AND data->>'role' IN ('user', 'collie')
	  AND COALESCE(data->>'tone','') <> '` + dreamSkillCard + `'
	  AND COALESCE(json_extract(data, '$.removed'), 0) = 0
	  AND thread != 'workbench:asks'
	  AND trim(COALESCE(data->>'text', '')) != ''
	ORDER BY n DESC
	LIMIT ?`

const earliestTrimmedExplicitReplyQuery = `SELECT data FROM entries
	WHERE data->>'$.re.entry' IS NOT NULL
	  AND data->>'$.re.entry' = ?
	  AND n < ?
	  AND json_valid(data)
	  AND data->>'role' = 'collie'
	  AND COALESCE(data->>'tone','') <> '` + dreamSkillCard + `'
	  AND COALESCE(json_extract(data, '$.removed'), 0) = 0
	  AND thread != 'workbench:asks'
	  AND trim(COALESCE(data->>'text', '')) != ''
	ORDER BY n ASC`

type messagesSnapshot struct {
	active      []string
	db          *sql.DB
	memDir      string
	memEntries  []*Entry            // deep-copied valid in-memory conversation entries (chronological)
	shadowedIDs map[string]struct{} // all in-memory entry IDs (including Removed) to shadow stale SQLite rows
	minMemN     int64               // smallest positive numeric ID in memory (MaxInt64 if none)
	byEntry     map[string]userDeliveryMeta
	byTrigger   map[string]userDeliveryMeta
}

func cloneEntryForMemory(e *Entry) *Entry {
	cp := *e
	if e.Re != nil {
		re := *e.Re
		cp.Re = &re
	}
	return &cp
}

func (sp *Super) snapshotForMessagesLocked() messagesSnapshot {
	snap := messagesSnapshot{
		active:  sp.recentTopicsLocked(time.Now().Add(-activeTopicsWindow), activeTopicsMax),
		db:      sp.db,
		memDir:  sp.memDir(),
		minMemN: math.MaxInt64,
	}
	snap.byEntry, snap.byTrigger = sp.snapshotUserDeliveryMetaLocked()
	if len(sp.st.Entries) > 0 {
		snap.shadowedIDs = make(map[string]struct{}, len(sp.st.Entries))
		for _, e := range sp.st.Entries {
			if e == nil {
				continue
			}
			if e.ID != "" {
				snap.shadowedIDs[e.ID] = struct{}{}
				if n := idNum(e.ID); n > 0 && n < snap.minMemN {
					snap.minMemN = n
				}
			}
			if isConversationEntryForMemory(e) {
				snap.memEntries = append(snap.memEntries, cloneEntryForMemory(e))
			}
		}
	}
	return snap
}

func fetchConversationPage(db *sql.DB, beforeN int64, limit int) (entries []*Entry, minN int64, fetched int, err error) {
	rows, err := db.Query(recentConvPageQuery, beforeN, limit)
	if err != nil {
		return nil, beforeN, 0, err
	}
	defer rows.Close()
	minN = beforeN
	for rows.Next() {
		var n int64
		var raw string
		if err := rows.Scan(&n, &raw); err != nil {
			return nil, minN, fetched, err
		}
		fetched++
		if n < minN {
			minN = n
		}
		var e Entry
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			continue
		}
		cp := e
		entries = append(entries, &cp)
	}
	if err := rows.Err(); err != nil {
		return nil, minN, fetched, err
	}
	return entries, minN, fetched, nil
}

func lookupEntryByID(db *sql.DB, id string) (*Entry, error) {
	var raw string
	err := db.QueryRow(`SELECT data FROM entries WHERE id = ?`, id).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var e Entry
	if err := json.Unmarshal([]byte(raw), &e); err != nil {
		return nil, err
	}
	return &e, nil
}

// lookupEarliestExplicitReply returns the earliest trimmed (n < beforeN)
// same-thread Duomu reply that explicitly quotes user via Re.Entry.
func lookupEarliestExplicitReply(db *sql.DB, user *Entry, beforeN int64) (*Entry, error) {
	if db == nil || user == nil || user.ID == "" || beforeN <= 1 {
		return nil, nil
	}
	rows, err := db.Query(earliestTrimmedExplicitReplyQuery, user.ID, beforeN)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var e Entry
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			continue
		}
		if canPairUserWithCollie(user, &e) {
			cp := e
			return &cp, nil
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return nil, nil
}

// needsHistoryBackfill reports whether older SQLite pages may still contribute
// turns or missing preceding Human prompts for any kept unquoted Duomu reply
// whose thread has not yet encountered an earlier same-thread Duomu reply
// inside the loaded window.
func needsHistoryBackfill(candidates []*Entry, turns []conversationTurn, maxTurns int) bool {
	if len(turns) < maxTurns {
		return true
	}
	kept := selectAndOrderTurns(turns, maxTurns)
	for _, t := range kept {
		if t.Collie == nil || len(t.Users) > 0 || collieReplyTargetKind(t.Collie) != collieTargetAdjacency {
			continue
		}
		th := normalizeConversationThread(t.Collie.Thread)
		closedInWindow := false
		for j := t.lastPos - 1; j >= 0; j-- {
			if normalizeConversationThread(candidates[j].Thread) == th && candidates[j].Role == "collie" {
				closedInWindow = true
				break
			}
		}
		if !closedInWindow {
			return true
		}
	}
	return false
}

func deliveredBatchEntries(byEntry map[string]userDeliveryMeta) map[string][]string {
	if len(byEntry) == 0 {
		return nil
	}
	var byBatch map[string][]string
	for eid, meta := range byEntry {
		if eid == "" || meta.state != userDeliveryDelivered || meta.batchKey == "" {
			continue
		}
		ensureMap(&byBatch)
		byBatch[meta.batchKey] = append(byBatch[meta.batchKey], eid)
	}
	return byBatch
}

func sortCandidatesByID(entries []*Entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		return idNum(entries[i].ID) < idNum(entries[j].ID)
	})
}

// collectConversationTurns resolves up to maxTurns recent bidirectional turns
// from the in-memory snapshot, backfilling older pages from SQLite via the
// indexed cursor outside Super.mu and completing any trimmed same-batch or
// explicitly quoted Human entries before final grouping and turn selection.
func collectConversationTurns(snap messagesSnapshot, maxTurns int) ([]conversationTurn, error) {
	candidates := make([]*Entry, 0, len(snap.memEntries))
	seen := make(map[string]struct{}, len(snap.shadowedIDs))
	for id := range snap.shadowedIDs {
		seen[id] = struct{}{}
	}
	candidates = append(candidates, snap.memEntries...)
	turns := groupConversationTurns(candidates, snap.byEntry, snap.byTrigger)

	if snap.db != nil {
		cursor := snap.minMemN
		pagesUsed := 0
		exhausted := cursor <= 1
		byBatch := deliveredBatchEntries(snap.byEntry)
		dbCache := map[string]*Entry{}
		replyOwnerChecked := map[string]bool{}

		lookupCached := func(id string) (*Entry, error) {
			if e, ok := dbCache[id]; ok {
				return e, nil
			}
			e, err := lookupEntryByID(snap.db, id)
			if err != nil {
				return nil, err
			}
			dbCache[id] = e
			return e, nil
		}

		for {
			for !exhausted && pagesUsed < recentMessagesMaxSQLPages && needsHistoryBackfill(candidates, turns, maxTurns) {
				rows, nextCursor, fetched, err := fetchConversationPage(snap.db, cursor, recentMessagesSQLPage)
				if err != nil {
					return nil, err
				}
				pagesUsed++
				added := false
				for _, e := range rows {
					if e.ID != "" {
						if _, dup := seen[e.ID]; dup {
							continue
						}
						seen[e.ID] = struct{}{}
					}
					if !isConversationEntryForMemory(e) {
						continue
					}
					candidates = append(candidates, e)
					added = true
				}
				if added {
					sortCandidatesByID(candidates)
					turns = groupConversationTurns(candidates, snap.byEntry, snap.byTrigger)
				}
				if fetched < recentMessagesSQLPage || nextCursor >= cursor {
					exhausted = true
					break
				}
				cursor = nextCursor
			}

			// Complete any trimmed entries from known delivered batches or
			// explicit same-thread Re.Entry quotes referenced by kept turns
			// before final grouping and turn selection.
			kept := selectAndOrderTurns(turns, maxTurns)
			added := false
			addEntry := func(id string, e *Entry) {
				if id != "" {
					seen[id] = struct{}{}
				}
				if e.ID != "" {
					seen[e.ID] = struct{}{}
				}
				candidates = append(candidates, e)
				added = true
			}

			for _, t := range kept {
				for _, u := range t.Users {
					m := lookupUserMeta(u, snap.byEntry, snap.byTrigger)
					if m.state == userDeliveryDelivered && m.batchKey != "" {
						th := normalizeConversationThread(u.Thread)
						for _, eid := range byBatch[m.batchKey] {
							if _, ok := seen[eid]; ok {
								continue
							}
							e, err := lookupCached(eid)
							if err != nil {
								return nil, err
							}
							if isConversationEntryForMemory(e) && e.Role == "user" && normalizeConversationThread(e.Thread) == th {
								addEntry(eid, e)
							}
						}
					}
					if u.ID != "" && idNum(u.ID) < snap.minMemN && !replyOwnerChecked[u.ID] {
						replyOwnerChecked[u.ID] = true
						owner, err := lookupEarliestExplicitReply(snap.db, u, snap.minMemN)
						if err != nil {
							return nil, err
						}
						if owner != nil {
							if _, ok := seen[owner.ID]; !ok {
								addEntry(owner.ID, owner)
							}
						}
					}
				}
				if t.Collie != nil && t.refUserID != "" && len(t.Users) == 0 {
					if _, ok := seen[t.refUserID]; !ok {
						e, err := lookupCached(t.refUserID)
						if err != nil {
							return nil, err
						}
						if canPairUserWithCollie(e, t.Collie) {
							addEntry(t.refUserID, e)
						}
					}
				}
			}

			if !added {
				break
			}
			sortCandidatesByID(candidates)
			turns = groupConversationTurns(candidates, snap.byEntry, snap.byTrigger)
		}
	}

	return selectAndOrderTurns(turns, maxTurns), nil
}

// writeMessages records recent Human + Duomu conversation turns and appends a
// compact deduplicated list of active topics from the last 24 hours.
func (sp *Super) writeMessages() {
	if sp == nil {
		return
	}
	sp.msgWriteMu.Lock()
	defer sp.msgWriteMu.Unlock()
	sp.mu.Lock()
	if sp.st == nil {
		sp.mu.Unlock()
		return
	}
	snap := sp.snapshotForMessagesLocked()
	sp.mu.Unlock()

	msgPath := filepath.Join(snap.memDir, "messages.md")
	turns, err := collectConversationTurns(snap, recentMessages)
	if err != nil {
		log.Printf("messages.md history fallback: %v", err)
		if _, statErr := os.Stat(msgPath); statErr == nil {
			return // preserve the last known good snapshot on disk
		}
		turns = selectAndOrderTurns(groupConversationTurns(snap.memEntries, snap.byEntry, snap.byTrigger), recentMessages)
	}
	body := renderMessagesMarkdown(turns, true, snap.active, recentMessagesMaxBytes)
	if sp.checkRouterWritable() != nil {
		return
	}
	if err := os.WriteFile(msgPath, []byte(body), 0o600); err != nil {
		log.Printf("write messages.md: %v", err)
	}
}
