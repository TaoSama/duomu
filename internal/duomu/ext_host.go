package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// The hub side of extensions (extensions/README.md): which are on and where
// they run, one connection to each (through the process side, ext_proc.go),
// and the calls Duomu makes on them. What happens to their messages is in
// inbox.go.

const (
	extRedialWait    = 10 * time.Second
	extArchiveEvery  = 10 * time.Minute
	extArchiveRetry  = time.Second
	extInterestEvery = 30 * time.Second
	extCallWait      = 30 * time.Second
	extLoginWait     = 50 * time.Second // under the reverse proxy's 60 s: a slow first step is retried by the page
	extViewLogs      = 12
)

var extStatusEvery = time.Minute

// ExtSetting is what you chose for one extension (kv "ext_settings").
type ExtSetting struct {
	ID      string         `json:"id"`
	Enabled bool           `json:"enabled"`
	Machine string         `json:"machine"`          // machine id, "" for the hub
	Chosen  bool           `json:"chosen,omitempty"` // you picked Machine (needed when the manifest says ask)
	Config  map[string]any `json:"config,omitempty"`
	// Proxy: its own proxy on that computer, "" for the computer's (ext_proxy.go).
	Proxy string `json:"proxy,omitempty"`
	// MemoryLimitMB optionally overrides the soft memory limit (0: default, -1: off).
	MemoryLimitMB int `json:"memory_limit_mb,omitempty"`
	// NoWrites refuses its actions that change something (readonly false).
	NoWrites     bool      `json:"no_writes,omitempty"`
	AutoUpdate   string    `json:"auto_update,omitempty"` // "" follows the market setting; "off" pauses automatic updates
	BindingEpoch uint64    `json:"binding_epoch,omitempty"`
	EnabledAt    time.Time `json:"enabled_at,omitzero"`
}

type extHost struct {
	s          *Server
	sp         *Super
	home       string
	store      *extStore
	smallModel *smallModelHost

	departments larkDepartments

	cfgMu                     sync.Mutex // one configure at a time: an old program stops before a new one starts
	marketMu                  sync.Mutex // the marketplaces' list and tokens
	marketRefresh             atomic.Bool
	autoWake                  chan struct{}
	alertWake                 chan struct{}
	alertViews                atomic.Pointer[[]resourceAlertView]
	updateLocks               sync.Map
	updateMu                  sync.Mutex
	updateJobs                map[string]ExtUpdateJob
	deferredUpdates           map[string]extDeferredUpdate
	updateStartWait           time.Duration
	updateStableWait          time.Duration
	updatePollWait            time.Duration
	lastActivity              sync.Map
	logins                    sync.Map
	draftMu                   sync.Mutex // in-flight AI reply drafts (never auto-sent)
	drafts                    map[string]*inboxDraft
	draftsRestored            bool
	draftPrunedAt             time.Time
	docDraftMu                sync.Mutex // in-flight document comment drafts (cancel & dedup)
	docDraftsByID             map[string]*activeDocDraft
	docDraftsByKey            map[docDraftKey]*activeDocDraft
	docDraftsByClientRef      map[string]*activeDocDraft
	canceledDocClientRefs     map[string]time.Time
	deciding                  sync.Map    // cards whose terminal submission is in progress
	ownerConfirmRuns          threadLanes // one run of approved calls per thread
	preloads                  inboxPreloads
	sourceReads               sync.Map // conversations whose stored copy is being brought up to date
	sending                   sync.Map // refs claimed by trySend, including preparation
	sendAttempts              sync.Map // ref -> time the active connector send RPC started
	actionEchoMu              sync.Mutex
	inFlightActions           map[string]*inFlightActionSend // ref -> in-flight larkx action send
	replayingEchoes           map[string]bool                // target -> its released messages are being replayed
	heldEchoSeq               uint64
	heldActionEchoes          map[string]*heldActionEcho // conv:msgID -> held incoming message
	unreadableActionEchoHolds map[string]string          // hold id -> decode error (quarantined on disk)
	actionHoldTimeout         time.Duration              // defaults to actionEchoHoldTimeout (5s)
	progressEdits             sync.Map                   // msgID -> true while an in-place progress edit RPC is running
	progressRecalling         sync.Map                   // conv\x00msgID -> true while a progress recall RPC is in flight
	starting                  sync.Map                   // conversation IDs with a dedicated worker launch in flight (key -> uint64 token)
	startingSeq               atomic.Uint64
	mu                        sync.Mutex
	stopped                   atomic.Bool
	cat                       map[string]*ExtManifest
	sets                      map[string]ExtSetting
	setsUnreadable            bool
	runs                      map[string]*extRun
	stoppingRuns              []*extRun
	ctx                       context.Context
	githubWebhook             githubWebhookState
	githubWebhookUnreadable   bool
	botAgents                 map[string]larkBotAgentSettings
	unreadableBotAgents       map[string]string
	larkBotViews              map[string][]extproto.BotStatus // last list per runtime computer, only for display
	larkBotViewsUnreadable    bool
	inboxOutages              map[string]*channelOutage
	inboxItems                map[string]*inboxItemSnapshot // guarded by mu
	inboxList                 inboxListCache

	// Serializes receipt sweeps across reconnect and outbox events.
	progressReceipts sync.Mutex

	avatarBytes []byte
	avatarType  string
	avatarURL   string

	// Cached hub-only larkx pending switches (refreshed under h.mu in
	// configure / startup); read lock-free from SSE and snapshot paths.
	pendingChatOn atomic.Bool
	pendingDocOn  atomic.Bool
	// lastPendingSig deduplicates SSE pushes: store changes that cannot move
	// the Feishu pending summary (other channels, muted chats, switched-off
	// categories) never reach main chat subscribers.
	lastPendingSig atomic.Value // string
}

