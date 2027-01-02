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
	Withheld map[string]int  `json:"withheld"`       // how many, by reason; never what they were
	Next     int             `json:"next,omitempty"` // the part a read goes on from
}

// kbGroupUnit is one line of a project, one point of a topic or one document.
type kbGroupUnit struct {
	kbGroupResult
	kbGroupOrigin // trouble alone rules the entry out
	ref           string
	heading       string   // the headings a point of a topic is under
	written       []string // what Text was put together from
	titled        bool     // title and heading may be given with it
}

// given is what goes out of the entry.
func (u *kbGroupUnit) given() kbGroupResult {
	r := u.kbGroupResult
	switch {
	case !u.titled:
		r.Title = ""
	case u.heading != "":
		r.Text = u.heading + "\n" + r.Text
	}
	return r
}

// digest is what a model mark was made for. A changed text, name or list makes
// the mark void.
func (u *kbGroupUnit) digest(p *kbGroupPolicy) string {
	raw, err := json.Marshal([]any{kbGroupMarkVersion, p.words, u.kbGroupResult, u.heading, u.names})
	if err != nil {
		return ""
	}
	return kbHash(string(raw))
}

// kbGroupSearch looks through the entries one by one. An entry is returned
// only if its origin, the owner's list, its content and the model all allow it.
func (e *kbEngine) kbGroupSearch(ctx context.Context, in kbGroupQuery) (reply kbGroupReply, err error) {
	reply = kbGroupReply{Results: []kbGroupResult{}, Shown: []kbGroupNote{}, Withheld: map[string]int{}}
	defer func(start time.Time) {
		if took := time.Since(start); took > time.Second {
			log.Printf("knowledge-base group search took %s", took.Round(time.Millisecond))
		}
	}(time.Now())
	policy, err := newKBGroupPolicy(in.Block)
	if err != nil {
		return reply, err
	}
	words := kbGroupWords(in.Query)
	if len(words) == 0 {
		return reply, nil
	}
	units, err := kbGroupUnits(ctx, e.db, e.clock(), policy, func(ref string) string { return in.Groups[ref] })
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
	verdict, err := e.kbGroupVerdict(ctx, policy, units)
	if err != nil {
		return reply, err
	}
	for _, h := range hits {
		if err := ctx.Err(); err != nil {
			return reply, err
		}
		if reason := verdict(h.kbGroupUnit); reason != "" {
			reply.Withheld[reason]++
			continue
		}
		if len(reply.Results) < kbGroupResultLimit {
			given := h.given()
			reply.Results = append(reply.Results, given)
			reply.Shown = append(reply.Shown, kbGroupNote{h.ref, given.Title})
		}
	}
	return reply, nil
}

