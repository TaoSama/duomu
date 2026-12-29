package duomu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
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

func fetchRouterManifest(ctx context.Context, client *http.Client) (routerSnapshot, error) {
	var remote routerSnapshot
	peer := routerPeer{client: client}
	err := peer.request(ctx, http.MethodGet, "manifest", nil, 0, "", func(resp *http.Response) error {
		return decodeRouterMetadata(resp.Body, &remote)
	})
	if err != nil {
		return routerSnapshot{}, err
	}
	if err := validateRouterSnapshot(remote); err != nil {
		return routerSnapshot{}, err
	}
	return remote, nil
}

var errRouterSourceChanged = errors.New("router source changed")

func chunkRoute(p string, off int64) string {
	return "chunk?path=" + url.QueryEscape(p) + "&offset=" + strconv.FormatInt(off, 10)
}

func validRouterResume(off, size int64) bool {
	return off >= 0 && off <= size && (off == size || off%xferChunk == 0)
}

func (peer routerPeer) push(ctx context.Context, dir, p string, meta routerFile, off int64) error {
	if !validRouterResume(off, meta.Size) {
		return fmt.Errorf("invalid resume offset %d", off)
	}
	f, err := routerSource(dir, p)
	if err != nil {
		return err
	}
	defer f.Close()
	before, err := routerStamp(f)
	if err != nil {
		return err
	}
	if before.size != meta.Size || !time.Unix(0, before.mtime).Equal(meta.Mod) {
		return fmt.Errorf("%w: %s", errRouterSourceChanged, p)
	}
	for ; off < meta.Size; off += xferChunk {
		n := min(int64(xferChunk), meta.Size-off)
		err := xferRetry(ctx, func(ctx context.Context) error {
			sum, body, err := routerChunk(ctx, f, off, n)
			if err != nil {
				return err
			}
			sendErr := peer.request(ctx, "PUT", chunkRoute(p, off), body, n, sum, nil)
			// A shortened request body can look like a transport failure. Reopen
			// by path to catch atomic replacements too, even on the final PUT.
			current, err := routerSource(dir, p)
			if err != nil {
				return fmt.Errorf("%w: %w", errRouterSourceChanged, err)
			}
			after, err := routerStamp(current)
			if err = errors.Join(err, current.Close()); err != nil {
				return err
			}
			if before != after {
				return errRouterSourceChanged
			}
			return sendErr
		})
		if err != nil {
			return fmt.Errorf("push %s at %d: %w", p, off, err)
		}
	}
	return nil
}

// Classify failures at the network boundary so file and checksum errors
// from appendChunk are never mistaken for a lost connection.
type routerChunkReader struct {
	io.Reader
	remaining int64
}

func (r *routerChunkReader) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	r.remaining -= int64(n)
	if err == io.EOF && r.remaining > 0 {
		err = io.ErrUnexpectedEOF
	}
	if err != nil && err != io.EOF {
		return n, &xferNetworkError{err}
	}
	return n, err
}

func (peer routerPeer) pull(ctx context.Context, parts routerParts, offsets map[string]int64) error {
	for p, part := range parts {
		for off := offsets[p]; off < part.size; off += xferChunk {
			err := xferRetry(ctx, func(ctx context.Context) error {
				return peer.request(ctx, "GET", chunkRoute(p, off), nil, 0, "", func(resp *http.Response) error {
					body := &routerChunkReader{resp.Body, min(int64(xferChunk), part.size-off)}
					return part.appendChunk(ctx, off, resp.Header.Get(xferHashHeader), body)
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
	if err := validateRouterChanges(push); err != nil {
		return err
	}
	body, err := marshalRouterMetadata(push)
	if err != nil {
		return err
	}
	var offsets map[string]*int64
	err = peer.request(ctx, "POST", "prepare", bytes.NewReader(body), 0, "", func(resp *http.Response) error {
		return decodeRouterMetadata(resp.Body, &offsets)
	})
	if err != nil {
		return err
	}
	if offsets == nil || len(offsets) != len(push.Put)+len(push.Replace) {
		return errors.New("invalid router offset count")
	}
	groups := []map[string]routerFile{push.Put, push.Replace}
	for _, files := range groups {
		for p, meta := range files {
			off := offsets[p]
			if off == nil || !validRouterResume(*off, meta.Size) {
				return fmt.Errorf("invalid resume offset for %s", p)
			}
		}
	}
	for _, files := range groups {
		for p, meta := range files {
			if err := peer.push(ctx, dir, p, meta, *offsets[p]); err != nil {
				return err
			}
		}
	}
	return nil
}
