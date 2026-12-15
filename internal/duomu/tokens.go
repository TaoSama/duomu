package duomu

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The tokens this computer's agents ran, read from what Claude Code, Codex,
// and Antigravity write as they go: each sample reads what their transcripts
// gained and adds every reply to the minute it came in. All tokens count:
// uncached input, cache writes, cache reads and output.
//
// A reply counts once: Claude Code writes one line per content block, all
// with the message's id and usage, and a fork copies the history it starts
// from into a new file; Codex repeats its token_count when nothing changed;
// Antigravity keys each planner response / checkpoint by conversation id,
// step index and type.

const (
	tokenKeep = 26 * time.Hour // a day and the hour drawn before it
	// tokenWalk: how often the folders are looked through for new
	// transcripts; between, only the ones known are read again.
	tokenWalk = time.Minute
	// tokenRecent: the minutes the card draws.
	tokenRecent = 60

	// tokenTailThreshold: files larger than this on first discovery scan
	// backwards from EOF to find the cutoff instead of reading from byte 0.
	tokenTailThreshold = 4 << 20
	tokenHeaderPeek    = 64 << 10
	tokenCodexLookback = 7 // catch multi-day Codex sessions started earlier
)

type tokenReport struct {
	PerMinute int64   `json:"per_minute"` // over the last minutes
	Today     int64   `json:"today"`      // since local midnight
	Recent    []int64 `json:"recent"`     // per minute, oldest first, the last ending now
	Minute    int64   `json:"minute"`     // unix time of Recent's last minute
}

// tokenDayStats summarizes today's local transcript token & cache activity.
type tokenDayStats struct {
	Tokens     int64                    `json:"tokens,omitempty"`
	Requests   int64                    `json:"requests,omitempty"`
	CacheRead  int64                    `json:"cache_read,omitempty"`
	CacheWrite int64                    `json:"cache_write,omitempty"`
	CacheInput int64                    `json:"cache_input,omitempty"`
	ByProvider map[string]tokenDayStats `json:"by_provider,omitempty"`
}

func cloneTokenDayStats(st tokenDayStats) tokenDayStats {
	out := st
	if len(st.ByProvider) > 0 {
		out.ByProvider = make(map[string]tokenDayStats, len(st.ByProvider))
		for k, v := range st.ByProvider {
			v.ByProvider = nil
			out.ByProvider[k] = v
		}
	}
	return out
}

type usageBucketKey struct {
	TS    int64
	Agent string
	Model string
	Dir   string
}

type usageBucket struct {
	TS         int64  `json:"ts"`
	Step       int    `json:"step"` // 60 (minute) or 3600 (hour)
	Agent      string `json:"agent"`
	Model      string `json:"model"`
	Dir        string `json:"dir"`
	InTok      int64  `json:"in_tok,omitempty"`
	OutTok     int64  `json:"out_tok,omitempty"`
	CacheRead  int64  `json:"cache_read,omitempty"`
	CacheWrite int64  `json:"cache_write,omitempty"`
	Req        int64  `json:"req,omitempty"`
}

func (b usageBucket) total() int64 {
	return b.InTok + b.OutTok + b.CacheRead + b.CacheWrite
}

type tokenBucketsResponse struct {
	Now        int64            `json:"now"`
	InstanceID string           `json:"instance_id,omitempty"`
	Seq        int64            `json:"seq"`
	Full       bool             `json:"full,omitempty"`
	Buckets    []usageBucket    `json:"buckets"`
	Dirs       []usageDirInfo   `json:"dirs,omitempty"`
	CacheSeq   int64            `json:"cache_seq,omitempty"`
	CacheCalls []cacheCallEvent `json:"cache_calls,omitempty"`
}

type minuteStats struct {
	tokens     int64
	requests   int64
	cacheRead  int64
	cacheWrite int64
	cacheInput int64
}

type seenUsage struct {
	provider   string
	agent      string
	model      string
	dir        string
	tokens     int64
	inTok      int64
	outTok     int64
	cacheRead  int64
	cacheWrite int64
	cacheInput int64
}

// A lineParser counts one transcript line through sink.
type lineParser func(sink usageSink, line []byte, f *meterFile, from time.Time)

type usageSink interface {
	addEvent(key, agent, provider, model, dir, session string, at time.Time, inTok, outTok, cacheRead, cacheWrite, cacheInput int64, from time.Time)
}

type meterFile struct {
	parse   lineParser
	off     int64
	mod     time.Time
	total   int64  // Codex: the running total last counted
	model   string // Codex/Agy: last observed model
	convID  string // Antigravity: conversation id from transcript path
	session string // Claude: transcript conversation id
	dir     string // starting cwd of the session
	dirDone bool
}

