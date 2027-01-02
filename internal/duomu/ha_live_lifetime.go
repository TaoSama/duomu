package duomu

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

type liveBody struct {
	io.Reader
	gzip, body io.Closer
}

func (b *liveBody) Close() error { return errors.Join(b.gzip.Close(), b.body.Close()) }

// A prepare owns its directory until it publishes the copy. Then either
// finish or expiry takes it exactly once. An expired callback may already
// be waiting on liveMu when Stop is called, so always match the owner.
func (m *haManager) liveCopyDir() (string, error) {
	parent, err := ensureNoSymlinkSubdir(m.dataDir, haStandbySubdir)
	if err != nil {
		return "", err
	}
	root, err := ensureNoSymlinkSubdir(parent, haLiveDir)
	if err != nil {
		return "", err
	}
	return os.MkdirTemp(root, "copy-*")
}

func (m *haManager) installLiveCopy(c *haLiveCopy) {
	m.liveMu.Lock()
	old := m.liveCopy
	if old != nil {
		old.stop.Stop()
	}
	m.liveCopy = c
	c.stop = time.AfterFunc(haLiveKeep, func() { m.discardLiveCopy(m.takeLiveCopy(c)) })
	m.liveMu.Unlock()
	m.discardLiveCopy(old)
}

func (m *haManager) takeLiveCopy(expected *haLiveCopy) *haLiveCopy {
	m.liveMu.Lock()
	defer m.liveMu.Unlock()
	c := m.liveCopy
	if c == nil || expected != nil && c != expected {
		return nil
	}
	c.stop.Stop()
	m.liveCopy = nil
	return c
}

func (m *haManager) dropLiveCopy() { m.discardLiveCopy(m.takeLiveCopy(nil)) }

func (m *haManager) discardLiveCopy(c *haLiveCopy) {
	if c != nil {
		if err := m.disposeCopy(c); err != nil {
			log.Printf("ha: discard switch copy: %v", err)
		}
	}
}

func (m *haManager) disposeCopy(c *haLiveCopy) error {
	if c.id != "" {
		if err := m.liveLease(context.Background(), c, true); err != nil {
			log.Printf("ha: release source copy: %v", err)
		}
	}
	return os.RemoveAll(filepath.Dir(c.path))
}

// Only idle sources have a timer. A stream retires the previous timer and
// arms a fresh one when done. Both the source and timer must still match.
func (m *haManager) armLiveLocked(src *haLiveSource) {
	if m.live != src {
		return
	}
	if src.stop != nil {
		src.stop.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(haLiveKeep, func() {
		m.liveMu.Lock()
		defer m.liveMu.Unlock()
		if m.live == src && src.stop == timer {
			m.closeLiveLocked(src.id)
		}
	})
	src.stop = timer
}

func (s *Server) haPeerLiveLease(w http.ResponseWriter, r *http.Request) {
	m := s.ensureHA()
	q := r.URL.Query()
	id := q.Get("id")
	m.liveMu.Lock()
	defer m.liveMu.Unlock()
	if src := m.live; src != nil && id == src.id {
		if q.Has("close") {
			m.closeLiveLocked(id)
		} else if src.stop != nil {
			m.armLiveLocked(src)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (m *haManager) liveLease(ctx context.Context, c *haLiveCopy, release bool) error {
	timeout := haClaimTimeout
	if release {
		// Finish can be on the write-stop path. A lost release is also
		// covered by the source's idle timer.
		timeout = time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	q := url.Values{"id": {c.id}}
	if release {
		q.Set("close", "1")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.peer+haLiveLeasePath+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set(haPeerTokenHeader, c.token)
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusNoContent {
		err = readPeerError(resp, "switch copy lease")
	}
	return errors.Join(err, resp.Body.Close())
}

// Checking the database or fetching uploads can take longer than the idle
// window without any WAL requests. Stop renewing when preparation ends.
func (m *haManager) renewWhilePreparing(ctx context.Context, c *haLiveCopy) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(haLiveKeep / 3)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := m.liveLease(ctx, c, false); err != nil && ctx.Err() == nil {
					log.Printf("ha: renew switch copy: %v", err)
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}
