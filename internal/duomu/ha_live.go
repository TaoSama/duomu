package duomu

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Copying the database takes most of the time of a switch. So the hub that is to
// write next gets a copy while the other one still takes writes. Once that has
// stopped, only the log of what was written since is left to send.
//
// The copy is made while pages change under it. A read transaction keeps SQLite
// from starting its log over until the switch is done, so every page that changed
// has its last version in the log, and copy and log together are the database.
const (
	haLivePath        = "/api/ha/sync/live"         // on the hub that writes
	haLivePreparePath = "/api/ha/sync/live/prepare" // on the standby, for a switch to it
	haLiveLeasePath   = haLivePath + "/lease"
	haLiveFinishPath  = "/api/ha/sync/live/finish"

	haLiveDir = "live" // in haStandbySubdir

	haLiveIDHeader     = "X-Duomu-HA-Live-ID"
	haLiveSizeHeader   = "X-Duomu-HA-Live-Log-Size"
	haLiveFramesHeader = "X-Duomu-HA-Live-Log-Frames"
	haLiveRouterHeader = "X-Duomu-HA-Live-Router"

	haLiveMaxLog     = 128 << 20 // it is read into memory
	haLiveSmallLog   = 1 << 20   // no need to get closer before the writes stop
	haLiveMaxRounds  = 4
	haLiveKeep       = 5 * time.Minute // a switch that stopped half way leaves it
	haLiveSignOfLife = 10 * time.Second
)

var errHALiveChanged = errors.New("the log is not the one that was copied before")

// haLiveCopy is on the hub that is to write next.
type haLiveCopy struct {
	peer, token string
	id, path    string
	log         []byte // what is in the copy already
	stop        *time.Timer
}

// haChecked is a database that this process has just checked itself, so there is
// no need to read it all again while nobody can write.
type haChecked struct {
	path       string
	stamp      uploadStamp
	at         time.Time
	disposable bool // it can be moved instead of copied
}

const haCheckedValid = time.Minute

func (m *haManager) justChecked(path string) (haChecked, bool) {
	m.mu.RLock()
	c := m.checked
	m.mu.RUnlock()
	stamp, err := statLocalRegularFile(path)
	return c, err == nil && c.path == path && c.stamp == stamp && time.Since(c.at) < haCheckedValid
}

func (m *haManager) setChecked(path string, disposable bool) error {
	stamp, err := statLocalRegularFile(path)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.checked = haChecked{path, stamp, time.Now(), disposable}
	m.mu.Unlock()
	return nil
}

func (c *haLiveCopy) get(ctx context.Context, client *http.Client, q url.Values) (http.Header, io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.peer+haLivePath+"?"+q.Encode(), nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set(haPeerTokenHeader, c.token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, nil, readPeerError(resp, "the copy of the database")
	}
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return resp.Header, nil, errors.Join(err, resp.Body.Close())
	}
	return resp.Header, &liveBody{io.LimitReader(gz, haMaxSnapshotBytes+1), gz, resp.Body}, nil
}

// getLog gets the log and leaves it in c.log. The last one has the Router folder.
func (c *haLiveCopy) getLog(ctx context.Context, client *http.Client, q url.Values) (h http.Header, frames int, tree []byte, err error) {
	h, frames, tree, err = c.fetchLog(ctx, client, q)
	if errors.Is(err, errHALiveChanged) && len(c.log) > 0 {
		c.log = nil
		return c.fetchLog(ctx, client, q)
	}
	return
}

func (c *haLiveCopy) fetchLog(ctx context.Context, client *http.Client, q url.Values) (h http.Header, frames int, tree []byte, err error) {
	q.Set("id", c.id)
	q.Set("from", strconv.Itoa(len(c.log)))
	h, body, err := c.get(ctx, client, q)
	if err != nil {
		return nil, 0, nil, err
	}
	defer body.Close()
	size, err := strconv.Atoi(h.Get(haLiveSizeHeader))
	if err != nil || size < 0 || size > haLiveMaxLog {
		return nil, 0, nil, fmt.Errorf("unclear size of the log: %q", h.Get(haLiveSizeHeader))
	}
	if frames, err = strconv.Atoi(h.Get(haLiveFramesHeader)); err != nil {
		return nil, 0, nil, fmt.Errorf("unclear length of the log: %w", err)
	}
	part := make([]byte, size)
	if _, err := io.ReadFull(body, part); err != nil {
		return nil, 0, nil, fmt.Errorf("the log came incomplete: %w", err)
	}
	if tree, err = io.ReadAll(body); err != nil {
		return nil, 0, nil, fmt.Errorf("the Router folder came incomplete: %w", err)
	}
	for _, all := range [][]byte{append(c.log[:len(c.log):len(c.log)], part...), part} { // the second if it was sent from the start
		if uploadDigest(all) == h.Get("X-Duomu-HA-SHA256") {
			c.log = all
			return h, frames, tree, nil
		}
	}
	return nil, 0, nil, errHALiveChanged
}

