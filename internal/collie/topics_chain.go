package collie

import (
	"regexp"
	"strings"
)

var (
	chatQuoteHeaderRe = regexp.MustCompile("^\\[引用 \\d+\\] 聊天消息 ([a-zA-Z0-9_-]+) · [^\\r\\n]+ · [^\\r\\n]+\\r?\\n")
	fileQuoteHeaderRe = regexp.MustCompile("^\\[引用 \\d+\\] [^\\r\\n]+ · (?:第 \\d+(?:–\\d+)? 行|「[^\\r\\n]+」一节) · 版本 [0-9a-f]{7}(?:（预览）)?(?: · 机器 [^\\r\\n（]+)?（[^\\r\\n]+ 读取）\\r?\\n")
	quoteBlockBodyRe  = regexp.MustCompile("^(?:> [^\\r\\n]*(?:\\r?\\n|$))+")
	quoteBlockNoteRe  = regexp.MustCompile("^意见：[^\\r\\n]*(?:\\r?\\n|$)")
)

// chatQuoteEntryIDs extracts deduplicated chat message entry IDs from leading
// quote blocks formatted by web/file-quotes.js (matching renderSent).
func chatQuoteEntryIDs(text string) []string {
	if !strings.HasPrefix(text, "[引用 ") {
		return nil
	}
	var ids []string
	seen := map[string]bool{}
	rest := text
	for rest != "" {
		var hdrLen int
		var chatID string
		if m := chatQuoteHeaderRe.FindStringSubmatchIndex(rest); m != nil {
			hdrLen = m[1]
			chatID = rest[m[2]:m[3]]
		} else if m := fileQuoteHeaderRe.FindStringIndex(rest); m != nil {
			hdrLen = m[1]
		} else {
			break
		}
		body := quoteBlockBodyRe.FindStringIndex(rest[hdrLen:])
		if body == nil {
			break
		}
		if chatID != "" && !seen[chatID] {
			seen[chatID] = true
			ids = append(ids, chatID)
		}
		rest = rest[hdrLen+body[1]:]
		if note := quoteBlockNoteRe.FindStringIndex(rest); note != nil {
			rest = rest[note[1]:]
		}
		if strings.HasPrefix(rest, "\r\n") {
			rest = rest[2:]
		} else if strings.HasPrefix(rest, "\n") {
			rest = rest[1:]
		}
	}
	return ids
}

// topicChainMaxHops bounds quote-chain walks (in edges) for topic inheritance,
// backfill, and topic-reader expansion so read and write share one exact budget.
const topicChainMaxHops = 12

// topicQueryBatch bounds IN (...) variable counts for SQLite queries.
const topicQueryBatch = 200

// triggerLocked finds a trigger in memory, else in the database.
func (sp *Super) triggerLocked(id string) *Trigger {
	if t := sp.st.trigger(id); t != nil {
		return t
	}
	if sp.db != nil {
		if t, err := triggerByID(sp.db, id); err == nil && t != nil {
			return t
		}
	}
	return nil
}

// topicChatQuoteLocked recovers a main-chat user Quote from SQLite when a
// topic reply references a message or chat trigger that was already trimmed
// out of the in-memory window. Worker/timer triggers return nil so their
// existing Quote is never overwritten.
func (sp *Super) topicChatQuoteLocked(reID string) *Quote {
	ref := strings.TrimPrefix(strings.TrimSpace(reID), "#")
	if ref == "" {
		return nil
	}
	userQuote := func(eid string) *Quote {
		e, _ := sp.entryLocked(eid)
		if e != nil && !e.Removed && isMainThread(e.Thread) && e.Role == "user" {
			return &Quote{Entry: e.ID, Who: "你", Text: humanText(e.Text)}
		}
		return nil
	}
	if q := userQuote(ref); q != nil {
		return q
	}
	if t := sp.triggerLocked(ref); t != nil && t.Source == "chat" && t.Ref != "" {
		return userQuote(t.Ref)
	}
	return nil
}

func (sp *Super) mainMemLocked() map[string]*Entry {
	mem := make(map[string]*Entry, len(sp.st.Entries))
	for _, e := range sp.st.Entries {
		if isMainThread(e.Thread) {
			mem[e.ID] = e
		}
	}
	return mem
}

type topicAncestorWalk struct {
	topic    string
	resolved bool
	untagged []*Entry
}

