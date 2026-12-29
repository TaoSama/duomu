package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
)

// File publication is ordered by path. This cursor only acknowledges a
// prefix. It contains no instructions to modify the live directory.
type routerXferProgress struct {
	ID      string
	Through string
}

// The next verified part disappears in the same rename that publishes it.
// This distinguishes an interrupted creation from a creation subsequently
// deleted by the user, even before the post-rename receipt was written.
type routerCursor struct {
	routerXferProgress
	Next, Part string
}

func (c routerCursor) save(stage string) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := replaceArchiveFile(filepath.Join(stage, "progress"), b, 0600); err != nil {
		return err
	}
	d, err := os.Open(stage)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

func readRouterProgress(stage string) (routerXferProgress, error) {
	var c routerCursor
	f, err := routerSource(stage, "progress")
	if errors.Is(err, os.ErrNotExist) {
		return routerXferProgress{}, nil
	}
	if err != nil {
		return routerXferProgress{}, err
	}
	if err = errors.Join(decodeRouterMetadata(f, &c), f.Close()); err != nil {
		return routerXferProgress{}, err
	}
	if c.Part != "" {
		name, ok := strings.CutSuffix(c.Part, ".part")
		if !ok || !xferHashValid(name) {
			return routerXferProgress{}, errors.New("invalid router progress part")
		}
		_, err = os.Lstat(filepath.Join(stage, c.Part))
		if errors.Is(err, os.ErrNotExist) {
			c.Through = c.Next
		} else if err != nil {
			return routerXferProgress{}, err
		}
		// Freeze the observation before TTL cleanup or any new upload.
		c.Part, c.Next = "", ""
		if c.Through == "" {
			c.ID = ""
		}
		if err = c.save(stage); err != nil {
			return routerXferProgress{}, err
		}
	}
	if c.Through == "" {
		return routerXferProgress{}, nil
	}
	return c.routerXferProgress, nil
}

func (b *routerBatch) publishWithProgress(ctx context.Context, lock, unlock func(), stage, id string) error {
	i := 0
	checkpoint := func(path string) error {
		c := routerCursor{routerXferProgress: routerXferProgress{id, path}}
		if i < len(b.ops) && b.ops[i].part != "" {
			c.Next, c.Part = b.ops[i].path, filepath.Base(b.ops[i].part)
		}
		i++
		return c.save(stage)
	}
	if len(b.ops) == 0 {
		return ctx.Err()
	}
	if err := checkpoint(""); err != nil {
		return err
	}
	return b.publish(ctx, lock, unlock, checkpoint)
}

// Store the candidate hashes in the SAME kv value as the last agreed
// hashes. A legacy sync sees a path absent on both sides and drops it
// when saving its own base. No stale receipt can supersede that base.
const routerPending = "\x00"

type routerCandidates struct {
	ID    string
	Pull  bool
	Files map[string]string
}

func routerPendingBase(base map[string]string, id string, pull bool, c routerChanges) (map[string]string, error) {
	files := map[string]string{}
	for p, f := range c.Put {
		files[p] = f.SHA
	}
	for p, f := range c.Replace {
		files[p] = f.SHA
	}
	for _, p := range c.Del {
		files[p] = ""
	}
	for p := range c.DelIfHash {
		files[p] = ""
	}
	b, err := json.Marshal(routerCandidates{id, pull, files})
	if err != nil {
		return nil, err
	}
	out := maps.Clone(base)
	out[routerPending] = string(b)
	return out, nil
}

func setRouterBase(base map[string]string, p, sha string) {
	if sha == "" {
		delete(base, p)
	} else {
		base[p] = sha
	}
}

func resolveRouterBase(base map[string]string, local, remote map[string]routerFile, here, there routerXferProgress) (map[string]string, error) {
	raw, ok := base[routerPending]
	if !ok {
		return base, nil
	}
	var c routerCandidates
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return nil, err
	}
	out := maps.Clone(base)
	delete(out, routerPending)
	target, progress := remote, there
	if c.Pull {
		target, progress = local, here
	}
	for p, sha := range c.Files {
		// The process may have died between rename/unlink and recording
		// progress. The installed content itself then confirms publication.
		if (progress.ID == c.ID && p <= progress.Through) || target[p].SHA == sha {
			setRouterBase(out, p, sha)
		}
	}
	return out, nil
}

// Never mutate a map shared with the scheduler or advance the in-memory
// base before the durable write succeeds.
func (sp *Super) checkpointRouterBase(machine string, base map[string]string) error {
	if err := sp.saveSyncBase(machine, base); err != nil {
		return err
	}
	rs := &sp.rsync
	rs.mu.Lock()
	rs.base = base
	rs.mu.Unlock()
	return nil
}
