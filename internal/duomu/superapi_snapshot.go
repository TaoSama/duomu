package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
)

// ---------------------------------------------------------------- snapshot

type routerView struct {
	Fallback *routerFallbackView `json:"fallback"`
	Alive    bool                `json:"alive"`
	Status   string              `json:"status"`
	PaneID   string              `json:"pane_id,omitempty"`
	Kind     string              `json:"kind"`
	// How full its context is (percent), and when it rotates to a fresh session.
	Context          int    `json:"context,omitempty"`
	Used             int    `json:"used,omitempty"`   // tokens in its window now
	Window           int    `json:"window,omitempty"` // of how many
	RotateAt         int    `json:"rotate_at"`
	Handover         bool   `json:"handover,omitempty"`
	Problem          string `json:"problem,omitempty"`
	SwitchTo         string `json:"switch_to,omitempty"`
	Dreaming         bool   `json:"dreaming,omitempty"`
	StartupCancelled bool   `json:"startup_cancelled,omitempty"`
	// It has already replied this turn, and is only wrapping up (memory…).
	Replied   bool `json:"replied,omitempty"`
	HumanTurn bool `json:"human_turn,omitempty"`
	// The model and effort it runs with ("" = the agent's own default), and
	// whether the settings have changed since it started.
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	Pending bool   `json:"pending,omitempty"`
	// The launch selections, before the agent's logs resolve any defaults.
	LaunchModel  string `json:"launch_model"`
	LaunchEffort string `json:"launch_effort"`
	// The computer it runs on ("" for the hub's own) and the alias it was
	// started through; while asleep, where and how it will start.
	Machine string `json:"machine"`
	Alias   string `json:"alias,omitempty"`
}

type superView struct {
	Leaders []leaderView `json:"leaders,omitempty"`
	Router  routerView   `json:"router"`
	Read    mainChatRead `json:"read"`
	Entries []*Entry     `json:"entries"`
	Earlier bool         `json:"earlier,omitempty"` // older chat than Entries: /api/super/earlier
	// ChatRevision changes after history is reclassified in bulk. Clients use
	// it to discard paged history and reload an open topic.
	ChatRevision int `json:"chat_revision,omitempty"`
	// Pending: Duomu's --opt and --check messages in chat:main still waiting on the human.
	Pending      []PendingItem `json:"pending"`
	OtherPending []PendingItem `json:"other_pending,omitempty"` // chat cards rendered outside the main thread
	// InboxPending: unread, unmuted external conversations still awaiting review.
	InboxPending []InboxPendingItem `json:"inbox_pending,omitempty"`
	// Pinned: ordinary pins and chat decisions pinned for later.
	Pinned          []PinnedItem                `json:"pinned"`
	Workers         []*Worker                   `json:"workers"`
	ResourceAlerts  []resourceAlertView         `json:"resource_alerts"`
	OfflineReceipts []deliveryReceipt           `json:"offline_receipts,omitempty"`
	LateReceipts    map[string]*deliveryReceipt `json:"late_receipts,omitempty"`
	LateSummaries   map[string]*Entry           `json:"late_summaries,omitempty"`
	Queued          int                         `json:"queued"`
	// QueuedRouter: those waiting for Duomu itself, not for a worker.
	QueuedRouter     int                                 `json:"queued_router"`
	QuietChat        bool                                `json:"quiet_chat,omitempty"`
	Stashed          []StashedItem                       `json:"stashed"`
	Paused           bool                                `json:"paused"`
	WorkerTitle      string                              `json:"worker_title,omitempty"`
	WorkerDefault    *routerFallbackTargetView           `json:"worker_default,omitempty"`
	ConvDispatch     map[string]routerFallbackTargetView `json:"conv_dispatch,omitempty"`
	DispatchFallback *dispatchFallbackView               `json:"dispatch_fallback,omitempty"`
	// Workbench: the 工作台 is turned on in 接入 (its entry shows).
	Workbench        bool   `json:"workbench"`
	DaySummaryRev    uint64 `json:"day_summary_rev"` // changes when a day summary does
	PromptButtons    bool   `json:"prompt_buttons"`
	PromptButtonsRev uint64 `json:"prompt_buttons_rev,omitempty"`
	// WbSnoozes: decisions put off in the workbench, the same on every device.
	WbSnoozes wbSnoozeView `json:"wb_snoozes"`
	// Knowledge-base experiment. KB is only true while the experiment is
	// fully on; the browser gates the whole entry on this strict equality so
	// starting/error/stopping states never leak the archive.
	KB       bool   `json:"kb"`
	KBRev    uint64 `json:"kb_rev,omitempty"`
	KBStatus string `json:"kb_status,omitempty"`
	// TopicsGoals is always true in snapshots so already-open pre-upgrade
	// browser tabs keep topics and goals visible until refreshed; Topics lists
	// the main chat's topics (topics.go).
	TopicsGoals bool        `json:"topics_goals,omitempty"`
	Topics      []topicView `json:"topics,omitempty"`
	// Follow: the next time Duomu set itself to look at something again.
	Follow *followView `json:"follow,omitempty"`
	// Ended worker capping: beyond the newest endedWorkerSnapshotCap ended
	// workers only a compact index is sent; workers=all restores the full list.
	EndedWorkersTotal   int                     `json:"ended_workers_total,omitempty"`
	EndedWorkersOmitted int                     `json:"ended_workers_omitted,omitempty"`
	EndedWorkerIndex    []endedWorkerIndexEntry `json:"ended_worker_index,omitempty"`
	// ExtLinks reports connection health (healthy|pending|login|error|off)
	// for the extensions whose task folders the sidebar renders, keyed by ext id.
	ExtLinks map[string]string `json:"ext_links,omitempty"`
	// StrictProjects lists project names with strict project isolation enabled.
	StrictProjects []string `json:"strict_projects,omitempty"`
}