// kbGroupVerdict returns what tells why an entry is withheld, or "", and has the
// policy withhold what links to a withheld document.
func (e *kbEngine) kbGroupVerdict(ctx context.Context, policy *kbGroupPolicy, units []kbGroupUnit) (func(*kbGroupUnit) string, error) {
	marks, err := kbGroupMarks(ctx, e.db)
	if err != nil {
		return nil, err
	}
	archives := newKBGroupArchives(e.store)
	judge := func(u *kbGroupUnit) string {
		if reason := policy.withhold(u); reason != "" {
			return reason
		}
		switch mark, ok := marks[u.ref]; {
		case !ok || mark.digest == "" || mark.digest != u.digest(policy):
			return kbGroupUnmarked
		case mark.reason != "":
			return kbGroupModelReason(mark.reason)
		}
		return archives.quotedReason(u) // last, as it reads files
	}
	// Every reason belongs in judge: what refuses a document also refuses the
	// entries that link to it. A refusal stands, with the reason it had first.
	refused := map[string]string{} // by ref
	verdict := func(u *kbGroupUnit) string {
		if refused[u.ref] == "" {
			refused[u.ref] = judge(u)
		}
		return refused[u.ref]
	}
	return verdict, policy.addDocuments(ctx, e.db, units, verdict)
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
	given := u.given()
	title, text := index(given.Title), index(given.Text)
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

const kbGroupInspectLimit = 40

type kbGroupInspectItem struct {
	Ref    string `json:"ref"`
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Source string `json:"source,omitempty"`
	Status string `json:"status"` // "allowed", "blocked" or "pending"
	Reason string `json:"reason,omitempty"`
}

type kbGroupInspectReply struct {
	Items   []kbGroupInspectItem `json:"items"`
	Allowed int                  `json:"allowed"`
	Blocked int                  `json:"blocked"`
	Pending int                  `json:"pending"`
}

func kbGroupUnitKind(ref string) string {
	switch {
	case strings.HasPrefix(ref, "log:"):
		return kbKindProject
	case strings.HasPrefix(ref, "point:"):
		return kbKindTopic
	case strings.HasPrefix(ref, "doc:"):
		return kbKindDoc
	default:
		return ""
	}
}

func kbGroupInspectSource(u *kbGroupUnit) string {
	for _, name := range u.current {
		if name != "" && name != u.Title {
			return name
		}
	}
	for _, name := range u.names {
		if name != "" && name != u.Title {
			return name
		}
	}
	return ""
}

// kbGroupInspect shows the owner why entries are allowed, blocked or pending
// without exposing withheld text.
func (e *kbEngine) kbGroupInspect(ctx context.Context, in kbGroupQuery) (kbGroupInspectReply, error) {
	reply := kbGroupInspectReply{Items: []kbGroupInspectItem{}}
	policy, err := newKBGroupPolicy(in.Block)
	if err != nil {
		return reply, err
	}
	units, err := kbGroupUnits(ctx, e.db, e.clock(), policy, func(ref string) string { return in.Groups[ref] })
	if err != nil {
		return reply, err
	}
	verdict, err := e.kbGroupVerdict(ctx, policy, units)
	if err != nil {
		return reply, err
	}
	needle := strings.ToLower(strings.TrimSpace(clipRunesExact(in.Query, kbGroupQueryRunes)))
	for i := range units {
		if err := ctx.Err(); err != nil {
			return reply, err
		}
		u := &units[i]
		reason := verdict(u)
		status := "allowed"
		switch reason {
		case "":
			reply.Allowed++
		case kbGroupUnmarked:
			status = "pending"
			reply.Pending++
		default:
			status = "blocked"
			reply.Blocked++
		}
		source := kbGroupInspectSource(u)
		if needle != "" {
			hay := strings.ToLower(u.Title + "\n" + u.heading + "\n" + source + "\n" + reason)
			if !strings.Contains(hay, needle) {
				continue
			}
		}
		if len(reply.Items) < kbGroupInspectLimit {
			title := u.Title
			if u.heading != "" {
				title = strings.TrimSpace(title + " · " + u.heading)
			}
			reply.Items = append(reply.Items, kbGroupInspectItem{
				Ref: u.ref, Kind: kbGroupUnitKind(u.ref), Title: title,
				Source: source, Status: status, Reason: reason,
			})
		}
	}
	return reply, nil
}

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

// kbOwnerForGroup runs what the hub asks for a colleague, over the same tunnel
// as the rest of the owner protocol: no knowledge-base route leads here.
func kbOwnerForGroup[Q, R any](ctx context.Context, o *kbOwnerRuntime, epoch uint64, in Q, run func(*kbEngine, context.Context, Q) (R, error)) (out R, err error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if o.epoch != epoch {
		return out, errKBOwnerGeneration
	}
	lease, live := o.liveLease()
	if o.engine == nil || !live || !o.engine.isOn() {
		return out, errKBOwnerOffline
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if lease != nil {
		defer context.AfterFunc(lease, cancel)()
	}
	return run(o.engine, ctx, in)
}
