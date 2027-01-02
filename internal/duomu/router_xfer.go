package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Large files of the router folder travel through the resumable transfers
// that attachments use, into .xfer/ next to router/. They are published by
// the same checked commits as everything else, which then carry only their
// digest, so a partial file is never visible in the folder.
const (
	routerXferPath  = "/api/router/files/xfer/"
	routerXferScope = "router"      // stage of a node
	routerPullScope = "router-pull" // stage of a hub
)

// routerXferMax bounds one file of the folder: 78,639,104 bytes, just what a
// sync could carry before it had chunks. Chunks could carry more, but every
// HA snapshot holds the whole folder in memory several times over.
var routerXferMax int64 = routerPayloadMax // tests lower it

var errRouterFileChanged = errors.New("router file changed during transfer")

// A file of a single chunk has nothing to resume and stays in the batches.
func routerFileChunked(f routerFile) bool { return f.SHA != "" && f.Size > xferChunk }

func routerStageDir(dir, name string) string {
	return filepath.Join(filepath.Dir(dir), ".xfer", name)
}

func (s *Server) routerXfer(w http.ResponseWriter, r *http.Request) {
	if !s.node {
		http.NotFound(w, r)
		return
	}
	stage := routerStageDir(nodeRouterDir(), routerXferScope)
	s.serveXferUpload(w, r, routerXferPath, xferUploadConfig{
		scope:    routerXferScope,
		stageDir: func() (string, error) { return stage, nil },
		limit:    func() int64 { return routerXferMax },
		stillValid: func(ctx context.Context, meta xferSessionMeta) bool {
			part, _ := meta.Result["part"].(string)
			return part != "" && xferPublishedFileValid(ctx, filepath.Join(stage, filepath.Base(part)), meta)
		},
		// It stays staged, still subject to expiry, until a commit names it.
		publish: func(part string, _ xferSessionMeta, sha string) (map[string]any, error) {
			return map[string]any{"part": filepath.Base(part), "sha256": sha}, nil
		},
	})
}

// serveRouterFile streams one large file of the node's folder with ranges.
func (s *Server) serveRouterFile(w http.ResponseWriter, r *http.Request, dir, p, digest string) {
	refuse := func(err error) {
		writeJSON(w, routerErrorStatus(err, http.StatusConflict), map[string]string{"error": err.Error()})
	}
	full, err := routerCheckedPath(dir, p)
	if err != nil {
		refuse(err)
		return
	}
	f, err := os.OpenFile(full, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		refuse(err)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		refuse(err)
		return
	}
	if !fi.Mode().IsRegular() {
		refuse(fmt.Errorf("not a regular router file: %s", p))
		return
	}
	// Stop at the first chunk after an edit: the next sync has the new digest.
	// The hub verifies the whole, so a digest just taken is good enough here.
	now, err := routerEntryDigest(full, p, fi, false)
	if err != nil {
		refuse(err)
		return
	}
	if hashOf(now, true) != digest {
		refuse(fmt.Errorf("%w: %s", errRouterFileChanged, p))
		return
	}
	// The cache fills itself the same way, one full read per file later. Were
	// this digest outdated, the hub's check of the whole file would reject it.
	s.xferHashes.put(fileVersionTag(f, fi), digest)
	s.serveRangeFile(w, r, f, fi, full, p)
}