// endedWorkerSnapshotCap bounds how many recently ended workers keep their
// full records in a default snapshot. Older ones survive as a compact index.
const endedWorkerSnapshotCap = 15

// endedWorkerIndexCap bounds the compact index itself so an extreme burst of
// worker endings cannot turn the snapshot into an unbounded payload; workers
// beyond it remain available through workers=all and the detail endpoint.
const endedWorkerIndexCap = 200

// endedWorkerIndexEntry carries identity and scheduling metadata without the
// heavy task/report/note texts of a full worker.
type endedWorkerIndexEntry struct {
	Name      string    `json:"name"`
	Kind      string    `json:"kind,omitempty"`
	Machine   string    `json:"machine,omitempty"`
	Status    string    `json:"status"`
	Ended     bool      `json:"ended"`
	PaneID    string    `json:"pane_id,omitempty"`
	Session   string    `json:"session,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	EndedAt   time.Time `json:"ended_at,omitempty"`
	Conv      string    `json:"conv,omitempty"`
	ConvName  string    `json:"conv_name,omitempty"`
	Title     string    `json:"title,omitempty"`
	Topic     string    `json:"topic,omitempty"`
	Thread    string    `json:"thread,omitempty"`
}

// splitSnapshotWorkers keeps every active worker and, unless all is requested,
// caps ended workers to the newest endedWorkerSnapshotCap entries while
// returning compact metadata for the omitted ones.
func splitSnapshotWorkers(workers []*Worker, all bool) (kept []*Worker, index []endedWorkerIndexEntry, totalEnded, omitted int) {
	active := make([]*Worker, 0, len(workers))
	ended := make([]*Worker, 0)
	for _, w := range workers {
		if w.Ended {
			ended = append(ended, w)
		} else {
			active = append(active, w)
		}
	}
	totalEnded = len(ended)
	sort.SliceStable(ended, func(i, j int) bool {
		ri, rj := ended[i].retentionStart(), ended[j].retentionStart()
		if !ri.Equal(rj) {
			return ri.After(rj)
		}
		return ended[i].Name < ended[j].Name
	})
	headEnded := ended
	if !(all || len(ended) <= endedWorkerSnapshotCap) {
		headEnded = ended[:endedWorkerSnapshotCap]
		var rest []*Worker
		for _, w := range ended[endedWorkerSnapshotCap:] {
			if w.DiedMidTurn {
				active = append(active, w) // nobody has read its record yet
			} else {
				rest = append(rest, w)
			}
		}
		omitted = len(rest)
		if len(rest) > endedWorkerIndexCap {
			rest = rest[:endedWorkerIndexCap]
		}
		index = make([]endedWorkerIndexEntry, 0, len(rest))
		for _, w := range rest {
			index = append(index, endedWorkerIndexEntry{
				Name: w.Name, Kind: w.Kind, Machine: w.Machine, Status: w.Status,
				Ended: w.Ended, PaneID: w.PaneID, Session: w.Session, CreatedAt: w.CreatedAt,
				EndedAt: w.EndedAt, Conv: w.Conv, Title: larkTaskTitle(w),
				Topic: w.Topic, Thread: w.Thread,
			})
		}
	}
	kept = make([]*Worker, 0, len(active)+len(headEnded))
	kept = append(kept, active...)
	kept = append(kept, headEnded...)
	return kept, index, totalEnded, omitted
}

// workerSummary is the worker data needed by the browser for status badges,
// task and history links, and the session's model and alias.
// Keep these fields in sync with the browser's sup.workers reads.
type workerSummary struct {
	Name            string    `json:"name"`
	Kind            string    `json:"kind"`
	Status          string    `json:"status"`
	QuietAsk        bool      `json:"quiet_ask,omitempty"`
	AskMuted        bool      `json:"ask_muted,omitempty"`
	Recovery        string    `json:"recovery,omitempty"`
	LastTurnOutcome string    `json:"last_turn_outcome,omitempty"`
	ErrorRetries    int       `json:"error_retries,omitempty"`
	LastError       string    `json:"last_error,omitempty"`
	FailedTrigger   string    `json:"failed_trigger,omitempty"`
	DiedMidTurn     bool      `json:"died_mid_turn,omitempty"`
	Searchable      bool      `json:"searchable,omitempty"`
	PaneID          string    `json:"pane_id,omitempty"`
	Machine         string    `json:"machine,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	BusySince       time.Time `json:"busy_since,omitzero"`
	ReportAt        time.Time `json:"report_at,omitzero"`
	Ended           bool      `json:"ended,omitempty"`
	EndedAt         time.Time `json:"ended_at,omitzero"`
	// Conv anchors a worker that answers an extension conversation; the
	// sidebar groups Feishu message tasks by its ext prefix.
	Conv string `json:"conv,omitempty"`
	// ConvName is the source extension conversation's display name, for the
	// Feishu task folder subtitle after the worker's pane has been reclaimed.
	ConvName string `json:"conv_name,omitempty"`
	// Title is a length-capped, prompt-free task title for Feishu folder rows,
	// so the browser never needs the full Task body to name an ended row.
	Title   string     `json:"title,omitempty"`
	Session string     `json:"session,omitempty"`
	Alias   *string    `json:"alias,omitempty"`
	Run     *[2]string `json:"run,omitempty"`
	Topic   string     `json:"topic,omitempty"`
	Thread  string     `json:"thread,omitempty"`
}

