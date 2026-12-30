package duomu

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// The combination matrix: archives are folded together, everything a pipeline
// writes meanwhile quotes both, they are split or folded again, and then one of
// them disappears. No surface may answer with a word of it, and nothing else
// may be missing.
const (
	comboSecret = "zebrasecret" // every text that rests on the hidden archive
	comboPublic = "maplepublic" // every text that does not
	comboURL    = "https://team.feishu.cn/docx/ComboSecretDoc1"
	comboOwnURL = "https://team.feishu.cn/docx/ComboPublicDoc1"
)

type kbCombo struct {
	kbMatrix
	hidden string // the archive that disappears
	owner  string // a node whose link to it can be removed
}

func (c kbCombo) say(source, ref, id, sender, text string) kbEvent {
	c.Helper()
	ev := kbEvent{Source: source, Ref: ref, ChatName: "房间" + ref, MsgID: id, Sender: sender, SenderID: sender, ChatKind: "dm", Text: text}
	c.check(c.kb.ingest.enqueue(ev))
	c.check(c.kb.ingest.drainDue(c.Context(), 10))
	return ev
}

// failLine is a line that could not be stored when it came; reingest files it.
func (c kbCombo) failLine(source, ref, text string) string {
	c.Helper()
	id := insertLegacyFailedOutboxForTest(c.T, c.db, kbEvent{Source: source, Ref: ref, ChatName: "房间" + ref, MsgID: "late", Sender: "Late",
		SenderID: "Late", ChatKind: "dm", Text: text}, c.kb.clock().Unix()-3600)
	c.kb.ingest.recordOutboxFailReason(id, kbOutboxReasonMissingSearchProject)
	return id
}

func (c kbCombo) reingest(id string) string {
	c.Helper()
	return c.post("/api/super/kb/outbox/reingest", "", kbBody{"event_ids": []string{id}}, http.StatusOK)
}

// distill files what the topic lane would: a new topic known only by a pending
// candidate, and an accepted point in an existing topic. word marks both.
func (c kbCombo) distill(source, kind, word, suffix string) {
	c.Helper()
	obj, err := (&kbObjectStore{db: c.db}).get(source)
	c.check(err)
	for _, point := range []kbTopicPoint{
		{Topic: word + "标题" + suffix, KBPoint: KBPoint{Kind: "fact", Text: word + "候选" + suffix}},
		{Topic: "共同主题", KBPoint: KBPoint{Kind: "fact", Text: word + "要点" + suffix}},
	} {
		raw, err := json.Marshal(map[string]any{"points": []kbTopicPoint{point}})
		c.check(err)
		tx, err := c.db.Begin()
		c.check(err)
		defer tx.Rollback()
		c.check(c.kb.ingest.fileTopicCandidatesTx(c.Context(), tx, obj, raw))
		c.check(tx.Commit())
	}
	c.acceptPending("共同主题")
}

func (c kbCombo) acceptPending(title string) {
	c.Helper()
	topicID := "auto-topic-" + kbHash(kbNormName(title))
	topic, err := (&kbObjectStore{db: c.db}).get(topicID)
	c.check(err)
	points, err := loadKBTopicPoints(c.db, topicID)
	c.check(err)
	pending, err := loadKBTopicPending(c.db, topicID, kbTopicPendingCap)
	c.check(err)
	var ops []kbTopicMergeOp
	for i := range pending {
		ops = append(ops, kbTopicMergeOp{Op: "add", From: []string{fmt.Sprintf("c%d", i+1)}})
	}
	points, _ = applyKBTopicMergeOps(points, pending, ops, 1)
	tx, err := c.db.Begin()
	c.check(err)
	defer tx.Rollback()
	_, err = tx.Exec("DELETE FROM kb_topic_pending WHERE topic_id=?", topicID)
	c.check(err)
	_, err = saveKBTopicPointsTx(c.Context(), tx, topic, points, "", c.kb.clock().Unix())
	c.check(err)
	c.check(tx.Commit())
}

func (c kbCombo) logLine(project, source, text string) {
	c.Helper()
	c.exec("INSERT INTO kb_project_log(project_id,source_id,input_hash,entry_text,created_at) VALUES(?,?,?,?,?)",
		project, source, kbHash(text), text, c.kb.clock().Unix())
}

