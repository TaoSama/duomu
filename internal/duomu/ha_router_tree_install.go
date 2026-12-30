package duomu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	haRouterBaseName      = "ha-router-base"
	haRouterPublishedName = "ha-router-published"
	haRouterIntentName    = "ha-router-install"
)

// Keep the manifest of the last shared tree, not the passive computer's
// working copy. The latter may contain independent, not-yet-shared edits.
func checkpointHARouterTree(dataDir string, data []byte) error {
	return saveHARouterManifest(dataDir, haRouterBaseName, data)
}

// A routine publication can detect subsequent disk loss and directory
// replacements, but is not a shared merge base: the peer may never have
// received that generation.
func recordHARouterPublication(dataDir string, data []byte) error {
	return writeHARouterPublished(dataDir, data, false)
}

func refreshHARouterPublishedDirs(dataDir string, published []byte) error {
	return writeHARouterPublished(dataDir, published, true)
}

func writeHARouterPublished(dataDir string, data []byte, skipIfSameDirs bool) error {
	m, body, err := readHARouterManifest(data)
	if err != nil || (skipIfSameDirs && len(body) != 0) {
		return err
	}
	dirs, err := snapshotHARouterDirs(filepath.Join(dataDir, "router"), m.Files, m.Deleted)
	if err != nil || (skipIfSameDirs && maps.Equal(m.Dirs, dirs)) {
		return err
	}
	m.Dirs = dirs
	encoded, _, err := encodeHARouterManifestBytes(m, 0)
	if err != nil {
		return err
	}
	return saveHARouterState(dataDir, haRouterPublishedName, encoded)
}

