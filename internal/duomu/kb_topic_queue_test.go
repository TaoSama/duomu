package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

func seedKBMergeQueue(t *testing.T, topics int) *Super {
	t.Helper()
	sp := kbB3TestSuper(t)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	seedKBNode(t, sp, "src", kbKindChat, "Source")
	for i := range topics {
		id := fmt.Sprintf("topic-%02d", i)
		seedKBNode(t, sp, id, kbKindTopic, id)
		if _, err := sp.db.Exec(`INSERT INTO kb_topic_pending(topic_id,kind,text,source_id,created_at)
			VALUES(?,'fact','Visible fact','src',1),(?,'fact','Second visible fact','src',1)`, id, id); err != nil {
			t.Fatal(err)
		}
	}
	return sp
}

func TestKBTopicMergeRestoresUnconsumedBatch(t *testing.T) {
	for _, stage := range []string{"before-generation", "during-generation", "legacy-done"} {
		t.Run(stage, func(t *testing.T) {
			sp := seedKBMergeQueue(t, 1)
			in := sp.kb.ingest
			if err := in.scheduleTopicMerges(); err != nil {
				t.Fatal(err)
			}
			setSensitive := func(hidden bool) {
				t.Helper()
				if _, err := sp.db.Exec("UPDATE kb_objects SET sensitive=? WHERE object_id='src'", hidden); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			sp.kb.executor = kbTestCompletion(func(_ context.Context, _ kbModelRequest) (json.RawMessage, error) {
				calls++
				if stage == "during-generation" && calls == 1 {
					setSensitive(true)
				}
				return json.RawMessage(`{"ops":[{"op":"add","from":["c1","c2"],"kind":"fact","text":"Visible fact"}]}`), nil
			})
			if stage == "legacy-done" {
				// Older versions completed invalidated claims without consuming the batch.
				if _, err := sp.db.Exec("UPDATE kb_jobs SET status='done' WHERE lane='topic_merge'"); err != nil {
					t.Fatal(err)
				}
			} else {
				if stage == "before-generation" {
					setSensitive(true)
				}
				if err := in.runDueJobs(context.Background(), 10); err != nil {
					t.Fatal(err)
				}
				assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_jobs WHERE lane='topic_merge' AND status='done'", 0)
			}
			assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_topic_pending", 2)
			assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_topic_points", 0)
			setSensitive(false)
			for range 4 {
				if err := in.scheduleTopicMerges(); err != nil {
					t.Fatal(err)
				}
			}
			assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_jobs WHERE lane='topic_merge' AND status='pending'", 1)
			if err := in.runDueJobs(context.Background(), 10); err != nil {
				t.Fatal(err)
			}
			assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_topic_pending", 0)
			assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_topic_points WHERE text='Visible fact'", 1)
		})
	}
}

func TestKBTopicMergeSkipsExhaustedPrefix(t *testing.T) {
	sp := seedKBMergeQueue(t, 21)
	for range 15 {
		if err := sp.kb.ingest.scheduleTopicMerges(); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.db.Exec("UPDATE kb_jobs SET status='failed', attempt=? WHERE lane='topic_merge' AND status='pending'", kbJobMaxAttempts); err != nil {
			t.Fatal(err)
		}
	}
	assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_jobs WHERE lane='topic_merge' AND object_id='topic-20'", 1)
	assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_jobs WHERE lane='topic_merge'", 21)
}
