package duomu

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// standbyTempName is what a snapshot is called while it is received.
var standbyTempName = regexp.MustCompile(`^\.tmp-(pull|snap)-[0-9]+$`)

// removeStandbyLeftovers deletes the unfinished snapshots a standby left when it
// was killed or replaced while receiving. Every hub locks its data folder while
// it runs, so run this before this one does: without another, nobody uses them.
func removeStandbyLeftovers(dataDir string) { removeSwitchLeftovers(dataDir, true) }

func removeSwitchLeftovers(dataDir string, standby bool) {
	unlock, err := acquireOfflineHubExclusiveLock(dataDir)
	if errors.Is(err, errUploadsGCHubActive) {
		err = errors.New("another hub is using this data folder")
	}
	if err != nil {
		log.Printf("ha standby: unfinished snapshots are left alone: %v", err)
		return
	}
	defer unlock()
	dir, err := ensureNoSymlinkSubdir(dataDir, haStandbySubdir)
	if err != nil {
		log.Printf("ha standby: look for unfinished snapshots: %v", err)
		return
	}
	if err := os.RemoveAll(filepath.Join(dir, haLiveDir)); err != nil {
		log.Printf("ha standby: remove the copy for a switch: %v", err)
	}
	if !standby {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Printf("ha standby: look for unfinished snapshots: %v", err)
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".tmp-") {
			continue
		}
		info, err := e.Info()
		if err == nil && (!info.Mode().IsRegular() || !standbyTempName.MatchString(e.Name())) {
			err = errors.New("not a snapshot being received")
		}
		if err == nil {
			err = os.Remove(filepath.Join(dir, e.Name()))
		}
		if err != nil {
			log.Printf("ha standby: %s is left alone: %v", e.Name(), err)
			continue
		}
		log.Printf("ha standby: removed the unfinished snapshot %s (%d bytes)", e.Name(), info.Size())
	}
}