// files and walked belong to the scan (one goroutine); mu guards the counts
// report reads, and is held only to change them, never across file reads.
type tokenMeter struct {
	home       string
	instanceID string
	files      map[string]*meterFile
	walked     time.Time
	dirs       *usageDirResolver

	agyWSMu sync.Mutex
	agyWSAt time.Time
	agyWS   map[string]string // convID -> first workspace dir

	mu        sync.Mutex
	minutes   map[int64]int64                  // unix minute → tokens
	mstats    map[int64]minuteStats            // unix minute → detailed stats
	mpstats   map[int64]map[string]minuteStats // unix minute → provider → detailed stats
	buckets   map[usageBucketKey]usageBucket   // (minute, agent, model, dir) → 4-way stats
	bucketMod map[usageBucketKey]int64         // bucket key → mutation sequence number
	bucketSeq int64
	seen      map[string]seenUsage // reply → usage counted so far
	seenAt    map[string]int64     // reply → its unix time, to forget it

	// Cache-call monitoring starts at process launch so discovering an old
	// transcript cannot replay a historical outage to the Hub.
	cacheStart  time.Time
	cacheSeq    int64
	cacheEvents []cacheCallEvent
}

func newTokenMeterInstanceID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 16)
}

func newTokenMeter(home string) *tokenMeter {
	return &tokenMeter{
		home:       home,
		instanceID: newTokenMeterInstanceID(),
		files:      map[string]*meterFile{},
		dirs:       newUsageDirResolver(home),
		minutes:    map[int64]int64{},
		mstats:     map[int64]minuteStats{},
		mpstats:    map[int64]map[string]minuteStats{},
		buckets:    map[usageBucketKey]usageBucket{},
		bucketMod:  map[usageBucketKey]int64{},
		seen:       map[string]seenUsage{},
		seenAt:     map[string]int64{},
		cacheStart: time.Now(),
	}
}

// scan reads what changed since the last scan. The first one reads the
// transcripts written to within tokenKeep from their start (or tail-seeks large files).
func (m *tokenMeter) scan(now time.Time) {
	from := now.Add(-tokenKeep)
	if now.Sub(m.walked) >= tokenWalk {
		m.walked = now
		m.walk(filepath.Join(claudeRoot(m.home), "projects"), from, claudeLine)
		// Codex files by the day they started: a multi-day session may still be active.
		codex := filepath.Join(codexRoot(m.home), "sessions")
		lookback := from.AddDate(0, 0, -tokenCodexLookback)
		y, mo, d := lookback.Date()
		for day := time.Date(y, mo, d, 0, 0, 0, 0, now.Location()); !day.After(now); day = day.AddDate(0, 0, 1) {
			m.walk(filepath.Join(codex, day.Format("2006/01/02")), from, codexLine)
		}
		m.walkAgy(from)
	} else {
		for p, f := range m.files {
			if fi, err := os.Stat(p); err == nil {
				m.update(p, f, fi, from)
			}
		}
	}
	m.forget(from)
}

func (m *tokenMeter) agyWorkspaceLookup(now time.Time) map[string]string {
	m.agyWSMu.Lock()
	defer m.agyWSMu.Unlock()
	if m.agyWS != nil && now.Sub(m.agyWSAt) < time.Minute {
		return m.agyWS
	}
	ws := map[string]string{}
	for _, root := range agyRoots(m.home) {
		for cid, dir := range agyWorkspacesSince(root, now.AddDate(0, 0, -35)) {
			if ws[cid] == "" {
				ws[cid] = dir
			}
		}
	}
	m.agyWS = ws
	m.agyWSAt = now
	return ws
}

func agyRoots(home string) []string {
	return []string{
		filepath.Join(home, ".gemini", "antigravity-cli"),
		filepath.Join(home, ".gemini", "antigravity"),
	}
}

func agyWorkspacesSince(root string, since time.Time) map[string]string {
	out := map[string]string{}
	path := filepath.Join(root, "conversation_summaries.db")
	if !isFile(path) {
		return out
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return out
	}
	defer db.Close()
	var rows *sql.Rows
	if since.IsZero() {
		rows, err = db.Query(`SELECT conversation_id, workspace_uris FROM conversation_summaries`)
	} else {
		rows, err = db.Query(`SELECT conversation_id, workspace_uris FROM conversation_summaries WHERE last_modified_time > ?`,
			since.UTC().Format("2006-01-02 15:04:05"))
	}
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, raw string
		if rows.Scan(&id, &raw) != nil {
			continue
		}
		var uris []string
		if json.Unmarshal([]byte(raw), &uris) == nil && len(uris) > 0 {
			dir := decodeWorkspaceURI(uris[0])
			if dir != "" {
				out[id] = dir
			}
		}
	}
	return out
}

const agyTranscriptFullRelPath = ".system_generated/logs/transcript_full.jsonl"