// walkTopicAncestors walks explicit re.entry quotes upward from start up to
// topicChainMaxHops edges. It returns the first explicit or terminal worker
// topic reached, whether the walk resolved within the edge budget, and the
// untagged main-chat talk entries visited along the path. Read and write paths
// share this exact edge budget and undetermined check.
func walkTopicAncestors(start *Entry, lookup func(id string) *Entry, workerTopic func(name string) string) topicAncestorWalk {
	return walkTopicAncestorsWithBudget(start, topicChainMaxHops, nil, lookup, workerTopic)
}

func walkTopicAncestorsWithBudget(start *Entry, maxEdges int, visited map[string]bool, lookup func(id string) *Entry, workerTopic func(name string) string) topicAncestorWalk {
	if start == nil {
		return topicAncestorWalk{resolved: true}
	}
	seen := make(map[string]bool, len(visited)+4)
	for id := range visited {
		seen[id] = true
	}
	res := topicAncestorWalk{resolved: true}
	for cur, edges := start, 0; cur != nil; edges++ {
		if cur.Topic != "" {
			res.topic = cur.Topic
			return res
		}
		if cur.ID != "" {
			if seen[cur.ID] {
				break
			}
			seen[cur.ID] = true
		}
		if isTopicTalkEntry(cur) && cur.ID != "" {
			res.untagged = append(res.untagged, cur)
		}
		if cur.Re != nil {
			if cur.Re.Entry != "" {
				if edges == maxEdges {
					res.resolved = false
					break
				}
				cur = lookup(cur.Re.Entry)
				continue
			}
			if cur.Re.Worker != "" && workerTopic != nil {
				if topic := workerTopic(cur.Re.Worker); topic != "" {
					res.topic = topic
					return res
				}
			}
		}
		if cur.Role == "user" {
			if qIDs := chatQuoteEntryIDs(cur.Text); len(qIDs) > 0 {
				if edges == maxEdges {
					res.resolved = false
					break
				}
				found := ""
				conflict := false
				unresolved := false
				for _, qid := range qIDs {
					if seen[qid] {
						continue
					}
					qEntry := lookup(qid)
					if qEntry == nil {
						continue
					}
					sub := walkTopicAncestorsWithBudget(qEntry, maxEdges-edges-1, seen, lookup, workerTopic)
					if !sub.resolved {
						unresolved = true
						break
					}
					if sub.topic == "" {
						continue
					}
					if found == "" {
						found = sub.topic
					} else if found != sub.topic {
						conflict = true
						break
					}
				}
				if unresolved {
					res.resolved = false
					break
				}
				if !conflict && found != "" {
					res.topic = found
					return res
				}
			}
		}
		if cur.Role == "event" && cur.Ref != "" && workerTopic != nil {
			if topic := workerTopic(cur.Ref); topic != "" {
				res.topic = topic
				return res
			}
		}
		break
	}
	return res
}

type descTopicScan struct {
	unique   string
	conflict bool
	complete bool
}

// resolveEntryTopic returns e's effective topic using one bounded rule shared
// by write-time inheritance and topic-reader expansion: explicit/worker
// ancestor topic within topicChainMaxHops edges wins; exhausting the edge
// budget leaves the entry undetermined (""); confirmed unanchored entries fall
// back to unambiguous, complete downward attribution.
func resolveEntryTopic(e *Entry, lookup func(id string) *Entry, workerTopic func(name string) string, scanDesc func(id string) descTopicScan) string {
	walk := walkTopicAncestors(e, lookup, workerTopic)
	if walk.topic != "" {
		return walk.topic
	}
	if !walk.resolved || len(walk.untagged) == 0 {
		return ""
	}
	for _, u := range walk.untagged {
		d := scanDesc(u.ID)
		if d.conflict || !d.complete {
			return ""
		}
		if d.unique != "" {
			return d.unique
		}
	}
	return ""
}

func (sp *Super) workerTopicLocked(name string) string {
	if w := sp.st.Workers[name]; w != nil {
		return w.Topic
	}
	return ""
}

// entryTopicLocked resolves an entry's topic using the same bounded edge
// budget as the topic reader: explicit topic wins; otherwise walk up up to
// topicChainMaxHops edges; if confirmed unanchored (no tagged ancestor and
// did not hit the hop limit), fall back to unambiguous downward attribution.
func (sp *Super) entryTopicLocked(e *Entry) string {
	var mem map[string]*Entry
	return resolveEntryTopic(e, func(id string) *Entry {
		found, _ := sp.entryLocked(id)
		return found
	}, sp.workerTopicLocked, func(id string) descTopicScan {
		if mem == nil {
			mem = sp.mainMemLocked()
		}
		u, conflict, complete := scanDescendantTopics(sp.db, mem, id, "")
		return descTopicScan{unique: u, conflict: conflict, complete: complete}
	})
}

