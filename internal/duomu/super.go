package duomu

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Super is Duomu's super-agent: one resident Router session (the herdr agent
// named "collie") that talks to the human and dispatches work, plus isolated
// Worker sessions (other herdr agents) that do it. Everything that reaches the
// system is a Trigger in a durable inbox; Duomu filters, routes, batches and
// delivers triggers whenever the target session is free.
type Super struct {
	s   *Server
	ext atomic.Pointer[extHost] // extHost paired with this Super generation
	db  *sql.DB
	bin string
	dir string // ~/.duomu

	codexResumesBusy atomic.Bool
	codexResumes     codexResumes // only touched while codexResumesBusy

	mu                    sync.Mutex
	draftSends            map[string]bool // drafts a request is sending right now; guarded by mu
	msgWriteMu            sync.Mutex
	searchSyncMu          sync.Mutex
	walCheckpointMu       sync.Mutex
	lastWALPassive        time.Time
	lastWALTruncate       time.Time
	dbMaintMu             sync.Mutex
	dbMaintRunning        atomic.Bool
	dbMaintWG             sync.WaitGroup
	lastDBMaint           time.Time
	lastDBMaintLoaded     bool
	uploadsGCRunning      atomic.Bool
	uploadsGCWG           sync.WaitGroup
	lastUploadsGC         time.Time
	lastUploadsGCLoaded   bool
	hubLiveLockMu         sync.Mutex
	hubLiveLock           *os.File
	hubLiveLockReady      atomic.Bool
	startedAt             time.Time
	shutdownDeadline      time.Time
	life                  context.Context // see lifetime
	endLife               context.CancelFunc
	searchBackfillOnce    sync.Once
	searchRunMu           sync.Mutex // guards the channels of the current backfill
	searchBackfillDone    chan struct{}
	searchStop            chan struct{}
	searchResume          chan struct{} // done channel of a backfill still waiting for the one before it
	searchStopOnce        sync.Once
	stateSaveVersions     stateSaveVersions
	searchHashes          map[string]string
	searchHashesInit      bool
	memMetaMu             sync.Mutex
	memMeta               map[string]memMetaEntry
	searchDeleteGen       uint64
	searchSyncBeforeWrite func() // test hook invoked between snapshot and DB write
	pruneBatchHook        func() // test hook invoked after each prune batch releases sp.mu
	st                    *State
	cacheGuard            cacheGuard
	smallModelAlerts      smallModelAlertTracker
	dirty                 bool
	deletedTimers         []string
	subs                  map[chan struct{}]bool
	mainRead              mainChatRead
	receiptReconcileAt    time.Time
	receiptReconcileAfter string
	receiptEventMarks     map[string]promptEventCursor
	brokenLogBaselines    map[string]bool

	baselineMu              sync.Mutex
	baselineInFlight        map[string]bool
	baselineWarnAt          map[string]time.Time
	screenReadFailAt        map[string]time.Time // worker → last throttled unreadable-terminal log
	deliveryBaselineTimeout time.Duration        // optional test override; zero uses the default
	deliveryPromptTimeout   time.Duration        // optional test override; zero uses the default

	receiptReconciling        bool
	unknownReceiptReconciling bool
	lateReceipts              []*Trigger
	routerSendFails           routerSendFailBook
	leaders                   leaderBook
	semanticSem               chan struct{}
	semanticImgSem            chan struct{}
	semanticWg                sync.WaitGroup
	selfMentionTakeovers      map[string]*selfMentionTakeover
	mediaSlotsOnce            sync.Once
	mediaSlots                chan struct{}
	mediaFetchMu              sync.Mutex
	mediaFetching             map[string]chan struct{}
	mediaFetchRetry           map[string]mediaFetchBackoff

	searchBackfillFirstDone chan struct{}                // first attempt finished; retries may still be running
	searchBackfillRetryBase time.Duration                // test override; zero uses the production default
	searchBackfillRetryHook func(attempt int, err error) // test hook for repairing an injected failure
	searchMemorySyncMu      sync.Mutex                   // isolates memory/dreams disk walk from searchSyncMu

	routerLaunching               bool
	routerFilesWG                 sync.WaitGroup
	promiseMu                     sync.Mutex
	promiseCheckFn                func(*promiseTurn) // optional synchronous test hook
	routerRestarting              bool
	rereadTrig                    *Trigger // the pending "re-read ROUTER.md", if any
	routerLaunchAt                time.Time
	routerLaunchGen               uint64
	routerStartupCancelled        bool
	routerCancelledPane           string
	routerConfirmedLoginPane      string
	routerConfirmedLoginWorkspace string
	routerConfirmedLoginSession   string
	routerConfirmedLoginGen       uint64
	routerLoginRevokeSeq          uint64
	routerFresh                   bool
	routerTurn                    *routerTurn
	routerFallback                routerFallbackRuntime
	dispatchFailover              dispatchFailoverRuntime
	dispatchCooldownSeq           uint64
	ownAIRests                    map[string]time.Time // channel key -> when it may be used again
	dispatchCooldownVer           map[string]uint64
	routerProbeCache              *routerPrimaryProbeCache
	routerProbeRunning            bool
	routerCascadeRunning          bool
	routerSending                 bool
	// delivering counts prompt dispatches currently in flight per target,
	// including sends spawned outside tick's sending.Wait (detached worker
	// auto-compact handoffs). recoverDeliveries leaves their ReadBack-less
	// journal attempts alone until the dispatch settles.
	delivering                map[string]int
	convRetryInFlight         map[string]bool // trigger IDs with a manual channel retry in flight (guarded by mu)
	routerPriorityStreak      int
	routerConsecutiveExternal int                  // consecutive external dispatches since the last ordinary background turn
	selfReplyAt               map[string]time.Time // latest manual self-reply timestamp per conv[/topic]
	routerWakeCh              chan struct{}
	watchBatchWakeCh          chan struct{}
	routerDebounceTimer       *time.Timer
	routerDebounceDueAt       time.Time
	convErrorsSettledAt       time.Time // last settleConvErrorsLocked pass
	routerDebounceDisabled    bool
	webTyping                 map[string]time.Time
	nowFn                     func() time.Time
	reconcileTimeout          time.Duration
	daySummary                daySummaries
	wbSnoozes                 wbSnoozes
	privateAskPane            string // latest prompt in this Router pane belongs to a private Workbench turn
	routerScreen              screenMark
	routerNudged              bool // the watchdog interrupted this turn once already
	routerFails               int  // Router launches in a row that failed, each retried by a later tick
	routerSwitch              *routerSelection
	routerProblem             string
	routerFailTold            bool      // the human heard about this run of failures
	routerMissingPaneWarnKey  string    // dedup key for missing-Router-pane delivery warnings
	dreamFailAt               time.Time // the last dream that failed; the next waits a while
	routerUsage               ctxUsage
	routerCacheGen            uint64    // bumped on router close, restart, launch, or target change
	routerInvalidatedAt       time.Time // latest router identity invalidation timestamp
	routerLiveKnownAt         time.Time // when the target machine last confirmed router presence/absence
	routerLiveKnown           bool      // whether routerLiveKnownAt applies to current gen/closeSeq
	routerLiveSampleAt        time.Time // source timestamp for ordering observations
	routerViewProbe           routerViewProbe
	routerAuthProbe           *routerAuthRead
	routerInUseSeen           routerInUse
	keptPanesLookedAt         time.Time
	keptPaneRests             map[string]keptPaneRest
	lastRouterLive            *routerLiveCache // most recently confirmed live Router for current identity
	closingRetiredRouters     map[string]*retiredRouter
	// The model and effort the running router was launched with (unknown after a hub restart).
	routerRun            *[2]string
	routerLaunched       *routerLaunch                 // where and how the running router was started
	rsync                routerSync                    // the router folder's mirror on that computer
	handover             *handover                     // set while the router writes its memory before a fresh session
	dream                *dreamRun                     // set while Duomu sleeps and a dream session tidies its memory
	wb                   *workbench                    // the workbench: modules the human pins, and what agents may read of them
	kb                   *kbEngine                     // default-off knowledge-base experiment; inert until enabled
	lastTrust            map[string]string             // pane → most recently submitted trust dialog signature
	lastAutoApprove      map[string]autoApproveAttempt // pane → most recent command auto-approve attempt
	lastAnswer           map[string]time.Time          // pane → when a dialog there was just answered
	lastScreen           map[string]screenMark
	authWallPending      map[string]authWallPendingHit // worker → terminal wall candidate awaiting re-scan confirmation
	authWallConfirmDelay time.Duration                 // optional test override; zero uses the default
	hardQuotaTailTimeout time.Duration                 // optional test override; zero uses workerHardQuotaTailTimeout
	transcripts          map[string]*transcript
	convAnswering        map[string]bool                                           // requests whose answer is being queued; a replay must not commit meanwhile
	turnProofFn          func(ctx context.Context, req turnProofRequest) turnProof // nil: ask the node
	workerReportState    map[string]workerReportTrack                              // worker → latest report and subsequent activity
	workerCallerTokens   map[string]workerCallerTokenRecord
	routerCallerTokens   []routerCallerTokenRecord
	noAgent              map[string]time.Time // worker → since when its pane has had no agent in it

	// workerMissed counts consecutive ticks where a settled worker was absent
	// from the live agent list; it absorbs single-frame herdr/tunnel glitches.
	workerMissed map[string]int
	// workerMissingSince records the first absence tick behind workerMissed so
	// the eventual EndedAt keeps the real disappearance time, not the debounce
	// tick that confirmed it.
	workerMissingSince map[string]time.Time
	// workerMissSample records the latest machine snapshot version/timestamp
	// counted for workerMissed so a single reused watch snapshot cannot advance
	// absence debounce multiple times.
	workerMissSample map[string]tickAgentSample
	// workerSeenLive marks workers observed alive at least once, so a startup
	// grace can protect never-seen launches from a stale live snapshot.
	workerSeenLive map[string]bool
	// Bypass-flag self-heal: bypassVerified caches the herdr connection generation
	// at which a pane's live argv was confirmed to carry the permission bypass
	// flags, so a herdr reconnect/restart forces re-verification;
	// workerNeedsBypassRelaunch flags active panes that must be healed once their
	// turn settles; bypassRelaunching/bypassRelaunchAt serialize and rate-limit
	// relaunches.
	bypassVerified            map[string]bypassVerifyStamp
	workerNeedsBypassRelaunch map[string]bool
	bypassRelaunching         map[string]bool
	bypassRelaunchAt          map[string]time.Time
	bypassRelaunchAttempts    map[string]int
	bypassReconcileRunning    bool

	unanswered              map[string]time.Time // machine → since when it hasn't answered the tick's list
	workerSpawnCancels      map[string]workerSpawnHandle
	workerCompacts          map[string]*workerCompactState
	tickListStartedAt       time.Time
	tickAgentPolls          tickAgentPolls
	workerUsageFn           func(ctx context.Context, kind, pane, session, cwd string) ctxUsage
	startingRecoveryPending bool
	startingRecovery        startingRecoveryState
	liveNameProbes          map[string]chan struct{}
	pinnedCache             map[string]*Entry    // older pinned entries resolved from SQLite
	heldCache               map[string]*Entry    // held pending entries, likewise
	clearedHeld             map[string]*Entry    // recently cleared held entries for undo recovery
	topicChatAt             map[string]time.Time // latest real chat time per topic, independent of memory trim
	topicChatChecked        map[string]bool      // topics already checked in SQLite for historical chat time
	topicChatRecompute      map[string]bool      // topics invalidated after mutation that must recompute from SQLite + memory
	topicChatDirty          bool
	topicDoneAt             map[string]time.Time // authoritative completion time per topic when explicitly closed
	topicDoneDirty          bool
	topicManualClosed       map[string]manualCloseRecord // topics the human manually closed, with their dismissed decisions
	topicManualDirty        bool
	topicColors             map[string]int // topic -> persisted palette slot (1..topicColors)
	topicColorsPending      map[string]int // topic -> color awaiting retry after transient SQLite error
	taskIndexAt             time.Time      // last refresh of the generated task index
	taskIndexSyncNeeded     bool           // generated task index changed and should sync after sp.mu unlocks
	remindLookAt            time.Time      // when to look again for the daily reminder
	notifications           notificationQueue
	notifyBuf               []notice
	notifyAt                time.Time
	seenAt                  time.Time           // when a page of Duomu was last open in front of you
	activeAt                time.Time           // when you last typed, clicked or scrolled on a page in front of you
	seenPages               map[string]pageSeen // page → its last word, until it goes to the background
	seenURL                 string              // where that page was, for the link in a notification
	push                    *webPush            // the browsers notifications are pushed to
	apns                    *apnsPush           // the iOS devices APNs alerts and Live Activities are pushed to
	answering               map[string]bool     // pane submissions until their outcome is recorded
	picked                  map[string]Answer   // pane → the choice a page clicked on its dialog card
	watches                 []*ExtWatchRule     // persisted zero-token external watch / trigger rules
	watchPruneAt            time.Time
	semanticHook            IngressSemanticHook // optional Layer-1 small-model classifier hook
	superGuard
	runtimeAlerts runtimeAlertTracker

	snapshotSeq           atomic.Uint64
	resourceDismissMu     sync.Mutex
	resourceDismissLoaded bool
	resourceDismissFlight chan struct{}
	resourceDismissSet    map[string]bool

	worktreeCooldown        time.Duration
	worktreeCooldownSet     bool
	worktreeSweepAt         time.Time
	worktreeSweeping        bool
	worktreeReclaiming      map[string]bool // worktreeKey(machine, path) -> non-dry-run reclaim in flight
	worktreePending         map[string]int  // worktreeKey(machine, path) -> in-flight spawn/resume reservations
	worktreeCreating        map[string]int  // machine -> in-flight --worktree creations not yet registered
	worktreeProcCheck       func(string) ([]int, error)
	worktreeAfterCreateHook func(worktreeCreateResult) // test hook between node create and Hub registration

	projectScopes map[string]*ProjectScopeConfig
	routerRecall  routerRecallState
}