// extRun is one enabled extension's connection.
type extRun struct {
	h             *extHost
	man           *ExtManifest
	set           ExtSetting
	usageProvider *usageProviderSnapshot // guarded by h.mu
	cancel        context.CancelFunc
	done          chan struct{}
	wake          chan struct{}

	mu                  sync.Mutex
	peer                *extproto.Peer
	proc                extProcState
	status              extproto.Status
	settingsSendMu      sync.Mutex
	settingsMu          sync.Mutex
	settingsBusy        bool
	settingsPending     bool
	statusAt            time.Time
	channelHealthyAt    time.Time
	channelAttachedAt   time.Time
	dialErr             string
	pull                chan struct{}
	pulling             sync.Mutex
	readSyncGate        chan struct{}
	readThroughInflight map[string]struct{}
	readPass            uint64
	readHotSeen         map[string]uint64
	readHotCycle        uint64
	readColdSeen        map[string]uint64
	readColdCycle       uint64
	readColdDue         bool
}

func (h *extHost) isStopped() bool {
	return h == nil || h.stopped.Load()
}

func newExtHost(s *Server, sp *Super, home string) *extHost {
	h, err := newExtHostWithMode(s, sp, home, false)
	if err != nil {
		log.Printf("ext: init host: %v", err)
	}
	return h
}

func newExtHostWithErr(s *Server, sp *Super, home string) (*extHost, error) {
	return newExtHostWithMode(s, sp, home, false)
}

func newExtHostWithMode(s *Server, sp *Super, home string, strictDecode bool) (*extHost, error) {
	store, err := newExtStoreWithMode(sp.db, strictDecode)
	if err != nil {
		return nil, err
	}
	h := &extHost{s: s, sp: sp, home: home, store: store, departments: larkDepartments{started: time.Now()},
		cat: map[string]*ExtManifest{}, sets: map[string]ExtSetting{}, runs: map[string]*extRun{},
		drafts: map[string]*inboxDraft{}, autoWake: make(chan struct{}, 1), alertWake: make(chan struct{}, 1),
		inFlightActions: map[string]*inFlightActionSend{}, heldActionEchoes: map[string]*heldActionEcho{},
		unreadableActionEchoHolds: map[string]string{},
		updateJobs:                map[string]ExtUpdateJob{}, deferredUpdates: map[string]extDeferredUpdate{},
		updateStartWait: extUpdateStartWait, updateStableWait: extUpdateStableWait, updatePollWait: extUpdatePollWait}
	h.lastPendingSig.Store("")
	if sp != nil {
		store.onPending = h.notifyPendingChanged
	}
	cat, err := extCatalog()
	if err != nil {
		log.Printf("ext: catalog: %v", err)
	}
	for _, m := range cat {
		h.cat[m.ID] = m
	}
	if err := h.initDefaultMarket(); err != nil {
		log.Printf("ext: initialize default market: %v", err)
	}
	h.loadMarketInstalled()
	for _, m := range scanLocalExts(home) {
		if h.cat[m.ID] == nil {
			h.cat[m.ID] = m
		}
	}
	if err := h.loadDBStateWithMode(sp, strictDecode); err != nil {
		return nil, err
	}
	sm, err := newSmallModelHostWithMode(h, strictDecode)
	if err != nil {
		return nil, err
	}
	h.smallModel = sm
	h.adoptFooterColor()
	if err := h.recoverActionEchoHoldsWithMode(strictDecode); err != nil {
		return nil, err
	}
	return h, nil
}

// reloadWarnings returns sorted keys of any single rows quarantined for decode
// errors during load (preserved on disk and protected against overwrite/delete).
func (h *extHost) reloadWarnings() []string {
	if h == nil {
		return nil
	}
	var out []string
	if h.store != nil {
		h.store.mu.Lock()
		for id := range h.store.unreadableConvs {
			out = append(out, "ext_convs:"+id)
		}
		h.store.mu.Unlock()
	}
	h.actionEchoMu.Lock()
	for id := range h.unreadableActionEchoHolds {
		out = append(out, "ext_action_echo_holds:"+id)
	}
	h.actionEchoMu.Unlock()
	h.mu.Lock()
	if h.setsUnreadable {
		out = append(out, "kv:ext_settings")
	}
	if h.larkBotViewsUnreadable {
		out = append(out, "kv:"+larkBotViewsKey)
	}
	for k := range h.unreadableBotAgents {
		out = append(out, "kv:"+k)
	}
	if h.githubWebhookUnreadable {
		out = append(out, "kv:"+managedStateKey)
	}
	h.mu.Unlock()
	if h.smallModel != nil {
		h.smallModel.mu.Lock()
		if h.smallModel.providersUnreadable {
			out = append(out, "kv:"+smallModelKVKey)
		}
		h.smallModel.mu.Unlock()
	}
	sort.Strings(out)
	return out
}

func (h *extHost) loadDBState(sp *Super) {
	if err := h.loadDBStateWithMode(sp, false); err != nil {
		log.Printf("ext: load db state: %v", err)
	}
}

func (h *extHost) loadDBStateWithMode(sp *Super, strictDecode bool) error {
	h.mu.Lock()
	h.sets = map[string]ExtSetting{}
	h.setsUnreadable = false
	var sets []ExtSetting
	if h.store != nil {
		raw, err := h.store.readKV("ext_settings")
		if err != nil {
			h.mu.Unlock()
			return fmt.Errorf("read kv \"ext_settings\": %w", err)
		}
		if raw != "" {
			if err := json.Unmarshal([]byte(raw), &sets); err != nil {
				log.Printf("ext: unreadable kv \"ext_settings\" (preserving on disk): %v", err)
				if strictDecode {
					h.mu.Unlock()
					return fmt.Errorf("decode kv \"ext_settings\": %w", err)
				}
				h.setsUnreadable = true
			}
		}
	}
	cleaned := false
	for _, x := range sets {
		if x.ID == larkxID && x.Config != nil {
			if _, ok := x.Config["rule_reaction"]; ok {
				delete(x.Config, "rule_reaction")
				cleaned = true
			}
		}
		h.sets[x.ID] = x
	}
	if sp != nil && sp.kb != nil && !h.setsUnreadable {
		// The engine owns the switch, including changes made by older binaries.
		set, exists := h.sets[featureKB]
		enabled := sp.kb.currentSettings().Enabled
		if !exists || set.Enabled != enabled {
			set.ID, set.Enabled = featureKB, enabled
			h.sets[featureKB], cleaned = set, true
		}
	}
	if cleaned && h.store != nil && !h.setsUnreadable {
		h.saveSetsLocked()
	}
	h.refreshLarkPendingLocked()
	h.loadWechatAvatarLocked()
	h.mu.Unlock()

	if err := h.loadLarkBotViewsWithMode(strictDecode); err != nil {
		return err
	}
	if err := h.loadBotAgentsWithMode(strictDecode); err != nil {
		return err
	}
	if err := h.loadGitHubWebhookWithMode(strictDecode); err != nil {
		return err
	}
	return nil
}

