package duomu

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRouterCancelFencesStartupSettingsDuringFinalRead(t *testing.T) {
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("w41", routerLabel, routerName, "codex", sp.routerDir())
	f.panes[pane].status, f.panes[pane].screen = "blocked", codexLoginScreen
	entered, release := make(chan struct{}, 1), make(chan struct{})
	listCalls := 0
	f.afterList = func() {
		listCalls++
		if listCalls == 4 {
			f.readEntered, f.readGate = entered, release
		}
	}
	cancelled := make(chan error, 1)
	go func() { cancelled <- sp.CancelRouterStartup(t.Context(), pane) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("cancel did not reach the final read")
	}

	sp.mu.Lock()
	settings, gen := sp.st.Settings, sp.routerLaunchGen
	sp.mu.Unlock()
	settings.RouterKind = "codex"
	payload, err := json.Marshal(map[string]any{"settings": settings})
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	sp.s.superSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/super/settings", strings.NewReader(string(payload))))
	close(release)
	if err := <-cancelled; err != nil {
		t.Fatalf("cancel: %v", err)
	}
	sp.mu.Lock()
	current := sp.st.Settings.RouterKind
	newGen := sp.routerLaunchGen
	sp.mu.Unlock()
	if rec.Code != http.StatusConflict || current != "claude" || newGen != gen+1 {
		t.Fatalf("concurrent settings save = %d, kind=%s, gen=%d→%d; want 409, original kind and only cancel advancing the generation", rec.Code, current, gen, newGen)
	}
	rec = httptest.NewRecorder()
	sp.s.superSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/super/settings", strings.NewReader(string(payload))))
	sp.mu.Lock()
	current, paused := sp.st.Settings.RouterKind, sp.routerStartupCancelled
	sp.mu.Unlock()
	if rec.Code != http.StatusOK || current != "codex" || paused {
		t.Fatalf("settings retry = %d, kind=%s, paused=%t", rec.Code, current, paused)
	}
}

func TestRouterCancelFencesLoginSelectionThroughRedraw(t *testing.T) {
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("w42", routerLabel, routerName, "codex", sp.routerDir())
	f.panes[pane].status, f.panes[pane].screen = "blocked", codexLoginScreen
	entered, release := make(chan struct{}), make(chan struct{})
	submitted := make(chan error, 1)
	go func() {
		_, err := sp.s.submitDialog(t.Context(), pane, dialogSelection{Choice: "1", NoUnfold: true, beforeSend: func() error {
			close(entered)
			<-release
			return nil
		}}, false)
		submitted <- err
	}()
	select {
	case <-entered:
	case err := <-submitted:
		t.Fatalf("login selection never reached its submission gate: %v", err)
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("login selection did not reach its submission gate")
	}
	cancelErr := sp.CancelRouterStartup(t.Context(), pane)
	close(release)
	submitErr := <-submitted
	var conflict *cancelStartupError
	if !errors.As(cancelErr, &conflict) || conflict.status != http.StatusConflict || conflict.code != "dialog_submitting" || submitErr != nil {
		t.Fatalf("cancel during selection = %v; selection = %v; want 409 and successful selection", cancelErr, submitErr)
	}
	cancelErr = sp.CancelRouterStartup(t.Context(), pane)
	if !errors.As(cancelErr, &conflict) || conflict.status != http.StatusConflict || conflict.code != "login_choice_submitted" {
		t.Fatalf("cancel against the just-submitted screen = %v, want 409", cancelErr)
	}
	if got := f.count("workspace.close"); got != 0 {
		t.Fatalf("workspace closed %d times during login selection/redraw", got)
	}
}

func TestRouterCancelRechecksGenerationAtCloseAndPause(t *testing.T) {
	isolateHistory(t)
	for _, beforeClose := range []bool{true, false} {
		name := "before pause"
		if beforeClose {
			name = "after final screen read"
		}
		t.Run(name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("w43", routerLabel, routerName, "codex", sp.routerDir())
			f.panes[pane].status, f.panes[pane].screen = "blocked", codexLoginScreen
			advance := func() {
				sp.mu.Lock()
				sp.advanceRouterLaunchGenLocked()
				sp.mu.Unlock()
			}
			wantCloses := 1
			if beforeClose {
				wantCloses = 0
				entered, release := make(chan struct{}, 1), make(chan struct{})
				listCalls := 0
				f.afterList = func() {
					listCalls++
					if listCalls == 4 {
						f.readEntered, f.readGate = entered, release
					}
				}
				go func() {
					defer close(release)
					select {
					case <-entered:
						advance()
					case <-t.Context().Done():
					}
				}()
			} else {
				// With a sibling pane, cancellation uses pane.close, whose fake
				// callback runs after the final screen validation.
				f.panes["w43:p2"] = &fakePane{ws: "w43", cwd: sp.routerDir()}
				f.beforeClose = advance
			}
			err := sp.CancelRouterStartup(t.Context(), pane)
			var conflict *cancelStartupError
			if !errors.As(err, &conflict) || conflict.code != "session_changed" {
				t.Fatalf("cancel = %v, want session_changed", err)
			}
			sp.mu.Lock()
			paused := sp.routerStartupCancelled
			sp.mu.Unlock()
			if closes := f.count("workspace.close") + f.count("pane.close"); paused || closes != wantCloses {
				t.Fatalf("paused=%t, closes=%d, want paused=false and %d closes", paused, closes, wantCloses)
			}
		})
	}
}