type screenMark struct {
	hash  string
	since time.Time
	flag  bool
}

const (
	routerName  = "collie"
	routerLabel = "collie · router"
)
const mainThread = "chat:main"

// lifetime is over when the hub shuts down or replaces sp. Stepping down does
// not end it: sp still answers readers then, and may become active again.
func (sp *Super) bindExt(ext *extHost) {
	if sp == nil {
		return
	}
	sp.ext.Store(ext)
	if sp.wb != nil {
		sp.wb.ext = ext
	}
}

// extHost returns the extHost paired with this Super generation so timers and
// async callbacks on a retired Super can never cross into a newer database.
func (sp *Super) extHost() *extHost {
	if sp == nil {
		return nil
	}
	if ext := sp.ext.Load(); ext != nil {
		return ext
	}
	// Fallback only for minimal unit tests that attach Server.ext separately
	// while this Super is still active on the same database generation.
	if sp.s != nil && sp.lifetime().Err() == nil {
		if g := sp.s.currentGen(); g != nil && (g.sup == nil || g.sup == sp || (sp.db != nil && g.ext != nil && g.ext.store != nil && g.ext.store.db == sp.db)) {
			return g.ext
		}
	}
	return nil
}

func (sp *Super) lifetime() context.Context {
	if sp.life == nil {
		return context.Background()
	}
	return sp.life
}