// topicOfLocked is the topic of a chat entry, a worker or an event (trigger) id.
func (sp *Super) topicOfLocked(id string) string {
	id = strings.TrimPrefix(strings.TrimSpace(id), "#")
	if id == "" {
		return ""
	}
	if e, _ := sp.entryLocked(id); e != nil {
		return sp.entryTopicLocked(e)
	}
	if w := sp.st.Workers[id]; w != nil {
		return w.Topic
	}
	if t := sp.triggerLocked(id); t != nil {
		return sp.triggerTopicLocked(t)
	}
	return ""
}

// triggerTopicLocked: an event is about the message or the worker it refers to.
func (sp *Super) triggerTopicLocked(t *Trigger) string {
	for _, id := range []string{t.Ref, t.From} {
		if id == "" {
			continue
		}
		if e, _ := sp.entryLocked(id); e != nil {
			if topic := sp.entryTopicLocked(e); topic != "" {
				return topic
			}
		}
		if w := sp.st.Workers[id]; w != nil && w.Topic != "" {
			return w.Topic
		}
		// A timer trigger carries the timer ID in Ref/From; without an explicit
		// --topic on the later reply, the timer's own topic must still resolve so
		// its scheduled firing can reopen a manually closed topic.
		if t.Source == "timer" {
			for _, tm := range sp.st.Timers {
				if tm.ID == id {
					if topic := cleanTopic(tm.Topic); topic != "" {
						return topic
					}
				}
			}
		}
	}
	return ""
}

// fileQuotedLocked files untagged messages in the quoted chain under named,
// never crossing another topic's ancestor, never mutating when the edge
// budget expires before confirming an anchor/root, and never claiming an
// untagged ancestor that branches into another topic.
func (sp *Super) fileQuotedLocked(named string, re *Quote, reID ...string) {
	named = cleanTopic(named)
	if named == "" {
		return
	}
	rawRef := ""
	if len(reID) > 0 {
		rawRef = reID[0]
	}
	startID := ""
	if re != nil && re.Entry != "" {
		startID = re.Entry
	} else if ref := strings.TrimPrefix(strings.TrimSpace(rawRef), "#"); ref != "" {
		if e, _ := sp.entryLocked(ref); e != nil {
			startID = e.ID
		} else if t := sp.triggerLocked(ref); t != nil && t.Source == "chat" && t.Ref != "" {
			startID = t.Ref
		}
	}
	if startID == "" {
		return
	}
	start, startIdx := sp.entryLocked(startID)
	if !isTopicTalkEntry(start) || start.Topic != "" {
		return
	}
	inMem := map[string]bool{start.ID: startIdx >= 0}
	// Stop backfilling at removed, non-main-thread, or non-talk ancestors so
	// explicit replies never reach across a deleted message into earlier history.
	walk := walkTopicAncestors(start, func(id string) *Entry {
		q, idx := sp.entryLocked(id)
		if !isTopicTalkEntry(q) {
			return nil
		}
		inMem[q.ID] = idx >= 0
		return q
	}, sp.workerTopicLocked)
	if len(walk.untagged) == 0 || !walk.resolved || (walk.topic != "" && walk.topic != named) {
		return
	}
	claim := len(walk.untagged)
	if walk.topic == "" {
		mem := sp.mainMemLocked()
		for i, c := range walk.untagged {
			if _, conflict, complete := scanDescendantTopics(sp.db, mem, c.ID, named); conflict || !complete {
				claim = i
				break
			}
		}
	}
	var dbUpdated []*Entry
	for _, c := range walk.untagged[:claim] {
		c.Topic = named
		sp.recordTopicChatEntryLocked(c)
		if !inMem[c.ID] {
			dbUpdated = append(dbUpdated, c)
		}
	}
	if len(dbUpdated) > 0 && sp.db != nil {
		pinned := sp.pinnedSetLocked()
		if tx, err := sp.db.Begin(); err == nil {
			ok := true
			for _, u := range dbUpdated {
				if writeEntry(tx, u) != nil {
					ok = false
					break
				}
				if searchEntryIndexable(u) {
					if upsertSearchDoc(tx, searchDocForEntry(u, pinned)) != nil {
						ok = false
						break
					}
				}
			}
			if ok {
				_ = tx.Commit()
			} else {
				_ = tx.Rollback()
			}
		}
	}
}

func isTopicTalkEntry(e *Entry) bool {
	return e != nil && !e.Removed && isMainThread(e.Thread) && (e.Role == "user" || e.Role == "collie")
}
