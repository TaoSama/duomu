package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

type kbRepairFixture struct {
	*testing.T
	*Super
}

func newKBRepairFixture(t *testing.T) kbRepairFixture {
	t.Helper()
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	seedKBNode(t, sp, "hidden", kbKindChat, "restricted")
	seedKBNode(t, sp, "topic", kbKindTopic, "release")
	return kbRepairFixture{t, sp}
}

func (f kbRepairFixture) check(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}
func (f kbRepairFixture) exec(q string, args ...any) {
	f.Helper()
	_, err := f.db.Exec(q, args...)
	f.check(err)
}
func (f kbRepairFixture) count(q string) int {
	f.Helper()
	var n int
	f.check(f.db.QueryRow(q).Scan(&n))
	return n
}

func (f kbRepairFixture) seed(id string) {
	f.Helper()
	seedKBNode(f.T, f.Super, id, kbKindChat, id)
	f.exec("UPDATE kb_objects SET input_hash='g',output_hash='h' WHERE object_id=?", id)
	f.exec("INSERT INTO kb_entity_meta(object_id,distill_mark,distill_at,updated_at) VALUES(?,'h',1,1)", id)
	f.exec("INSERT INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,ts) VALUES('chat',?,?,'x','l','b',1)", id, id)
	for _, lane := range []string{"compress", "topic", "project"} {
		f.exec("INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at) VALUES(?,?,?,'d','done','g',1,1)", id+lane, lane, id)
	}
	refs, err := json.Marshal([]kbMapSourceRef{{ID: "hidden", Kind: kbKindChat}, {ID: id, Kind: kbKindChat}})
	f.check(err)
	f.exec("INSERT INTO kb_topic_points(topic_id,point_id,path_json,kind,text,why,when_day,sources_json,created_at,updated_at) VALUES('topic',?,'[]','fact','shared','restricted','',?,1,1)", id, string(refs))
}

func (f kbRepairFixture) exclude() {
	f.Helper()
	f.check(f.kb.correct().excludeLink("topic", "hidden", kbDerivedLinkRelation, kbWriterUser, ""))
}

func TestKBTopicRepairAfterVisibilityChange(t *testing.T) {
	for _, mode := range []string{"sensitive", "expired", "exclude"} {
		t.Run(mode, func(t *testing.T) {
			f := newKBRepairFixture(t)
			f.seed("visible")
			switch mode {
			case "sensitive":
				f.exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='hidden'")
			case "expired":
				f.exec("UPDATE kb_objects SET expire_at=1 WHERE object_id='hidden'")
			case "exclude":
				f.exclude()
			}
			for range 3 {
				f.check(f.kb.ingest.reconcileMaterializedFiles())
				f.check(f.kb.ingest.scheduleGeneration())
			}
			if got := f.count("SELECT count(*) FROM kb_jobs WHERE lane='topic' AND status='pending'"); got != 1 {
				t.Fatalf("pending repairs=%d, want 1", got)
			}
			if got := f.count("SELECT count(*) FROM kb_jobs WHERE lane='topic' AND status='done'"); got != 1 {
				t.Fatalf("historic jobs=%d, want 1", got)
			}
			if mode == "expired" {
				f.check(f.kb.purgeExpiredKBObjects(time.Now()))
			}
			f.exec("UPDATE kb_jobs SET status='failed',last_error='retryable',attempt=4 WHERE status='pending'")
			f.check(f.kb.ingest.retryGeneration())
			if got := f.count("SELECT count(*) FROM kb_jobs WHERE lane='topic' AND status='pending' AND attempt=0"); got != 1 {
				t.Fatalf("rearmed repairs=%d", got)
			}
			f.exec("UPDATE kb_jobs SET status='done' WHERE status='pending'")
			if mode == "exclude" {
				f.exclude()
			}
			f.check(f.kb.ingest.reconcileMaterializedFiles())
			f.check(f.kb.ingest.scheduleGeneration())
			if got := f.count("SELECT count(*) FROM kb_jobs WHERE lane='topic' AND status='pending'"); got != 0 {
				t.Fatalf("same generation scheduled twice: %d", got)
			}
		})
	}
}

func TestKBTopicRepairBoundedAcrossRetries(t *testing.T) {
	f := newKBRepairFixture(t)
	ctx := context.Background()
	in := f.kb.ingest
	for i := 0; i < 65; i++ {
		ev := kbEvent{Source: "ext:larkx", Ref: fmt.Sprint("room", i), MsgID: "msg", ChatKind: "dm", Text: "release"}
		f.check(in.enqueue(ev))
		f.check(in.drainDue(ctx, 1))
		id := kbObjectIDFor(ev)
		for _, lane := range []string{kbLaneCompress, kbLaneTopic, kbLaneProject} {
			f.exec("INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at) SELECT ?||object_id,?,object_id,'d','done',input_hash,1,1 FROM kb_objects WHERE object_id=?", lane, lane, id)
		}
		obj, err := (&kbObjectStore{db: f.db}).get(id)
		f.check(err)
		f.check(f.kb.store.writeText(summaryPathFor(obj), "public source"))
		refs, err := json.Marshal([]kbMapSourceRef{{ID: "hidden", Kind: kbKindChat}, {ID: id, Kind: kbKindChat}})
		f.check(err)
		f.exec("INSERT INTO kb_topic_points(topic_id,point_id,kind,text,sources_json,created_at,updated_at) VALUES('topic',?,'fact','shared',?,1,1)", id, string(refs))
	}
	f.exclude()
	attempts := 0
	f.kb.executor = kbTestCompletion(func(_ context.Context, r kbModelRequest) (json.RawMessage, error) {
		if r.Lane != kbLaneTopic {
			t.Fatalf("unexpected lane %s", r.Lane)
		}
		attempts++
		return nil, errors.New("model temporarily unavailable")
	})
	for round := 0; round < 12; round++ {
		f.check(in.scheduleGeneration())
		f.exec("UPDATE kb_jobs SET next_run_at=0 WHERE status='pending'")
		before := attempts
		f.check(in.runDueJobs(ctx, 10))
		if attempts-before > 2 {
			t.Fatalf("repair attempts in a tick=%d, want <=2", attempts-before)
		}
	}
	if attempts != 20 {
		t.Fatalf("daily attempts=%d, want 20", attempts)
	}
}