func (sp *Super) endLifetime() {
	if sp.endLife != nil {
		sp.endLife()
	}
}

func newSuper(s *Server, dir string) (*Super, error) {
	return newSuperWithMode(s, dir, false)
}

func newSuperStrict(s *Server, dir string) (*Super, error) {
	return newSuperWithMode(s, dir, true)
}

func newSuperWithMode(s *Server, dir string, strictDecode bool) (*Super, error) {
	bin := agentCLIPath(dir)
	life, endLife := context.WithCancel(context.Background())
	sp := &Super{
		s: s, dir: dir, bin: bin,
		subs:               map[chan struct{}]bool{},
		routerWakeCh:       make(chan struct{}, 1),
		watchBatchWakeCh:   make(chan struct{}, 1),
		webTyping:          map[string]time.Time{},
		lastScreen:         map[string]screenMark{},
		authWallPending:    map[string]authWallPendingHit{},
		transcripts:        map[string]*transcript{},
		workerReportState:  map[string]workerReportTrack{},
		workerCallerTokens: map[string]workerCallerTokenRecord{},
		noAgent:            map[string]time.Time{},
		unanswered:         map[string]time.Time{},
		life:               life,
		endLife:            endLife,
		searchStop:         make(chan struct{}),
		searchHashes:       map[string]string{},

		workerMissed:              map[string]int{},
		workerMissingSince:        map[string]time.Time{},
		workerMissSample:          map[string]tickAgentSample{},
		workerSeenLive:            map[string]bool{},
		bypassVerified:            map[string]bypassVerifyStamp{},
		workerNeedsBypassRelaunch: map[string]bool{},
		bypassRelaunching:         map[string]bool{},
		bypassRelaunchAt:          map[string]time.Time{},
		bypassRelaunchAttempts:    map[string]int{},
		projectScopes:             map[string]*ProjectScopeConfig{},
	}
	if err := sp.acquireHubLiveLock(); err != nil {
		return nil, err
	}
	var initOK bool
	defer func() {
		if !initOK {
			sp.releaseHubLiveLock()
			if sp.db != nil {
				_ = sp.db.Close()
			}
		}
	}()
	db, err := openDB(filepath.Join(dir, "herd.db")) // ~/.collie/collie.db belongs to another app
	if err != nil {
		return nil, err
	}
	sp.db = db
	sp.searchDeleteGen = readSearchDeleteGen(db)
	if sp.st, err = loadStateWithMode(db, strictDecode); err != nil {
		return nil, err
	}
	if err := sp.initStateSaveVersions(); err != nil {
		if closeErr := db.Close(); closeErr != nil {
			log.Printf("close state database: %v", closeErr)
		}
		return nil, fmt.Errorf("initialize state save versions: %w", err)
	}
	sp.loadLastDBMaint()
	sp.loadLastUploadsGC()
	sp.startedAt = sp.now()
	if sp.mainRead, err = loadMainChatRead(db); err != nil {
		return nil, fmt.Errorf("load main chat read cursor: %w", err)
	}
	if err := sp.loadPrivateAskPane(); err != nil {
		return nil, fmt.Errorf("load private Router turn: %w", err)
	}
	if err := sp.loadRouterTurn(); err != nil {
		return nil, fmt.Errorf("load Router turn: %w", err)
	}
	if err := sp.loadRouterFallback(); err != nil {
		return nil, fmt.Errorf("load Router failover: %w", err)
	}
	if err := sp.loadDispatchFailover(); err != nil {
		return nil, fmt.Errorf("load dispatch failover: %w", err)
	}
	if err := sp.loadTopicChatAt(); err != nil {
		return nil, fmt.Errorf("load topic chat times: %w", err)
	}
	sp.topicManualClosed = loadTopicManualCloseLocked(sp.db)
	if err := sp.loadTopicColors(); err != nil {
		return nil, fmt.Errorf("load topic colors: %w", err)
	}
	if err := sp.loadWbSnoozes(); err != nil {
		return nil, fmt.Errorf("load workbench snoozes: %w", err)
	}
	sp.syncArchivedTasksLocked(time.Now())
	sp.loadCallerTokensLocked()
	sp.loadRouterCallerTokensLocked()
	if err := sp.loadRouterRecall(); err != nil {
		return nil, fmt.Errorf("load Router recall: %w", err)
	}
	sp.recoverReceiptLaunches()
	sp.recoverHeldSelfMentionTriggers()
	sp.startingRecoveryPending = sp.hasOrphanStartingWorkersLocked()
	if sp.leaders, err = loadLeaderBook(db); err != nil {
		return nil, err
	}
	sp.wb = newWorkbench(db, dir, sp.routerDir())
	sp.wb.owner = sp
	if sp.kb, err = newKBEngine(sp); err != nil {
		return nil, err
	}
	if sp.push, err = newWebPush(db); err != nil {
		return nil, fmt.Errorf("web push: %w", err)
	}
	if sp.apns, err = newAPNSPush(db, apnsHubID(sp.push.key.publicKey())); err != nil {
		return nil, fmt.Errorf("apns push: %w", err)
	}
	if err := sp.loadWatchRules(); err != nil {
		return nil, fmt.Errorf("load watch rules: %w", err)
	}
	if err := sp.loadProjectScopeConfigs(); err != nil {
		return nil, fmt.Errorf("load project scope configs: %w", err)
	}
	sp.startSearchBackfill()
	initOK = true
	return sp, nil
}

