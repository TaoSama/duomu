package duomu

import (
	"compress/gzip"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// minGzipSize is the smallest body worth compressing: below it the gzip
// header and the CPU cost outweigh the bytes saved. This applies to responses
// that state their length, such as static files and file previews.
const minGzipSize = 1024

var gzipPool = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

// compressible selects text responses and streams with potentially large
// frames. The writer flushes compressed streams at every frame boundary.
func compressible(ct string, diskScan, eventStream bool) bool {
	t, _, _ := mime.ParseMediaType(ct)
	switch t {
	case "application/json", "application/manifest+json", "image/svg+xml",
		"text/html", "text/css", "text/javascript", "application/javascript", "text/plain":
		return true
	case machineReportContentType:
		// Disk scans flush each frame and can end with a large directory tree.
		return diskScan
	case "text/event-stream":
		return eventStream
	}
	return false
}

// compress gzips text responses. The hub sits a few hundred milliseconds
// away, so a 380 KB app.js or a 130 KB /api/super costs several round trips
// of TCP slow start when sent as is.
func compress(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Upgrades (a node's tunnel) need the connection itself, not a body.
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") || r.Header.Get("Range") != "" || r.Header.Get("Upgrade") != "" {
			h.ServeHTTP(w, r)
			return
		}
		path := r.URL.Path
		g := &gzipWriter{
			ResponseWriter: w,
			diskScan:       path == diskScanPath || path == nodeDiskScanPath,
			eventStream: path == "/api/events" ||
				strings.HasPrefix(path, "/api/panes/") && strings.HasSuffix(path, "/chat"),
		}
		defer g.close()
		h.ServeHTTP(g, r)
	})
}

type gzipWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	decided     bool
	diskScan    bool
	eventStream bool
}

func (g *gzipWriter) WriteHeader(code int) {
	if !g.decided {
		g.decided = true
		hd := g.Header()
		hd.Add("Vary", "Accept-Encoding")
		n, err := strconv.Atoi(hd.Get("Content-Length"))
		small := err == nil && n < minGzipSize
		// Text previews are attachments to keep active content inert.
		fileKind := hd.Get("X-File-Kind")
		textPreview := fileKind == "text" || fileKind == "html"
		if code == http.StatusOK && !small && hd.Get("Content-Encoding") == "" &&
			(textPreview || compressible(hd.Get("Content-Type"), g.diskScan, g.eventStream)) {
			hd.Del("Content-Length")
			hd.Set("Content-Encoding", "gzip")
			if g.eventStream {
				hd.Set("Cache-Control", "no-cache, no-transform")
			}
			// A strong ETag names the plain bytes; the gzipped ones differ.
			if et := hd.Get("ETag"); strings.HasPrefix(et, `"`) {
				hd.Set("ETag", "W/"+et)
			}
			g.gz = gzipPool.Get().(*gzip.Writer)
			g.gz.Reset(g.ResponseWriter)
		}
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipWriter) Write(b []byte) (int, error) {
	if !g.decided {
		g.WriteHeader(http.StatusOK)
	}
	if g.gz != nil {
		return g.gz.Write(b)
	}
	return g.ResponseWriter.Write(b)
}

func (g *gzipWriter) Flush() {
	// http.Flusher cannot return errors. ResponseController uses FlushError.
	_ = g.FlushError()
}

func (g *gzipWriter) FlushError() error {
	if !g.decided {
		g.WriteHeader(http.StatusOK)
	}
	if g.gz != nil {
		if err := g.gz.Flush(); err != nil {
			return err
		}
	}
	return http.NewResponseController(g.ResponseWriter).Flush()
}

func (g *gzipWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *gzipWriter) close() {
	if g.gz == nil {
		return
	}
	// An error here is the client going away mid-response; the handler is
	// done either way.
	_ = g.gz.Close()
	gzipPool.Put(g.gz)
	g.gz = nil
}
