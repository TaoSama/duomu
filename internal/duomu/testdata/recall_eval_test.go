package duomu

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Installed only into temporary source trees by scripts/recall_eval.py.
// Exercise keyword recall in unscoped main chat, with a memory-only index.
func TestOfflineMemoryRecall(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	root := os.Getenv("EVAL_MEMORY")
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && err != sql.ErrTxDone {
			t.Error(err)
		}
	}()
	count := 0
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() || !strings.HasSuffix(p, ".md") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if isGeneratedTaskIndex(rel, string(body)) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		count++
		return upsertSearchDoc(tx, memoryDocFor(string(body), "memory/"+rel, rel, searchKindMemory, info.ModTime()))
	})
	if err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("empty memory index")
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(os.Getenv("EVAL_SAMPLES"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := in.Close(); err != nil {
			t.Error(err)
		}
	}()
	out, err := os.Create(os.Getenv("EVAL_RESULTS"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := out.Close(); err != nil {
			t.Error(err)
		}
	}()
	enc := json.NewEncoder(out)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(nil, 16<<20)
	for scanner.Scan() {
		var c struct {
			ID, Text string
			Raw      *string
			Answer   bool
		}
		if err = json.Unmarshal(scanner.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		raw := c.Text
		if c.Raw != nil {
			raw = *c.Raw
		}
		sp.st.Entries = []*Entry{{ID: "entry", Role: "user", Thread: mainThread, Text: c.Text, Answer: c.Answer}}
		batch := []*Trigger{{Source: "chat", Thread: mainThread, Ref: "entry", Text: raw}}
		start := time.Now()
		_, q, conflict, ok := sp.deliveryResolvedScopeContext(batch, nil)
		if conflict || !ok {
			t.Fatal("invalid evaluation scope")
		}
		hits := sp.recallMemoryByKeywords(extractRecallKeywords(q), "", false, "", autoRecallBudgetBytes)
		elapsed := time.Since(start)
		paths := []string{}
		for _, h := range hits {
			paths = append(paths, h.Path)
		}
		if err = enc.Encode(map[string]any{"id": c.ID, "paths": paths, "us": elapsed.Microseconds(), "documents": count}); err != nil {
			t.Fatal(err)
		}
	}
	if err = scanner.Err(); err != nil {
		t.Fatal(err)
	}
}
