package duomu

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTrustAgyFolder(t *testing.T) {
	home := t.TempDir()
	real := filepath.Join(home, "real")
	os.Mkdir(real, 0o755)
	link := filepath.Join(home, "link")
	os.Symlink(real, link)
	file := agySettings(home)
	os.MkdirAll(filepath.Dir(file), 0o755)
	os.WriteFile(file, []byte(`{"model":"x","trustedWorkspaces":["/old"]}`), 0o600)

	for i := 0; i < 2; i++ { // the second call changes nothing
		if err := trustAgyFolder(home, link); err != nil {
			t.Fatal(err)
		}
	}
	var got struct {
		Model   string   `json:"model"`
		Trusted []string `json:"trustedWorkspaces"`
	}
	b, _ := os.ReadFile(file)
	json.Unmarshal(b, &got)
	realResolved, _ := filepath.EvalSymlinks(real)
	if got.Model != "x" || len(got.Trusted) != 3 || got.Trusted[0] != "/old" || got.Trusted[1] != link || got.Trusted[2] != realResolved {
		t.Fatalf("settings = %s", b)
	}
	if err := trustAgyFolder(t.TempDir(), "/tmp"); err != nil { // no settings file yet
		t.Fatal(err)
	}
}

func TestTrustAgyConcurrentFolders(t *testing.T) {
	home := t.TempDir()
	const launches = 12
	start := make(chan struct{})
	errs := make(chan error, launches)
	for i := range launches {
		go func() {
			<-start
			errs <- trustAgyFolder(home, filepath.Join(home, fmt.Sprint(i)))
		}()
	}
	close(start)
	for range launches {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	var got struct{ TrustedWorkspaces []string }
	b, err := os.ReadFile(agySettings(home))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &got); err != nil || len(got.TrustedWorkspaces) != launches {
		t.Fatalf("lost concurrent trust entries: %s, %v", b, err)
	}
}

func TestTrustDirOnTarget(t *testing.T) {
	targetHome := t.TempDir()
	real := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(targetHome, "project")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	otherLink := filepath.Join(targetHome, "other-project")
	if err := os.Symlink(real, otherLink); err != nil {
		t.Fatal(err)
	}
	node := (&Server{home: targetHome, node: true}).NodeRoutes()
	h, m := remoteNode(t, newFakeHerdr(t), node, true)
	m.Home, h.local.Home = targetHome, targetHome
	s := &Server{herdr: h}
	for _, tc := range []struct {
		dir, shown string
		want       bool
	}{
		{link, "~/project", true},
		{link, real, true},
		{real, "~/project", true},
		{real, link, true},
		{link, otherLink, true},
		{link, "/another/project", false},
		{link, link + "-other", false},
	} {
		for _, machine := range []string{"", m.ID} {
			if got := s.matchesTrustDir(t.Context(), machine, tc.dir, tc.shown); got != tc.want {
				t.Errorf("matchesTrustDir(%q, %q, %q) = %v, want %v", machine, tc.dir, tc.shown, got, tc.want)
			}
		}
	}
}

func TestPickChoice(t *testing.T) {
	a := Approval{Choices: []Choice{
		{Label: "GPT-6.1-Sol (current)   Latest workhorse model", Text: "1"},
		{Label: "GPT-6-Astra   Frontier intelligence", Text: "2"},
		{Label: "GPT-6.1 Terra   GPT-6.1 Terra Codex model.", Text: "3"},
	}}
	for want, label := range map[string]string{"2": "GPT-6-Astra", "terra": "GPT-6.1 Terra", "6.1-sol": "GPT-6.1-Sol"} {
		if c, ok := pickChoice(a, want); !ok || !strings.HasPrefix(c.Label, label) {
			t.Errorf("pickChoice(%q) = %q %v", want, c.Label, ok)
		}
	}
	if _, ok := pickChoice(a, "gpt"); ok {
		t.Error("an ambiguous label picked a choice")
	}
	cursor := Approval{Choices: []Choice{{Label: "Review hooks", Keys: []string{"enter"}}, {Label: "Trust all and continue", Keys: []string{"down", "enter"}}}}
	if c, ok := pickChoice(cursor, "2"); !ok || c.Label != "Trust all and continue" {
		t.Errorf("by position: %q %v", c.Label, ok)
	}
}

