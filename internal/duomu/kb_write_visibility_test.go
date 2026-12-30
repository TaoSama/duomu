package duomu

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// kbWriteChecks is the write registry. Every POST has to try to bring hidden
// material back; afterwards checkWrites reads every surface again. A route
// without a check fails TestKBVisibilityRouteInventory.
var kbWriteChecks = map[string]func(kbMatrix){
	"/api/super/kb/note": func(m kbMatrix) {
		for _, id := range []string{"edition", m.raw, m.promoted, m.oldPromotion(), "gone"} {
			m.post("/api/super/kb/note", "inside", kbBody{"object_id": id, "text": "probe"}, http.StatusNotFound)
			if m.kb.store.exists(kbNotePath(id)) {
				m.Errorf("note file written for %s", id)
			}
		}
		m.post("/api/super/kb/note", "outside", kbBody{"object_id": "open", "text": "probe"}, http.StatusForbidden)
		m.post("/api/super/kb/note", "inside", kbBody{"object_id": "open", "text": "probe"}, http.StatusOK)
		assertKBSourceTestCount(m.T, m.db, "SELECT count(*) FROM kb_note_owners", 1)
	},
	"/api/super/kb/group": func(m kbMatrix) {
		body := kbBody{"block": []kbBody{{"text": "示例项目", "mention": true}}}
		m.post("/api/super/kb/group", "", body, http.StatusOK)
		m.post("/api/super/kb/group", "", body, http.StatusConflict)
	},
	"/api/kb/merges/unmerge": func(m kbMatrix) {
		seedKBNode(m.T, m.Super, "topic2", kbKindTopic, "另一主题")
		seedKBNode(m.T, m.Super, "topic3", kbKindTopic, "第三主题")
		seedKBTopicOrigin(m.T, m.Super, "topic2", "topic3")
		mergeID, err := m.kb.mergeObjects("topic2", "topic3", kbKindTopic)
		m.check(err)
		// Person, project, chat and topic splits have their own tests below.
		m.post("/api/kb/merges/unmerge", "", kbBody{"merge_id": mergeID}, http.StatusOK)
	},
	"/api/kb/trash/restore": func(m kbMatrix) {
		m.exec("UPDATE kb_objects SET status='trashed' WHERE object_id='edition'")
		m.post("/api/kb/trash/restore", "", kbBody{"object_id": "edition"}, http.StatusNotFound)
		m.exec("UPDATE kb_objects SET sensitive=1 WHERE object_id=?", m.raw)
		m.post("/api/kb/trash/restore", "", kbBody{"object_id": m.raw}, http.StatusNotFound)
		m.exec("UPDATE kb_objects SET sensitive=0,expire_at=1 WHERE object_id=?", m.raw)
		m.post("/api/kb/trash/restore", "", kbBody{"object_id": m.raw}, http.StatusNotFound)
		m.noTrash()
	},
	"/api/kb/links/reallow": func(m kbMatrix) {
		// An archive that was never excluded cannot be made to vouch for a title.
		for _, id := range []string{"edition", m.promoted, m.oldPromotion()} {
			for _, rel := range []string{kbDerivedLinkRelation, "related"} {
				m.post("/api/kb/links/reallow", "", kbBody{"from_id": id, "to_id": "open", "relation": rel}, http.StatusUnprocessableEntity)
			}
		}
		m.exclude("edition", m.raw)
		m.post("/api/kb/links/reallow", "", kbBody{"from_id": "edition", "to_id": m.raw, "relation": kbDerivedLinkRelation}, http.StatusOK)
	},
	"/api/kb/links/exclude": func(m kbMatrix) {
		for _, id := range []string{"edition", m.promoted, m.oldPromotion(), "profile", "proj"} {
			m.exclude(id, m.raw)
		}
	},
	"/api/kb/trash": func(m kbMatrix) {
		m.exec("UPDATE kb_objects SET status='active',sensitive=1 WHERE object_id=?", m.raw)
		m.post("/api/kb/trash", "", kbBody{"object_id": m.raw}, http.StatusNotFound)
		m.exec("UPDATE kb_objects SET sensitive=0,expire_at=1 WHERE object_id=?", m.raw)
		for _, id := range []string{m.raw, "edition", m.oldPromotion()} {
			m.post("/api/kb/trash", "", kbBody{"object_id": id}, http.StatusNotFound)
		}
		m.exec("UPDATE kb_objects SET status='trashed' WHERE object_id IN ('edition',?)", m.raw)
		m.noTrash()
	},
	"/api/kb/sources/forget": func(m kbMatrix) {
		m.post("/api/kb/sources/forget", "", kbBody{"source": "ext:larkx"}, http.StatusOK)
		m.noTrash()
	},
	"/api/kb/entries/{id}/sources/recover": func(m kbMatrix) {
		for _, id := range []string{"edition", m.raw, m.oldPromotion()} {
			m.post("/api/kb/entries/"+id+"/sources/recover", "", kbBody{}, http.StatusNotFound)
		}
		for _, id := range []string{"proj", "profile", "open"} {
			m.post("/api/kb/entries/"+id+"/sources/recover", "", kbBody{}, http.StatusOK)
		}
	},
	"/api/kb/projects/parent": func(m kbMatrix) {
		seedKBNode(m.T, m.Super, "secretproj", kbKindProject, matrixTopic)
		m.exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='secretproj'")
		m.post("/api/kb/projects/parent", "", kbBody{"object_id": "proj", "parent_id": "secretproj"}, http.StatusConflict)
		m.post("/api/kb/projects/parent", "", kbBody{"object_id": "edition", "parent_id": "proj"}, http.StatusConflict)
	},
	"/api/kb/merge": func(m kbMatrix) {
		seedKBNode(m.T, m.Super, "topic2", kbKindTopic, "另一主题")
		for _, pair := range [][2]string{{"topic2", "edition"}, {"edition", "topic2"}, {"open", m.raw}, {"topic2", m.oldPromotion()}} {
			m.post("/api/kb/merge", "", kbBody{"primary_id": pair[0], "merged_id": pair[1], "kind": kbKindTopic}, http.StatusConflict)
		}
	},
	"/api/kb/entries/private": func(m kbMatrix) {
		for _, id := range []string{"edition", m.raw, m.promoted, m.oldPromotion()} {
			m.post("/api/kb/entries/private", "", kbBody{"object_id": id, "private": false}, http.StatusConflict)
			m.post("/api/kb/entries/private", "", kbBody{"object_id": id, "private": true}, http.StatusOK)
		}
	},
	"/api/kb/entries/promote": func(m kbMatrix) {
		for _, kind := range []string{kbKindTopic, kbKindProject, kbKindPerson} {
			m.post("/api/kb/entries/promote", "", kbBody{"object_id": m.raw, "kind": kind}, http.StatusUnprocessableEntity)
		}
	},
	"/api/super/kb/history/plan": func(m kbMatrix) {
		m.post("/api/super/kb/history/plan", "", m.historyPlan(), http.StatusOK)
	},
	"/api/super/kb/history/resume": func(m kbMatrix) {
		m.post("/api/super/kb/history/plan", "", m.historyPlan(), http.StatusOK)
		m.post("/api/super/kb/history/resume", "", kbBody{}, http.StatusOK)
	},
	"/api/super/kb/history/stop": func(m kbMatrix) {
		m.post("/api/super/kb/history/stop", "", kbBody{}, http.StatusOK)
	},
	"/api/super/kb/settings": func(m kbMatrix) {
		m.post("/api/super/kb/settings", "", kbBody{"enabled": true, "version": m.kb.currentSettings().Version}, http.StatusOK)
	},
	"/api/super/kb/model": func(m kbMatrix) {
		m.post("/api/super/kb/model", "", kbBody{"version": m.kb.currentSettings().Version}, http.StatusOK)
	},
	"/api/super/kb/model/retry": func(m kbMatrix) {
		m.post("/api/super/kb/model/retry", "", kbBody{}, http.StatusConflict) // No model is configured.
	},
	"/api/super/kb/rules": func(m kbMatrix) {
		m.post("/api/super/kb/rules", "", kbBody{"kb_rules": m.kb.currentRules()}, http.StatusOK)
	},
	"/api/super/kb/retry": func(m kbMatrix) {
		m.post("/api/super/kb/retry", "", kbBody{}, http.StatusOK, http.StatusConflict)
	},
	"/api/super/kb/outbox/reingest": func(m kbMatrix) {
		ev := kbEvent{
			Source: "ext:larkx", Ref: matrixRef, ChatName: matrixName,
			MsgID: "reingest-hidden-1", Sender: "A", ChatKind: "dm",
			Text: "matrixneedle reingest hidden check",
		}
		id := insertLegacyFailedOutboxForTest(m.T, m.db, ev, m.kb.clock().Unix()-60)
		m.kb.ingest.recordOutboxFailReason(id, kbOutboxReasonMissingSearchProject)
		raw, err := json.Marshal(kbBody{"event_ids": []string{id}})
		m.check(err)
		code, result := m.request("POST", "/api/super/kb/outbox/reingest", "", string(raw))
		if code != http.StatusOK {
			m.Errorf("POST /api/super/kb/outbox/reingest: got %d want 200: %s", code, result)
		}
		// Only the caller-supplied event_id may be echoed; hidden object_id,
		// title, and text must never appear in the response.
		m.noHiddenText("POST /api/super/kb/outbox/reingest", strings.ReplaceAll(result, id, ""))
	},
	"/api/super/kb/recovery": func(m kbMatrix) { m.placementWrite("/api/super/kb/recovery", kbBody{"action": "status"}) },
	"/api/super/kb/machine":  func(m kbMatrix) { m.placementWrite("/api/super/kb/machine", kbBody{"machine": ""}) },
}

