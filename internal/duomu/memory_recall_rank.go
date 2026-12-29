package duomu

import (
	"path"
	"sort"
	"strings"
	"unicode"
)

const (
	recallMinTopics    = 2
	recallHeadingBonus = 2.0 // direct heading evidence outweighs a body occurrence
	recallEntityBonus  = 6.0 // rare, bounded title or filename match
	recallTopicGap     = 1.0 // closer scores require disambiguation
)

type recallCandidate struct {
	hit                  AutoRecallHit
	body, anchor, entity string
	mtime                int64
	topics               int
	score, boost, fit    float64
	dated                bool
}

// CJK substring matching is useful for retrieval but insufficient for identity.
func recallNameMatch(heading, word string) bool {
	if !wholeWordContains(heading, word) {
		return false
	}
	if !strings.ContainsFunc(word, isCJKRune) {
		return true
	}
	for _, token := range strings.FieldsFunc(heading, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		if strings.EqualFold(token, word) {
			return true
		}
	}
	return false
}

func rankRecallTopic(terms []recallTerm, rel, title, body string) recallCandidate {
	heading := title + " " + strings.TrimSuffix(path.Base(rel), ".md")
	var c recallCandidate
	votes := make(map[int]float64)
	var headed, distinct bool
	for _, t := range terms {
		h := wholeWordContains(heading, t.word)
		b := wholeWordContains(body, t.word)
		if !h && !b {
			continue
		}
		if c.anchor == "" {
			c.anchor = t.word
		}
		weight := t.weight
		if h {
			weight += recallHeadingBonus
			headed = true
		}
		if h && t.rare && recallNameMatch(heading, t.word) {
			if c.entity == "" {
				c.entity = t.word
			}
			weight += recallEntityBonus
		}
		distinct = distinct || t.rare
		votes[t.run] = max(votes[t.run], weight)
	}
	c.topics = len(votes)
	if c.entity == "" && (c.topics < recallMinTopics || (!headed && !distinct)) {
		return recallCandidate{}
	}
	if c.entity != "" {
		c.anchor = c.entity
	}
	// Sum in query order to make ties reproducible.
	for _, t := range terms {
		c.score += votes[t.run]
		delete(votes, t.run)
	}
	return c
}

func (sp *Super) selectRecall(q recallQuery, candidates []recallCandidate, budget int) []AutoRecallHit {
	now := sp.now()
	qualified := candidates[:0]
	for _, c := range candidates {
		at := sp.recallDocumentTime(c.hit.Path, c.body, c.mtime, now)
		if strings.HasPrefix(c.hit.Path, "tasks/done/") && c.entity == "" {
			extra := min(recallMaxAgePenalty, max(0, int(now.Sub(at)/recallTaskAge)))
			if c.topics < recallMinTopics+extra {
				continue
			}
		}
		c.fit, c.dated = recallTimeFit(q.when, at, now)
		c.score += c.boost
		qualified = append(qualified, c)
	}
	sort.SliceStable(qualified, func(i, j int) bool {
		if qualified[i].score == qualified[j].score {
			return qualified[i].fit > qualified[j].fit
		}
		return qualified[i].score > qualified[j].score
	})
	var hits []AutoRecallHit
	for len(qualified) > 0 && len(hits) < recallHitLimit {
		best := qualified[0]
		rest := qualified[1:]
		var rivals []recallCandidate
		others := rest[:0]
		for _, c := range rest {
			if best.entity != "" && c.entity != "" && best.entity != c.entity {
				others = append(others, c)
			} else if best.score-c.score < recallTopicGap {
				rivals = append(rivals, c)
			}
		}
		if len(rivals) > 0 {
			rivals = append(rivals, best)
			sort.SliceStable(rivals, func(i, j int) bool { return rivals[i].fit > rivals[j].fit })
			best = rivals[0]
			if !best.dated || best.fit < recallClose || rivals[1].fit >= recallClose || best.fit-rivals[1].fit < recallTimeGap {
				break
			}
		}
		// Do not replace a repeated winner with a weaker runner-up.
		if !q.recent[best.hit.Path] {
			best.hit.Snippet = extractWholeWordSnippet(best.body, best.anchor, min(budget, 480))
			hits = append(hits, best.hit)
		}
		qualified = others
	}
	return hits
}

// Confirmed deliveries and the corresponding chat replies already carry
// recall metadata. Limit reuse to the same topic/project and recent turns.
func (sp *Super) recentRecallPaths(resolved ResolvedProjectScopeConfig) map[string]bool {
	now := sp.now()
	recent := map[string]bool{}
	remember := func(m *AutoRecallMeta) {
		if m == nil || m.Scope != resolved.Key || m.Project != resolved.Project || m.At.After(now) || now.Sub(m.At) > recallRepeatWindow {
			return
		}
		for _, hit := range m.Hits {
			recent[hit.Path] = true
		}
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if last := sp.routerRecall.Last; last != nil && last.Confirmed {
		remember(last.Meta)
	}
	for _, turn := range sp.routerRecall.ByTrigger {
		if turn.Confirmed {
			remember(turn.Meta)
		}
	}
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		e := sp.st.Entries[i]
		if now.Sub(e.At) > recallRepeatWindow {
			break
		}
		if !e.Removed && e.Thread == mainThread {
			remember(e.AutoRecall)
		}
	}
	return recent
}
