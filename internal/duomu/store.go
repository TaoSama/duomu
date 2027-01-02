package duomu

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Durable state for the super-agent: the trigger inbox, threads, workers,
// the human-facing conversation, timers, source policies and settings.
// It lives in one JSON file so the router/worker sessions (compute) can be
// restarted at any time without losing what the system knows (state).

type Thread struct {
	ID          string    `json:"id"`
	Title       string    `json:"title,omitempty"`
	Subscribers []string  `json:"subscribers"`
	LastAt      time.Time `json:"last_at"`
	Triggers    []string  `json:"triggers"`
}

type workerBusyPhase uint8

const (
	busyPhaseNone        workerBusyPhase = iota // default / idle / legacy active before restart
	busyPhaseQuietResume                        // quiet auto-answer in flight; preserve round BusySince across brief idle redraw
	busyPhaseHumanPaused                        // explicitly waiting on human; next active state must start a fresh round
)

type Worker struct {
	Name        string       `json:"name"`
	Kind        string       `json:"kind"`
	Machine     string       `json:"machine,omitempty"` // "" = the hub's own machine
	Cwd         string       `json:"cwd"`
	Project     *taskProject `json:"project,omitempty"`
	Task        string       `json:"task"`
	Thread      string       `json:"thread"`
	PaneID      string       `json:"pane_id,omitempty"`
	WorkspaceID string       `json:"workspace_id,omitempty"`
	CreatedBy   string       `json:"created_by"`
	CreatedAt   time.Time    `json:"created_at"`
	InstanceID  string       `json:"instance_id,omitempty"`
	Model       string       `json:"model,omitempty"`  // asked for when spawned (empty: the default)
	Effort      string       `json:"effort,omitempty"` // likewise
	// Alias is the shell alias it was launched through ("" none; nil for
	// workers from before). A resume goes through it again: an alias may
	// point the agent at another config directory, where its conversation is.
	Alias *string `json:"alias,omitempty"`
	// Run is the model and effort it was launched with, settings' defaults
	// applied; "" is the agent's own default. Nil for workers from before.
	Run          *[2]string `json:"run,omitempty"`
	Status       string     `json:"status"` // starting | working | idle | done | blocked | unknown | gone | failed
	BusySince    time.Time  `json:"busy_since,omitzero"`
	Note         string     `json:"note,omitempty"`
	LastReport   string     `json:"last_report,omitempty"`
	ReportAt     time.Time  `json:"report_at,omitempty"`
	Ended        bool       `json:"ended,omitempty"`
	EndedAt      time.Time  `json:"ended_at,omitzero"`
	ShellCleanup string     `json:"shell_cleanup,omitempty"` // "" | "pending" | "done": guarded cleanup of a failed or exited worker's leftover pane ("done": closed, kept in use, or gone)
	launching    bool       // the launch has yet to publish or clean up its pane
	stopping     bool       // pause scheduling until a stop request returns
	Stopped      bool             `json:"stopped,omitempty"`     // explicitly stopped by the user or Router
	StopReason   workerStopReason `json:"stop_reason,omitempty"` // manual | idle | retry | handover
	DiedMidTurn  bool             `json:"died_mid_turn,omitempty"` // exited with work under way, and nobody has opened it since
	ExitKnown    bool             `json:"exit_known,omitempty"`    // a person closed its pane from the page, or read its record before the exit was confirmed
	Hibernated   bool             `json:"hibernated,omitempty"`  // ended losslessly by idle worker GC; resumable via --resume
	// Session is its agent's conversation id, kept after it stops so a later
	// `spawn --resume` can carry on where it left off.
	Session          string `json:"session,omitempty"`
	StopSession      string `json:"stop_session,omitempty"`      // conversation this worker may interrupt or close
	FirstSession     string `json:"first_session,omitempty"`     // first session observed for a fresh launch
	SessionConfirmed bool   `json:"session_confirmed,omitempty"` // Codex session was observed at runtime
	CompletionSeq    uint64 `json:"completion_seq,omitempty"`
	// LarkRequestTrigger anchors reports from a worker dispatched for a Feishu request.
	LarkRequestTrigger string `json:"lark_request_trigger,omitempty"`
	// Topic is the topic it was spawned under (topics.go).
	Topic string `json:"topic,omitempty"`
	// SummaryTitle is a prompt-free, length-capped title derived from the real
	// user request at dispatch time. For a Feishu worker the Task body is a role
	// brief rather than the request, so the sidebar summary uses this instead.
	SummaryTitle string `json:"summary_title,omitempty"`
	// Conv is the extension conversation it answers ("" for other workers):
	// each turn's last message goes back there instead of to the Router.
	Conv              string    `json:"conv,omitempty"`
	BotAgentLaunch    string    `json:"bot_agent_launch,omitempty"`
	// SharedWith is the Feishu user whose question brought knowledge-base
	// material into this session. Nobody else's question goes to it.
	SharedWith        string    `json:"shared_with,omitempty"`
	SharedPolicy      string    `json:"shared_policy,omitempty"` // digest of the settings and departments at the first lookup
	BotAgentRetiring  bool      `json:"bot_agent_retiring,omitempty"`
	ConvTrigger       string    `json:"conv_trigger,omitempty"`
	ConvAttempt       uint64    `json:"conv_attempt,omitempty"`
	ConvStartedAt     time.Time `json:"conv_started_at,omitzero"`
	ConvProgressAt    time.Time `json:"conv_progress_at,omitzero"`
	ConvProgressRef   string    `json:"conv_progress_ref,omitempty"`
	ConvProgressMsgID string    `json:"conv_progress_msg_id,omitempty"`
	// BackgroundLog is how long its log was when background work was last seen
	// on its screen during the current request: 0 for never.
	BackgroundLog     int64     `json:"background_log,omitempty"`
	FollowedFallback  bool      `json:"followed_fallback,omitempty"`
	FallbackGen       uint64    `json:"fallback_gen,omitempty"`
	LastFailedTrigger string    `json:"last_failed_trigger,omitempty"`
	// Overtaken: its conversation got an answer out after RuntimeError was set.
	// The failed request keeps its card, the session is no longer shown failing.
	Overtaken bool `json:"overtaken,omitempty"`
	Restricted        bool      `json:"restricted,omitempty"`
	// OwnerSession answers only the account owner in its Feishu conversation, see servesOwner.
	OwnerSession bool `json:"owner_session,omitempty"`
	AskPermissions   bool      `json:"ask_permissions,omitempty"`
	RestrictedLaunch bool      `json:"restricted_launch,omitempty"` // started with explicit CLI restrictions
	// DraftTrigger identifies a dedicated draft turn independently of the in-memory draft's lifetime.
	DraftTrigger string `json:"draft_trigger,omitempty"`
	// SearchExcluded is a sticky fence set whenever this worker is bound to,
	// subscribes to, or receives content from an external, draft, or restricted
	// context. Unsubscribing, stopping, retiring, or hibernating never clears
	// it so the worker's historical session stays excluded from private search.
	SearchExcluded bool `json:"search_excluded,omitempty"`
	// CwdFallback records why the worker started in home, including after a restart.
	CwdFallback        string `json:"cwd_fallback,omitempty"`
	dialogReadFailures int
	dialogGoneChecks   int
	quietAsk           bool // computed on the browser snapshot
	askMuted           bool // computed on the browser snapshot
	compacting         bool // live compaction observed on the pane without changing persisted Status
	busyPhase          workerBusyPhase
	// ResumeAt is when Duomu tells it to carry on after its agent stopped
	// on an error that passes (worker_resume.go); Resumed counts those in a row.
	ResumeAt      time.Time `json:"resume_at,omitempty"`
	Resumed       int       `json:"resumed,omitempty"`
	LastError       string    `json:"last_error,omitempty"`
	LastTurnOutcome string    `json:"last_turn_outcome,omitempty"` // "" | "ok" | "blocked" | "error"
	ErrorRetries    int       `json:"error_retries,omitempty"`
	RuntimeError  bool      `json:"runtime_error,omitempty"` // agent stopped and needs intervention
	RetryBrief    string    `json:"retry_brief,omitempty"`   // rejected initial trigger waiting to be submitted again
	ResumeProbe   string    `json:"resume_probe,omitempty"`  // read-back marker saved before sending
	TurnAt        time.Time `json:"turn_at,omitempty"`       // latest known start of the current turn
	resumeSending bool
	workingSeenAt time.Time // last tick that saw this worker actively working

	Background *workerBackgroundWait `json:"background_wait,omitempty"`

	// OutboxLockProtocol records that this worker instance was spawned after
	// isolated report outbox GC locking was enabled, so no pre-upgrade non-locking
	// CLI process can write to its worker-homes/<instanceID> directory.
	OutboxLockProtocol bool `json:"outbox_lock_protocol,omitempty"`

	// Managed git worktree metadata (worktree.go, worktree_hub.go).
	WorktreeRepo         string    `json:"worktree_repo,omitempty"`
	WorktreePath         string    `json:"worktree_path,omitempty"`
	WorktreeBranch       string    `json:"worktree_branch,omitempty"`
	WorktreeManaged      bool      `json:"worktree_managed,omitempty"`
	WorktreeReclaimAfter time.Time `json:"worktree_reclaim_after,omitzero"`
	WorktreeReclaimedAt  time.Time `json:"worktree_reclaimed_at,omitzero"`
	WorktreeReclaimNote  string    `json:"worktree_reclaim_note,omitempty"`
}

