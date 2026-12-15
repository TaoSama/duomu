package duomu

import (
	"errors"
	"sync"
	"testing"
)

// TestKBLifecycleTransitionsAreSerialized hammers start/stop/retry from many
// goroutines. The generation-guarded state machine must always settle in a
// coherent state with at most one tracked worker and no leaked goroutine.
func TestKBLifecycleTransitionsAreSerialized(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	e := sp.kb
	e.mu.Lock()
	e.settings.Enabled = true
	e.mu.Unlock()

	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch i % 3 {
			case 0:
				e.start()
			case 1:
				e.stop()
			case 2:
				_ = e.retry() // expected to conflict unless status==error
			}
		}(i)
	}
	wg.Wait()

	// Final explicit stop must converge regardless of the interleaving.
	e.stop()
	status, _, _, _ := e.snapshot()
	if status != kbStatusOff {
		t.Fatalf("after stop the engine must be off, got %q", status)
	}
	if e.cancel != nil {
		t.Fatal("off engine must not retain a cancel func")
	}
	// Restart works and reaches on, proving no generation was wedged.
	e.start()
	if !e.isOn() {
		t.Fatal("engine failed to come back on after serialized transitions")
	}
	status, _, _, _ = e.snapshot()
	if status != kbStatusOn {
		t.Fatalf("restarted engine must be on, got %q", status)
	}
}

// TestKBSettingsAndRulesAreGuardedByOneLock runs HTTP-shaped writers against
// worker-shaped readers so `go test -race` observes the happens-before edge
// that the old two-lock design lacked.
func TestKBSettingsAndRulesAreGuardedByOneLock(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	e := sp.kb

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			doc := e.currentSettings()
			doc.Version = int64(i)
			_, _, _, _ = e.saveSettings(doc) // conflicts are expected
		}(i)
		go func() {
			defer wg.Done()
			_ = e.currentSettings()
			_ = e.currentRules()
		}()
	}
	wg.Wait()

	// A version-matched save still succeeds after the concurrent storm and
	// preserves model fields not carried by the card payload (P1-17).
	e.mu.Lock()
	e.settings.ProviderID = "prov-1"
	e.settings.Model = "model-1"
	version := e.settings.Version
	e.mu.Unlock()
	next := kbSettings{Enabled: true, Version: version, AutoFade: false}
	saved, _, _, err := e.saveSettings(next)
	if err != nil {
		t.Fatalf("matched-version save failed: %v", err)
	}
	if saved.ProviderID != "prov-1" || saved.Model != "model-1" {
		t.Fatalf("model fields were cleared by the settings card save: %+v", saved)
	}
	if saved.AutoFade {
		t.Fatal("auto_fade=false must be persisted")
	}
}

func TestKBRetryOnlyLeavesErrorState(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	if err := sp.kb.retry(); !errors.Is(err, errKBNotInErrorState) {
		t.Fatalf("retry while on = %v, want errKBNotInErrorState", err)
	}
}
