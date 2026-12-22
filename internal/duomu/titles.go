package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Each agent names its own session: claude puts the topic in the terminal
// title, codex keeps thread names in session_index.jsonl, antigravity keeps
// titles in conversation_summaries.db. Those beat names like "agy-1".
// The files live on the agent's machine, so every machine reads its own and
// the hub collects them from the nodes.

var genericTitles = map[string]bool{"": true, "claude": true, "claude code": true, "codex": true, "agy": true, "antigravity": true, "bash": true, "zsh": true}

// titleRunes caps a title by characters, not bytes, so a Chinese one isn't cut at a third.
const titleRunes = 60

// spinnerGlyph is what an agent puts before the topic in its terminal title to
// show it's busy or idle: braille spinner frames and claude's "✳"-style stars.
// A title's own leading emoji or bracket ("🟢 [下载] …") is part of the name.
func spinnerGlyph(r rune) bool {
	return unicode.IsSpace(r) || r >= 0x2800 && r <= 0x28FF || r >= 0x2722 && r <= 0x273D || r == '·' || r == '*'
}

// cleanTitle drops the spinner/status glyphs claude puts in front of the topic.
func cleanTitle(t string) string {
	t = strings.TrimSpace(strings.TrimLeftFunc(t, spinnerGlyph))
	if genericTitles[strings.ToLower(t)] {
		return ""
	}
	if r := []rune(t); len(r) > titleRunes {
		t = strings.TrimSpace(string(r[:titleRunes])) + " …"
	}
	return t
}

var agyTitles struct {
	sync.Mutex
	at time.Time
	m  map[string]string
}

func (s *Server) agyTitle(id string) string {
	agyTitles.Lock()
	defer agyTitles.Unlock()
	if time.Since(agyTitles.at) > 5*time.Second {
		agyTitles.at = time.Now()
		m := map[string]string{}
		path := filepath.Join(s.agyCLIHome(), "conversation_summaries.db")
		if isFile(path) {
			if db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(2000)"); err == nil {
				if rows, err := db.Query(`SELECT conversation_id, title FROM conversation_summaries WHERE last_modified_time > ?`,
					time.Now().Add(-7*24*time.Hour).UTC().Format("2006-01-02 15:04:05")); err == nil {
					for rows.Next() {
						var cid, t string
						if rows.Scan(&cid, &t) == nil {
							m[cid] = t
						}
					}
					rows.Close()
				}
				db.Close()
			}
		}
		agyTitles.m = m
	}
	return agyTitles.m[id]
}

// paneSession is what a machine knows about one of its agents' sessions.
type paneSession struct {
	Title       string     `json:"title,omitempty"`
	Session     string     `json:"session,omitempty"` // id to resume it by
	Run         *[2]string `json:"run,omitempty"`     // model, effort it was started with or switched to
	RunModelAt  time.Time  `json:"run_model_at,omitzero"`
	RunEffortAt time.Time  `json:"run_effort_at,omitzero"`
	// WorkDir: the checkout its transcript last worked in, and WorkRepo the
	// repository that checkout belongs to (session_workdir.go). Empty: the
	// pane's own directory.
	WorkDir  string `json:"work_dir,omitempty"`
	WorkRepo string `json:"work_repo,omitempty"`
	// Ran: the model and effort its latest reply used, from its own log. It
	// beats Run unless an explicit in-session switch happened more recently.
	Ran         *[2]string `json:"ran,omitempty"`
	RanAt       time.Time  `json:"ran_at,omitzero"`
	RanEffortAt time.Time  `json:"ran_effort_at,omitzero"`
	// Context: how full its context window is, from the same log.
	Context *ctxUsage `json:"context,omitempty"`
	// HumanAt: when the human last wrote in it, else when it started (humanAt).
	HumanAt time.Time `json:"human_at,omitzero"`
	// ActivityAt: latest transcript file modification or human message time.
	ActivityAt time.Time `json:"activity_at,omitzero"`
	// Archived: its agent's own archive has it (archived.go).
	Archived bool `json:"archived,omitempty"`
	// Scheduled: has an active scheduled task / automation (session_meta.go).
	Scheduled bool `json:"scheduled,omitempty"`
	// Pinned: pinned in its agent's own sidebar (session_meta.go).
	Pinned bool `json:"pinned,omitempty"`
	// Gen: the pane's foreground process group, which a write names as its
	// target along with Session (pane_guard.go).
	Gen string `json:"gen,omitempty"`
	// PendingSwitch: model/effort switch queued while this session is busy.
	PendingSwitch *pendingModelSwitch `json:"pending_switch,omitempty"`
	SwitchFailure *modelSwitchFailure `json:"switch_failure,omitempty"`
}

