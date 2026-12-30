package duomu

import (
	"context"
	"errors"
	"maps"
	"net/http"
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
		result := map[string]string{"error": err.Error()}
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
	active := m.acceptsBusinessWritesLocked() && (m.routerStatus.ReadOnly || m.routerStatus.Error != "")
	epoch := m.cfg.Lease.Epoch
	requireBase := m.opts.Standby
	m.mu.RUnlock()
	if !active {
		return errors.New("Router verification requires an active primary with a read-only or errored Router")
	}
	var status HARouterStatus
	err := m.verifyActiveRouter(ctx, &status, requireBase, request)
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.acceptsBusinessWritesLocked() || m.cfg.Lease.Epoch != epoch {
		return errors.New("primary lease changed during Router verification")
	}
	if err != nil {
		m.routerStatus.Error = err.Error()
		return err
	}
	m.routerStatus = status
	return nil
}

func verifyRouterInventory(ctx context.Context, dataDir string, published []byte, request *routerRecheck) error {
	dir := filepath.Join(dataDir, "router")
	files, err := scanHARouterTree(ctx, dir)
	if err != nil {
		return err
	}
	deleted, err := routerDeletionSnapshot(dir, files)
	if err != nil {
		return err
	}
	err = checkHARouterHistory(dataDir, files, deleted)
	if err == nil {
		if request != nil {
			return refreshHARouterPublishedDirs(dataDir, published)
		}
		return nil
	}
	if request == nil {
		return err
	}
	// If a directory was replaced with identical content, previously published
	// tombstones lost their parent inode in router-deletions.json. Re-seed them
	// ONLY when full history + replaced-dir content checks pass cleanly.
	if recovered, changed, recErr := collectPublishedDeletions(dataDir, files, deleted); recErr == nil && changed {
		if checkHARouterHistory(dataDir, files, recovered) == nil {
			if err := resetRouterDeletionSnapshot(dir, files, recovered); err != nil {
				return err
			}
			return refreshHARouterPublishedDirs(dataDir, published)
		}
	}
	// A matching copy alone is not proof of deletion. Only an administrator
	// may authorize a specific old path after an offline task archive.
	inventory, body, parseErr := readHARouterManifest(published)
	if parseErr != nil || len(body) != 0 {
		return err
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
			return err
		}
		if err := checkRouterPrior(dir, dest, prior); err != nil {
			return err
		}
		if err := recordRouterDeletion(dir, name, prior); err != nil {
			return err
		}
		if deleted == nil {
			deleted = make(map[string]string)
		}
		deleted[name] = prior
		err = checkHARouterHistory(dataDir, files, deleted)
		if err == nil {
			return refreshHARouterPublishedDirs(dataDir, published)
		}
	}
	return err
}

func collectPublishedDeletions(dataDir string, files map[string]routerFile, deleted map[string]string) (map[string]string, bool, error) {
	recovered := maps.Clone(deleted)
	if recovered == nil {
		recovered = make(map[string]string)
	}
	changed := false
	for _, state := range []string{haRouterBaseName, haRouterPublishedName} {
		data, err := readHARouterState(dataDir, state)
		if err != nil || data == nil {
			if err != nil {
				return nil, false, err
			}
			continue
		}
		m, body, err := readHARouterManifest(data)
		if err != nil || len(body) != 0 {
			return nil, false, err
		}
		for name, prior := range m.Deleted {
			if _, present := files[name]; !present && recovered[name] == "" {
				recovered[name] = prior
				changed = true
			}
		}
	}
	return recovered, changed, nil
}
