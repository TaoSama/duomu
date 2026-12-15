package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const workerDirPath = "/api/node/worker-dir"

type workerDirRequest struct {
	Path string `json:"path"`
}

func (s *Server) ensureWorkerDirOn(m *Machine, p string) (string, error) {
	if strings.ContainsRune(p, 0) {
		return "", launchError("configuration", errors.New("工作目录路径无效"))
	}
	if m.Local {
		dir, err := ensureWorkerDir(m.Home, p)
		if err != nil {
			return "", launchError("configuration", err)
		}
		return dir, nil
	}
	dir, err := s.resolveDirOn(m, p)
	if !errors.Is(err, errDirectoryNotFound) {
		return dir, err
	}
	client, err := s.herdr.Client(m.ID)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out workerDirRequest
	err = nodeJSONWithStatusError(ctx, client, http.MethodPost, workerDirPath,
		workerDirRequest{Path: s.rehomeFromFleet(m, p)}, &out, func(resp *http.Response) error {
			msg := resp.Status
			if resp.StatusCode == http.StatusBadRequest {
				var result struct{ Error string }
				if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
					return err
				}
				msg = result.Error
			}
			return &nodeStatusError{Code: resp.StatusCode, msg: msg}
		})
	var status *nodeStatusError
	switch {
	case errors.As(err, &status) && status.Code == http.StatusNotFound:
		return "", launchError("configuration", fmt.Errorf("%s 的 node 需要升级才能自动创建工作目录", m.Name))
	case errors.As(err, &status) && status.Code == http.StatusBadRequest:
		return "", launchError("configuration", fmt.Errorf("在 %s 准备工作目录：%w", m.Name, err))
	case err != nil:
		return "", fmt.Errorf("在 %s 准备工作目录：%w", m.Name, err)
	case out.Path == "":
		return "", fmt.Errorf("%s 未返回工作目录", m.Name)
	}
	return out.Path, nil
}

func (s *Server) nodeEnsureWorkerDir(w http.ResponseWriter, r *http.Request) {
	var in workerDirRequest
	if !decode(w, r, &in) {
		return
	}
	dir, err := ensureWorkerDir(s.home, in.Path)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, workerDirRequest{Path: dir})
}

func ensureWorkerDir(home, p string) (string, error) {
	candidates := launchDirCandidates(home, p)
	for _, dir := range candidates {
		if !filepath.IsAbs(dir) || strings.ContainsRune(dir, 0) {
			return "", fmt.Errorf("工作目录路径无效：%q", dir)
		}
	}
	dir, err := findLaunchDir(candidates)
	if err != nil || dir != "" {
		return dir, err
	}
	dir = candidates[len(candidates)-1]
	if err := createWorkerDir(home, dir); err != nil {
		return "", fmt.Errorf("无法创建工作目录 %q：%w", dir, err)
	}
	return launchDir(home, dir)
}

// Resolve the nearest existing ancestor before comparing it with home: home
// itself can be an alias. Root keeps creation inside home if a path changes.
func createWorkerDir(home, dir string) error {
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		return err
	}
	parent := dir
	for {
		real, err := filepath.EvalSymlinks(parent)
		if err == nil {
			suffix, err := filepath.Rel(parent, dir)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(home, filepath.Join(real, suffix))
			if err != nil {
				return err
			}
			if !filepath.IsLocal(rel) {
				return errors.New("只能在目标电脑的主目录内自动创建工作目录")
			}
			root, err := os.OpenRoot(home)
			if err != nil {
				return err
			}
			defer root.Close()
			return root.MkdirAll(rel, 0o755)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		// Do not walk past a dangling symlink and create at its target.
		if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			return fmt.Errorf("无法解析路径 %q", parent)
		}
		parent = filepath.Dir(parent)
	}
}
