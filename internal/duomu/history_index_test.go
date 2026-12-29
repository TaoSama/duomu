package duomu

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// seedHistoryEntries stores rows that memory no longer holds, then loads the
// recent ones back, some of them changed since they were saved.
func seedHistoryEntries(t *testing.T, sp *Super, rng *rand.Rand, now time.Time, rows int) {
	t.Helper()
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	topics := []string{"", "", "", "发布", "Release", "release", "缓存"}
	for i := range rows {
		e := &Entry{ID: fmt.Sprintf("e%d", i+1), Role: []string{"user", "collie", "event"}[rng.Intn(3)], Thread: mainThread,
			Text: "text", Topic: topics[rng.Intn(len(topics))], At: now.Add(-time.Duration(rng.Intn(40*24*60)) * time.Minute)}
		switch rng.Intn(8) {
		case 0:
			e.SilentAck = true
		case 1:
			e.Ask = &DialogAsk{Pane: "w1:p1"}
		case 2:
			e.Options = []string{"a", "b"}
		case 3:
			e.Check = true
		}
		if err := writeEntry(tx, e); err != nil {
			t.Fatal(err)
		}
		if i >= rows-60 {
			if rng.Intn(4) == 0 {
				e.Topic = topics[rng.Intn(len(topics))]
			}
			sp.st.Entries = append(sp.st.Entries, e)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestTopicListCountsMatchFullInventory(t *testing.T) {
	for seed := range int64(6) {
		sp := newRouterTestSuper(t, newFakeHerdr(t))
		seedHistoryEntries(t, sp, rand.New(rand.NewSource(seed)), time.Now(), 500)
		tx, err := sp.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		inv, err := sp.readTopicInventoryTx(tx)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		type stats struct {
			count  int
			latest time.Time
		}
		want := map[string]stats{}
		for _, row := range inv.entries {
			s := want[row.topic]
			s.count++
			if at := row.at.UTC(); at.After(s.latest) {
				s.latest = at
			}
			want[row.topic] = s
		}
		list, err := sp.listTopics(t.Context(), 100)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]stats{}
		for _, row := range list {
			got[row.Topic] = stats{row.Entries, *row.LastAt}
		}
		if len(got) != len(want) {
			t.Fatalf("seed %d: topics %v, want %v", seed, got, want)
		}
		for topic, w := range want {
			if g := got[topic]; g.count != w.count || !g.latest.Equal(w.latest) {
				t.Errorf("seed %d topic %q: got %+v, want %+v", seed, topic, g, w)
			}
		}
	}
}

func TestAttentionIndexKeepsQueryResults(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Now()
	seedHistoryEntries(t, sp, rand.New(rand.NewSource(3)), now, 1500)
	read := func(query string, args ...any) []string {
		var ids []string
		if err := loadRows(sp.db, query, func(e *Entry) { ids = append(ids, e.ID) }, args...); err != nil {
			t.Fatal(err)
		}
		slices.Sort(ids)
		return ids
	}
	for _, days := range []int{7, 30} {
		from, to := now.AddDate(0, 0, -days).Unix(), now.Unix()
		got := read(attentionCreatedQuery, from, to)
		want := read(strings.Replace(attentionCreatedQuery, "FROM entries", "FROM entries NOT INDEXED", 1), from, to)
		if len(want) == 0 || !reflect.DeepEqual(got, want) {
			t.Fatalf("%d days: index returned %d rows, a scan %d", days, len(got), len(want))
		}
	}
}

func TestHistoryQueriesAvoidParsingEveryRow(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	none, err := json.Marshal([]string{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		index, query string
		args         []any
	}{
		{"entries_attention_at", attentionCreatedQuery, []any{0, 1}},
		{"entries_topic", topicTaggedCountQuery, []any{string(none)}},
		{"idx_entries_at", topicUntaggedLatestQuery, []any{string(none)}},
	} {
		if plan := queryPlan(t, sp.db, c.query, c.args...); !strings.Contains(plan, c.index) {
			t.Errorf("want %s, got plan:\n%s", c.index, plan)
		}
	}
}

// One unreadable row must not keep the hub from opening its database.
func TestAttentionIndexSkipsMalformedRows(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE rows AS SELECT * FROM entries;
		INSERT INTO rows(id, n, at, thread, data) VALUES('bad', 1, 5, '', '{bad'), ('ask', 2, 5, '', '{"ask":{}}'), ('plain', 3, 5, '', '{}');
		CREATE INDEX rows_attention_at ON rows(at) WHERE ` + attentionCreatedWhere); err != nil {
		t.Fatal(err)
	}
	var ids string
	if err := db.QueryRow(`SELECT group_concat(id) FROM rows INDEXED BY rows_attention_at WHERE at >= 0 AND ` + attentionCreatedWhere).Scan(&ids); err != nil || ids != "ask" {
		t.Fatalf("indexed rows = %q, %v; want ask", ids, err)
	}
}
