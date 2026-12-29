package duomu

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestKBProjectLogVisibility(t *testing.T) {
	for _, tc := range []string{"trash", "sensitive", "expired", "reverse exclusion", "exclusion", "missing"} {
		t.Run(tc, func(t *testing.T) {
			sp := kbB3TestSuper(t)
			in := sp.kb.ingest
			db := sp.kb.db
			const project = "auto-project-public"
			const secret = "HiddenSentinel"
			seedAutoProject(t, sp, project, "Safe", kbEntityMeta{OneLine: secret + "Summary", Goal: secret + "Goal", Aliases: []string{secret + "Alias"}, Tags: []string{secret + "Tag"}})
			seedKBNode(t, sp, secret, kbKindChat, secret+"Title")
			seedKBNode(t, sp, "plain", kbKindChat, "Plain")
			seedKBLink(t, sp, project, secret, kbDerivedLinkRelation)
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.Exec(query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,entry_text,created_at) VALUES(?,?,?, ?,1),(?,'plain','Plain','VisibleUpdate',2)`, project, secret, secret+"Title", secret+"Log", project)
			check := func(want bool) {
				t.Helper()
				for _, repair := range []bool{false, true} {
					_, prompt, _, err := in.renderTopicInput(&kbObject{ID: project, Kind: kbKindProject, Title: "Safe"}, repair)
					if err != nil {
						t.Fatal(err)
					}
					if strings.Contains(prompt, secret) != want || !strings.Contains(prompt, "VisibleUpdate") {
						t.Errorf("distill repair=%t marked=%t want=%t", repair, strings.Contains(prompt, secret), want)
					}
				}
				payload, err := in.buildProjectRefreshInput(db, project)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(payload.Input)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(raw), secret) != want || !strings.Contains(string(raw), "VisibleUpdate") {
					t.Errorf("refresh marked=%t want=%t", strings.Contains(string(raw), secret), want)
				}
				if err := in.materializeProjectLog(project); err != nil {
					t.Fatal(err)
				}
				body, err := sp.kb.store.readText(kbProjectLogPath(project))
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(body), secret) != want || !strings.Contains(string(body), "VisibleUpdate") {
					t.Errorf("log marked=%t want=%t", strings.Contains(string(body), secret), want)
				}
			}
			check(true)
			correct := &kbCorrect{db: db, engine: sp.kb}
			switch tc {
			case "trash":
				if err := correct.moveToTrash(secret); err != nil {
					t.Fatal(err)
				}
			case "sensitive":
				exec("UPDATE kb_objects SET sensitive=1 WHERE object_id=?", secret)
			case "expired":
				exec("UPDATE kb_objects SET expire_at=1 WHERE object_id=?", secret)
			case "reverse exclusion":
				exec("INSERT INTO kb_links(from_id,to_id,relation,state,updated_at) VALUES(?,?,'derived_from','excluded',1)", secret, project)
			case "exclusion":
				exec("UPDATE kb_links SET state='excluded' WHERE from_id=? AND to_id=?", project, secret)
			case "missing":
				exec("DELETE FROM kb_objects WHERE object_id=?", secret)
			}
			check(false)
			if tc == "trash" {
				if err := correct.restore(secret); err != nil {
					t.Fatal(err)
				}
				check(true)
			}
		})
	}
}

func TestKBProjectDistillRechecksVisibilityAtCommit(t *testing.T) {
	for _, id := range []string{"regular", kbTopicRepairPrefix + "auto-project-1"} {
		t.Run(id, func(t *testing.T) {
			f := newKBRepairFixture(t)
			const project = "auto-project-1"
			seedAutoProject(t, f.Super, project, "Project", kbEntityMeta{})
			f.exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,entry_text,created_at) VALUES(?,'hidden','SecretRoom','SecretLog',1)`, project)
			f.exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at) VALUES(?,'topic',?,?,'pending','log:1',1,1)`, id, project, id)
			calls := 0
			f.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
				calls++
				if !strings.Contains(req.User, "SecretLog") {
					t.Fatal("visible project log not sent")
				}
				f.exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='hidden'")
				return json.RawMessage(`{"points":[{"topic":"SecretTopic","kind":"fact","text":"SecretLog"}]}`), nil
			})
			f.check(f.kb.ingest.runDueJobs(t.Context(), 1))
			if calls != 1 || f.count("SELECT count(*) FROM kb_topic_pending") != 0 || f.count("SELECT count(*) FROM kb_objects WHERE title='SecretTopic'") != 0 || f.count("SELECT count(*) FROM kb_jobs WHERE status='pending'") != 1 {
				t.Fatalf("a stale response was accepted or discarded without retry, calls=%d", calls)
			}
			f.exec("UPDATE kb_jobs SET next_run_at=0")
			f.check(f.kb.ingest.runDueJobs(t.Context(), 1))
			if calls != 1 || f.count("SELECT count(*) FROM kb_jobs WHERE status='skipped'") != 1 {
				t.Fatal("all-hidden project used a model call")
			}
		})
	}
}

func TestKBProjectDistillKeepsRawLogOffsets(t *testing.T) {
	f := newKBRepairFixture(t)
	const id = "auto-project-offset"
	seedAutoProject(t, f.Super, id, "Project", kbEntityMeta{DistillMark: "2"})
	seedKBNode(t, f.Super, "visible", kbKindChat, "Visible")
	f.exec(`INSERT INTO kb_project_log(project_id,source_id,entry_text,created_at) VALUES
 (?,'hidden','Private1',1),(?,'visible','AlreadyRead',2),(?,'hidden','Private2',3),(?,'visible','Latest',4)`, id, id, id, id)
	f.exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='hidden'")
	input, err := kbProjectDistillInput(f.db, &kbObject{ID: id, Kind: kbKindProject}, false)
	f.check(err)
	if input.From != 4 || input.To != 4 || input.Total != 4 || len(input.Lines) != 1 || !strings.Contains(input.Lines[0], "Latest") {
		t.Fatalf("project cursor drifted: %+v", input)
	}
}

func TestKBHiddenTopicAliasCannotAdoptVisibleCandidate(t *testing.T) {
	f := newKBRepairFixture(t)
	f.exec(`INSERT INTO kb_entity_meta(object_id,aliases_json) VALUES('topic','["sharedalias"]')`)
	f.exec(`INSERT INTO kb_topic_points(topic_id,point_id,kind,text,sources_json,created_at,updated_at)
 VALUES('topic','p1','fact','SecretPoint','[{"kind":"chat","id":"hidden"}]',1,1)`)
	check := func(want bool) {
		t.Helper()
		tx, err := f.db.Begin()
		f.check(err)
		defer tx.Rollback()
		id, title, found, err := kbFindTopicByNormTx(tx, "sharedalias")
		f.check(err)
		if found != want || (!want && (id != "" || title != "")) {
			t.Fatalf("alias returned %q %q %v, want visible=%v", id, title, found, want)
		}
	}
	check(true)
	f.exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='hidden'")
	check(false)
	f.exec("UPDATE kb_objects SET sensitive=0 WHERE object_id='hidden'")
	check(true)
}
