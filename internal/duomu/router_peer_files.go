package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Large notes are listed by content, not mtime. Fetch them only when a
// transfer is needed, rechecking the digest at both ends.
func readRouterEntry(full, rel string, fi os.FileInfo) (routerFile, error) {
	f := routerFile{Mod: fi.ModTime()}
	if fi.Size() <= maxRouterFile {
		b, err := os.ReadFile(full)
		f.Data = b
		return f, err
	}
	// Preserve the existing all-or-nothing checks on generated agent rules.
	if isRemoteGeminiRulePath(rel) || rel == "CLAUDE.md" || rel == "ROUTER.md" {
		f.Big = true
		return f, nil
	}
	src, err := os.Open(full)
	if err != nil {
		return f, err
	}
	h := sha256.New()
	n, readErr := io.Copy(h, src)
	if err = errors.Join(readErr, src.Close()); err != nil {
		return f, err
	}
	if n != fi.Size() {
		return f, fmt.Errorf("router file changed during scan: %s", rel)
	}
	f.SHA = hex.EncodeToString(h.Sum(nil))
	f.Size = n
	return f, nil
}

func routerCheckedPath(dir, p string) (string, error) {
	full, err := routerPath(dir, p)
	if err != nil {
		return "", err
	}
	cur := dir
	for _, part := range append([]string{""}, strings.Split(p, "/")...) {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return "", err
		}
		if cur == full && fi.Mode().IsRegular() {
			break
		}
		if !fi.IsDir() || cur == full {
			return "", fmt.Errorf("unsafe router path: %s", p)
		}
	}
	return full, nil
}

func readRouterPayload(dir, p, digest string) (routerFile, error) {
	var f routerFile
	full, err := routerCheckedPath(dir, p)
	if err != nil {
		return f, err
	}
	fi, err := os.Lstat(full)
	if err != nil {
		return f, err
	}
	if fi.Size() > maxRouterSyncBody*3/4-4096 {
		return f, fmt.Errorf("router file %q exceeds single-request budget", p)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return f, err
	}
	data, err := root.ReadFile(p)
	if err = errors.Join(err, root.Close()); err != nil {
		return f, err
	}
	f = routerFile{Data: data, Mod: fi.ModTime()}
	if hashOf(f, true) != digest {
		return routerFile{}, fmt.Errorf("router file changed while fetching: %s", p)
	}
	return f, nil
}

func fetchRouterFile(ctx context.Context, client *http.Client, p string, f routerFile) (routerFile, error) {
	if f.SHA == "" {
		return f, nil
	}
	var result routerFile
	u := routerPeerURL + "&file=" + url.QueryEscape(p) + "&sha=" + url.QueryEscape(f.SHA)
	if err := nodeJSON(ctx, client, http.MethodGet, u, nil, &result); err != nil {
		return result, err
	}
	if result.SHA != "" || result.Big || hashOf(result, true) != f.SHA {
		return routerFile{}, fmt.Errorf("router file changed on node: %s", p)
	}
	return result, nil
}

func routerDeleteConflict(rel, deletedHash string) (string, routerFile) {
	return ".conflicts/deleted/" + deletedHash + "/" + rel, routerFile{Data: []byte("Deleted version: " + deletedHash + "\nPath: " + rel + "\n")}
}

// Never discard the only copy of a concurrent edit. Save the displaced
// version before either side is allowed to replace the original. Content
// addressing makes this idempotent and keeps the original relative path.
func saveRouterConflict(dir, p, rel string, f routerFile) error {
	digest := hashOf(f, true)
	full, err := routerCheckedPath(dir, p)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		return err
	}
	if f.SHA != "" {
		if f, err = readRouterPayload(dir, rel, f.SHA); err != nil {
			return err
		}
	}
	err = writeAtomicFile(full, f.Data, 0600, os.Link)
	if errors.Is(err, os.ErrExist) {
		_, err = readRouterPayload(dir, p, digest)
	}
	if err != nil {
		return err
	}
	return flushRouterChangeDirs(dir, map[string]string{p: digest})
}

func (sp *Super) archiveRouterRemoval(rel, digest string) error {
	if !validRouterDigest(digest) {
		return errors.New("invalid interrupted removal digest")
	}
	if err := sp.checkRouterWritable(); err != nil {
		return err
	}
	name, marker := routerDeleteConflict(rel, digest)
	return saveRouterConflict(sp.routerDir(), name, rel, marker)
}