// localSessions maps this machine's agent panes (local ids) to their sessions.
// prev is the last good answer: a failed process read keeps its Gen.
func (s *Server) localSessions(ctx context.Context, paths projectPaths, prev map[string]paneSession) map[string]paneSession {
	out := map[string]paneSession{}
	agents, _, err := s.herdr.AgentsListed(withScopedAgentRoutes(withCachedLists(ctx)), "")
	if err != nil {
		return nil // a failed refresh must not replace the last good metadata
	}
	if panes, _, err := s.herdr.PanesListed(withCachedLists(ctx), ""); err == nil {
		alive := map[string]bool{}
		for _, p := range panes {
			alive[p.ID] = true
			if _, machine := split(p.ID); machine == "" {
				cwd := p.workingDir()
				paths[cwd] = s.projectPath(cwd)
			}
		}
		s.herdr.pruneRuns(alive, func(m string) bool { return m == "" })
		s.agy.prune(alive)
		s.prunePendingSwitches(alive)
		s.contextLaunches.Range(func(key, _ any) bool {
			if !alive[key.(string)] {
				s.contextLaunches.Delete(key)
			}
			return true
		})
	}
	archived := s.archivedIDs()
	var codexAuto, codexPin map[string]bool
	claudeSched := map[string]map[string]bool{}
	claudeScheduled := func(dir, session string) bool {
		if dir == "" || session == "" {
			return false
		}
		m, ok := claudeSched[dir]
		if !ok {
			m = claudeScheduledIn(dir)
			claudeSched[dir] = m
		}
		return m[session]
	}
	for _, a := range agents {
		local, machine := split(a.PaneID)
		if machine != "" {
			continue
		}
		sess := s.paneSessionOf(ctx, local, a)
		kind := deref(a.Agent)
		var t string
		switch kind {
		case "codex":
			if a.Session != nil && a.Session.Value != "" {
				t = s.codexThreadName(sess)
			}
		case "agy":
			t = s.agyTitle(sess)
		}
		if t = cleanTitle(t); t == "" {
			tt := a.TerminalTitle
			if kind == "codex" {
				// codex titles its terminal "<thread name> | <user>"
				if i := strings.LastIndex(tt, " | "); i > 0 {
					tt = tt[:i]
				}
			}
			t = cleanTitle(tt)
		}
		if s.isWorkbenchRouterDir(deref(a.Cwd)) {
			t = "Duomu"
		}
		// Read pendingSwitch BEFORE RunWithSwitch (reverse of writer order:
		// RememberRunSwitch -> clearPendingSwitch) so a snapshot can never
		// publish (old Run, nil PendingSwitch).
		pending, failure := s.pendingSwitchState(local)
		run, runAt, _ := s.herdr.RunWithSwitch(local)
		ps := paneSession{
			Title:         t,
			Session:       sess,
			Run:           run,
			RunModelAt:    runAt[0],
			RunEffortAt:   runAt[1],
			Archived:      archived[sess],
			PendingSwitch: pending,
			SwitchFailure: failure,
		}
		if gen, _, err := s.herdr.paneGen(ctx, a.PaneID); err == nil {
			ps.Gen = gen
		} else if !isPaneChanged(err) {
			ps.Gen = prev[local].Gen
		}
		if sess != "" {
			switch kind {
			case "codex":
				if codexAuto == nil {
					codexAuto = s.codexScheduledIDs()
					codexPin = s.codexPinnedIDs()
				}
				ps.Scheduled = codexAuto[sess]
				ps.Pinned = codexPin[sess]
			case "claude":
				ps.Scheduled = claudeScheduled(deref(a.Cwd), sess)
			}
		}
		if sess != "" && (kind == "claude" || kind == "codex" || kind == "agy") {
			path, u := s.paneContext(ctx, kind, sess, local, deref(a.Cwd), 0)
			if work := s.sidebarWorkDir(path, kind, deref(a.Cwd), time.Now()); work.Checkout != "" {
				ps.WorkDir, ps.WorkRepo = work.Checkout, work.Repo
				paths[work.Checkout] = s.projectPath(work.Checkout) // its Git goes out with the pane's
			}
			ps.HumanAt = humanAt(path, kind)
			ps.ActivityAt = sessionActivityAt(path, ps.HumanAt)
			if u.Used > 0 || u.Model != "" || u.Effort != "" {
				if u.Model != "" || u.Effort != "" {
					ps.Ran = &[2]string{u.Model, u.Effort}
					ps.RanAt = u.ranAt
					ps.RanEffortAt = u.effortAt
				}
				if u.Used > 0 {
					ps.Context = &ctxUsage{Used: u.Used, Window: u.Window}
				}
			}
		}
		if t != "" || sess != "" || ps.WorkDir != "" || run != nil || ps.Context != nil || !ps.HumanAt.IsZero() || !ps.ActivityAt.IsZero() || ps.Gen != "" || ps.PendingSwitch != nil {
			out[local] = ps
		}
	}
	return out
}

