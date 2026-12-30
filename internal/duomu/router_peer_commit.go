package duomu

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Validate the complete write set before the first mutation. A changed
// conditional help artifact is skipped by applyRouterChanges, as before.
func (req routerCommit) validate(dir string) error {
	c := req.Commit
	targets := c.targets()
	if req.ID == "" || len(targets) == 0 || len(targets) != len(req.Expect) || len(targets) != len(c.Put)+len(c.Del)+len(c.Replace)+len(c.DelIfHash) {
		return errors.New("invalid router commit")
	}
	if len(c.Del) != len(req.Deleted) {
		return errors.New("router deletion missing witness")
	}
	for _, p := range c.Del {
		if !validRouterDigest(req.Deleted[p]) {
			return fmt.Errorf("invalid router deletion witness: %q", p)
		}
	}
	for p := range targets {
		expected, ok := req.Expect[p]
		if !ok || p == routerReadFile {
			return fmt.Errorf("invalid router expectation: %q", p)
		}
		if f, ok := c.Put[p]; ok && (f.SHA != "" && f.staged == "" || f.Big) {
			return fmt.Errorf("incomplete router file: %q", p)
		}
		if _, ok := c.Put[p]; !ok && expected == "" {
			return fmt.Errorf("no prior hash for %q", p)
		}
		if _, err := routerCheckedPath(dir, p); err != nil {
			return err
		}
		if prior, ok := c.DelIfHash[p]; ok {
			if _, ok := legacyInlinedHelpTopic(p); !ok {
				return fmt.Errorf("invalid legacy router cleanup: %q", p)
			}
			if prior != expected {
				return fmt.Errorf("invalid deletion hash: %q", p)
			}
			continue
		}
		if f, ok := c.Replace[p]; ok {
			if f.Replace != expected || f.Big || f.SHA != "" && f.staged == "" {
				return fmt.Errorf("invalid replacement: %q", p)
			}
			continue
		}
		if err := checkRouterPrior(dir, p, expected); err != nil {
			return err
		}
	}
	return nil
}

func checkRouterPrior(dir, p, expected string) error {
	full, err := routerCheckedPath(dir, p)
	if err != nil {
		return err
	}
	err = checkRouterVersion(full, p, expected)
	if expected == "" && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func checkRouterVersion(full, p, expected string) error {
	fi, err := os.Lstat(full)
	if err != nil {
		return err
	}
	if expected != "" {
		before, err := routerPollStamp(full)
		if err != nil {
			return err
		}
		f, err := readRouterEntry(full, p, fi)
		if err != nil {
			return err
		}
		// Reading a large file takes long enough for an edit behind it.
		after, err := routerPollStamp(full)
		if err != nil {
			return err
		}
		if !f.Big && hashOf(f, true) == expected && before == after {
			return nil
		}
	}
	return fmt.Errorf("router file changed after snapshot: %s", p)
}

// A content digest alone cannot distinguish a still-pending removal from
// a same-content recreation after an interrupted batch. Keep the identity
// local to the node. Only the equality result goes over the wire.
func routerRemovalStamp(dir, rel string) (string, error) {
	full, err := routerCheckedPath(dir, rel)
	if err != nil {
		return "", err
	}
	var st unix.Stat_t
	if err := unix.Lstat(full, &st); err != nil {
		return "", err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return "", fmt.Errorf("invalid router removal target: %q", rel)
	}
	return fmt.Sprintf("%d/%d/%d/%d/%d", st.Dev, st.Ino, st.Size, st.Mtim.Nano(), st.Ctim.Nano()), nil
}

func applyRouterCommit(dir string, req routerCommit) (routerReceipt, error) {
	prior, err := readRouterReceipt(dir)
	if err != nil {
		return prior, err
	}
	if req.ID != "" && req.ID == prior.ID {
		return prior, nil
	}
	if req.Parent != prior.ID {
		return prior, errors.New("stale router commit")
	}
	if err = req.validate(dir); err != nil {
		return prior, err
	}
	// Persist the delete set before the first mutation.
	prepared := routerReceipt{ID: prior.ID, Applying: req.ID, Deleting: map[string]string{}}
	for _, p := range req.Commit.Del {
		stamp, err := routerRemovalStamp(dir, p)
		if err != nil {
			return prior, err
		}
		if old, ok := prior.Deleting[p]; ok && old != stamp {
			return prior, fmt.Errorf("interrupted router deletion target changed: %s", p)
		}
		prepared.Deleting[p] = stamp
	}
	if err = storeRouterReceipt(dir, prepared); err != nil {
		return prior, err
	}
	if err = applyCheckedRouterChanges(dir, req.Commit, req.Expect, prepared.Deleting); err != nil {
		return prior, err
	}
	now, err := readRouterFiles(dir)
	if err != nil {
		return prior, err
	}
	if _, err = routerDeletionSnapshot(dir, now); err != nil {
		return prior, err
	}
	next := routerReceipt{ID: req.ID}
	if err = storeRouterReceipt(dir, next); err != nil {
		return prior, err
	}
	return next, nil
}

// routerReplaceStep lets tests save a file, or crash, just before a sync
// swaps its new version in and just after.
var routerReplaceStep = func(full string) {}

// replaceRouterFile puts tmp at full over the version old. The two swap
// places, so a save that lands in between is never overwritten: it comes out
// under .conflicts/, where even a crash leaves it to the next sync. Only the
// version that was expected is dropped.
func replaceRouterFile(dir, rel, old, tmp, full string) error {
	holdRel := ".conflicts/interrupted/" + randomToken()
	hold, keptRel := filepath.Join(dir, holdRel), holdRel+"/"+rel
	kept, err := routerCheckedPath(dir, keptRel)
	if err != nil {
		return err
	}
	routerReplaceStep(full)
	if err = os.MkdirAll(filepath.Dir(kept), 0700); err == nil {
		err = os.Rename(tmp, kept)
	}
	if err == nil {
		if err = exchangeFiles(kept, full); err != nil {
			err = errors.Join(err, os.Rename(kept, tmp))
		}
	}
	if err != nil {
		if errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) {
			// Another volume, or no way to swap: check once more and rename.
			if err = checkRouterVersion(full, rel, old); err == nil {
				err = os.Rename(tmp, full)
			}
		}
		return errors.Join(err, os.RemoveAll(hold))
	}
	routerReplaceStep(full)
	if checkRouterVersion(kept, rel, old) == nil {
		return os.RemoveAll(hold)
	}
	// Durable where it is, before anything can go wrong with the copy.
	if err = errors.Join(flushRouterDir(kept), flushRouterChangeDirs(dir, map[string]string{keptRel: ""})); err != nil {
		return err
	}
	fi, err := os.Lstat(kept)
	if err != nil {
		return err
	}
	saved, err := readRouterEntry(kept, rel, fi)
	if err != nil {
		return err
	}
	name := routerConflictPath(rel, hashOf(saved, true))
	saved.staged = kept
	if err = saveRouterConflict(dir, name, rel, saved); err == nil {
		log.Printf("router sync: %s was saved while it was replaced; that version is in %s", rel, name)
	}
	return err
}

