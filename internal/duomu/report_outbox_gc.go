package duomu

import (
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const isolatedOutboxDB = "report-outbox.db"

// SQLite reads a private snapshot of the open descriptor. It never reopens
// the worker path, which may refer to a different database during a move.
func probeAnchoredReportOutboxDB(file *os.File, info os.FileInfo) (state reportOutboxProbeState, version int, err error) {
	if info.Size() == 0 {
		return reportOutboxProbeNoTable, 0, nil
	}
	dir, err := os.MkdirTemp("", "duomu-outbox-probe-")
	if err != nil {
		return reportOutboxProbeMissing, 0, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	path := filepath.Join(dir, isolatedOutboxDB)
	snapshot, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return reportOutboxProbeMissing, 0, err
	}
	_, copyErr := io.CopyN(snapshot, file, info.Size())
	if err := errors.Join(copyErr, snapshot.Close()); err != nil {
		return reportOutboxProbeMissing, 0, err
	}
	return probeReportOutboxDB(path, true)
}

// Hold the same namespace lock as writers. Moves or replacements of outbox
// files or worker homes must hold this lock exclusively as well.
func (s *reportOutboxService) reclaimIsolatedWorkerOutbox(homesRoot *os.Root, instanceID string, now time.Time) bool {
	unlock, locked, err := tryLockIsolatedOutboxGC(homesRoot)
	if err != nil {
		log.Printf("report outbox (%s) gc lock: %v", instanceID, err)
	}
	if !locked {
		return false
	}
	defer func() {
		if err := unlock(); err != nil {
			log.Printf("report outbox (%s) gc unlock: %v", instanceID, err)
		}
	}()

	entry, err := homesRoot.Lstat(instanceID)
	if err != nil || !entry.IsDir() {
		return false
	}
	workerRoot, err := homesRoot.OpenRoot(instanceID)
	if err != nil {
		return false
	}
	defer workerRoot.Close()
	opened, err := workerRoot.Stat(".")
	if err != nil || !os.SameFile(entry, opened) {
		return false
	}
	workerPath := filepath.Join(s.dir, "worker-homes", instanceID)
	dirCurrent := func() bool {
		info, err := os.Lstat(workerPath)
		return err == nil && os.SameFile(entry, info)
	}
	if !workerRootSidecarsAbsent(workerRoot) || !dirCurrent() {
		return false
	}
	dbInfo, err := workerRoot.Lstat(isolatedOutboxDB)
	if errors.Is(err, os.ErrNotExist) {
		if !s.isolatedCleanupEligible(instanceID, entry.ModTime(), now) {
			return false
		}
	} else {
		if err != nil || !dbInfo.Mode().IsRegular() || !s.isolatedCleanupEligible(instanceID, dbInfo.ModTime(), now) {
			return false
		}
		file, err := workerRoot.OpenFile(isolatedOutboxDB, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return false
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !os.SameFile(dbInfo, info) {
			return false
		}
		if s.beforeIsolatedProbe != nil {
			s.beforeIsolatedProbe(instanceID)
		}
		state, version, err := probeAnchoredReportOutboxDB(file, info)
		if err != nil || (state != reportOutboxProbeNoTable && (state != reportOutboxProbeEmpty ||
			version < reportOutboxLockProtocolVersion && !s.legacyWritersStopped)) {
			return false
		}
		after, err := workerRoot.Lstat(isolatedOutboxDB)
		if err != nil || !os.SameFile(info, after) || info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) ||
			!dirCurrent() || !workerRootSidecarsAbsent(workerRoot) || !s.isolatedCleanupEligible(instanceID, after.ModTime(), now) {
			return false
		}
		if err := workerRoot.Remove(isolatedOutboxDB); err != nil {
			log.Printf("report outbox (%s) remove empty database: %v", instanceID, err)
			return false
		}
	}
	// Remove only an empty directory that still refers to the inspected home.
	if dirCurrent() {
		if err := homesRoot.Remove(instanceID); err != nil && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, os.ErrNotExist) {
			log.Printf("report outbox (%s) remove empty home: %v", instanceID, err)
		}
	}
	s.deleteCleanEmpty(instanceID)
	return true
}
