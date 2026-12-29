//go:build !darwin

package duomu

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/fsnotify/fsnotify"
)

type routerDeleteBackend = fsnotify.Watcher

func newRouterDeleteBackend(dir string) (*routerDeleteBackend, error) {
	w, err := fsnotify.NewBufferedWatcher(256)
	if err != nil {
		return nil, err
	}
	// Linux delays IN_DELETE_SELF until the last open directory pin is
	// closed. Observe the root name in its parent so we can release it.
	if err := w.Add(filepath.Dir(dir)); err != nil {
		return nil, errors.Join(err, w.Close())
	}
	return w, nil
}

func addRouterDeleteWatch(w *routerDeleteBackend, dir *os.File) error {
	return w.Add(dir.Name())
}

func rememberRouterDeleteEntry(_ *routerDeleteBackend, _ *os.File, _ string) {}
