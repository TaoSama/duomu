package duomu

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type routerSnapshot struct {
	ID       string
	Dir      string
	Files    map[string]routerFile
	Progress routerXferProgress
}

// A new manifest invalidates any older plan. Only the authenticated node
// tunnel exposes these routes. A restart discards the plan but keeps parts.
type routerTransfer struct {
	mu        sync.Mutex
	uploading bool
	cache     routerManifestCache
	snapshot  routerSnapshot
	stage     string
	changes   routerChanges
	parts     routerParts
}

const routerSessionHeader = "X-Duomu-Router-Session"

func (s *Server) routerTransferRequest(w http.ResponseWriter, r *http.Request) {
	if !s.node {
		http.NotFound(w, r)
		return
	}
	dir := nodeRouterDir()
	action := r.Method + " " + strings.TrimPrefix(r.URL.Path, routerV2Path)
	if action == "GET dir" {
		writeJSON(w, 200, routerFiles{Dir: dir})
		return
	}
	var plan routerChanges
	if action == "POST prepare" {
		if err := decodeRouterMetadata(r.Body, &plan); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	send, err := s.routerTransferStep(w, r, dir, action, plan)
	if err == nil && send != nil {
		err = send()
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
	}
}

// Serialize changes to the session, never network I/O. The returned closure
// streams a single chunk or an immutable response after releasing the lock.
func (s *Server) routerTransferStep(w http.ResponseWriter, r *http.Request, dir, action string, plan routerChanges) (func() error, error) {
	t := &s.routerTransfer
	if !t.mu.TryLock() {
		return nil, errors.New("router transfer busy")
	}
	defer t.mu.Unlock()
	if t.uploading {
		return nil, errors.New("router chunk in progress")
	}
	ctx := r.Context()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if action == "GET manifest" {
		stage, err := routerStage(dir)
		if err != nil {
			return nil, err
		}
		files, err := t.cache.scan(ctx, dir)
		if err != nil {
			return nil, err
		}
		progress, err := readRouterProgress(stage)
		if err != nil {
			return nil, err
		}
		if err := cleanXferParts(stage, time.Now()); err != nil {
			return nil, err
		}
		t.snapshot = routerSnapshot{ID: randomToken(), Dir: dir, Files: files, Progress: progress}
		t.parts, t.changes, t.stage = nil, routerChanges{}, stage
		return routerMetadataResponse(w, t.snapshot)
	}
	id := r.Header.Get(routerSessionHeader)
	if id == "" || id != t.snapshot.ID || dir != t.snapshot.Dir {
		return nil, errors.New("stale router transfer")
	}
	q := r.URL.Query()
	switch action {
	case "POST prepare":
		if t.parts != nil {
			return nil, errors.New("router transfer already prepared")
		}
		if err := validateRouterResult(t.snapshot.Files, plan); err != nil {
			return nil, err
		}
		parts, offsets, err := prepareRouterParts(ctx, t.stage, "push", plan)
		if err != nil {
			return nil, err
		}
		t.parts, t.changes = parts, plan
		return routerMetadataResponse(w, offsets)
	case "GET chunk", "PUT chunk":
		p := q.Get("path")
		off, err := strconv.ParseInt(q.Get("offset"), 10, 64)
		if err != nil {
			return nil, err
		}
		if r.Method == "GET" {
			meta, ok := t.snapshot.Files[p]
			if !ok {
				return nil, errors.New("unknown router source")
			}
			return func() error { return sendRouterChunk(ctx, w, dir, p, meta, off) }, nil
		}
		part, ok := t.parts[p]
		if !ok {
			return nil, errors.New("unknown router destination")
		}
		t.uploading = true
		return func() error {
			defer func() {
				t.mu.Lock()
				t.uploading = false
				t.mu.Unlock()
			}()
			return part.appendChunk(ctx, off, r.Header.Get(xferHashHeader), http.MaxBytesReader(w, r.Body, xferChunk))
		}, nil
	case "POST commit":
		if t.parts == nil {
			return nil, errors.New("router transfer not prepared")
		}
		t.snapshot.ID = ""
		batch, err := prepareRouterBatch(ctx, dir, t.changes, t.snapshot.Files, t.parts.paths())
		if err != nil {
			return nil, err
		}
		return nil, batch.publishWithProgress(ctx, s.routerFilesMu.Lock, s.routerFilesMu.Unlock, t.stage, id)
	default:
		return nil, errors.New("unknown router transfer request")
	}
}

func routerMetadataResponse(w http.ResponseWriter, data any) (func() error, error) {
	body, err := marshalRouterMetadata(data)
	if err != nil {
		return nil, err
	}
	return func() error {
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(body); err != nil {
			panic(http.ErrAbortHandler)
		}
		return nil
	}, nil
}

func routerChunk(ctx context.Context, f *os.File, off, n int64) (string, io.Reader, error) {
	sum, err := xferDigest(ctx, io.NewSectionReader(f, off, n))
	return sum, io.NewSectionReader(f, off, n), err
}

func sendRouterChunk(ctx context.Context, w http.ResponseWriter, dir, p string, meta routerFile, off int64) error {
	n, err := (xferPart{size: meta.Size}).chunkSize(off)
	if err != nil {
		return err
	}
	f, err := routerSource(dir, p)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() != meta.Size || !st.ModTime().Equal(meta.Mod) {
		return errors.New("router source changed")
	}
	sum, body, err := routerChunk(ctx, f, off, n)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
	w.Header().Set(xferHashHeader, sum)
	if _, err := io.CopyN(w, body, n); err != nil {
		panic(http.ErrAbortHandler)
	}
	return nil
}