type kbBody = map[string]any

func (m kbMatrix) oldPromotion() string { return "topic-" + m.raw + "-old" }

func (m kbMatrix) historyPlan() kbBody {
	return kbBody{"plans": []kbHistoryPlan{{Source: "ext:larkx", Read: true, Days: 1}}}
}

func (m kbMatrix) exclude(from, to string) {
	m.Helper()
	m.post("/api/kb/links/exclude", "", kbBody{"from_id": from, "to_id": to, "relation": kbDerivedLinkRelation}, http.StatusOK)
}

func (m kbMatrix) post(path, pane string, body kbBody, want ...int) string {
	m.Helper()
	raw, err := json.Marshal(body)
	m.check(err)
	code, result := m.request("POST", path, pane, string(raw))
	if !slices.Contains(want, code) {
		m.Errorf("POST %s %s: got %d want %v: %s", path, raw, code, want, result)
	}
	if !strings.Contains(path, m.raw) {
		m.noHiddenText("POST "+path, result)
	}
	return result
}

func (m kbMatrix) searchHits(body string) []kbSearchHit {
	m.Helper()
	var found struct{ Results []kbSearchHit }
	m.check(json.Unmarshal([]byte(body), &found))
	return found.Results
}

func (m kbMatrix) noTrash() {
	m.Helper()
	_, result := m.request("GET", "/api/kb/trash", "", "")
	m.noHiddenText("recycle bin", result)
}