func (h *extHost) stopRuns() []*extRun {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	// Keep tracking previously stopped runs whose goroutines have not exited yet
	// so a subsequent stopForSwap still drains them before closing the database.
	alive := h.stoppingRuns[:0]
	for _, r := range h.stoppingRuns {
		if r == nil || r.done == nil {
			continue
		}
		select {
		case <-r.done:
		default:
			alive = append(alive, r)
		}
	}
	newlyStopped := make([]*extRun, 0, len(h.runs))
	for _, r := range h.runs {
		newlyStopped = append(newlyStopped, r)
		alive = append(alive, r)
	}
	h.runs = map[string]*extRun{}
	h.stoppingRuns = alive
	all := append([]*extRun(nil), alive...)
	h.mu.Unlock()
	for _, r := range newlyStopped {
		r.stop(false)
	}
	return all
}

func (h *extHost) cancelDocDrafts() {
	if h == nil {
		return
	}
	h.docDraftMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(h.docDraftsByID))
	for _, d := range h.docDraftsByID {
		if d != nil && d.cancel != nil {
			cancels = append(cancels, d.cancel)
		}
	}
	h.docDraftsByID = nil
	h.docDraftsByKey = nil
	h.docDraftsByClientRef = nil
	h.canceledDocClientRefs = nil
	h.docDraftMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// stopForSwap stops extension runs, cancels action-echo timers without deleting
// persisted rows, cancels in-flight doc drafts, and drains the observed-recall
// writer before the old database is closed and replaced.
func (h *extHost) stopForSwap(ctx context.Context) {
	if h == nil {
		return
	}
	h.stopped.Store(true)
	runs := h.stopRuns()
	for _, r := range runs {
		r.waitDone(ctx)
	}
	h.stopActionEchoTimers()
	h.cancelDocDrafts()
	if h.store != nil {
		if err := h.store.closeRecallWriter(ctx); err != nil {
			log.Printf("ext: flush observed recalls before DB swap: %v", err)
		}
	}
	if h.smallModel != nil {
		h.smallModel.mu.Lock()
		for _, client := range h.smallModel.proxyClients {
			client.CloseIdleConnections()
		}
		h.smallModel.proxyClients = nil
		h.smallModel.mu.Unlock()
	}
}

// reloadFromDB stops all active extension runs and reloads extension settings
// and DB-derived state from a freshly loaded Super/SQLite instance.
func (h *extHost) reloadFromDB(sp *Super) {
	if h == nil || sp == nil {
		return
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), activeRuntimeStopWait)
	h.stopForSwap(stopCtx)
	cancel()

	nextStore := newExtStore(sp.db)
	nextStore.onPending = h.notifyPendingChanged

	h.mu.Lock()
	h.sp = sp
	h.store = nextStore
	h.inboxItems = nil
	h.inboxOutages = nil
	h.lastPendingSig.Store("")
	h.mu.Unlock()

	h.draftMu.Lock()
	h.drafts = map[string]*inboxDraft{}
	h.draftsRestored = false
	h.draftPrunedAt = time.Time{}
	h.draftMu.Unlock()

	h.inboxList.mu.Lock()
	h.inboxList.rev = 0
	h.inboxList.ext = ""
	h.inboxList.appearance = inboxListAppearance{}
	h.inboxList.projection = nil
	h.inboxList.status = inboxListStatus{}
	h.inboxList.body = nil
	h.inboxList.tag = ""
	h.inboxList.mu.Unlock()

	h.loadMarketInstalled()
	h.loadDBState(sp)
	if h.smallModel != nil {
		h.smallModel.reloadFromDB()
	}
	h.adoptFooterColor()
	h.recoverActionEchoHolds()
}

// Run starts the enabled extensions and keeps their housekeeping going.
func (h *extHost) Run(ctx context.Context) {
	h.resetUpdateJobs() // live jobs never survive a hub restart; the next sweep reconciles from installed packages
	h.tellInterruptedOwnerCalls()
	h.mu.Lock()
	h.ctx = ctx
	for id, set := range h.sets {
		if set.Enabled && h.cat[id] != nil {
			h.startLocked(h.cat[id], set)
		}
	}
	h.mu.Unlock()
	go h.watchInboxChannels(ctx)
	go h.watchExtensionAlerts(ctx)
	go h.runAutoUpdates(ctx)
	h.refreshLocal(ctx)
	t := time.NewTicker(extLocalEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			h.stopActionEchoTimers()
			return
		case <-t.C:
			h.housekeep()
			h.refreshLocal(ctx)
		}
	}
}

func (h *extHost) saveSetsLocked() {
	if h.setsUnreadable {
		log.Printf("ext: refusing to overwrite unreadable kv \"ext_settings\"")
		return
	}
	b, err := json.Marshal(h.settingsListLocked())
	if err != nil {
		log.Printf("ext: encode settings: %v", err)
		return
	}
	h.store.setKV("ext_settings", string(b))
}

func (h *extHost) settingsListLocked() []ExtSetting {
	list := make([]ExtSetting, 0, len(h.sets))
	for _, x := range h.sets {
		list = append(list, x)
	}
	return list
}

func (h *extHost) setting(id string) ExtSetting {
	h.mu.Lock()
	x, routerDefault := h.settingLocked(id), h.routerDefaultLocked(id)
	h.mu.Unlock()
	if routerDefault {
		x.Machine = h.sp.routerOn()
	}
	return x
}

// settingWithSuperLocked resolves an extension's setting when the caller
// already holds h.sp.mu, avoiding a re-entrant lock via h.sp.routerOn().
func (h *extHost) settingWithSuperLocked(id string) ExtSetting {
	h.mu.Lock()
	x, routerDefault := h.settingLocked(id), h.routerDefaultLocked(id)
	h.mu.Unlock()
	if routerDefault {
		x.Machine = h.sp.routerOnLocked()
	}
	return x
}