// larkTaskTitleCap bounds the prompt-free title sent to the browser for a
// Feishu folder row; the full Task body never leaves the hub in summaries.
const larkTaskTitleCap = 40

// extIDFromConv returns the extension id prefix of a Worker.Conv ("<ext>:.."),
// or "" when the value carries no extension namespace.
func extIDFromConv(conv string) string {
	id, _, ok := strings.Cut(conv, ":")
	if !ok {
		return ""
	}
	return id
}

// larkTaskTitle derives a safe, single-line task title for a Feishu worker.
// It prefers the title captured from the real user request at dispatch
// (SummaryTitle); the Task body itself is only the role brief and must not be
// shown. Falls back to Topic, then the first non-empty Task line, then the name.
// Returns "" for non-Feishu workers so the field stays empty.
func larkTaskTitle(w *Worker) string {
	if !isLarkExtension(extIDFromConv(w.Conv)) {
		return ""
	}
	return workerTaskTitle(w)
}

func capRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func summarizeWorkers(list []*Worker, convNames map[string]string) []workerSummary {
	workers := make([]workerSummary, 0, len(list))
	for _, w := range list {
		workers = append(workers, workerSummary{
			Name: w.Name, Kind: w.Kind, Status: workerDisplayStatus(w), DiedMidTurn: w.DiedMidTurn && !w.Stopped, QuietAsk: w.quietAsk, AskMuted: w.askMuted, Recovery: w.recovery(), LastTurnOutcome: w.LastTurnOutcome, ErrorRetries: w.ErrorRetries, LastError: w.LastError, FailedTrigger: workerFailedTrigger(w), PaneID: w.PaneID, Machine: w.Machine, CreatedAt: w.CreatedAt, BusySince: w.BusySince, ReportAt: w.ReportAt,
			Searchable: w.searchableTask(), Ended: w.Ended, EndedAt: w.EndedAt, Conv: w.Conv, ConvName: convNames[w.Conv], Title: larkTaskTitle(w), Session: w.Session, Alias: w.Alias, Run: w.Run, Topic: w.Topic, Thread: w.Thread,
		})
	}
	return workers
}