// paneSessionOf is the session id a page is shown for the agent in a local
// pane: what /api/titles reports, and what a write's target is checked
// against.
func (s *Server) paneSessionOf(ctx context.Context, local string, a Agent) string {
	sess := ""
	if a.Session != nil && !strings.ContainsAny(a.Session.Value, "/") {
		sess = a.Session.Value
	}
	switch deref(a.Agent) {
	case "codex":
		if a.Session != nil && a.Session.Kind == "path" {
			sess = sessionID(a.Session.Kind, a.Session.Value)
		}
		if a.Session == nil || a.Session.Value == "" {
			sess = s.codexPaneSession(a)
		}
	case "agy":
		sessKind, value := "", ""
		if a.Session != nil {
			sessKind, value = a.Session.Kind, a.Session.Value
		}
		_, sess = s.agyPaneSession(ctx, local, deref(a.Cwd), sessKind, value)
	}
	return sess
}

func (s *Server) sessionUsage(kind, session string) *ctxUsage {
	_, u := s.paneContext(context.Background(), kind, session, "", "", 0)
	if u.Used == 0 && u.Model == "" && u.Effort == "" {
		return nil
	}
	return &u
}

// getTitles answers for this machine. The hub sends its remembered sessions
// and directories for archive, scheduling and project metadata.
func (s *Server) getTitles(w http.ResponseWriter, r *http.Request) {
	sessions := s.titlesFor("", r.Context())
	paths := make(projectPaths)
	maps.Copy(paths, cachedProjectPaths(""))
	for _, dir := range r.URL.Query()["project_path"] {
		paths[dir] = s.projectPath(dir)
	}
	writeJSON(w, 200, map[string]any{
		"git_dirs":      s.gitForProjectPaths(paths),
		"sessions":      sessions,
		"project_paths": paths.changed(),
		"archived":      s.archivedAmong(splitIDs(r.URL.Query().Get("archived"))),
		"pinned":        s.codexPinnedList(),
		"scheduled":     s.scheduledList(r.URL.Query()["dir"]),
	})
}

// titlesFor returns the cached titles of one machine ("" = this one) and
// refreshes them in the background, so building the state never waits.
type titleCache struct {
	at           time.Time
	fetchedAt    time.Time // when m was last successfully replaced on the current connection
	version      uint64    // increments only when a refresh successfully replaces m
	invalidation uint64    // invalidates a refresh started before a node attachment
	m            map[string]paneSession
	loading      bool
	// archived: those of its ended sessions it says are archived (nil: it didn't say).
	archived     map[string]bool
	pinned       map[string]bool
	scheduled    map[string]bool
	projectPaths projectPaths
	gitDirs      sessionGitDirs
}

var titles = struct {
	sync.Mutex
	by map[string]*titleCache
}{by: map[string]*titleCache{}}

func cachedPaneSession(paneID string) paneSession {
	pane, machine := split(paneID)
	titles.Lock()
	defer titles.Unlock()
	if cache := titles.by[machine]; cache != nil {
		return cache.m[pane]
	}
	return paneSession{}
}

func forgetLocalTitles() {
	forgetMachineTitles("")
}

func forgetMachineTitles(machine string) {
	titles.Lock()
	if c := titles.by[machine]; c != nil {
		c.at = time.Time{}
		if machine != "" {
			c.fetchedAt = time.Time{}
			c.invalidation++
		}
	}
	titles.Unlock()
}

func sessionActivityAt(path string, human time.Time) time.Time {
	if path == "" {
		return time.Time{}
	}
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	at := fi.ModTime()
	if human.After(at) {
		at = human
	}
	return at
}