// markEnded preserves the first end time if cleanup revisits an ended worker.
func (w *Worker) markEnded(at time.Time) {
	if !w.Ended {
		w.Ended, w.EndedAt = true, at
	}
	w.BusySince = time.Time{}
	w.compacting = false
	w.busyPhase = busyPhaseNone
}

// midTurn says whether its agent still had work under way, going by the last
// status seen. Conversation and draft turns report their own failure, and a
// person who closed the pane or read its record knows.
func (w *Worker) midTurn() bool {
	return w.Conv == "" && w.DraftTrigger == "" && !w.ExitKnown &&
		(w.Status == "working" || w.Status == "blocked" || w.compacting || !w.ResumeAt.IsZero() || w.Background.working())
}

func (w *Worker) retentionStart() time.Time {
	if w.EndedAt.IsZero() {
		return w.CreatedAt // workers saved before ended_at was recorded
	}
	return w.EndedAt
}

// workerBackgroundWait keeps a pending turn and its stall warning across hub restarts.
type workerBackgroundWait struct {
	Hash    string    `json:"hash,omitempty"`
	Since   time.Time `json:"since"`
	StopAt  time.Time `json:"stop_at,omitempty"` // turn-stop time when live working was seen recently
	Stalled bool      `json:"stalled,omitempty"`
	Open    bool      `json:"open,omitempty"` // the agent's log says its turn is not over
	clearAt time.Time // require a fresh confirmation after a restart
}