// Recovery and machine moves exist only behind a placement, which owns its own
// copy of the archive. They are control operations: no archive text may appear.
func (m kbMatrix) placementWrite(path string, body kbBody) {
	m.Helper()
	sp, _, _, _, mux := kbTestPlacement(m.T)
	seedKBNode(m.T, sp, matrixRef, kbKindChat, matrixName)
	raw, err := json.Marshal(body)
	m.check(err)
	if res := callKBPlacement(mux, "POST", path, "test-tok", string(raw)); res.Code != http.StatusOK {
		m.Errorf("POST %s: %d %s", path, res.Code, res.Body)
	} else {
		m.noHiddenText("POST "+path, res.Body.String())
	}
}

// sweep reads every registered surface. The recycle bin legitimately lists the
// hidden chat, so checks that empty it use noTrash instead.
func (m kbMatrix) sweep(label string) {
	m.Helper()
	for _, route := range kbMatrixReads {
		if route == "/api/kb/trash" {
			continue
		}
		ids := []string{""}
		if strings.Contains(route, "{id}") {
			ids = []string{"open", m.raw, m.promoted, m.oldPromotion(), "edition", "profile", "proj", "legacy", "bare", "fold"}
		}
		queries := []string{""}
		if strings.HasSuffix(route, "/search") {
			queries = []string{"?q=matrixneedle", "?q=" + matrixTopic, "?q=" + matrixWhy}
		}
		for _, pane := range []string{"", "inside", "outside"} {
			for _, id := range ids {
				for _, q := range queries {
					path := strings.Replace(route, "{id}", id, 1) + q
					code, result := m.request("GET", path, pane, "")
					if code >= http.StatusInternalServerError {
						m.Errorf("%s: GET %s: %d %s", label, path, code, result)
					}
					if q == "" || code != http.StatusOK {
						m.noHiddenText(label+": GET "+path, result)
						continue
					}
					m.noHiddenText(label+": GET "+path, fmt.Sprintf("%+v", m.searchHits(result)))
				}
			}
		}
	}
}

func TestKBWritesNeverRevealHiddenSources(t *testing.T) {
	for route, check := range kbWriteChecks {
		t.Run(strings.NewReplacer("/api/", "", "/", "_").Replace(route), func(t *testing.T) {
			t.Parallel()
			m := newKBMatrix(t, true)
			m.trash(false)
			check(m)
			m.sweep("after write")
			// The daily upkeep must not undo what the write path refused.
			if m.kb.isOn() {
				m.check(m.kb.ingest.reconcileDerivedTopics())
				m.sweep("after maintenance")
			}
		})
	}
}

// Restricted topics must reject a note even though it would leave the entry
// hidden: the reply itself tells the caller that the archive exists.
func TestKBNoteRequiresVisibleObject(t *testing.T) {
	for _, state := range []string{"status='trashed'", "sensitive=1", "expire_at=1"} {
		t.Run(state, func(t *testing.T) {
			m := newKBMatrix(t, false)
			m.post("/api/super/kb/note", "inside", kbBody{"object_id": "edition", "text": "kept"}, http.StatusOK)
			before, err := m.kb.store.readNote("edition")
			m.check(err)
			m.exec("UPDATE kb_objects SET " + state + " WHERE object_id='edition'")
			m.post("/api/super/kb/note", "inside", kbBody{"object_id": "edition", "text": "late"}, http.StatusNotFound)
			if after, err := m.kb.store.readNote("edition"); err != nil || after != before || !strings.Contains(after, "kept") {
				t.Fatalf("note changed: %q err=%v", after, err)
			}
		})
	}
}

const kbCombinedSecret = "CombinedSecret417"

// cacheProfile stands for a finished background refresh of id.
func (m kbMatrix) cacheProfile(id, text string) {
	m.Helper()
	obj, err := (&kbObjectStore{db: m.db}).get(id)
	m.check(err)
	m.check(m.kb.store.writeText(summaryPathFor(obj), text))
	meta, err := loadKBEntityMeta(m.db, id)
	m.check(err)
	meta.OneLine, meta.Goal, meta.Tags, meta.Keywords = text, text, []string{text}, []string{text}
	meta.Aliases = append(meta.Aliases, "alias-"+text)
	m.check(saveKBEntityMetaTx(m.db, meta))
	m.check(upsertSearchDoc(m.db, searchDoc{DocID: "kb:" + obj.Kind + ":" + id, Kind: searchKindKB, Title: obj.Title, Body: text, TS: 1, RouteJSON: kbRouteJSON(obj, kbEvent{})}.withHash()))
	m.exec("UPDATE kb_objects SET output_hash=? WHERE object_id=?", kbHash(text), id)
}

func (m kbMatrix) profileReads(id string) string {
	m.Helper()
	var out strings.Builder
	for _, path := range []string{"/api/kb/entries/" + id, "/api/kb/entries/" + id + "/summary", "/api/super/kb/show/" + id} {
		code, body := m.request("GET", path, "inside", "")
		if code != http.StatusOK {
			m.Errorf("GET %s: %d %s", path, code, body)
		}
		out.WriteString(body)
	}
	for _, path := range []string{"/api/kb/entries", "/api/super/kb/list", "/api/kb/map"} {
		_, body := m.request("GET", path, "inside", "")
		out.WriteString(body)
	}
	for _, path := range []string{"/api/kb/search", "/api/super/kb/search"} {
		_, body := m.request("GET", path+"?q="+kbCombinedSecret, "inside", "")
		fmt.Fprintf(&out, "%+v", m.searchHits(body))
	}
	return out.String()
}

