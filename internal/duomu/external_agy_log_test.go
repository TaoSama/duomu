package duomu

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// noSuchPID is above every limit on process IDs, so nothing can be read about it.
const noSuchPID = 1 << 30

func TestLocateExternalAgyFindsUniqueNewWorkspaceLog(t *testing.T) {
	for _, tc := range []struct {
		name         string
		secondLog    bool
		earlierLog   bool
		resumeAbsent bool
		shared       bool
		locked       string // conversation whose presence lock is on disk but not open here
		unreadable   bool   // the files this process has open cannot be listed
		wantSession  string
	}{
		{name: "one new log", wantSession: externalFirstID},
		{name: "two new logs", secondLog: true},
		{name: "log predates process", earlierLog: true},
		{name: "explicit resume waits for its log", resumeAbsent: true},
		{name: "another AGY process shares the workspace", shared: true},
		{name: "log of an AGY process that has exited", locked: externalFirstID},
		{name: "locked log when open files are unknown", locked: externalFirstID, unreadable: true, wantSession: externalFirstID},
		{name: "only the other log belongs to an exited process", secondLog: true, locked: externalOtherID, wantSession: externalFirstID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, cwd := t.TempDir(), t.TempDir()
			root := filepath.Join(home, ".gemini", "antigravity-cli")
			first := filepath.Join("brain", externalFirstID, ".system_generated", "logs", "transcript.jsonl")
			logs := map[string]string{first: "{}\n"}
			if tc.secondLog {
				logs[filepath.Join("brain", externalOtherID, ".system_generated", "logs", "transcript.jsonl")] = "{}\n"
			}
			if tc.locked != "" {
				logs[filepath.Join("presence", tc.locked+".lock")] = ""
			}
			writeFiles(t, root, logs)
			db, err := sql.Open("sqlite", filepath.Join(root, "conversation_summaries.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			if _, err := db.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT, workspace_uris TEXT, last_modified_time TEXT)`); err != nil {
				t.Fatal(err)
			}
			workspaces, err := json.Marshal([]string{"file://" + cwd})
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{externalFirstID, externalOtherID} {
				if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, ?)`, id, string(workspaces), time.Now().UTC().Format(time.DateTime)); err != nil {
					t.Fatal(err)
				}
			}
			started := time.Now().Add(-time.Minute)
			if tc.earlierLog {
				directory, err := os.Stat(filepath.Join(root, "brain", externalFirstID))
				if err != nil {
					t.Fatal(err)
				}
				created := birthTime(directory)
				if created.IsZero() {
					created = directory.ModTime()
				}
				started = created.Add(time.Second)
			}
			process := &External{Kind: "agy", Cwd: cwd, Started: started, launch: &procLaunch{}, agySharedWorkspace: tc.shared}
			if tc.resumeAbsent {
				process.launch.args = []string{"--conversation", externalOtherID}
			}
			s := &Server{home: home}
			pid := os.Getpid()
			if tc.unreadable {
				pid = noSuchPID
			}
			s.locateExternal(process, &proc{pid: pid})
			if process.agyCandidate != (tc.wantSession != "") {
				t.Errorf("candidate = %t, want %t", process.agyCandidate, tc.wantSession != "")
			}
			wantPath := ""
			if tc.wantSession != "" {
				wantPath = filepath.Join(root, first)
			}
			if process.Session != tc.wantSession || process.path != wantPath {
				t.Fatalf("got session %q path %q, want %q at %q", process.Session, process.path, tc.wantSession, wantPath)
			}
		})
	}
}

func TestLocateExternalAgyPresence(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("process file descriptors are available on Linux and macOS")
	}
	firstLock := filepath.Join("presence", externalFirstID+".lock")
	otherLock := filepath.Join("presence", externalOtherID+".lock")
	firstLog := filepath.Join("brain", externalFirstID, agyTranscriptRelPath)
	for _, tc := range []struct {
		name     string
		files    []string
		arg      string
		readOnly bool
		want     string
	}{
		{name: "shared workspace", files: []string{firstLock}, want: externalFirstID},
		{name: "presence beats stale resume", files: []string{firstLock}, arg: externalOtherID, want: externalFirstID},
		{name: "lock and log agree", files: []string{firstLock, firstLog}, want: externalFirstID},
		{name: "multiple locks block resume fallback", files: []string{firstLock, otherLock}, arg: externalFirstID},
		{name: "multiple locks block even with a writable log", files: []string{firstLock, otherLock, firstLog}},
		{name: "invalid lock name", files: []string{filepath.Join("presence", "not-a-conversation.lock")}},
		{name: "wrong lock suffix", files: []string{filepath.Join("presence", externalFirstID+".lock.jsonl")}},
		{name: "nested lock", files: []string{filepath.Join("presence", "nested", externalFirstID+".lock")}},
		{name: "lock outside presence", files: []string{filepath.Join("other", externalFirstID+".lock")}},
		{name: "read-only lock", files: []string{firstLock}, readOnly: true},
		{name: "writable transcript", files: []string{firstLog}, want: externalFirstID},
		{name: "explicit resume", arg: externalOtherID, want: externalOtherID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, root := t.TempDir(), t.TempDir()
			homeLink := filepath.Join(t.TempDir(), "home")
			must(t, os.Symlink(home, homeLink))
			s := &Server{home: homeLink}
			cli := filepath.Join(home, ".gemini", "antigravity-cli")
			otherLog := filepath.Join("brain", externalOtherID, agyTranscriptRelPath)
			writeFiles(t, root, map[string]string{firstLog: "{}\n", otherLog: "{}\n"})
			must(t, os.MkdirAll(filepath.Dir(cli), 0o700))
			must(t, os.Symlink(root, cli))
			for _, file := range tc.files {
				path := filepath.Join(root, file)
				must(t, os.MkdirAll(filepath.Dir(path), 0o700))
				mode := os.O_CREATE | os.O_RDWR
				if tc.readOnly {
					mode = os.O_CREATE | os.O_RDONLY
				}
				f, err := os.OpenFile(path, mode, 0o600)
				must(t, err)
				t.Cleanup(func() { must(t, f.Close()) })
			}
			e := &External{Kind: "agy", Cwd: t.TempDir(), Started: time.Now(), launch: &procLaunch{}, agySharedWorkspace: true}
			if tc.arg != "" {
				e.launch.args = []string{"--conversation", tc.arg}
			}
			s.locateExternal(e, &proc{pid: os.Getpid()})
			wantPath, wantFormat := "", ""
			if tc.want != "" {
				wantRoot := s.agyCLIHome()
				if len(tc.files) > 0 {
					wantRoot = realDir(root)
				}
				wantPath, wantFormat = filepath.Join(wantRoot, "brain", tc.want, agyTranscriptRelPath), "agy"
			}
			if e.Session != tc.want || e.path != wantPath || e.format != wantFormat || e.agyCandidate {
				t.Fatalf("session=%q path=%q format=%q candidate=%t, want session=%q path=%q format=%q candidate=false",
					e.Session, e.path, e.format, e.agyCandidate, tc.want, wantPath, wantFormat)
			}
		})
	}
}

func TestSameExternalAgyChecksProcessAndSession(t *testing.T) {
	home := t.TempDir()
	s := &Server{home: home}
	writeFiles(t, filepath.Join(home, ".gemini", "antigravity-cli"), map[string]string{
		filepath.Join("brain", externalFirstID, agyTranscriptRelPath): "{}\n",
	})
	lockPath := filepath.Join(s.agyCLIHome(), "presence", externalFirstID+".lock")
	must(t, os.MkdirAll(filepath.Dir(lockPath), 0o700))
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	must(t, err)
	t.Cleanup(func() { must(t, f.Close()) })

	pid := os.Getpid()
	start := time.Date(2026, time.November, 27, 2, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	ps := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = -p ]; then\n  printf '%%s\\n' '%s'\nelse\n  printf '%%s\\n' '%s 1 pts/1 00:01 agy'\nfi\n",
		start.Format("Mon Jan _2 15:04:05 2006"), strconv.Itoa(pid))
	must(t, os.WriteFile(filepath.Join(dir, "ps"), []byte(ps), 0o700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		name, session string
		started       time.Time
		want          bool
	}{
		{"same process", externalFirstID, start, true},
		{"reused pid", externalFirstID, start.Add(-time.Second), false},
		{"changed session", externalOtherID, start, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &External{PID: pid, Session: tc.session, agyStarted: tc.started}
			if got := s.sameExternalAgy(t.Context(), e); got != tc.want {
				t.Fatalf("sameExternalAgy = %t, want %t", got, tc.want)
			}
		})
	}
}