// convMachineWithSuperLocked resolves an extension's dispatch machine when the
// caller already holds h.sp.mu.
func (h *extHost) convMachineWithSuperLocked(ext string) string {
	return h.settingWithSuperLocked(ext).Machine
}

// knownExtIDs returns every catalog or configured extension ID.
func (h *extHost) knownExtIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	seen := make(map[string]struct{}, len(h.cat)+len(h.sets))
	for id := range h.cat {
		seen[id] = struct{}{}
	}
	for id := range h.sets {
		seen[id] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (h *extHost) settingLocked(id string) ExtSetting {
	if x, ok := h.sets[id]; ok {
		if m := h.cat[id]; m != nil && m.has(capInboxItems) {
			return h.pinLocked(x)
		}
		return x
	}
	x := ExtSetting{ID: id}
	if m := h.cat[id]; m != nil {
		if m.Defaults.Enabled && m.Runtime.Feature != "" {
			x.Enabled = true
		}
	}
	return h.pinLocked(x)
}

func (h *extHost) routerDefaultLocked(id string) bool {
	_, saved := h.sets[id]
	m := h.cat[id]
	return !saved && id != larkBotID && m != nil && !m.Local && m.Defaults.Machine == machineRouter
}

// pinLocked: a local extension runs where it was found.
func (h *extHost) pinLocked(x ExtSetting) ExtSetting {
	if m := h.cat[x.ID]; m != nil {
		if m.has(capInboxItems) {
			x.Machine, x.Chosen = "", true
		} else if m.Local {
			x.Machine, x.Chosen = m.LocalOn, true
		}
	}
	return x
}

// configure turns an extension on or off, moves it, or changes its config.
// Changes to program settings restart it.
func (h *extHost) configure(id string, change func(*ExtSetting)) (ExtSetting, error) {
	return h.configureWithRestart(id, false, change)
}

func (h *extHost) configureWithRestart(id string, restart bool, change func(*ExtSetting)) (ExtSetting, error) {
	return h.configureWithOptions(id, restart, false, nil, change)
}

// configureForUpgrade swaps only the program manifest. Settings, secrets and
// binding generations belong to the user session, not to the code version.
func (h *extHost) configureForUpgrade(id string, m *ExtManifest) (ExtSetting, error) {
	return h.configureWithOptions(id, true, true, m, func(*ExtSetting) {})
}

func (h *extHost) configureWithOptions(id string, restart, upgrade bool, newManifest *ExtManifest, change func(*ExtSetting)) (ExtSetting, error) {
	h.cfgMu.Lock()
	defer h.cfgMu.Unlock()
	footerColor := h.footerColor()
	h.mu.Lock()
	beforeManifest := h.cat[id]
	m := beforeManifest
	before, routerDefault := h.settingLocked(id), h.routerDefaultLocked(id)
	if routerDefault {
		h.mu.Unlock()
		before.Machine = h.sp.routerOn()
		h.mu.Lock()
	}
	x := before
	if newManifest != nil {
		m = newManifest
		h.cat[id] = m
		x, routerDefault = h.settingLocked(id), h.routerDefaultLocked(id)
		if routerDefault {
			h.mu.Unlock()
			x.Machine = h.sp.routerOn()
			h.mu.Lock()
		}
	}
	if m == nil {
		h.mu.Unlock()
		return ExtSetting{}, fmt.Errorf("no extension %q", id)
	}
	restoreManifest := func() {
		if newManifest != nil {
			h.cat[id] = beforeManifest
		}
	}
	change(&x)
	x = h.pinLocked(x)
	if upgrade {
		x.Machine, x.Chosen = before.Machine, before.Chosen
	}
	if x.Enabled && !before.Enabled && m.Defaults.Machine == machineAsk && !x.Chosen {
		restoreManifest()
		h.mu.Unlock()
		return before, fmt.Errorf("先选它运行在哪台电脑：它只能在一台电脑上运行")
	}
	if before.Enabled && !x.Enabled && m.hasManagedWebhook() {
		h.deactivateGitHubWebhookLocked(before, h.runs[id])
	}
	if !before.Enabled && x.Enabled && m.hasManagedWebhook() && h.githubWebhook.Revoked {
		state := h.githubWebhook
		state.Revoked = false
		if err := h.saveGitHubWebhookLocked(state); err != nil {
			h.githubWebhook.Revoked = true
			restoreManifest()
			h.mu.Unlock()
			return before, fmt.Errorf("启用 GitHub Webhook：%w", err)
		}
	}
	if !upgrade {
		x.Config = m.configWithDefaults(x.Config)
	}
	x.Config = m.withFooterColor(x.Config, footerColor)
	if m.Runtime.Builtin == "wechat" {
		x.Config[wechatConversationNameKey] = m.wechatConversationName(x.Config)
	}
	if m.ID == larkxID {
		x.Config[larkPersonalToneKey] = normalizeLarkText(x.Config[larkPersonalToneKey])
		x.Config[larkInstructionsKey] = normalizeLarkText(x.Config[larkInstructionsKey])
	}
	if id == larkBotID && !upgrade && (x.Enabled != before.Enabled || x.Machine != before.Machine || restart ||
		!sameJSON(m.programConfig(x.Config), m.programConfig(before.Config))) {
		x.BindingEpoch++
		if x.Enabled || before.Enabled {
			x.EnabledAt = time.Now()
		}
	}
	dropPendingRead := !m.readBack(x.Config) || !x.Enabled
	h.sets[id] = x
	h.wakeExtensionAlerts()
	h.saveSetsLocked()
	pendingSwitched := id == larkxID && h.refreshLarkPendingLocked()
	old := h.runs[id]
	if old != nil && (!x.Enabled || x.Machine != before.Machine || x.Proxy != before.Proxy || x.MemoryLimitMB != before.MemoryLimitMB || restart || !sameJSON(m.programConfig(x.Config), m.programConfig(before.Config))) {
		delete(h.runs, id)
	} else {
		old = nil
	}
	h.mu.Unlock()
	if dropPendingRead && h.store != nil {
		h.store.clearPendingReadThroughExt(id)
	}
	// The old program stops before a new one starts: two at once would
	// steal each other's messages.
	if old != nil {
		old.stop(x.Machine != before.Machine || !x.Enabled)
	}
	if pendingSwitched {
		h.notifyPending(true)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if x.Enabled && h.runs[id] == nil && h.ctx != nil {
		h.startLocked(m, x)
	}
	if id == larkBotID && x.Enabled != before.Enabled && h.runs[larkxID] != nil {
		h.runs[larkxID].triggerSettingsPush()
	}
	if id == featureUsage && h.s != nil && !sameJSON(x.Config, before.Config) {
		h.s.usageHub().resetCache()
	}
	return x, nil
}

func sameJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func (h *extHost) startLocked(m *ExtManifest, set ExtSetting) {
	if m.declarative() {
		return // nothing to run: on is all it takes
	}
	ctx, cancel := context.WithCancel(h.ctx)
	r := &extRun{h: h, man: m, set: set, cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1), pull: make(chan struct{}, 1)}
	r.proc = extProcState{State: extStarting}
	h.runs[m.ID] = r
	go func() {
		defer close(r.done)
		r.loop(ctx)
	}()
}

// wakeMachine cuts extRedialWait short when a node connects to the hub.
func (h *extHost) wakeMachine(machine string) {
	if h == nil || machine == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.runs {
		if r.set.Machine == machine {
			select {
			case r.wake <- struct{}{}:
			default:
			}
		}
	}
	// A node that reconnects during an update also reconciles deferred work
	// against the manifest committed (or rolled back) by the hub.
	if h.hasDeferredUpdates() {
		select {
		case h.autoWake <- struct{}{}:
		default:
		}
	}
}

// featureOn: that part of Duomu is enabled (by default or turned on in 接入).
func (h *extHost) featureOn(name string) bool {
	return h != nil && h.setting(name).Enabled
}

func (h *extHost) run(id string) *extRun {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.runs[id]
}

func (h *extHost) manifest(id string) *ExtManifest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cat[id]
}