// ---------------------------------------------------------------- state plumbing

// changed requires sp.mu to be held.
func (sp *Super) changed() {
	sp.dirty = true
	sp.notifySubscribersLocked()
}

func (sp *Super) notifySubscribersLocked() {
	sp.snapshotSeq.Add(1)
	sp.notifyVersionSubscribersLocked()
}

func (sp *Super) notifyVersionSubscribersLocked() {
	for ch := range sp.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (sp *Super) bumpTasksVersionLocked() {
	sp.syncArchivedTasksLocked(time.Now())
	sp.loadCallerTokensLocked()
	if sp.s != nil {
		sp.s.tasksVersion.Add(1)
	}
	sp.notifySubscribersLocked()
}

func (sp *Super) bumpTasksVersion() {
	if sp.s != nil {
		sp.s.tasksVersion.Add(1)
	}
	sp.mu.Lock()
	sp.syncArchivedTasksLocked(time.Now())
	sp.loadCallerTokensLocked()
	sp.notifySubscribersLocked()
	sp.mu.Unlock()
}

func (sp *Super) subscribe() (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	sp.mu.Lock()
	sp.subs[ch] = true
	sp.mu.Unlock()
	return ch, func() { sp.mu.Lock(); delete(sp.subs, ch); sp.mu.Unlock() }
}

func (sp *Super) flush() {
	if err := sp.flushErr(); err != nil {
		log.Printf("save state: %v", err)
	}
}

func (sp *Super) flushErr() error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.flushLocked()
}