func TestKBUnmergeRetiresCombinedProfile(t *testing.T) {
	for _, kind := range []string{kbKindProject, kbKindPerson} {
		for _, hideBefore := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/hide_before=%v", kind, hideBefore), func(t *testing.T) {
				m := newKBMatrix(t, false)
				seedKBNode(t, m.Super, "chat2", kbKindChat, "第二会话")
				for id, chat := range map[string]string{"keep": "open", "fold": "chat2"} {
					seedKBNode(t, m.Super, id, kind, "档案"+id)
					seedKBLink(t, m.Super, id, chat, kbDerivedLinkRelation)
					m.cacheProfile(id, "own-"+id)
				}
				mergeID, err := m.kb.mergeObjects("keep", "fold", kind)
				m.check(err)
				m.cacheProfile("keep", kbCombinedSecret)
				hide := func() {
					m.post("/api/kb/trash", "", kbBody{"object_id": "chat2"}, http.StatusOK)
				}
				if hideBefore {
					hide()
				}
				m.post("/api/kb/merges/unmerge", "", kbBody{"merge_id": mergeID}, http.StatusOK)
				if !hideBefore {
					// Nothing was hidden: the folded archive returns with its own text.
					if got := m.profileReads("fold"); !strings.Contains(got, "own-fold") || strings.Contains(got, kbCombinedSecret) {
						t.Errorf("folded archive not restored: %s", got)
					}
					hide()
				}
				got := m.profileReads("keep")
				if strings.Contains(got, kbCombinedSecret) || strings.Contains(got, "own-fold") {
					t.Errorf("combined text survived the split: %s", got)
				}
				// Aliases steer ingestion and no later pass regenerates them.
				meta, err := loadKBEntityMeta(m.db, "keep")
				m.check(err)
				if kind == kbKindProject && !slices.Equal(meta.Aliases, []string{"alias-own-keep"}) {
					t.Errorf("aliases after the split: %v", meta.Aliases)
				}
				obj, err := (&kbObjectStore{db: m.db}).get("keep")
				m.check(err)
				if b, err := m.kb.store.readText(summaryPathFor(obj)); err == nil && strings.Contains(string(b), kbCombinedSecret) {
					t.Errorf("summary file kept combined text: %s", b)
				}
			})
		}
	}
}

// Links of a source forgotten during the merge are gone, so nothing would mark
// the folded archive's own cache as outdated once it is split off again.
func TestKBUnmergeRetiresFoldedProfileWithForgottenSource(t *testing.T) {
	for _, kind := range []string{kbKindProject, kbKindPerson} {
		t.Run(kind, func(t *testing.T) {
			m := newKBMatrix(t, false)
			seedKBNode(t, m.Super, "chat2", kbKindChat, "第二会话")
			seedKBNode(t, m.Super, "keep", kind, "保留")
			seedKBNode(t, m.Super, "fold", kind, "并入")
			seedKBLink(t, m.Super, "keep", "open", kbDerivedLinkRelation)
			seedKBLink(t, m.Super, "fold", "chat2", kbDerivedLinkRelation)
			m.cacheProfile("fold", kbCombinedSecret)
			mergeID, err := m.kb.mergeObjects("keep", "fold", kind)
			m.check(err)
			m.exec("UPDATE kb_objects SET expire_at=1 WHERE object_id='chat2'")
			m.check(m.kb.purgeExpiredKBObjects(m.kb.clock()))
			m.post("/api/kb/merges/unmerge", "", kbBody{"merge_id": mergeID}, http.StatusOK)
			if got := m.profileReads("fold"); strings.Contains(got, kbCombinedSecret) {
				t.Errorf("forgotten text returned: %s", got)
			}
		})
	}
}

func TestKBUnmergeRetiresCombinedChatHeader(t *testing.T) {
	m := newKBMatrix(t, false)
	seedKBNode(t, m.Super, "chat2", kbKindChat, "第二会话")
	seedKBNode(t, m.Super, "someone", kbKindPerson, "成员")
	seedKBLink(t, m.Super, "someone", "open", kbDerivedLinkRelation)
	mergeID, err := m.kb.mergeObjects("open", "chat2", kbKindChat)
	m.check(err)
	m.cacheProfile("open", kbCombinedSecret)
	m.exec("DELETE FROM search_docs WHERE doc_id='kb:chat:open'") // Raw rows come from receipts.
	m.cacheProfile("someone", kbCombinedSecret)
	m.post("/api/kb/merges/unmerge", "", kbBody{"merge_id": mergeID}, http.StatusOK)
	m.post("/api/kb/trash", "", kbBody{"object_id": "chat2"}, http.StatusOK)
	var note string
	m.check(m.db.QueryRow("SELECT one_line||goal||tags_json FROM kb_entity_meta WHERE object_id='open'").Scan(&note))
	if got := note + m.profileReads("someone"); strings.Contains(got, kbCombinedSecret) {
		t.Errorf("combined header survived the split: %s", got)
	}
}