// workerSummaries builds browser-facing worker summaries outside the super
// lock, resolving Feishu conversation names from the cached extension store so
// no store lock is taken while sp.mu is held.
func (s *Server) workerSummaries(list []*Worker) []workerSummary {
	ids := make([]string, 0, len(list))
	seen := map[string]struct{}{}
	for _, w := range list {
		if w.Conv == "" {
			continue
		}
		if _, ok := seen[w.Conv]; ok {
			continue
		}
		seen[w.Conv] = struct{}{}
		ids = append(ids, w.Conv)
	}
	return summarizeWorkers(list, s.currentExt().convNames(ids))
}

// enrichEndedWorkerIndex resolves display names outside the super lock, just
// like workerSummaries. The compact index itself stays prompt-free and small.
func (s *Server) enrichEndedWorkerIndex(index []endedWorkerIndexEntry) {
	ids := make([]string, 0, len(index))
	seen := map[string]struct{}{}
	for _, entry := range index {
		if entry.Conv == "" {
			continue
		}
		if _, ok := seen[entry.Conv]; ok {
			continue
		}
		seen[entry.Conv] = struct{}{}
		ids = append(ids, entry.Conv)
	}
	names := s.currentExt().convNames(ids)
	for i := range index {
		index[i].ConvName = names[index[i].Conv]
	}
}

// wireView keeps the existing complete worker records for API clients and
// omits task prompts and reports from the browser's snapshots and events. The
// summarized form is built outside the super lock (see workerSummaries), so
// callers pass it in when summary is requested.
func (v superView) wireView(summary bool, summarized []workerSummary) any {
	if !summary {
		return v
	}
	return struct {
		superView
		Workers []workerSummary `json:"workers"`
	}{superView: v, Workers: summarized}
}

type dialogActivity struct {
	At   time.Time `json:"at"`
	Sig  string    `json:"sig,omitempty"`
	Done bool      `json:"done"`
}

type superActivity struct {
	Cards   map[string]time.Time      `json:"cards"`
	Dialogs map[string]dialogActivity `json:"dialogs"`
}

// superCompactView is the companion snapshot returned when entries=0: it omits
// chat entries and browser-only fields while preserving the fields and entry
// activity timestamps consumed by mobile clients.
type superCompactView struct {
	Leaders             []leaderView            `json:"leaders,omitempty"`
	Pending             []PendingItem           `json:"pending"`
	OtherPending        []PendingItem           `json:"other_pending,omitempty"`
	InboxPending        []InboxPendingItem      `json:"inbox_pending,omitempty"`
	ExtLinks            map[string]string       `json:"ext_links,omitempty"`
	Workers             any                     `json:"workers"`
	ResourceAlerts      []resourceAlertView     `json:"resource_alerts"`
	Workbench           bool                    `json:"workbench"`
	DaySummaryRev       uint64                  `json:"day_summary_rev"`
	WbSnoozes           wbSnoozeView            `json:"wb_snoozes"`
	PromptButtons       bool                    `json:"prompt_buttons"`
	PromptButtonsRev    uint64                  `json:"prompt_buttons_rev,omitempty"`
	KB                  bool                    `json:"kb"`
	KBRev               uint64                  `json:"kb_rev,omitempty"`
	KBStatus            string                  `json:"kb_status,omitempty"`
	Activity            superActivity           `json:"activity"`
	ChatRevision        int                     `json:"chat_revision,omitempty"`
	EndedWorkersTotal   int                     `json:"ended_workers_total,omitempty"`
	EndedWorkersOmitted int                     `json:"ended_workers_omitted,omitempty"`
	EndedWorkerIndex    []endedWorkerIndexEntry `json:"ended_worker_index,omitempty"`
	StrictProjects      []string                `json:"strict_projects,omitempty"`
}

type followView struct {
	Next     time.Time `json:"next"`
	NextText string    `json:"next_text"` // what it will look at then
}

// superState is for callers that need a fresh Router observation, such as
// choosing the model for an aside. Only the Router's machine is queried.
func (s *Server) superState(ctx context.Context) superView {
	sp := s.currentSuper()
	id := sp.routerCacheIdentity()
	sp.mu.Lock()
	timeout := sp.routerViewTimeoutLocked()
	sp.mu.Unlock()
	liveCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res := sp.probeRouterView(withCachedLists(liveCtx), id)
	return s.superStateSnapshot(false, false, &res)
}

