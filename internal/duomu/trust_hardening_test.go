package duomu

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTrustClaudeNeverOverwritesExistingExternalConfig(t *testing.T) {
	t.Run("existing untrusted config is preserved verbatim and defers to dialog", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		stateFile := claudeStateFile(home)
		orig := `{"marker":"external","pref":"new"}` + "\n"
		if err := os.WriteFile(stateFile, []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}

		err := trustClaudeFolderAt(stateFile, proj)
		if !errors.Is(err, errClaudeTrustDeferToDialog) {
			t.Fatalf("trustClaudeFolderAt existing untrusted err = %v, want errClaudeTrustDeferToDialog", err)
		}
		b, readErr := os.ReadFile(stateFile)
		if readErr != nil || string(b) != orig {
			t.Fatalf("existing config altered: got %q want %q (err=%v)", b, orig, readErr)
		}
	})

	t.Run("fresh creation uses atomic link and succeeds on empty target", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		stateFile := claudeStateFile(home)
		if err := trustClaudeFolderAt(stateFile, proj); err != nil {
			t.Fatalf("trustClaudeFolderAt fresh create: %v", err)
		}
		b, err := os.ReadFile(stateFile)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Projects map[string]struct {
				HasTrustDialogAccepted bool `json:"hasTrustDialogAccepted"`
			} `json:"projects"`
		}
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatalf("unmarshal %s: %v", b, err)
		}
		if !got.Projects[proj].HasTrustDialogAccepted {
			t.Fatalf("fresh state file missing trust: %s", b)
		}
	})

	t.Run("concurrent external atomic rename is never rolled back", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		stateFile := claudeStateFile(home)
		extPayload := `{"marker":"external","pref":"committed"}` + "\n"

		// Race an external writer doing ordinary atomic rename (without any
		// .lock directory) against trustClaudeFolderAt on a fresh target.
		for range 12 {
			_ = os.Remove(stateFile)
			start := make(chan struct{})
			extDone := make(chan error, 1)
			collieDone := make(chan error, 1)
			go func() {
				<-start
				tmp := stateFile + ".ext"
				if err := os.WriteFile(tmp, []byte(extPayload), 0o600); err != nil {
					extDone <- err
					return
				}
				extDone <- os.Rename(tmp, stateFile)
			}()
			go func() {
				<-start
				collieDone <- trustClaudeFolderAt(stateFile, proj)
			}()
			close(start)
			if err := <-extDone; err != nil {
				t.Fatalf("external rename failed: %v", err)
			}
			if err := <-collieDone; err != nil && !errors.Is(err, errClaudeTrustDeferToDialog) {
				t.Fatalf("unexpected trustClaudeFolderAt error: %v", err)
			}
			// After the external writer commits, a subsequent call must never
			// overwrite the external content.
			if err := trustClaudeFolderAt(stateFile, proj); !errors.Is(err, errClaudeTrustDeferToDialog) {
				t.Fatalf("post-commit trustClaudeFolderAt err = %v, want errClaudeTrustDeferToDialog", err)
			}
			b, err := os.ReadFile(stateFile)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != extPayload {
				t.Fatalf("external config was clobbered: got %q want %q", b, extPayload)
			}
		}
	})
}

func TestTrustClaudeRespectsExternalLockDir(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	stateFile := claudeStateFile(home)
	lockDir := stateFile + ".lock"
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(lockDir)

	if err := trustClaudeFolder(home, proj); err == nil {
		t.Fatal("expected busy lock error when external .lock directory is held")
	}
	if _, err := os.Stat(lockDir); err != nil {
		t.Fatalf("external lock dir was removed: %v", err)
	}
	if _, err := os.Stat(stateFile); !os.IsNotExist(err) {
		t.Fatalf("state file created while locked: err=%v", err)
	}
}