// Stage writes with a file sync. Recheck the snapshot immediately before
// publication; on first creation use an exclusive hard link to avoid
// overwriting a peer edit made during staging.
func publishRouterFile(dir, rel string, f routerFile, expect map[string]string) error {
	full, err := routerCheckedPath(dir, rel)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		return err
	}
	if rel == routerTaskIndexPath && generatedTaskIndex(f.Data) {
		if err := writeGeneratedTaskIndex(full, f.Data, f.Replace); err != nil {
			return err
		}
	} else {
		err = placeRouterFile(full, f, func(tmp, dest string) error {
			if !f.Mod.IsZero() {
				if err := os.Chtimes(tmp, f.Mod, f.Mod); err != nil {
					return err
				}
			}
			if old, ok := expect[rel]; ok {
				if err := checkRouterPrior(dir, rel, old); err != nil {
					return err
				}
				if old == "" {
					return os.Link(tmp, dest)
				}
				return replaceRouterFile(dir, rel, old, tmp, dest)
			}
			return os.Rename(tmp, dest)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// The files themselves are synced while staging. Flush the directory
// entries, including newly created ancestors, once per batch before ack.
func flushRouterChangeDirs(dir string, paths map[string]string) (err error) {
	if len(paths) == 0 {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	dirs := map[string]bool{".": true}
	for p := range paths {
		for parent := path.Dir(p); !dirs[parent]; parent = path.Dir(parent) {
			dirs[parent] = true
		}
	}
	return flushHARouterDirs(root, dirs)
}

// Persist the successful unlink before publishing the deletion witness.
func removeRouterFile(dir, rel string, expect map[string]string, stamp string) error {
	old := expect[rel]
	if old == "" {
		return errors.New("router deletion without a prior version")
	}
	if err := checkRouterPrior(dir, rel, old); err != nil {
		return err
	}
	full, err := routerCheckedPath(dir, rel)
	if err != nil {
		return err
	}
	if stamp != "" {
		current, err := routerRemovalStamp(dir, rel)
		if err != nil {
			return err
		}
		if current != stamp {
			return fmt.Errorf("router deletion target changed: %s", rel)
		}
	}
	if err = os.Remove(full); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err = flushRouterDir(filepath.Dir(full)); err != nil {
		return err
	}
	return recordRouterDeletion(dir, rel, old)
}

func validRouterDigest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size
}

func validateRouterManifest(files map[string]routerFile, deleted map[string]string) error {
	if files == nil {
		return errors.New("missing router manifest")
	}
	for p, digest := range deleted {
		if _, err := routerPath(".", p); err != nil {
			return err
		}
		if !validRouterDigest(digest) {
			return fmt.Errorf("invalid router removal digest: %s", p)
		}
		if _, ok := files[p]; ok {
			return fmt.Errorf("router file %q both present and deleted", p)
		}
	}
	for p, f := range files {
		if _, err := routerPath(".", p); err != nil {
			return err
		}
		if strings.ContainsRune(p, 0) || f.SHA != "" && (!validRouterDigest(f.SHA) || len(f.Data) != 0 || f.Big || f.Size <= maxRouterFile) {
			return fmt.Errorf("invalid router file metadata: %q", p)
		}
	}
	return nil
}