func (sp *Super) flushLocked() error {
	sp.flushPendingTopicColorsLocked()
	if !sp.dirty {
		return sp.flushTopicChatIfNeededLocked()
	}
	sp.holdPendingLocked(time.Now()) // what still waits on you outlives the trim
	sp.preserveTopicChatBeforeTrimLocked()
	_ = sp.recomputePendingTopicChatAtLocked()
	if err := sp.saveStateWithTopicMetaLocked(); err != nil {
		return err
	}
	sp.st.trim() // history beyond the working set stays in SQLite
	sp.pruneSearchHashesLocked()
	sp.dirty, sp.deletedTimers = false, nil
	return nil
}

func (sp *Super) addEntryLocked(role, thread, text, ref, tone string) *Entry {
	return sp.addEntryReplyLocked(role, thread, text, ref, tone, nil, nil, false)
}

func (sp *Super) addEntryReplyLocked(role, thread, text, ref, tone string, re *Quote, opts []string, check bool) *Entry {
	return sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: role, Thread: thread, Text: text, At: time.Now(), Ref: ref, Tone: tone, Re: re, Options: opts, Check: check})
}

func (sp *Super) appendEntryLocked(e *Entry) *Entry {
	return sp.appendEntryWithNotifyLocked(e, true)
}

func (sp *Super) appendEntrySilentLocked(e *Entry) *Entry {
	return sp.appendEntryWithNotifyLocked(e, false)
}

func (sp *Super) appendEntryWithNotifyLocked(e *Entry, notify bool) *Entry {
	sp.tagEntryLocked(e)
	if e != nil && e.Topic != "" && !e.Removed && isMainThread(e.Thread) {
		// Any fresh main-thread activity on a manually closed topic reopens it;
		// the next view derives state from the live signals instead of the marker.
		if entryReopensManualClose(e) {
			sp.reopenManualCloseLocked(e.Topic)
		}
		active := len(cleanOptions(e.Options)) > 0 || e.Check || sp.topicHasRunningWorkerLocked(e.Topic)
		sp.ensureTopicColorLocked(e.Topic, active)
	}
	sp.recordTopicChatEntryLocked(e)
	applyDone := sp.prepareEntryTopicDoneLocked(e)
	sp.st.Entries = append(sp.st.Entries, e)
	applyDone()
	if isMainChatMessage(e) {
		sp.mainRead.Latest = e.ID
		if sp.mainRead.Unread == 0 {
			sp.mainRead.FirstUnread = e.ID
		}
		sp.mainRead.Unread++
	}
	if notify {
		if e.Role == "collie" || e.Tone == "blocked" || e.Tone == "error" || e.Tone == toneRemind {
			sp.queueNotifyLocked(e)
		}
		if e.Tone == "done" || e.Tone == "error" {
			sp.queueAPNSCompletionLocked(e)
		}
	}
	sp.changed()
	return e
}

const maxReplyOptions = 6

// maxOptionRunes: a quick reply is sent back as the human's answer, so an
// option keeps its whole text up to this many characters, with no "…".
const maxOptionRunes = 240

func cleanOptions(raw []string) []string {
	var out []string
	for _, s := range raw {
		s = oneLine(s)
		if r := []rune(s); len(r) > maxOptionRunes {
			s = strings.TrimSpace(string(r[:maxOptionRunes]))
		}
		if s == "" || slices.Contains(out, s) {
			continue
		}
		out = append(out, s)
		if len(out) >= maxReplyOptions {
			break
		}
	}
	return out
}

// Reply posts Duomu's message to a conversation thread, with optional quote,
// quick-reply buttons or --check review flag, and returns any soft warning for the CLI.
func (sp *Super) Reply(thread, text, reID string, options []string, check ...bool) (*Entry, string) {
	e, warn, err := sp.reply(thread, text, reID, options, len(check) > 0 && check[0], nil, nil, "", "", "")
	if err != nil {
		return nil, err.Error()
	}
	return e, warn
}

func (sp *Super) reply(thread, text, reID string, options []string, check bool, reminder *inboxReminder, files []replyFile, origin, cwd, topic string) (*Entry, string, error) {
	return sp.replyWithAutoPick(thread, text, reID, options, check, reminder, files, origin, cwd, topic, nil)
}