func TestTrustClaudePreservesConfigSymlinkAndUpdatesTarget(t *testing.T) {
	t.Run("dangling symlink creates shared target without replacing symlink", func(t *testing.T) {
		home := t.TempDir()
		sharedDir := t.TempDir()
		target := filepath.Join(sharedDir, "shared-claude.json")
		link := claudeStateFile(home)
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		proj := filepath.Join(home, "repo")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}

		if err := trustClaudeFolder(home, proj); err != nil {
			t.Fatalf("trustClaudeFolder through dangling symlink: %v", err)
		}
		fi, err := os.Lstat(link)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("config symlink replaced: fi=%v err=%v", fi, err)
		}
		gotDest, err := os.Readlink(link)
		if err != nil || gotDest != target {
			t.Fatalf("symlink target changed: got %q want %q (err=%v)", gotDest, target, err)
		}
		b, err := os.ReadFile(target)
		if err != nil || !strings.Contains(string(b), `"hasTrustDialogAccepted": true`) {
			t.Fatalf("shared target missing trust update: %q (err=%v)", b, err)
		}
	})

	t.Run("existing symlink target is never replaced or clobbered", func(t *testing.T) {
		home := t.TempDir()
		sharedDir := t.TempDir()
		target := filepath.Join(sharedDir, "shared-claude.json")
		orig := `{"theme":"dark"}` + "\n"
		if err := os.WriteFile(target, []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}
		link := claudeStateFile(home)
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		proj := filepath.Join(home, "repo")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}

		if err := trustClaudeFolder(home, proj); !errors.Is(err, errClaudeTrustDeferToDialog) {
			t.Fatalf("existing untrusted symlink err = %v, want errClaudeTrustDeferToDialog", err)
		}
		fi, err := os.Lstat(link)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("config symlink replaced: fi=%v err=%v", fi, err)
		}
		if b, err := os.ReadFile(target); err != nil || string(b) != orig {
			t.Fatalf("shared target altered: %q (err=%v)", b, err)
		}
	})
}