// dial reaches the process side on the extension's computer.
func (h *extHost) dial(ctx context.Context, machine string) (net.Conn, error) {
	if machine == "" {
		return localExtConn(h.home), nil
	}
	m, err := h.s.herdr.machine(machine)
	if err != nil {
		return nil, err
	}
	if m.ext == nil {
		return nil, errors.New("that computer is the hub's own")
	}
	return m.ext(ctx)
}

// stop ends the connection; with halt the program stops too (off, or moved).
func (r *extRun) stop(halt bool) {
	r.mu.Lock()
	peer := r.peer
	r.mu.Unlock()
	if halt && peer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		if err := peer.Call(ctx, "$proc.stop", nil, nil); err != nil {
			log.Printf("ext %s: stop: %v", r.man.ID, err)
		}
		cancel()
	}
	if r.cancel != nil {
		r.cancel()
	}
}

func (r *extRun) waitDone(ctx context.Context) {
	if r == nil || r.done == nil {
		return
	}
	select {
	case <-r.done:
	case <-ctx.Done():
	}
}

func (r *extRun) loop(ctx context.Context) {
	for ctx.Err() == nil {
		err := r.session(ctx)
		r.mu.Lock()
		r.peer = nil
		if err != nil && ctx.Err() == nil {
			r.dialErr = err.Error()
		}
		r.mu.Unlock()
		r.h.wakeExtensionAlerts()
		r.clearUsageProvider()
		t := time.NewTimer(extRedialWait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-r.wake:
			t.Stop()
		case <-t.C:
		}
	}
}

// session is one connection to the process side, until it drops.
func (r *extRun) session(ctx context.Context) error {
	conn, err := r.h.dial(ctx, r.set.Machine)
	if err != nil {
		return err
	}
	defer conn.Close()
	var cfg map[string]any
	if r.man.Configuration != nil {
		// Upgrades preserve saved settings. Apply the current defaults just as programConfig does.
		cfg = r.man.configWithDefaults(r.set.Config)
	} else {
		cfg = map[string]any{}
		maps.Copy(cfg, r.set.Config)
	}
	maps.DeleteFunc(cfg, func(k string, _ any) bool { // the hub's own, never sent
		p, _ := r.man.Configuration.propertyOK(k)
		return p.CollieOnly
	})
	if r.man.ID == larkxID {
		delete(cfg, larkPersonalToneKey)
		delete(cfg, larkInstructionsKey)
	}
	secrets := r.h.configSecrets(r.man.ID)
	if r.man.hasManagedWebhook() {
		r.h.removeLegacyGitHubWebhook(secrets)
	}
	for k, v := range secrets {
		if p, ok := r.man.Configuration.propertyOK(k); ok && p.Secret {
			cfg[k] = v // to the program, never into the hub's database
		}
	}
	var bundledHash string
	if bundled, berr := bundledFiles(r.man); berr == nil && len(bundled) > 0 {
		bundledHash = sourceKey(r.man, bundled)
	}
	hdr, _ := json.Marshal(extStartHeader{ID: r.man.ID, Manifest: r.man, Config: cfg, HostVersion: version, BundledHash: bundledHash, HostCapabilities: r.man.hostCapabilities(), Proxy: r.set.Proxy, MemoryLimitMB: r.set.MemoryLimitMB, Gzip: isYamuxConn(conn)})
	if _, err := conn.Write(append(hdr, '\n')); err != nil {
		return err
	}
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	peer := extproto.NewPeer(bufio.NewReaderSize(conn, 64<<10), conn, "h", r.handle, r.event)
	peer.SetWriteAbort(func() { abortStreamWrite(conn) })
	r.mu.Lock()
	r.peer, r.dialErr = peer, ""
	r.proc = extProcState{State: extStarting}
	r.channelAttachedAt = time.Now()
	r.mu.Unlock()
	go func() { <-sctx.Done(); conn.Close() }()
	hkDone := make(chan struct{})
	go func() {
		defer close(hkDone)
		r.housekeep(sctx, peer)
	}()
	err = peer.Serve(sctx)
	cancel()
	<-hkDone
	return err
}

