package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// comboModel answers every lane. Whatever it was given it repeats, so a single
// prompt with old text brings that text back into storage.
type comboModel struct {
	prompts []kbModelRequest
	source  string // what to look for, comboSecret itself if empty
	terse   bool   // leave out the fields that then keep their value
}

func (f *comboModel) CompleteJSON(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
	f.prompts = append(f.prompts, req)
	word := comboPublic
	if strings.Contains(req.User, comboSecret+f.source) {
		word = comboSecret
	}
	out := kbBody{"summary": "## 目标\n" + word + "小结", "importance": "P1", "relevance": 80}
	if !f.terse {
		out["one_line"], out["goal"], out["tags"], out["keywords"] = word+"概要", word+"目标", []string{word + "标签"}, []string{word + "词"}
	}
	switch req.Lane {
	case kbLaneCompress, kbLaneProjectRefresh:
		if req.Lane == kbLaneCompress {
			out["points"] = []kbBody{}
		} else {
			out["kind"], out["status"] = "short", "active"
		}
	case kbLaneTopic:
		out = kbBody{"points": []kbBody{{"topic": word + "专题", "kind": "fact", "text": word + "结论"}}}
	case kbLaneTopicMerge:
		out = kbBody{"note": word + "说明", "ops": []kbBody{{"op": "add", "from": []string{"c1"}, "kind": "fact", "text": word + "结论"}}}
	default:
		out = kbBody{"projects": []kbBody{}, "results": []kbBody{}, "pairs": []kbBody{}, "docs": []kbBody{}}
	}
	return json.Marshal(out)
}

// generate runs all lanes until nothing is due any more.
func (c kbCombo) generate(model *comboModel) {
	c.Helper()
	c.kb.executor = model
	in := c.kb.ingest
	for range 4 {
		// Each round starts after every quiet window and cooldown.
		next := c.kb.clock().Add(48 * time.Hour)
		c.kb.clock = func() time.Time { return next }
		c.check(in.scheduleGeneration())
		c.check(in.scheduleTopicMerges())
		c.check(in.scheduleProjectRefresh())
		c.check(in.scheduleProjectTopicDistill())
		c.check(in.runDueJobs(c.Context(), 100))
	}
}

func (c kbCombo) checkPrompts(stage string, model *comboModel) {
	c.Helper()
	if len(model.prompts) == 0 {
		c.Errorf("%s: no lane ran", stage)
	}
	for _, p := range model.prompts {
		if i := strings.Index(p.User, comboSecret); i >= 0 {
			c.Errorf("%s: old text was given to the model again (%s): …%s…", stage, p.Lane, clip(p.User[max(0, i-100):], 240))
		}
	}
}