// refresh stores what a model would answer from the inputs readable right now.
func (c kbCombo) refresh(id string) {
	c.Helper()
	obj, err := (&kbObjectStore{db: c.db}).get(id)
	c.check(err)
	if obj.Kind == kbKindPerson {
		c.check(c.kb.ingest.writePersonSummary(id))
		return
	}
	rows, err := kbProjectLogRowsAfter(c.db, id, 0)
	c.check(err)
	body := "# " + obj.Title
	for _, r := range rows {
		body += "\n" + r.EntryText
	}
	c.cacheProfile(id, body)
}

func newKBCombo(t *testing.T, scene comboScene) kbCombo {
	t.Helper()
	c := kbCombo{kbMatrix: newKBMatrix(t, false)}
	public := kbObjectIDFor(c.say("ext:wechat", "always", "a1", "Alice", comboPublic+"常驻 "+comboOwnURL))
	seedKBNode(t, c.Super, "work", kbKindProject, "主线")
	seedKBLink(t, c.Super, "work", public, kbDerivedLinkRelation)
	c.logLine("work", public, comboPublic+"常驻进展")
	c.distill(public, kbKindChat, comboPublic, "常驻")
	c.refresh("work")
	c.hidden, c.owner = scene.build(c)
	return c
}

var comboWays = map[string]func(c kbCombo){
	"trashed":   func(c kbCombo) { c.post("/api/kb/trash", "", kbBody{"object_id": c.hidden}, http.StatusOK) },
	"sensitive": func(c kbCombo) { c.exec("UPDATE kb_objects SET sensitive=1 WHERE object_id=?", c.hidden) },
	"expired":   func(c kbCombo) { c.exec("UPDATE kb_objects SET expire_at=1 WHERE object_id=?", c.hidden) },
	"purged": func(c kbCombo) {
		c.exec("UPDATE kb_objects SET expire_at=1 WHERE object_id=?", c.hidden)
		c.check(c.kb.purgeExpiredKBObjects(c.kb.clock()))
	},
	"forgotten": func(c kbCombo) {
		c.post("/api/kb/sources/forget", "", kbBody{"source": "ext:larkx"}, http.StatusOK)
	},
	"excluded": func(c kbCombo) {
		c.post("/api/kb/links/exclude", "", kbBody{"from_id": c.owner, "to_id": c.hidden, "relation": kbDerivedLinkRelation}, http.StatusOK)
	},
}

// surfaces reads every registered route for every archive, and gives the text
// under each path. Search echoes the query, so only its hits count.
func (c kbCombo) surfaces() map[string]string {
	c.Helper()
	ids, err := kbStringColumn(c.db.Query("SELECT object_id FROM kb_objects ORDER BY object_id"))
	c.check(err)
	out := map[string]string{}
	read := func(path, pane string, search bool) {
		code, body := c.request("GET", path, pane, "")
		if code >= http.StatusInternalServerError {
			c.Errorf("GET %s: %d %s", path, code, body)
		}
		if search && code == http.StatusOK {
			body = fmt.Sprintf("%+v", c.searchHits(body))
		}
		out[pane+" "+path] = body
	}
	for _, route := range kbMatrixReads {
		panes := []string{""} // the browser API knows no panes
		if strings.HasPrefix(route, "/api/super/") {
			panes = []string{"inside", "outside"}
		}
		for _, pane := range panes {
			switch {
			case strings.HasSuffix(route, "/search"):
				for _, word := range []string{comboSecret, comboPublic, "共同主题", "主线", "同事"} {
					read(route+"?q="+url.QueryEscape(word), pane, true)
				}
			case strings.Contains(route, "{id}"):
				for _, id := range ids {
					read(strings.Replace(route, "{id}", url.PathEscape(id), 1), pane, false)
				}
			default:
				read(route, pane, false)
				if route == "/api/kb/entries" {
					for _, kind := range []string{kbKindChat, kbKindDoc, kbKindTopic, kbKindProject, kbKindPerson} {
						read(route+"?kind="+kind, pane, false)
					}
				}
			}
		}
	}
	// Prompts reach a model whose answers are stored again.
	for _, id := range ids {
		obj, err := (&kbObjectStore{db: c.db}).get(id)
		c.check(err)
		if obj.Kind == kbKindProject && obj.readable() {
			_, prompt, _, err := c.kb.ingest.renderTopicInput(obj, true)
			c.check(err)
			out["prompt "+id] = prompt
		}
	}
	topics, err := kbKnownTopics(c.db, 0)
	c.check(err)
	projects, err := kbKnownProjects(c.db, c.kb.store)
	c.check(err)
	out["known"] = fmt.Sprintf("%+v %+v", topics, projects)
	return out
}

