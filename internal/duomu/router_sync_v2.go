package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

type routerPeer struct {
	client *http.Client
	id     string
}

func (peer routerPeer) request(ctx context.Context, method, action string, body io.Reader, size int64, sum string, consume func(*http.Response) error) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://node"+routerV2Path+action, body)
	if err != nil {
		return err
	}
	req.Header.Set(routerSessionHeader, peer.id)
	if sum != "" {
		req.Header.Set(xferHashHeader, sum)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.ContentLength = size
	} else if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := peer.client.Do(req)
	if err != nil {
		return &xferNetworkError{err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("router %s: %s %s", action, resp.Status, nodeErrorBody(resp, 512))
		switch resp.StatusCode {
		case 502, 503, 504:
			return &xferNetworkError{err}
		}
		return err
	}
	if consume != nil {
		return consume(resp)
	}
	return nil
}

func chunkRoute(p string, off int64) string {
	return "chunk?path=" + url.QueryEscape(p) + "&offset=" + strconv.FormatInt(off, 10)
}

func (peer routerPeer) push(ctx context.Context, dir, p string, meta routerFile, off int64) error {
	if off < 0 || off > meta.Size || off != meta.Size && off%xferChunk != 0 {
		return fmt.Errorf("invalid resume offset %d", off)
	}
	f, err := routerSource(dir, p)
	if err != nil {
		return err
	}
	defer f.Close()
	for ; off < meta.Size; off += xferChunk {
		n := min(int64(xferChunk), meta.Size-off)
		err := xferRetry(ctx, func(ctx context.Context) error {
			sum, body, err := routerChunk(ctx, f, off, n)
			if err != nil {
				return err
			}
			return peer.request(ctx, "PUT", chunkRoute(p, off), body, n, sum, nil)
		})
		if err != nil {
			return fmt.Errorf("push %s at %d: %w", p, off, err)
		}
	}
	return nil
}

func (peer routerPeer) pull(ctx context.Context, parts routerParts, offsets map[string]int64) error {
	for p, part := range parts {
		for off := offsets[p]; off < part.size; off += xferChunk {
			err := xferRetry(ctx, func(ctx context.Context) error {
				return peer.request(ctx, "GET", chunkRoute(p, off), nil, 0, "", func(resp *http.Response) error {
					err := part.appendChunk(ctx, off, resp.Header.Get(xferHashHeader), resp.Body)
					if errors.Is(err, io.ErrUnexpectedEOF) {
						return &xferNetworkError{err}
					}
					return err
				})
			})
			if err != nil {
				return fmt.Errorf("pull %s at %d: %w", p, off, err)
			}
		}
	}
	return nil
}

func (peer routerPeer) stage(ctx context.Context, dir string, push routerChanges) error {
	body, err := json.Marshal(push)
	if err != nil {
		return err
	}
	var offsets map[string]int64
	err = peer.request(ctx, "POST", "prepare", bytes.NewReader(body), 0, "", func(resp *http.Response) error {
		return json.NewDecoder(resp.Body).Decode(&offsets)
	})
	if err != nil {
		return err
	}
	for _, files := range []map[string]routerFile{push.Put, push.Replace} {
		for p, meta := range files {
			off, ok := offsets[p]
			if !ok {
				return fmt.Errorf("missing offset for %s", p)
			}
			if err := peer.push(ctx, dir, p, meta, off); err != nil {
				return err
			}
		}
	}
	return nil
}

func (sp *Super) syncRouterV2(ctx context.Context, machine string, client *http.Client, base map[string]string) (map[string]string, error) {
	var remote routerSnapshot
	if err := nodeJSON(ctx, client, "GET", routerV2Path+"manifest", nil, &remote); err != nil {
		return nil, err
	}
	if remote.ID == "" || remote.Files == nil || remote.Dir == "" {
		return nil, errors.New("invalid router manifest")
	}
	for p, f := range remote.Files {
		if _, err := routerPath(remote.Dir, p); err != nil {
			return nil, err
		}
		if f.Data != nil || f.Big || !xferHashValid(f.SHA) || f.Size < 0 || f.Size > routerBlobLimit {
			return nil, fmt.Errorf("invalid manifest entry %q", p)
		}
	}
	peer := routerPeer{client, remote.ID}
	rs, dir := &sp.rsync, sp.routerDir()
	stage, err := routerStage(dir)
	if err != nil {
		return nil, err
	}
	rs.write.Lock()
	gen := rs.writeGen
	local, err := rs.cache.scan(ctx, dir)
	rs.write.Unlock()
	if err != nil {
		return nil, err
	}
	push, pull, next, conflict, tooBig := planRouterSyncDetailed(local, remote.Files, base)
	if err := errors.Join(conflict, tooBig); err != nil {
		return nil, err
	}
	// Keep the original target as the comparison point across an interrupted
	// first transfer. On retry, new node edits participate in the normal merge.
	if base == nil && (!push.empty() || !pull.empty()) {
		initial := make(map[string]string, len(remote.Files))
		for p, f := range remote.Files {
			initial[p] = f.SHA
		}
		if err := sp.saveSyncBase(machine, initial); err != nil {
			return nil, err
		}
		rs.mu.Lock()
		rs.base = initial
		rs.mu.Unlock()
	}
	parts, offsets, err := prepareRouterParts(ctx, stage, "pull:"+machine, pull)
	if err != nil {
		return nil, err
	}
	if err := peer.pull(ctx, parts, offsets); err != nil {
		return nil, err
	}
	if !push.empty() {
		// Validate both directions before publishing either one. The local
		// transaction verifies its own files again after taking ownership.
		for p, part := range parts {
			if err := part.verify(ctx); err != nil {
				return nil, fmt.Errorf("verify %s: %w", p, err)
			}
		}
		if err := peer.stage(ctx, dir, push); err != nil {
			return nil, err
		}
		if err := peer.request(ctx, "POST", "commit", nil, 0, "", nil); err != nil {
			return nil, err
		}
	}
	rs.write.Lock()
	changed := gen != rs.writeGen
	if !pull.empty() {
		_, index := pull.Put[routerTaskIndexPath]
		serialize := index || taskIndexNameConflict(pull.Put)
		if serialize {
			sp.mu.Lock()
		}
		err = commitRouterBatch(ctx, dir, pull, local, parts.paths())
		if serialize {
			sp.mu.Unlock()
		}
	}
	rs.write.Unlock()
	if changed {
		sp.syncRouterNow()
	}
	if err != nil {
		return nil, err
	}
	if routerChangesTouchTasks(pull) {
		sp.bumpTasksVersion()
	}
	return next, sp.finishRouterSync(machine, remote.Dir, base, next)
}
