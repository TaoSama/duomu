package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestRouterLoginMarkUsesActualPaneCLI(t *testing.T) {
	isolateHistory(t)
	for _, tc := range []struct {
		name      string
		kind      string
		screen    string
		wantLogin bool
	}{
		{name: "different CLI", kind: "claude", screen: codexLoginScreen},
		{name: "matching CLI", kind: "codex", screen: codexLoginScreen, wantLogin: true},
		{name: "unknown CLI", kind: "", screen: codexLoginScreen},
		{name: "proxy failure below menu", kind: "codex", screen: codexLoginScreen + "\nProxy Authentication Required (407)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("wCLI", routerLabel, routerName, tc.kind, sp.routerDir())
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = tc.screen
			// Start without a cached Router observation, such as the first
			// request following a hub or node restart.
			mux := http.NewServeMux()
			mux.HandleFunc(paneAskRoute, sp.s.paneAsk)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/panes/"+pane+"/ask", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("paneAsk = %d: %s", rec.Code, rec.Body.String())
			}
			var out struct {
				Asking   bool     `json:"asking"`
				Approval Approval `json:"approval"`
				Sig      string   `json:"sig"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			wantChoices := []string{"Sign in with ChatGPT", "Sign in with Device Code", "Sign in in another way"}
			if !out.Asking || out.Approval.TerminalOnly || out.Sig == "" || !slices.Equal(choiceLabels(out.Approval), wantChoices) {
				t.Fatalf("menu choices or signature missing: %s", rec.Body.String())
			}
			mark := out.Approval.Mark
			if login := mark != nil && mark.Label == loginApprovalLabel; login != tc.wantLogin {
				t.Errorf("actual CLI %q: mark = %+v, want login mark = %t", tc.kind, mark, tc.wantLogin)
			}
			cancel := requestCancelStartup(sp, `{"pane_id":"`+pane+`"}`)
			wantStatus := http.StatusConflict
			if tc.wantLogin {
				wantStatus = http.StatusOK
			}
			if cancel.Code != wantStatus {
				t.Fatalf("cancel = %d, want %d: %s", cancel.Code, wantStatus, cancel.Body.String())
			}
		})
	}
}
