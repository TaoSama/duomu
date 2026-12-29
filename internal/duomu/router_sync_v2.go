package duomu

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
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

	if base == nil {
		// Preserve first-contact authority even if staging is interrupted.
		base = map[string]string{}
		for p, f := range remote.Files {
			base[p] = f.SHA
		}
	} else if err := peer.keepConflicts(ctx, dir, receipts, local, remote.Files, base, push, pull); err != nil {
		return nil, err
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
	now, err := rs.pullTargets(ctx, dir, pull)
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

func (rs *routerSync) pullTargets(ctx context.Context, dir string, pull routerChanges) (map[string]routerFile, error) {
	now := map[string]routerFile{}
	cutoff := time.Now().Add(-2 * time.Second).UnixNano()
	read := func(p string) error {
		meta, _, err := rs.cache.entry(ctx, dir, p, cutoff)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err == nil {
			now[p] = meta
		}
		return err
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
