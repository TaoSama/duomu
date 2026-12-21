package duomu

import (
	"context"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	paneHistorySources = 16
	paneHistoryWidths  = 4
	paneHistoryBytes   = maxTailTurnBytes
	paneHistoryAnchor  = 128
	paneHistoryTimeout = 1500 * time.Millisecond
)

type paneHistoryKey struct {
	path, format, cwd string
	ordinary          bool
}

type paneHistoryEstimate struct {
	at     time.Time
	users  int
	gate   chan struct{}
	source os.FileInfo
	anchor string
	tr     *transcript
	rows   map[int]int
}

// Share a reader and width estimates across viewers of the same log. Limit
// retained parsers and evict the oldest one that has no readers.
type paneHistoryCache struct {
	mu      sync.Mutex
	sources map[paneHistoryKey]*paneHistoryEstimate
}

func (c *paneHistoryCache) acquire(tr *transcript) *paneHistoryEstimate {
	key := paneHistoryKey{tr.path, tr.format, tr.turnScope.cwd, tr.ordinary}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.sources[key]
	if e == nil {
		if len(c.sources) == paneHistorySources {
			var oldest *paneHistoryEstimate
			var evict paneHistoryKey
			for k, v := range c.sources {
				if v.users == 0 && (oldest == nil || v.at.Before(oldest.at)) {
					oldest, evict = v, k
				}
			}
			if oldest == nil {
				return nil
			}
			delete(c.sources, evict)
		}
		if c.sources == nil {
			c.sources = make(map[paneHistoryKey]*paneHistoryEstimate)
		}
		e = &paneHistoryEstimate{gate: make(chan struct{}, 1), tr: tr}
		c.sources[key] = e
	}
	e.at = time.Now()
	e.users++
	return e
}

func (c *paneHistoryCache) release(e *paneHistoryEstimate) {
	c.mu.Lock()
	e.users--
	c.mu.Unlock()
}

type paneHistoryReader struct {
	ctx context.Context
	io.ReaderAt
}

func (r paneHistoryReader) ReadAt(p []byte, at int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.ReaderAt.ReadAt(p, at)
}

func readPaneHistoryAnchor(f *os.File, offset int64) (string, error) {
	if offset == 0 {
		return "", nil
	}
	var tail [paneHistoryAnchor]byte
	n := min(offset, paneHistoryAnchor)
	_, err := f.ReadAt(tail[:n], offset-n)
	return string(tail[:n]), err
}

// update parses only appended bytes in the normal case. Starting cold, after
// a rotation, or after a large jump, the estimate only needs a bounded tail.
func (e *paneHistoryEstimate) update(ctx context.Context) error {
	info, err := os.Stat(e.tr.path)
	if err != nil {
		return err
	}
	if e.source != nil && os.SameFile(e.source, info) &&
		e.source.Size() == info.Size() && e.source.ModTime().Equal(info.ModTime()) {
		return nil
	}
	f, err := os.Open(e.tr.path)
	if err != nil {
		return err
	}
	defer closeCodexFile(f)
	info, err = f.Stat()
	if err != nil {
		return err
	}
	gen, err := transcriptGeneration(e.tr.path, f, info)
	if err != nil {
		return err
	}
	tr := e.tr
	reset := e.source == nil || gen != tr.generation || info.Size() <= e.source.Size() ||
		info.Size()-tr.offset > paneHistoryBytes || info.Size()-tr.began > 2*paneHistoryBytes
	if !reset {
		// A truncate-and-regrow can preserve the first JSONL record and
		// exceed the old size. Check the previous committed read boundary.
		anchor, err := readPaneHistoryAnchor(f, tr.offset)
		if err != nil {
			return err
		}
		reset = anchor != e.anchor
	}
	if reset {
		tr.reset()
		if start := info.Size() - paneHistoryBytes; start > 0 {
			tr.offset, tr.partial = start, true
		}
	}
	// Invalidate cached widths before mutating the parser. If a read is
	// cancelled, the next caller reopens the bounded tail.
	e.source, e.rows = nil, nil
	if _, err := tr.updateFile(paneHistoryReader{ctx: ctx, ReaderAt: f}, info.Size()); err != nil {
		return err
	}
	anchor, err := readPaneHistoryAnchor(f, tr.offset)
	if err != nil {
		return err
	}
	e.source, e.anchor, tr.generation = info, anchor, gen
	return nil
}

func (s *Server) estimatePaneHistoryLines(parent context.Context, id string, cols int) int {
	ctx, cancel := context.WithTimeout(parent, paneHistoryTimeout)
	defer cancel()
	var info struct {
		Agent agentDetail `json:"agent"`
	}
	if err := s.herdr.Call(ctx, "agent.get", map[string]any{"target": id}, &info); err != nil || info.Agent.Agent == nil {
		return 0
	}
	tr := s.transcriptForContext(ctx, id, id, info.Agent, map[string]*transcript{})
	if tr == nil || compressedCodex(tr.path, tr.format) || ctx.Err() != nil {
		return 0
	}
	e := s.paneHistories.acquire(tr)
	if e == nil {
		return 0
	}
	defer s.paneHistories.release(e)
	select {
	case e.gate <- struct{}{}:
		defer func() { <-e.gate }()
	case <-ctx.Done():
		return 0
	}
	if ctx.Err() != nil {
		return 0
	}
	if err := e.update(ctx); err != nil {
		return 0
	}
	if cols <= 0 {
		cols = 120
	}
	wrap := max(cols-6, 40)
	if rows, ok := e.rows[wrap]; ok {
		return rows
	}
	rows := historyRows(e.tr.view(), wrap)
	if len(e.rows) == paneHistoryWidths || e.rows == nil {
		e.rows = make(map[int]int, paneHistoryWidths)
	}
	e.rows[wrap] = rows
	return rows
}

func historyRows(msgs []*Message, wrap int) int {
	if len(msgs) == 0 {
		return 0
	}
	countText := func(s string) int {
		if s == "" {
			return 0
		}
		rows := 0
		for line := range strings.SplitSeq(s, "\n") {
			n := utf8.RuneCountInString(line)
			rows += max(1, (n+wrap-1)/wrap)
		}
		return rows
	}
	total := 6 // startup banner / header margin
	for _, m := range msgs {
		total += 2
		if m.Kind == "tool" {
			total += 1 + min(countText(m.Output), 8)
		} else {
			total += countText(m.Text)
		}
	}
	return total
}