func (s *Server) superStateWindow(ctx context.Context, startup, allWorkers bool) superView {
	if ctx.Err() == nil {
		s.currentSuper().refreshRouterView()
	}
	return s.superStateSnapshotCtx(ctx, startup, allWorkers, nil)
}

func (s *Server) superStateSnapshot(startup, allWorkers bool, res *routerListResult) superView {
	return s.superStateSnapshotCtx(context.Background(), startup, allWorkers, res)
}

func (s *Server) superStateSnapshotCtx(ctx context.Context, startup, allWorkers bool, res *routerListResult) superView {
	extHost := s.currentExt()
	sp := s.currentSuper()
	wb := s.workbenchOn() // before sp.mu: an extension's setting may ask where Duomu runs
	promptButtons := extHost.featureOn(featurePromptButtons)
	promptButtonsRev := s.promptButtonsRevision()
	inboxPend := s.inboxPending()
	extLinks := extHost.larkLinkStates(time.Now())
	resourceAlerts := sp.resourceAlertViewsCtx(ctx, time.Now())
	sp.mu.Lock()
	defer sp.mu.Unlock()
	now := time.Now()
	routerLive, routerAlive := sp.cachedRouterLiveLocked(now)
	if res != nil {
		// A fresh caller uses the same identity and close fences as the
		// published view. Only a timeout can fall back to a last observation.
		routerLive, routerAlive = sp.routerFromProbeLocked(*res, now)
	}
	if routerAlive {
		sp.clearRouterLaunchFailureLocked()
		resourceAlerts = slices.DeleteFunc(resourceAlerts, func(a resourceAlertView) bool {
			return a.Kind == routerLaunchAlertKind ||
				(a.Kind == routerProblemAlertKind && a.Summary == routerLaunchProblem)
		})
	}
	effective := sp.effectiveRouterSettingsLocked()
	v := superView{Router: routerView{Kind: effective.Kind, Status: "asleep"}, Paused: sp.st.Settings.Paused, WorkerTitle: normalizeWorkerTitle(sp.st.Settings.WorkerTitle), Workbench: wb, DaySummaryRev: sp.daySummary.rev.Load(), WbSnoozes: sp.wbSnoozeViewLocked(), PromptButtons: promptButtons, PromptButtonsRev: promptButtonsRev, ResourceAlerts: resourceAlerts, StrictProjects: sp.strictProjectsLocked()}
	if routerAlive {
		v.Router = routerView{Alive: true, Status: routerLive.Status, PaneID: routerLive.Pane, Kind: routerLive.Kind}
		if s.paneActivity(routerLive.Pane, routerLive.Kind, routerLive.Status) == compacting {
			v.Router.Status = compacting
		}
		if asked := sp.routerStartedAtLocked(); v.Router.Status == "working" && !asked.IsZero() {
			for i := len(sp.st.Entries) - 1; i >= 0 && !sp.st.Entries[i].At.Before(asked); i-- {
				if r := sp.st.Entries[i].Role; r == "collie" || r == "user" {
					v.Router.Replied = r == "collie" // unless the human has said more since
					break
				}
			}
		}
	} else if sp.routerLaunching {
		v.Router.Status = "starting"
	}
	v.QuietChat = sp.st.Settings.QuietChat
	if v.QuietChat && (v.Router.Status == "working" || v.Router.Status == compacting) {
		if turn := sp.routerTurn; turn != nil && turn.Pane == v.Router.PaneID && !sp.routerStartedAtLocked().IsZero() {
			human, unanswered := sp.quietChatTurnLocked(turn)
			v.Router.HumanTurn = human
			v.Router.Replied = human && len(unanswered) == 0
		}
	}
	u := sp.routerUsage
	v.Router.Context, v.Router.Used, v.Router.Window = u.Pct(), u.Used, u.Window
	v.Router.RotateAt, v.Router.Handover = sp.rotateAtLocked(), sp.handover != nil
	v.Router.Dreaming = sp.dream != nil
	v.Router.StartupCancelled = (sp.routerStartupCancelled || sp.routerFallback.recoveryInterrupted()) && !routerAlive && !sp.routerLaunching
	v.Router.Problem = sp.routerProblem
	if sp.routerSwitch != nil {
		v.Router.SwitchTo = sp.routerSwitch.Kind
	}
	v.Leaders = sp.leaderViewsLocked()
	st := sp.st.Settings
	v.Router.Fallback = sp.routerFallbackViewLocked(now)
	v.WorkerDefault, v.ConvDispatch = s.snapshotWorkerDefaultAndExtDispatchLocked(st)
	v.DispatchFallback = sp.dispatchFallbackViewLocked(now)
	v.Router.Model, v.Router.Effort = effective.Model, effective.Effort
	v.Router.LaunchModel, v.Router.LaunchEffort = effective.Model, effective.Effort
	v.Router.Machine, v.Router.Alias = effective.Machine, effective.Alias
	if v.Router.Alive {
		l := sp.routerLaunchLocked()
		v.Router.Machine, v.Router.Alias = l.Machine, l.Alias
		if run := sp.routerRunLocked(); run != nil {
			v.Router.Model, v.Router.Effort = run[0], run[1]
			v.Router.LaunchModel, v.Router.LaunchEffort = run[0], run[1]
			v.Router.Pending = *run != [2]string{effective.Model, effective.Effort} || kinds[v.Router.Kind] != kinds[effective.Kind] || l.Machine != effective.Machine || l.Alias != effective.Alias
		}
		if o := l.Options; o != nil {
			v.Router.Pending = v.Router.Pending || !slices.Equal(o.Args, effective.Args) || o.AskPermissions != st.AskPermissions
		}
		if sp.routerFallbackBlocksLaunchLocked() || sp.routerFallback.CascadeProbe {
			v.Router.Pending = false
		}
		var modelSwitchedAt, effortSwitchedAt time.Time
		if v.Router.PaneID != "" && s.herdr != nil {
			if actual, switchedAt, ok := s.herdr.RunWithSwitch(v.Router.PaneID); ok {
				if actual[0] != "" {
					if v.Router.Model == "" || !sameRouterModel(actual[0], v.Router.Model) {
						v.Router.Effort = ""
					}
					v.Router.Model = actual[0]
					if !switchedAt[0].IsZero() {
						modelSwitchedAt = switchedAt[0]
					}
				}
				if actual[1] != "" {
					v.Router.Effort = actual[1]
					if !switchedAt[1].IsZero() {
						effortSwitchedAt = switchedAt[1]
					}
				} else if !switchedAt[1].IsZero() {
					v.Router.Effort = ""
					effortSwitchedAt = switchedAt[1]
				}
			}
		}
		// What its latest reply used, when it says: an alias or the agent's
		// own default may pick what the settings leave open. Keep the launch
		// effort only for the same model. Explicit in-session switches keep
		// their switched model and effort independently until a newer turn
		// reports its own run.
		if u.Model != "" {
			prevModel, prevEffort := v.Router.Model, v.Router.Effort
			modelSwitchWins := !modelSwitchedAt.IsZero() && prevModel != "" && (u.ranAt.IsZero() || !u.ranAt.After(modelSwitchedAt))
			if !modelSwitchWins {
				v.Router.Model = u.Model
			}
			observedEffortAt := u.effortAt
			if observedEffortAt.IsZero() {
				observedEffortAt = u.ranAt
			}
			effortSwitchWins := !effortSwitchedAt.IsZero() && (u.Effort == "" || observedEffortAt.IsZero() || !observedEffortAt.After(effortSwitchedAt))
			if effortSwitchWins {
				v.Router.Effort = prevEffort
				if v.Router.Effort == "" && v.Router.Kind != "codex" && !modelSwitchWins && u.Effort != "" {
					v.Router.Effort = u.Effort
				}
			} else if u.Effort != "" {
				v.Router.Effort = u.Effort
			} else if prevModel != "" && sameRouterModel(prevModel, v.Router.Model) {
				v.Router.Effort = prevEffort
			} else {
				v.Router.Effort = ""
			}
		}
	}
	if sp.dream != nil {
		v.Router.Status = "dreaming"
	}
	es := sp.st.Entries
	if len(es) > superSnapshotEntries {
		es = es[len(es)-superSnapshotEntries:]
		v.Earlier = true
	}
	if startup {
		first := startupChatStart(es)
		es = es[first:]
		v.Earlier = v.Earlier || first > 0
	}
	machines := s.receiptMachines()
	v.Entries = sp.receiptEntriesLocked(es, machines, nil)
	v.ChatRevision = sp.st.ChatRevision
	v.OfflineReceipts = sp.offlineReceiptsLocked(machines)
	v.LateReceipts = sp.lateReceiptViewsLocked(time.Now(), machines)
	v.LateSummaries = sp.lateSummaryViewsLocked(time.Now(), machines)
	v.Read = sp.mainRead
	v.Pending, v.OtherPending = sp.pendingBothScopesLocked(now)
	if v.Pending == nil {
		v.Pending = []PendingItem{}
	}
	v.Stashed = sp.notifyStashItemsLocked()
	v.InboxPending = inboxPend
	v.ExtLinks = extLinks
	v.TopicsGoals, v.Topics = true, sp.topicViewsLocked(v.Pending)
	v.Pinned = sp.pinnedLocked()
	if v.Pinned == nil {
		v.Pinned = []PinnedItem{}
	}
	workers, endedIndex, endedTotal, endedOmitted := splitSnapshotWorkers(sp.snapshotWorkersLocked(now, allWorkers), allWorkers)
	v.Workers = workers
	v.EndedWorkerIndex = endedIndex
	v.EndedWorkersTotal = endedTotal
	v.EndedWorkersOmitted = endedOmitted
	s.populateConvDispatchSnapshotLocked(&v, st)
	v.Follow = sp.followLocked()
	v.KB, v.KBRev, v.KBStatus = sp.kbViewLocked()
	for _, t := range sp.st.Triggers {
		if t.Status == "queued" && !t.HoldForHuman {
			v.Queued++
			if len(t.Targets) == 0 || slices.Contains(t.Targets, routerName) {
				v.QueuedRouter++
			}
		}
	}
	return v
}