func snapshotHARouterDirs(dir string, files map[string]haRouterEntry, deleted map[string]string) (map[string]routerDirectoryID, error) {
	rootID, err := routerDirectoryIdentity(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	dirs := map[string]routerDirectoryID{".": rootID}
	addAncestors := func(rel string, optional bool) error {
		for p := rel; p != "."; p = path.Dir(p) {
			if _, ok := dirs[p]; ok {
				return nil
			}
			id, err := routerDirectoryIdentity(filepath.Join(dir, p))
			if errors.Is(err, fs.ErrNotExist) && optional {
				continue
			}
			if err != nil {
				return err
			}
			dirs[p] = id
		}
		return nil
	}
	if err := addAncestors("memory", true); err != nil {
		return nil, err
	}
	for name := range files {
		if err := addAncestors(path.Dir(name), false); err != nil {
			return nil, err
		}
	}
	for name := range deleted {
		if err := addAncestors(path.Dir(name), true); err != nil {
			return nil, err
		}
	}
	return dirs, nil
}

func saveHARouterManifest(dataDir, name string, data []byte) error {
	_, body, err := readHARouterManifest(data)
	if err != nil {
		return err
	}
	return saveHARouterState(dataDir, name, data[:len(data)-len(body)])
}

func checkHARouterHistory(dataDir string, files map[string]routerFile, deleted map[string]string) error {
	routerDir := filepath.Join(dataDir, "router")
	for _, state := range []string{haRouterBaseName, haRouterPublishedName} {
		data, err := readHARouterState(dataDir, state)
		if err != nil {
			return err
		}
		if data == nil {
			continue
		}
		m, body, err := readHARouterManifest(data)
		if err != nil {
			return err
		}
		if len(body) != 0 {
			return fmt.Errorf("unexpected data after %s manifest", state)
		}
		// Reject a replaced router/ or subdirectory whose contents differ from
		// the published generation (e.g. restoring an older backup): we cannot
		// tell whether replaced content is older or newer than the peer.
		for _, relDir := range slices.Sorted(maps.Keys(m.Dirs)) {
			full := routerDir
			if relDir != "." {
				full = filepath.Join(routerDir, relDir)
			}
			curID, err := routerDirectoryIdentity(full)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if curID == m.Dirs[relDir] {
				continue
			}
			for _, name := range slices.Sorted(maps.Keys(m.Files)) {
				if relDir != "." && !strings.HasPrefix(name, relDir+"/") {
					continue
				}
				if f, ok := files[name]; ok && hashOf(f, true) != m.Files[name].SHA {
					return fmt.Errorf("Router directory %q was replaced and %q differs from %s; refusing to overwrite newer peer content", relDir, name, state)
				}
			}
			for _, name := range slices.Sorted(maps.Keys(m.Deleted)) {
				if relDir != "." && !strings.HasPrefix(name, relDir+"/") {
					continue
				}
				if _, ok := files[name]; ok {
					return fmt.Errorf("Router directory %q was replaced and deleted file %q reappeared since %s; refusing to overwrite newer peer content", relDir, name, state)
				}
			}
		}
		// Reject in-place cp -a / tar restores that backdate mtime relative to
		// local ctime and publication ctime, while tolerating cross-host clock skew.
		if state == haRouterPublishedName {
			if pubStamp, err := routerPollStamp(filepath.Join(dataDir, state)); err == nil && pubStamp.ctime > 0 {
				pubCtime := pubStamp.ctime
				for _, name := range slices.Sorted(maps.Keys(m.Files)) {
					f, ok := files[name]
					if !ok || hashOf(f, true) == m.Files[name].SHA {
						continue
					}
					st, err := routerPollStamp(filepath.Join(routerDir, name))
					if err != nil {
						return err
					}
					pubMod := m.Files[name].Mod.UnixNano()
					if (st.mtime < pubMod || st.mtime != pubMod && st.mtime < pubCtime) &&
						(st.mtime < pubCtime && st.mtime < st.ctime || st.mtime > st.ctime || st.ctime-st.mtime > int64(time.Second)) {
						return fmt.Errorf("Router file %q has older timestamp than %s; refusing to overwrite newer peer content", name, state)
					}
				}
				for _, name := range slices.Sorted(maps.Keys(m.Deleted)) {
					if _, ok := files[name]; !ok {
						continue
					}
					if path.Dir(name) == "memory/tasks" {
						dest := "memory/" + taskArchivePath(name)
						if _, present := files[dest]; !present && deleted[dest] != "" {
							continue
						}
					}
					st, err := routerPollStamp(filepath.Join(routerDir, name))
					if err != nil {
						return err
					}
					if st.mtime < pubCtime && st.mtime < st.ctime || st.mtime > st.ctime {
						return fmt.Errorf("Router deleted file %q reappeared with older timestamp than %s; refusing to resurrect stale backup", name, state)
					}
				}
			}
		}
		for name := range m.Files {
			if _, ok := files[name]; !ok && deleted[name] == "" {
				return fmt.Errorf("Router file %q missing since %s without a deletion record", name, state)
			}
		}
		for name := range m.Deleted {
			if _, ok := files[name]; !ok && deleted[name] == "" {
				return fmt.Errorf("Router deletion record %q missing since %s", name, state)
			}
		}
	}
	return nil
}

func saveHARouterState(dir, name string, data []byte) error {
	if err := writeAtomicVerifiedFile(dir, name, data, 0600, nil); err != nil {
		return err
	}
	return flushRouterDir(dir)
}

func readHARouterState(dir, name string) ([]byte, error) {
	p := filepath.Join(dir, name)
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > haMaxSnapshotBytes {
		return nil, fmt.Errorf("invalid HA Router state file %q", name)
	}
	return os.ReadFile(p)
}

// An installation can span a restart. Record the immutable source first,
// then reconcile against the live files on every retry. No acknowledged
// edit is undone by replaying a stale list of unconditional writes.
func installHARouterTree(ctx context.Context, dataDir string, data, origin []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateHARouterTree(data); err != nil {
		return err
	}
	pending, err := readHARouterState(dataDir, haRouterIntentName)
	if err != nil {
		return err
	}
	if pending != nil && !bytes.Equal(pending, data) {
		return errors.New("another Router handover is unfinished")
	}
	// Reject a foreign intent before touching the shared failback base.
	// A matching retry reconciles the live directory exactly once.
	if origin != nil {
		if err := checkpointHARouterTree(dataDir, origin); err != nil {
			return fmt.Errorf("restore common Router manifest: %w", err)
		}
	}
	if pending == nil {
		if err := saveHARouterState(dataDir, haRouterIntentName, data); err != nil {
			return err
		}
	}
	return finishHARouterInstall(ctx, dataDir, data)
}

func finishHARouterInstall(ctx context.Context, dataDir string, data []byte) (err error) {
	src, removed, err := decodeHARouterTree(data)
	if err != nil {
		return err
	}
	baseData, err := readHARouterState(dataDir, haRouterBaseName)
	if err != nil {
		return err
	}
	var base map[string]string
	if baseData != nil {
		base, _, err = haRouterTreeIndex(baseData)
		if err != nil {
			return err
		}
	}
	dir, err := ensureNoSymlinkSubdir(dataDir, "router")
	if err != nil {
		return err
	}
	local, err := scanHARouterTree(ctx, dir)
	if err != nil {
		return err
	}
	localRemoved, err := routerDeletionSnapshot(dir, local)
	if err != nil {
		return err
	}

	next, deleted, err := mergeHARouterTree(base, local, src, localRemoved, removed)
	if err != nil {
		return err
	}
	// Retain the merged manifest to detect loss of passive-only edits too.
	merged, _, err := encodeHARouterManifest(next, deleted)
	if err != nil {
		return err
	}
	// Prevent a self-issued replace from being recorded as a new user deletion.
	stopRouterDeletionWatch(dir)
	defer func() {
		if err != nil {
			startRouterDeletionWatch(dir)
		}
	}()
	if err := applyHARouterInstall(ctx, dir, local, next); err != nil {
		return err
	}
	if err := verifyHARouterFiles(ctx, dir, next); err != nil {
		return err
	}
	if err := resetRouterDeletionSnapshot(dir, next, deleted); err != nil {
		return err
	}
	if err := recordHARouterPublication(dataDir, merged); err != nil {
		return err
	}
	if err := checkpointHARouterTree(dataDir, data); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dataDir, haRouterIntentName)); err != nil {
		return err
	}
	return flushRouterDir(dataDir)
}

