package duomu

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/snapdelta"
)

// A standby that says it can gets only what changed since the snapshot it has
// (internal/snapdelta). For that the primary keeps the last snapshot it sent.
// Without a matching one, or when anything goes wrong, it sends the whole one.
const (
	haDeltaHeader    = "X-Duomu-HA-Delta"
	haDeltaFormat    = "1"
	haDeltaDir       = "ha-delta" // kept snapshots, named by their SHA-256
	haDeltaCommand   = "ha-delta" // this program, started by sendDelta
	haDeltaMinFreeGB = 3          // with less free disk no snapshot is kept
	haSnapTempPrefix = "duomu-ha-snap-"
)

var (
	errHADelta    = errors.New("changes do not fit the standby's snapshot")
	haDeltaFreeGB = diskFreeGB
)

// runHADelta writes the changes between the files 3 and 4 to stdout.
func runHADelta() int {
	old, cur := os.NewFile(3, "old"), os.NewFile(4, "new")
	err := func() error {
		oldInfo, err := old.Stat()
		if err != nil {
			return err
		}
		curInfo, err := cur.Stat()
		if err != nil {
			return err
		}
		return snapdelta.Write(os.Stdout, old, cur, oldInfo.Size(), curInfo.Size())
	}()
	if err != nil {
		log.Printf("ha: snapshot changes: %v", err)
		return 1
	}
	return 0
}

// writeHADelta does the work in a process of its own, on one core and after
// everything else, so that the hub stays responsive.
func writeHADelta(ctx context.Context, w io.Writer, old, cur *os.File) error {
	exe, err := executablePath()
	if err != nil {
		return err
	}
	args := []string{exe, haDeltaCommand}
	if nice, err := exec.LookPath("nice"); err == nil {
		args = append([]string{nice, "-n", "19"}, args...)
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = []string{"GOMAXPROCS=1"}
	cmd.ExtraFiles = []*os.File{old, cur}
	cmd.Stdout, cmd.Stderr = w, os.Stderr
	cmd.WaitDelay = 5 * time.Second
	return cmd.Run()
}

// sendDelta answers with the changes to the snapshot the standby has, and
// keeps this one for the next time. False: nothing is sent yet.
func (m *haManager) sendDelta(w http.ResponseWriter, r *http.Request, f *os.File, snap versionedSnapshotFile) bool {
	have := strings.ToLower(strings.Trim(r.Header.Get("If-None-Match"), `"`))
	old, err := m.keepDeltaBase(snap, have)
	if err != nil {
		log.Printf("ha: keep the snapshot for the next sync: %v", err)
	}
	if old == nil {
		return false
	}
	defer old.Close()
	w.Header().Set(haDeltaHeader, haDeltaFormat)
	w.WriteHeader(http.StatusOK)
	out := &answerWriter{w: w}
	if err := writeHADelta(r.Context(), out, old, f); err != nil {
		if !out.broken && r.Context().Err() == nil { // not the connection
			log.Printf("ha: send snapshot changes: %v; the next sync is whole", err)
			_ = os.Remove(old.Name())
		}
		panic(http.ErrAbortHandler) // the standby must not take this for the end
	}
	return true
}

// answerWriter remembers whether the connection broke.
type answerWriter struct {
	w      io.Writer
	broken bool
}

func (a *answerWriter) Write(b []byte) (int, error) {
	n, err := a.w.Write(b)
	a.broken = a.broken || err != nil
	return n, err
}

// keepDeltaBase opens the kept snapshot called have, if any, and keeps it and
// snap: the standby still has the old one if this answer gets lost. Others go.
func (m *haManager) keepDeltaBase(snap versionedSnapshotFile, have string) (*os.File, error) {
	m.deltaMu.Lock()
	defer m.deltaMu.Unlock()
	dir, err := ensureNoSymlinkSubdir(m.dataDir, haDeltaDir)
	if err != nil {
		return nil, err
	}
	var old *os.File
	if validHARouterDigest(have) {
		if old, err = os.Open(filepath.Join(dir, have)); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	if haDeltaFreeGB(dir) < haDeltaMinFreeGB {
		return old, errors.Join(errors.New("not enough free disk"), m.dropDeltaBases(dir))
	}
	if err := os.Rename(snap.path, filepath.Join(dir, snap.sha256)); err != nil {
		return old, err
	}
	return old, m.dropDeltaBases(dir, snap.sha256, have)
}

// dropDeltaBases removes the kept snapshots except these.
func (m *haManager) dropDeltaBases(dir string, except ...string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || slices.Contains(except, e.Name()) { // a directory is a snapshot being made
			continue
		}
		err = errors.Join(err, os.Remove(filepath.Join(dir, e.Name())))
	}
	return err
}

// tidyDeltaBases frees the disk of a hub that has nobody to send snapshots to.
func (m *haManager) tidyDeltaBases() {
	m.mu.RLock()
	sends := m.role == "primary" && m.cfg.ActiveWarmID != ""
	m.mu.RUnlock()
	if sends || m.dataDir == "" {
		return
	}
	m.deltaMu.Lock()
	defer m.deltaMu.Unlock()
	dir := filepath.Join(m.dataDir, haDeltaDir)
	if err := m.dropDeltaBases(dir); err != nil && !os.IsNotExist(err) {
		log.Printf("ha: remove kept snapshots: %v", err)
	}
}

// cleanDeltaDir runs before this hub makes a snapshot: whatever is being made
// there was left by one that was killed.
func (m *haManager) cleanDeltaDir() {
	if m.dataDir == "" {
		return
	}
	left, err := filepath.Glob(filepath.Join(m.dataDir, haDeltaDir, haSnapTempPrefix+"*"))
	for _, dir := range left {
		err = errors.Join(err, os.RemoveAll(dir))
	}
	if err != nil {
		log.Printf("ha: remove unfinished snapshots: %v", err)
	}
}

// openPullBase opens the snapshot a standby already has, for the changes to it.
func (m *haManager) openPullBase(sha string) *os.File {
	m.mu.RLock()
	role, path, have := m.role, m.standbySnapPath, m.standbySnapSHA
	m.mu.RUnlock()
	if role != "standby" {
		return nil
	}
	if sha == "" || sha != have {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		log.Printf("ha standby: open the snapshot: %v", err)
		return nil
	}
	return f
}

// logPullKind logs when snapshots start to come another way.
func (m *haManager) logPullKind(delta bool) {
	kind := "whole"
	if delta {
		kind = "as changes"
	}
	m.mu.Lock()
	same := m.pullKind == kind
	m.pullKind = kind
	m.mu.Unlock()
	if !same {
		log.Printf("ha standby: snapshots now come %s", kind)
	}
}