func (sp *Super) replyWithAutoPick(thread, text, reID string, options []string, check bool, reminder *inboxReminder, files []replyFile, origin, cwd, topic string, declaration *autoPickDeclaration, sources ...string) (*Entry, string, error) {
	text = strings.TrimSpace(text)
	if thread == "" {
		thread = mainThread
	}
	opts := cleanOptions(options)
	sp.mu.Lock()
	anchorTrig, selectedTrig, err := sp.resolveWatchDraftReminderLocked(reID, reminder)
	if err != nil {
		sp.mu.Unlock()
		return nil, "", err
	}
	if reminder != nil && reminder.WatchBatchID != "" {
		if err := sp.watchBatchRepliedLocked(sp.db, reminder.WatchBatchID); err != nil {
			sp.mu.Unlock()
			return nil, "", err
		}
	}
	if reminder != nil && reminder.WatchDeliveryGroup != "" {
		if err := sp.watchDeliveryGroupRepliedLocked(sp.db, reminder.WatchDeliveryGroup); err != nil {
			sp.mu.Unlock()
			return nil, "", err
		}
	}
	if err := sp.checkDraftSelfRepliedLocked(reID, anchorTrig, selectedTrig, reminder); err != nil {
		sp.mu.Unlock()
		return nil, "", err
	}
	prevSeq := sp.st.Seq
	limit := sp.st.Settings.ReplyChars
	draftRequest, err := sp.draftReplyAnchorLocked(reID, thread)
	if err != nil {
		sp.mu.Unlock()
		return nil, "", err
	}
	if draftRequest != nil {
		reID = draftRequest.ID
	}
	re, _ := sp.derefReplyQuoteLocked(reID)
	if re == nil && draftRequest != nil && draftRequest.Source == "chat" {
		re = sp.draftChatQuoteLocked(reID)
	}
	e := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: thread, Text: text, At: time.Now(), Re: re, Options: opts, Check: check, InboxReminder: reminder, Files: files, Machine: origin, Cwd: cwd}
	e.Topic = sp.replyTopicLocked(topic, reID)
	pane := ""
	if (sp.st.Settings.RouterFailover.Enabled || sp.routerFallback.Intent != nil) &&
		len(sources) != 0 && sources[0] != "" && sp.s != nil && sp.s.herdr != nil &&
		sp.listedRouterPaneLocked() == sources[0] {
		pane = sources[0]
		sp.markColdSwitchReplyOriginLocked(e, reID, pane)
	}
	if e.Topic != "" && (e.Re == nil || e.Re.Entry == "") {
		if q := sp.topicChatQuoteLocked(reID); q != nil {
			re, e.Re = q, q
		}
	}
	e.TurnReplyTo = sp.turnReplyTargetLocked(thread, reID, e, sources)
	if err := sp.clearSilentAckLocked(e, reID); err != nil {
		sp.mu.Unlock()
		return nil, "", err
	}
	sp.fileQuotedLocked(e.Topic, re, reID)
	autoWarn := ""
	var changes *autoPickChanges
	if declaration != nil {
		blocked := autoPickBlockCheck(declaration.Action, e.Text, declaration.Choice, declaration.Rollback)
		duration, validDuration := autoPickDuration(sp.st.Settings.AutoPickSeconds)
		evidenceCount := len(e.Files)
		switch {
		case blocked.Reason != "":
			autoWarn = autoPickWarning(blocked.Reason)
			changes = &autoPickChanges{
				Activity: autoPickActivity("auto-pick-rejected-soft", "倒计时代选被红线门禁降级为人工卡", e, e.At, map[string]string{
					"action":         declaration.Action,
					"reason":         blocked.Reason,
					"scope":          blocked.Scope,
					"evidence_files": fmt.Sprint(evidenceCount),
				}),
			}
		case !validDuration || duration <= 0:
			autoWarn = autoPickWarning("disabled by settings")
			changes = &autoPickChanges{
				Activity: autoPickActivity("auto-pick-rejected-soft", "倒计时代选已关闭，保留人工卡", e, e.At, map[string]string{
					"action":         declaration.Action,
					"reason":         "disabled by settings",
					"scope":          "settings",
					"evidence_files": fmt.Sprint(evidenceCount),
				}),
			}
		default:
			timer := &Timer{
				ID: sp.st.nextID("ap"), Spec: autoPickSource, Thread: mainThread, Target: routerName,
				Topic: e.Topic, Text: "automatic recommended option settlement", DecisionID: e.ID,
				NextRun: e.At.Add(duration), Enabled: true, CreatedAt: e.At,
			}
			e.AutoPick = &AutoPick{
				Action:   declaration.Action,
				Choice:   declaration.Choice,
				Rollback: declaration.Rollback,
				TimerID:  timer.ID,
				State:    autoPickScheduled,
			}
			changes = &autoPickChanges{
				Timers: []*Timer{timer},
				Activity: autoPickActivity("auto-pick-scheduled", "已为推荐项开启倒计时代选", e, e.At, map[string]string{
					"action":         declaration.Action,
					"choice":         declaration.Choice,
					"timer_id":       timer.ID,
					"seconds":        fmt.Sprint(sp.st.Settings.AutoPickSeconds),
					"evidence_files": fmt.Sprint(evidenceCount),
				}),
			}
		}
	}
	if changes != nil {
		if err := sp.commitTriggerWithAutoPickLocked(nil, nil, e, nil, changes); err != nil {
			sp.st.Seq = prevSeq
			sp.mu.Unlock()
			return nil, "", err
		}
	} else if sp.db != nil && (e.TailSourceTrigger != "" || (reminder != nil && (reminder.DraftFor != "" || reminder.WatchBatchID != "" || reminder.WatchDeliveryGroup != ""))) {
		if err := sp.commitTriggerLocked(nil, nil, e, nil); err != nil {
			sp.st.Seq = prevSeq
			sp.mu.Unlock()
			return nil, "", err
		}
	} else {
		sp.appendEntryLocked(e)
	}
	sp.confirmReferencedReceiptLocked(reID, routerName, pane, e.At)
	if isMainThread(thread) {
		replyProj := sp.snapshotSearchProjectResolverLocked().resolveEntity(e.Cwd, e.Topic)
		sp.attachAutoRecallToReplyLocked(e, reID, replyProj)
	}
	sp.mu.Unlock()
	var warn string
	if strings.TrimSpace(reID) != "" && re == nil {
		warn = "--re " + reID + " is not an event or message I know; the reply went out without it"
	}
	if n := replyLen(text); limit > 0 && n > limit && len(opts) == 0 && len(files) == 0 {
		warn = fmt.Sprintf("reply is %d characters; chat replies are usually ≤%d. Fine if the human asked for detail or the result needs a list; otherwise keep the next one shorter", n, limit)
	}
	if autoWarn != "" {
		if warn != "" {
			autoWarn += "; " + warn
		}
		warn = autoWarn
	}
	return e, warn, nil
}