// claimRouterStages attaches the staged content to the large files of a
// commit and keeps it from expiring until done, which drops what a
// successful commit used.
func (s *Server) claimRouterStages(ctx context.Context, dir string, c routerChanges) (done func(applied bool), err error) {
	type claim struct {
		files map[string]routerFile
		p, id string
	}
	var claims []claim
	for _, files := range []map[string]routerFile{c.Put, c.Replace} {
		for p, f := range files {
			if f.SHA != "" {
				claims = append(claims, claim{files, p, xferSessionID(routerXferScope, xferHubOwner, p, uploadName(p), f.Size, f.SHA)})
			}
		}
	}
	slices.SortFunc(claims, func(a, b claim) int { return strings.Compare(a.id, b.id) })
	stage := routerStageDir(dir, routerXferScope)
	var release []func()
	var used []xferSessionMeta
	done = func(applied bool) {
		if applied {
			for _, meta := range used {
				removeXferSessionFiles(stage, meta, routerXferMax)
			}
		}
		for _, fn := range release {
			fn()
		}
	}
	defer func() {
		if err != nil {
			done(false)
			done = nil
		}
	}()
	for _, c := range claims {
		unlock, err := s.xferUploads.acquire(ctx, stage+"\x00"+c.id)
		if err != nil {
			return done, err
		}
		release = append(release, unlock)
		f := c.files[c.p]
		meta, err := readXferMeta(stage, c.id)
		if err != nil {
			return done, fmt.Errorf("router file %q is not staged: %w", c.p, err)
		}
		part, err := xferSessionPart(stage, meta, routerXferMax)
		if err != nil {
			return done, err
		}
		part.sha = f.SHA
		if !meta.Committed || meta.Size != f.Size {
			return done, fmt.Errorf("router file %q is not staged completely", c.p)
		}
		if err := part.verify(ctx); err != nil {
			if ctx.Err() == nil { // unusable: the next sync sends it again
				removeXferSessionFiles(stage, meta, routerXferMax)
			}
			return done, fmt.Errorf("staged router file %q: %w", c.p, err)
		}
		f.staged = part.path
		c.files[c.p] = f
		used = append(used, meta)
	}
	return done, nil
}

