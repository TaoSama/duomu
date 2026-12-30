package duomu

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"time"
)

const (
	kbGroupResultLimit = 8
	kbGroupQueryRunes  = 200
	kbGroupTitleWeight = 3
	// kbGroupMarkVersion is part of what a mark is valid for: raise it when the
	// model is asked something else, and every entry waits for a new mark.
	kbGroupMarkVersion = "1"
)

type kbGroupQuery struct {
	Query string         `json:"query"`
	Block []kbGroupBlock `json:"block"`
	// Groups has the name of every Feishu group known to have one, by
	// conversation (kbGroupNames). Others are taken for nameless.
	Groups map[string]string `json:"groups"`
}

// kbGroupResult is all a colleague's assistant gets to see of an entry.
type kbGroupResult struct {
	Title string `json:"title,omitempty"`
	Text  string `json:"text,omitempty"`
	Day   string `json:"day,omitempty"`
	URL   string `json:"url,omitempty"`
}

// kbGroupNote names a given entry in the owner's log.
type kbGroupNote struct {
	Ref   string `json:"ref"`
	Title string `json:"title"`
}

type kbGroupReply struct {
	Results  []kbGroupResult `json:"results"`
	Shown    []kbGroupNote   `json:"shown"`
	Withheld map[string]int  `json:"withheld"` // how many, by reason; never what they were
}

// kbGroupUnit is one line of a project, one point of a topic or one document.
type kbGroupUnit struct {
	kbGroupResult
	kbGroupOrigin // trouble alone rules the entry out
	ref           string
}

// digest is what a model mark was made for. A changed text, name or list makes
// the mark void.
func (u *kbGroupUnit) digest(p *kbGroupPolicy) string {
	raw, err := json.Marshal([]any{kbGroupMarkVersion, p.words, u.kbGroupResult, u.names})
	if err != nil {
		return ""
	}
	return kbHash(string(raw))
}

// kbGroupSearch looks through the entries one by one. An entry is returned
// only if its origin, the owner's list, its content and the model all allow it.
func (e *kbEngine) kbGroupSearch(ctx context.Context, in kbGroupQuery) (reply kbGroupReply, err error) {
	reply = kbGroupReply{Results: []kbGroupResult{}, Shown: []kbGroupNote{}, Withheld: map[string]int{}}
	policy, err := newKBGroupPolicy(in.Block)
	if err != nil {
		return reply, err
	}
	words := kbGroupWords(in.Query)
	if len(words) == 0 {
		return reply, nil
	}
	units, err := kbGroupUnits(ctx, e.db, e.clock(), policy, in.Groups)
	if err != nil {
		return reply, err
	}
	type hit struct {
		*kbGroupUnit
		score int
	}
	var hits []hit
	for i := range units {
		if score := units[i].score(words); score > 0 {
			hits = append(hits, hit{&units[i], score})
		}
	}
	if len(hits) == 0 {
		return reply, nil
	}
	slices.SortStableFunc(hits, func(a, b hit) int {
		return cmp.Or(cmp.Compare(b.score, a.score), strings.Compare(b.Day, a.Day), strings.Compare(a.ref, b.ref))
	})
	marks, err := kbGroupMarks(ctx, e.db)
	if err != nil {
		return reply, err
	}
	verdict := func(u *kbGroupUnit) string {
		if reason := policy.withhold(u); reason != "" {
			return reason
		}
		switch mark, ok := marks[u.ref]; {
		case !ok || mark.digest == "" || mark.digest != u.digest(policy):
			return kbGroupUnmarked
		case mark.reason != "":
			return kbGroupModelRefused
		}
		return ""
	}
	if err := policy.addDocuments(ctx, e.db, units, verdict); err != nil {
		return reply, err
	}
	archives := kbGroupArchives{store: e.store, read: map[string]string{}}
	for _, h := range hits {
		if err := ctx.Err(); err != nil {
			return reply, err
		}
		reason := verdict(h.kbGroupUnit)
		if reason == "" { // last, as it reads files
			quoted, err := archives.quoted(h.kbGroupUnit)
			switch {
			case err != nil:
				reason = kbGroupUnreadable
			case quoted:
				reason = kbGroupQuoted
			}
		}
		if reason != "" {
			reply.Withheld[reason]++
			continue
		}
		if len(reply.Results) < kbGroupResultLimit {
			reply.Results = append(reply.Results, h.kbGroupResult)
			reply.Shown = append(reply.Shown, kbGroupNote{h.ref, h.Title})
		}
	}
	return reply, nil
}

func kbGroupWords(query string) []string {
	var words []string
	_, groups := buildFTSQuery(clipRunesExact(query, kbGroupQueryRunes))
	for _, g := range groups {
		words = append(words, g.tokens...)
	}
	slices.Sort(words)
	return slices.Compact(words)
}

// score is zero unless at least half of the words occur.
func (u *kbGroupUnit) score(words []string) (score int) {
	index := func(s string) string { return " " + searchIndexText(s) + " " }
	title, text := index(u.Title), index(u.Text)
	found := 0
	for _, w := range words {
		w = " " + w + " "
		n := 0
		if strings.Contains(title, w) {
			n += kbGroupTitleWeight
		}
		if strings.Contains(text, w) {
			n++
		}
		if n > 0 {
			found++
			score += n
		}
	}
	if found*2 < len(words) {
		return 0
	}
	return score
}

type kbGroupMark struct{ digest, reason string }

func kbGroupMarks(ctx context.Context, db *sql.DB) (map[string]kbGroupMark, error) {
	marks := map[string]kbGroupMark{}
	err := kbGroupRows(ctx, db, `SELECT ref,digest,reason FROM kb_group_marks`, func(scan func(...any) error) error {
		var ref string
		var m kbGroupMark
		if err := scan(&ref, &m.digest, &m.reason); err != nil {
			return err
		}
		marks[ref] = m
		return nil
	})
	return marks, err
}

// groupSearch answers for the hub, over the same tunnel as the rest of the
// owner protocol: no knowledge-base route leads here.
func (o *kbOwnerRuntime) groupSearch(ctx context.Context, epoch uint64, in kbGroupQuery) (kbGroupReply, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if o.epoch != epoch {
		return kbGroupReply{}, errKBOwnerGeneration
	}
	lease, live := o.liveLease()
	if o.engine == nil || !live || !o.engine.isOn() {
		return kbGroupReply{}, errKBOwnerOffline
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if lease != nil {
		defer context.AfterFunc(lease, cancel)()
	}
	start := time.Now()
	reply, err := o.engine.kbGroupSearch(ctx, in)
	if took := time.Since(start); took > time.Second {
		log.Printf("knowledge-base group search took %s", took.Round(time.Millisecond))
	}
	return reply, err
}
