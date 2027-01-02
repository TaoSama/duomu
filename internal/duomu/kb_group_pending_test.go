package duomu

import (
	"net/http"
	"sync"
	"testing"
)

func TestKBGroupPendingBelongsToTheSavedList(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "local", true: "remote"}[remote], func(t *testing.T) {
			r := newKBGroupCheckRig(t)
			call := kbGroupOwnerCall(r)
			_, view := call(http.MethodGet, nil)
			owner := r.sp.kb.group
			if remote {
				r.sp.s.kbPlacement = &kbPlacement{}
				defer func() { r.sp.s.kbPlacement = nil }()
			}
			report := func(n int) {
				t.Helper()
				cfg, err := r.sp.kbGroupSettings()
				if err != nil {
					t.Fatal(err)
				}
				owner.setBlock(cfg.Block, cfg.revision)
				list := owner.block.Load()
				list.count(n)
				if remote {
					r.sp.s.kbPlacement.view.Store(&kbPlacementView{kbPlacementRecord: kbPlacementRecord{Stage: kbPlacementReady}, Status: kbStatusOn,
						Owner: kbOwnerView{GroupRevision: list.revision, GroupPending: list.pending.Load()}})
				}
			}
			report(0)
			if _, before := call(http.MethodGet, nil); before["pending"] != float64(0) {
				t.Fatalf("before relist: %v", before)
			}
			save := func(enabled bool, block any, want int) {
				t.Helper()
				code, res := call(http.MethodPost, map[string]any{"version": view["version"], "block": block, "enabled": enabled})
				if code != want || code == http.StatusConflict && res["code"] != "pending" {
					t.Fatalf("save enabled=%t: %d %v", enabled, code, res)
				}
				if code == http.StatusOK {
					if res["pending"] != nil {
						t.Fatalf("old count on save: %v", res)
					}
					view = res
				}
			}
			newList := []kbGroupBlock{{Text: "新名单"}}
			save(true, newList, http.StatusConflict)
			save(false, newList, http.StatusOK)
			if _, after := call(http.MethodGet, nil); after["pending"] != nil {
				t.Fatalf("old count on GET: %v", after)
			}
			save(true, newList, http.StatusConflict)
			report(1)
			save(true, newList, http.StatusConflict)
			report(0)
			save(true, newList, http.StatusOK)
			save(false, newList, http.StatusOK)
			save(true, newList, http.StatusConflict)
		})
	}
}

func TestKBGroupCountCannotCrossARevision(t *testing.T) {
	c := newKBGroupChecker()
	lines := []kbGroupBlock{{Text: "同名"}}
	c.setBlock(lines, "first")
	old := c.block.Load()
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 5000 {
			old.count(0)
		}
	})
	c.setBlock(lines, "second")
	wg.Wait()
	if c.block.Load().pending.Load() != nil {
		t.Fatal("the old check finished the new list")
	}
}

func TestKBGroupHeartbeatDoesNotReturnPreviousCount(t *testing.T) {
	o, cfg := makeKBActiveRuntime(t, 5)
	zero := int64(0)
	o.leaseMu.Lock()
	o.view.GroupRevision, o.view.GroupPending = "old", &zero
	o.leaseMu.Unlock()
	cfg.GroupRevision = "new"
	cfg.GroupBlock = []kbGroupBlock{{Text: "新名单"}}
	// Hold the restart so that a genuine new count cannot finish.
	o.engine.stop()
	o.engine.lifeMu.Lock()
	defer o.engine.lifeMu.Unlock()
	view, err := o.activateWithRefresh(t.Context(), cfg, false, true)
	if err != nil || view.GroupPending != nil || view.GroupRevision != "new" {
		t.Fatalf("first heartbeat: %+v %v", view, err)
	}
}
