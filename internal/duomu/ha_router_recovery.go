package duomu

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

type routerRecheck struct {
	ConfirmArchive string `json:"confirm_archive"`
	archive        string
}

func (s *Server) verifyHARouter(w http.ResponseWriter, r *http.Request) {
	var request routerRecheck
	if !decode(w, r, &request) {
		return
	}
	m := s.ensureHA()
	if err := m.recheckRouter(r.Context(), &request); err != nil {
		result := map[string]any{"error": err.Error()}
		if detail := routerLockDetailFromErr(err); detail != nil {
			result["lock"] = detail
		}
		if request.archive != "" {
			result["archive"] = request.archive
		}
		writeJSON(w, http.StatusConflict, result)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": m.Status()})
}

func (m *haManager) recheckRouter(ctx context.Context, request *routerRecheck) error {
	// HA administration bypasses the business write gate. Serialize with
	// fencing and the ordinary Router sync before checking write authority.
	m.srv.haWriteMu.RLock()
	defer m.srv.haWriteMu.RUnlock()
	unlock := m.lockRouterSnapshot()
	defer unlock()
	m.mu.RLock()
	active := m.acceptsBusinessWritesLocked() && (m.routerStatus.ReadOnly || (!m.routerStatus.Verified && m.routerStatus.Error != ""))
	epoch := m.cfg.Lease.Epoch
	m.mu.RUnlock()
	if !active {
		return errors.New("Router verification requires an active primary with a read-only Router")
	}
	status := HARouterStatus{Supported: true, LagSec: -1}
	err := m.verifyActiveRouter(ctx, &status, m.opts.Standby, request)
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.acceptsBusinessWritesLocked() || m.cfg.Lease.Epoch != epoch {
		return errors.New("primary lease changed during Router verification")
	}
	if err != nil {
		m.routerStatus.Error = err.Error()
		m.routerStatus.Lock = routerLockDetailFromErr(err)
		return err
	}
	status.ReadOnly = false
	status.Error = ""
	status.Lock = nil
	m.routerStatus = status
	// Invalidate cached snapshot fingerprint so the next standby pull
	// publishes and syncs the verified tree immediately without a restart.
	m.lastSnapFP = ""
	m.lastSnapSHA = ""
	m.lastSnapEpoch = 0
	m.lastSnapSeq = 0
	return nil
}

func verifyRouterInventory(ctx context.Context, dataDir string, published []byte, request *routerRecheck) (int, error) {
	dir := filepath.Join(dataDir, "router")
	var files map[string]routerFile
	var deleted map[string]string
	_, statErr := os.Lstat(dir)
	if errors.Is(statErr, fs.ErrNotExist) {
		if err := checkHARouterHistory(dataDir, nil, nil); err != nil {
			var le *haRouterLockError
			if errors.As(err, &le) {
				d := le.detail
				d.Reason = haRouterLockMissingDir
				return 0, &haRouterLockError{detail: d, msg: "Router directory missing: " + le.msg, cause: err}
			}
			return 0, newHARouterLockError(haRouterLockMissingDir, "Router directory missing: "+err.Error(), err)
		}
		return 0, nil
	}
	if statErr != nil {
		return 0, statErr
	}
	var err error
	files, err = scanHARouterRegularFiles(ctx, dir)
	if err != nil {
		return 0, err
	}
	deleted, err = routerDeletionSnapshot(dir, files)
	if err != nil {
		if errors.Is(err, errRouterDeletionJournal) {
			return 0, newHARouterLockError(haRouterLockCorruptJournal, err.Error(), err)
		}
		return 0, err
	}
	err = checkHARouterHistory(dataDir, files, deleted)
	if err != nil {
		if recovered, ok, recErr := recoverPublishedDeletions(dataDir, dir, files, deleted, request == nil); recErr != nil {
			return 0, recErr
		} else if ok {
			deleted = recovered
			err = checkHARouterHistory(dataDir, files, deleted)
		}
	}
	if err != nil && request != nil {
		// A matching copy alone is not proof of deletion. Only an administrator
		// may authorize a specific old path after an offline task archive.
		inventory, body, parseErr := readHARouterManifest(published)
		if parseErr != nil || len(body) != 0 {
			return 0, err
		}
		for _, name := range slices.Sorted(maps.Keys(inventory.Files)) {
			if path.Dir(name) != "memory/tasks" || !strings.HasSuffix(name, ".md") || strings.EqualFold(name, routerTaskIndexPath) {
				continue
			}
			if _, present := files[name]; present || deleted[name] != "" {
				continue
			}
			dest := "memory/" + taskArchivePath(name)
			if _, existed := inventory.Files[dest]; existed {
				continue
			}
			prior := inventory.Files[name].SHA
			if f, ok := files[dest]; !ok || hashOf(f, true) != prior {
				continue
			}
			if request.ConfirmArchive != name {
				request.archive = name
				return 0, err
			}
			if err := checkRouterPrior(dir, dest, prior); err != nil {
				return 0, err
			}
			if err := recordRouterDeletion(dir, name, prior); err != nil {
				return 0, err
			}
			if deleted == nil {
				deleted = make(map[string]string)
			}
			deleted[name] = prior
			err = checkHARouterHistory(dataDir, files, deleted)
			if err == nil {
				break
			}
		}
	}
	if err != nil {
		return 0, err
	}
	// Refresh ha-router-published once all historical files and witnessed
	// deletions are accounted for, so subsequent restarts and standby syncs
	// see the reconciled inventory immediately.
	nextManifest, _, err := encodeHARouterManifest(files, deleted)
	if err != nil {
		return 0, err
	}
	if !bytes.Equal(nextManifest, published) {
		if err := saveHARouterState(dataDir, haRouterPublishedName, nextManifest); err != nil {
			return 0, err
		}
	}
	return len(files), nil
}

// When a directory or subtree is restored or replaced by a copy, local
// inode-bound tombstones in router-deletions.json are discarded even though
// every file in the manifest is present and intact. Re-seed already-published
// tombstones under the new root so content-complete restores never deadlock.
func recoverPublishedDeletions(dataDir, dir string, files map[string]routerFile, deleted map[string]string, requireContentMatch bool) (map[string]string, bool, error) {
	need := map[string]string{}
	for _, state := range []string{haRouterBaseName, haRouterPublishedName} {
		data, err := readHARouterState(dataDir, state)
		if err != nil {
			return nil, false, err
		}
		if data == nil {
			continue
		}
		m, body, err := readHARouterManifest(data)
		if err != nil || len(body) != 0 {
			return nil, false, err
		}
		for name, entry := range m.Files {
			f, ok := files[name]
			if !ok {
				if deleted[name] == "" {
					return nil, false, nil
				}
				continue
			}
			if requireContentMatch && state == haRouterPublishedName && hashOf(f, true) != entry.SHA {
				return nil, false, nil
			}
		}
		for name, hash := range m.Deleted {
			if _, ok := files[name]; !ok && deleted[name] == "" {
				need[name] = hash
			}
		}
	}
	if len(need) == 0 {
		return nil, false, nil
	}
	merged := maps.Clone(deleted)
	if merged == nil {
		merged = make(map[string]string, len(need))
	}
	maps.Copy(merged, need)
	if err := resetRouterDeletionSnapshot(dir, files, merged); err != nil {
		return nil, false, err
	}
	return merged, true, nil
}
