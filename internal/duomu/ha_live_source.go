package duomu

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// haLiveSource is on the hub that writes.
type haLiveSource struct {
	id   string
	sum  string // of the copy that was sent
	db   *sql.DB
	stop *time.Timer
	sent bool // all of it, with what was written last
}

func (m *haManager) openLiveDB() (db *sql.DB, path string, err error) {
	path = filepath.Join(m.dataDir, "herd.db")
	dsn, err := sqliteFileDSN(path, "_pragma=busy_timeout(1000)")
	if err != nil {
		return nil, "", err
	}
	db, err = sql.Open("sqlite", dsn)
	return db, path, err
}

// openLive starts a copy, and ends the one before.
func (m *haManager) openLive(ctx context.Context) (_ *haLiveSource, _ *io.SectionReader, err error) {
	if !m.AcceptsBusinessWrites() {
		return nil, nil, errors.New("this hub takes no writes")
	}
	m.closeLive("")
	db, path, err := m.openLiveDB()
	if err != nil {
		return nil, nil, err
	}
	db.SetMaxOpenConns(1)
	defer func() {
		if err != nil {
			err = errors.Join(err, db.Close())
		}
	}()
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return nil, nil, err
	}
	if mode != "wal" {
		return nil, nil, fmt.Errorf("the database has no log, its mode is %s", mode)
	}
	if _, err := walCheckpoint(db, "TRUNCATE"); err != nil { // only to have less to send
		log.Printf("ha: merge the log before a copy: %v", err)
	}
	var n int
	if _, err := db.ExecContext(ctx, "BEGIN"); err != nil {
		return nil, nil, err
	}
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master").Scan(&n); err != nil {
		return nil, nil, err
	}
	src := &haLiveSource{id: randomToken(), db: db}
	m.liveMu.Lock()
	defer m.liveMu.Unlock()
	if m.liveFile == nil {
		if m.liveFile, err = os.Open(path); err != nil {
			return nil, nil, err
		}
	}
	fi, err := m.liveFile.Stat()
	if err != nil {
		return nil, nil, err
	}
	if fi.Size() > haMaxSnapshotBytes {
		return nil, nil, errors.New("HA payload exceeds limit")
	}
	m.live = src
	if m.srv != nil {
		m.srv.copyingForSwitch.Store(true)
	}
	return src, io.NewSectionReader(m.liveFile, 0, fi.Size()), nil
}

// closeLive lets SQLite start the log over. Without an ID it ends any copy.
func (m *haManager) closeLive(id string) {
	m.liveMu.Lock()
	defer m.liveMu.Unlock()
	m.closeLiveLocked(id)
}

func (m *haManager) closeLiveLocked(id string) {
	if m.live == nil || id != "" && m.live.id != id {
		return
	}
	if m.live.stop != nil {
		m.live.stop.Stop()
	}
	if err := m.live.db.Close(); err != nil {
		log.Printf("ha: end the copy of the database: %v", err)
	}
	m.live = nil
	if m.srv != nil {
		m.srv.copyingForSwitch.Store(false)
	}
}

// releaseLiveFile is for when the database is closed. Before that, closing any
// file of it would drop the locks that SQLite has on it in this process.
func (m *haManager) releaseLiveFile() {
	m.closeLive("")
	m.liveMu.Lock()
	defer m.liveMu.Unlock()
	if m.liveFile != nil {
		if err := m.liveFile.Close(); err != nil {
			log.Printf("ha: close the replaced database: %v", err)
		}
		m.liveFile = nil
	}
}

// sendingLive says if the other hub still needs data from this one for a switch.
func (m *haManager) sendingLive() bool {
	m.liveMu.Lock()
	defer m.liveMu.Unlock()
	return m.live != nil && !m.live.sent
}

