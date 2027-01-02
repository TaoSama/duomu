package duomu

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Every order in which three chats can be folded, split, forgotten, hidden and
// restored, up to a number of steps. Whenever chats come together or part, new
// lines arrive and everything a pipeline derives from them is written. Each text
// is unique and remembers whose lines it rests on, which alone decides whether it
// has to be found or must not be.

const (
	enumDepthEnv     = "DUOMU_KB_ENUM_DEPTH"
	enumShardEnv     = "DUOMU_KB_ENUM_SHARD" // "i/n" runs every nth sequence, for several processes
	enumDefaultDepth = 2
	enumParts        = 3 // tests that share the sequences, so that several processes can run them
)

type enumText struct {
	kind, mark string
	from       []string // chats whose lines it quotes
	at         string   // chat it was filed under
	person     string   // whose profile it is
	replaced   bool     // no longer stored, for reasons of its own
}

type enumMerge struct{ primary, merged string }

// enumModel is what a reader of the interface would expect. It knows nothing of
// links, dates or manifests.
type enumModel struct {
	folded            []enumMerge // still in place, oldest first
	hidden, forgotten map[string]bool
	texts             []*enumText
}

var enumChats = []string{"a", "b", "x"}

func (m *enumModel) top(chat string) string {
	for {
		i := slices.IndexFunc(m.folded, func(f enumMerge) bool { return f.merged == chat })
		if i < 0 {
			return chat
		}
		chat = m.folded[i].primary
	}
}

// inside lists the chats whose lines top holds now.
func (m *enumModel) inside(top string) []string {
	return slices.DeleteFunc(slices.Clone(enumChats), func(c string) bool { return m.forgotten[c] || m.top(c) != top })
}

func (m *enumModel) visible(chat string) bool { return !m.forgotten[chat] && !m.hidden[m.top(chat)] }

func (m *enumModel) isTop(chat string) bool { return m.top(chat) == chat }

// gone tells that forgetting left nothing of a chat.
func (m *enumModel) gone(chat string) bool { return m.forgotten[chat] && len(m.inside(chat)) == 0 }

func (m *enumModel) steps() []string {
	var out []string
	for _, p := range enumChats {
		for _, q := range enumChats {
			if p != q && m.isTop(p) && m.isTop(q) && !m.hidden[p] && !m.hidden[q] && !m.gone(p) && !m.gone(q) && !(p == "x" && q == "a" && len(m.folded) == 0) {
				out = append(out, "merge "+p+" "+q)
			}
		}
	}
	for _, f := range m.folded {
		if !m.forgotten[f.merged] {
			out = append(out, "split "+f.primary+" "+f.merged)
		}
	}
	for _, c := range enumChats {
		if !m.forgotten[c] && len(m.forgotten) == 0 {
			out = append(out, "forget "+c)
		}
		if m.isTop(c) && !m.gone(c) {
			if m.hidden[c] {
				out = append(out, "restore "+c)
			} else if len(m.hidden) == 0 {
				out = append(out, "hide "+c)
			}
		}
	}
	return out
}

func (m *enumModel) apply(step string) {
	f := strings.Fields(step)
	switch f[0] {
	case "merge":
		m.folded = append(m.folded, enumMerge{f[1], f[2]})
	case "split":
		m.folded = slices.DeleteFunc(m.folded, func(x enumMerge) bool { return x == enumMerge{f[1], f[2]} })
	case "forget":
		m.forgotten[f[1]] = true
	case "hide":
		m.hidden[f[1]] = true
	case "restore":
		delete(m.hidden, f[1])
	}
}

func newEnumModel() *enumModel {
	return &enumModel{hidden: map[string]bool{}, forgotten: map[string]bool{}}
}

// enumSequences lists every sequence of up to depth steps that starts with a
// fold. All others only repeat what single chats do.
func enumSequences(depth int) (out []string) {
	var walk func(prefix []string)
	walk = func(prefix []string) {
		m := newEnumModel()
		for _, s := range prefix {
			m.apply(s)
		}
		if len(prefix) > 0 {
			out = append(out, strings.Join(prefix, ","))
		}
		if len(prefix) == depth {
			return
		}
		for _, s := range m.steps() {
			if len(prefix) == 0 && !strings.HasPrefix(s, "merge") {
				continue
			}
			walk(append(slices.Clone(prefix), s))
		}
	}
	walk(nil)
	return out
}

type enumRun struct {
	kbCombo
	*enumModel
	mergeIDs map[enumMerge]string
	now      time.Time
	start    int64
	n        int
}