// working: something still runs, beyond the short settle wait every turn ends with.
func (b *workerBackgroundWait) working() bool {
	return b != nil && (b.Open || b.clearAt.IsZero())
}

// SearchHit is one matched item across chat, worker, topic, memory, or file search.
type SearchHit struct {
	ID      string          `json:"id"`
	Role    string          `json:"role"`
	At      time.Time       `json:"at"`
	Snippet string          `json:"snippet"`
	Topic   string          `json:"topic,omitempty"`
	Kind    string          `json:"kind,omitempty"`
	Title   string          `json:"title,omitempty"`
	Thread  string          `json:"thread,omitempty"`
	Route   json.RawMessage `json:"route,omitempty"`
	Score   float64         `json:"score,omitempty"`
}

// SearchResult is the response payload of GET /api/super/search.
type SearchResult struct {
	Query              string            `json:"query"`
	Results            []SearchHit       `json:"results"`
	Total              int               `json:"total"`
	HasMore            bool              `json:"has_more"`
	Scope              string            `json:"scope,omitempty"`
	Project            string            `json:"project,omitempty"`
	StrictProjectScope bool              `json:"strict_project_scope,omitempty"`
	NextCursor         string            `json:"next_cursor,omitempty"`
	Workers            []WorkerSearchHit `json:"workers,omitempty"`
}