// Only a tombstone can remove a file, and only if the surviving copy is
// still exactly the version handed over. The deleting writer may have
// edited that version before removing it, so its last hash can differ.
// A stale deletion must never mask a same-content recreation after handoff.
func mergeHARouterTree(base map[string]string, local, src map[string]routerFile, localRemoved, removed map[string]string) (map[string]routerFile, map[string]string, error) {
	next := maps.Clone(src)
	archives := map[string]routerFile{}
	deleted := map[string]string{}
	maps.Copy(deleted, localRemoved)
	maps.Copy(deleted, removed)
	for name, prior := range localRemoved {
		if f, ok := src[name]; ok && base[name] != "" {
			if uploadDigest(f.Data) == base[name] {
				delete(next, name)
				deleted[name] = base[name]
			} else {
				conflict, marker := routerDeleteConflict(name, prior)
				archives[conflict] = marker
			}
		}
	}
	for name, l := range local {
		lh := uploadDigest(l.Data)
		r, exists := src[name]
		if !exists {
			if removed[name] == "" || base[name] != lh {
				next[name] = l
				if removed[name] != "" && base[name] != "" {
					conflict, marker := routerDeleteConflict(name, removed[name])
					archives[conflict] = marker
				}
			}
			continue
		}
		rh := uploadDigest(r.Data)
		switch {
		case lh == rh, base[name] == lh:
		case base[name] == rh:
			next[name] = l
		default:
			if strings.HasPrefix(name, ".conflicts/") {
				return nil, nil, fmt.Errorf("conflict archive modified on both computers: %q", name)
			}
			archives[routerConflictPath(name, lh)] = l
		}
	}
	for conflict, archive := range archives {
		if f, ok := next[conflict]; ok && !bytes.Equal(f.Data, archive.Data) {
			return nil, nil, fmt.Errorf("conflict path already used: %q", conflict)
		}
		if f, ok := local[conflict]; ok && !bytes.Equal(f.Data, archive.Data) {
			return nil, nil, fmt.Errorf("local conflict path already used: %q", conflict)
		}
		next[conflict] = archive
	}
	for name := range next {
		delete(deleted, name)
	}
	return next, deleted, nil
}

// The runtime is fenced across the install. Keep the working directory inode
// intact for local panes, and publish conflict copies before replacing originals.
func applyHARouterInstall(ctx context.Context, dir string, local, next map[string]routerFile) (err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	dirs := map[string]bool{".": true}
	// A crash between overwriting a live file and persisting its conflict
	// directory would otherwise leave neither the file nor its archive.
	for _, conflicts := range []bool{true, false} {
		for name, f := range next {
			if strings.HasPrefix(name, ".conflicts/") != conflicts {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			before, exists := local[name]
			if exists && bytes.Equal(before.Data, f.Data) {
				continue
			}
			parent := path.Dir(name)
			if err := root.MkdirAll(parent, 0700); err != nil {
				return err
			}
			for !dirs[parent] {
				dirs[parent] = true
				parent = path.Dir(parent)
			}
			if err := publishHARouterFile(root, name, f, before, exists); err != nil {
				return err
			}
		}
		if conflicts && len(dirs) > 1 {
			if err := flushHARouterDirs(root, dirs); err != nil {
				return err
			}
			clear(dirs)
			dirs["."] = true
		}
	}
	for name, old := range local {
		if _, ok := next[name]; ok {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := checkHARouterPrior(root, name, old); err != nil {
			return err
		}
		if err := root.Remove(name); err != nil {
			return err
		}
		dirs[path.Dir(name)] = true
	}
	return flushHARouterDirs(root, dirs)
}

func flushHARouterDirs(root *os.Root, dirs map[string]bool) error {
	for _, p := range slices.Backward(slices.Sorted(maps.Keys(dirs))) {
		f, err := root.Open(p)
		if err != nil {
			return err
		}
		if err := errors.Join(f.Sync(), f.Close()); err != nil {
			return err
		}
	}
	return nil
}

func checkHARouterPrior(root *os.Root, name string, want routerFile) error {
	fi, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("Router target no longer regular: %q", name)
	}
	b, err := root.ReadFile(name)
	if err != nil {
		return err
	}
	if !bytes.Equal(b, want.Data) {
		return fmt.Errorf("Router target changed while installing: %q", name)
	}
	return nil
}

func publishHARouterFile(root *os.Root, name string, f, before routerFile, exists bool) (err error) {
	tmp := ".duomu-archive-" + randomToken()
	err = writeKBArchiveFile(root, tmp, bytes.NewReader(f.Data), int64(len(f.Data)))
	if errors.Is(err, fs.ErrExist) {
		return err
	}
	defer func() {
		if e := root.Remove(tmp); !errors.Is(e, fs.ErrNotExist) {
			err = errors.Join(err, e)
		}
	}()
	if err != nil {
		return err
	}
	if err := root.Chtimes(tmp, f.Mod, f.Mod); err != nil {
		return err
	}
	if !exists {
		return root.Link(tmp, name)
	}
	if err := checkHARouterPrior(root, name, before); err != nil {
		return err
	}
	return root.Rename(tmp, name)
}