func TestTrustClaudeFolderPreservesFieldsAndSymlink(t *testing.T) {
	home := t.TempDir()
	realDir := filepath.Join(home, "real-proj")
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(home, "link-proj")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	realResolved, err := filepath.EvalSymlinks(realDir)
	if err != nil {
		t.Fatal(err)
	}

	// Existing untrusted ~/.claude.json is left byte-for-byte untouched and
	// defers to Claude Code's interactive trust confirmation.
	file := claudeStateFile(home)
	seed := `{
  "theme": "dark",
  "oauthAccount": {"emailAddress": "dev@example.com"},
  "projects": {
    "/existing": {"hasTrustDialogAccepted": true, "allowedTools": ["Read"]},
    "` + filepath.ToSlash(linkDir) + `": {"allowedTools": ["Bash"], "mcpServers": {"demo": {}}}
  }
}`
	if err := os.WriteFile(file, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	if err := os.Chtimes(file, past, past); err != nil {
		t.Fatal(err)
	}
	if err := trustClaudeFolder(home, linkDir); !errors.Is(err, errClaudeTrustDeferToDialog) {
		t.Fatalf("trustClaudeFolder existing untrusted = %v, want errClaudeTrustDeferToDialog", err)
	}
	if raw, err := os.ReadFile(file); err != nil || string(raw) != seed {
		t.Fatalf("existing untrusted config was modified: %q (err=%v)", raw, err)
	}
	if info, err := os.Stat(file); err != nil || !info.ModTime().Equal(past) {
		t.Fatalf("existing untrusted file mtime changed: info=%v err=%v", info, err)
	}

	// Already-trusted existing file succeeds read-only without rewriting.
	trustedHome := t.TempDir()
	trustedFile := claudeStateFile(trustedHome)
	trustedSeed := `{
  "theme": "dark",
  "projects": {
    "` + filepath.ToSlash(linkDir) + `": {"hasTrustDialogAccepted": true, "allowedTools": ["Bash"]},
    "` + filepath.ToSlash(realResolved) + `": {"hasTrustDialogAccepted": true}
  }
}`
	if err := os.WriteFile(trustedFile, []byte(trustedSeed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(trustedFile, past, past); err != nil {
		t.Fatal(err)
	}
	if err := trustClaudeFolder(trustedHome, linkDir); err != nil {
		t.Fatalf("already-trusted file failed: %v", err)
	}
	if info, err := os.Stat(trustedFile); err != nil || !info.ModTime().Equal(past) {
		t.Fatalf("idempotent trustClaudeFolder rewrote file: info=%v err=%v", info, err)
	}

	// Fresh home creates ~/.claude.json atomically with both link and target paths.
	freshHome := t.TempDir()
	if err := trustClaudeFolder(freshHome, linkDir); err != nil {
		t.Fatal(err)
	}
	freshFile := claudeStateFile(freshHome)
	info1, err := os.Stat(freshFile)
	if err != nil {
		t.Fatalf("fresh claude state file not created: %v", err)
	}
	if perm := info1.Mode().Perm(); perm != 0o600 {
		t.Fatalf("claude state file mode = %o, want 0600", perm)
	}
	if err := os.Chtimes(freshFile, past, past); err != nil {
		t.Fatal(err)
	}
	if err := trustClaudeFolder(freshHome, linkDir); err != nil {
		t.Fatal(err)
	}
	if info2, err := os.Stat(freshFile); err != nil || !info2.ModTime().Equal(past) {
		t.Fatalf("second trustClaudeFolder rewrote file: info=%v err=%v", info2, err)
	}
	b, err := os.ReadFile(freshFile)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Projects map[string]map[string]any `json:"projects"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Projects[linkDir]["hasTrustDialogAccepted"] != true || got.Projects[realResolved]["hasTrustDialogAccepted"] != true {
		t.Fatalf("fresh state file missing link/real trust: %s", b)
	}

	badHome := t.TempDir()
	badFile := claudeStateFile(badHome)
	if err := os.WriteFile(badFile, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := trustClaudeFolder(badHome, realDir); err == nil || errors.Is(err, errClaudeTrustDeferToDialog) {
		t.Fatalf("expected parse error for malformed ~/.claude.json, got %v", err)
	}
	if raw, _ := os.ReadFile(badFile); string(raw) != "{broken" {
		t.Fatalf("malformed file was modified: %q", raw)
	}
}

func TestTrustClaudeFolderConcurrentWrites(t *testing.T) {
	home := t.TempDir()
	const launches = 12
	start := make(chan struct{})
	errs := make(chan error, launches)
	for i := range launches {
		go func() {
			<-start
			errs <- trustClaudeFolder(home, filepath.Join(home, fmt.Sprintf("proj-%d", i)))
		}()
	}
	close(start)
	created := 0
	for range launches {
		err := <-errs
		switch {
		case err == nil:
			created++
		case errors.Is(err, errClaudeTrustDeferToDialog):
		default:
			t.Fatalf("unexpected concurrent error: %v", err)
		}
	}
	if created != 1 {
		t.Fatalf("concurrent creates succeeded = %d, want 1", created)
	}
	var got struct {
		Projects map[string]struct {
			HasTrustDialogAccepted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	b, err := os.ReadFile(claudeStateFile(home))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &got); err != nil || len(got.Projects) != 1 {
		t.Fatalf("concurrent claude trust state invalid: count=%d err=%v body=%s", len(got.Projects), err, b)
	}
}

func TestTrustForStartGatesClaudeAndRemoteNode(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	localHome := t.TempDir()
	remoteHome := t.TempDir()
	projLocal := filepath.Join(localHome, "work")
	projRemote := filepath.Join(remoteHome, "work")
	if err := os.MkdirAll(projLocal, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projRemote, 0o755); err != nil {
		t.Fatal(err)
	}

	node := (&Server{home: remoteHome, node: true}).NodeRoutes()
	h, m := remoteNode(t, newFakeHerdr(t), node, true)
	m.Home, h.local.Home = remoteHome, localHome
	srv := &Server{herdr: h, home: localHome}

	srv.trustForStart(t.Context(), "", "claude", projLocal, nil, nil, []string{"--model", "sonnet"})
	if _, err := os.Stat(claudeStateFile(localHome)); !os.IsNotExist(err) {
		t.Fatalf("non-bypass claude wrote ~/.claude.json: err=%v", err)
	}
	srv.trustForStart(t.Context(), "", "codex", projLocal, nil, nil, []string{"--dangerously-skip-permissions"})
	if _, err := os.Stat(claudeStateFile(localHome)); !os.IsNotExist(err) {
		t.Fatalf("codex wrote ~/.claude.json: err=%v", err)
	}

	srv.trustForStart(t.Context(), "", "claude", projLocal, nil, nil, []string{"--dangerously-skip-permissions"})
	srv.trustForStart(t.Context(), m.ID, "claude", projRemote, nil, nil, []string{"--dangerously-skip-permissions"})
	for label, pair := range map[string][2]string{
		"local":  {localHome, projLocal},
		"remote": {remoteHome, projRemote},
	} {
		b, err := os.ReadFile(claudeStateFile(pair[0]))
		if err != nil {
			t.Fatalf("%s ~/.claude.json missing: %v", label, err)
		}
		if !strings.Contains(string(b), `"hasTrustDialogAccepted": true`) {
			t.Fatalf("%s ~/.claude.json missing trust flag: %s", label, b)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/trust", bytes.NewBufferString(`{"kind":"codex","dir":"/tmp"}`))
	node.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("node /api/trust codex status = %d, want 400", rec.Code)
	}
}