func (sp *Super) workerActiveBusyLocked(w *Worker) bool {
	if w == nil || w.Ended {
		return false
	}
	if w.compacting {
		return true
	}
	switch w.Status {
	case "working", compacting, "starting":
		return true
	case "blocked":
		return sp.workerAskQuietLocked(w)
	default:
		return false
	}
}

func (sp *Super) snapshotWorkerLocked(w *Worker) *Worker {
	cp := cloneWorker(w)
	if !w.Ended && w.compacting {
		cp.Status = compacting
	}
	cp.quietAsk = !w.Ended && cp.Status == "blocked" && sp.workerAskQuietLocked(w)
	cp.askMuted = !w.Ended && cp.Status == "blocked" && !cp.quietAsk && sp.isAskMutedLocked(w.PaneID, sp.currentAskSigLocked(w.PaneID))
	if !sp.workerActiveBusyLocked(w) {
		cp.BusySince = time.Time{}
	}
	return cp
}

func (sp *Super) snapshotWorkersLocked(now time.Time, allWorkers bool) []*Worker {
	workers := []*Worker{}
	for _, w := range sp.st.Workers {
		// The 12-hour retention window only applies to default snapshots;
		// workers=all callers need the complete history, and one that died at
		// work stays until its record is read.
		if !allWorkers && w.Ended && !w.DiedMidTurn && now.Sub(w.retentionStart()) >= 12*time.Hour {
			continue
		}
		workers = append(workers, sp.snapshotWorkerLocked(w))
	}
	sort.Slice(workers, func(i, j int) bool {
		if !workers[i].CreatedAt.Equal(workers[j].CreatedAt) {
			return workers[i].CreatedAt.After(workers[j].CreatedAt)
		}
		return workers[i].Name < workers[j].Name
	})
	return workers
}