func (c kbCombo) checkHidden(stage string, allowed ...string) {
	c.Helper()
	s := c.surfaces()
	for path, body := range s {
		if slices.ContainsFunc(allowed, func(id string) bool { return id != "" && strings.Contains(path, url.PathEscape(id)) }) {
			continue
		}
		if i := strings.Index(body, comboSecret); i >= 0 {
			c.Errorf("%s: leak in %s: …%s…", stage, path, clip(body[max(0, i-120):], 300))
		}
	}
	c.checkPublic(stage, s)
}

// checkPublic finds what stays readable however the hidden archive goes away.
func (c kbCombo) checkPublic(stage string, s map[string]string) {
	c.Helper()
	for path, want := range map[string]string{
		" /api/kb/map":                                 "常驻",
		" /api/kb/entries":                             comboPublic + "标题常驻",
		" /api/kb/entries/work/timeline":               comboPublic + "常驻进展",
		" /api/kb/entries/ext-wechat-always/material":  comboPublic + "常驻",
		"inside /api/super/kb/search?q=" + comboPublic: comboPublic + "常驻",
	} {
		if !strings.Contains(s[path], want) {
			c.Errorf("%s: %s lost %q: %s", stage, path, want, clip(s[path], 400))
		}
	}
}

// browse is the text of the pages that list everything.
func (c kbCombo) browse() string {
	c.Helper()
	var all strings.Builder
	for _, path := range []string{"/api/kb/map", "/api/kb/entries", "/api/kb/entries/work/timeline"} {
		_, body := c.request("GET", path, "", "")
		all.WriteString(body)
	}
	return all.String()
}

func (c kbCombo) counts() string {
	c.Helper()
	var out strings.Builder
	for _, table := range []string{"kb_objects", "kb_receipts", "kb_topic_points", "kb_topic_pending", "kb_project_log", "kb_links", "kb_items"} {
		var n int
		c.check(c.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n))
		fmt.Fprintf(&out, "%s=%d ", table, n)
	}
	return out.String()
}

// One test for each way, because CI can only spread whole tests over its runners.
func TestKBCombinationNeverRevealsTrashed(t *testing.T)   { comboNeverReveals(t, "trashed") }
func TestKBCombinationNeverRevealsSensitive(t *testing.T) { comboNeverReveals(t, "sensitive") }
func TestKBCombinationNeverRevealsExpired(t *testing.T)   { comboNeverReveals(t, "expired") }
func TestKBCombinationNeverRevealsPurged(t *testing.T)    { comboNeverReveals(t, "purged") }
func TestKBCombinationNeverRevealsForgotten(t *testing.T) { comboNeverReveals(t, "forgotten") }
func TestKBCombinationNeverRevealsExcluded(t *testing.T)  { comboNeverReveals(t, "excluded") }

func TestKBCombinationTestsEveryWay(t *testing.T) {
	tested := []string{"excluded", "expired", "forgotten", "purged", "sensitive", "trashed"}
	if ways := slices.Sorted(maps.Keys(comboWays)); !slices.Equal(ways, tested) {
		t.Fatalf("ways to hide an archive are %v, tests cover %v", ways, tested)
	}
}