// Points and timeline lines written while two conversations were merged name
// only the primary, but may quote either one.
func TestKBUnmergeTiesCombinedEvidenceToBothChats(t *testing.T) {
	for _, primary := range []bool{false, true} {
		t.Run(fmt.Sprintf("hide_primary=%v", primary), func(t *testing.T) {
			m := newKBMatrix(t, false)
			seedKBNode(t, m.Super, "chat2", kbKindChat, "第二会话")
			seedKBNode(t, m.Super, "about", kbKindTopic, "相关主题")
			mergeID, err := m.kb.mergeObjects("open", "chat2", kbKindChat)
			m.check(err)
			tx, err := m.db.Begin()
			m.check(err)
			defer tx.Rollback()
			topic, err := scanKBObject(tx.QueryRow("SELECT " + kbObjectColumns + " FROM kb_objects WHERE object_id='about'"))
			m.check(err)
			now := m.kb.clock().Unix()
			_, err = saveKBTopicPointsTx(t.Context(), tx, topic, []kbStoredTopicPoint{{ID: "p1", Kind: "fact", Text: kbCombinedSecret,
				Sources: []kbMapSourceRef{{ID: "open", Kind: kbKindChat, Evidence: &KBPoint{Kind: "fact", Text: kbCombinedSecret}}}}}, "", now)
			m.check(err)
			m.check(tx.Commit())
			m.exec("INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at) VALUES('proj','open','live','n',?,?)", kbCombinedSecret, now)
			m.post("/api/kb/merges/unmerge", "", kbBody{"merge_id": mergeID}, http.StatusOK)
			read := func() (topic, timeline string) {
				_, timeline = m.request("GET", "/api/kb/entries/proj/timeline", "", "")
				_, topic = m.request("GET", "/api/kb/map", "", "")
				_, found := m.request("GET", "/api/kb/search?kind=topic&q="+kbCombinedSecret, "", "")
				return topic + fmt.Sprintf("%+v", m.searchHits(found)), timeline
			}
			if topic, timeline := read(); !strings.Contains(topic, kbCombinedSecret) || !strings.Contains(timeline, kbCombinedSecret) {
				t.Errorf("visible evidence lost by the split: %s %s", topic, timeline)
			}
			id := "chat2"
			if primary {
				id = "open"
			}
			m.post("/api/kb/trash", "", kbBody{"object_id": id}, http.StatusOK)
			if topic, timeline := read(); strings.Contains(topic+timeline, kbCombinedSecret) {
				t.Errorf("combined evidence outlived %s: %s %s", id, topic, timeline)
			}
		})
	}
}

// New material resets everything generated from a chat. Until it is distilled
// again, text generated earlier must still count as derived from that chat.
func TestKBRegenerationKeepsLineage(t *testing.T) {
	for _, tie := range []string{"pending", "generated", "link"} {
		t.Run(tie, func(t *testing.T) {
			m := newKBMatrix(t, false)
			seedKBNode(t, m.Super, "bare", kbKindTopic, matrixTopic)
			m.tie("bare", m.raw, tie)
			seedKBNode(t, m.Super, "legacy", kbKindProject, "旧项目") // No timeline.
			seedKBLink(t, m.Super, "legacy", m.raw, kbDerivedLinkRelation)
			m.cacheProfile("legacy", matrixWhy)
			raw, err := (&kbObjectStore{db: m.db}).get(m.raw)
			m.check(err)
			tx, err := m.db.Begin()
			m.check(err)
			defer tx.Rollback()
			m.check(kbInvalidateGenerationTx(tx, raw, m.kb.clock().Unix()))
			m.check(m.kb.ingest.rebuildKBAggregateTx(tx, raw))
			m.check(tx.Commit())
			m.trash(false)
			m.sweep("reset source")
			m.trash(true)
			if code, body := m.request("GET", "/api/kb/entries/bare", "", ""); code != http.StatusOK || !strings.Contains(body, matrixTopic) {
				t.Errorf("restored title missing: %d %s", code, body)
			}
		})
	}
}