func buildSuperActivity(entries []*Entry, leaders []leaderView) superActivity {
	if len(entries) > superSnapshotEntries {
		entries = entries[len(entries)-superSnapshotEntries:]
	}
	cardIDs := make(map[string]bool, len(leaders))
	for _, l := range leaders {
		if l.Card != "" {
			cardIDs[l.Card] = true
		}
	}
	act := superActivity{
		Cards:   map[string]time.Time{},
		Dialogs: map[string]dialogActivity{},
	}
	for _, e := range entries {
		if e == nil || e.Removed || e.At.IsZero() || e.quietAsk() {
			continue
		}
		at := e.At.UTC()
		if cardIDs[e.ID] {
			act.Cards[e.ID] = at
		}
		if e.Ask == nil || strings.TrimSpace(e.Ask.Pane) == "" {
			continue
		}
		if prev, ok := act.Dialogs[e.Ask.Pane]; ok && at.Before(prev.At) {
			continue
		}
		act.Dialogs[e.Ask.Pane] = dialogActivity{
			At:   at,
			Sig:  e.Ask.Sig,
			Done: e.Ask.Done != nil,
		}
	}
	return act
}

func (s *Server) superCompactState(allWorkers bool) superCompactView {
	return s.superCompactStateCtx(context.Background(), allWorkers)
}