func TestTrustRejectsNullAndNonObjectJSONWithoutPanic(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	badInputs := []struct {
		name string
		raw  string
	}{
		{"null", "null\n"},
		{"array", "[]\n"},
		{"number", "42\n"},
		{"string", `"hello"` + "\n"},
		{"empty", ""},
		{"malformed", "{bad"},
	}

	for _, tc := range badInputs {
		t.Run("claude_"+tc.name, func(t *testing.T) {
			home := t.TempDir()
			proj := filepath.Join(home, "proj")
			if err := os.MkdirAll(proj, 0o755); err != nil {
				t.Fatal(err)
			}
			file := claudeStateFile(home)
			if err := os.WriteFile(file, []byte(tc.raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := trustClaudeFolder(home, proj); err == nil {
				t.Fatalf("expected error for %s input, got nil", tc.name)
			}
			if b, err := os.ReadFile(file); err != nil || string(b) != tc.raw {
				t.Fatalf("file modified on invalid input: got %q want %q (err=%v)", b, tc.raw, err)
			}
		})
		t.Run("agy_"+tc.name, func(t *testing.T) {
			home := t.TempDir()
			proj := filepath.Join(home, "proj")
			if err := os.MkdirAll(proj, 0o755); err != nil {
				t.Fatal(err)
			}
			file := agySettings(home)
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(tc.raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := trustAgyFolder(home, proj); err == nil {
				t.Fatalf("expected error for %s input, got nil", tc.name)
			}
			if b, err := os.ReadFile(file); err != nil || string(b) != tc.raw {
				t.Fatalf("file modified on invalid input: got %q want %q (err=%v)", b, tc.raw, err)
			}
		})
	}

	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	file := claudeStateFile(home)
	if err := os.WriteFile(file, []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := &Server{herdr: newHerdr("", "test", t.TempDir()), home: home}
	srv.trustForStart(t.Context(), "", "claude", proj, nil, nil, []string{"--dangerously-skip-permissions"})
	if b, err := os.ReadFile(file); err != nil || string(b) != "null\n" {
		t.Fatalf("trustForStart altered null file: %q (err=%v)", b, err)
	}
}

func TestTrustForStartResolvesClaudeConfigDirLocalAndRemote(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	t.Run("local alias with CLAUDE_CONFIG_DIR writes alias state file only", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "repo")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		a, ok := parseLauncher("ccw", `CLAUDE_CONFIG_DIR=~/.claude-work claude --dangerously-skip-permissions`)
		if !ok {
			t.Fatal("parseLauncher failed")
		}
		srv := &Server{herdr: newHerdr("", "test", t.TempDir()), home: home}
		srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{a}}, nil)

		srv.trustForStart(t.Context(), "", "claude", proj, &a, nil, []string{"--dangerously-skip-permissions"})

		if _, err := os.Stat(claudeStateFile(home)); !os.IsNotExist(err) {
			t.Fatalf("default ~/.claude.json should not be created for alias with CLAUDE_CONFIG_DIR: err=%v", err)
		}
		altFile := filepath.Join(home, ".claude-work", ".claude.json")
		b, err := os.ReadFile(altFile)
		if err != nil {
			t.Fatalf("alias state file missing: %v", err)
		}
		if !strings.Contains(string(b), `"hasTrustDialogAccepted": true`) {
			t.Fatalf("alias state file missing trust flag: %s", b)
		}
	})

	t.Run("remote alias resolves CLAUDE_CONFIG_DIR on target node", func(t *testing.T) {
		localHome := t.TempDir()
		remoteHome := t.TempDir()
		projRemote := filepath.Join(remoteHome, "repo")
		if err := os.MkdirAll(projRemote, 0o755); err != nil {
			t.Fatal(err)
		}
		remoteAlias, ok := parseLauncher("ccr", `CLAUDE_CONFIG_DIR=~/.claude-remote claude`)
		if !ok {
			t.Fatal("parseLauncher failed")
		}
		nodeSrv := &Server{home: remoteHome, node: true}
		nodeSrv.aliases.put("", aliasReport{Aliases: []LauncherAlias{remoteAlias}}, nil)

		h, m := remoteNode(t, newFakeHerdr(t), nodeSrv.NodeRoutes(), true)
		m.Home, h.local.Home = remoteHome, localHome
		hubSrv := &Server{herdr: h, home: localHome}

		hubAlias := LauncherAlias{Name: remoteAlias.Name, Kind: remoteAlias.Kind, Env: remoteAlias.Env}
		hubSrv.trustForStart(t.Context(), m.ID, "claude", projRemote, &hubAlias, nil, []string{"--dangerously-skip-permissions"})

		if _, err := os.Stat(claudeStateFile(remoteHome)); !os.IsNotExist(err) {
			t.Fatalf("remote default ~/.claude.json should not be created: err=%v", err)
		}
		altFile := filepath.Join(remoteHome, ".claude-remote", ".claude.json")
		b, err := os.ReadFile(altFile)
		if err != nil {
			t.Fatalf("remote alias state file missing: %v", err)
		}
		if !strings.Contains(string(b), `"hasTrustDialogAccepted": true`) {
			t.Fatalf("remote alias state file missing trust flag: %s", b)
		}
	})

	t.Run("unconfirmed dynamic CLAUDE_CONFIG_DIR skips pre-trust safely", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "repo")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		a, ok := parseLauncher("ccv", `CLAUDE_CONFIG_DIR="$WORK_DIR" claude`)
		if !ok {
			t.Fatal("parseLauncher failed")
		}
		srv := &Server{herdr: newHerdr("", "test", t.TempDir()), home: home}
		srv.trustForStart(t.Context(), "", "claude", proj, &a, nil, []string{"--dangerously-skip-permissions"})

		if _, err := os.Stat(claudeStateFile(home)); !os.IsNotExist(err) {
			t.Fatalf("dynamic CLAUDE_CONFIG_DIR alias must not write default ~/.claude.json: err=%v", err)
		}
	})
}