// stageRouterFile sends a large file of the hub's folder to the node, from
// where the last attempt at this same content stopped.
func (sp *Super) stageRouterFile(ctx context.Context, client *http.Client, p string, f routerFile) error {
	full, err := routerCheckedPath(sp.routerDir(), p)
	if err != nil {
		return err
	}
	before, err := routerPollStamp(full)
	if err != nil {
		return err
	}
	if before.size != f.Size {
		return fmt.Errorf("%w: %s", errRouterFileChanged, p)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	do := nodeXferDo(client)
	push := xferPushClient{prefix: routerXferPath, do: func(ctx context.Context, method, path string, body io.Reader, size int64, headers map[string]string) (*http.Response, error) {
		if now, err := routerPollStamp(full); err != nil || now != before {
			err = errors.Join(fmt.Errorf("%w: %s", errRouterFileChanged, p), err)
			cancel(err) // retrying cannot help
			return nil, err
		}
		resp, err := do(ctx, method, path, body, size, headers)
		if err == nil && (resp.StatusCode == http.StatusInsufficientStorage || resp.StatusCode == http.StatusInternalServerError) {
			err = errors.Join(&nodeStatusError{Code: resp.StatusCode, msg: "node: " + resp.Status}, resp.Body.Close())
			cancel(err)
			return nil, err
		}
		return resp, err
	}}
	if _, err = push.pushFile(ctx, full, p, p, f.SHA); err != nil && context.Cause(ctx) != nil {
		return context.Cause(ctx)
	}
	return err
}

// pullRouterFile brings a large file of the node's folder into the hub's
// staging area. release ends its protection from expiry.
func (sp *Super) pullRouterFile(ctx context.Context, peer routerPeer, p string, f routerFile) (_ routerFile, release func(), err error) {
	stage := routerStageDir(sp.routerDir(), routerPullScope)
	rawURL := "http://node" + routerPeerURL + "&raw=1&file=" + url.QueryEscape(p) + "&sha=" + url.QueryEscape(f.SHA)
	part, _, sha, unlock, err := sp.s.xferUploads.pullHeld(ctx, peer.client, xferPullSource{url: rawURL}, stage, peer.machine, routerXferMax)
	if err == nil && sha != f.SHA {
		dropXferPull(part)
		unlock()
		err = errRouterFileChanged
	}
	if err != nil {
		return f, nil, fmt.Errorf("router file %q from node: %w", p, err)
	}
	f.staged = part
	return f, func() {
		if _, err := os.Lstat(part); errors.Is(err, os.ErrNotExist) { // published
			dropXferPull(part)
		}
		unlock()
	}, nil
}

// placeRouterFile publishes f at full through commit, which sees complete,
// synced content in a temporary file. Staged content first leaves the name
// that a transfer resumes: commit may link it, and a later resume must not
// write to the published file. A crash leaves it to the staging cleanup.
func placeRouterFile(full string, f routerFile, commit func(tmp, dest string) error) error {
	if f.staged == "" {
		return writeAtomicFile(full, f.Data, 0600, commit)
	}
	tmp := filepath.Join(filepath.Dir(f.staged), xferTmpPrefix+filepath.Base(f.staged))
	if err := os.Rename(f.staged, tmp); err != nil {
		return err
	}
	err := commit(tmp, full)
	if errors.Is(err, unix.EXDEV) { // router/ is a volume of its own
		var src *os.File
		if src, err = os.Open(tmp); err == nil {
			err = errors.Join(writeAtomicReader(full, src, 0600, commit), src.Close())
		}
	}
	if err != nil {
		return errors.Join(err, os.Rename(tmp, f.staged))
	}
	if err = os.Remove(tmp); errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return err
}

// routerScanHashes remembers the digests of large files between scans, so an
// idle sync does not read them again. The identity includes the inode.
var routerScanHashes = struct {
	sync.Mutex
	sha map[uploadStamp]routerScanHash
}{sha: map[uploadStamp]routerScanHash{}}

const routerScanHashCap = 4096

type routerScanHash struct {
	sha string
	// Hashed long enough after the last write that no other write can hide
	// behind the same timestamp.
	settled bool
}

func scanRouterEntry(full, rel string, fi os.FileInfo) (routerFile, error) {
	return routerEntryDigest(full, rel, fi, true)
}

func routerEntryDigest(full, rel string, fi os.FileInfo, needSettled bool) (routerFile, error) {
	if fi.Size() <= maxRouterFile {
		return readRouterEntry(full, rel, fi)
	}
	stamp, err := routerPollStamp(full)
	if err != nil {
		return routerFile{}, err
	}
	routerScanHashes.Lock()
	known := routerScanHashes.sha[stamp]
	routerScanHashes.Unlock()
	if known.sha != "" && (known.settled || !needSettled) && stamp.size == fi.Size() {
		return routerFile{Mod: fi.ModTime(), Size: stamp.size, SHA: known.sha}, nil
	}
	settledNow := routerStampSettled(stamp)
	f, err := readRouterEntry(full, rel, fi)
	if err != nil || f.SHA == "" {
		return f, err
	}
	after, err := routerPollStamp(full)
	if err != nil {
		return routerFile{}, err
	}
	if after == stamp {
		routerScanHashes.Lock()
		if len(routerScanHashes.sha) >= routerScanHashCap {
			clear(routerScanHashes.sha)
		}
		routerScanHashes.sha[stamp] = routerScanHash{f.SHA, settledNow}
		routerScanHashes.Unlock()
	}
	return f, nil
}

// A sync first exchanges everything but the large files, so that they never
// hold the notes up. Removals wait for a large file going the same way: it
// may be the new place of what is removed.
func splitRouterPhases(push, pull routerChanges, local, remote map[string]routerFile) [][2]routerChanges {
	large := func(p string) bool { return routerFileChunked(local[p]) || routerFileChunked(remote[p]) }
	split := func(c routerChanges) (first, last routerChanges) {
		first = routerChanges{Put: map[string]routerFile{}, Replace: c.Replace, DelIfHash: c.DelIfHash}
		last.Put = map[string]routerFile{}
		for p, f := range c.Put {
			if large(p) {
				last.Put[p] = f
			} else {
				first.Put[p] = f
			}
		}
		for _, p := range c.Del {
			if len(last.Put) > 0 && !isRemoteGeminiRulePath(p) {
				last.Del = append(last.Del, p)
			} else {
				first.Del = append(first.Del, p)
			}
		}
		return first, last
	}
	push1, push2 := split(push)
	pull1, pull2 := split(pull)
	return [][2]routerChanges{{push1, pull1}, {push2, pull2}}
}

// holdOversizeRouterFiles leaves files above the transfer limit alone on
// both sides and says so once per file, computer and excess.
func (sp *Super) holdOversizeRouterFiles(machine string, local, remote map[string]routerFile) {
	line := map[string]string{}
	for _, side := range []struct {
		name  string
		files map[string]routerFile
	}{{hubLabel, local}, {sp.machineLabel(machine), remote}} {
		for p, f := range side.files {
			if f.Size > routerXferMax {
				f.Big = true
				side.files[p] = f
				line[side.name+"\x00"+p] = fmt.Sprintf("- %s 上的 router/%s（%d MB）", side.name, p, roundMiB(f.Size))
			}
		}
	}
	over := slices.Sorted(maps.Keys(line))
	raw, err := json.Marshal(over)
	if err != nil {
		log.Printf("router oversize files: %v", err)
		return
	}
	rs := &sp.rsync
	rs.mu.Lock()
	same := rs.oversize == machine+string(raw)
	rs.oversize = machine + string(raw)
	rs.mu.Unlock()
	if same {
		return
	}
	key := "router_oversize:" + machine
	saved, err := kbKVString(sp.db, key)
	if err != nil {
		log.Printf("router oversize files: %v", err)
		return
	}
	if cmp.Or(saved, "null") == string(raw) {
		return
	}
	var told []string
	if err := json.Unmarshal([]byte(cmp.Or(saved, "null")), &told); err != nil {
		log.Printf("router oversize files: %v", err)
	}
	var lines []string
	for _, id := range over {
		if !slices.Contains(told, id) {
			lines = append(lines, line[id])
		}
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if len(lines) > 0 {
		sp.addEntryLocked("event", mainThread, fmt.Sprintf("目录同步跳过了 %d 份超过 %d MB 的文件，两边都保持原样：\n%s",
			len(lines), roundMiB(routerXferMax), routerNoticeList(lines)), "", "info")
	}
	if err := sp.saveStateDeltaLocked(sp.st, map[string]string{key: string(raw)}); err != nil {
		log.Printf("router oversize files: %v", err)
	}
}

func roundMiB(n int64) int64 { return (n + 1<<19) >> 20 }

const (
	routerFullRetry  = 10 * time.Minute
	routerIOFailures = 3 // syncs in a row before the human hears of it
)

type routerBackgroundSync struct{}

var errRouterSyncHeld = errors.New("router sync waits for disk space")

func routerErrorStatus(err error, status int) int {
	switch {
	case isDiskFull(err):
		return http.StatusInsufficientStorage
	case errors.Is(err, os.ErrNotExist), errors.Is(err, os.ErrExist): // the folder changed
	case isFileError(err):
		return http.StatusInternalServerError
	}
	return status
}

// heldPhase keeps background syncs from filling a full disk again and again.
// Without room for the large files the notes still go back and forth.
func (rs *routerSync) heldPhase(ctx context.Context, phase int) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if ctx.Value(routerBackgroundSync{}) != nil && time.Now().Before(rs.fullFor[phase]) {
		return errRouterSyncHeld
	}
	return nil
}

// routerPhaseFailed holds a phase whose files do not fit and says which
// computer is out of space.
func (sp *Super) routerPhaseFailed(machine string, phase int, err error) error {
	var full string
	var status *nodeStatusError
	switch {
	case errors.As(err, &status) && status.Code == http.StatusInsufficientStorage:
		full = sp.machineLabel(machine)
	case isDiskFull(err), errors.Is(err, errXferQuotaExceeded):
		full = hubLabel
	default:
		return err
	}
	rs := &sp.rsync
	rs.mu.Lock()
	rs.fullFor[phase] = time.Now().Add(routerFullRetry)
	rs.mu.Unlock()
	what := "目录同步已暂停"
	if phase > 0 {
		what = fmt.Sprintf("超过 %d MB 的文件暂停同步，其余文件照常", xferChunk>>20)
	}
	return errors.Join(err, sp.setRouterStorage(machine, fmt.Sprintf("full %d %s", phase, full),
		fmt.Sprintf("%s 的磁盘空间不足，%s。请清理这台电脑，之后每 %d 分钟自动再试。", full, what, int(routerFullRetry.Minutes()))))
}

// routerSyncDone takes the storage notice back after a sync that went
// through, and gives one when a computer keeps failing to read or write.
func (sp *Super) routerSyncDone(machine string, err error) error {
	rs := &sp.rsync
	if err == nil {
		rs.mu.Lock()
		rs.fullFor, rs.ioOn, rs.ioFails = [2]time.Time{}, "", 0
		rs.mu.Unlock()
		if err := sp.setRouterStorage(machine, "", ""); err != nil {
			log.Printf("router storage notice: %v", err)
		}
		return nil
	}
	var on string
	var status *nodeStatusError
	switch {
	case errors.As(err, &status) && status.Code == http.StatusInternalServerError:
		on = sp.machineLabel(machine)
	case routerErrorStatus(err, 0) == http.StatusInternalServerError:
		on = hubLabel
	default: // says nothing about the disk, so the count stays
		return err
	}
	rs.mu.Lock()
	if rs.ioOn != on {
		rs.ioOn, rs.ioFails = on, 0
	}
	rs.ioFails++
	fails := rs.ioFails
	rs.mu.Unlock()
	if fails < routerIOFailures {
		return err
	}
	return errors.Join(err, sp.setRouterStorage(machine, "io "+on,
		fmt.Sprintf("%s 读写文件出错，目录同步连续 %d 次没有完成。请检查这台电脑的磁盘和目录权限，恢复后会自动继续。", on, routerIOFailures)))
}

// routerStorageNotice is the one notice about storage that the human sees.
type routerStorageNotice struct {
	Machine string `json:"machine"` // the one that Duomu was on
	Said    string `json:"said"`
	Entry   string `json:"entry"`
	saved   bool
}

const routerStorageKey = "router_storage"

// setRouterStorage replaces the notice, or takes it back for an empty said.
// Only the computer that Duomu is on has one.
func (sp *Super) setRouterStorage(machine, said, text string) error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if said != "" && sp.routerLaunchLocked().Machine != machine {
		return nil
	}
	return sp.setRouterStorageLocked(machine, said, text)
}