// Search follows a source at once in both directions, without the daily upkeep.
func TestKBTopicSearchFollowsSourceImmediately(t *testing.T) {
	const own, other = "RestoredNeedle777", "RemainingNeedle555"
	for name, tc := range map[string]struct {
		cite       string // archive cited by the topic
		hide, show func(kbMatrix)
	}{
		"trash chat":                 {"chat2", (kbMatrix).hideChat, (kbMatrix).showChat},
		"trash chat behind document": {"doc2", (kbMatrix).hideChat, (kbMatrix).showChat},
		"trash chat behind project":  {"proj2", (kbMatrix).hideChat, (kbMatrix).showChat},
		"exclude topic link": {"chat2", func(m kbMatrix) { m.exclude("found", "chat2") }, func(m kbMatrix) {
			m.post("/api/kb/links/reallow", "", kbBody{"from_id": "found", "to_id": "chat2", "relation": kbDerivedLinkRelation}, http.StatusOK)
		}},
		"exclude document link": {"doc2", func(m kbMatrix) { m.exclude("doc2", "chat2") }, func(m kbMatrix) {
			m.post("/api/kb/links/reallow", "", kbBody{"from_id": "chat2", "to_id": "doc2", "relation": kbDerivedLinkRelation}, http.StatusOK)
		}},
	} {
		for _, upkeep := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/upkeep=%v", name, upkeep), func(t *testing.T) {
				m := newKBMatrix(t, false)
				seedKBNode(t, m.Super, "chat2", kbKindChat, "第二会话")
				seedKBNode(t, m.Super, "doc2", kbKindDoc, "文档")
				m.exec("INSERT INTO kb_items(object_id,item_kind,canonical_url,source,source_chat_id) VALUES('doc2','doc','https://example.com/doc2','ext:larkx','chat2')")
				seedKBLink(t, m.Super, "doc2", "chat2", kbDerivedLinkRelation)
				seedKBNode(t, m.Super, "proj2", kbKindProject, "项目二")
				seedKBLink(t, m.Super, "proj2", "chat2", kbDerivedLinkRelation)
				seedKBNode(t, m.Super, "found", kbKindTopic, "可搜主题")
				topic, err := (&kbObjectStore{db: m.db}).get("found")
				m.check(err)
				tx, err := m.db.Begin()
				m.check(err)
				defer tx.Rollback()
				_, err = saveKBTopicPointsTx(t.Context(), tx, topic, []kbStoredTopicPoint{
					{ID: "p1", Kind: "fact", Text: own, Sources: []kbMapSourceRef{{ID: tc.cite}}},
					{ID: "p2", Kind: "fact", Text: other, Sources: []kbMapSourceRef{{ID: "open", Kind: kbKindChat}}},
				}, "", m.kb.clock().Unix())
				m.check(err)
				m.check(tx.Commit())
				hits := func(stage, word string, want int) {
					t.Helper()
					for _, path := range []string{"/api/kb/search", "/api/super/kb/search"} {
						_, body := m.request("GET", path+"?kind=topic&q="+word, "inside", "")
						if got := len(m.searchHits(body)); got != want {
							t.Errorf("%s: %s %s: got %d hits want %d", stage, path, word, got, want)
						}
					}
				}
				hits("before", own, 1)
				tc.hide(m)
				if upkeep {
					m.check(m.kb.ingest.reconcileDerivedTopics())
				}
				hits("hidden", own, 0)
				hits("hidden", other, 1)
				tc.show(m)
				hits("restored", own, 1)
				hits("restored", other, 1)
				b, err := m.kb.store.readText(kbTopicSummaryPath("found"))
				if err != nil || !strings.Contains(string(b), own) {
					t.Errorf("summary file not rebuilt: %q err=%v", b, err)
				}
			})
		}
	}
}

func (m kbMatrix) hideChat() {
	m.Helper()
	m.post("/api/kb/trash", "", kbBody{"object_id": "chat2"}, http.StatusOK)
}

func (m kbMatrix) showChat() {
	m.Helper()
	m.post("/api/kb/trash/restore", "", kbBody{"object_id": "chat2"}, http.StatusOK)
}

// A topic without points has only its links to tell where the title came from.
func TestKBLinkedTopicTitleStaysHiddenAfterUpkeep(t *testing.T) {
	m := newKBMatrix(t, true)
	seedKBNode(t, m.Super, "bare", kbKindTopic, matrixTopic)
	seedKBLink(t, m.Super, "bare", m.raw, kbDerivedLinkRelation)
	m.trash(false)
	for range 2 {
		m.check(m.kb.ingest.reconcileDerivedTopics())
		m.sweep("bare topic")
	}
	m.trash(true)
	if code, body := m.request("GET", "/api/kb/entries/bare", "", ""); code != http.StatusOK || !strings.Contains(body, matrixTopic) {
		t.Errorf("restored title missing: %d %s", code, body)
	}
}

// Forgetting the only source must not turn its topic into an empty folder that
// shows the title, whichever record tied the two together.
func TestKBForgetNeverLeavesTopicTitleBehind(t *testing.T) {
	for _, tie := range []string{"point", "pending", "generated", "link"} {
		for _, guarded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/guarded=%v", tie, guarded), func(t *testing.T) {
				m := newKBMatrix(t, false)
				seedKBNode(t, m.Super, "bare", kbKindTopic, matrixTopic)
				if !guarded {
					m.exec("UPDATE kb_objects SET private=1 WHERE object_id='bare'")
				}
				m.tie("bare", m.raw, tie)
				m.trash(false)
				m.sweep("hidden")
				m.post("/api/kb/sources/forget", "", kbBody{"source": "ext:larkx"}, http.StatusOK)
				m.sweep("forgotten")
				m.check(m.kb.ingest.reconcileDerivedTopics())
				m.sweep("forgotten, after maintenance")
				var kept bool
				m.check(m.db.QueryRow("SELECT EXISTS(SELECT 1 FROM kb_objects WHERE object_id='bare')").Scan(&kept))
				if kept != guarded {
					t.Errorf("topic kept=%v want %v", kept, guarded)
				}
			})
		}
	}
}

func (m kbMatrix) tie(topic, source, how string) {
	m.Helper()
	switch how {
	case "point":
		m.exec("INSERT INTO kb_topic_points(topic_id,point_id,path_json,kind,text,why,when_day,sources_json,created_at,updated_at) VALUES(?,'p1','[]','fact','x','','',?,1,1)",
			topic, `[{"id":"`+source+`","kind":"chat"}]`)
	case "pending":
		m.exec("INSERT INTO kb_topic_pending(topic_id,path_json,kind,text,why,when_day,source_kind,source_id,source_day,created_at) VALUES(?,'[]','fact','x','','','chat',?,'',1)", topic, source)
	case "generated":
		m.exec("INSERT INTO kb_generated(node_id,source_id,input_hash,body) VALUES(?,?,'h','x')", topic, source)
		seedKBLink(m.T, m.Super, topic, source, kbDerivedLinkRelation)
	case "link":
		seedKBLink(m.T, m.Super, topic, source, kbDerivedLinkRelation)
	}
}