// readLiveLog reads the log, which has at least the frames that it returns.
func (m *haManager) readLiveLog() (data []byte, frames int, err error) {
	db, path, err := m.openLiveDB()
	if err != nil {
		return nil, 0, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	// A concurrent checkpoint can briefly own SQLite's checkpoint lock.
	// Wait for its frame count without ever requesting a blocking checkpoint.
	const checkpointWait = time.Second
	deadline := time.Now().Add(checkpointWait)
	res, err := walCheckpoint(db, "PASSIVE")
	for err == nil && res.Busy != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		res, err = walCheckpoint(db, "PASSIVE")
	}
	if err != nil {
		return nil, 0, err
	}
	// After SQLite started the log over in place, frames of the one before follow.
	// They change with the next writes, so only what is in use is sent.
	if res.Busy != 0 || res.Log < 0 {
		return nil, 0, fmt.Errorf("cannot determine the active length of the log (busy=%d, frames=%d)", res.Busy, res.Log)
	}
	if res.Log == 0 {
		return nil, 0, nil
	}
	f, err := os.Open(path + "-wal")
	if err != nil {
		return nil, 0, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	const headerSize, frameHeaderSize = 32, 24
	var header [headerSize]byte
	if _, err := f.ReadAt(header[:], 0); err != nil {
		return nil, 0, err
	}
	pageSize := int64(binary.BigEndian.Uint32(header[8:12]))
	used := headerSize + int64(res.Log)*(frameHeaderSize+pageSize)
	if used > haLiveMaxLog {
		return nil, 0, errors.New("HA payload exceeds limit")
	}
	data = make([]byte, used)
	_, err = io.ReadFull(f, data)
	return data, res.Log, err
}

// sendLiveDatabase returns an error only if nothing was sent.
func (m *haManager) sendLiveDatabase(w http.ResponseWriter, r *http.Request) error {
	src, data, err := m.openLive(r.Context())
	if err != nil {
		return err
	}
	w.Header().Set(haLiveIDHeader, src.id)
	h := sha256.New()
	if err := gzipTo(w, io.TeeReader(data, h)); err != nil {
		log.Printf("ha: send the database for a switch: %v", err)
		m.closeLive(src.id)
		return nil
	}
	m.liveMu.Lock()
	defer m.liveMu.Unlock()
	src.sum = hex.EncodeToString(h.Sum(nil))
	m.armLiveLocked(src)
	return nil
}

// haPeerLive sends the database, and with an ID its log from an offset on. The
// last one of a switch comes with the Router folder, and only once writes stopped.
func (s *Server) haPeerLive(w http.ResponseWriter, r *http.Request) {
	m := s.ensureHA()
	q := r.URL.Query()
	fail := func(err error) {
		log.Printf("ha: copy the database for a switch: %v", err)
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
	}
	self, err := m.identity()
	if err != nil {
		fail(err)
		return
	}
	w.Header().Set(haPrimaryHeader, self.ID)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	started := time.Now()
	if !m.liveSendMu.TryLock() {
		fail(errHASwitchBusy)
		return
	}
	defer m.liveSendMu.Unlock()
	if !q.Has("id") {
		if err := m.sendLiveDatabase(w, r); err != nil {
			fail(err)
		}
		return
	}
	id := q.Get("id")
	m.liveMu.Lock()
	src := m.live
	known := src != nil && src.id == id && (!q.Has("sum") || src.sum == q.Get("sum"))
	if known && src.stop != nil {
		src.stop.Stop()
		src.stop = nil
	}
	m.liveMu.Unlock()
	if !known {
		fail(errors.New("the copy is damaged or no longer the current one"))
		return
	}
	defer func() {
		m.liveMu.Lock()
		defer m.liveMu.Unlock()
		m.armLiveLocked(src)
	}()
	var (
		data   []byte
		frames int
		tree   []byte
	)
	if !q.Has("final") {
		data, frames, err = m.readLiveLog()
	} else if m.AcceptsBusinessWrites() {
		fail(errors.New("this hub still takes writes"))
		return
	} else {
		var snap versionedSnapshotFile
		snap, _, err = m.buildVersioned(r.Context(), "", 0, func(_ context.Context, router *haRouterSnapshot) (_ string, _ int64, _ string, _ func(), err error) {
			if data, frames, err = m.readLiveLog(); err != nil {
				return "", 0, "", nil, err
			}
			header, err := json.Marshal(router.status)
			if err != nil {
				return "", 0, "", nil, err
			}
			tree = router.data
			w.Header().Set(haLiveRouterHeader, string(header))
			return "", int64(len(data)), "", func() {}, nil
		})
		w.Header().Set("X-Duomu-HA-Epoch", strconv.FormatUint(snap.epoch, 10))
		w.Header().Set("X-Duomu-HA-Seq", strconv.FormatUint(snap.seq, 10))
	}
	if err != nil {
		m.closeLive(id)
		fail(err)
		return
	}
	from, _ := strconv.Atoi(q.Get("from"))
	if from < 0 || from > len(data) {
		from = 0
	}
	w.Header().Set("X-Duomu-HA-SHA256", uploadDigest(data))
	w.Header().Set(haLiveSizeHeader, strconv.Itoa(len(data)-from))
	w.Header().Set(haLiveFramesHeader, strconv.Itoa(frames))
	setOwnMS(w.Header(), started)
	if err := gzipTo(w, io.MultiReader(bytes.NewReader(data[from:]), bytes.NewReader(tree))); err != nil {
		m.closeLive(id)
		log.Printf("ha: send the log for a switch: %v", err)
		return
	}
	if q.Has("final") {
		m.liveMu.Lock()
		if m.live != nil && m.live.id == id {
			m.live.sent = true
		}
		m.liveMu.Unlock()
	}
}

// The idle timer is suspended while streaming. Bound each compressed write
// separately so a stalled peer cannot hold the WAL and liveSendMu forever.
type liveStreamWriter struct {
	w    http.ResponseWriter
	ctrl *http.ResponseController
}

func (s liveStreamWriter) Write(p []byte) (int, error) {
	if err := s.ctrl.SetWriteDeadline(time.Now().Add(haLiveKeep)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return 0, err
	}
	return s.w.Write(p)
}

func gzipTo(w http.ResponseWriter, r io.Reader) (err error) {
	ctrl := http.NewResponseController(w)
	defer func() {
		if clearErr := ctrl.SetWriteDeadline(time.Time{}); clearErr != nil && !errors.Is(clearErr, http.ErrNotSupported) {
			err = errors.Join(err, clearErr)
		}
	}()
	gz, err := gzip.NewWriterLevel(liveStreamWriter{w, ctrl}, gzip.BestSpeed)
	if err != nil {
		return err
	}
	if _, err := io.Copy(gz, r); err != nil {
		return err
	}
	return gz.Close()
}
