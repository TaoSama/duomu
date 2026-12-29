package duomu

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"strings"
	"time"
)

func (sp *Super) syncRouterV2(ctx context.Context, machine string, client *http.Client, stored map[string]string) (map[string]string, error) {
	remote, err := fetchRouterManifest(ctx, client)
	if err != nil {
		return nil, err
	}
	peer := routerPeer{client, remote.ID}
	rs, dir := &sp.rsync, sp.routerDir()
	if err := pruneRouterConflicts(dir, time.Now()); err != nil {
		return nil, err
	}
	stage, err := routerStage(dir)
	if err != nil {
		return nil, err
	}
	// Keep receipts independent across machine switches.
	receipts, err := ensureNoSymlinkSubdir(stage, hashOf(routerFile{Data: []byte(machine)}, true))
	if err != nil {
		return nil, err
	}
	here, err := readRouterProgress(receipts)
	if err != nil {
		return nil, err
	}
	if err := cleanXferParts(receipts, time.Now()); err != nil {
		return nil, err
	}
	rs.write.Lock()
	gen := rs.writeGen
	rs.write.Unlock()
	defer func() {
		rs.write.Lock()
		changed := gen != rs.writeGen
		rs.write.Unlock()
		if changed {
			sp.syncRouterNow()
		}
	}()
	local, err := rs.cache.scan(ctx, dir)
	if err != nil {
		return nil, err
	}
	base, err := resolveRouterBase(stored, local, remote.Files, here, remote.Progress)
	if err != nil {
		return nil, err
	}
	push, pull, next, conflict, tooBig := planRouterSyncDetailed(local, remote.Files, base)
	if err := errors.Join(conflict, tooBig, validateRouterResult(local, pull), validateRouterResult(remote.Files, push)); err != nil {
		return nil, err
	}
	if push.empty() && pull.empty() {
		return next, sp.finishRouterSync(machine, remote.Dir, stored, next)
	}

	if err := peer.keepConflicts(ctx, dir, receipts, local, remote.Files, base, push, pull); err != nil {
		return nil, err
	}
	if base == nil {
		// Record the node's pre-push state for restart. A pending download
		// has never been shared, including a handwritten legacy task index.
		base = map[string]string{}
		for p, f := range remote.Files {
			if _, fetching := pull.Put[p]; fetching {
				continue
			}
			base[p] = f.SHA
		}
	}
	// Equal files already constitute a common base. Leave both directions'
	// uncommitted paths at their previous hashes.
	agreed := maps.Clone(next)
	for p := range pull.Put {
		setRouterBase(agreed, p, base[p])
	}
	for _, p := range pull.Del {
		setRouterBase(agreed, p, base[p])
	}
	if stored == nil || !maps.Equal(stored, base) {
		if err := sp.checkpointRouterBase(machine, base); err != nil {
			return nil, err
		}
	}
	parts, offsets, err := prepareRouterParts(ctx, receipts, "pull:"+machine, pull)
	if err != nil {
		return nil, err
	}
	if err := peer.pull(ctx, parts, offsets); err != nil {
		return nil, err
	}
	if !push.empty() {
		for p, part := range parts {
			if err := part.verify(ctx); err != nil {
				return nil, fmt.Errorf("verify %s: %w", p, err)
			}
		}
		if err := peer.stage(ctx, dir, push); err != nil {
			return nil, err
		}
		if err := sp.beginRouterPublish(machine, base, remote.ID, false, push); err != nil {
			return nil, err
		}
		if err := peer.request(ctx, "POST", "commit", nil, 0, "", nil); err != nil {
			return nil, err
		}
		// The peer committed. No subsequent pull failure may undo this fact.
		if err := sp.checkpointRouterBase(machine, agreed); err != nil {
			return nil, err
		}
	}
	if pull.empty() {
		return next, sp.finishRouterSync(machine, remote.Dir, agreed, next)
	}
	now, err := rs.pullTargets(ctx, dir, pull, local)
	if err != nil {
		return nil, err
	}
	effective, skipped := filterStalePull(pull, local, now, nil, base, next)
	if skipped {
		sp.syncRouterNow()
	}
	if !effective.empty() {
		batch, err := prepareRouterBatch(ctx, dir, effective, local, parts.paths())
		if err != nil {
			return nil, err
		}
		if err := sp.beginRouterPublish(machine, agreed, remote.ID, true, effective); err != nil {
			return nil, err
		}
		_, index := effective.Put[routerTaskIndexPath]
		serialize := index || taskIndexNameConflict(effective.Put)
		lock := func() {
			rs.write.Lock()
			if serialize {
				sp.mu.Lock()
			}
		}
		unlock := func() {
			if serialize {
				sp.mu.Unlock()
			}
			rs.write.Unlock()
		}
		err = batch.publishWithProgress(ctx, lock, unlock, receipts, remote.ID)
		if routerChangesTouchTasks(effective) {
			sp.bumpTasksVersion()
		}
		if err != nil {
			return nil, err
		}
	}
	return next, sp.finishRouterSync(machine, remote.Dir, nil, next)
}

func (sp *Super) beginRouterPublish(machine string, base map[string]string, id string, pull bool, c routerChanges) error {
	pending, err := routerPendingBase(base, id, pull, c)
	if err != nil {
		return err
	}
	return sp.checkpointRouterBase(machine, pending)
}

func (rs *routerSync) pullTargets(ctx context.Context, dir string, pull routerChanges, snap map[string]routerFile) (map[string]routerFile, error) {
	now := map[string]routerFile{}
	cutoff := time.Now().Add(-2 * time.Second).UnixNano()
	read := func(p string) error {
		meta, stamp, err := rs.cache.entry(ctx, dir, p, cutoff)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		now[p] = meta
		// On a case-insensitive volume the legacy spelling may resolve to
		// the generated index. Require both its digest and file identity.
		index := snap[routerTaskIndexPath]
		if _, seen := snap[p]; seen || !strings.EqualFold(p, routerTaskIndexPath) || !index.generatedIndex() || index.SHA != meta.SHA {
			return nil
		}
		f, err := routerSource(dir, routerTaskIndexPath)
		if err != nil {
			return err
		}
		canonical, err := routerStamp(f)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
		if canonical.dev == stamp.dev && canonical.ino == stamp.ino {
			snap[p] = index
		}
		return nil
	}
	for p := range pull.Put {
		if err := read(p); err != nil {
			return nil, err
		}
	}
	for _, p := range pull.Del {
		if err := read(p); err != nil {
			return nil, err
		}
	}
	return now, nil
}