// A Quote is what a reply answers: a message of yours, a worker's work, a timer.
type Quote struct {
	Entry  string `json:"entry,omitempty"`  // your message it answers
	Worker string `json:"worker,omitempty"` // or the worker it is about
	Who    string `json:"who"`              // 你 | the worker's name | 定时
	Text   string `json:"text"`
}

type Timer struct {
	ID            string       `json:"id"`
	Spec          string       `json:"spec"` // "in 30m" | "every 2h" | "daily 09:00[,18:00]" | "weekdays 09:00[,18:00]" | "weekly mon,thu 09:00[,18:00]" | "at 2026-11-18 09:00"
	Thread        string       `json:"thread"`
	Target        string       `json:"target,omitempty"` // worker name; empty = router
	Topic         string       `json:"topic,omitempty"`
	Title         string       `json:"title,omitempty"` // short purpose shown in lists; derived from Text when not given
	Text          string       `json:"text"`
	NextRun       time.Time    `json:"next_run"`
	LastRun       *time.Time   `json:"last_run,omitempty"`
	Enabled       bool         `json:"enabled"`
	Paused        bool         `json:"paused,omitempty"`
	PausedAt      *time.Time   `json:"paused_at,omitempty"`
	Owner         string       `json:"owner,omitempty"`
	Timezone      string       `json:"timezone,omitempty"`
	CreatedAt     time.Time    `json:"created_at,omitzero"`
	DecisionID    string       `json:"decision_id,omitempty"` // internal auto-pick timer; hidden from ordinary timer APIs
	WakeOn        *WatchFilter `json:"wake_on,omitempty"`
	LinkedWatchID string       `json:"linked_watch_id,omitempty"`
	WakeGen       int          `json:"wake_gen,omitempty"`
	// LarkRequestTrigger is the owner's Feishu request whose assistant set it: the answer goes back there.
	LarkRequestTrigger string `json:"lark_request_trigger,omitempty"`

	wakeOnRe *regexp.Regexp
}

// isActive reports whether t is enabled and not paused (eligible to fire or wake).
func (t *Timer) isActive() bool {
	return t != nil && t.Enabled && !t.Paused
}

// Policy is the deterministic fast-path filter for one trigger source.
type Policy struct {
	Source string   `json:"source"` // e.g. webhook:github, webhook:feishu, webhook:*
	Action string   `json:"action"` // respond | candidate | ignore
	Allow  []string `json:"allow,omitempty"`
}

// WorkerAgentSettings holds the launch options shared by worker settings and bot profiles.
type WorkerAgentSettings struct {
	WorkerModel   string `json:"worker_model,omitempty"`
	WorkerEffort  string `json:"worker_effort,omitempty"`
	WorkerKind    string `json:"worker_kind"`
	WorkerCwd     string `json:"worker_cwd"`
	WorkerMachine string `json:"worker_machine"`
	WorkerAlias   string `json:"worker_alias,omitempty"`
}

func (s *WorkerAgentSettings) aliasOwnsModel() {
	if s.WorkerAlias != "" {
		s.WorkerModel = ""
	}
}