func agyTranscriptPath(convDir string) (string, fs.FileInfo, bool) {
	for _, rel := range []string{agyTranscriptRelPath, agyTranscriptFullRelPath} {
		p := filepath.Join(convDir, rel)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, fi, true
		}
	}
	return "", nil, false
}

func (m *tokenMeter) walkAgy(from time.Time) {
	ws := m.agyWorkspaceLookup(time.Now())
	seenDirs := map[string]bool{}
	for _, root := range agyRoots(m.home) {
		brain := filepath.Join(root, "brain")
		if seenDirs[brain] {
			continue
		}
		seenDirs[brain] = true
		entries, err := os.ReadDir(brain)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p, fi, ok := agyTranscriptPath(filepath.Join(brain, e.Name()))
			if !ok || fi.ModTime().Before(from) {
				continue
			}
			f := m.files[p]
			if f == nil {
				dir := ws[e.Name()]
				f = &meterFile{parse: agyLine, convID: e.Name(), dir: dir, dirDone: dir != ""}
				m.files[p] = f
			} else if f.dir == "" {
				if dir := ws[e.Name()]; dir != "" {
					f.dir = dir
					f.dirDone = true
				}
			}
			m.update(p, f, fi, from)
		}
	}
}

func (m *tokenMeter) walk(root string, from time.Time, parse lineParser) {
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		fi, err := d.Info()
		if err != nil || fi.ModTime().Before(from) {
			return nil
		}
		f := m.files[p]
		if f == nil {
			f = &meterFile{parse: parse, session: strings.TrimSuffix(filepath.Base(p), ".jsonl")}
			m.files[p] = f
		}
		m.update(p, f, fi, from)
		return nil
	})
}

func (m *tokenMeter) update(p string, f *meterFile, fi fs.FileInfo, from time.Time) {
	f.mod = fi.ModTime()
	if fi.Size() < f.off { // rewritten
		f.off, f.total = 0, 0
	}
	if fi.Size() > f.off {
		readTranscriptFile(m, p, f, fi.Size(), from)
	}
}

// readTranscriptFile reads newly appended complete lines from p into sink.
// For newly discovered files larger than tokenTailThreshold, it peeks the
// header for cwd/model and exponentially seeks back from EOF to find cutoff.
func readTranscriptFile(sink usageSink, p string, f *meterFile, size int64, from time.Time) {
	fh, err := os.Open(p)
	if err != nil {
		log.Printf("tokens: %v", err)
		return
	}
	defer fh.Close()

	if f.off == 0 && !f.dirDone {
		peekHeaderMeta(fh, p, f)
	}
	if f.off == 0 && size > tokenTailThreshold {
		f.off = seekStartForCutoff(fh, size, from)
	}
	if _, err := fh.Seek(f.off, io.SeekStart); err != nil {
		log.Printf("tokens: %v", err)
		return
	}
	r := bufio.NewReaderSize(fh, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if err != io.EOF {
				log.Printf("tokens: %s: %v", p, err)
			}
			return
		}
		f.off += int64(len(line))
		f.parse(sink, line, f, from)
	}
}

// peekHeaderMeta reads up to tokenHeaderPeek bytes at offset 0 to capture the
// session's starting cwd (and initial model) before any tail-seek.
func peekHeaderMeta(fh *os.File, p string, f *meterFile) {
	if _, err := fh.Seek(0, io.SeekStart); err != nil {
		return
	}
	r := bufio.NewReaderSize(io.LimitReader(fh, tokenHeaderPeek), 32<<10)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			extractMetaFromLine(line, f)
			if f.dir != "" && f.model != "" {
				break
			}
		}
		if err != nil {
			break
		}
	}
	// Claude subagent transcripts live under <project>/<session>/subagents/<file>.jsonl
	// and may omit cwd in their own header; fall back to the parent session transcript.
	if f.dir == "" && strings.Contains(p, string(filepath.Separator)+"subagents"+string(filepath.Separator)) {
		parent := filepath.Dir(filepath.Dir(p)) + ".jsonl"
		if pf, err := os.Open(parent); err == nil {
			pr := bufio.NewReaderSize(io.LimitReader(pf, tokenHeaderPeek), 16<<10)
			for {
				line, err := pr.ReadBytes('\n')
				if len(line) > 0 {
					extractMetaFromLine(line, f)
					if f.dir != "" {
						break
					}
				}
				if err != nil {
					break
				}
			}
			pf.Close()
		}
	}
	if f.dir != "" {
		f.dirDone = true
	}
}

