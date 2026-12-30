package duomu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func isDiskFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

func isFileError(err error) bool {
	var pathErr *os.PathError
	var linkErr *os.LinkError
	return errors.As(err, &pathErr) || errors.As(err, &linkErr)
}

func writeXferUploadError(w http.ResponseWriter, err error, expectedOffset *int64) {
	if isDiskFull(err) {
		log.Printf("xfer: storage full: %v", err)
		writeJSON(w, http.StatusInsufficientStorage, map[string]any{"error": "no space left on server"})
		return
	}
	var maxBytesErr *http.MaxBytesError
	if errors.Is(err, errXferChecksumMismatch) || errors.As(err, &maxBytesErr) {
		body := map[string]any{"error": err.Error()}
		if expectedOffset != nil {
			body["expected_offset"] = *expectedOffset
		}
		writeJSON(w, http.StatusUnprocessableEntity, body)
		return
	}
	log.Printf("xfer: storage I/O error: %v", err)
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "upload storage I/O error"})
}

func (s *Server) serveXferUpload(w http.ResponseWriter, r *http.Request, prefix string, cfg xferUploadConfig) {
	owner := s.xferPrincipal(r)
	if owner == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	stageDir, err := cfg.stageDir()
	if err != nil {
		writeXferUploadError(w, err, nil)
		return
	}
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		writeXferUploadError(w, err, nil)
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, prefix)
	switch {
	case r.Method == http.MethodPost && rel == "sessions":
		s.xferCreateSession(w, r, stageDir, owner, cfg)
	case strings.HasPrefix(rel, "sessions/"):
		rest := strings.TrimPrefix(rel, "sessions/")
		id, tail, hasTail := strings.Cut(rest, "/")
		if !xferSessionIDRe.MatchString(id) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid upload session id"})
			return
		}
		switch {
		case !hasTail && r.Method == http.MethodGet:
			s.xferGetSession(w, r, stageDir, owner, id, cfg)
		case !hasTail && r.Method == http.MethodPut:
			s.xferPutChunk(w, r, stageDir, owner, id, cfg)
		case !hasTail && r.Method == http.MethodDelete:
			s.xferDeleteSession(w, r, stageDir, owner, id, cfg)
		case tail == "commit" && r.Method == http.MethodPost:
			s.xferCommitSession(w, r, stageDir, owner, id, cfg)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}
	default:
		http.NotFound(w, r)
	}
}

func removeXferSessionFiles(stageDir string, meta xferSessionMeta, limit int64) {
	if part, err := xferSessionPart(stageDir, meta, max(limit, 1)); err == nil {
		_ = os.Remove(part.path)
	}
	_ = os.Remove(xferMetaPath(stageDir, meta.ID))
}

func xferCommittedSHA(meta xferSessionMeta) string {
	if s, ok := meta.Result["sha256"].(string); ok && xferHashValid(s) {
		return s
	}
	if xferHashValid(meta.SHA256) {
		return meta.SHA256
	}
	return ""
}

func sameCommittedMeta(a, b xferSessionMeta) bool {
	return a.Committed && b.Committed &&
		a.UpdatedAt.Equal(b.UpdatedAt) &&
		xferCommittedSHA(a) == xferCommittedSHA(b)
}

// verifyCommittedUnlocked checks cfg.stillValid without holding the per-session
// lock so hashing large published files never blocks concurrent operations on
// the same session. When invalid, it re-acquires the lock and removes metadata
// only if it has not been replaced concurrently. Returns (valid, ok); ok is
// false if ctx ended.
func (s *Server) verifyCommittedUnlocked(ctx context.Context, stageDir, id string, limit int64, meta xferSessionMeta, cfg xferUploadConfig, release *func()) (bool, bool) {
	if cfg.stillValid == nil {
		return true, true
	}
	if *release != nil {
		(*release)()
		*release = nil
	}
	valid := cfg.stillValid(ctx, meta)
	if ctx.Err() != nil {
		return false, false
	}
	if valid {
		return true, true
	}
	rel, err := s.xferUploads.acquire(ctx, stageDir+"\x00"+id)
	if err != nil {
		return false, false
	}
	*release = rel
	if cur, cerr := readXferMeta(stageDir, id); cerr == nil && sameCommittedMeta(cur, meta) {
		removeXferSessionFiles(stageDir, cur, limit)
	}
	return false, true
}