type Settings struct {
	WorkerAgentSettings
	RouterKind string   `json:"router_kind"`
	RouterArgs []string `json:"router_args,omitempty"`
	// RouterMachine: the computer Duomu itself runs on, "" for the hub.
	RouterMachine string `json:"router_machine,omitempty"`
	// Model and thinking effort, "" for the agent's own default.
	RouterModel  string `json:"router_model,omitempty"`
	RouterEffort string `json:"router_effort,omitempty"`
	// A launcher alias in the shell of the computer it runs on, "" for the
	// agent's own command: it brings the alias's endpoint, keys and model.
	RouterAlias      string               `json:"router_alias,omitempty"`
	RouterFailover   RouterFailoverPolicy `json:"router_failover"`
	DispatchFailover RouterFailoverPolicy `json:"dispatch_failover"`
	NotifyWebhook    string               `json:"notify_webhook,omitempty"`
	// Also send them from the hub's lark-cli (its bot, to whoever is logged in).
	NotifyLark   bool   `json:"notify_lark,omitempty"`
	NotifyLevel  string `json:"notify_level"` // quiet | normal
	StallMinutes int    `json:"stall_minutes"`
	// How long a chat reply should usually be, in characters (an English word counts as one).
	ReplyChars int  `json:"reply_chars"`
	QuietChat  bool `json:"quiet_chat,omitempty"`
	// AutoMemoryRecall opts Router deliveries into project notes and keyword recall.
	AutoMemoryRecall bool `json:"auto_memory_recall"`
	// PromiseCheck checks main-chat replies for unrecorded follow-up promises; nil is on.
	PromiseCheck *bool `json:"promise_check,omitempty"`
	// NotifyStash holds ordinary background progress until the next human message (default off).
	NotifyStash bool `json:"notify_stash,omitempty"`
	// MobileQuickview shows the quickview entry on phones and touch tablets (default off).
	MobileQuickview bool `json:"mobile_quickview,omitempty"`
	// The old limit in words (a Chinese character counted as half a word); read once to migrate.
	ReplyWords int  `json:"reply_words,omitempty"`
	Paused     bool `json:"paused,omitempty"`
	// Duomu starts itself in a fresh session (memory.md carries over) once its
	// context is this full: 0 means the default (60), -1 never.
	RotatePct int `json:"rotate_pct,omitempty"`
	// WorkerCompactPct triggers `/compact` before delivering to a worker whose
	// context usage reaches this percent: 0 means the default (80), -1 never.
	WorkerCompactPct int `json:"worker_compact_pct,omitempty"`
	// When Duomu dreams (reviews recent sessions and tidies its memory):
	// "HH:MM" each night, "" for 04:00, "off" never.
	DreamAt string `json:"dream_at,omitempty"`
	// Duomu and its workers run with the agent's permission checks off
	// (--dangerously-skip-permissions and the like) unless this is set.
	AskPermissions bool `json:"ask_permissions,omitempty"`
	// Automatically approve command and permission prompts and skip CLI update
	// prompts; hot-reloaded without restart. Explicit false must persist.
	AutoApproveCommand bool `json:"auto_approve_command"`
	// What the UI calls the sessions Duomu started: "" or "topic" the title
	// the agent gave its session (default), "name" their worker name.
	WorkerTitle      string `json:"worker_title,omitempty"`
	AutoArchive      bool   `json:"auto_archive"`
	AutoArchiveHours int    `json:"auto_archive_hours"`
	AutoPickSeconds  int    `json:"auto_pick_seconds"`
	// Extensions (extensions/README.md §4): the word that hands a message in
	// an open conversation to its agent ("" for /ai), and the line under
	// every answer sent back ("" for the default template).
	ExtTrigger string `json:"ext_trigger,omitempty"`
	// ExtOtherTriggerEnabled limits other people's requests to directed
	// mentions and their own trigger word ("" for /aiq).
	ExtOtherTriggerEnabled bool   `json:"ext_other_trigger_enabled,omitempty"`
	ExtOtherTrigger        string `json:"ext_other_trigger,omitempty"`
	// ExtWorkingReaction is the Feishu reaction added when Duomu starts on a
	// request; "" uses defaultWorkingReaction.
	ExtWorkingReaction string `json:"ext_working_reaction,omitempty"`
	ExtFooter          string `json:"ext_footer,omitempty"`
	// ExtFooterColor is footerColorDefault or footerColorRainbow; "" only until
	// adoptFooterColor has run.
	ExtFooterColor string `json:"ext_footer_color,omitempty"`
	// MaxWorkersPerNode overrides the default per-node concurrency cap (0 = 2 × node CPU cores).
	MaxWorkersPerNode int `json:"max_workers_per_node,omitempty"`
	// MachineMaxWorkers overrides the concurrency cap for specific machine IDs ("hub" or node ID).
	MachineMaxWorkers map[string]int `json:"machine_max_workers,omitempty"`
	// WorkerIdleGCMinutes sets idle hibernation timeout in minutes (0 = default 120, -1 = disabled).
	WorkerIdleGCMinutes int `json:"worker_idle_gc_minutes,omitempty"`
	// CommandFamilies holds the lark-cli command families the human has
	// granted in advance, as sorted unique keys ("lark-cli:<family>"). Managed
	// only through the command-family API/CLI; generic settings POSTs preserve
	// the stored list instead of replacing it.
	CommandFamilies []string `json:"command_families,omitempty"`
}