func extractMetaFromLine(line []byte, f *meterFile) {
	if f.dir == "" && bytes.Contains(line, []byte(`"cwd"`)) {
		var top struct {
			Cwd     string `json:"cwd"`
			Payload struct {
				Cwd   string `json:"cwd"`
				Model string `json:"model"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &top) == nil {
			if top.Cwd != "" {
				f.dir = top.Cwd
			} else if top.Payload.Cwd != "" {
				f.dir = top.Payload.Cwd
			}
			if f.model == "" && top.Payload.Model != "" {
				f.model = top.Payload.Model
			}
		}
	}
	if f.model == "" && bytes.Contains(line, []byte(`"turn_context"`)) {
		var tc struct {
			Type    string `json:"type"`
			Payload struct {
				Model string `json:"model"`
				Cwd   string `json:"cwd"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &tc) == nil && tc.Type == "turn_context" {
			if tc.Payload.Model != "" {
				f.model = tc.Payload.Model
			}
			if f.dir == "" && tc.Payload.Cwd != "" {
				f.dir = tc.Payload.Cwd
			}
		}
	}
}

// seekStartForCutoff walks backwards from EOF in 4MiB -> 8MiB -> 16MiB... steps
// until it finds a line whose timestamp predates cutoff.
func seekStartForCutoff(fh *os.File, size int64, cutoff time.Time) int64 {
	win := int64(tokenTailThreshold)
	for {
		off := size - win
		if off <= 0 {
			return 0
		}
		if _, err := fh.Seek(off, io.SeekStart); err != nil {
			return 0
		}
		r := bufio.NewReaderSize(fh, 32<<10)
		// Discard partial first line at the seek boundary.
		if _, err := r.ReadBytes('\n'); err != nil {
			return 0
		}
		// Inspect up to 64 lines for a timestamp.
		foundBefore := false
		for i := 0; i < 64; i++ {
			line, err := r.ReadBytes('\n')
			if err != nil {
				break
			}
			if ts, ok := quickLineTimestamp(line); ok {
				if ts.Before(cutoff) {
					foundBefore = true
				}
				break
			}
		}
		if foundBefore {
			return off
		}
		win *= 2
	}
}

func quickLineTimestamp(line []byte) (time.Time, bool) {
	if !bytes.Contains(line, []byte(`"timestamp"`)) && !bytes.Contains(line, []byte(`"created_at"`)) {
		return time.Time{}, false
	}
	var v struct {
		Timestamp time.Time `json:"timestamp"`
		CreatedAt time.Time `json:"created_at"`
	}
	if json.Unmarshal(line, &v) != nil {
		return time.Time{}, false
	}
	if !v.Timestamp.IsZero() {
		return v.Timestamp, true
	}
	if !v.CreatedAt.IsZero() {
		return v.CreatedAt, true
	}
	return time.Time{}, false
}

func tokenProviderForModel(model, fallback string) string {
	if cands := subProvidersForModel(model); len(cands) > 0 {
		return cands[0]
	}
	return fallback
}

func (m *tokenMeter) addEvent(key, agent, provider, model, dir, session string, at time.Time, inTok, outTok, cacheRead, cacheWrite, cacheInput int64, from time.Time) {
	tokens := inTok + outTok + cacheRead + cacheWrite
	if tokens <= 0 || at.Before(from) {
		return
	}
	nm := normalizeUsageModel(model)
	m.mu.Lock()
	defer m.mu.Unlock()
	minKey := at.Unix() / 60 * 60
	ms := m.mstats[minKey]
	var dIn, dOut, dCR, dCW, dCI, dt, dReq int64
	if prev, ok := m.seen[key]; ok {
		if tokens <= prev.tokens {
			return
		}
		if prev.provider != "" {
			provider = prev.provider
		}
		if prev.agent != "" {
			agent = prev.agent
		}
		if prev.model != "" {
			nm = prev.model
		}
		if prev.dir != "" {
			dir = prev.dir
		}
		dt = tokens - prev.tokens
		dIn = max(int64(0), inTok-prev.inTok)
		dOut = max(int64(0), outTok-prev.outTok)
		dCR = max(int64(0), cacheRead-prev.cacheRead)
		dCW = max(int64(0), cacheWrite-prev.cacheWrite)
		dCI = max(int64(0), cacheInput-prev.cacheInput)
		m.seen[key] = seenUsage{
			provider:   provider,
			agent:      agent,
			model:      nm,
			dir:        dir,
			tokens:     tokens,
			inTok:      max(prev.inTok, inTok),
			outTok:     max(prev.outTok, outTok),
			cacheRead:  max(prev.cacheRead, cacheRead),
			cacheWrite: max(prev.cacheWrite, cacheWrite),
			cacheInput: max(prev.cacheInput, cacheInput),
		}
	} else {
		dt, dIn, dOut, dCR, dCW, dCI, dReq = tokens, inTok, outTok, cacheRead, cacheWrite, cacheInput, 1
		m.seen[key] = seenUsage{
			provider:   provider,
			agent:      agent,
			model:      nm,
			dir:        dir,
			tokens:     tokens,
			inTok:      inTok,
			outTok:     outTok,
			cacheRead:  cacheRead,
			cacheWrite: cacheWrite,
			cacheInput: cacheInput,
		}
	}
	if dReq == 1 && agent == "claude" {
		m.recordCacheCallLocked(session, at, inTok, cacheRead, cacheWrite)
	}
	m.seenAt[key] = at.Unix()

	m.minutes[minKey] += dt
	ms.tokens += dt
	ms.requests += dReq
	ms.cacheRead += dCR
	ms.cacheWrite += dCW
	ms.cacheInput += dCI
	m.mstats[minKey] = ms

	if provider != "" {
		pm := m.mpstats[minKey]
		if pm == nil {
			pm = map[string]minuteStats{}
			m.mpstats[minKey] = pm
		}
		ps := pm[provider]
		ps.tokens += dt
		ps.requests += dReq
		ps.cacheRead += dCR
		ps.cacheWrite += dCW
		ps.cacheInput += dCI
		pm[provider] = ps
	}

	bk := usageBucketKey{TS: minKey, Agent: agent, Model: nm, Dir: dir}
	b := m.buckets[bk]
	b.TS = minKey
	b.Step = 60
	b.Agent = agent
	b.Model = nm
	b.Dir = dir
	b.InTok += dIn
	b.OutTok += dOut
	b.CacheRead += dCR
	b.CacheWrite += dCW
	b.Req += dReq
	m.buckets[bk] = b
	m.bucketSeq++
	m.bucketMod[bk] = m.bucketSeq
}

// claudeLine: an assistant line's usage, the most its message's lines say.
func claudeLine(sink usageSink, line []byte, f *meterFile, from time.Time) {
	if !f.dirDone && bytes.Contains(line, []byte(`"cwd"`)) {
		extractMetaFromLine(line, f)
		if f.dir != "" {
			f.dirDone = true
		}
	}
	if !bytes.Contains(line, []byte(`"usage"`)) {
		return
	}
	var v struct {
		Type      string    `json:"type"`
		Timestamp time.Time `json:"timestamp"`
		IsError   bool      `json:"isApiErrorMessage"`
		Cwd       string    `json:"cwd"`
		Message   struct {
			ID    string `json:"id"`
			Model string `json:"model"`
			Usage struct {
				Input      int64 `json:"input_tokens"`
				CacheWrite int64 `json:"cache_creation_input_tokens"`
				CacheRead  int64 `json:"cache_read_input_tokens"`
				Output     int64 `json:"output_tokens"`
			} `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &v) != nil || v.Type != "assistant" || v.IsError || v.Message.Model == "<synthetic>" || v.Message.ID == "" {
		return
	}
	if f.dir == "" && v.Cwd != "" {
		f.dir = v.Cwd
		f.dirDone = true
	}
	u := v.Message.Usage
	cacheIn := u.Input + u.CacheWrite + u.CacheRead
	prov := tokenProviderForModel(v.Message.Model, "claude")
	sink.addEvent("c:"+v.Message.ID, "claude", prov, v.Message.Model, f.dir, f.session, v.Timestamp, u.Input, u.Output, u.CacheRead, u.CacheWrite, cacheIn, from)
}

// codexLine: a token_count whose running total moved counts its last reply.
// Codex's input_tokens already includes cached_input_tokens and cache_write_input_tokens.
func codexLine(sink usageSink, line []byte, f *meterFile, from time.Time) {
	if !f.dirDone && bytes.Contains(line, []byte(`"session_meta"`)) {
		extractMetaFromLine(line, f)
		if f.dir != "" {
			f.dirDone = true
		}
		return
	}
	if bytes.Contains(line, []byte(`"turn_context"`)) {
		var tc struct {
			Type    string `json:"type"`
			Payload struct {
				Model string `json:"model"`
				Cwd   string `json:"cwd"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &tc) == nil && tc.Type == "turn_context" {
			if tc.Payload.Model != "" {
				f.model = tc.Payload.Model
			}
			if f.dir == "" && tc.Payload.Cwd != "" {
				f.dir = tc.Payload.Cwd
				f.dirDone = true
			}
		}
		return
	}
	if !bytes.Contains(line, []byte(`"token_count"`)) {
		return
	}
	var v struct {
		Timestamp time.Time `json:"timestamp"`
		Payload   struct {
			Type string `json:"type"`
			Info *struct {
				Total struct {
					Tokens int64 `json:"total_tokens"`
				} `json:"total_token_usage"`
				Last struct {
					Input      int64 `json:"input_tokens"`
					CacheRead  int64 `json:"cached_input_tokens"`
					CacheWrite int64 `json:"cache_write_input_tokens"`
					Output     int64 `json:"output_tokens"`
					Tokens     int64 `json:"total_tokens"`
				} `json:"last_token_usage"`
			} `json:"info"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &v) != nil || v.Payload.Type != "token_count" || v.Payload.Info == nil {
		return
	}
	total := v.Payload.Info.Total.Tokens
	if total <= f.total {
		return
	}
	f.total = total
	last := v.Payload.Info.Last
	uncachedIn := max(int64(0), last.Input-last.CacheRead-last.CacheWrite)
	outTok := last.Output
	if outTok == 0 {
		outTok = max(int64(0), last.Tokens-uncachedIn-last.CacheRead-last.CacheWrite)
	}
	cacheIn := last.Input
	if cacheIn == 0 {
		cacheIn = uncachedIn + last.CacheRead + last.CacheWrite
	}
	model := f.model
	if model == "" {
		model = "codex"
	}
	prov := tokenProviderForModel(f.model, "codex")
	key := "x:" + v.Timestamp.Format(time.RFC3339Nano) + ":" + strconv.FormatInt(total, 10)
	sink.addEvent(key, "codex", prov, model, f.dir, f.session, v.Timestamp, uncachedIn, outTok, last.CacheRead, last.CacheWrite, cacheIn, from)
}

// agyLine: an Antigravity PLANNER_RESPONSE or CHECKPOINT step's token counts.
// input_tokens is uncached input, so total input is input_tokens + cache_read_tokens + cache_write_tokens.
func agyLine(sink usageSink, line []byte, f *meterFile, from time.Time) {
	if !bytes.Contains(line, []byte(`"PLANNER_RESPONSE"`)) && !bytes.Contains(line, []byte(`"CHECKPOINT"`)) {
		return
	}
	var v struct {
		Type             string    `json:"type"`
		StepIndex        int       `json:"step_index"`
		CreatedAt        time.Time `json:"created_at"`
		Model            string    `json:"model"`
		InputTokens      int64     `json:"input_tokens"`
		CacheReadTokens  int64     `json:"cache_read_tokens"`
		CacheWriteTokens int64     `json:"cache_write_tokens"`
		OutputTokens     int64     `json:"output_tokens"`
	}
	if json.Unmarshal(line, &v) != nil || (v.Type != "PLANNER_RESPONSE" && v.Type != "CHECKPOINT") || v.CreatedAt.IsZero() {
		return
	}
	if v.Model != "" {
		f.model = v.Model
	}
	model := v.Model
	if model == "" {
		model = f.model
	}
	if model == "" {
		model = "antigravity"
	}
	cacheIn := v.InputTokens + v.CacheReadTokens + v.CacheWriteTokens
	prov := tokenProviderForModel(model, "antigravity")
	key := "a:" + f.convID + ":" + strconv.Itoa(v.StepIndex) + ":" + v.Type
	sink.addEvent(key, "antigravity", prov, model, f.dir, f.convID, v.CreatedAt, v.InputTokens, v.OutputTokens, v.CacheReadTokens, v.CacheWriteTokens, cacheIn, from)
}

// forget drops minutes, buckets and replies older than from, and files not written to since.
func (m *tokenMeter) forget(from time.Time) {
	for p, f := range m.files {
		if f.mod.Before(from) {
			delete(m.files, p)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cut := from.Unix()
	for t := range m.minutes {
		if t < cut-60 {
			delete(m.minutes, t)
			delete(m.mstats, t)
			delete(m.mpstats, t)
		}
	}
	for bk := range m.buckets {
		if bk.TS < cut-60 {
			delete(m.buckets, bk)
			delete(m.bucketMod, bk)
		}
	}
	for k, t := range m.seenAt {
		if t < cut {
			delete(m.seenAt, k)
			delete(m.seen, k)
		}
	}
}

func (m *tokenMeter) todayDetail(now time.Time) tokenDayStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	y, mo, d := now.Date()
	midnight := time.Date(y, mo, d, 0, 0, 0, 0, now.Location()).Unix()
	var out tokenDayStats
	var byProv map[string]tokenDayStats
	for t, ms := range m.mstats {
		if t >= midnight {
			out.Tokens += ms.tokens
			out.Requests += ms.requests
			out.CacheRead += ms.cacheRead
			out.CacheWrite += ms.cacheWrite
			out.CacheInput += ms.cacheInput
			for prov, ps := range m.mpstats[t] {
				if ps.tokens <= 0 {
					continue
				}
				if byProv == nil {
					byProv = map[string]tokenDayStats{}
				}
				cur := byProv[prov]
				cur.Tokens += ps.tokens
				cur.Requests += ps.requests
				cur.CacheRead += ps.cacheRead
				cur.CacheWrite += ps.cacheWrite
				cur.CacheInput += ps.cacheInput
				byProv[prov] = cur
			}
		}
	}
	if len(byProv) > 0 {
		out.ByProvider = byProv
	}
	return out
}

func (m *tokenMeter) report(now time.Time) tokenReport {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := now.Unix() / 60 * 60
	r := tokenReport{Minute: cur, Recent: make([]int64, tokenRecent)}
	for i := range r.Recent {
		r.Recent[i] = m.minutes[cur-int64(tokenRecent-1-i)*60]
	}
	y, mo, d := now.Date()
	midnight := time.Date(y, mo, d, 0, 0, 0, 0, now.Location()).Unix()
	for t, n := range m.minutes {
		if t >= midnight {
			r.Today += n
		}
	}
	// The last two whole minutes and the one going on, by the time they cover.
	part := float64(now.Unix()-cur) / 60
	sum := m.minutes[cur] + m.minutes[cur-60] + m.minutes[cur-120]
	r.PerMinute = int64(float64(sum) / (2 + part))
	return r
}

// bucketsSince returns all 1-minute buckets modified after sinceSeq (or all
// in-memory live buckets when sinceSeq <= 0), plus resolved project metadata.
func (m *tokenMeter) bucketsSince(sinceSeq int64, now time.Time) tokenBucketsResponse {
	return m.bucketsSinceCursor(sinceSeq, 0, "", now)
}

// bucketsSinceCursor filters buckets using both sequence cursor and process
// instance ID so a restarted collector returns a full live snapshot even if its
// sequence has already caught up to or exceeded the hub's previous cursor.
// Buckets older than usageLiveHourFloor(now) are excluded so replay never
// overlaps hours already rolled up by usageDB.Maintain.
func (m *tokenMeter) bucketsSinceCursor(sinceSeq, sinceCacheSeq int64, sinceInst string, now time.Time) tokenBucketsResponse {
	liveFloor := usageLiveHourFloor(now)
	m.mu.Lock()
	inst := m.instanceID
	seq := m.bucketSeq
	effectiveSince := sinceSeq
	effectiveCacheSince := sinceCacheSeq
	if sinceInst != "" && sinceInst != inst {
		effectiveSince = 0
		effectiveCacheSince = 0
	}
	full := effectiveSince <= 0
	var out []usageBucket
	var dirs []string
	for bk, b := range m.buckets {
		if b.TS < liveFloor {
			continue
		}
		if full || m.bucketMod[bk] > effectiveSince {
			out = append(out, b)
			if b.Dir != "" {
				dirs = append(dirs, b.Dir)
			}
		}
	}
	var cacheCalls []cacheCallEvent
	for _, call := range m.cacheEvents {
		if call.Seq > effectiveCacheSince {
			cacheCalls = append(cacheCalls, call)
		}
	}
	cacheSeq := m.cacheSeq
	m.mu.Unlock()
	if out == nil {
		out = []usageBucket{}
	}
	return tokenBucketsResponse{
		Now:        now.Unix(),
		InstanceID: inst,
		Seq:        seq,
		Full:       full,
		Buckets:    out,
		Dirs:       m.dirs.snapshot(dirs),
		CacheSeq:   cacheSeq,
		CacheCalls: cacheCalls,
	}
}

// backfillSink collects historical hourly buckets in an isolated scan.
type backfillSink struct {
	buckets map[usageBucketKey]usageBucket
	seen    map[string]seenUsage
}

func (s *backfillSink) addEvent(key, agent, provider, model, dir, session string, at time.Time, inTok, outTok, cacheRead, cacheWrite, cacheInput int64, from time.Time) {
	tokens := inTok + outTok + cacheRead + cacheWrite
	if tokens <= 0 || at.Before(from) {
		return
	}
	nm := normalizeUsageModel(model)
	var dIn, dOut, dCR, dCW, dReq int64
	if prev, ok := s.seen[key]; ok {
		if tokens <= prev.tokens {
			return
		}
		if prev.agent != "" {
			agent = prev.agent
		}
		if prev.model != "" {
			nm = prev.model
		}
		if prev.dir != "" {
			dir = prev.dir
		}
		dIn = max(int64(0), inTok-prev.inTok)
		dOut = max(int64(0), outTok-prev.outTok)
		dCR = max(int64(0), cacheRead-prev.cacheRead)
		dCW = max(int64(0), cacheWrite-prev.cacheWrite)
		s.seen[key] = seenUsage{
			agent:      agent,
			model:      nm,
			dir:        dir,
			tokens:     tokens,
			inTok:      max(prev.inTok, inTok),
			outTok:     max(prev.outTok, outTok),
			cacheRead:  max(prev.cacheRead, cacheRead),
			cacheWrite: max(prev.cacheWrite, cacheWrite),
		}
	} else {
		dIn, dOut, dCR, dCW, dReq = inTok, outTok, cacheRead, cacheWrite, 1
		s.seen[key] = seenUsage{
			agent:      agent,
			model:      nm,
			dir:        dir,
			tokens:     tokens,
			inTok:      inTok,
			outTok:     outTok,
			cacheRead:  cacheRead,
			cacheWrite: cacheWrite,
		}
	}
	hrKey := at.Unix() / 3600 * 3600
	bk := usageBucketKey{TS: hrKey, Agent: agent, Model: nm, Dir: dir}
	b := s.buckets[bk]
	b.TS = hrKey
	b.Step = 3600
	b.Agent = agent
	b.Model = nm
	b.Dir = dir
	b.InTok += dIn
	b.OutTok += dOut
	b.CacheRead += dCR
	b.CacheWrite += dCW
	b.Req += dReq
	s.buckets[bk] = b
}

// backfill scans transcripts modified within the last `days` days (1..30) and
// returns hourly-aggregated buckets without mutating live tokenMeter state.
func (m *tokenMeter) backfill(days int, now time.Time) tokenBucketsResponse {
	if days < 1 {
		days = 7
	}
	if days > 30 {
		days = 30
	}
	y, mo, d := now.Date()
	from := time.Date(y, mo, d, 0, 0, 0, 0, now.Location()).AddDate(0, 0, -days)
	sink := &backfillSink{
		buckets: map[usageBucketKey]usageBucket{},
		seen:    map[string]seenUsage{},
	}

	walkOne := func(root string, parse lineParser) {
		filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
			if err != nil || de.IsDir() || !strings.HasSuffix(p, ".jsonl") {
				return nil
			}
			fi, err := de.Info()
			if err != nil || fi.ModTime().Before(from) {
				return nil
			}
			f := &meterFile{parse: parse}
			readTranscriptFile(sink, p, f, fi.Size(), from)
			return nil
		})
	}

	walkOne(filepath.Join(claudeRoot(m.home), "projects"), claudeLine)
	// Walk Codex session date folders from (from - 7d) to catch multi-day sessions.
	codex := filepath.Join(codexRoot(m.home), "sessions")
	codexStart := from.AddDate(0, 0, -tokenCodexLookback)
	cy, cmo, cd := codexStart.Date()
	for day := time.Date(cy, cmo, cd, 0, 0, 0, 0, now.Location()); !day.After(now); day = day.AddDate(0, 0, 1) {
		walkOne(filepath.Join(codex, day.Format("2006/01/02")), codexLine)
	}
	ws := m.agyWorkspaceLookup(now)
	seenAgy := map[string]bool{}
	for _, root := range agyRoots(m.home) {
		brain := filepath.Join(root, "brain")
		if seenAgy[brain] {
			continue
		}
		seenAgy[brain] = true
		entries, err := os.ReadDir(brain)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p, fi, ok := agyTranscriptPath(filepath.Join(brain, e.Name()))
			if !ok || fi.ModTime().Before(from) {
				continue
			}
			dir := ws[e.Name()]
			f := &meterFile{parse: agyLine, convID: e.Name(), dir: dir, dirDone: dir != ""}
			readTranscriptFile(sink, p, f, fi.Size(), from)
		}
	}

	out := make([]usageBucket, 0, len(sink.buckets))
	var dirs []string
	for _, b := range sink.buckets {
		out = append(out, b)
		if b.Dir != "" {
			dirs = append(dirs, b.Dir)
		}
	}
	return tokenBucketsResponse{
		Now:     now.Unix(),
		Buckets: out,
		Dirs:    m.dirs.snapshot(dirs),
	}
}

const tokenBucketsPath = "/api/tokens/buckets"

// getTokenBuckets serves this machine's changed 1m buckets (or a one-shot
// hourly backfill when ?backfill_days=N is requested). Routed to nodes via ?machine=.
func (s *Server) getTokenBuckets(w http.ResponseWriter, r *http.Request) {
	if s.sysmon == nil || s.sysmon.meter == nil {
		writeJSON(w, 503, map[string]any{"error": "这台电脑没在采样"})
		return
	}
	q := r.URL.Query()
	now := time.Now()
	if raw := strings.TrimSpace(q.Get("backfill_days")); raw != "" {
		days, err := strconv.Atoi(raw)
		if err != nil || days <= 0 {
			days = 7
		}
		writeJSON(w, 200, s.sysmon.meter.backfill(days, now))
		return
	}
	since, _ := strconv.ParseInt(q.Get("since"), 10, 64)
	sinceCache, _ := strconv.ParseInt(q.Get("cache_since"), 10, 64)
	sinceInst := strings.TrimSpace(q.Get("instance"))
	writeJSON(w, 200, s.sysmon.meter.bucketsSinceCursor(since, sinceCache, sinceInst, now))
}
