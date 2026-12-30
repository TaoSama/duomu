package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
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
	if fi.Size() > xferUploadMax { // never sent, so not worth reading
		f.Big, f.Size = true, fi.Size()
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

// fetchRouterFile gets the content of a listed file from the node. release
// must be called once the file has been published or given up.
func (sp *Super) fetchRouterFile(ctx context.Context, peer routerPeer, p string, f routerFile) (_ routerFile, release func(), err error) {
	if f.SHA == "" {
		return f, func() {}, nil
	}
	if peer.chunked && routerFileChunked(f) {
		return sp.pullRouterFile(ctx, peer, p, f)
	}
	var result routerFile
	u := routerPeerURL + "&file=" + url.QueryEscape(p) + "&sha=" + url.QueryEscape(f.SHA)
	if err := nodeJSON(ctx, peer.client, http.MethodGet, u, nil, &result); err != nil {
		return result, nil, err
	}
	if result.SHA != "" || result.Big || hashOf(result, true) != f.SHA {
		return routerFile{}, nil, fmt.Errorf("router file changed on node: %s", p)
	}
	return result, func() {}, nil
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
	if f.SHA != "" && f.staged == "" {
		err = copyRouterFile(dir, rel, full, digest)
	} else {
		err = placeRouterFile(full, f, os.Link)
	}
	if errors.Is(err, os.ErrExist) {
		err = checkRouterPrior(dir, p, digest)
	}
	if err != nil {
		return err
	}
	return flushRouterChangeDirs(dir, map[string]string{p: digest})
}

// copyRouterFile keeps another copy of a file of this folder, unless it is
// no longer the version that was asked for.
func copyRouterFile(dir, rel, full, digest string) (err error) {
	from, err := routerCheckedPath(dir, rel)
	if err != nil {
		return err
	}
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, src.Close()) }()
	h := sha256.New()
	return writeAtomicReader(full, io.TeeReader(src, h), 0600, func(tmp, dest string) error {
		if hex.EncodeToString(h.Sum(nil)) != digest {
			return fmt.Errorf("%w: %s", errRouterFileChanged, rel)
		}
		return os.Link(tmp, dest)
	})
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

func heldRouterFile(f routerFile) func() (routerFile, func(), error) {
	return func() (routerFile, func(), error) { return f, func() {}, nil }
}

// keepRouterVersion installs an archive on the hub first, then sends it in
// the same exchange as the resolution. A content collision must stop the sync.
// fetch gets the content unless an interrupted sync archived it already.
func (sp *Super) keepRouterVersion(name, original string, old routerFile, fetch func() (routerFile, func(), error), local, remote map[string]routerFile, planned map[string]string, push routerChanges) error {
	digest := hashOf(old, true)
	existing, exists := remote[name]
	if exists && hashOf(existing, true) != digest {
		return fmt.Errorf("router conflict path already occupied: %s", name)
	}
	if err := sp.checkRouterWritable(); err != nil {
		return err
	}
	if mine, ok := local[name]; !ok || hashOf(mine, true) != digest {
		content, release, err := fetch()
		if err != nil {
			return err
		}
		err = saveRouterConflict(sp.routerDir(), name, original, content)
		release()
		if err != nil {
			return err
		}
	}
	local[name] = old // large content is read back from the archive on demand
	if !exists {
		push.Put[name] = old
	}
	planned[name] = digest
	return nil
}

// Both preserve functions return a line for the human about each file.
func (sp *Super) preserveRouterDeletions(machine string, local, remote map[string]routerFile, base, localDeleted, remoteDeleted, planned map[string]string, push routerChanges) (notes []string, err error) {
	node := sp.machineLabel(machine)
	for _, side := range []struct {
		deleted    map[string]string
		live       map[string]routerFile
		by, editor string
	}{{localDeleted, remote, hubLabel, node}, {remoteDeleted, local, node, hubLabel}} {
		for p, previous := range side.deleted {
			value, exists := side.live[p]
			if !exists || value.Big || base[p] == "" || hashOf(value, true) == base[p] {
				continue
			}
			if strings.HasPrefix(p, ".conflicts/") {
				return nil, fmt.Errorf("conflicting deletion of archived router version %q", p)
			}
			name, marker := routerDeleteConflict(p, previous)
			if err := sp.keepRouterVersion(name, p, marker, heldRouterFile(marker), local, remote, planned, push); err != nil {
				return nil, err
			}
			notes = append(notes, fmt.Sprintf("- router/%s：在 %s 上被删，但 %s 上改过，已留下改过的版本", p, side.by, side.editor))
		}
	}
	return notes, nil
}

