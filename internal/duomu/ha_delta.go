package duomu

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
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
	errHADelta     = errors.New("changes do not fit the standby's snapshot")
	errHADeltaDir  = errors.New(haDeltaDir + " is not a folder of the data folder, leaving it alone")
	haDeltaFreeGB  = diskFreeGB
	haDeltaTimeout = time.Minute // finding the changes takes about 5 seconds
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
func writeHADelta(ctx context.Context, out, old, cur *os.File) error {
	exe, err := executablePath()
	if err != nil {
		return err
	}
	args := []string{exe, haDeltaCommand}
	if nice, err := exec.LookPath("nice"); err == nil {
		args = append([]string{nice, "-n", "19"}, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, haDeltaTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = []string{"GOMAXPROCS=1"}
	cmd.ExtraFiles = []*os.File{old, cur}
	cmd.Stdout, cmd.Stderr = out, os.Stderr
	if err := cmd.Run(); err != nil {
		return errors.Join(err, ctx.Err())
	}
	return nil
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
	// Into a file first: a slow connection must not count as a stuck process,
	// and the whole snapshot can still be sent instead.
	out, err := os.OpenFile(filepath.Join(filepath.Dir(snap.path), "changes"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		log.Printf("ha: find snapshot changes: %v", err)
		return false
	}
	defer out.Close()
	err = writeHADelta(r.Context(), out, old, f)
	info, statErr := out.Stat()
	if err := errors.Join(err, statErr); err != nil {
		// Even when the standby hung up: it may have waited too long for this.
		log.Printf("ha: find snapshot changes: %v; this sync and the next are whole", err)
		m.forgetDeltaBases()
		return false
	}
	w.Header().Set(haDeltaHeader, haDeltaFormat)
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, io.NewSectionReader(out, 0, info.Size())); err != nil {
		log.Printf("ha: send snapshot changes: %v", err)
	}
	return true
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
		return old, errors.Join(errors.New("not enough free disk"), m.dropDeltaBases())
	}
	if err := os.Rename(snap.path, filepath.Join(dir, snap.sha256)); err != nil {
		return old, err
	}
	return old, m.dropDeltaBases(snap.sha256, have)
}

// removeInDeltaDir removes what is ours by name and type. It never follows a
// link: a folder put elsewhere, or anything else in it, belongs to somebody.
func (m *haManager) removeInDeltaDir(ours func(os.DirEntry) bool) error {
	if m.dataDir == "" {
		return nil
	}
	path := filepath.Join(m.dataDir, haDeltaDir)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errHADeltaDir
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) { // replaced just now
		return errors.Join(errHADeltaDir, err)
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	for _, e := range entries {
		if ours(e) {
			err = errors.Join(err, root.RemoveAll(e.Name()))
		}
	}
	return err
}

// dropDeltaBases removes the kept snapshots except these. Needs deltaMu.
func (m *haManager) dropDeltaBases(except ...string) error {
	return m.removeInDeltaDir(func(e os.DirEntry) bool {
		return e.Type().IsRegular() && validHARouterDigest(e.Name()) && !slices.Contains(except, e.Name())
	})
}

// tidyDeltaBases frees the disk when it gets full or when this hub has nobody
// to send snapshots to. It runs before each snapshot, which needs the room.
func (m *haManager) tidyDeltaBases() {
	m.mu.RLock()
	sends := m.role == "primary" && m.cfg.ActiveWarmID != ""
	m.mu.RUnlock()
	if !sends || haDeltaFreeGB(m.dataDir) < haDeltaMinFreeGB {
		m.forgetDeltaBases()
	}
}

func (m *haManager) forgetDeltaBases() {
	m.deltaMu.Lock()
	defer m.deltaMu.Unlock()
	if err := m.dropDeltaBases(); err != nil && !errors.Is(err, errHADeltaDir) { // cleanDeltaDir logged that
		log.Printf("ha: remove kept snapshots: %v", err)
	}
}

// cleanDeltaDir runs before this hub makes a snapshot: whatever is being made
// there was left by one that was killed.
func (m *haManager) cleanDeltaDir() {
	err := m.removeInDeltaDir(func(e os.DirEntry) bool {
		n, temp := strings.CutPrefix(e.Name(), haSnapTempPrefix)
		return temp && e.IsDir() && n != "" && strings.Trim(n, "0123456789") == "" // as os.MkdirTemp names them
	})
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