// catchUp gets the log while the peer writes on, until little is left for the time
// without writes.
func (c *haLiveCopy) catchUp(ctx context.Context, client *http.Client, sum string) (frames int, err error) {
	for range haLiveMaxRounds {
		had := len(c.log)
		if _, frames, _, err = c.getLog(ctx, client, url.Values{"sum": {sum}}); err != nil || len(c.log)-had < haLiveSmallLog {
			break
		}
	}
	return frames, err
}

// applyLog has SQLite put the log into the copy. That can be done again with a
// longer log, which has all of the shorter one.
func (c *haLiveCopy) applyLog(ctx context.Context, frames int) (err error) {
	if len(c.log) == 0 && frames == 0 {
		return ctx.Err()
	}
	if err := removeIfThere(c.path + "-shm"); err != nil {
		return err
	}
	if err := os.WriteFile(c.path+"-wal", c.log, 0o600); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", c.path)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	defer func() { err = errors.Join(err, db.Close()) }()
	for _, mode := range []string{"FULL", "TRUNCATE"} {
		res, err := walCheckpoint(db, mode)
		if err != nil {
			return err
		}
		if res.Busy != 0 || mode == "FULL" && (res.Log < frames || res.Checkpointed != res.Log) {
			return fmt.Errorf("the log has %d changes, %d were expected, %d were applied", res.Log, frames, res.Checkpointed)
		}
	}
	return ctx.Err()
}

// prepareLive gets a checked copy while the peer takes writes.
func (m *haManager) prepareLive(ctx context.Context, peer, token string) error {
	return m.prepareLiveCopy(ctx, &haLiveCopy{peer: peer, token: token})
}