func comboNeverReveals(t *testing.T, way string) {
	hide := comboWays[way]
	for name, scene := range comboScenes {
		t.Run(strings.ReplaceAll(name, " ", "_")+"/"+way, func(t *testing.T) {
			t.Parallel()
			c := newKBCombo(t, scene)
			before := c.counts()
			hide(c)
			// Removing one link leaves the archive itself readable, and with it
			// everything that does not run through the removed link.
			if way == "excluded" {
				c.excludedChecks()
				return
			}
			if (way == "trashed" || way == "sensitive" || way == "expired") && c.counts() != before {
				t.Errorf("hiding changed stored data: %s -> %s", before, c.counts())
			}
			c.checkHidden("hidden", "/trash")
			for _, project := range []string{"work", "side"} {
				// Only a project in use is ever regenerated, not a folded shell.
				if obj, err := (&kbObjectStore{db: c.db}).get(project); err == nil && obj.readable() {
					c.refresh(project)
				}
			}
			c.check(c.kb.ingest.reconcileDerivedTopics())
			c.checkHidden("after regeneration and upkeep", "/trash")
		})
	}
}

// excludedChecks looks at the node whose link was removed.
func (c kbCombo) excludedChecks() {
	c.Helper()
	s := c.surfaces()
	for path, body := range s {
		own := strings.Contains(path, "/"+c.owner+"/") || strings.HasSuffix(path, "/"+c.owner) || path == "prompt "+c.owner
		if own && strings.Contains(body, comboSecret) {
			c.Errorf("leak in %s: %s", path, clip(body, 400))
		}
	}
	c.checkPublic("excluded", s)
}

// Nothing is hidden: folding and splitting may not cost a single line, now or
// after the daily upkeep.
func TestKBCombinationKeepsVisibleContent(t *testing.T) {
	for name, scene := range comboScenes {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			c := newKBCombo(t, scene)
			before := c.counts()
			words := func() []string {
				all := c.browse()
				var got []string
				for _, w := range []string{comboSecret + "标题中", comboSecret + "要点中", comboSecret + "进展", comboPublic + "标题前", comboPublic + "要点前", comboPublic + "要点常驻"} {
					var stored bool
					c.check(c.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM kb_objects WHERE title=?1 AND status='active' UNION ALL SELECT 1 FROM kb_topic_points WHERE text=?1 UNION ALL SELECT 1 FROM kb_project_log WHERE entry_text=?1 AND project_id='work')`, w).Scan(&stored))
					if stored && !strings.Contains(all, w) {
						t.Errorf("visible content missing: %s", w)
					}
					if stored {
						got = append(got, w)
					}
				}
				return got
			}
			first := words()
			c.check(c.kb.ingest.reconcileDerivedTopics())
			if again := words(); !slices.Equal(first, again) || c.counts() != before {
				t.Errorf("upkeep changed stored content: %v -> %v, %s -> %s", first, again, before, c.counts())
			}
			s := c.surfaces()
			if !strings.Contains(fmt.Sprint(s), comboSecret) {
				t.Error("the scene never showed the secret")
			}
			c.checkPublic("visible", s)
		})
	}
}

// Restoring brings back exactly what was there.
func TestKBCombinationRestores(t *testing.T) {
	for name, scene := range comboScenes {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			c := newKBCombo(t, scene)
			read := func() string {
				var hits []string
				for _, field := range strings.Split(c.browse(), `"`) {
					if strings.Contains(field, comboSecret) || strings.Contains(field, comboPublic) {
						hits = append(hits, field)
					}
				}
				slices.Sort(hits)
				return strings.Join(hits, "\n")
			}
			before := read()
			comboWays["trashed"](c)
			c.post("/api/kb/trash/restore", "", kbBody{"object_id": c.hidden}, http.StatusOK)
			if after := read(); after != before {
				t.Errorf("restore lost content:\n%s\n---\n%s", before, after)
			}
		})
	}
}

// Conversation recall only knows Duomu's own memory. It must not start reading
// the archive without going through the visibility checks.
func TestKBStaysOutOfConversationRecall(t *testing.T) {
	c := newKBCombo(t, comboScenes["chat split"])
	hits := c.Super.recallMemoryByKeywords([]string{comboSecret}, "", false, "", 20_000)
	if len(hits) != 0 {
		t.Errorf("general search reads the archive: %+v", hits)
	}
}
