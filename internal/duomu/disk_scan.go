package duomu

import (
	"cmp"
	"container/heap"
	"errors"
	"io"
	"io/fs"
	"log"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

const (
	diskScanLimit   = 120 * time.Second
	diskScanTick    = 750 * time.Millisecond
	diskMapSiblings = 8 // keep the largest directories and files separately
	diskErrorPaths  = 16
	diskMapDepth    = 8
	diskMapEntries  = 1800
	diskInodeLimit  = 1 << 18
)

type diskEntry struct {
	Name     string      `json:"name"`
	Path     string      `json:"path,omitempty"`
	Bytes    uint64      `json:"bytes"`
	Modified int64       `json:"modified,omitempty"`
	Dir      bool        `json:"dir,omitempty"`
	Children []diskEntry `json:"children,omitempty"`
}

type diskGroup struct {
	Category string `json:"category"`
	diskEntry
}

type diskReport struct {
	At         time.Time   `json:"at"`
	Elapsed    int64       `json:"elapsed_ms"`
	Home       string      `json:"home"`
	Total      uint64      `json:"total"`
	Used       uint64      `json:"used"`
	Writable   uint64      `json:"writable"`
	Files      int         `json:"files"`
	TimedOut   bool        `json:"timed_out,omitempty"`
	InodeLimit bool        `json:"inode_limit,omitempty"`
	Skipped    int         `json:"skipped,omitempty"`
	Unreadable []string    `json:"unreadable,omitempty"`
	Groups     []diskGroup `json:"groups"`
}

type diskRoot struct {
	path, category string
}

func diskRoots(home string) []diskRoot {
	roots := []diskRoot{{home, "personal"}}
	for _, path := range []string{
		".cache", ".npm", ".local/share/pnpm/store", ".cargo/registry", ".gradle/caches",
		"go/pkg/mod", "Library/Caches", "Library/Developer/Xcode/DerivedData",
	} {
		roots = append(roots, diskRoot{filepath.Join(home, path), "cache"})
	}
	for _, path := range []string{"Library/Application Support", "Library/Containers", ".local/share/containers", ".claude/projects", ".codex/sessions"} {
		roots = append(roots, diskRoot{filepath.Join(home, path), "appdata"})
	}
	roots = append(roots, diskPlatformRoots(home)...)
	return append(roots, diskRoot{filepath.Join(home, "Applications"), "apps"},
		diskRoot{"/Library/Caches", "cache"}, diskRoot{"/var/cache", "cache"})
}

type diskFolder struct {
	diskEntry
	other        diskEntry
	omitted      int
	active       *diskFolder
	forks        []*diskTask
	private      bool
	privateBytes uint64
}

func (d *diskFolder) add(entry diskEntry) {
	d.Bytes += entry.Bytes
	if entry.Bytes == 0 {
		return
	}
	d.Children = append(d.Children, entry)
	count, smallest := 0, -1
	for i, child := range d.Children {
		if child.Dir != entry.Dir {
			continue
		}
		count++
		if smallest < 0 || compareDiskEntries(child, d.Children[smallest]) > 0 {
			smallest = i
		}
	}
	if count > diskMapSiblings {
		d.other.Bytes += d.Children[smallest].Bytes
		d.omitted++
		d.Children = slices.Delete(d.Children, smallest, smallest+1)
	}
}

func (d *diskFolder) entry() diskEntry {
	return d.view(diskMapDepth + 1)
}

func (d *diskFolder) view(depth int) diskEntry {
	out := d.diskEntry
	out.Children = nil
	privateBytes := d.privateBytes
	if d.private {
		out = diskEntry{Bytes: d.Bytes}
		depth = 0
	}
	if depth > 0 {
		out.Children = slices.Clone(d.Children)
	}
	include := func(curr diskEntry, private bool) {
		if curr.Bytes == 0 {
			return
		}
		out.Bytes += curr.Bytes
		if private {
			privateBytes += curr.Bytes
		} else if depth > 0 {
			out.Children = append(out.Children, curr)
		}
	}
	if d.active != nil {
		include(d.active.view(depth-1), d.active.private)
	}
	for _, fork := range d.forks {
		curr, _ := fork.latest()
		include(curr, fork.folder.private)
	}
	if depth > 0 && (d.omitted != 0 || privateBytes != 0) {
		other := d.other
		if privateBytes != 0 {
			other.Bytes += privateBytes
			other.Name = "其他"
		} else {
			other.Name = "其他 " + strconv.Itoa(d.omitted) + " 项"
		}
		out.Children = append(out.Children, other)
	}
	slices.SortFunc(out.Children, compareDiskEntries)
	return out
}

func compareDiskEntries(a, b diskEntry) int {
	if order := cmp.Compare(b.Bytes, a.Bytes); order != 0 {
		return order
	}
	return cmp.Compare(a.Path, b.Path)
}

type diskBranch struct {
	dst      *diskEntry
	children []diskEntry
}

type diskBranches []diskBranch

func (h diskBranches) Len() int { return len(h) }
func (h diskBranches) Less(i, j int) bool {
	return compareDiskEntries(*h[i].dst, *h[j].dst) < 0
}
func (h diskBranches) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *diskBranches) Push(v any)   { *h = append(*h, v.(diskBranch)) }
func (h *diskBranches) Pop() any {
	n := len(*h) - 1
	v := (*h)[n]
	(*h)[n] = diskBranch{}
	*h = (*h)[:n]
	return v
}

func limitDiskEntries(groups []diskGroup) {
	var pending diskBranches
	queue := func(dst *diskEntry) {
		if len(dst.Children) != 0 {
			heap.Push(&pending, diskBranch{dst, dst.Children})
			dst.Children = nil
		}
	}
	for i := range groups {
		queue(&groups[i].diskEntry)
	}
	// Keep a budget for the largest branches across all categories. Each level
	// keeps all of its siblings or stays a leaf with its measured total.
	left := diskMapEntries
	for left > 0 && len(pending) > 0 {
		next := heap.Pop(&pending).(diskBranch)
		if len(next.children) > left {
			continue
		}
		left -= len(next.children)
		next.dst.Children = slices.Clone(next.children)
		for i := range next.dst.Children {
			queue(&next.dst.Children[i])
		}
	}
}

func closeDiskDir(dir io.Closer) {
	if err := dir.Close(); err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		log.Printf("duomu: close disk scan directory: %v", err)
	}
}

func diskChildrenBytes(children []diskEntry) uint64 {
	var total uint64
	for _, child := range children {
		total += child.Bytes
	}
	return total
}