func (sp *Super) preserveRouterConflicts(ctx context.Context, client *http.Client, local, remote map[string]routerFile, base, localDeleted, remoteDeleted, planned map[string]string, push, pull routerChanges) error {
	// Install each archive on the hub first, then send it in the same
	// exchange as the resolution. A content collision must stop the sync.
	preserve := func(name, original string, old routerFile) error {
		digest := hashOf(old, true)
		existing, exists := remote[name]
		if exists && hashOf(existing, true) != digest {
			return fmt.Errorf("router conflict path already occupied: %s", name)
		}
		if err := sp.checkRouterWritable(); err != nil {
			return err
		}
		if err := saveRouterConflict(sp.routerDir(), name, original, old); err != nil {
			return err
		}
		local[name] = old
		if !exists {
			// Large payloads are read back from the durable archive on demand.
			if len(old.Data) > maxRouterFile {
				old.SHA = digest
				old.Size = int64(len(old.Data))
				old.Data = nil
			}
			push.Put[name] = old
		}
		planned[name] = digest
		return nil
	}
	for _, side := range []struct {
		deleted map[string]string
		live    map[string]routerFile
	}{{localDeleted, remote}, {remoteDeleted, local}} {
		for p, previous := range side.deleted {
			value, exists := side.live[p]
			if !exists || value.Big || base[p] == "" || hashOf(value, true) == base[p] {
				continue
			}
			if strings.HasPrefix(p, ".conflicts/") {
				return fmt.Errorf("conflicting deletion of archived router version %q", p)
			}
			name, marker := routerDeleteConflict(p, previous)
			if err := preserve(name, p, marker); err != nil {
				return err
			}
		}
	}
	for p, l := range local {
		r, ok := remote[p]
		if !ok || l.Big || r.Big || p == routerReadFile {
			continue
		}
		lh, rh := hashOf(l, true), hashOf(r, true)
		if lh == rh {
			continue
		}
		var old routerFile
		if _, ok := push.Put[p]; ok && rh != base[p] {
			if p == "ROUTER.md" {
				// Replacing an old generated manual on discovery is not an edit conflict.
				continue
			}
			var err error
			old, err = fetchRouterFile(ctx, client, p, r)
			if err != nil {
				return err
			}
		} else if _, ok := pull.Put[p]; ok && lh != base[p] {
			old = l
		} else {
			continue
		}
		if strings.HasPrefix(p, ".conflicts/") {
			return fmt.Errorf("conflicting edits to archived router version %q", p)
		}
		if err := preserve(routerConflictPath(p, hashOf(old, true)), p, old); err != nil {
			return err
		}
	}
	return nil
}

// Resolve large payloads outside the write lock, one bounded batch at a time.
// A stale local snapshot skips only the changed path, never the whole batch.
func (sp *Super) applyRouterPull(ctx context.Context, client *http.Client, pull routerChanges, local map[string]routerFile, base, planned map[string]string, snapGen uint64) error {
	rs := &sp.rsync
	batches := routerBatches(pull)
	for i, batch := range batches {
		batches[i] = routerChanges{}
		for p, f := range batch.Put {
			value, err := fetchRouterFile(ctx, client, p, f)
			if err != nil {
				return err
			}
			batch.Put[p] = value
		}
		if err := sp.checkRouterWritable(); err != nil {
			return err
		}
		rs.write.Lock()
		now, blocked, err := readRouterFilePaths(sp.routerDir(), batch)
		if err != nil {
			rs.write.Unlock()
			return err
		}
		effective, skipped := filterStalePull(batch, local, now, blocked, base, planned)
		_, pullsIndex := effective.Put[routerTaskIndexPath]
		serializeIndex := pullsIndex || taskIndexNameConflict(effective.Put)
		if serializeIndex {
			sp.mu.Lock()
		}
		expect := map[string]string{}
		for p := range effective.targets() {
			f, ok := local[p]
			expect[p] = hashOf(f, ok)
		}
		err = applyCheckedRouterChanges(sp.routerDir(), effective, expect, nil)
		if serializeIndex {
			sp.mu.Unlock()
		}
		rs.write.Unlock()
		if err != nil {
			return err
		}
		if skipped {
			sp.syncRouterNow()
		}
		if effective.empty() {
			continue
		}
		// Keep descriptors, not all fetched blobs, in the rolling snapshot.
		for p := range effective.Put {
			local[p] = pull.Put[p]
		}
		for _, p := range effective.Del {
			delete(local, p)
		}
		if _, err := routerDeletionSnapshot(sp.routerDir(), local); err != nil {
			return err
		}
		if routerChangesTouchTasks(effective) {
			sp.bumpTasksVersion()
		}
	}
	rs.write.Lock()
	changed := rs.writeGen != snapGen
	rs.write.Unlock()
	if changed {
		sp.syncRouterNow()
	}
	return nil
}