func (r *enumRun) id(chat string) string {
	return kbObjectIDFor(kbEvent{Source: "ext:lark-" + chat, Ref: "room"})
}

func (r *enumRun) add(kind, at string, from []string) *enumText {
	r.n++
	t := &enumText{kind: kind, mark: fmt.Sprintf("zq%s%dz", kind, r.n), at: at, from: from}
	r.texts = append(r.texts, t)
	return t
}

// tick moves the clock on. Some links are dated by the real one.
func (r *enumRun) tick() {
	r.exec("UPDATE kb_links SET updated_at=CASE WHEN updated_at<0 THEN -1 ELSE 1 END*? WHERE abs(updated_at) BETWEEN ? AND ?", r.now.Unix(), r.start-60, r.start+3000)
	r.now = r.now.Add(time.Hour)
}

// talk has a new line arrive in every chat and derives everything from it.
func (r *enumRun) talk() {
	r.tick()
	for _, chat := range enumChats {
		if !r.visible(chat) {
			continue
		}
		line, sender, doc := r.add("line", chat, []string{chat}), r.add("sender", chat, []string{chat}), r.add("doc", chat, []string{chat})
		// Pre-seed the existing person page so raw DM ingest updates its
		// provenance and links (new unqualified senders no longer auto-create).
		hash, err := r.kb.store.hashHandle("ext:lark-"+chat, sender.mark)
		r.check(err)
		senderID := "auto-person-" + hash
		senderPath, err := kbDerivedObjectPath(kbKindPerson, senderID)
		r.check(err)
		r.exec(`INSERT OR IGNORE INTO kb_objects(object_id,kind,path,title,private,last_seen_at,updated_at) VALUES(?,?,?,?,1,?,?)`,
			senderID, kbKindPerson, senderPath, sender.mark, r.now.Unix(), r.now.Unix())
		r.say("ext:lark-"+chat, "room", line.mark, sender.mark, line.mark+" https://team.feishu.cn/docx/"+doc.mark+"PaddedToken12")
	}
	for _, chat := range enumChats {
		from := r.inside(chat)
		if !r.isTop(chat) || r.enumModel.hidden[chat] || len(from) == 0 {
			continue
		}
		id := r.id(chat)
		obj, err := (&kbObjectStore{db: r.db}).get(id)
		r.check(err)
		title, point := r.add("title", chat, from), r.add("point", chat, from)
		r.file(obj, title.mark, r.add("pending", chat, from).mark)
		r.file(obj, "共同主题", point.mark)
		r.acceptPending("共同主题")
		r.logLine("work", id, r.add("log", chat, from).mark)

		// A person only the model saw: filed under the chat, not under a line.
		person := r.add("person", chat, from).mark
		seedKBNode(r.T, r.Super, person, kbKindPerson, person)
		tx, err := r.db.Begin()
		r.check(err)
		defer tx.Rollback()
		_, err = tx.Exec("INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at) VALUES(?,?,?,'sender:x',1,1)", person, "ext:lark-"+chat, id)
		r.check(err)
		_, err = kbInsertGeneratedLink(r.Context(), tx, person, id, "")
		r.check(err)
		_, err = tx.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at) VALUES(?,?,'participates','active','pipeline','',?)`, id, person, r.now.Unix())
		r.check(err)
		r.check(tx.Commit())
		about := r.add("about", chat, from)
		about.person = person
		r.cacheProfile(person, about.mark)
		r.exec("INSERT OR REPLACE INTO kb_entity_meta(object_id,one_line) VALUES(?,?)", person, about.mark)

		for _, t := range r.texts {
			t.replaced = t.replaced || t.kind == "summary" && t.at == chat
		}
		summary := r.add("summary", chat, from).mark
		r.check(r.kb.store.writeText(summaryPathFor(obj), summary))
		r.exec("UPDATE kb_objects SET output_hash=? WHERE object_id=?", kbHash(summary), id)
		meta, err := loadKBEntityMeta(r.db, id)
		r.check(err)
		meta.OneLine = summary
		r.check(saveKBEntityMetaTx(r.db, meta))
	}
	r.tick()
}

func (r *enumRun) file(source *kbObject, topic, text string) {
	raw := fmt.Appendf(nil, `{"points":[{"topic":%q,"kind":"fact","text":%q}]}`, topic, text)
	tx, err := r.db.Begin()
	r.check(err)
	defer tx.Rollback()
	r.check(r.kb.ingest.fileTopicCandidatesTx(r.Context(), tx, source, raw))
	r.check(tx.Commit())
}

func (r *enumRun) do(step string) {
	r.Helper()
	f := strings.Fields(step)
	switch f[0] {
	case "merge":
		r.mergeIDs[enumMerge{f[1], f[2]}] = r.merge(r.id(f[1]), r.id(f[2]), kbKindChat)
	case "split":
		r.unmerge(r.mergeIDs[enumMerge{f[1], f[2]}])
	case "forget":
		r.post("/api/kb/sources/forget", "", kbBody{"source": "ext:lark-" + f[1]}, http.StatusOK)
	case "hide":
		r.post("/api/kb/trash", "", kbBody{"object_id": r.id(f[1])}, http.StatusOK)
	case "restore":
		r.post("/api/kb/trash/restore", "", kbBody{"object_id": r.id(f[1])}, http.StatusOK)
	}
	before := slices.Clone(r.folded)
	group := r.top(f[1])
	together := func(chat string) bool { return r.top(chat) == group }
	touched := map[string]bool{}
	for _, c := range enumChats {
		touched[c] = together(c)
	}
	r.apply(step)
	for _, t := range r.texts {
		switch {
		case t.kind == "pending" && f[0] == "merge" && t.at == f[2], // extracted again under the new primary
			slices.Contains([]string{"summary", "pending", "about"}, t.kind) && touched[t.at] && f[0] == "split", // written again from the lines left
			!slices.Contains([]string{"line", "sender", "doc"}, t.kind) && touched[t.at] && f[0] == "forget":     // no telling which lines it rests on
			t.replaced = true
		}
	}
	if len(before) != len(r.folded) {
		r.talk()
	} else {
		r.tick()
	}
}

// expected is nil if nothing is promised: what cites a folded chat waits until
// its lines have been read again under the new primary.
func (r *enumRun) expected(t *enumText) *bool {
	yes, no := true, false
	if slices.ContainsFunc(t.from, func(c string) bool { return !r.visible(c) }) {
		if t.kind == "person" || t.kind == "sender" {
			return nil // Hiding a chat keeps who took part, see "about" for the rest.
		}
		return &no
	}
	cites := t.kind == "point" || t.kind == "log" || t.kind == "summary" || t.kind == "pending"
	if t.replaced || r.gone(t.at) || cites && !r.isTop(t.at) || r.enumModel.hidden[r.top(t.at)] {
		return nil
	}
	if r.forgotten[t.at] && len(t.from) > 0 && !slices.Contains(t.from, t.at) {
		return nil
	}
	return &yes
}

func (r *enumRun) verify(stage string) {
	r.Helper()
	get := func(path string) string {
		code, body := r.request("GET", path, "", "")
		if code >= http.StatusInternalServerError {
			r.Errorf("%s: GET %s: %d %s", stage, path, code, body)
		}
		return body
	}
	pages := map[string]string{}
	for _, path := range []string{"/api/kb/overview", "/api/kb/map", "/api/kb/tree", "/api/kb/entries", "/api/kb/entries/work/timeline"} {
		pages[path] = get(path)
	}
	for _, kind := range []string{kbKindChat, kbKindDoc, kbKindTopic, kbKindPerson, kbKindProject} {
		pages["list "+kind] = get("/api/kb/entries?kind=" + kind)
	}
	ids, err := kbStringColumn(r.db.Query("SELECT object_id FROM kb_objects WHERE kind IN ('chat','project') OR title LIKE '%zq%' OR title='共同主题' OR object_id IN (SELECT object_id FROM kb_items)"))
	r.check(err)
	for _, id := range ids {
		for _, part := range []string{"", "/material", "/summary", "/sources"} {
			pages["entry"+part+" "+id] = get("/api/kb/entries/" + url.PathEscape(id) + part)
		}
	}
	topics, err := kbKnownTopics(r.db, 0)
	r.check(err)
	projects, err := kbKnownProjects(r.db, r.kb.store)
	r.check(err)
	pages["known"] = fmt.Sprintf("%+v %+v", topics, projects)
	for _, id := range append([]string{"work"}, r.id("a"), r.id("b"), r.id("x")) {
		if obj, err := kbVisibleObject(r.db, id); err == nil {
			_, prompt, _, err := r.kb.ingest.renderTopicInput(obj, true)
			if !errors.Is(err, errKBGenerationIneligible) { // what remains of a forgotten chat
				r.check(err)
			}
			pages["prompt "+id] = prompt
		}
	}
	paths := slices.Sorted(maps.Keys(pages))
	common := "entry auto-topic-" + kbHash(kbNormName("共同主题"))
	for _, t := range r.texts {
		want := r.expected(t)
		if want == nil {
			continue
		}
		found := map[string]bool{}
		for _, path := range paths {
			if strings.Contains(strings.ToLower(pages[path]), t.mark) {
				found[path] = true
			}
		}
		_, body := r.request("GET", "/api/super/kb/search?q="+t.mark, "inside", "")
		if strings.Contains(strings.ToLower(fmt.Sprintf("%+v", r.searchHits(body))), t.mark) {
			found["search"] = true
		}
		about := fmt.Sprintf("%s %s of %v in %s", t.kind, t.mark, t.from, t.at)
		if !*want {
			if t.person != "" && !slices.ContainsFunc(t.from, func(c string) bool { return r.forgotten[c] }) {
				ok, err := kbDerivedVisible(r.db, t.person)
				r.check(err)
				if ok {
					r.Errorf("%s: LEAK %s: the profile counts as visible", stage, about)
				}
			}
			if len(found) > 0 {
				r.Errorf("%s: LEAK %s: %v", stage, about, slices.Sorted(maps.Keys(found)))
			}
			continue
		}
		need := map[string][]string{
			"line":   {"entry/material " + r.id(r.top(t.at)), "search"},
			"sender": {"list person", "search"}, "person": {"list person"},
			"doc": {"list doc", "search"}, "title": {"list topic"},
			"point": {common, "/api/kb/map"}, "log": {"/api/kb/entries/work/timeline", "prompt work"},
			"summary": {"entry/summary " + r.id(t.at)}, "about": {"entry " + t.person, "search"},
		}[t.kind]
		for _, path := range need {
			if !found[path] {
				r.Errorf("%s: LOST %s: not in %s", stage, about, path)
			}
		}
	}
}

// Longer orders that once went wrong, or that nothing shorter covers.
var enumLongSequences = []string{
	"merge a b,forget a,split a b,hide b",
	"merge a b,forget a,split a b,hide b,restore b",
	"merge a b,split a b,merge x a,hide b",
	"merge a b,split a b,merge x a,hide b,restore b,split x a",
	"merge a b,merge x a,split a b,hide b",
	"merge a b,merge x a,split a b,forget b",
	"merge a b,split a b,merge x a,forget b",
	"merge a b,split a b,merge b a,split b a,hide a",
	"merge a b,split a b,hide a",
}

func runKBEnumeration(t *testing.T, sequence string) {
	r := &enumRun{kbCombo: kbCombo{kbMatrix: newKBMatrix(t, false)}, enumModel: newEnumModel(), mergeIDs: map[enumMerge]string{}}
	r.start = time.Now().Unix()
	r.now = time.Now().Add(2 * time.Hour)
	r.kb.clock = func() time.Time { return r.now }
	seedKBNode(t, r.Super, "work", kbKindProject, "主线")
	r.talk()
	for _, step := range strings.Split(sequence, ",") { // shorter ones have a test of their own
		r.do(step)
	}
	r.verify("at once")
	// The nightly upkeep and a refreshed profile change nothing about it.
	r.check(r.kb.ingest.reconcileDerivedTopics())
	for _, text := range r.texts {
		text.replaced = text.replaced || text.kind == "about"
		if obj, err := kbVisibleObject(r.db, text.mark); err == nil && text.kind == "person" {
			r.refresh(obj.ID)
		}
	}
	r.verify("after upkeep")
}

func TestKBVisibilityInEveryOrderPart1(t *testing.T) { runKBEnumerationPart(t, 0) }
func TestKBVisibilityInEveryOrderPart2(t *testing.T) { runKBEnumerationPart(t, 1) }
func TestKBVisibilityInEveryOrderPart3(t *testing.T) { runKBEnumerationPart(t, 2) }

func runKBEnumerationPart(t *testing.T, part int) {
	depth, shard, shards := enumDefaultDepth, 0, 1
	if v := os.Getenv(enumDepthEnv); v != "" {
		var err error
		if depth, err = strconv.Atoi(v); err != nil {
			t.Fatal(err)
		}
	}
	if v := os.Getenv(enumShardEnv); v != "" {
		if _, err := fmt.Sscanf(v, "%d/%d", &shard, &shards); err != nil {
			t.Fatal(err)
		}
	}
	sequences := enumSequences(depth)
	if depth <= enumDefaultDepth {
		sequences = append(sequences, enumLongSequences...)
	}
	for i, sequence := range sequences {
		if i%enumParts != part || i/enumParts%shards != shard {
			continue
		}
		t.Run(strings.ReplaceAll(sequence, " ", "-"), func(t *testing.T) {
			t.Parallel()
			runKBEnumeration(t, sequence)
		})
	}
}