// The summary, labels and points of a conversation were written while it held
// another one. Neither a page nor a prompt may use them once that one is gone.
func TestKBRetiredTextNeverReturns(t *testing.T) {
	for name, retire := range map[string]func(c kbCombo, mergeID string){
		"split and trashed": func(c kbCombo, id string) {
			c.unmerge(id)
			c.post("/api/kb/trash", "", kbBody{"object_id": c.hidden}, http.StatusOK)
		},
		"split and purged": func(c kbCombo, id string) {
			c.unmerge(id)
			c.exec("UPDATE kb_objects SET expire_at=1 WHERE object_id=?", c.hidden)
			c.check(c.kb.purgeExpiredKBObjects(c.kb.clock()))
		},
		"split and forgotten": func(c kbCombo, id string) {
			c.unmerge(id)
			c.post("/api/kb/sources/forget", "", kbBody{"source": "ext:larkx"}, http.StatusOK)
		},
		"forgotten while merged": func(c kbCombo, _ string) {
			c.post("/api/kb/sources/forget", "", kbBody{"source": "ext:larkx"}, http.StatusOK)
		},
	} {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			var mergeID, primary string
			c := newKBCombo(t, comboScene{func(c kbCombo) (string, string) {
				a, b := c.rooms()
				if !strings.Contains(name, "forgotten") {
					// Conversations of one app are summarized together.
					a = kbObjectIDFor(c.say("ext:larkx", "open1", "p1", "Alice", comboPublic+"原话"))
				}
				// A link made by a person says nothing about when text was taken.
				c.exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at) VALUES('work',?,?,'active','user','',?)`,
					a, kbDerivedLinkRelation, c.kb.clock().Unix())
				primary, mergeID = a, c.merge(a, b, kbKindChat)
				return b, "work"
			}})
			// Names of topics and tags are offered to every conversation. Only
			// the one that holds the secret line may repeat it.
			c.generate(&comboModel{source: "原话"})
			if strings.Contains(name, "forgotten") {
				c.cacheProfile(primary, comboSecret+"小结") // older versions mixed apps, too
			}
			if !strings.Contains(fmt.Sprint(c.surfaces()), comboSecret+"小结") {
				t.Fatal("the merged conversation was never summarized")
			}
			retire(c, mergeID)
			c.checkHidden("before the next generation", "/trash")
			tags, err := kbTopTags(c.db, kbTopTagsLimit)
			c.check(err)
			if strings.Contains(fmt.Sprint(tags), comboSecret) {
				t.Errorf("tags offered to the model: %v", tags)
			}
			after := &comboModel{terse: true}
			c.generate(after)
			c.checkPrompts("after", after)
			c.checkHidden("after the next generation", "/trash")
			obj, err := (&kbObjectStore{db: c.db}).get(primary)
			c.check(err)
			if text, err := c.kb.usableSummary(c.db, obj); err != nil || !strings.Contains(text, comboPublic) {
				t.Errorf("the remaining conversation has no summary again: %q %v", text, err)
			}
		})
	}
}

// An archive may outlive its last line, for instance because it is also known
// from another app. Its text is retired like any other.
func TestKBForgetRetiresArchiveWithoutLines(t *testing.T) {
	c := kbCombo{kbMatrix: newKBMatrix(t, false)}
	_, b := c.rooms()
	c.cacheProfile(b, kbCombinedSecret)
	c.exec("DELETE FROM search_docs WHERE doc_id=?", "kb:chat:"+b) // Its rows come from receipts.
	c.exec("INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at) VALUES(?,'ext:wechat','other','1',1,1)", b)
	c.post("/api/kb/sources/forget", "", kbBody{"source": "ext:larkx"}, http.StatusOK)
	if got := c.profileReads(b); strings.Contains(got, kbCombinedSecret) {
		t.Errorf("forgotten text is still shown: %s", got)
	}
}

// The same for a document, whose stored fields were shown by the single-kind
// list without any check.
func TestKBRetiredDocumentFieldsAreNotListed(t *testing.T) {
	m := newKBMatrix(t, false)
	for _, id := range []string{"docA", "docB"} {
		seedKBNode(t, m.Super, id, kbKindDoc, "文档"+id)
	}
	id, err := m.kb.mergeObjects("docA", "docB", kbKindDoc)
	m.check(err)
	combine := func() {
		m.cacheProfile("docA", kbCombinedSecret)
		m.exec("DELETE FROM search_docs WHERE doc_id='kb:doc:docA'") // Its rows come from receipts.
	}
	combine()
	list := func() string {
		_, body := m.request("GET", "/api/kb/entries?kind=doc", "", "")
		_, found := m.request("GET", "/api/kb/entries?kind=doc&q="+kbCombinedSecret, "", "")
		return body + found
	}
	if !strings.Contains(list(), kbCombinedSecret) {
		t.Fatal("the summary was never listed")
	}
	// Earlier versions retired the archive but left its fields as they were.
	m.exec("UPDATE kb_objects SET output_hash=? WHERE object_id='docA'", kbSummaryInvalidated)
	if got := list() + m.profileReads("docA"); strings.Contains(got, kbCombinedSecret) {
		t.Errorf("retired text is still shown: %s", got)
	}
	combine()
	m.post("/api/kb/merges/unmerge", "", kbBody{"merge_id": id}, http.StatusOK)
	m.post("/api/kb/trash", "", kbBody{"object_id": "docB"}, http.StatusOK)
	if got := list() + m.profileReads("docA"); strings.Contains(got, kbCombinedSecret) {
		t.Errorf("text of the split document is still shown: %s", got)
	}
}

// Aliases of a topic are generated as well and went into the merge prompt.
func TestKBTopicMergePromptLeavesOutHiddenAliases(t *testing.T) {
	c := newKBCombo(t, comboScene{func(c kbCombo) (string, string) {
		_, b := c.rooms()
		c.distill(b, kbKindChat, comboSecret, "旧")
		return b, "work"
	}})
	topicID := "auto-topic-" + kbHash(kbNormName("共同主题"))
	meta, err := loadKBEntityMeta(c.db, topicID)
	c.check(err)
	meta.Aliases, meta.Dirty = []string{comboSecret + "别名"}, true
	c.check(saveKBEntityMetaTx(c.db, meta))
	c.post("/api/kb/trash", "", kbBody{"object_id": c.hidden}, http.StatusOK)
	public, err := (&kbObjectStore{db: c.db}).get(kbSafeID("ext:wechat-always"))
	c.check(err)
	tx, err := c.db.Begin()
	c.check(err)
	c.check(c.kb.ingest.fileTopicCandidatesTx(t.Context(), tx, public, json.RawMessage(`{"points":[{"topic":"共同主题","kind":"fact","text":"新候选"}]}`)))
	c.check(tx.Commit())
	model := &comboModel{}
	c.kb.executor = model
	topic, err := (&kbObjectStore{db: c.db}).get(topicID)
	c.check(err)
	_, err = c.kb.ingest.generateTopicMerge(t.Context(), topic)
	c.check(err)
	c.checkPrompts("topic merge", model)
}

// A merge only adds lines. What was written about the primary stays true and is
// the basis of the next summary.
func TestKBMergeKeepsThePrimarySummary(t *testing.T) {
	m := newKBMatrix(t, false)
	seedKBNode(t, m.Super, "chat2", kbKindChat, "第二会话")
	m.exec("UPDATE kb_objects SET path='chats/open/messages.md' WHERE object_id='open'")
	m.cacheProfile("open", "own-open")
	_, err := m.kb.mergeObjects("open", "chat2", kbKindChat)
	m.check(err)
	obj, err := (&kbObjectStore{db: m.db}).get("open")
	m.check(err)
	if text, err := m.kb.usableSummary(m.db, obj); err != nil || text != "own-open" {
		t.Errorf("summary after a merge: %q %v", text, err)
	}
	if got := m.profileReads("open"); !strings.Contains(got, "own-open") {
		t.Errorf("summary no longer shown: %s", got)
	}
}

// Without its summary a conversation starts over, including what is older than
// the limit for one that has never been read.
func TestKBRetiredSummaryIsRebuiltFromAllLines(t *testing.T) {
	c := kbCombo{kbMatrix: newKBMatrix(t, false)}
	at := c.kb.clock().AddDate(0, 0, -3*kbCompressFirstLookbackDays)
	ev := kbEvent{Source: "ext:wechat", Ref: "old", ChatName: "旧会话", MsgID: "1", ChatKind: "dm", Text: "早期结论", At: at}
	c.check(c.kb.ingest.enqueue(ev))
	c.check(c.kb.ingest.drainDue(t.Context(), 10))
	ev.MsgID, ev.Text, ev.At = "2", "近期消息", c.kb.clock()
	c.check(c.kb.ingest.enqueue(ev))
	c.check(c.kb.ingest.drainDue(t.Context(), 10))
	news := func() string {
		obj, err := (&kbObjectStore{db: c.db}).get(kbObjectIDFor(ev))
		c.check(err)
		batch, err := c.kb.ingest.rollingCompressNews(c.db, obj)
		c.check(err)
		return batch.news
	}
	if got := news(); strings.Contains(got, "早期结论") {
		t.Errorf("the first reading went back too far: %s", got)
	}
	c.exec("UPDATE kb_objects SET output_hash=? WHERE object_id=?", kbSummaryInvalidated, kbObjectIDFor(ev))
	if got := news(); !strings.Contains(got, "早期结论") || !strings.Contains(got, "近期消息") {
		t.Errorf("lines missing from the new start: %s", got)
	}
}

// A document that was there before two conversations were merged and split has
// nothing to do with the other one.
func TestKBSplitKeepsUnrelatedDocument(t *testing.T) {
	c := kbCombo{kbMatrix: newKBMatrix(t, false)}
	now := c.kb.clock()
	c.kb.clock = func() time.Time { return now }
	a := kbObjectIDFor(c.say("ext:larkx", "open1", "p1", "Alice", comboPublic+"原话 "+comboOwnURL))
	b := kbObjectIDFor(c.say("ext:larkx", "secret1", "s1", "Bob", comboSecret+"原话"))
	var doc string
	c.check(c.db.QueryRow("SELECT object_id FROM kb_items WHERE source_chat_id=?", a).Scan(&doc))
	link := func() (evidence string, at int64) {
		c.check(c.db.QueryRow("SELECT evidence,updated_at FROM kb_links WHERE from_id=? AND to_id=? AND relation=?", doc, a, kbDerivedLinkRelation).Scan(&evidence, &at))
		return evidence, at
	}
	evidence, at := link()
	now = now.Add(time.Hour)
	id := c.merge(a, b, kbKindChat)
	now = now.Add(time.Hour)
	c.unmerge(id)
	if e, u := link(); e != evidence || u != at {
		t.Errorf("link changed: %q %d -> %q %d", evidence, at, e, u)
	}
	c.post("/api/kb/trash", "", kbBody{"object_id": b}, http.StatusOK)
	if code, body := c.request("GET", "/api/kb/entries/"+doc, "", ""); code != http.StatusOK {
		t.Errorf("unrelated document: %d %s", code, body)
	}
}

// Removing an archive from a topic is a decision that no fold may undo.
func TestKBMergeNeverRestoresRemovedLink(t *testing.T) {
	for _, kind := range []string{kbKindChat, kbKindProject} {
		for _, removedPrimary := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/primary=%v", kind, removedPrimary), func(t *testing.T) {
				m := newKBMatrix(t, false)
				seedKBNode(t, m.Super, "removed", kind, "移出的")
				seedKBNode(t, m.Super, "linked", kind, "关联的")
				seedKBNode(t, m.Super, "about", kbKindTopic, "相关主题")
				seedKBLink(t, m.Super, "about", "removed", kbDerivedLinkRelation)
				seedKBLink(t, m.Super, "about", "linked", kbDerivedLinkRelation)
				m.exclude("about", "removed")
				primary, merged := "linked", "removed"
				if removedPrimary {
					primary, merged = merged, primary
				}
				_, err := m.kb.mergeObjects(primary, merged, kind)
				if !errors.Is(err, errKBMergeRestoresLink) || !strings.Contains(fmt.Sprint(err), "相关主题") {
					t.Fatalf("merge: %v", err)
				}
				assertKBSourceTestCount(t, m.db, "SELECT count(*) FROM kb_links WHERE from_id='about' AND to_id='removed' AND state='excluded'", 1)
				assertKBSourceTestCount(t, m.db, "SELECT count(*) FROM kb_merges", 0)
				// Once both sides agree there is nothing left to lose.
				m.exclude("about", "linked")
				if _, err := m.kb.mergeObjects(primary, merged, kind); err != nil {
					t.Fatalf("merge after settling the links: %v", err)
				}
				assertKBSourceTestCount(t, m.db, "SELECT count(*) FROM kb_links WHERE from_id='about' AND to_id='"+primary+"' AND state='excluded'", 1)
			})
		}
	}
}

// The nightly pass neither asks the model about such a pair nor merges it.
func TestKBDedupeSkipsPairWithRemovedLink(t *testing.T) {
	sp := kbB3TestSuper(t)
	seedKBNode(t, sp, "chat-1", kbKindChat, "会话")
	seedKBNode(t, sp, "about", kbKindTopic, "相关主题")
	for id, title := range map[string]string{"auto-project-a": "Storage Shard", "auto-project-b": "Storage Platform"} {
		seedAutoProject(t, sp, id, title, kbEntityMeta{OneLine: "Storage"})
		seedKBLink(t, sp, id, "chat-1", kbDerivedLinkRelation)
		seedKBLink(t, sp, "about", id, kbDerivedLinkRelation)
	}
	f := kbRepairFixture{t, sp}
	asked := 0
	sp.kb.executor = &kbB3FuncExecutor{fn: func(context.Context, kbModelRequest) (json.RawMessage, error) {
		asked++
		return json.RawMessage(`{"same":true,"sure":true,"keep":"A","reason":"同一项目"}`), nil
	}}
	f.exec("UPDATE kb_links SET state='excluded',holder='user' WHERE from_id='about' AND to_id='auto-project-a'")
	if n, err := sp.kb.dedupeProjects(t.Context(), 5); err != nil || n != 0 || asked != 0 {
		t.Errorf("merged %d, asked %d, %v", n, asked, err)
	}
	f.exec("UPDATE kb_links SET state='active',holder='pipeline' WHERE from_id='about' AND to_id='auto-project-a'")
	if n, err := sp.kb.dedupeProjects(t.Context(), 5); err != nil || n != 1 || asked != 1 {
		t.Errorf("without the conflict: merged %d, asked %d, %v", n, asked, err)
	}
}

// A shared link has no lines of its own, so its search entry is rendered again.
func TestKBSplitDocumentLosesTheOtherText(t *testing.T) {
	c := kbCombo{kbMatrix: newKBMatrix(t, false)}
	chat := kbObjectIDFor(c.say("ext:larkx", "open1", "p1", "Alice", comboPublic+"原话 "+comboOwnURL))
	var doc string
	c.check(c.db.QueryRow("SELECT object_id FROM kb_items WHERE source_chat_id=?", chat).Scan(&doc))
	seedKBNode(t, c.Super, "written", kbKindDoc, "正文")
	c.exec("INSERT INTO kb_receipts(source,ref,line_hash,body_hash,object_id,path,ts) VALUES('ext:larkx','written','h','h','written','docs/written/messages.md',1)")
	id := c.merge(doc, "written", kbKindDoc)
	c.exec("UPDATE search_docs SET body=body||? WHERE doc_id=?", " "+kbCombinedSecret, "kb:doc:"+doc)
	c.unmerge(id)
	hits, err := c.kb.kbSearch(t.Context(), kbCombinedSecret, "", 20, false)
	c.check(err)
	if len(hits) > 0 {
		t.Errorf("text of the other document found: %+v", hits)
	}
	if hits, err = c.kb.kbSearch(t.Context(), "ComboPublicDoc1", "", 20, false); err != nil || len(hits) == 0 {
		t.Errorf("the link itself is no longer found: %v", err)
	}
}

// A shared link that loses text by a split or by forgetting is labelled again,
// once and alone: neither the other links nor a plain conversation cost a call.
func TestKBOnlyAffectedLinkIsLabelledAgain(t *testing.T) {
	for _, way := range []string{"split", "forget", "split conversation"} {
		t.Run(way, func(t *testing.T) {
			c := kbCombo{kbMatrix: newKBMatrix(t, false)}
			const otherURL = "https://team.feishu.cn/docx/ComboPublicDoc2"
			chat := kbObjectIDFor(c.say("ext:larkx", "open1", "p1", "Alice", comboPublic+"原话 "+comboOwnURL+" "+otherURL))
			doc, other := kbItemObjectID(comboOwnURL), kbItemObjectID(otherURL)
			seedKBNode(t, c.Super, "written", kbKindDoc, "正文")
			c.exec("INSERT INTO kb_receipts(source,ref,line_hash,body_hash,object_id,path,ts) VALUES('ext:wechat','written','h','h','written','docs/written/messages.md',1)")
			room := kbObjectIDFor(c.say("ext:wechat", "open2", "p2", "Carol", comboPublic+"另一间"))
			var asked [][]string
			label := "旧标签"
			c.kb.executor = &kbB3FuncExecutor{fn: func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
				var ids []string
				var items []kbBody
				for _, id := range []string{doc, other} {
					if strings.Contains(req.User, id) {
						ids = append(ids, id)
						items = append(items, kbBody{"id": "docs/" + id, "importance": "P1", "relevance": 80, "tags": []string{label}, "note": label})
					}
				}
				asked = append(asked, ids)
				return json.Marshal(kbBody{"items": items})
			}}
			labels := func(id string) []string {
				obj, err := (&kbObjectStore{db: c.db}).get(id)
				c.check(err)
				meta, err := kbReadMeta(c.db, obj)
				c.check(err)
				return meta.Tags
			}
			tag := func(want ...[]string) {
				t.Helper()
				asked = nil
				for range 2 { // the second pass has nothing left to do
					_, err := c.kb.tagDueItems(t.Context(), kbItemsMaxCallsPerTick)
					c.check(err)
				}
				if !slices.EqualFunc(asked, want, slices.Equal) {
					t.Fatalf("model asked about %v, want %v", asked, want)
				}
			}
			tag([]string{doc, other})

			label = "新标签"
			if way == "split conversation" {
				c.unmerge(c.merge(chat, room, kbKindChat))
				tag()
				return
			}
			id := c.merge(doc, "written", kbKindDoc)
			tag() // merging only adds text
			if way == "split" {
				c.unmerge(id)
			} else {
				c.post("/api/kb/sources/forget", "", kbBody{"source": "ext:wechat"}, http.StatusOK)
			}
			if got := labels(doc); len(got) > 0 {
				t.Errorf("old labels still used: %v", got)
			}
			tag([]string{doc})
			if got := labels(doc); !slices.Equal(got, []string{"新标签"}) {
				t.Errorf("labels of the affected link: %v", got)
			}
			if got := labels(other); !slices.Equal(got, []string{"旧标签"}) {
				t.Errorf("labels of the other link: %v", got)
			}
		})
	}
}

// What a person fixed on an archive survives its summary, in lists as well.
func TestKBRetiredArchiveKeepsLockedFields(t *testing.T) {
	m := newKBMatrix(t, false)
	m.cacheProfile("open", kbCombinedSecret)
	meta, err := loadKBEntityMeta(m.db, "open")
	m.check(err)
	meta.OneLine, meta.Tags, meta.LockedFields = "人工概要", []string{"人工标签"}, []string{"one_line", "tags"}
	m.check(saveKBEntityMetaTx(m.db, meta))
	m.exec("UPDATE kb_objects SET output_hash=? WHERE object_id='open'", kbSummaryInvalidated)
	for _, path := range []string{"/api/kb/entries", "/api/kb/entries?kind=chat", "/api/kb/entries/open"} {
		_, body := m.request("GET", path, "", "")
		if !strings.Contains(body, "人工概要") || !strings.Contains(body, "人工标签") || strings.Contains(body, kbCombinedSecret) {
			t.Errorf("%s: %s", path, body)
		}
	}
}

// Filing a failed line late is one more way in. It is refused as long as the
// archive is hidden, for good once it was purged, and works after a restore.
func TestKBLateLineNeverEntersHiddenArchive(t *testing.T) {
	const text = comboSecret + "补回 " + comboURL
	for way, hide := range comboWays {
		if way == "excluded" || way == "forgotten" {
			continue // the first concerns one topic or project; the other has its own test
		}
		for _, folded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/folded=%v", way, folded), func(t *testing.T) {
				t.Parallel()
				c := newKBCombo(t, comboScene{func(c kbCombo) (string, string) {
					_, b := c.rooms()
					if folded {
						home := kbObjectIDFor(c.say("ext:larkx", "home", "h1", "Bob", comboSecret+"主会话"))
						c.merge(home, b, kbKindChat)
						b = home
					}
					return b, "work"
				}})
				hide(c)
				if way == "purged" && !folded {
					// A new message starts the archive again.
					c.say("ext:larkx", "secret1", "s9", "Bob", "后来的消息")
				}
				before := c.counts()
				id := c.failLine("ext:larkx", "secret1", text)
				got := c.reingest(id)
				if strings.Contains(got, `"stored":1`) || c.counts() != before {
					t.Errorf("filed into a hidden archive: %s; %s -> %s", got, before, c.counts())
				}
				c.checkHidden("late line", "/trash")
				if way != "trashed" {
					return
				}
				c.post("/api/kb/trash/restore", "", kbBody{"object_id": c.hidden}, http.StatusOK)
				again := c.reingest(id)
				if hits, err := c.kb.kbSearch(t.Context(), "补回", "", 20, false); err != nil || len(hits) == 0 {
					t.Errorf("not filed after the restore: %s %v", again, err)
				}
			})
		}
	}
}

// Forgetting a source also removes its lines that were never stored.
func TestKBForgottenLineCannotBeFiledLate(t *testing.T) {
	c := kbCombo{kbMatrix: newKBMatrix(t, false)}
	c.rooms()
	id := c.failLine("ext:larkx", "secret1", comboSecret+"补回")
	c.post("/api/kb/sources/forget", "", kbBody{"source": "ext:larkx"}, http.StatusOK)
	got := c.reingest(id)
	if !strings.Contains(got, `"rejected":1`) {
		t.Errorf("reply: %s", got)
	}
	assertKBSourceTestCount(t, c.db, "SELECT count(*) FROM kb_receipts WHERE ref='secret1'", 0)
}

// Without conflicts an exclusion moves along and comes back.
func TestKBMergeCarriesRemovedLink(t *testing.T) {
	m := newKBMatrix(t, false)
	seedKBNode(t, m.Super, "removed", kbKindChat, "移出的")
	seedKBNode(t, m.Super, "other", kbKindChat, "无关的")
	seedKBNode(t, m.Super, "about", kbKindTopic, "相关主题")
	seedKBLink(t, m.Super, "about", "removed", kbDerivedLinkRelation)
	m.exclude("about", "removed")
	state := func(id string, want int) {
		t.Helper()
		assertKBSourceTestCount(t, m.db, "SELECT count(*) FROM kb_links WHERE from_id='about' AND to_id='"+id+"' AND state='excluded'", want)
	}
	id, err := m.kb.mergeObjects("other", "removed", kbKindChat)
	m.check(err)
	state("other", 1)
	m.post("/api/kb/merges/unmerge", "", kbBody{"merge_id": id}, http.StatusOK)
	state("removed", 1)
	state("other", 0)
}

// The title of a topic without points was taken from a chat while it held
// another one. Folding that chat elsewhere must not cut the title loose.
func TestKBRefoldKeepsMixedTitleTied(t *testing.T) {
	c := kbCombo{kbMatrix: newKBMatrix(t, false)}
	now := c.kb.clock()
	c.kb.clock = func() time.Time { return now }
	next := func() { now = now.Add(time.Hour) }
	a, b := c.rooms()
	next()
	id := c.merge(a, b, kbKindChat)
	next()
	seedKBNode(t, c.Super, "titled", kbKindTopic, comboSecret+"标题")
	c.exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at) VALUES('titled',?,?,'active','pipeline','',?)`, a, kbDerivedLinkRelation, now.Unix())
	next()
	c.unmerge(id)
	if !strings.Contains(c.browse(), comboSecret+"标题") {
		t.Fatal("the title is not shown while both archives are visible")
	}
	next()
	home := kbObjectIDFor(c.say("ext:wechat", "always", "a1", "Alice", comboPublic+"常驻"))
	again := c.merge(home, a, kbKindChat)
	c.post("/api/kb/trash", "", kbBody{"object_id": b}, http.StatusOK)
	if strings.Contains(c.browse(), comboSecret) {
		t.Error("the title of the hidden archive is shown")
	}
	c.post("/api/kb/trash/restore", "", kbBody{"object_id": b}, http.StatusOK)
	c.unmerge(again)
	if !strings.Contains(c.browse(), comboSecret+"标题") {
		t.Error("the title did not come back")
	}
}

// Manifests older than merged_id also belong to merges that are still in place.
func TestKBOpenMergeLearnsItsArchiveFromTheManifest(t *testing.T) {
	m := newKBMatrix(t, false)
	seedKBNode(t, m.Super, "chat2", kbKindChat, "第二会话")
	_, err := m.kb.mergeObjects("open", "chat2", kbKindChat)
	m.check(err)
	m.exec("UPDATE kb_merges SET merged_id=''")
	m.check(ensureKBPastMerges(m.db, m.kb.store))
	assertKBSourceTestCount(t, m.db, "SELECT count(*) FROM kb_merges WHERE merged_id='chat2'", 1)
}

func TestKBTimelineHidesDocumentOfRemovedChat(t *testing.T) {
	m := newKBMatrix(t, false)
	seedKBNode(t, m.Super, "chat2", kbKindChat, "第二会话")
	seedKBNode(t, m.Super, "doc2", kbKindDoc, "文档")
	m.exec("INSERT INTO kb_items(object_id,item_kind,canonical_url,source,source_chat_id) VALUES('doc2','doc','https://example.com/doc2','ext:larkx','chat2')")
	seedKBLink(t, m.Super, "doc2", "chat2", kbDerivedLinkRelation)
	seedKBLink(t, m.Super, "proj", "chat2", kbDerivedLinkRelation)
	m.exec("INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at) VALUES('proj','doc2','','d2',?,3)", kbCombinedSecret)
	timeline := func() string {
		_, body := m.request("GET", "/api/kb/entries/proj/timeline", "", "")
		payload, err := m.kb.ingest.buildProjectRefreshInput(m.db, "proj")
		m.check(err)
		return body + fmt.Sprintf("%+v", payload.Input)
	}
	if !strings.Contains(timeline(), kbCombinedSecret) {
		t.Fatal("entry never shown")
	}
	m.exclude("proj", "chat2")
	if got := timeline(); strings.Contains(got, kbCombinedSecret) || !strings.Contains(got, matrixVisible) {
		t.Errorf("timeline after removing the chat: %s", got)
	}
}

// The browser drops cached results when this counter moves.
func TestKBTopicMergeAnnouncesRemovedSearchEntry(t *testing.T) {
	m := newKBMatrix(t, true)
	m.exec("UPDATE kb_objects SET status='trashed' WHERE object_id=?", m.raw) // as on another machine
	before, err := readSearchDeleteGenValue(m.db)
	m.check(err)
	topic, err := (&kbObjectStore{db: m.db}).get("edition")
	m.check(err)
	assertKBSourceTestCount(t, m.db, "SELECT count(*) FROM search_docs WHERE doc_id='kb:topic:edition'", 1)
	m.exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at) VALUES('j','topicmerge','edition','k','running','',1,1)`)
	raw, err := json.Marshal(kbTopicMergeEnvelope{})
	m.check(err)
	m.check(m.kb.ingest.applyTopicMerge(t.Context(), kbJob{ID: "j", Lane: kbLaneTopicMerge, ObjectID: "edition"}, topic, raw))
	assertKBSourceTestCount(t, m.db, "SELECT count(*) FROM search_docs WHERE doc_id='kb:topic:edition'", 0)
	if after, err := readSearchDeleteGenValue(m.db); err != nil || after <= before {
		t.Errorf("counter %d -> %d %v", before, after, err)
	}
}

// Shortening a statement may not change what it finds.
func TestKBFittedQueryFindsTheSame(t *testing.T) {
	for name, scene := range comboScenes {
		for _, way := range []string{"", "trashed", "excluded", "purged"} {
			t.Run(strings.ReplaceAll(name, " ", "_")+"/"+way, func(t *testing.T) {
				t.Parallel()
				c := newKBCombo(t, scene)
				if way != "" {
					comboWays[way](c)
				}
				for what, query := range map[string]string{
					"derived": "SELECT o.object_id FROM kb_objects o WHERE " + kbDerivedVisibleSQL("o.object_id") + " ORDER BY 1",
					"title":   "SELECT o.object_id FROM kb_objects o WHERE " + kbTopicTitleVisible + " ORDER BY 1",
					"origin":  "SELECT o.object_id FROM kb_objects o WHERE " + kbVisibleEvidence + " ORDER BY 1",
					"links":   "SELECT l.from_id||'>'||l.to_id FROM kb_links l JOIN kb_objects o ON o.object_id=l.to_id WHERE " + kbLinkedArchiveVisible + " ORDER BY 1",
				} {
					full, err := kbStringColumn(c.db.Query(query))
					c.check(err)
					fitted, err := kbStringColumn(kbQuery(c.db, query))
					c.check(err)
					if !slices.Equal(full, fitted) {
						t.Errorf("%s: %v, fitted %v", what, full, fitted)
					}
				}
			})
		}
	}
}