// housekeep: status now and then, the archive when told and as a fallback,
// interest and read state for extensions that want them, and sends still pending.
// Read-state syncing runs on its own goroutine so slow remote chat batches never
// stall status refreshes, pending retries, or archive pulls.
func (r *extRun) housekeep(ctx context.Context, peer *extproto.Peer) {
	status := time.NewTicker(extStatusEvery)
	archive := time.NewTicker(extArchiveEvery)
	interest := time.NewTicker(extInterestEvery)
	defer status.Stop()
	defer archive.Stop()
	defer interest.Stop()

	var readWG sync.WaitGroup
	readWG.Add(1)
	go func() {
		defer readWG.Done()
		read := time.NewTicker(extReadEvery)
		defer read.Stop()
		firstRead := time.After(extReadFirst)
		for {
			select {
			case <-ctx.Done():
				return
			case <-firstRead:
				firstRead = nil
				r.syncRead(ctx)
			case <-read.C:
				r.syncRead(ctx)
			}
		}
	}()
	defer readWG.Wait()

	var retryArchive <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-status.C:
			r.refreshStatus(ctx)
			r.h.retrySends(r)
		case <-archive.C:
			r.signalPull()
		case <-retryArchive:
			retryArchive = nil
			r.signalPull()
		case <-interest.C:
			r.sendInterest(ctx)
		case <-r.pull:
			if r.man.has(capArchive) && r.running() {
				if r.pullArchive(ctx) {
					retryArchive = time.After(extArchiveRetry)
				} else {
					retryArchive = nil
				}
			}
		}
	}
}

func (r *extRun) running() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.proc.State == extRunning
}

// messageReadPeer snapshots the connection and subprocess state together.
func (r *extRun) messageReadPeer() (*extproto.Peer, extProcState) {
	if r == nil || r.man == nil || !r.man.has(capLarkInbox) {
		return nil, extProcState{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proc.State != extRunning {
		return nil, extProcState{}
	}
	return r.peer, r.proc
}

func (r *extRun) signalPull() {
	select {
	case r.pull <- struct{}{}:
	default:
	}
}

func (r *extRun) call(ctx context.Context, method string, params, out any) error {
	return r.callWithStart(ctx, method, params, out, nil)
}

func (r *extRun) callWithStart(ctx context.Context, method string, params, out any, start func()) error {
	r.mu.Lock()
	peer := r.peer
	r.mu.Unlock()
	if peer == nil {
		return extproto.Errorf(extproto.ErrHubUnavailable, "not connected to %s", r.man.ID)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, extCallWait)
		defer cancel()
	}
	if start != nil {
		start()
	}
	return peer.Call(ctx, method, params, out)
}

func (r *extRun) contribution() extproto.Contribution {
	return extproto.Contribution{Contribution: r.man.Contributes.Connector.ID}
}

func (r *extRun) refreshStatus(ctx context.Context) {
	if !r.running() {
		return
	}
	now := time.Now()
	var st extproto.Status
	if err := r.call(ctx, extproto.MStatus, r.contribution(), &st); err != nil {
		st = extproto.Status{State: extproto.StateError, Error: err.Error()}
	}
	r.rememberStatus(st, now)
	if r.man.ID == larkxID && st.State == extproto.StateOK {
		r.h.resumeOwnerConfirms()
	}
}

func (r *extRun) rememberStatus(st extproto.Status, at time.Time) extproto.Status {
	r.mu.Lock()
	if at.Before(r.statusAt) || at.Before(r.channelAttachedAt) {
		st := r.status
		r.mu.Unlock()
		return st
	}
	previousAccount := r.status.AccountID
	if r.man.ID == larkxID {
		switch {
		case st.AccountID != "" && st.AccountID != previousAccount:
			r.h.store.purgeLarkDocSearch(st.AccountID, true)
		case st.State == extproto.StateNotSignedIn && r.status.State != extproto.StateNotSignedIn:
			r.h.store.purgeLarkDocSearch("", true)
		}
	}
	r.status, r.statusAt = st, at
	if inboxStatusChannel(r.man.ID) && channelHealth(true, &r.proc, &st, r.dialErr, at) == channelHealthy {
		r.channelHealthyAt = at
	}
	r.mu.Unlock()
	r.h.wakeExtensionAlerts()
	if r.man.ID == larkBotID && st.Bots != nil && st.State != extproto.ErrNotReady {
		r.cacheLarkBotViews(st.Bots, at)
	}
	return st
}

// sendSettings: the trigger word, to an extension that marks requests.
// Serialized per extension so concurrent updates never land out of order.
func (r *extRun) sendSettings(ctx context.Context) {
	r.settingsSendMu.Lock()
	defer r.settingsSendMu.Unlock()
	if !r.man.has(capWorking) || !r.running() {
		return
	}
	set := r.h.triggerSettings()
	mainWord, otherWord := set.triggerWords()
	args := extproto.ChannelSettings{Contribution: r.man.Contributes.Connector.ID, Trigger: mainWord, Ignored: r.h.requestsIgnored(r.man.ID),
		DeferGroup: r.man.ID == larkxID && r.h.setting(larkBotID).Enabled}
	if r.man.ID == larkxID {
		args.OtherTriggerEnabled = set.ExtOtherTriggerEnabled
		args.WorkingReaction = set.workingReaction()
		if args.OtherTriggerEnabled {
			args.OtherTrigger = otherWord
		}
		if r.h.sp != nil {
			args.WatchReactions, args.WatchReactionScope = r.h.sp.watchReactionSettings(r.man.ID)
		}
	}
	if err := r.call(ctx, extproto.MChannelSettings, args, nil); err != nil {
		log.Printf("ext %s: settings: %v", r.man.ID, err)
	}
}

func (r *extRun) triggerSettingsPush() {
	r.settingsMu.Lock()
	if r.settingsBusy {
		r.settingsPending = true
		r.settingsMu.Unlock()
		return
	}
	r.settingsBusy = true
	r.settingsMu.Unlock()
	go func() {
		for {
			r.sendSettings(context.Background())
			r.settingsMu.Lock()
			if !r.settingsPending {
				r.settingsBusy = false
				r.settingsMu.Unlock()
				return
			}
			r.settingsPending = false
			r.settingsMu.Unlock()
		}
	}()
}

// pushSettings sends every running extension the settings it follows.
func (h *extHost) pushSettings() {
	h.mu.Lock()
	runs := make([]*extRun, 0, len(h.runs))
	for _, r := range h.runs {
		runs = append(runs, r)
	}
	h.mu.Unlock()
	for _, r := range runs {
		r.triggerSettingsPush()
	}
}

func (r *extRun) sendInterest(ctx context.Context) {
	if !r.man.has(capInterest) || !r.running() {
		return
	}
	chats := r.h.interestChats(r.man.ID)
	if err := r.call(ctx, extproto.MChannelInterest, extproto.Interest{Contribution: r.man.Contributes.Connector.ID, Chats: chats}, nil); err != nil {
		log.Printf("ext %s: interest: %v", r.man.ID, err)
	}
}

// event: the process side's state, and the extension's own events.
func (r *extRun) event(name string, params json.RawMessage) {
	switch name {
	case "$proc.state":
		var st extProcState
		if json.Unmarshal(params, &st) != nil {
			return
		}
		r.mu.Lock()
		was := r.proc.State
		reattached := r.statusAt.Before(r.channelAttachedAt)
		r.proc = st
		r.mu.Unlock()
		if was != st.State || st.Paused {
			r.h.wakeExtensionAlerts()
		}
		if st.State != extRunning {
			r.clearUsageProvider()
		}
		if st.State == extRunning && was != extRunning {
			go func() {
				r.refreshStatus(context.Background())
				r.signalPull()
				r.h.retrySends(r)
				r.sendInterest(context.Background())
				r.sendSettings(context.Background())
				// Deliver "working" hints deferred while the connector was down,
				// including held wakes recovered during hub startup.
				r.h.flushPendingWorking()
			}()
		} else if st.State == extRunning && reattached {
			go r.refreshStatus(context.Background())
		}
	case extproto.EChanged:
		var c extproto.Changed
		json.Unmarshal(params, &c)
		if c.Scope == "status" || c.Scope == "" {
			go r.refreshStatus(context.Background())
		}
		if c.Scope == "outbox" {
			go r.h.retrySends(r)
		}
		if c.Scope != "status" && c.Scope != "header_status" && c.Scope != "outbox" {
			r.signalPull()
		}
	case extproto.EDelivery:
		var d extproto.Delivery
		if json.Unmarshal(params, &d) == nil {
			if err := r.h.delivered(r, d); err != nil {
				log.Printf("ext %s: delivery %s: %v", r.man.ID, d.Ref, err)
			}
		}
	}
}

// handle answers the extension's requests (secrets never get here: the
// process side keeps them on its computer).
func (r *extRun) handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if r == nil || r.h.isStopped() {
		return nil, extproto.Errorf(extproto.ErrHubUnavailable, "extension host stopped; retry later")
	}
	switch method {
	case extproto.MUsageProviderPublish:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return r.publishUsage(params, time.Now())
	case extproto.MUsageProviderList:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return r.listUsageProviders(params, time.Now())
	case extproto.MChannelDelivery:
		var d extproto.Delivery
		if err := json.Unmarshal(params, &d); err != nil {
			return nil, extproto.Errorf(extproto.ErrInvalidParams, "bad delivery")
		}
		return struct{}{}, r.h.delivered(r, d)
	case extproto.MDecisionRespond:
		r.h.rememberActivity(r.man.ID)
		return r.respondDecision(ctx, params)
	case extproto.MWebhookEndpoint:
		return r.webhookEndpoint(params)
	case extproto.MChannelSending:
		var in extproto.ChannelSending
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, extproto.Errorf(extproto.ErrInvalidParams, "bad sending notice")
		}
		r.h.recordActionSendingRendered(r.man.ID, in.Ref, in.ChatID, in.Text)
		return struct{}{}, nil
	case extproto.MChannelReceive:
		r.h.rememberActivity(r.man.ID)
		if !r.man.has(capReceive) {
			return struct{}{}, nil // it said it doesn't: Duomu reads its archive instead
		}
		var in extproto.Receive
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, extproto.Errorf(extproto.ErrInvalidParams, "bad message")
		}
		if err := r.h.received(ctx, r, in.Message); err != nil {
			return nil, err
		}
		return struct{}{}, nil
	case extproto.MChannelReaction:
		r.h.rememberActivity(r.man.ID)
		if !r.man.has(capReceive) {
			return struct{}{}, nil
		}
		var in extproto.ChannelReaction
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, extproto.Errorf(extproto.ErrInvalidParams, "bad reaction event")
		}
		if err := r.h.receivedReaction(ctx, r, in.Event); err != nil {
			return nil, err
		}
		return struct{}{}, nil
	}
	return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
}