func (sp *Super) threadLocked(id string) *Thread {
	th := sp.st.Threads[id]
	if th == nil {
		th = &Thread{ID: id, Subscribers: []string{}, Triggers: []string{}}
		sp.st.Threads[id] = th
	}
	return th
}

func addSubscriberLocked(th *Thread, name string) {
	if !slices.Contains(th.Subscribers, name) {
		th.Subscribers = append(th.Subscribers, name)
	}
}

func (sp *Super) subscribeWorkerLocked(th *Thread, name string) {
	if th == nil || name == "" {
		return
	}
	addSubscriberLocked(th, name)
	if isExternalOrDraftThread(th.ID) {
		sp.markWorkerSearchExcludedLocked(sp.st.Workers[name])
	}
}

func (sp *Super) removeSubscriberLocked(th *Thread, name string) {
	if th == nil || name == "" {
		return
	}
	if isExternalOrDraftThread(th.ID) && slices.Contains(th.Subscribers, name) {
		sp.markWorkerSearchExcludedLocked(sp.st.Workers[name])
	}
	th.Subscribers = remove(th.Subscribers, name)
}

// Ingest puts one trigger in the inbox after the fast-path policy check.
// It returns the trigger (nil when it was a duplicate).
func (sp *Super) Ingest(source, thread, from, text, key, target, ref string) *Trigger {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.ingestLocked(source, thread, from, text, key, target, ref)
}

func (sp *Super) ingestLocked(source, thread, from, text, key, target, ref string) *Trigger {
	t, th := sp.prepareTriggerLocked(source, thread, from, text, key, target, ref)
	sp.publishTriggerLocked(t, th)
	return t
}

// prepareTriggerLocked reserves an ID and builds the records before publishing
// them. Callers that acknowledge an external event commit them first.
func (sp *Super) prepareTriggerLocked(source, thread, from, text, key, target, ref string) (*Trigger, *Thread) {
	if key != "" {
		for i := len(sp.st.Triggers) - 1; i >= 0 && i > len(sp.st.Triggers)-400; i-- {
			if sp.st.Triggers[i].Key == key {
				return nil, nil
			}
		}
	}
	if thread == "" {
		thread = mainThread
	}
	pol := sp.st.policyFor(source)
	action := pol.Action
	if source == inboxDraftSource || source == inboxDraftResultSource {
		action = "respond"
	} else if len(pol.Allow) > 0 && !slices.Contains(pol.Allow, from) {
		action = "ignore"
	}
	t := &Trigger{
		ID: sp.st.nextID("t"), Source: source, Thread: thread, From: from, Text: text,
		At: sp.now(), Action: action, Status: "queued", Key: key, Ref: ref,
	}
	if action == "ignore" {
		t.Status = "ignored"
	} else if target != "" {
		t.Targets = []string{target}
	}
	th := &Thread{ID: thread, Subscribers: []string{}, Triggers: []string{}}
	if current := sp.st.Threads[thread]; current != nil {
		*th = *current
		th.Triggers = slices.Clone(th.Triggers)
	}
	th.LastAt = t.At
	th.Triggers = append(th.Triggers, t.ID)
	return t, th
}

// triggerInMemoryLocked returns the in-memory trigger with the given ID, or nil
// when it has aged out of the in-memory window. Callers must hold sp.mu.
func (sp *Super) triggerInMemoryLocked(id string) *Trigger {
	for i := len(sp.st.Triggers) - 1; i >= 0; i-- {
		if sp.st.Triggers[i].ID == id {
			return sp.st.Triggers[i]
		}
	}
	return nil
}

// triggerInMemoryByKeyLocked returns the in-memory trigger with the given
// idempotency key, or nil. Callers must hold sp.mu.
func (sp *Super) triggerInMemoryByKeyLocked(key string) *Trigger {
	if key == "" {
		return nil
	}
	for i := len(sp.st.Triggers) - 1; i >= 0; i-- {
		if sp.st.Triggers[i].Key == key {
			return sp.st.Triggers[i]
		}
	}
	return nil
}

// persistTriggerOnlyLocked writes one trigger (and the state seq) in its own
// transaction. Callers must hold sp.mu. On failure the in-memory seq is restored
// and the error is returned so the caller can leave any in-memory flag intact.
func (sp *Super) persistTriggerOnlyLocked(t *Trigger) error {
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	prevSeq := sp.st.Seq
	rollback := func() {
		_ = tx.Rollback()
		sp.st.Seq = prevSeq
	}
	if err := writeStateSeq(tx, sp.st.Seq); err != nil {
		rollback()
		return err
	}
	if err := writeTrigger(tx, t); err != nil {
		rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		rollback()
		return err
	}
	return nil
}

