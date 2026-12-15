package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

const archiveDeleteCodexID = "38d7f3d4-6dda-405f-9712-31eaed874f33"

func codexDeleteFixture(t *testing.T, home, dir, suffix string) (sessionLifecycle, string) {
	t.Helper()
	dir = filepath.Join(home, dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-12-02T00-00-00-"+archiveDeleteCodexID+".jsonl")
	payload := `{"type":"session_meta","payload":{"id":"` + archiveDeleteCodexID + `"}}` + "\n"
	if suffix == codexZstSuffix {
		compressRollout(t, path, payload)
	} else if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	path += suffix
	return sessionLifecycle{
		Ended:    Ended{Kind: "codex", Session: archiveDeleteCodexID},
		NativeAt: time.Now(),
	}, path
}

func codexDeleteStateFixture(t *testing.T, home, rollout string, archived bool) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(home, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	_, err = db.Exec(`CREATE TABLE threads(id TEXT PRIMARY KEY, archived INTEGER, rollout_path TEXT);
		INSERT INTO threads VALUES(?,?,?)`, archiveDeleteCodexID, archived, rollout)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestArchiveDeleteCodexIndexedCompressed(t *testing.T) {
	s := lifecycleFixture(t)
	home := s.codexHome()
	target, file := codexDeleteFixture(t, home, "archived_sessions", codexZstSuffix)
	db := codexDeleteStateFixture(t, home, file[:len(file)-len(codexZstSuffix)], true)
	other := filepath.Join(home, "archived_sessions", "rollout-2026-12-02T00-00-00-38d7f3d4-6dda-405f-9712-31eaed874f34.jsonl")
	if err := os.WriteFile(other, []byte("unrelated"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	size, err := s.archivedCodexSize(t.Context(), target)
	if err != nil || size != info.Size() {
		t.Fatalf("archived size = %d, %v", size, err)
	}
	if err := s.deleteArchivedCodex(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	var remain int
	if err := db.QueryRow("SELECT COUNT(*) FROM threads WHERE id=?", target.Session).Scan(&remain); err != nil || remain != 0 {
		t.Fatalf("target index still exists: %d %v", remain, err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("target rollout still exists: %v", err)
	}
	if b, err := os.ReadFile(other); err != nil || string(b) != "unrelated" {
		t.Fatalf("unrelated rollout changed: %q, %v", b, err)
	}
}

func TestArchiveDeleteCodexPreflightRefusesUnsafeTargets(t *testing.T) {
	for _, name := range []string{"not archived", "restored", "live file", "outside index", "escaped symlink", "writer locked", "coordination locked", "invalid id", "sidecar symlink", "sidecar hardlink"} {
		t.Run(name, func(t *testing.T) {
			s := lifecycleFixture(t)
			home := s.codexHome()
			target, file := codexDeleteFixture(t, home, "archived_sessions", "")
			switch name {
			case "not archived":
				target.NativeAt = time.Time{}
			case "restored":
				codexDeleteStateFixture(t, home, file, false)
			case "live file":
				codexDeleteFixture(t, home, "sessions/2026/12/02", "")
			case "outside index":
				codexDeleteStateFixture(t, home, filepath.Join(t.TempDir(), filepath.Base(file)), true)
			case "escaped symlink":
				other := filepath.Join(t.TempDir(), "outside")
				if err := os.Rename(file, other); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(other, file); err != nil {
					t.Fatal(err)
				}
			case "writer locked", "coordination locked":
				dir := filepath.Join(home, "thread-writer-locks")
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				lockName := target.Session + ".lock"
				if name == "coordination locked" {
					lockName = ".coordination.lock"
				}
				lock, err := os.Create(filepath.Join(dir, lockName))
				if err != nil {
					t.Fatal(err)
				}
				if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := lock.Close(); err != nil {
						t.Error(err)
					}
				})
			case "invalid id":
				target.Session = "../" + filepath.Base(file)
			case "sidecar symlink", "sidecar hardlink":
				codexDeleteStateFixture(t, home, file, true)
				outside := filepath.Join(t.TempDir(), "outside")
				if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
					t.Fatal(err)
				}
				link := os.Symlink
				if name == "sidecar hardlink" {
					link = os.Link
				}
				if err := link(outside, filepath.Join(home, "state_5.sqlite-wal")); err != nil {
					t.Fatal(err)
				}
			}
			err := s.deleteArchivedCodex(t.Context(), target)
			if err == nil {
				t.Fatal("unsafe request deleted the fixture")
			}
			if name == "writer locked" && !errors.Is(err, errArchiveOccupied) {
				t.Fatalf("writer lock returned %v", err)
			}
			if name == "restored" || name == "live file" || name == "coordination locked" {
				var actionable archiveUserError
				if !errors.As(err, &actionable) || archivePublicError(err) != actionable {
					t.Fatalf("actionable error lost: %v", err)
				}
				if name != "coordination locked" && !errors.Is(err, errArchiveVersion) {
					t.Fatalf("archive version error lost: %v", err)
				}
			}
			if _, err := os.Stat(file); err != nil {
				t.Fatalf("unsafe request changed the fixture: %v", err)
			}
		})
	}
}

func TestArchiveDeleteCodexSharedLoadedThreadRefused(t *testing.T) {
	home := startFakeCodexDaemon(t, func(method string, _ json.RawMessage) (any, *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}) {
		if method != "thread/loaded/list" {
			t.Errorf("unexpected daemon request %q", method)
		}
		return map[string]any{"data": []string{archiveDeleteCodexID}}, nil
	})
	s := &Server{home: home}
	target, file := codexDeleteFixture(t, home, "archived_sessions", "")
	err := s.deleteArchivedCodex(t.Context(), target)
	if !errors.Is(err, errArchiveOccupied) {
		t.Fatalf("shared loaded thread returned %v", err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveDeleteCodexRemovesOnlyTargetHistory(t *testing.T) {
	s := lifecycleFixture(t)
	target, file := codexDeleteFixture(t, s.codexHome(), "archived_sessions", "")
	codexDeleteStateFixture(t, s.codexHome(), file, true)
	historyPath := filepath.Join(s.codexHome(), "thread_history_1.sqlite")
	db, err := sql.Open("sqlite", historyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE thread_turns(thread_id TEXT);
		INSERT INTO thread_turns VALUES(?),('other')`, target.Session); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteArchivedCodex(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := db.QueryRow("SELECT COUNT(*) FROM thread_turns WHERE thread_id='other'").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("unrelated history count: %d %v", rows, err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM thread_turns WHERE thread_id=?", target.Session).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("target history count: %d %v", rows, err)
	}
}

func TestArchiveDeleteCodexRespectsForkReferences(t *testing.T) {
	s := lifecycleFixture(t)
	target, file := codexDeleteFixture(t, s.codexHome(), "archived_sessions", "")
	other := filepath.Join(s.codexHome(), "archived_sessions", "rollout-2026-12-02T00-00-00-38d7f3d4-6dda-405f-9712-31eaed874f34.jsonl")
	payload := `{"type":"session_meta","payload":{"history_base":{"thread_id":"` + target.Session + `"}}}` + "\n"
	if err := os.WriteFile(other, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteArchivedCodex(t.Context(), target); !errors.Is(err, errCodexArchiveReferenced) {
		t.Fatalf("referenced rollout returned %v", err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("referenced fixture changed: %v", err)
	}
}

func TestArchiveDeleteCodexCollieAutoArchive(t *testing.T) {
	s := lifecycleFixture(t)
	target, file := codexDeleteFixture(t, s.codexHome(), "sessions/2026/12/02", "")
	target.NativeAt = time.Time{}
	target.ArchivedAt, target.StoppedAt = time.Now(), time.Now()
	target.AutoReason = "stopped"
	codexDeleteStateFixture(t, s.codexHome(), file, false)
	if err := s.deleteArchivedCodex(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("auto-archived rollout still exists: %v", err)
	}
}

func TestArchiveDeleteCodexAcceptsHomeAlias(t *testing.T) {
	for _, test := range []struct {
		name       string
		archived   bool
		indexAlias bool
	}{
		{"native archive with canonical index path", true, false},
		{"native archive with configured index path", true, true},
		{"Collie archive with canonical index path", false, false},
		{"Collie archive with configured index path", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := lifecycleFixture(t)
			physicalHome, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(t.TempDir(), "home")
			if err := os.Symlink(physicalHome, alias); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CODEX_HOME", filepath.Join(alias, ".codex"))
			home := filepath.Join(physicalHome, ".codex")
			dir := "archived_sessions"
			if !test.archived {
				dir = "sessions/2026/12/02"
			}
			target, file := codexDeleteFixture(t, home, dir, codexZstSuffix)
			if !test.archived {
				target.NativeAt = time.Time{}
				target.ArchivedAt, target.StoppedAt = time.Now(), time.Now()
				target.AutoReason = "stopped"
			}
			indexPath := file[:len(file)-len(codexZstSuffix)]
			if test.indexAlias {
				indexPath = filepath.Join(s.codexHome(), dir, filepath.Base(indexPath))
			}
			db := codexDeleteStateFixture(t, home, indexPath, test.archived)
			info, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			size, err := s.archivedCodexSize(t.Context(), target)
			if err != nil || size != info.Size() {
				t.Fatalf("size %d, want %d: %v", size, info.Size(), err)
			}
			if err := s.deleteArchivedCodex(t.Context(), target); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("rollout still exists: %v", err)
			}
			var present int
			if err := db.QueryRow("SELECT COUNT(*) FROM threads WHERE id=?", target.Session).Scan(&present); err != nil || present != 0 {
				t.Fatalf("target rows = %d: %v", present, err)
			}
		})
	}
}

func TestArchiveDeleteCodexPreservesForeignKeys(t *testing.T) {
	s := lifecycleFixture(t)
	home := s.codexHome()
	target, file := codexDeleteFixture(t, home, "archived_sessions", "")
	db := codexDeleteStateFixture(t, home, file, true)
	if _, err := db.Exec(`
		CREATE TABLE thread_attachments(thread_id TEXT REFERENCES threads(id) ON DELETE CASCADE);
		CREATE TABLE guardian_review_feedback(thread_id TEXT);
		CREATE TABLE other_thread_index(thread_id TEXT REFERENCES threads(id) ON DELETE CASCADE);
		INSERT INTO threads VALUES('another-thread', 1, '');
		INSERT INTO thread_attachments VALUES(?), ('another-thread');
		INSERT INTO guardian_review_feedback VALUES(?), ('another-thread');
		INSERT INTO other_thread_index VALUES(?), ('another-thread');
	`, target.Session, target.Session, target.Session); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteArchivedCodex(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"thread_attachments", "guardian_review_feedback", "other_thread_index"} {
		var targetRows, otherRows int
		if err := db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE thread_id=?", target.Session).Scan(&targetRows); err != nil || targetRows != 0 {
			t.Fatalf("%s target rows = %d: %v", table, targetRows, err)
		}
		if err := db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE thread_id='another-thread'").Scan(&otherRows); err != nil || otherRows != 1 {
			t.Fatalf("%s unrelated rows = %d: %v", table, otherRows, err)
		}
	}
	var violations int
	if err := db.QueryRow("SELECT COUNT(*) FROM pragma_foreign_key_check").Scan(&violations); err != nil || violations != 0 {
		t.Fatalf("foreign key violations = %d: %v", violations, err)
	}
}

func TestArchiveDeleteCodexRejectsReplacedRoot(t *testing.T) {
	s := lifecycleFixture(t)
	home := s.codexHome()
	_, file := codexDeleteFixture(t, home, "archived_sessions", "")
	db := codexDeleteStateFixture(t, home, file, true)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	root, _, err := openCodexArchiveRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	name := filepath.Base(codexArchiveStateDB(root))
	if err := checkCodexArchiveDBFiles(root, name); err != nil {
		t.Fatal(err)
	}
	moved := home + "-moved"
	if err := os.Rename(home, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), home); err != nil {
		t.Fatal(err)
	}
	if err := checkCodexArchiveDBFiles(root, name); !errors.Is(err, errArchiveIdentity) {
		t.Fatalf("replaced root returned %v", err)
	}
}