// endRouterStorageLocked takes back a notice from before Duomu was on machine.
func (sp *Super) endRouterStorageLocked(machine string) error {
	told, err := sp.routerStorageLocked()
	if err != nil || told.Said == "" || told.Machine == machine {
		return err
	}
	return sp.setRouterStorageLocked(machine, "", "")
}

func (sp *Super) routerStorageLocked() (*routerStorageNotice, error) {
	if sp.rsync.notice == nil {
		told := &routerStorageNotice{saved: true}
		if sp.db == nil {
			return told, nil
		}
		raw, err := kbKVString(sp.db, routerStorageKey)
		if err != nil {
			return nil, err
		}
		if raw != "" {
			if err := json.Unmarshal([]byte(raw), told); err != nil {
				return nil, err
			}
		}
		sp.rsync.notice = told
	}
	return sp.rsync.notice, nil
}

func (sp *Super) setRouterStorageLocked(machine, said, text string) error {
	told, err := sp.routerStorageLocked()
	if err != nil || sp.db == nil {
		return err
	}
	if told.Said != said {
		if err := sp.removeNoticeLocked(told.Entry); err != nil {
			return err
		}
		told = &routerStorageNotice{Machine: machine, Said: said}
		if said != "" {
			told.Entry = sp.addEntryLocked("event", mainThread, text, "", "error").ID
		}
		sp.rsync.notice = told
	}
	if told.saved {
		return nil
	}
	// A full disk here may refuse this. The next sync tries again.
	raw, err := json.Marshal(told)
	if err != nil {
		return err
	}
	if err := sp.saveStateDeltaLocked(sp.st, map[string]string{routerStorageKey: string(raw)}); err != nil {
		return err
	}
	told.saved = true
	return nil
}