func (s *Server) superCompactStateCtx(ctx context.Context, allWorkers bool) superCompactView {
	extHost := s.currentExt()
	sp := s.currentSuper()
	wb := s.workbenchOn() // before sp.mu: an extension's setting may ask where Duomu runs
	promptButtons := extHost.featureOn(featurePromptButtons)
	promptButtonsRev := s.promptButtonsRevision()
	inboxPend := s.inboxPending()
	extLinks := extHost.larkLinkStates(time.Now())
	resourceAlerts := sp.resourceAlertViewsCtx(ctx, time.Now())
	sp.mu.Lock()
	defer sp.mu.Unlock()
	now := time.Now()
	leaders := sp.leaderViewsLocked()
	pending, otherPending := sp.pendingBothScopesLocked(now)
	if pending == nil {
		pending = []PendingItem{}
	}
	workers, endedIndex, endedTotal, endedOmitted := splitSnapshotWorkers(sp.snapshotWorkersLocked(now, allWorkers), allWorkers)
	kbOn, kbRev, kbStatus := sp.kbViewLocked()
	return superCompactView{
		Leaders:             leaders,
		Pending:             pending,
		OtherPending:        otherPending,
		InboxPending:        inboxPend,
		ExtLinks:            extLinks,
		Workers:             workers,
		ResourceAlerts:      resourceAlerts,
		Workbench:           wb,
		DaySummaryRev:       sp.daySummary.rev.Load(),
		WbSnoozes:           sp.wbSnoozeViewLocked(),
		PromptButtons:       promptButtons,
		PromptButtonsRev:    promptButtonsRev,
		KB:                  kbOn,
		KBRev:               kbRev,
		KBStatus:            kbStatus,
		Activity:            buildSuperActivity(sp.st.Entries, leaders),
		ChatRevision:        sp.st.ChatRevision,
		EndedWorkerIndex:    endedIndex,
		EndedWorkersTotal:   endedTotal,
		EndedWorkersOmitted: endedOmitted,
		StrictProjects:      sp.strictProjectsLocked(),
	}
}

// summarizeCompact swaps the compact view's full workers for the browser
// summary outside the super lock.
func (s *Server) summarizeCompact(v superCompactView) superCompactView {
	workers, _ := v.Workers.([]*Worker)
	if workers == nil {
		return v
	}
	s.enrichEndedWorkerIndex(v.EndedWorkerIndex)
	v.Workers = s.workerSummaries(workers)
	return v
}

// Start with a recent contiguous window and cap large entry bodies. Keep
// the latest chat message if a run of worker events would hide it entirely.
func startupChatStart(entries []*Entry) int {
	const startupEntries = 24
	const startupEntryBytes = 64 << 10
	first, remaining := len(entries), startupEntryBytes
	for i := len(entries) - 1; i >= max(0, len(entries)-startupEntries); i-- {
		data, err := json.Marshal(entries[i])
		if err != nil {
			return i
		}
		if len(data) > remaining && first < len(entries) {
			break
		}
		remaining -= len(data)
		first = i
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if isMainChatMessage(entries[i]) {
			return min(first, i)
		}
	}
	return first
}

func sameRouterModel(a, b string) bool {
	return strings.TrimSuffix(strings.ToLower(a), "[1m]") == strings.TrimSuffix(strings.ToLower(b), "[1m]")
}

func (s *Server) superSnapshot(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	wantSummary := query.Get("workers") == "summary"
	allWorkers := query.Get("workers") == "all"
	if query.Get("entries") == "0" {
		compact := s.superCompactState(allWorkers)
		if wantSummary {
			compact = s.summarizeCompact(compact)
		}
		writeJSON(w, 200, compact)
		return
	}
	view := s.superStateWindow(r.Context(), query.Get("startup") == "1", allWorkers)
	var summarized []workerSummary
	if wantSummary {
		s.enrichEndedWorkerIndex(view.EndedWorkerIndex)
		summarized = s.workerSummaries(view.Workers)
	}
	writeJSON(w, 200, view.wireView(wantSummary, summarized))
}