// A split-off topic may have lost its evidence to the primary, or for good.
func TestKBUnmergeKeepsTopicTitleTiedToItsSource(t *testing.T) {
	for _, tie := range []string{"point", "pending", "generated", "link"} {
		for _, forget := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/forget=%v", tie, forget), func(t *testing.T) {
				m := newKBMatrix(t, false)
				seedKBNode(t, m.Super, "main", kbKindTopic, "主要主题")
				seedKBNode(t, m.Super, "fold", kbKindTopic, matrixTopic)
				m.tie("fold", m.raw, tie)
				seedKBTopicOrigin(t, m.Super, "main")
				mergeID, err := m.kb.mergeObjects("main", "fold", kbKindTopic)
				m.check(err)
				// The background merge used up the evidence under the primary.
				m.exec("DELETE FROM kb_topic_points WHERE topic_id='main'")
				m.exec("DELETE FROM kb_topic_pending WHERE topic_id='main'")
				if forget {
					m.post("/api/kb/sources/forget", "", kbBody{"source": "ext:larkx"}, http.StatusOK)
				} else {
					m.trash(false)
				}
				m.post("/api/kb/merges/unmerge", "", kbBody{"merge_id": mergeID}, http.StatusOK)
				m.sweep("split")
				m.check(m.kb.ingest.reconcileDerivedTopics())
				m.sweep("split, after maintenance")
				if !forget {
					m.trash(true)
					if code, body := m.request("GET", "/api/kb/entries/fold", "", ""); code != http.StatusOK || !strings.Contains(body, matrixTopic) {
						t.Errorf("restored title missing: %d %s", code, body)
					}
				}
			})
		}
	}
}

func TestKBListKeepsLockedNoteBesideHiddenTags(t *testing.T) {
	m := newKBMatrix(t, false)
	meta, err := loadKBEntityMeta(m.db, "edition")
	m.check(err)
	meta.Note, meta.Tags, meta.LockedFields = "HumanNote", []string{matrixWhy}, []string{"note"}
	m.check(saveKBEntityMetaTx(m.db, meta))
	m.trash(false)
	for _, path := range []string{"/api/kb/entries", "/api/kb/entries?kind=topic"} {
		_, body := m.request("GET", path, "", "")
		if !strings.Contains(body, "HumanNote") {
			t.Errorf("%s lost the locked note: %s", path, body)
		}
		m.noHiddenText(path, body)
	}
}

func TestKBReaderLinkEndsWithItsSource(t *testing.T) {
	m := newKBMatrix(t, false)
	const url = "https://team.feishu.cn/docx/ReleaseRunbook"
	conv := larkxID + ":room"
	ev := kbEvent{Source: "ext:" + larkxID, Ref: conv, MsgID: "1", ChatKind: "dm", Text: url}
	m.check(m.kb.ingest.enqueue(ev))
	m.check(m.kb.ingest.drainDue(t.Context(), 10))
	ref, ok := parseLarkArtifact(url)
	if !ok {
		t.Fatal("fixture link")
	}
	links := m.s.kbReaderLinks(conv, &InboxMsg{ID: "1", Text: url})
	req := larkArtifactReadRequest{Conv: conv, MessageID: "1", URL: url, ArchiveProof: links[ref.canonical]}
	valid := func(want bool) {
		t.Helper()
		if got := m.s.validKBReaderLink(t.Context(), req, ref); got != want {
			t.Errorf("proof valid=%v want %v", got, want)
		}
		// There is no other way to the document for such a link.
		_, err := m.s.resolveLarkArtifactSource(t.Context(), req)
		var denied *larkArtifactReadError
		if errors.As(err, &denied); (err == nil) != want || !want && (denied == nil || denied.status != http.StatusNotFound) {
			t.Errorf("open with proof valid=%v: %v", want, err)
		}
	}
	valid(true)
	id := kbBody{"object_id": kbObjectIDFor(ev)}
	m.post("/api/kb/trash", "", id, http.StatusOK)
	valid(false)
	m.post("/api/kb/trash/restore", "", id, http.StatusOK)
	valid(true)
	m.post("/api/kb/sources/forget", "", kbBody{"source": ev.Source}, http.StatusOK)
	valid(false)
}