func (sp *Super) removeNoticeLocked(id string) error {
	if id == "" {
		return nil
	}
	e, idx, err := sp.lookupEntryLocked(id)
	if err != nil || e == nil || e.Removed {
		return err
	}
	row := *e
	row.Removed = true
	if idx < 0 { // no longer in memory
		return sp.saveDeliveryStateLocked(nil, nil, nil, &row)
	}
	sp.st.Entries[idx] = &row
	sp.changed()
	return nil
}

// noteRouterConflicts tells the human where both versions are. A sync that
// is interrupted afterwards finds the same conflicts again.
func (sp *Super) noteRouterConflicts(lines []string) {
	if len(lines) == 0 {
		return
	}
	slices.Sort(lines)
	text := fmt.Sprintf("目录同步发现 %d 份文件在两台电脑上改得不一样，两份都留着，需要合并：\n%s", len(lines), routerNoticeList(lines))
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, e := range sp.st.Entries {
		if e.Role == "event" && e.Text == text {
			return
		}
	}
	sp.addEntryLocked("event", mainThread, text, "", "info")
	if err := sp.saveStateDeltaLocked(sp.st, nil); err != nil {
		log.Printf("router conflict notice: %v", err)
	}
}

const (
	hubLabel           = "主服"
	routerNoticeListed = 10
)

func routerNoticeList(lines []string) string {
	if more := len(lines) - routerNoticeListed; more > 0 {
		lines = append(slices.Clone(lines[:routerNoticeListed]), fmt.Sprintf("- 另有 %d 份", more))
	}
	return strings.Join(lines, "\n")
}