// pullArchive reads every new message since the cursor. The first time
// (no cursor yet) it only moves the cursor to now: history isn't new.
// A storage failure asks housekeeping to retry before messages go stale.
func (r *extRun) pullArchive(ctx context.Context) bool {
	r.pulling.Lock()
	defer r.pulling.Unlock()
	key := "ext_cursor:" + r.man.ID
	cursor, err := r.h.store.readKV(key)
	if err != nil {
		log.Printf("ext %s: read archive cursor: %v", r.man.ID, err)
		return true
	}
	baseline := cursor == ""
	for i := 0; i < 50 && ctx.Err() == nil; i++ {
		var out extproto.ArchiveChanges
		args := map[string]any{"contribution": r.man.Contributes.Connector.ID, "cursor": cursor, "limit": 50}
		if err := r.call(ctx, extproto.MArchiveChanges, args, &out); err != nil {
			log.Printf("ext %s: archive: %v", r.man.ID, err)
			return false
		}
		for _, b := range out.Batches {
			if err := r.h.archived(r, b, baseline); err != nil {
				log.Printf("ext %s: store archive page: %v", r.man.ID, err)
				return true
			}
		}
		if out.Next != "" {
			if err := r.h.store.writeKV(key, out.Next); err != nil {
				log.Printf("ext %s: save archive cursor: %v", r.man.ID, err)
				return true
			}
			cursor = out.Next
		}
		if !out.More {
			break
		}
	}
	if baseline && cursor == "" {
		if err := r.h.store.writeKV(key, "0"); err != nil { // nothing yet: later messages are all new
			log.Printf("ext %s: save initial archive cursor: %v", r.man.ID, err)
			return true
		}
	}
	return false
}