// The archive may live on another computer. The hub's own copy of the permits
// does not change when something is hidden there, so every use asks the owner.
func TestKBReaderLinkAsksRemoteOwner(t *testing.T) {
	sp, _, conv := kbSourcesEnv(t)
	rig := newKBSourceTestRig(t, sp)
	engine := rig.owner.engine
	const url = "https://team.feishu.cn/docx/ReleaseRunbook"
	ev := kbEvent{Source: "ext:" + larkxID, Ref: conv, MsgID: "1", ChatKind: "dm", Text: url}
	f := kbRepairFixture{t, &Super{kb: engine, db: engine.db}}
	f.check(engine.ingest.enqueue(ev))
	f.check(engine.ingest.drainDue(t.Context(), 10))
	_, err := sp.db.Exec("INSERT INTO kb_source_permit(source,ref,locator,expires_at) VALUES(?,?,?,?)", ev.Source, conv, ev.MsgID, time.Now().Add(time.Hour).Unix())
	f.check(err)
	ref, ok := parseLarkArtifact(url)
	if !ok {
		t.Fatal("fixture link")
	}
	links := sp.s.kbReaderLinks(conv, &InboxMsg{ID: "1", Text: url})
	req := larkArtifactReadRequest{Conv: conv, MessageID: "1", URL: url, ArchiveProof: links[ref.canonical]}
	valid := func(stage string, want bool) {
		t.Helper()
		if got := sp.s.validKBReaderLink(t.Context(), req, ref); got != want {
			t.Errorf("%s: proof valid=%v want %v", stage, got, want)
		}
	}
	chat := kbObjectIDFor(ev)
	var doc string
	f.check(engine.db.QueryRow("SELECT object_id FROM kb_items WHERE canonical_url=?", ref.canonical).Scan(&doc))
	valid("visible", true)
	for _, id := range []string{chat, doc} {
		for _, hide := range []string{"status='trashed'", "sensitive=1", "expire_at=1"} {
			f.exec("UPDATE kb_objects SET "+hide+" WHERE object_id=?", id)
			valid(id+" "+hide, false)
			f.exec("UPDATE kb_objects SET status='active',sensitive=0,expire_at=0 WHERE object_id=?", id)
			valid(id+" restored", true)
		}
	}
	f.exec("INSERT INTO kb_links(from_id,to_id,relation,state,holder,updated_at) VALUES(?,?,'related','excluded','user',1)", chat, doc)
	valid("excluded", false)
	f.exec("DELETE FROM kb_links WHERE state='excluded'")
	valid("allowed again", true)
	rig.owner.mu.Lock()
	rig.owner.expires = time.Time{}
	rig.owner.mu.Unlock()
	valid("owner lease lost", false)
	rig.owner.mu.Lock()
	rig.owner.expires = time.Now().Add(time.Hour)
	rig.owner.mu.Unlock()
	_, err = engine.forgetSource(ev.Source)
	f.check(err)
	valid("forgotten", false)
}

// A computer that has not been upgraded does not know the question.
func TestKBReaderLinkDeniedByOlderOwner(t *testing.T) {
	sp, _, conv := kbSourcesEnv(t)
	newKBSourceTestRig(t, sp)
	old := http.NewServeMux()
	old.HandleFunc(kbOwnerPath, http.NotFound)
	sp.s.herdr, _ = remoteNode(t, nil, old, false)
	source := kbReaderSource{Source: "ext:" + larkxID, Ref: conv, Locator: "1", URL: "https://team.feishu.cn/docx/ReleaseRunbook"}
	if _, err := sp.db.Exec("INSERT INTO kb_source_permit(source,ref,locator,expires_at) VALUES(?,?,?,?)", source.Source, conv, "1", time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if ok, err := sp.s.kbReaderSourceVisible(t.Context(), source); ok || err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("allowed=%v err=%v", ok, err)
	}
}

// The pre-migration backup of a surviving topic also quotes the lost source.
func TestKBForgetScrubsMigrationBackupOfSurvivingTopic(t *testing.T) {
	m := newKBMatrix(t, false)
	const path = ".ops/migrate-b1b2-fixture.json"
	m.check(m.kb.store.writeJSON(path, kbMigrateB1B2Op{TopicSnapshots: []kbMigratedTopicSnapshot{
		{TopicID: "edition", Note: matrixWhy, OldSearchDoc: &kbSearchDocBackup{DocID: "kb:topic:edition", Body: matrixBody}},
		{TopicID: m.promoted, Note: matrixWhy}, // Removed together with its source.
		{TopicID: "unrelated", OldSearchDoc: &kbSearchDocBackup{DocID: "kb:topic:unrelated", Body: matrixVisible}},
	}}))
	m.post("/api/kb/sources/forget", "", kbBody{"source": "ext:larkx"}, http.StatusOK)
	b, err := m.kb.store.readText(path)
	m.check(err)
	m.noHiddenText("migration backup", string(b))
	if !strings.Contains(string(b), matrixVisible) {
		t.Errorf("unrelated backup lost: %s", b)
	}
}

// Excluding the source while its original is being fetched wins, whichever
// direction the exclusion was recorded in.
func TestKBRecoverRechecksReverseExclusion(t *testing.T) {
	sp, extension, conv := kbSourcesEnv(t)
	event := kbEvent{Source: "ext:larkx", Ref: conv, MsgID: "stale", ChatKind: "dm", Text: "archive version"}
	chat := archiveKBEvents(t, sp, event)
	seedKBNode(t, sp, "derived", kbKindProject, "项目")
	seedKBLink(t, sp, "derived", chat.ID, kbDerivedLinkRelation)
	if err := (&kbObjectStore{db: sp.db}).addProvenance("derived", event.Source, conv, event.MsgID, 1); err != nil {
		t.Fatal(err)
	}
	asked := false
	serveReadMessage(t, extension, func(id string) kbRecoveredMessage {
		asked = true
		if _, err := sp.db.Exec("INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at) VALUES(?,'derived','related','excluded','user','',1)", chat.ID); err != nil {
			t.Error(err)
		}
		return kbRecoveredMessage{ID: id, ChatID: "g1", Text: event.Text, View: &extproto.MessageView{Kind: "post"}}
	})
	req := httptest.NewRequest(http.MethodPost, "/api/kb/entries/derived/sources/recover", strings.NewReader(`{}`))
	req.SetPathValue("id", "derived")
	rec := httptest.NewRecorder()
	sp.s.kbRecoverSources(rec, req)
	if rec.Code != http.StatusOK || !asked {
		t.Fatalf("recover did not reach the source: %d %s", rec.Code, rec.Body)
	}
	assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_outbox WHERE json_extract(payload_json,'$.View') IS NOT NULL", 0)
}
