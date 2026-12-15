package duomu

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
)

const (
	taskFileBudget = 1 << 10
	noteFileBudget = 8 << 10
)

func (sp *Super) memoryBudgetAudit() string {
	var b strings.Builder
	fmt.Fprintf(&b, "up front %d/%d bytes, recent messages %d bytes", sp.upFrontSize(), upFrontBudget, sp.messagesSize())
	if sp.hasGeneratedTaskIndex(taskIndexPath) {
		path := filepath.Join(sp.memDir(), taskIndexPath)
		if fi, err := os.Stat(path); err == nil {
			fmt.Fprintf(&b, ", task index %d bytes", fi.Size())
		} else if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("audit task index: %v", err)
		}
	}
	for _, group := range []struct {
		dir    string
		budget int64
	}{{"tasks", taskFileBudget}, {"notes", noteFileBudget}} {
		dir := filepath.Join(sp.memDir(), group.dir)
		files, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				log.Printf("audit memory %s: %v", group.dir, err)
			}
			continue
		}
		for _, file := range files {
			if !file.Type().IsRegular() || !strings.HasSuffix(file.Name(), ".md") ||
				file.Name() == "index.md" && (group.dir == "notes" || sp.hasGeneratedTaskIndex(filepath.Join("tasks", file.Name()))) {
				continue
			}
			info, err := file.Info()
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					log.Printf("audit memory file: %v", err)
				}
				continue
			}
			if info.Size() > group.budget {
				fmt.Fprintf(&b, ", oversized %q %d/%d bytes", group.dir+"/"+file.Name(), info.Size(), group.budget)
			}
		}
	}
	return b.String()
}