func (s *Server) titlesFor(machine string, ctx context.Context) map[string]paneSession {
	m, _ := s.titlesForVersion(machine, ctx)
	return m
}

// titlesForVersion also returns the successful metadata refresh version that
// produced m, so consumers can tell a cached copy from a new observation.
func (s *Server) titlesForVersion(machine string, ctx context.Context) (map[string]paneSession, uint64) {
	m, ver, _ := s.titlesForVersionAt(machine, ctx)
	return m, ver
}

// titlesForVersionAt atomically returns the cached sessions, refresh version,
// and the timestamp of the last successful refresh on this connection.
func (s *Server) titlesForVersionAt(machine string, ctx context.Context) (map[string]paneSession, uint64, time.Time) {
	titles.Lock()
	c := titles.by[machine]
	if c == nil {
		c = &titleCache{}
		titles.by[machine] = c
	}
	stale := time.Since(c.at) > 4*time.Second && !c.loading
	if stale {
		c.loading = true
	}
	m, version, fetchedAt, invalidation := c.m, c.version, c.fetchedAt, c.invalidation
	titles.Unlock()
	if !stale {
		return m, version, fetchedAt
	}
	load := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		var got map[string]paneSession
		var archived, pinned, scheduled map[string]bool
		var paths projectPaths
		var gitDirs sessionGitDirs
		if machine == "" {
			paths = make(projectPaths)
			got = s.localSessions(ctx, paths, m)
			gitDirs = s.gitForProjectPaths(paths)
		} else if client, err := s.herdr.Client(machine); err == nil {
			q := url.Values{}
			q.Set("archived", strings.Join(s.endedOn(machine), ","))
			for _, dir := range s.endedClaudeDirsOn(machine) {
				q.Add("dir", dir)
			}
			for _, dir := range s.endedProjectDirsOn(machine) {
				q.Add("project_path", dir)
			}
			u := "http://node/api/titles?" + q.Encode()
			req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
			if resp, err := client.Do(req); err == nil {
				var body struct {
					Sessions     map[string]paneSession `json:"sessions"`
					Archived     *[]string              `json:"archived"`
					Pinned       *[]string              `json:"pinned"`
					Scheduled    *[]string              `json:"scheduled"`
					ProjectPaths projectPaths           `json:"project_paths"`
					GitDirs      sessionGitDirs         `json:"git_dirs"`
				}
				if err := json.NewDecoder(resp.Body).Decode(&body); err == nil {
					paths, gitDirs = body.ProjectPaths, body.GitDirs
					if body.Sessions != nil {
						got = body.Sessions
						if body.Archived != nil {
							archived = map[string]bool{}
							for _, id := range *body.Archived {
								archived[id] = true
							}
						}
						if body.Pinned != nil {
							pinned = map[string]bool{}
							for _, id := range *body.Pinned {
								pinned[id] = true
							}
						}
						if body.Scheduled != nil {
							scheduled = map[string]bool{}
							for _, id := range *body.Scheduled {
								scheduled[id] = true
							}
						}
					}
				}
				resp.Body.Close()
			}
		}
		titles.Lock()
		if c.invalidation != invalidation {
			c.loading = false
			titles.Unlock()
			return
		}
		c.at = time.Now()
		if got != nil {
			c.m, c.archived, c.pinned, c.scheduled, c.projectPaths, c.gitDirs = got, archived, pinned, scheduled, paths, gitDirs
			c.fetchedAt = c.at
			c.version++
		}
		titles.Unlock()
		// A session ending during backfill can already use the published paths.
		if machine != "" {
			s.rememberProjectPaths(machine, paths)
		}
		titles.Lock()
		c.loading = false
		titles.Unlock()
	}
	if m == nil {
		load() // first time: worth the wait
		titles.Lock()
		m, version, fetchedAt = c.m, c.version, c.fetchedAt
		titles.Unlock()
		return m, version, fetchedAt
	}
	go load()
	return m, version, fetchedAt
}

// freeName picks an unused handle like "claude-2" for an agent the human
// didn't name; the UI shows the session's title instead.
func (s *Server) freeName(ctx context.Context, kind string) string {
	base := kind
	if base == "antigravity" {
		base = "agy"
	}
	taken := map[string]bool{}
	if agents, err := s.herdr.Agents(ctx); err == nil {
		for _, a := range agents {
			taken[deref(a.Name)] = true
		}
	}
	for i := 1; ; i++ {
		if n := base + "-" + strconv.Itoa(i); !taken[n] {
			return n
		}
	}
}