func (sp *Super) publishTriggerLocked(t *Trigger, th *Thread) {
	if t == nil {
		return
	}
	sp.st.Triggers = append(sp.st.Triggers, t)
	*sp.threadLocked(th.ID) = *th
	sp.changed()
}

// ---------------------------------------------------------------- run loop

func (sp *Super) now() time.Time {
	if sp != nil && sp.nowFn != nil {
		return sp.nowFn()
	}
	return time.Now()
}

func (sp *Super) Run(ctx context.Context) {
	stopNotifications := context.AfterFunc(ctx, sp.notifications.stop)
	defer stopNotifications()
	if sp.s != nil && sp.extHost() != nil {
		go sp.extHost().runDocAI(ctx)
	}
	go sp.runWatchBatchScheduler(ctx)
	// The knowledge-base only starts its schema and worker when enabled; a
	// closed install keeps its default-off, zero-write behavior.
	if sp.kb != nil && sp.kb.currentSettings().Enabled && (sp.s == nil || sp.s.kbPlacement == nil) {
		sp.kb.start()
	}
	// A new build may change the router's instructions: the next session
	// (a handover, a dream, a restart) reads them fresh.
	if err := sp.writeRouterFiles(); err != nil {
		log.Printf("router files: %v", err)
	}
	sp.startStartingRecovery(ctx)
	tick := time.NewTicker(1500 * time.Millisecond)
	defer tick.Stop()
	save := time.NewTicker(2 * time.Second)
	defer save.Stop()
	walTick := time.NewTicker(walPassiveInterval)
	defer walTick.Stop()
	activityPrune := time.NewTicker(5 * time.Minute)
	defer activityPrune.Stop()
	if err := sp.pruneActivityLogs(sp.now()); err != nil {
		log.Printf("activity log retention: %v", err)
	}
	runTick := func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("super tick panic: %v", r)
			}
		}()
		now := sp.now()
		expired := sp.expireResourceAlerts(now)
		if sp.dropUnusedSmallModelAlerts() || expired {
			sp.resourceAlertChanged()
		}
		sp.maybeSurfaceOfflineAlerts(now)
		sp.tick(ctx)
		sp.syncRouterDue()
	}
	for {
		select {
		case <-ctx.Done():
			sp.notifications.stop()
			sp.stopRouterViewProbe()
			sp.stopRouterDebounceTimer()
			if sp.kb != nil {
				sp.kb.stop()
			}
			// A single budget bounds the waits on this exit path. The flush and
			// maintenance drain give up once it elapses; the final checkpoint is
			// entered only while meaningful time remains (it cannot itself be
			// cancelled mid-statement, but runs on an idle connection).
			deadline := sp.armShutdownDeadline(sp.now())
			if !sp.flushWithTimeout(time.Until(deadline)) {
				log.Printf("shutdown flush exceeded budget; continuing without waiting")
			}
			if rem := time.Until(deadline); rem > 0 {
				if !sp.waitDBMaintenanceWithTimeout(rem) {
					log.Printf("db maintenance still running after %s shutdown wait; exiting without waiting", rem.Round(time.Millisecond))
				}
			}
			if rem := time.Until(deadline); rem > 0 {
				if !sp.waitUploadsGCWithTimeout(rem) {
					log.Printf("uploads gc still running after %s shutdown wait; exiting without waiting", rem.Round(time.Millisecond))
				}
			}
			if !waitWithTimeout(time.Until(deadline), sp.notifications.wg.Wait) {
				log.Printf("notification shutdown exceeded budget")
			}
			if sp.db != nil && time.Until(deadline) > dbShutdownCheckpointFloor {
				_, _ = sp.mergeWAL("TRUNCATE")
			}
			return
		case <-save.C:
			sp.tickLeaders(ctx)
			sp.flush()
			sp.sendNotifications()
			sp.syncAPNSLiveActivity()
		case <-walTick.C:
			now := sp.now()
			sp.maybeCheckpointWAL(now)
			sp.maybeRunScheduledDBMaintenance(now)
			sp.maybeRunScheduledUploadsGC(ctx, now)
		case <-activityPrune.C:
			if err := sp.pruneActivityLogs(sp.now()); err != nil {
				log.Printf("activity log retention: %v", err)
			}
		case <-sp.routerWakeCh:
			runTick()
		case <-tick.C:
			runTick()
		}
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func agentCLIPath(dir string) string {
	bin := currentMigrationStatus().binary
	if bin == "" {
		bin, _ = os.Executable()
	}
	if resolved, err := filepath.EvalSymlinks(bin); err == nil {
		bin = resolved
	}
	return stableBin(bin, dir)
}

func stableBin(exe, dir string) string {
	if !strings.Contains(exe, "go-build") {
		return exe
	}
	dst := filepath.Join(dir, "bin", "duomu")
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return exe
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		return exe
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, b, 0o755); err != nil {
		return exe
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return exe
	}
	return dst
}

// collieAllow is the Claude Code permission rule set for calling the Duomu
// CLI by its supplied path and by name.
func collieAllow(bin string, extra ...string) []string {
	rules := []string{
		"Bash(duomu:*)", "Bash(duomu *)",
		"Read(~/.duomu/uploads/**)",
	}
	// Claude matches the resolved path too; home is often a symlink.
	if up, err := filepath.EvalSymlinks(filepath.Join(collieDir(), "uploads")); err == nil {
		rules = append(rules, "Read(/"+up+"/**)")
	}
	if bin != "" && bin != "duomu" {
		rules = append(rules, "Bash("+bin+":*)", "Bash("+bin+" *)")
	}
	return append(rules, extra...)
}