func TestKBTopicRepairUpgradeRequiresSeparateOptIn(t *testing.T) {
	f := newKBRepairFixture(t)
	f.seed("visible")
	f.exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='hidden'")
	// Simulate first upgrade with the unrelated project backfill already enabled.
	f.exec("DELETE FROM kv WHERE k='kb_topic_repair_baseline'")
	f.kb.settings.BackfillDistill = true
	for range 2 {
		f.check(f.kb.ingest.initTopicRepairBaseline())
		f.check(f.kb.ingest.reconcileMaterializedFiles())
		f.check(f.kb.ingest.scheduleGeneration())
		if n := f.count("SELECT count(*) FROM kb_jobs WHERE status='pending'"); n != 0 {
			t.Fatalf("automatic upgrade backfill: %d", n)
		}
	}
	var update kbSettingsUpdate
	f.check(json.Unmarshal([]byte(`{"backfill_hidden_topics":true}`), &update))
	update.Version = f.kb.currentSettings().Version
	_, _, _, err := f.kb.saveSettingsUpdate(true, &update, nil, nil)
	f.check(err)
	for range 2 {
		f.check(f.kb.ingest.reconcileMaterializedFiles())
	}
	if n := f.count("SELECT count(*) FROM kb_jobs WHERE status='pending' AND lane='topic'"); n != 1 {
		t.Fatalf("opted-in backfill: %d", n)
	}
}

func TestKBTopicRepairPreexistingExpiryDoesNotStartBackfill(t *testing.T) {
	f := newKBRepairFixture(t)
	f.seed("visible")
	f.exec("UPDATE kb_objects SET expire_at=1 WHERE object_id='hidden'")
	f.exec("DELETE FROM kv WHERE k='kb_topic_repair_baseline'")
	f.check(f.kb.ingest.initTopicRepairBaseline())
	f.check(f.kb.purgeExpiredKBObjects(time.Now()))
	f.check(f.kb.ingest.scheduleGeneration())
	if n := f.count("SELECT count(*) FROM kb_jobs WHERE status='pending'"); n != 0 {
		t.Fatalf("pre-upgrade expiry started %d jobs", n)
	}
}

func TestKBTopicRepairWaitsForCompressionAndLeavesFirstExtractionAlone(t *testing.T) {
	f := newKBRepairFixture(t)
	f.kb.settings.LegacyExtract = true
	f.seed("old")
	f.seed("new")
	f.exec("DELETE FROM kb_jobs WHERE object_id='new' AND lane='topic'")
	f.exec("UPDATE kb_jobs SET status='failed' WHERE lane='compress'")
	f.check(f.kb.ingest.reconcileMaterializedFiles())
	if n := f.count("SELECT count(*) FROM kb_jobs WHERE status='pending'"); n != 0 {
		t.Fatalf("all-visible point started %d repairs", n)
	}
	f.exclude()
	if n := f.count("SELECT count(*) FROM kb_jobs WHERE status='pending' AND object_id='old' AND lane='topic'"); n != 1 {
		t.Fatalf("deferred repairs=%d", n)
	}
	if n := f.count("SELECT count(*) FROM kb_jobs WHERE status='pending' AND object_id='new'"); n != 0 {
		t.Fatalf("normal extraction replaced: %d", n)
	}
	f.kb.executor = kbTestCompletion(func(context.Context, kbModelRequest) (json.RawMessage, error) {
		t.Fatal("called before compression")
		return nil, nil
	})
	f.check(f.kb.ingest.runDueJobs(context.Background(), 10))
	if n := f.count("SELECT count(*) FROM kb_jobs WHERE status='pending' AND object_id='old' AND lane='topic' AND attempt=0"); n != 1 {
		t.Fatalf("lost deferred repair: %d", n)
	}
	f.exec("UPDATE kb_jobs SET status='done' WHERE lane='compress'")
	f.exec("UPDATE kb_entity_meta SET distill_at=0 WHERE object_id='new'")
	f.check(f.kb.ingest.scheduleGeneration())
	if n := f.count("SELECT count(*) FROM kb_jobs WHERE status='pending' AND object_id='new' AND lane='topic' AND dedupe_key NOT LIKE 'repair:%'"); n != 1 {
		t.Fatalf("normal extraction missing: %d", n)
	}
}
