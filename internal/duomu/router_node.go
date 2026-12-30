package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// The node side of running Duomu on this computer (router_remote.go).

func nodeRouterDir() string { return filepath.Join(collieDir(), "router") }

// getRouterFiles is the node side of syncRouter: the folder as it is here.
func (s *Server) getRouterFiles(w http.ResponseWriter, r *http.Request) {
	if !s.node {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("peer") != "3" {
		writeJSON(w, http.StatusUpgradeRequired, map[string]string{"error": errRouterPeerUpgrade.Error()})
		return
	}
	dir := nodeRouterDir()
	if q := r.URL.Query(); q.Get("raw") == "1" {
		s.serveRouterFile(w, r, dir, q.Get("file"), q.Get("sha"))
		return
	}
	s.routerFilesMu.Lock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.routerFilesMu.Unlock()
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	if p := r.URL.Query().Get("file"); p != "" {
		f, err := readRouterPayload(dir, p, r.URL.Query().Get("sha"))
		s.routerFilesMu.Unlock()
		if err != nil {
			writeJSON(w, routerErrorStatus(err, http.StatusConflict), map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, f)
		return
	}
	snapshot, err := routerPeerSnapshot(dir)
	s.routerFilesMu.Unlock()
	if err != nil {
		writeJSON(w, routerErrorStatus(err, http.StatusConflict), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func routerPeerSnapshot(dir string) (routerFiles, error) {
	files, err := readRouterFiles(dir)
	if err != nil {
		return routerFiles{}, err
	}
	deleted, err := routerDeletionSnapshot(dir, files)
	if err != nil {
		return routerFiles{}, err
	}
	receipt, err := readRouterReceipt(dir)
	if err != nil {
		return routerFiles{}, err
	}
	snapshot := routerFiles{Protocol: routerPeerProtocol, Chunked: true, Dir: dir, Files: files, Deleted: deleted, Receipt: receipt.ID, Applying: receipt.Applying, RetryDelete: map[string]bool{}}
	for p, old := range receipt.Deleting {
		if _, exists := files[p]; !exists {
			continue
		}
		current, err := routerRemovalStamp(dir, p)
		if err != nil {
			return routerFiles{}, err
		}
		snapshot.RetryDelete[p] = current == old
	}
	return snapshot, nil
}

const maxRouterSyncBody = 100 << 20

// routerPayloadMax is the largest file that fits one sync request: base64
// takes 4 bytes for 3, and 4 KiB are left for the rest of the JSON.
const routerPayloadMax = maxRouterSyncBody*3/4 - 4096

// putRouterFiles applies the hub's side of a sync here.
func (s *Server) putRouterFiles(w http.ResponseWriter, r *http.Request) {
	if !s.node {
		http.NotFound(w, r)
		return
	}
	var c routerCommit
	body := http.MaxBytesReader(w, r.Body, maxRouterSyncBody)
	var tooLarge *http.MaxBytesError
	var err error
	if r.ContentLength <= maxRouterSyncBody {
		err = json.NewDecoder(body).Decode(&c)
		if err == nil {
			// Decode stops after one value. Count any remaining bytes before applying changes.
			_, err = io.Copy(io.Discard, body)
		}
	}
	if r.ContentLength > maxRouterSyncBody || errors.As(err, &tooLarge) {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{
			"error": fmt.Sprintf("router sync request body exceeds %d MiB limit", maxRouterSyncBody>>20),
		})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if r.URL.Query().Get("peer") != "3" || c.ID == "" {
		writeJSON(w, http.StatusUpgradeRequired, map[string]string{"error": errRouterPeerUpgrade.Error()})
		return
	}
	done, err := s.claimRouterStages(r.Context(), nodeRouterDir(), c.Commit)
	if err != nil {
		writeJSON(w, routerErrorStatus(err, http.StatusConflict), map[string]any{"error": err.Error()})
		return
	}
	s.routerFilesMu.Lock()
	receipt, err := applyRouterCommit(nodeRouterDir(), c)
	s.routerFilesMu.Unlock()
	done(err == nil)
	if err != nil {
		writeJSON(w, routerErrorStatus(err, http.StatusBadRequest), map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, receipt)
}

// getContextUsage: how full a session's context window is, from its log on
// this computer (the hub asks for Duomu's when Duomu runs here).
func (s *Server) getContextUsage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kind, session := q.Get("kind"), q.Get("session")
	if strings.ContainsAny(session, "/\\*?[") {
		writeJSON(w, 400, map[string]any{"error": "bad session"})
		return
	}
	var window int
	fmt.Sscan(q.Get("window"), &window)
	writeJSON(w, 200, s.contextFor(r.Context(), kind, session, q.Get("pane"), s.expand(q.Get("cwd")), window))
}

func (s *Server) contextFor(ctx context.Context, kind, session, pane, cwd string, window int) ctxUsage {
	if kind == "codex" && session == "" && pane != "" {
		var info struct {
			Agent agentDetail `json:"agent"`
		}
		if err := s.herdr.Call(ctx, "agent.get", map[string]any{"target": pane}, &info); err == nil && deref(info.Agent.Agent) == kind {
			if tr := s.transcriptFor("context:"+pane, pane, info.Agent, map[string]*transcript{}); tr != nil {
				return s.usageFromLaunch(tr.path, tr.format, cwd, window, s.paneLaunch(ctx, pane, kind, ""))
			}
		}
		return ctxUsage{}
	}
	_, u := s.paneContext(ctx, kind, session, pane, cwd, window)
	return u
}

func (s *Server) paneContext(ctx context.Context, kind, session, pane, cwd string, window int) (string, ctxUsage) {
	launch := s.paneLaunch(ctx, pane, kind, session)
	var env map[string]string
	if launch != nil {
		env = launch.env
	}
	root := s.launchConfigRoot(kind, env)
	var path string
	if kind == "agy" && session == "" && pane != "" {
		path, _ = s.agyPaneSession(ctx, pane, cwd, "", "")
	}
	if session != "" {
		path = s.sessionLog(kind, root, session)
	}
	if path == "" {
		return "", ctxUsage{}
	}
	return path, s.usageFromLaunch(path, kind, cwd, window, launch)
}