const (
	workerTitleTopic = "topic"
	workerTitleName  = "name"
)

func normalizeWorkerTitle(v string) string {
	if v == workerTitleName {
		return workerTitleName
	}
	return workerTitleTopic
}

// MutedAsk records a blocked pane whose approval reminder the user folded
// without answering or approving the underlying terminal prompt.
type MutedAsk struct {
	Sig     string    `json:"sig,omitempty"`
	MutedAt time.Time `json:"muted_at"`
}

type State struct {
	TaskFollowups    map[string]*TaskFollowup    `json:"-"`
	ManagedWorktrees map[string]*ManagedWorktree `json:"-"`
	// ExcludedSessions caches durable session_key exclusions loaded from and
	// persisted to search_session_excluded so session fences survive worker
	// stop, unsubscribe, hibernation, thread delete, and same-name respawn.
	ExcludedSessions        map[string]bool `json:"-"`
	pendingExcludedSessions map[string]bool
	Seq              int                         `json:"seq"`
	// ChatRevision invalidates paged chat history after a bulk topic rewrite.
	ChatRevision int                 `json:"chat_revision,omitempty"`
	Triggers     []*Trigger          `json:"triggers"`
	Threads      map[string]*Thread  `json:"threads"`
	Workers      map[string]*Worker  `json:"workers"`
	Entries      []*Entry            `json:"entries"`
	Dismissed    map[string]bool     `json:"dismissed,omitempty"`
	MutedAsks    map[string]MutedAsk `json:"muted_asks,omitempty"`
	Pinned       []string            `json:"pinned,omitempty"`
	// PinAuto marks pinned entries owned by the leader auto-pin feature. It is
	// not part of the snapshot serialization; it persists through its own kv key.
	PinAuto map[string]bool `json:"-"`
	// Deferred holds undecided chat cards independently of ordinary pins.
	Deferred []string `json:"deferred_pending,omitempty"`
	// Held: --opt/--check messages still waiting on the human that fell out
	// of Entries (pending_hold.go). RemindedAt: the last daily reminder.
	Held       []string  `json:"held,omitempty"`
	RemindedAt time.Time `json:"reminded_at,omitempty"`
	Timers     []*Timer  `json:"timers"`
	Policies   []Policy  `json:"policies"`
	Settings   Settings  `json:"settings"`

	retiredRouters map[string]*retiredRouter
}

func defaultState() *State {
	return &State{
		Threads:          map[string]*Thread{},
		Workers:          map[string]*Worker{},
		ManagedWorktrees: map[string]*ManagedWorktree{},
		ExcludedSessions: map[string]bool{},
		Dismissed:        map[string]bool{},
		MutedAsks:        map[string]MutedAsk{},
		Policies: []Policy{
			{Source: "webhook:github", Action: "candidate"},
			{Source: "webhook:feishu", Action: "candidate"},
			{Source: "webhook:*", Action: "candidate"},
		},
		Settings: Settings{
			RouterKind: "claude", WorkerAgentSettings: WorkerAgentSettings{WorkerKind: "claude", WorkerCwd: "~"},
			NotifyLevel: "quiet", StallMinutes: 12, ReplyChars: 200,
			RouterFailover:   defaultRouterFailoverPolicy(),
			DispatchFailover: defaultDispatchFailoverPolicy(),
			WorkerTitle:    workerTitleTopic, AutoArchiveHours: defaultAutoArchiveHours,
			AutoPickSeconds:    defaultAutoPickSeconds,
			AutoApproveCommand: true,
		},
	}
}

func (st *State) nextID(prefix string) string {
	st.Seq++
	return prefix + strconv.Itoa(st.Seq)
}

