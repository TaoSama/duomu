package duomu

import (
	"errors"
	"os"
	"path/filepath"
)

var errRouterDirNotFound = errors.New("ROUTER.md not found; run this command from the Router working directory or a subdirectory")

func currentRouterDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	for {
		info, err := os.Stat(filepath.Join(dir, "ROUTER.md"))
		if err == nil && info.Mode().IsRegular() {
			return dir, nil
		}
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errRouterDirNotFound
		}
		dir = parent
	}
}