func (s *Server) xferCreateSession(w http.ResponseWriter, r *http.Request, stageDir, owner string, cfg xferUploadConfig) {
	var body struct {
		Key    string `json:"key"`
		Name   string `json:"name"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	}
	if !decode(w, r, &body) {
		return
	}
	limit := cfg.limit()
	if body.Size < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid file size"})
		return
	}
	if body.Size > limit {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
			"error": fmt.Sprintf("文件太大了（最多 %d MB）", limit>>20),
		})
		return
	}
	if body.SHA256 != "" && !xferHashValid(body.SHA256) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid sha256"})
		return
	}
	name := uploadName(body.Name)
	id := xferSessionID(cfg.scope, owner, body.Key, name, body.Size, body.SHA256)

	s.xferUploads.maybeClean(stageDir, false)
	now := time.Now()
	// P2-1 dedup: if a previous session created without upfront SHA already
	// committed the exact same full-file SHA for this owner+key+name+size and
	// the on-disk artifact still matches that SHA, reuse it instead of writing
	// a copy. Verify before acquiring id's lock so hashing never blocks others.
	if body.SHA256 != "" && body.Key != "" {
		origID := xferSessionID(cfg.scope, owner, body.Key, name, body.Size, "")
		if origID != id {
			if orig, oerr := readXferMeta(stageDir, origID); oerr == nil &&
				orig.Scope == cfg.scope && orig.Owner == owner && orig.Name == name && orig.Size == body.Size &&
				orig.Committed && !xferSessionExpired(orig, now) && xferCommittedSHA(orig) == body.SHA256 &&
				(cfg.stillValid == nil || cfg.stillValid(r.Context(), orig)) {
				writeJSON(w, http.StatusOK, map[string]any{
					"id":         orig.ID,
					"offset":     orig.Size,
					"size":       orig.Size,
					"chunk_size": orig.ChunkSize,
					"resumed":    true,
					"committed":  true,
					"result":     orig.Result,
				})
				return
			}
			if r.Context().Err() != nil {
				return
			}
		}
	}

	lockKey := stageDir + "\x00" + id
	release, err := s.xferUploads.acquire(r.Context(), lockKey)
	if err != nil {
		return
	}
	defer func() {
		if release != nil {
			release()
		}
	}()

	now = time.Now()
	for attempt := range 2 {
		prev, err := readXferMeta(stageDir, id)
		if err != nil || prev.Scope != cfg.scope || prev.Owner != owner || prev.Name != name || prev.Size != body.Size ||
			!(prev.SHA256 == body.SHA256 || (prev.Committed && body.SHA256 == "" && xferCommittedSHA(prev) != "")) {
			break
		}
		if xferSessionExpired(prev, now) {
			removeXferSessionFiles(stageDir, prev, limit)
			break
		}
		if prev.Committed {
			if body.SHA256 != "" && xferCommittedSHA(prev) != "" && body.SHA256 != xferCommittedSHA(prev) {
				// Distinct content collided on key; fall through to fresh session.
				break
			}
			valid := true
			if cfg.stillValid != nil {
				release()
				release = nil
				valid = cfg.stillValid(r.Context(), prev)
				if r.Context().Err() != nil {
					return
				}
			}
			if valid {
				writeJSON(w, http.StatusOK, map[string]any{
					"id":         prev.ID,
					"offset":     prev.Size,
					"size":       prev.Size,
					"chunk_size": prev.ChunkSize,
					"resumed":    true,
					"committed":  true,
					"result":     prev.Result,
				})
				return
			}
			// Published target was edited, truncated, removed, or verification timed out.
			// Re-acquire lock and re-check before removing so we never clobber a
			// concurrent request's replacement session.
			release, err = s.xferUploads.acquire(r.Context(), lockKey)
			if err != nil {
				return
			}
			cur, cerr := readXferMeta(stageDir, id)
			if cerr == nil && !sameCommittedMeta(cur, prev) {
				if attempt == 0 {
					continue
				}
			} else if cerr == nil {
				removeXferSessionFiles(stageDir, cur, limit)
			}
			break
		}
		if part, err := xferSessionPart(stageDir, prev, limit); err == nil {
			if off, err := part.offset(); err == nil {
				chunks := int(off / xferChunk)
				if off == prev.Size && prev.Size%xferChunk != 0 {
					chunks++
				}
				if len(prev.ChunkHashes) > chunks {
					prev.ChunkHashes = prev.ChunkHashes[:chunks]
				}
				if len(prev.ChunkHashes) < chunks {
					off = int64(len(prev.ChunkHashes)) * xferChunk
					if f, oerr := part.openPart(false); oerr == nil {
						_ = f.Truncate(off)
						_ = f.Close()
					}
				}
				prev.UpdatedAt = now
				_ = writeXferMeta(stageDir, prev)
				writeJSON(w, http.StatusOK, map[string]any{
					"id":           prev.ID,
					"offset":       off,
					"size":         prev.Size,
					"chunk_size":   prev.ChunkSize,
					"chunk_hashes": prev.ChunkHashes,
					"resumed":      off > 0,
				})
				return
			}
		}
		break
	}

	meta := xferSessionMeta{
		ID:        id,
		Scope:     cfg.scope,
		Owner:     owner,
		Key:       body.Key,
		Name:      name,
		Size:      body.Size,
		SHA256:    body.SHA256,
		ChunkSize: xferChunk,
		UpdatedAt: now,
	}
	if _, err := xferSessionPart(stageDir, meta, limit); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if err := writeXferMeta(stageDir, meta); err != nil {
		writeXferUploadError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":         meta.ID,
		"offset":     int64(0),
		"size":       meta.Size,
		"chunk_size": meta.ChunkSize,
		"resumed":    false,
	})
}

func (s *Server) loadOwnedActiveSession(stageDir, owner, id string, limit int64) (xferSessionMeta, int, string) {
	meta, err := readXferMeta(stageDir, id)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return xferSessionMeta{}, http.StatusNotFound, "upload session not found"
		}
		log.Printf("xfer: read session metadata %s: %v", id, err)
		return xferSessionMeta{}, http.StatusInternalServerError, "upload storage I/O error"
	}
	if meta.Owner != owner {
		return xferSessionMeta{}, http.StatusNotFound, "upload session not found"
	}
	if xferSessionExpired(meta, time.Now()) {
		removeXferSessionFiles(stageDir, meta, limit)
		return xferSessionMeta{}, http.StatusNotFound, "upload session expired"
	}
	return meta, 0, ""
}

func (s *Server) xferGetSession(w http.ResponseWriter, r *http.Request, stageDir, owner, id string, cfg xferUploadConfig) {
	release, err := s.xferUploads.acquire(r.Context(), stageDir+"\x00"+id)
	if err != nil {
		return
	}
	defer func() {
		if release != nil {
			release()
		}
	}()

	limit := cfg.limit()
	meta, status, msg := s.loadOwnedActiveSession(stageDir, owner, id, limit)
	if status != 0 {
		writeJSON(w, status, map[string]any{"error": msg})
		return
	}
	if meta.Committed {
		valid, ok := s.verifyCommittedUnlocked(r.Context(), stageDir, id, limit, meta, cfg, &release)
		if !ok {
			return
		}
		if !valid {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "upload session not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":         meta.ID,
			"offset":     meta.Size,
			"size":       meta.Size,
			"chunk_size": meta.ChunkSize,
			"committed":  true,
			"result":     meta.Result,
		})
		return
	}
	part, err := xferSessionPart(stageDir, meta, cfg.limit())
	if err != nil {
		writeXferUploadError(w, err, nil)
		return
	}
	off, err := part.offset()
	if err != nil {
		writeXferUploadError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":           meta.ID,
		"offset":       off,
		"size":         meta.Size,
		"chunk_size":   meta.ChunkSize,
		"chunk_hashes": meta.ChunkHashes,
		"committed":    false,
	})
}

func (s *Server) xferPutChunk(w http.ResponseWriter, r *http.Request, stageDir, owner, id string, cfg xferUploadConfig) {
	off, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || off < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid offset"})
		return
	}
	sum := strings.ToLower(strings.TrimSpace(r.Header.Get(xferHashHeader)))
	if !xferHashValid(sum) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing or invalid chunk checksum"})
		return
	}

	release, err := s.xferUploads.acquire(r.Context(), stageDir+"\x00"+id)
	if err != nil {
		return
	}
	defer func() {
		if release != nil {
			release()
		}
	}()

	limit := cfg.limit()
	meta, status, msg := s.loadOwnedActiveSession(stageDir, owner, id, limit)
	if status != 0 {
		writeJSON(w, status, map[string]any{"error": msg})
		return
	}
	if meta.Committed {
		valid, ok := s.verifyCommittedUnlocked(r.Context(), stageDir, id, limit, meta, cfg, &release)
		if !ok {
			return
		}
		if !valid {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "upload session not found"})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":           "upload session already committed",
			"committed":       true,
			"expected_offset": meta.Size,
			"result":          meta.Result,
		})
		return
	}
	part, err := xferSessionPart(stageDir, meta, limit)
	if err != nil {
		writeXferUploadError(w, err, nil)
		return
	}
	n, err := part.chunkSize(off)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	curOff, err := part.offset()
	if err != nil {
		writeXferUploadError(w, err, nil)
		return
	}
	idx := int(off / xferChunk)

	if off+n <= curOff {
		gotSum, err := xferDigest(r.Context(), io.LimitReader(r.Body, n+1))
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error(), "expected_offset": curOff})
			return
		}
		if gotSum != sum {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "chunk checksum mismatch", "expected_offset": curOff})
			return
		}
		if idx < len(meta.ChunkHashes) && meta.ChunkHashes[idx] != "" && meta.ChunkHashes[idx] != sum {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "conflicting duplicate chunk", "expected_offset": curOff})
			return
		}
		if idx >= len(meta.ChunkHashes) || meta.ChunkHashes[idx] == "" {
			f, oerr := part.openPart(false)
			if oerr != nil {
				writeXferUploadError(w, oerr, nil)
				return
			}
			prevSum, derr := xferDigest(r.Context(), io.NewSectionReader(f, off, n))
			_ = f.Close()
			if derr != nil {
				writeXferUploadError(w, derr, nil)
				return
			}
			if prevSum != sum {
				writeJSON(w, http.StatusConflict, map[string]any{"error": "conflicting duplicate chunk", "expected_offset": curOff})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"offset": curOff, "size": meta.Size})
		return
	}

	if off != curOff {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":           fmt.Sprintf("offset %d, expected %d", off, curOff),
			"expected_offset": curOff,
		})
		return
	}

	releaseQuota, qerr := s.xferUploads.reserveSpace(stageDir, part.path, n)
	if qerr != nil {
		writeJSON(w, http.StatusInsufficientStorage, map[string]any{"error": qerr.Error()})
		return
	}
	defer releaseQuota()

	if err := part.appendChunk(r.Context(), off, sum, http.MaxBytesReader(w, r.Body, n+1)); err != nil {
		if r.Context().Err() != nil {
			return
		}
		writeXferUploadError(w, err, &curOff)
		return
	}

	if len(meta.ChunkHashes) <= idx {
		grown := make([]string, idx+1)
		copy(grown, meta.ChunkHashes)
		meta.ChunkHashes = grown
	}
	meta.ChunkHashes[idx] = sum
	meta.UpdatedAt = time.Now()
	if err := writeXferMeta(stageDir, meta); err != nil {
		writeXferUploadError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"offset": off + n,
		"size":   meta.Size,
	})
}

func (s *Server) xferCommitSession(w http.ResponseWriter, r *http.Request, stageDir, owner, id string, cfg xferUploadConfig) {
	var body struct {
		SHA256 string `json:"sha256"`
	}
	if !decodeOptional(w, r, &body) {
		return
	}
	if body.SHA256 != "" && !xferHashValid(body.SHA256) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid sha256"})
		return
	}

	release, err := s.xferUploads.acquire(r.Context(), stageDir+"\x00"+id)
	if err != nil {
		return
	}
	defer func() {
		if release != nil {
			release()
		}
	}()

	limit := cfg.limit()
	meta, status, msg := s.loadOwnedActiveSession(stageDir, owner, id, limit)
	if status != 0 {
		writeJSON(w, status, map[string]any{"error": msg})
		return
	}
	if meta.Committed {
		valid, ok := s.verifyCommittedUnlocked(r.Context(), stageDir, id, limit, meta, cfg, &release)
		if !ok {
			return
		}
		if !valid {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "upload session not found"})
			return
		}
		if body.SHA256 != "" {
			if committed := xferCommittedSHA(meta); committed != "" && committed != body.SHA256 {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "file checksum mismatch"})
				return
			}
		}
		writeJSON(w, http.StatusOK, meta.Result)
		return
	}

	expectedSHA := meta.SHA256
	if body.SHA256 != "" {
		if expectedSHA != "" && expectedSHA != body.SHA256 {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "file checksum mismatch"})
			return
		}
		expectedSHA = body.SHA256
	}

	part, err := xferSessionPart(stageDir, meta, limit)
	if err != nil {
		writeXferUploadError(w, err, nil)
		return
	}
	finalSHA, err := verifyAndSyncXferPart(r.Context(), part, expectedSHA, meta.ChunkHashes)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		var inc *xferIncompleteError
		if errors.As(err, &inc) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":           inc.Error(),
				"expected_offset": inc.offset,
			})
			return
		}
		writeXferUploadError(w, err, nil)
		return
	}

	res, err := cfg.publish(part.path, meta, finalSHA)
	if err != nil {
		writeXferUploadError(w, err, nil)
		return
	}
	meta.Committed = true
	meta.SHA256 = finalSHA
	meta.Result = res
	meta.UpdatedAt = time.Now()
	if err := writeXferMeta(stageDir, meta); err != nil {
		log.Printf("xfer: persist committed metadata for %s: %v", id, err)
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) xferDeleteSession(w http.ResponseWriter, r *http.Request, stageDir, owner, id string, cfg xferUploadConfig) {
	release, err := s.xferUploads.acquire(r.Context(), stageDir+"\x00"+id)
	if err != nil {
		return
	}
	defer release()

	if meta, err := readXferMeta(stageDir, id); err == nil {
		if meta.Owner != owner {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "upload session not found"})
			return
		}
		if !meta.Committed {
			if part, err := xferSessionPart(stageDir, meta, cfg.limit()); err == nil {
				_ = os.Remove(part.path)
			}
		}
	}
	_ = os.Remove(xferMetaPath(stageDir, id))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
