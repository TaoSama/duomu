package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
)

type routerSnapshot struct {
	ID    string
	Dir   string
	Files map[string]routerFile
}

// A new manifest invalidates any older plan. Only the authenticated node
// tunnel exposes these routes. A restart discards the plan but keeps parts.
type routerTransfer struct {
	cache    routerManifestCache
	snapshot routerSnapshot
	stage    string
	changes  routerChanges
	parts    routerParts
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
	s.routerFilesMu.Lock()
	defer s.routerFilesMu.Unlock()
	if err := s.routerTransfer.handle(w, r, dir, action); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
	}
}

func (t *routerTransfer) handle(w http.ResponseWriter, r *http.Request, dir, action string) error {
	ctx := r.Context()
	if err := ctx.Err(); err != nil {
		return err
	}
	if action == "GET manifest" {
		stage, err := routerStage(dir)
		if err != nil {
			return err
		}
		files, err := t.cache.scan(ctx, dir)
		if err != nil {
			return err
		}
		t.snapshot = routerSnapshot{randomToken(), dir, files}
		t.parts, t.changes, t.stage = nil, routerChanges{}, stage
		writeJSON(w, 200, t.snapshot)
		return nil
	}
	id := r.Header.Get(routerSessionHeader)
	if id == "" || id != t.snapshot.ID || dir != t.snapshot.Dir {
		return errors.New("stale router transfer")
	}
	q := r.URL.Query()
	switch action {
	case "POST prepare":
		if t.parts != nil {
			return errors.New("router transfer already prepared")
		}
		var c routerChanges
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRouterSyncBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			return err
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			return fmt.Errorf("invalid router plan trailer: %v", err)
		}
		parts, offsets, err := prepareRouterParts(ctx, t.stage, "push", c)
		if err != nil {
			return err
		}
		t.parts, t.changes = parts, c
		writeJSON(w, 200, offsets)
	case "GET chunk", "PUT chunk":
		p := q.Get("path")
		off, err := strconv.ParseInt(q.Get("offset"), 10, 64)
		if err != nil {
			return err
		}
		if r.Method == "GET" {
			meta, ok := t.snapshot.Files[p]
			if !ok {
				return errors.New("unknown router source")
			}
			return sendRouterChunk(ctx, w, dir, p, meta, off)
		}
		part, ok := t.parts[p]
		if !ok {
			return errors.New("unknown router destination")
		}
		if err := part.appendChunk(ctx, off, r.Header.Get(xferHashHeader), http.MaxBytesReader(w, r.Body, xferChunk)); err != nil {
			return err
		}
		w.WriteHeader(http.StatusOK)
	case "POST commit":
		if t.parts == nil {
			return errors.New("router transfer not prepared")
		}
		t.snapshot.ID = ""
		if err := commitRouterBatch(ctx, dir, t.changes, t.snapshot.Files, t.parts.paths()); err != nil {
			return err
		}
		w.WriteHeader(http.StatusOK)
	default:
		return errors.New("unknown router transfer request")
	}
	return nil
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