func (sp *Super) preserveRouterEdits(ctx context.Context, peer routerPeer, local, remote map[string]routerFile, base, planned map[string]string, push, pull routerChanges) (notes []string, err error) {
	node := sp.machineLabel(peer.machine)
	paths := slices.AppendSeq(slices.Collect(maps.Keys(push.Put)), maps.Keys(pull.Put))
	for _, p := range paths {
		l, lok := local[p]
		r, rok := remote[p]
		lh, rh := hashOf(l, lok), hashOf(r, rok)
		if !lok || !rok || lh == rh {
			continue
		}
		var old routerFile
		var fetch func() (routerFile, func(), error)
		kept, displaced := hubLabel, node
		if _, ok := push.Put[p]; ok && rh != base[p] {
			if p == "ROUTER.md" {
				// Replacing an old generated manual on discovery is not an edit conflict.
				continue
			}
			old, fetch = r, func() (routerFile, func(), error) {
				return sp.fetchRouterFile(ctx, peer, p, r)
			}
		} else if _, ok := pull.Put[p]; ok && lh != base[p] {
			old, fetch, kept, displaced = l, heldRouterFile(l), node, hubLabel
		} else {
			continue
		}
		name := routerConflictPath(p, hashOf(old, true))
		if strings.HasPrefix(p, ".conflicts/") {
			err = fmt.Errorf("conflicting edits to archived router version %q", p)
		} else {
			err = sp.keepRouterVersion(name, p, old, fetch, local, remote, planned, push)
		}
		if err != nil {
			return nil, err
		}
		if p != routerTaskIndexPath || !generatedTaskIndex(old.Data) { // an old generated list needs no merge
			notes = append(notes, fmt.Sprintf("- router/%s：原位置是 %s 的版本，%s 的版本在 router/%s", p, kept, displaced, name))
		}
	}
	return notes, nil
}

// Resolve large payloads outside the write lock, one bounded batch at a time.
// A stale local snapshot skips only the changed path, never the whole batch.
func (sp *Super) applyRouterPull(ctx context.Context, peer routerPeer, pull routerChanges, local map[string]routerFile, base, planned map[string]string, snapGen uint64) (map[string]string, error) {
	rs := &sp.rsync
	batches := routerBatches(pull)
	for i, batch := range batches {
		batches[i] = routerChanges{}
		next, err := sp.applyRouterPullBatch(ctx, peer, batch, local, base, planned)
		if err != nil {
			return base, err
		}
		base = next
	}
	rs.write.Lock()
	changed := rs.writeGen != snapGen
	rs.write.Unlock()
	if changed {
		sp.syncRouterNow()
	}
	return base, nil
}

// applyRouterPullBatch returns the baseline including what it published.
func (sp *Super) applyRouterPullBatch(ctx context.Context, peer routerPeer, batch routerChanges, local map[string]routerFile, base, planned map[string]string) (map[string]string, error) {
	rs := &sp.rsync
	listed := maps.Clone(batch.Put)
	for p, f := range listed {
		value, release, err := sp.fetchRouterFile(ctx, peer, p, f)
		if err != nil {
			return nil, err
		}
		defer release()
		batch.Put[p] = value
	}
	if err := sp.checkRouterWritable(); err != nil {
		return nil, err
	}
	rs.write.Lock()
	now, blocked, err := readRouterFilePaths(sp.routerDir(), batch)
	if err != nil {
		rs.write.Unlock()
		return nil, err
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
		return nil, err
	}
	if skipped {
		sp.syncRouterNow()
	}
	if effective.empty() {
		return base, nil
	}
	// Keep descriptors, not all fetched blobs, in the rolling snapshot.
	for p := range effective.Put {
		local[p] = listed[p]
	}
	for _, p := range effective.Del {
		delete(local, p)
	}
	if _, err := routerDeletionSnapshot(sp.routerDir(), local); err != nil {
		return nil, err
	}
	if routerChangesTouchTasks(effective) {
		sp.bumpTasksVersion()
	}
	next := maps.Clone(base)
	advanceRouterBase(next, effective.targets())
	sp.saveSyncBase(peer.machine, next)
	rs.mu.Lock()
	rs.base = next
	rs.mu.Unlock()
	return next, nil
}
