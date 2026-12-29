package duomu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Keep the existing winner at the logical path. Preserve the other content
// outside the watched tree so a conflict cannot create another sync loop.
func (peer routerPeer) keepConflicts(ctx context.Context, dir, stage string, local, remote map[string]routerFile, base map[string]string, push, pull routerChanges) error {
	var root string
	// First contact (also after loss of the base) follows Hub authority.
	// Save node-only files before their planned deletion as well.
	deletes := map[string]bool{}
	if base == nil {
		for _, p := range push.Del {
			deletes[p] = true
		}
	}
	for p, r := range remote {
		l, exists := local[p]
		if !exists && !deletes[p] || l.SHA == r.SHA || isRemoteGeminiRulePath(p) {
			continue
		}
		if base != nil && (l.SHA == base[p] || r.SHA == base[p]) {
			continue
		}
		if p == routerTaskIndexPath && (l.generatedIndex() || r.generatedIndex()) {
			continue
		}
		_, send := push.Put[p]
		send = send || deletes[p]
		_, receive := pull.Put[p]
		if !send && !receive {
			continue
		}
		loser := l
		if send {
			loser = r
		}
		var err error
		root, err = ensureNoSymlinkSubdir(filepath.Dir(dir), "router-conflicts")
		if err != nil {
			return err
		}
		name := loser.SHA + ".conflict"
		existing, _, err := routerManifestCache(nil).entry(ctx, root, name, 0)
		if err == nil {
			if existing.SHA != loser.SHA {
				return fmt.Errorf("modified conflict copy %q", p)
			}
			now := time.Now()
			if err := os.Chtimes(filepath.Join(root, name), now, now); err != nil {
				return err
			}
			log.Printf("router conflict %q saved at %q", p, filepath.Join(root, name))
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		c := routerChanges{Put: map[string]routerFile{p: loser}}
		parts, offsets, err := prepareRouterParts(ctx, stage, "conflict", c)
		if err != nil {
			return err
		}
		if send {
			err = peer.pull(ctx, parts, offsets)
		} else {
			err = stageLocalConflict(ctx, dir, p, parts[p])
		}
		if err != nil {
			return err
		}
		// Retention starts at capture time, independent of either writer's clock.
		loser.Mod = time.Now()
		backup := routerChanges{Put: map[string]routerFile{name: loser}}
		if err = commitRouterBatch(ctx, root, backup, nil, map[string]string{name: parts[p].path}); err != nil {
			return err
		}
		log.Printf("router conflict %q saved at %q", p, filepath.Join(root, name))
	}
	if root != "" {
		return pruneRouterConflicts(dir, time.Now())
	}
	return nil
}

func stageLocalConflict(ctx context.Context, dir, p string, part xferPart) (err error) {
	in, err := routerSource(dir, p)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	out, err := part.openPart(true)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	if err = out.Truncate(0); err != nil {
		return err
	}
	_, err = io.CopyN(out, xferReader{ctx, in}, part.size)
	return err
}

const (
	routerConflictKeep = 100
	routerConflictTTL  = 30 * 24 * time.Hour
)

func pruneRouterConflicts(dir string, now time.Time) error {
	root := filepath.Join(filepath.Dir(dir), "router-conflicts")
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("invalid router conflict directory %q", root)
	}
	d, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer d.Close()
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	var managed []os.FileInfo
	for _, e := range entries {
		sum, ok := strings.CutSuffix(e.Name(), ".conflict")
		if !ok || !xferHashValid(sum) || !e.Type().IsRegular() {
			continue
		}
		st, err := e.Info()
		if err != nil {
			return err
		}
		managed = append(managed, st)
	}
	sort.Slice(managed, func(i, j int) bool { return managed[i].ModTime().After(managed[j].ModTime()) })
	for i, f := range managed {
		if i >= routerConflictKeep || now.Sub(f.ModTime()) > routerConflictTTL {
			if err := d.Remove(f.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}
