package duomu

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestKBItemOriginVisibility(t *testing.T) {
	sp := kbB3TestSuper(t)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in, db := sp.kb.ingest, sp.kb.db
	const url = "https://team.feishu.cn/docx/DocPrivate99"
	ev := kbEvent{Source: "ext:larkx", Ref: "room", ChatName: "HiddenRoom849", ChatKind: "dm", At: time.Now(), MsgID: "msg1", Text: url}
	if err := in.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	id, chat := kbItemObjectID(url), kbObjectIDFor(ev)
	set := func(value int) {
		t.Helper()
		if _, err := db.Exec("UPDATE kb_objects SET sensitive=? WHERE object_id=?", value, chat); err != nil {
			t.Fatal(err)
		}
	}
	set(1)
	if n, err := in.resolveGenericItemTitlesWith(t.Context(), func(context.Context, string) (string, error) {
		t.Error("hidden document sent to title resolver")
		return "", nil
	}, 1, 1); err != nil || n != 0 {
		t.Fatalf("resolved=%d err=%v", n, err)
	}
	calls := 0
	sp.kb.executor = &kbB3FuncExecutor{fn: func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		calls++
		if !strings.Contains(req.User, "HiddenRoom849") {
			t.Errorf("visible origin missing from prompt")
		}
		set(1)
		return json.RawMessage(`{"items":[{"id":"docs/` + id + `","importance":"P1","note":"HiddenTag793"}]}`), nil
	}}
	if n, err := sp.kb.tagDueItems(t.Context(), 1); err != nil || n != 0 || calls != 0 {
		t.Errorf("hidden source tagged=%d calls=%d err=%v", n, calls, err)
	}
	set(0)
	if n, err := sp.kb.tagDueItems(t.Context(), 1); err != nil || n != 0 || calls != 1 {
		t.Errorf("stale response tagged=%d calls=%d err=%v", n, calls, err)
	}
	set(0)
	if n, err := in.resolveGenericItemTitlesWith(t.Context(), func(context.Context, string) (string, error) { set(1); return "StaleTitle798", nil }, 1, 1); err != nil || n != 0 {
		t.Errorf("title committed while origin hidden: %d %v", n, err)
	}
	set(0)
	if _, err := db.Exec("UPDATE kb_objects SET expire_at=1 WHERE object_id=?", chat); err != nil {
		t.Fatal(err)
	}
	if n, err := in.backfillItemsFromStoredOutbox(); err != nil || n != 0 {
		t.Errorf("expired origin backfilled: %d %v", n, err)
	}
	var tagged int64
	if err := db.QueryRow("SELECT tagged_at FROM kb_items WHERE object_id=?", id).Scan(&tagged); err != nil || tagged != 0 {
		t.Errorf("tag marker=%d err=%v", tagged, err)
	}
}