func (m *haManager) prepareLiveCopy(ctx context.Context, c *haLiveCopy) (err error) {
	if !m.liveReceiveMu.TryLock() {
		return errHASwitchBusy
	}
	defer m.liveReceiveMu.Unlock()
	dir, err := m.liveCopyDir()
	if err != nil {
		return err
	}
	c.path = filepath.Join(dir, "herd.db")
	defer func() {
		if err != nil {
			err = errors.Join(err, m.disposeCopy(c))
		}
	}()
	client := m.transferClient()
	h, body, err := c.get(ctx, client, url.Values{})
	c.id = h.Get(haLiveIDHeader)
	if isPeerTooOld(err) {
		return errHALiveUnsupported
	}
	if err != nil {
		return err
	}
	defer body.Close()
	if c.id == "" {
		return errors.New("missing live copy ID")
	}
	if m.Role() == "standby" {
		if err := m.takesDataFrom(h.Get(haPrimaryHeader)); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(c.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	sum := sha256.New()
	written, err := io.Copy(io.MultiWriter(f, sum), body)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if written > haMaxSnapshotBytes {
		return errors.New("HA payload exceeds limit")
	}
	stopRenewing := m.renewWhilePreparing(ctx, c)
	defer stopRenewing()
	copied := hex.EncodeToString(sum.Sum(nil))
	frames, err := c.catchUp(ctx, client, copied)
	if err != nil {
		return err
	}
	if err := c.applyLog(ctx, frames); err != nil {
		return err
	}
	if err := verifySQLiteQuickCheck(ctx, c.path); err != nil {
		return err
	}
	if err := m.pullUploadsEarly(ctx, c.peer, c.token); err != nil {
		return err
	}
	if _, err := c.catchUp(ctx, client, copied); err != nil {
		return err
	}
	m.preCheckpointLocalDB(ctx)
	m.installLiveCopy(c)
	return nil
}

// preCheckpointLocalDB runs a best-effort non-blocking PASSIVE checkpoint on
// this Hub's local herd.db before writes stop on the peer, so the final
// TRUNCATE checkpoint during DB swap has minimal dirty WAL/pages left to flush.
func (m *haManager) preCheckpointLocalDB(ctx context.Context) {
	if m == nil {
		return
	}
	var db *sql.DB
	if m.srv != nil {
		if sup := m.srv.currentSuper(); sup != nil {
			if !sup.searchBackfillIdle() {
				return
			}
			db = sup.db
		}
	}
	if db == nil {
		m.mu.RLock()
		db = m.db
		m.mu.RUnlock()
	}
	if db == nil {
		return
	}
	preCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, _ = walCheckpointCtx(preCtx, db, "PASSIVE")
}

// finishLive adds what was written since prepareLive, after the peer has stopped.
// What it returns is checked, and as good as a whole snapshot.
func (m *haManager) finishLive(ctx context.Context, watch *haStopwatch) (out pulledSnapshotFile, err error) {
	if !m.liveReceiveMu.TryLock() {
		return out, errHASwitchBusy
	}
	defer m.liveReceiveMu.Unlock()
	c := m.takeLiveCopy(nil)
	if c == nil {
		return out, errors.New("there is no copy of the database for the switch")
	}
	defer func() { err = errors.Join(err, m.disposeCopy(c)) }()
	client := m.transferClient()
	h, frames, tree, err := c.getLog(ctx, client, url.Values{"final": {"1"}})
	if err != nil {
		return out, err
	}
	out.Epoch, _ = strconv.ParseUint(h.Get("X-Duomu-HA-Epoch"), 10, 64)
	out.Seq, _ = strconv.ParseUint(h.Get("X-Duomu-HA-Seq"), 10, 64)
	out.From = h.Get(haPrimaryHeader)
	router := haRouterSnapshot{data: tree}
	if err := json.Unmarshal([]byte(h.Get(haLiveRouterHeader)), &router.status); err != nil {
		return out, fmt.Errorf("unclear Router folder: %w", err)
	}
	watch.lap("transfer", ownStep("build", h))
	if err := c.applyLog(ctx, frames); err != nil {
		return out, err
	}
	if err := sealLive(ctx, c.path, router); err != nil {
		return out, err
	}
	// The Router folder is kept next to the snapshot, so it has to be in its place.
	parent, err := ensureNoSymlinkSubdir(m.dataDir, haStandbySubdir)
	if err != nil {
		return out, err
	}
	f, err := os.CreateTemp(parent, ".tmp-pull-*")
	if err != nil {
		return out, err
	}
	out.FilePath = f.Name()
	defer func() {
		if err != nil {
			err = errors.Join(err, removeIfThere(out.FilePath))
		}
	}()
	if err := errors.Join(f.Close(), os.Rename(c.path, out.FilePath)); err != nil {
		return out, err
	}
	standby := m.Role() == "standby"
	if standby { // its snapshots go by the checksum
		if out.SHA256, _, err = hashLocalRegularFile(out.FilePath); err != nil {
			return out, err
		}
	}
	fi, err := os.Stat(out.FilePath)
	if err != nil {
		return out, err
	}
	out.SizeBytes = fi.Size()
	if err := m.setChecked(out.FilePath, !standby); err != nil {
		return out, err
	}
	watch.lap("apply")
	return out, nil
}

// sealLive leaves one file without a log, like a whole snapshot.
func sealLive(ctx context.Context, path string, router haRouterSnapshot) (err error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	var mode string
	err = db.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&mode)
	if err == nil && mode != "delete" {
		err = fmt.Errorf("the log could not be closed, the mode is %s", mode)
	}
	if err := errors.Join(err, db.Close()); err != nil {
		return err
	}
	return router.seal(ctx, path)
}

func (s *Server) haPeerLivePrepare(w http.ResponseWriter, r *http.Request) {
	m := s.ensureHA()
	answerLive(w, func() (haLiveAnswer, error) {
		primary, err := m.liveFromPrimary(r)
		if err != nil {
			return haLiveAnswer{}, err
		}
		c := &haLiveCopy{peer: primary, token: m.PeerToken()}
		if err := m.prepareLiveCopy(r.Context(), c); err != nil {
			return haLiveAnswer{}, err
		}
		return haLiveAnswer{SourceID: c.id}, nil
	})
}

// haLiveAnswer comes with status 200, whatever the result.
type haLiveAnswer struct {
	SourceID string         `json:"source_id,omitempty"`
	Error    string         `json:"error,omitempty"`
	SHA256   string         `json:"sha256,omitempty"`
	Seq      uint64         `json:"seq,omitempty"`
	Steps    []HASwitchStep `json:"steps,omitempty"`
}

// answerLive sends spaces until there is a result, since a gateway in between
// gives up on a hub that is silent for a minute.
func answerLive(w http.ResponseWriter, do func() (haLiveAnswer, error)) {
	answerSwitch(w, func() any {
		out, err := do()
		if err != nil {
			return haLiveAnswer{Error: err.Error()}
		}
		return out
	})
}

func answerSwitch(w http.ResponseWriter, do func() any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Accel-Buffering", "no")
	done := make(chan any, 1)
	go func() { done <- do() }()
	alive := time.NewTicker(haLiveSignOfLife)
	defer alive.Stop()
	for {
		select {
		case out := <-done:
			if err := json.NewEncoder(w).Encode(out); err != nil {
				log.Printf("ha: answer for a switch: %v", err)
			}
			return
		case <-alive.C:
			_, err := io.WriteString(w, " ")
			if err = errors.Join(err, http.NewResponseController(w).Flush()); err != nil {
				log.Printf("ha: keep the line for a switch: %v", err)
			}
		}
	}
}

func (m *haManager) liveFromPrimary(r *http.Request) (primary string, err error) {
	if m.Role() != "standby" {
		return "", errHANotStandby
	}
	if err := m.takesDataFrom(r.Header.Get(haPrimaryHeader)); err != nil {
		return "", err
	}
	return m.normalizeRemoteHAURL(m.opts.PrimaryURL)
}

func (s *Server) haPeerLiveFinish(w http.ResponseWriter, r *http.Request) {
	m := s.ensureHA()
	answerLive(w, func() (haLiveAnswer, error) {
		primary, err := m.liveFromPrimary(r)
		if err != nil {
			return haLiveAnswer{}, err
		}
		return m.finishLiveFrom(r.Context(), primary)
	})
}

func (m *haManager) finishLiveFrom(ctx context.Context, primary string) (out haLiveAnswer, err error) {
	var watch haStopwatch
	watch.start()
	snap, err := m.finishLive(ctx, &watch)
	if err != nil {
		return out, err
	}
	defer func() {
		if err := removeIfThere(snap.FilePath); err != nil {
			log.Printf("ha: remove the copy for a switch: %v", err)
		}
	}()
	if err := m.commitStagedSyncSnapshot(ctx, snap.From, filepath.Dir(snap.FilePath), snap.FilePath, snap.Epoch, snap.Seq, snap.SHA256, snap.SizeBytes); err != nil {
		return out, err
	}
	m.mu.RLock()
	path := m.standbySnapPath
	m.mu.RUnlock()
	stamp, err := statLocalRegularFile(path)
	if err != nil {
		return out, err
	}
	watch.lap("commit")
	if err := m.pullUploads(ctx, primary, m.PeerToken(), path); err != nil {
		return out, err
	}
	// Keep the original stamp: a snapshot replaced during uploads must
	// go through full verification.
	m.mu.Lock()
	m.checked = haChecked{path: path, stamp: stamp, at: time.Now()}
	m.mu.Unlock()
	watch.lap("uploads")
	t, _ := watch.end()
	return haLiveAnswer{SHA256: snap.SHA256, Seq: snap.Seq, Steps: t.Steps}, nil
}

// ---------------------------------------------------------------- the hub that runs the switch

func (m *haManager) callLive(ctx context.Context, standby WarmStandby, path string) (out haLiveAnswer, err error) {
	self, err := m.identity()
	if err != nil {
		return out, err
	}
	err = m.callPeerFrom(ctx, m.transferClient(), standby, http.MethodPost, standby.URL+path, self.ID, struct{}{}, &out)
	if err == nil && out.Error != "" {
		err = errors.New(out.Error)
	}
	return out, err
}

func (m *haManager) finishLiveOnStandby(ctx context.Context, standby WarmStandby) (seq uint64, sha string, err error) {
	out, err := m.callLive(ctx, standby, haLiveFinishPath)
	if err != nil {
		return 0, "", err
	}
	if out.SHA256 == "" || out.Seq == 0 {
		return 0, "", fmt.Errorf("unclear answer from %s", standby.Name)
	}
	m.watch.lap("transfer", out.Steps...)
	return out.Seq, out.SHA256, nil
}
