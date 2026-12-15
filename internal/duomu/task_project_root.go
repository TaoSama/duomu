package duomu

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

type taskProject struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Context string `json:"context,omitempty"`
}

// resolveTaskProject runs on the machine that owns the paths. A Git common
// directory identifies every checkout of the same repository on that machine.
func resolveTaskProject(ctx context.Context, cwd, home, machine string, gitOnly bool) *taskProject {
	dir := expandIn(home, cwd)
	if !filepath.IsAbs(dir) {
		return nil
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil
	}
	if realHome, err := filepath.EvalSymlinks(home); err == nil {
		home = realHome
	}
	if dir == home || filepath.Dir(dir) == dir {
		return nil
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil
	}

	root, key := dir, dir
	git, err := deliveryGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir", "--is-inside-work-tree")
	common, inside := strings.CutSuffix(git, "\ntrue")
	if err == nil && inside && filepath.IsAbs(common) {
		key, err = filepath.EvalSymlinks(common)
		if err != nil {
			return nil
		}
		root = key
		if filepath.Base(key) == ".git" {
			root = filepath.Dir(key)
		}
	} else if gitOnly || ctx.Err() != nil {
		return nil
	}
	if root == home || filepath.Dir(root) == root {
		return nil
	}

	id := sha256Hex([]byte(machine + "\x00" + key))
	parent := filepath.Dir(root)
	label := parent
	if home != "" {
		label = tildeIn(home, parent)
	}
	if label == parent {
		label = filepath.Base(parent) + " · " + id[:8]
	}
	if machine != "" {
		label += " · " + machine
	}
	return &taskProject{ID: id, Name: filepath.Base(root), Context: label}
}