const maxPinned = 200
const keepTriggers = 600
const superSnapshotEntries = 200

// keepEntries is how much of the conversation stays in memory; the rest is in SQLite.
const keepEntries = 600

func (st *State) trim() {
	if n := len(st.Triggers); n > keepTriggers {
		cutoff := n - keepTriggers
		visible := make(map[string]bool, superSnapshotEntries)
		for _, e := range st.Entries[max(0, len(st.Entries)-superSnapshotEntries):] {
			if id := receiptTriggerID(e); id != "" {
				visible[id] = true
			}
		}
		kept := make([]*Trigger, 0, keepTriggers)
		for _, t := range st.Triggers[:cutoff] {
			// Held self @-mention wakes await an in-flight verdict: never trim
			// them from memory or the router could lose their release/revoke.
			if t.Status == "queued" || t.Status == triggerStatusHeld || visible[t.ID] {
				kept = append(kept, t)
			}
		}
		st.Triggers = append(kept, st.Triggers[cutoff:]...)
	}
	if n := len(st.Entries); n > keepEntries {
		st.Entries = append([]*Entry(nil), st.Entries[n-keepEntries:]...)
	}
	if n := len(st.Pinned); n > maxPinned {
		for _, id := range st.Pinned[:n-maxPinned] {
			delete(st.PinAuto, id)
		}
		st.Pinned = append([]string(nil), st.Pinned[n-maxPinned:]...)
	}
	for _, th := range st.Threads {
		if n := len(th.Triggers); n > 60 {
			th.Triggers = append([]string(nil), th.Triggers[n-60:]...)
		}
	}
	const keepDismissed = 1000
	if len(st.Dismissed) > keepDismissed {
		ids := make([]string, 0, len(st.Dismissed))
		for id := range st.Dismissed {
			ids = append(ids, id)
		}
		// Keep the highest entry numbers so recent dismissals never fall out.
		for i := 0; i < len(ids)-1; i++ {
			for j := i + 1; j < len(ids); j++ {
				if idNum(ids[i]) > idNum(ids[j]) {
					ids[i], ids[j] = ids[j], ids[i]
				}
			}
		}
		keep := make(map[string]bool, keepDismissed)
		for _, id := range ids[len(ids)-keepDismissed:] {
			keep[id] = true
		}
		st.Dismissed = keep
	}
}

func (st *State) trigger(id string) *Trigger {
	for i := len(st.Triggers) - 1; i >= 0; i-- {
		if st.Triggers[i].ID == id {
			return st.Triggers[i]
		}
	}
	return nil
}

func (st *State) policyFor(source string) Policy {
	if source == "chat" || source == "worker" || source == "timer" || source == watchSource || source == "system" || source == "router" || source == taskFollowupSource || source == extFeedbackSource || source == autoPickSource || source == autoPickCorrectionSource {
		return Policy{Source: source, Action: "respond"}
	}
	var wildcard *Policy
	for i, p := range st.Policies {
		if p.Source == source {
			return p
		}
		if strings.HasSuffix(p.Source, "*") && strings.HasPrefix(source, strings.TrimSuffix(p.Source, "*")) {
			wildcard = &st.Policies[i]
		}
	}
	if wildcard != nil {
		return *wildcard
	}
	return Policy{Source: source, Action: "candidate"}
}

// hasPolicy: a rule in 来源策略 covers source (by name or a trailing *).
func (st *State) hasPolicy(source string) bool {
	for _, p := range st.Policies {
		if p.Source == source || strings.HasSuffix(p.Source, "*") && strings.HasPrefix(source, strings.TrimSuffix(p.Source, "*")) {
			return true
		}
	}
	return false
}

// migrateReply turns the old word limit into characters (it counted two
// Chinese characters as one word, so the length stays the same).
func (s *Settings) migrateReply() {
	if s.ReplyChars <= 0 {
		s.ReplyChars = 200
		if s.ReplyWords > 0 {
			s.ReplyChars = s.ReplyWords * 2
		}
	}
	s.ReplyWords = 0
}
