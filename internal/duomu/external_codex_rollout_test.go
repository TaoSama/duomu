package duomu

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestLocateExternalIgnoresCodexSubagentRollouts(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("process file descriptors are available on Linux and macOS")
	}
	root := t.TempDir()
	mainLog := "sessions/2026/11/26/rollout-2026-11-26T09-00-00-" + externalFirstID + ".jsonl"
	childLog := "sessions/2026/11/26/rollout-2026-11-26T09-00-01-" + externalOtherID + ".jsonl"
	writeFiles(t, root, map[string]string{
		mainLog:  `{"type":"session_meta","payload":{"id":"` + externalFirstID + `","source":"cli"}}` + "\n",
		childLog: `{"type":"session_meta","payload":{"id":"` + externalOtherID + `","source":{"subagent":{"thread_spawn":{"parent_thread_id":"` + externalFirstID + `"}}}}}` + "\n",
	})
	for _, log := range []string{mainLog, childLog} {
		f, err := os.OpenFile(filepath.Join(root, log), os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := f.Close(); err != nil {
				t.Error(err)
			}
		})
	}

	s := &Server{home: t.TempDir()}
	e := &External{
		Kind: "codex",
		PID:  os.Getpid(),
		launch: &procLaunch{
			env: map[string]string{"CODEX_HOME": root},
		},
	}
	s.locateExternal(e, &proc{pid: e.PID})
	if e.Session != externalFirstID || e.path != filepath.Join(root, mainLog) {
		t.Fatalf("session=%q path=%q, want main rollout %q", e.Session, e.path, mainLog)
	}
}

func TestLsofWritableSessionFilesDisablesNameResolution(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	const fakeLsof = `#!/bin/sh
[ "$*" = "-nP -p 1234 -Ffan" ] || exit 1
printf '%s\n' f1 aw n/writable.jsonl f2 ar n/readonly.jsonl f3 au n/presence/a.lock f4 ar n/presence/b.lock
`
	if err := os.WriteFile(filepath.Join(dir, "lsof"), []byte(fakeLsof), 0o700); err != nil {
		t.Fatal(err)
	}
	want := []string{"/writable.jsonl", "/presence/a.lock"}
	if got, complete := lsofWritableSessionFiles(1234); !complete || !slices.Equal(got, want) {
		t.Fatalf("lsof with name resolution disabled returned %q, want %q", got, want)
	}
}

func TestLsofFailureIsNotAnEmptyAnswer(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "lsof"), []byte("#!/bin/sh\necho f1\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if files, complete := lsofWritableSessionFiles(1234); complete || len(files) != 0 {
		t.Fatalf("failed lsof returned %q, complete=%t", files, complete)
	}
}

func TestLsofWritableSessionFilesDecodesEscapedNames(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	const fakeLsof = `#!/bin/sh
[ "$*" = "-nP -p 4321 -Ffan" ] || exit 1
printf '%s\n' f1 aw 'n/tmp/\xe9\xa1\xb9\xe7\x9b\xae/rollout.jsonl'
`
	if err := os.WriteFile(filepath.Join(dir, "lsof"), []byte(fakeLsof), 0o700); err != nil {
		t.Fatal(err)
	}
	want := []string{"/tmp/项目/rollout.jsonl"}
	if got, complete := lsofWritableSessionFiles(4321); !complete || !slices.Equal(got, want) {
		t.Fatalf("escaped lsof name returned %q, want %q", got, want)
	}
}
