package duomu

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func slowHub(t *testing.T, h2 bool, pause time.Duration) *httptest.Server {
	t.Helper()
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.CopyN(io.Discard, r.Body, 256<<10)
		select {
		case <-time.After(pause):
		case <-r.Context().Done():
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	s.EnableHTTP2 = h2
	if h2 {
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(s.Close)
	return s
}

func slowUpload(t *testing.T, target string, size int) {
	t.Helper()
	o := defaultLocalUIProxyOptions()
	o.tlsConfig = &tls.Config{InsecureSkipVerify: true}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ui := startLocalUIWithOptions(ctx, "127.0.0.1:0", target, &Server{node: true}, http.NotFoundHandler(), o)
	if ui == "" {
		t.Fatal("startLocalUIWithOptions failed to bind")
	}
	start := time.Now()
	resp, err := http.Post(ui+"/up", "", strings.NewReader(strings.Repeat("z", size)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	t.Logf("%.1fs %d", time.Since(start).Seconds(), resp.StatusCode)
	if resp.StatusCode != http.StatusOK {
		t.Fatal("healthy upload was cut")
	}
}

// A: http hub stops reading for 15s mid-upload.
func TestLocalUIUploadHubPauses(t *testing.T) {
	t.Parallel()
	slowUpload(t, slowHub(t, false, 15*time.Second).URL, 40_000_000)
}

// B: https hub, 400KB/s path that delivers nothing for 9s, then recovers.
func TestLocalUIUploadPathStalls(t *testing.T) {
	t.Parallel()
	hub := slowHub(t, true, 0)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	track := func(c net.Conn) {
		mu.Lock()
		conns = append(conns, c)
		mu.Unlock()
	}
	var resume atomic.Int64
	timer := time.AfterFunc(4*time.Second, func() { resume.Store(time.Now().Add(9 * time.Second).UnixNano()) })
	t.Cleanup(func() {
		timer.Stop()
		_ = ln.Close()
		mu.Lock()
		cs := append([]net.Conn(nil), conns...)
		mu.Unlock()
		for _, c := range cs {
			_ = c.Close()
		}
	})
	relay := func(dst, src net.Conn) {
		defer dst.Close()
		q := make(chan []byte, 1<<14) // deep buffer, like a proxy: keeps accepting bytes
		go func() {
			defer close(q)
			for {
				b := make([]byte, 4096)
				n, err := src.Read(b)
				if n > 0 {
					q <- b[:n]
				}
				if err != nil {
					return
				}
			}
		}()
		for b := range q {
			time.Sleep(time.Until(time.Unix(0, resume.Load())))
			time.Sleep(time.Duration(len(b)) * time.Second / 400_000)
			if _, err := dst.Write(b); err != nil {
				return
			}
		}
	}
	go func() {
		for {
			a, err := ln.Accept()
			if err != nil {
				return
			}
			b, err := net.Dial("tcp", hub.Listener.Addr().String())
			if err != nil {
				a.Close()
				continue
			}
			track(a)
			track(b)
			go relay(a, b)
			go relay(b, a)
		}
	}()
	slowUpload(t, "https://"+ln.Addr().String(), 3_000_000)
}

func TestSanitizeNodeErrTextLeaks(t *testing.T) {
	_, perr := url.Parse("https://u:SeKr/WoRd@h.example/x")
	for _, e := range []error{
		errors.New(perr.Error()),
		errors.New("dial https://u:SeKr\nWoRd@h.example/x: refused"),
	} {
		got := sanitizeNodeErrForLog(e, "")
		t.Logf("in=%q out=%q", e, got)
		if strings.Contains(got, "SeKr") || strings.Contains(got, "WoRd") {
			t.Error("password leaked")
		}
	}
}