// view is what the 接入 page shows of an extension.
type extView struct {
	Manifest *ExtManifest  `json:"manifest"`
	Setting  ExtSetting    `json:"setting"`
	Proc     *extProcState `json:"proc,omitempty"`
	// Secrets: which x-secret fields of its config are set (never their values).
	Secrets   []string         `json:"secrets,omitempty"`
	Status    *extproto.Status `json:"status,omitempty"`
	Problem   string           `json:"problem,omitempty"`
	AvatarURL string           `json:"avatar_url,omitempty"`
}

func extSortRank(m *ExtManifest) int {
	switch {
	case m == nil:
		return 3
	case m.ID == featureUsage:
		return -1
	case m.Market != nil:
		return 1
	case m.Local:
		return 2
	default:
		return 0
	}
}

func (h *extHost) views() []extView {
	h.mu.Lock()
	ids := make([]string, 0, len(h.cat))
	for id := range h.cat {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		ri, rj := extSortRank(h.cat[ids[i]]), extSortRank(h.cat[ids[j]])
		if ri != rj {
			return ri < rj
		}
		return ids[i] < ids[j]
	})
	h.mu.Unlock()
	out := []extView{}
	for _, id := range ids {
		out = append(out, h.view(id))
	}
	return out
}

func (h *extHost) view(id string) extView {
	h.mu.Lock()
	setting, routerDefault := h.settingLocked(id), h.routerDefaultLocked(id)
	v := extView{Manifest: h.cat[id], Setting: setting}
	if v.Manifest != nil && v.Manifest.Runtime.Builtin == wechatBuiltin {
		v.AvatarURL = h.avatarURL
	}
	r := h.runs[id]
	h.mu.Unlock()
	if routerDefault {
		v.Setting.Machine = h.sp.routerOn()
	}
	if v.Manifest != nil {
		for k := range h.configSecrets(id) {
			if p, ok := v.Manifest.Configuration.propertyOK(k); ok && p.Secret {
				v.Secrets = append(v.Secrets, k)
			}
		}
	}
	sort.Strings(v.Secrets)
	if id == featureUsage && v.Setting.Enabled && h.s != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		v.Status = h.usageStatus(ctx)
		cancel()
	}
	if id == featureKB {
		h.projectKBView(&v)
	}
	if id == featureSmallModel && v.Setting.Enabled && h.smallModel != nil {
		provs := h.smallModel.listProviders()
		models := 0
		for _, p := range provs {
			models += len(p.Models)
		}
		v.Status = &extproto.Status{
			State:   "ok",
			Account: fmt.Sprintf("%d 个提供方 · %d 个模型", len(provs), models),
		}
	}
	if r != nil {
		r.mu.Lock()
		p, st := r.proc, r.status
		if n := len(p.Logs); n > extViewLogs {
			p.Logs = p.Logs[n-extViewLogs:]
		}
		v.Proc = &p
		if !r.statusAt.IsZero() {
			v.Status = &st
		}
		v.Problem = r.dialErr
		r.mu.Unlock()
	}
	if id == larkBotID && v.Manifest != nil && v.Manifest.has(capMultiBot) {
		h.projectLarkBotViews(&v)
	}
	return v
}

// Call makes any call on a running extension, for features built on it.
func (h *extHost) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	r := h.run(id)
	if r == nil {
		return nil, extproto.Errorf(extproto.ErrNotRunning, "extension %s is off", id)
	}
	var out json.RawMessage
	if err := r.call(ctx, method, params, &out); err != nil {
		return nil, err
	}
	return out, nil
}

const extHeaderStatusWait = 30 * time.Second

// headerStatusSlot is one enabled header_status extension's current reading
// for the session header bar.
type headerStatusSlot struct {
	ID       string                 `json:"id"`
	Name     string                 `json:"name"`
	Label    string                 `json:"label,omitempty"`
	IconURL  string                 `json:"icon_url,omitempty"`
	State    string                 `json:"state"` // ok | starting | error
	Error    string                 `json:"error,omitempty"`
	Status   *extproto.HeaderStatus `json:"status,omitempty"`
	LiveOnly bool                   `json:"live_only,omitempty"`
}

func (h *extHost) headerStatuses(ctx context.Context, model string, fresh bool) []headerStatusSlot {
	type target struct {
		man *ExtManifest
		run *extRun
	}
	h.mu.Lock()
	var ids []string
	for id, m := range h.cat {
		if m.has(capHeaderStatus) && h.settingLocked(id).Enabled {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	targets := make([]target, 0, len(ids))
	for _, id := range ids {
		targets = append(targets, target{man: h.cat[id], run: h.runs[id]})
	}
	h.mu.Unlock()

	slots := make([]headerStatusSlot, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		if t.man.Runtime.Feature == featureUsage {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				// usageHub.collect applies an independent per-round timeout so a
				// queued fresh=true refresh is not starved by an in-flight poll.
				slots[idx] = h.usageHeaderStatus(ctx, model, fresh)
			}(i)
			continue
		}
		slot := headerStatusSlot{
			ID:      t.man.ID,
			Name:    t.man.Name,
			Label:   extLabel(t.man),
			IconURL: t.man.IconURL,
			State:   "starting",
		}
		if t.run == nil {
			slots[i] = slot
			continue
		}
		t.run.mu.Lock()
		proc, dialErr := t.run.proc, t.run.dialErr
		t.run.mu.Unlock()
		if proc.State != extRunning {
			if dialErr != "" {
				slot.State, slot.Error = "error", dialErr
			} else if proc.State == extFailed {
				slot.State, slot.Error = "error", proc.Error
			}
			slots[i] = slot
			continue
		}
		wg.Add(1)
		go func(idx int, tgt target, base headerStatusSlot) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, extHeaderStatusWait)
			defer cancel()
			var hs extproto.HeaderStatus
			err := tgt.run.call(cctx, extproto.MHeaderStatus, extproto.HeaderStatusParams{
				Contribution: tgt.man.Contributes.Connector.ID,
				Model:        model,
				Fresh:        fresh,
			}, &hs)
			if err != nil {
				base.State = "error"
				base.Error = err.Error()
			} else {
				base.State = "ok"
				base.Status = &hs
			}
			slots[idx] = base
		}(i, t, slot)
	}
	wg.Wait()
	return slots
}
