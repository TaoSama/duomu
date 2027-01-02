package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Server struct {
	seen            seenPanes // panes you have opened here since they finished
	herdr           *Herdr
	token           string
	home            string
	dataDir         string // node only: Duomu data directory (~/.duomu) for extension media-cache validation
	web             fs.FS
	webBuildCache   webBuildCache
	sup             *Super
	ha              *haManager // hub only: warm/cold HA failover & latency aggregation
	haReexec        func(reason string) // hub only: in-place exec after HA DB swap (set in serve(); nil in legacy unit tests)
	kbOwnerEngine   *kbEngine
	kbSourceHost    *Server
	kbRemoteSources *kbRemoteSources
	kbRuntimeNode   *kbOwnerRuntime
	kbPlacement     *kbPlacement
	kbResourceHop   func(http.ResponseWriter, *http.Request, http.HandlerFunc, bool)
	ext             *extHost   // hub only: extensions and their conversations
	auths           *Auth      // hub only: paired devices and computers
	node            bool       // serving the node API inside a tunnel (no auth, no super)
	xferUploads     xferUploadManager
	xferHashes      xferFileHashCache
	dlTickets       downloadTicketStore
	routerFilesMu   sync.Mutex // node only: serializes /api/router/files snapshots and updates

	port       int      // hub only: listening port, for addresses
	publicURLs []string // hub only: addresses given with -url, shown first

	agy             agyBindings // Antigravity transcripts inferred for the local panes
	dialogs         dialogSubmissions
	delegated       delegatedCache
	headless        headlessManager // exited CLI sessions running a native headless turn
	sessionLaunches sessionLaunchLocks
	restart            serverRestartSignal
	connExpiry         connExpiryManager
	upgrade            upgradeTracker
	upgradeRun         upgradeRunLock
	bootAt             time.Time
	copyingForSwitch   atomic.Bool
	bootGraceScheduled atomic.Bool

	nodeRestartTargetMu sync.RWMutex
	nodeRestartHubURL   string
	nodeRestartToken    string

	localUIResetMu sync.RWMutex
	localUIReset   func()

	leaderObservers leaderNodeProgress
	contextLaunches sync.Map // local pane id → cached contextLaunch
	effortSwitches  sync.Map // pane ids with a Claude effort switch in progress
	pendingSwitches pendingSwitchStore
	diagnosticRuns  sync.Map // machine ID → active self-check

	diskScanRuns    sync.Map    // machine ID → active hub request
	diskScanRunning atomic.Bool // this machine's filesystem walker

	deliveryGitHubCache deliveryGitHubCache
	larkArtifactRun     larkCommandRunner
	codeReadRun         larkCommandRunner // stands in for the local code reader in tests
	larkWhoamiRun       larkCommandRunner
	larkMedia           larkMediaGrants
	inboxMediaPrune     inboxMediaPruner
	larkLookups         larkLookupCache
	larkPerm            larkPermState
	taskProjectScan     sync.Mutex
	taskProjectCache    taskProjectLookupCache
	worktreeMu          sync.Mutex

	models              modelCache
	aliases             aliasBook   // hub only: launcher aliases each computer has
	sysmon              *sysMonitor // this computer's load and tokens; nil in tests
	metrics             *metricsHub // hub only: persisted metrics.db collector; nil in tests
	usage               *usageHub   // hub only: persisted token usage collector in metrics.db; nil in tests
	wakes               paneWake    // streams to nudge when input reaches a pane
	screens             screenMetaCache
	paneHistories       paneHistoryCache
	resizer             paneResizer  // temporary PTY resizes for narrow screen-mode viewers
	direct              directTokens // node only: tokens for a browser on this computer
	previews            previewStore
	readerFiles         readerCache
	directories         directoryStore
	projectPaths        projectPathCache
	sessionGit          sessionGitCache
	sessionWorkDirs     sessionWorkDirCache
	marks               sessionMarks
	lifecycleVersion    atomic.Uint64
	activityLogsVersion atomic.Uint64
	bookmarksVersion    atomic.Uint64
	tasksVersion        atomic.Uint64
	tasksDigestMu       sync.Mutex
	tasksDigestVer      uint64
	tasksDigestAt       time.Time
	tasksDigestVal      string
	timersDigestMu      sync.Mutex
	timersDigestSeq     uint64
	timersDigestAt      time.Time
	timersDigestVal     string
	inboxVersionMu       sync.Mutex
	inboxVersionAt       time.Time
	inboxVersionVal      string
	superFrameMu        sync.Mutex
	superFrames         map[superFrameKey]*superFrameEntry
	superFrameBuilt     atomic.Int64
	nativeInventory     nativeArchiveInventory
	nativeIndex         nativeArchiveIndex
	archiveChangeMu     sync.Mutex // hub archive changes during deletion
	archiveNodeMu       sync.Mutex // on-disk archive changes on this computer
	archivePlans        archivePlanStore
	archiveEndingsMu    sync.Mutex
	archiveEndings      map[string]time.Time

	signupAvatars signupAvatarStore

	wbDomain string  // hub only: modules kept by the hub open at <proxy host>.<wbDomain> (-wb-domain)
	wbGate   *wbGate // hub only: the way into those modules

	subUsageMu  sync.Mutex
	subUsage    *subUsageCollector // per-machine local subscription usage collector
	subUsageAgg *subUsageHub       // hub only: multi-machine subscription usage aggregator

	transcriptSearchOnce  sync.Once
	transcriptSearchSlots chan struct{}
	fileDiffOnce          sync.Once
	fileDiffSlots         chan struct{}
	fileDiffIOSlots       chan struct{}
	sessionIndexer        *sessionSearchIndexer
	sessionSearchDB       *sql.DB // node only (or tests): dedicated local FTS5 session search DB
	sessionSearchInitErr  string  // node only: non-empty when local session_search.db failed to initialize

	promptButtonsMu    sync.Mutex
	promptButtonsCache *promptButtonsState

	haAttachMu       sync.Mutex
	haWriteMu        sync.RWMutex
	haRuntimeMu      sync.Mutex
	haRuntimeCancel  context.CancelFunc
	haRuntimeDone    <-chan struct{}
	haRuntimeFactory func() (context.CancelFunc, <-chan struct{})
	coldCommitMu     sync.Mutex
	nodeHubsMu       sync.RWMutex
	nodeHubs         []string
	nodeConfigDir    string
	haVoter          *haVoter // on a node
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /", s.static())
	s.publicPageRoutes(mux)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)

	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.auth(h)) }
	api("GET /api/session", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if c, _, ok := requestTokenCookie(r); ok {
			setTokenCookie(w, r, c.Value)
		}
		writeJSON(w, 200, map[string]any{
			"ok": true, "account": s.sessionAccount(r), "principal": xferPrincipalTag(s.xferPrincipal(r)),
		})
	})
	api("GET /api/events", s.streamState)
	api("POST "+previewMintPath, s.mintPreview)
	api("POST "+downloadTicketMintPath, s.mintDownloadTicket)
	mux.HandleFunc("GET "+downloadTicketPrefix+"{ticket}", s.serveDownloadTicket)
	mux.HandleFunc("POST "+downloadTicketPrefix+"{ticket}", s.serveDownloadTicket)
	s.machineRoutes(mux, func(h http.HandlerFunc) http.Handler { return s.auth(s.routed(h)) })
	mux.Handle("GET /api/file", s.auth(s.routed(s.routeFile)))
	s.superRoutes(mux)
	s.extRoutes(mux)
	s.wbRoutes(mux)
	s.kbRoutes(mux)
	s.askerDepartmentsRoutes(mux)
	if s.kbPlacement != nil {
		s.kbPlacement.registerSources(mux)
	}
	s.pushRoutes(mux)
	s.hubRoutes(mux)
	s.haRoutes(mux)
	h := securityHeaders(compress(cors(s.haLeaseGate(mux))))
	preview := securityHeaders(compress(http.HandlerFunc(s.servePreview)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A module's own host is its site, through the hub: none of Duomu's routes.
		if host, ok := s.wbProxyHost(r); ok && s.wbGate != nil {
			s.serveWBProxy(w, r, host)
			return
		}
		if strings.HasPrefix(r.URL.Path, previewPrefix) {
			preview.ServeHTTP(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// machineRoutes are the endpoints about one machine's panes. The hub serves
// them for its own machine and forwards the rest to the right node; a node
// serves them for itself inside the tunnel.
func (s *Server) machineRoutes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /api/state", wrap(s.getState))
	mux.Handle("GET /api/ext-local", wrap(s.localExts))
	mux.Handle("GET /api/dirs", wrap(s.listDirs))
	mux.Handle("GET "+fsCompletePath, wrap(s.fsComplete))
	mux.Handle("GET "+fileDirectoryPath, wrap(s.listFileDirectory))
	mux.Handle("GET "+fileDiffPath, wrap(s.getFileDiff))
	mux.Handle("POST /api/agents", wrap(s.launchAgent))
	mux.Handle("POST "+nodeLaunchAgentPath, wrap(s.launchAgent))
	mux.Handle("POST /api/agents/{target}/prompt", s.wrapLeaderInput(wrap, s.promptAgent))
	mux.Handle("GET /api/panes/{id}/stream", wrap(s.streamPane))
	mux.Handle(paneChatRoute, wrap(s.streamChat))
	mux.Handle("GET "+delegatedPath, wrap(s.serveDelegated))
	mux.Handle("GET "+delegatedLogPath, wrap(s.serveDelegated))
	mux.Handle(paneEarlierRoute, wrap(s.paneEarlier))
	mux.Handle("POST /api/panes/{id}/transcript/search", wrap(s.paneTranscriptSearch))
	mux.Handle(paneLastRoute, wrap(s.lastMessage))
	mux.Handle("GET /api/panes/{id}/logged", wrap(s.paneLogged))
	mux.Handle(paneAskRoute, wrap(s.paneAsk))
	mux.Handle(paneSubmitRoute, s.usedOnSubmit(s.wrapLeaderInput(wrap, s.submitPane)))
	mux.Handle("POST /api/panes/{id}/text", s.wrapLeaderInput(wrap, s.sendText))
	mux.Handle("POST /api/panes/{id}/keys", s.wrapLeaderInput(wrap, s.sendKeys))
	mux.Handle("POST /api/panes/{id}/resize", wrap(s.resizePane))
	mux.Handle(paneModelRoute, wrap(s.switchModel))
	mux.Handle(paneModelPendingRoute, wrap(s.cancelPendingModel))
	mux.Handle("POST /api/panes/{id}/close", s.closedByPage(wrap(s.closePane)))
	mux.Handle("POST /api/workspaces/{id}/close", s.closedByPage(wrap(s.closeWorkspace)))
	mux.Handle("POST /api/uploads", wrap(s.upload))
	mux.Handle("POST "+uploadXferPath+"sessions", wrap(s.uploadXfer))
	mux.Handle("GET "+uploadXferPath+"sessions/{id}", wrap(s.uploadXfer))
	mux.Handle("PUT "+uploadXferPath+"sessions/{id}", wrap(s.uploadXfer))
	mux.Handle("DELETE "+uploadXferPath+"sessions/{id}", wrap(s.uploadXfer))
	mux.Handle("POST "+uploadXferPath+"sessions/{id}/commit", wrap(s.uploadXfer))
	mux.Handle("GET /api/titles", wrap(s.getTitles))
	mux.Handle("GET /api/models", wrap(s.listModels))
	mux.Handle("GET /api/commands", wrap(s.listCommands))
	mux.Handle("GET /api/aliases", wrap(s.getAliases))
	mux.Handle("GET /api/sysmon", wrap(s.getSysmon))
	mux.Handle("GET "+tokenBucketsPath, wrap(s.getTokenBuckets))
	mux.Handle("GET /api/sub-usage", wrap(s.getSubUsage))
	mux.Handle("GET /api/sub-usage/inventory", wrap(s.getSubUsageInventory))
	mux.Handle("GET /api/sub-usage/probe", wrap(s.getSubUsageProbe))
	mux.Handle("POST /api/trust", wrap(s.trustFolder))
	mux.Handle("GET /api/router/files", wrap(s.getRouterFiles))
	mux.Handle("POST /api/router/files", wrap(s.putRouterFiles))
	mux.Handle("GET /api/context", wrap(s.getContextUsage))
	mux.Handle("POST /api/update", wrap(s.selfUpdate))
	mux.Handle("POST "+stageUpdatePath, wrap(s.stageUpdate))
	mux.Handle("GET /api/transcript", wrap(s.getTranscript))
	mux.Handle("POST /api/transcript/search", wrap(s.historyTranscriptSearch))
	mux.Handle("POST /api/seen", wrap(s.seenPane))
	mux.Handle("GET /api/external", wrap(s.listExternal))
	mux.Handle(externalChatRoute, wrap(s.streamExternal))
	mux.Handle(externalEarlierRoute, wrap(s.externalEarlier))
	mux.Handle("POST /api/external/{id}/transcript/search", wrap(s.externalTranscriptSearch))
	mux.Handle("POST /api/external/{id}/takeover", wrap(s.takeOverExternal))
	mux.Handle("POST /api/handover/external/{id}/stop", wrap(s.handoverExternalStop))
	mux.Handle("POST /api/external/{id}/send", wrap(s.sendExternal))
	mux.Handle("POST /api/external/{id}/stop", wrap(s.stopExternal))
	mux.Handle("POST /api/codex/interrupt", wrap(s.interruptCodex))
	mux.Handle("POST /api/external/{id}/reveal", wrap(s.revealExternal))
	mux.Handle("POST /api/sessions/{id}/rename", wrap(s.renameSession))
	mux.Handle(sessionArchiveRoute, wrap(s.archiveSession))
	mux.Handle(sessionUnarchiveRoute, wrap(s.unarchiveSession))
	mux.Handle("POST /api/sessions/{id}/pin", wrap(s.pinSession))
}

// NodeRoutes is what a node serves to its hub through the tunnel.
func (s *Server) NodeRoutes() http.Handler {
	mux := http.NewServeMux()
	s.machineRoutes(mux, func(h http.HandlerFunc) http.Handler { return h })
	mux.Handle("GET /api/file", compress(http.HandlerFunc(s.routeFile)))
	mux.HandleFunc("POST /api/direct/token", s.mintDirect)
	mux.HandleFunc("POST "+workerDirPath, s.nodeEnsureWorkerDir)
	mux.HandleFunc("POST "+nodeWorktreeCreatePath, s.nodeWorktreeCreate)
	mux.HandleFunc("POST "+nodeWorktreeReclaimPath, s.nodeWorktreeReclaim)
	mux.HandleFunc("POST "+nodeWorktreeScanPath, s.nodeWorktreeScan)
	mux.HandleFunc("POST "+nodeWorktreeResolveRepoPath, s.nodeWorktreeResolveRepo)
	mux.HandleFunc("POST "+nodeTaskDeliveryPath, s.nodeTaskDelivery)
	mux.HandleFunc("POST "+nodeTaskProjectsPath, s.nodeTaskProjects)
	mux.HandleFunc("POST "+nodeAsidePath, s.nodeAside)
	mux.HandleFunc("POST "+nodeOneShotPath, s.nodeAside)
	mux.HandleFunc("POST "+nodeAsideStreamPath, s.nodeAsideStream)
	mux.HandleFunc("POST "+nodeRouterProbePath, s.nodeRouterQuotaProbe)
	// Not among machineRoutes: the hub would forward ID@machine from any client.
	mux.HandleFunc(routerXferPath, s.routerXfer)
	mux.HandleFunc("POST "+nodeTaskDeliveryDiffPath, s.nodeTaskDeliveryDiff)
	mux.HandleFunc("POST "+nodePreviewPath, s.nodeMintPreview)
	mux.Handle("GET "+nodePreviewPath+"/{ticket}", compress(http.HandlerFunc(s.nodePreviewBytes)))
	mux.HandleFunc("POST /api/panes/{id}/decide", s.paneDecide)
	mux.HandleFunc("GET /api/watch", s.watchLists)
	mux.HandleFunc("GET "+nodeListsPath, s.nodeLists)
	mux.HandleFunc("GET "+nodeCodexSessionsPath, s.nodeCodexSessions)
	mux.HandleFunc("GET "+nativeArchivePath, s.nodeNativeArchives)
	mux.HandleFunc("POST "+autoArchiveCheckPath, s.nodeSessionAutoArchiveCheck)
	mux.HandleFunc("POST "+nodeArchiveSizePath, s.nodeArchiveSize)
	mux.HandleFunc("POST "+nodeArchiveDeletePath, s.nodeArchiveDelete)
	mux.HandleFunc("POST "+nodeDiagnosticsPath, s.nodeDiagnostics)
	mux.HandleFunc("POST "+nodeLarkReadPath, s.nodeLarkReadHandler)
	mux.HandleFunc("POST "+nodeCodeReadPath, s.nodeCodeRead)
	mux.HandleFunc("POST "+nodeLarkMediaPath, s.nodeLarkMediaHandler)
	mux.HandleFunc("POST "+nodeLarkApplyPermPath, s.nodeLarkApplyPermHandler)
	mux.HandleFunc("GET "+nodeLarkWhoamiPath, s.nodeLarkWhoamiHandler)
	mux.HandleFunc("POST "+leaderProgressRoute+"{pane}", s.nodeLeaderProgress)
	mux.HandleFunc("GET "+nodeResourcesPath, s.nodeResources)
	mux.HandleFunc("GET "+nodeChildProcsPath, s.nodeChildProcs)
	mux.HandleFunc("POST "+nodeOOMAdjPath, s.nodeOOMAdj)
	mux.HandleFunc("POST "+workerOrphansPath, s.endWorkerOrphans)
	mux.HandleFunc("GET "+nodeSessionLivePath, s.nodeSessionLive)
	mux.HandleFunc("POST "+nodeSessionSearchPath, s.nodeSearchSessions)
	mux.HandleFunc("POST "+nodeSessionSearchDeletePath, s.nodeSearchSessionsDelete)
	mux.Handle("POST "+nodeDiskScanPath, compress(http.HandlerFunc(s.nodeDiskScan)))
	mux.HandleFunc("GET "+nodePingPath, s.nodePing)
	mux.HandleFunc("GET "+nodeColdUploadsPath, s.nodeColdUploads)
	mux.HandleFunc("PUT "+nodeColdUploadsPath, s.nodeColdUploads)
	mux.HandleFunc("POST "+nodeHAColdSnapshotPath, s.nodeHAColdSnapshot)
	mux.HandleFunc("POST "+nodeHAHubsPath, s.nodeHAHubs)
	if s.haVoter != nil {
		mux.Handle("POST "+nodeHAVotePath+"/", s.haVoter)
	}
	if s.kbRuntimeNode != nil {
		mux.HandleFunc(kbOwnerPath, s.kbRuntimeNode.serveNode)
	}
	smallModelHTTP := &smallModelHost{httpClient: &http.Client{}, nodeDataDir: s.dataDir}
	mux.HandleFunc("POST "+smallModelNodeHTTPPath, smallModelHTTP.serveNodeHTTP)
	return mux
}

// ---------------------------------------------------------------- auth

const (
	cookieName       = "duomu_token"
	legacyCookieName = "collie_token"
)

// requestTokenCookie reads duomu_token first, falling back to legacy collie_token.
// legacy is true when only the legacy cookie is present.
func requestTokenCookie(r *http.Request) (c *http.Cookie, legacy bool, ok bool) {
	if c, err := r.Cookie(cookieName); err == nil && c.Value != "" {
		return c, false, true
	}
	if c, err := r.Cookie(legacyCookieName); err == nil && c.Value != "" {
		return c, true, true
	}
	return nil, false, false
}

func isSingleSegmentPath(p, prefix, suffix string) bool {
	if !strings.HasPrefix(p, prefix) || !strings.HasSuffix(p, suffix) {
		return false
	}
	mid := p[len(prefix) : len(p)-len(suffix)]
	return mid != "" && !strings.Contains(mid, "/")
}

func isSuperOrExtActionRoute(r *http.Request) bool {
	p := r.URL.Path
	return strings.HasPrefix(p, "/api/super/") ||
		r.Pattern == extActionsLegacy || r.Pattern == extDoLegacy ||
		p == "/api/ext-actions" || isSingleSegmentPath(p, "/api/ext/", "/do")
}

func isWorkerReportReplayRoute(r *http.Request) bool {
	p := r.URL.Path
	return (r.Method == http.MethodGet && p == "/api/super/report") ||
		(r.Method == http.MethodPost && p == reportV2Path)
}

func isDraftRouterAllowedRoute(r *http.Request) bool {
	p := r.URL.Path
	switch r.Method {
	case http.MethodGet:
		return p == "/api/super/context" || isSingleSegmentPath(p, "/api/super/show/", "")
	case http.MethodPost:
		return p == "/api/super/reply" || isSingleSegmentPath(p, "/api/super/ext/", "/do") ||
			isSingleSegmentPath(p, "/api/ext/", "/do")
	default:
		return false
	}
}

func (s *Server) draftRouterThread() string {
	sp := s.sup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if t := sp.routerDraftLocked(); t != nil {
		return t.Thread
	}
	return ""
}

func isScopedWorkerAllowedRoute(r *http.Request) bool {
	p := r.URL.Path
	switch r.Method {
	case http.MethodGet:
		return p == "/api/super/report" ||
			p == "/api/super/context" ||
			p == kbGroupSearchPath || p == kbGroupReadPath ||
			isSingleSegmentPath(p, "/api/super/show/", "") ||
			p == "/api/super/ext-actions" ||
			p == "/api/ext-actions"
	case http.MethodPost:
		return p == "/api/super/report" ||
			p == reportV2Path ||
			isSingleSegmentPath(p, "/api/super/ext/", "/do") ||
			isSingleSegmentPath(p, "/api/ext/", "/do")
	default:
		return false
	}
}

// These routes enforce caller scope or browser-only access in their handlers.
func isMachineResourceRoute(r *http.Request) bool {
	p := r.URL.Path
	switch r.Method {
	case http.MethodGet:
		switch p {
		case "/api/super/kb/settings", "/api/super/kb/search", "/api/super/kb/list",
			"/api/super/kb/history/status", "/api/super/wb/ls", "/api/super/task/delivery/diff":
			return true
		}
		return isSingleSegmentPath(p, "/api/super/kb/show/", "") ||
			isSingleSegmentPath(p, "/api/super/wb/read/", "") ||
			strings.HasPrefix(p, "/api/super/ext-pkg/") // a node installs marketplace extensions from the hub
	case http.MethodPost:
		return p == "/api/super/kb/note" || p == "/api/super/lark-artifact/read" || p == askerDepartmentsPath+"/proposal"
	}
	return false
}

// bypassesOwnerConfirm lists the writes that get around owner_confirm.go: speaking or
// deciding as the owner in the main chat, and message rules, which can answer
// in any chat.
func bypassesOwnerConfirm(r *http.Request) bool {
	switch p := r.URL.Path; p {
	case "/api/super/say", "/api/super/decide", "/api/super/decided":
		return true
	default:
		return r.Method != http.MethodGet && strings.HasPrefix(p, "/api/super/watches")
	}
}

func isRouterControlPlaneRoute(r *http.Request) bool {
	p := r.URL.Path
	switch {
	case p == "/api/super" ||
		p == "/api/super/triggers" ||
		p == "/api/super/spawn" ||
		p == "/api/super/send" ||
		p == "/api/super/subscribe" ||
		p == "/api/super/stop" ||
		p == "/api/super/settings" ||
		p == "/api/super/dream" ||
		p == "/api/super/uploads/gc" ||
		p == threadDeletePath ||
		strings.HasPrefix(p, "/api/super/router/") ||
		strings.HasPrefix(p, "/api/super/watches"):
		return true
	case r.Method == http.MethodPost && (strings.HasPrefix(p, "/api/super/timers") || strings.HasPrefix(p, "/api/super/memory")):
		return true
	default:
		return false
	}
}

// authorizeRequest enforces authentication, active generation / paired machine
// checks, and capability-tier route boundaries across the Super API.
// Returns 0 when allowed, 401 when unauthenticated/revoked, or 403 when
// authenticated but lacking route capability. A pending remote Router check returns 503.
func (s *Server) authorizeRequest(r *http.Request) int {
	if bc, isBound, status := s.boundCallerStatus(r); isBound {
		if status != 0 {
			return status
		}
		if !isSuperOrExtActionRoute(r) {
			return http.StatusForbidden
		}
		if bc.Kind == "router" {
			if s.draftRouterThread() != "" && !isDraftRouterAllowedRoute(r) {
				return http.StatusForbidden
			}
			return 0
		}
		if bc.Kind != "worker" || s.sup == nil {
			return http.StatusForbidden
		}
		sp := s.sup
		sp.mu.Lock()
		w := sp.boundWorkerLocked(bc)
		if w == nil {
			sp.mu.Unlock()
			if isWorkerReportReplayRoute(r) {
				return 0
			}
			return http.StatusForbidden
		}
		sc := sp.workerCallerScopeLocked(w)
		sp.mu.Unlock()
		if sc.OwnerRequest != "" && bypassesOwnerConfirm(r) {
			return http.StatusForbidden
		}
		if sc.OwnerTurn {
			return 0
		}
		if sc.enforceConvScope() {
			if isScopedWorkerAllowedRoute(r) {
				return 0
			}
			return http.StatusForbidden
		}
		if isRouterControlPlaneRoute(r) {
			return http.StatusForbidden
		}
		return 0
	}
	master, d := s.identity(r)
	if master {
		return 0
	}
	if d == nil {
		return http.StatusUnauthorized
	}
	if d.Kind == "browser" {
		return 0
	}
	if !isSuperOrExtActionRoute(r) {
		return http.StatusUnauthorized
	}
	if d.Kind == "machine" {
		if isMachineResourceRoute(r) || isWorkerReportReplayRoute(r) ||
			(r.Method == http.MethodPost && r.URL.Path == "/api/super/report") {
			return 0
		}
		// A Router kept through an upgrade may still be using its node token.
		// Limit that compatibility path to the live Router observed by the hub.
		if s.sup != nil && s.sup.isLegacyMachineRouter(r.Context(), d.ID, requestPane(r)) {
			if s.draftRouterThread() != "" && !isDraftRouterAllowedRoute(r) {
				return http.StatusForbidden
			}
			return 0
		}
	}
	return http.StatusForbidden
}

// authed lets in the master token and paired phones/browsers everywhere, and
// paired computers / bound callers only where their capability allows.
func (s *Server) authed(r *http.Request) bool {
	return s.authorizeRequest(r) == 0
}

const routerAuthUnavailableCode = "router_node_unavailable"

func writeRouterAuthUnavailable(w http.ResponseWriter) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{
		"code":  routerAuthUnavailableCode,
		"error": "Router 节点暂时离线或探活未完成，请稍后重试",
	})
}

func (s *Server) auth(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status := s.authorizeRequest(r); status != 0 {
			if status == http.StatusServiceUnavailable {
				writeRouterAuthUnavailable(w)
			} else if status == http.StatusForbidden {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden"})
			} else {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			}
			return
		}
		if bypassesOwnerConfirm(r) {
			if _, ok := s.memberTurn(r); ok {
				refuseMemberTurn(w, errMemberTurnOwner)
				return
			}
		}
		if cookieAllowed(r) {
			if c, legacy, ok := requestTokenCookie(r); ok && legacy {
				// Transparently upgrade browsers presenting legacy collie_token.
				setTokenCookie(w, r, c.Value)
			}
		}
		if !s.node {
			// Which web app the hub serves: an open page that sees it change offers to reload.
			setDualHeader(w.Header(), "X-Duomu-Web", s.webBuild())
		}
		h.ServeHTTP(w, r)
	})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct{ Token string }
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
	a, b := sha256.Sum256([]byte(strings.TrimSpace(body.Token))), sha256.Sum256([]byte(s.token))
	if subtle.ConstantTimeCompare(a[:], b[:]) != 1 {
		time.Sleep(400 * time.Millisecond)
		writeJSON(w, 401, map[string]any{"error": "invalid token"})
		return
	}
	setTokenCookie(w, r, s.token)
	if !s.node {
		s.wbAskNonce(w, r, true)
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !cookieAllowed(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden"})
		return
	}
	if device := s.readerDevice(r); device != "" {
		s.readerFiles.discard(device, "")
		s.larkMedia.discardPrincipal(device)
	}
	w.Header().Set("Clear-Site-Data", `"cache"`)
	for _, name := range []string{cookieName, legacyCookieName} {
		http.SetCookie(w, &http.Cookie{
			Name: name, Value: "", Path: "/", HttpOnly: true,
			SameSite: http.SameSiteLaxMode, MaxAge: -1, Expires: time.Unix(0, 0), Secure: r.TLS != nil,
		})
	}
	if _, err := r.Cookie(wbActionCookie); err == nil {
		s.setWBActionCookie(w, r, "", -1)
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------------------------------------------------------------- helpers

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (s *Server) expand(p string) string { return expandIn(s.home, p) }

// expandIn resolves "~", "~/x" and relative paths against a home directory.
// It uses "/" so it works for paths on another (Unix) machine too.
func expandIn(home, p string) string {
	p = strings.TrimSpace(p)
	switch {
	case p == "" || p == "~":
		return home
	case strings.HasPrefix(p, "~/"):
		return path.Join(home, p[2:])
	case !strings.HasPrefix(p, "/"):
		return path.Join(home, p)
	}
	return path.Clean(p)
}

func (s *Server) tilde(p string) string { return tildeIn(s.home, p) }

// tildeIn writes a path under home as "~" or "~/x"; others stay as they are.
func tildeIn(home, p string) string {
	if p == home {
		return "~"
	}
	if strings.HasPrefix(p, home+"/") {
		return "~" + p[len(home):]
	}
	return p
}

func isDir(p string) bool { fi, err := os.Stat(p); return err == nil && fi.IsDir() }

// crossSite reports a request made by a page from another origin: another
// hub's web app showing this hub's sessions.
func crossSite(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" || o == "null" {
		return false
	}
	u, err := url.Parse(o)
	return err != nil || u.Host != r.Host
}

// cors lets another hub's page (the browser shows several hubs in one
// sidebar) call this hub's API. Such calls carry the token themselves. No
// Access-Control-Allow-Credentials: a page asking to send our cookie fails
// the preflight, so allowing any origin hands nothing to a page that doesn't
// already hold a token.
func cors(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if crossSite(r) && strings.HasPrefix(r.URL.Path, "/api/") {
			if r.Method == http.MethodOptions && (r.URL.Path == "/api/ha/outage-promote" || r.URL.Path == haTicketPath || r.URL.Path == "/api/ha/probe") {
				h.ServeHTTP(w, r)
				return
			}
			hd := w.Header()
			hd.Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
			hd.Add("Vary", "Origin")
			hd.Set("Access-Control-Expose-Headers", "X-Duomu-Web, X-Collie-Web, X-File-Kind, X-File-Size, X-File-Path, X-File-Thumb, X-File-Version, X-File-Cached, Content-Disposition, Accept-Ranges, Content-Range, ETag, Content-Length, X-Duomu-SHA256, X-Duomu-Xfer")
			if r.Method == http.MethodOptions {
				hd.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, DELETE")
				hd.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Range, If-Range, X-Duomu-Chunk-SHA256")
				hd.Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		h.ServeHTTP(w, r)
	})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeBody(w, r, v, false)
}

// decodeOptional is decode for a body that may be left out.
func decodeOptional(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeBody(w, r, v, true)
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any, optional bool) bool {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v)
	if err != nil && !(optional && errors.Is(err, io.EOF)) {
		writeJSON(w, 400, map[string]any{"error": "invalid JSON body"})
		return false
	}
	return true
}

// notFound reports herdr saying the target does not exist. For a pane read
// that means the pane is closed; any other failure (a timeout, a node that is
// reconnecting) is on the way there and worth another try.
func notFound(err error) bool {
	var he *HerdrError
	return errors.As(err, &he) && strings.Contains(he.Code, "not_found")
}

func fail(w http.ResponseWriter, err error) {
	var changed *paneChangedError
	if errors.As(err, &changed) {
		writePaneChanged(w, changed)
		return
	}
	code := 502
	body := map[string]any{"error": err.Error()}
	var he *HerdrError
	if errors.As(err, &he) {
		code = 409
		if strings.Contains(he.Code, "not_found") {
			code = 404
		}
		if he.Code != "" {
			body["code"] = he.Code
		}
		if isCodexPanelBlockedCode(he.Code) {
			body["error"] = he.Message
		}
	}
	writeJSON(w, code, body)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

type sseWriter struct {
	w http.ResponseWriter
	f *http.ResponseController
}

func newSSE(w http.ResponseWriter) (*sseWriter, bool) {
	if _, ok := w.(http.Flusher); !ok {
		http.Error(w, "streaming unsupported", 500)
		return nil, false
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	controller := http.NewResponseController(w)
	if err := controller.Flush(); err != nil {
		return nil, false
	}
	return &sseWriter{w, controller}, true
}

func (s *sseWriter) send(event string, data []byte) error {
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return err
	}
	return s.f.Flush()
}

const hubRestartClientGrace = 45 * time.Second

type serverRestartSignal struct {
	mu        sync.Mutex
	closed    bool
	reason    string
	startedAt time.Time
	ch        chan struct{}
}

func (s *Server) restartNow() time.Time {
	if s != nil {
		if sup := s.currentSuper(); sup != nil {
			return sup.now()
		}
	}
	return time.Now()
}

func (s *Server) restartRemainingGraceLocked(now time.Time) time.Duration {
	if s.restart.startedAt.IsZero() {
		return hubRestartClientGrace
	}
	rem := hubRestartClientGrace - now.Sub(s.restart.startedAt)
	if rem < 0 {
		return 0
	}
	return rem
}

func (s *Server) restartNotify() (<-chan struct{}, bool, string, time.Duration) {
	if s == nil {
		return nil, false, "", 0
	}
	now := s.restartNow()
	s.restart.mu.Lock()
	defer s.restart.mu.Unlock()
	if s.restart.closed {
		return nil, true, s.restart.reason, s.restartRemainingGraceLocked(now)
	}
	if s.restart.ch == nil {
		s.restart.ch = make(chan struct{})
	}
	return s.restart.ch, false, "", 0
}

func (s *Server) restartInfo() (string, time.Duration) {
	if s == nil {
		return "", 0
	}
	now := s.restartNow()
	s.restart.mu.Lock()
	defer s.restart.mu.Unlock()
	return s.restart.reason, s.restartRemainingGraceLocked(now)
}

// beginRestart broadcasts a planned restart/shutdown notice to connected SSE
// browsers and suppresses spurious node_offline logs while the hub exits.
func (s *Server) beginRestart(reason string) {
	if s == nil {
		return
	}
	if reason == "" {
		reason = "shutdown"
	}
	now := s.restartNow()
	s.restart.mu.Lock()
	if !s.restart.closed {
		s.restart.closed = true
		s.restart.reason = reason
		s.restart.startedAt = now
		if s.restart.ch != nil {
			close(s.restart.ch)
		}
	}
	sup := s.sup
	s.restart.mu.Unlock()
	if isPlannedRestartReason(reason) {
		s.scheduleConnStateExpiry("", now, now.Add(hubRestartClientGrace))
		if s.herdr != nil {
			s.herdr.listsChanged()
		}
	} else {
		s.connExpiry.stopAll()
	}
	sup.beginShutdown()
}

func (s *sseWriter) sendRestarting(reason string, grace time.Duration) error {
	payload, err := json.Marshal(map[string]any{
		"reason":   reason,
		"grace_ms": int(grace / time.Millisecond),
	})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "retry: 1000\nevent: restarting\ndata: %s\n\n", payload); err != nil {
		return err
	}
	return s.f.Flush()
}

func (s *sseWriter) replayProgress(p transcriptProgress) {
	data, err := json.Marshal(p)
	if err == nil {
		err = s.send("replay-progress", data)
	}
	if err != nil {
		log.Printf("duomu: send replay progress: %v", err)
	}
}

func (s *sseWriter) sendChangedJSON(event string, value any, last *[]byte) (bool, error) {
	data, err := json.Marshal(value)
	if err != nil {
		// An encoding failure is an empty frame after previously valid data.
		data = nil
	}
	return s.sendChangedRaw(event, data, last)
}

func (s *sseWriter) sendChangedRaw(event string, data []byte, last *[]byte) (bool, error) {
	if bytes.Equal(data, *last) {
		return false, nil
	}
	if err := s.send(event, data); err != nil {
		return false, err
	}
	*last = data
	return true, nil
}

func (s *sseWriter) comment() error {
	if _, err := fmt.Fprint(s.w, ": ping\n\n"); err != nil {
		return err
	}
	return s.f.Flush()
}

// ping sends a named, JS-observable heartbeat. SSE comment frames never reach
// EventSource listeners, so liveness probes that need to distinguish an idle
// but healthy stream from a dead socket rely on this event instead.
func (s *sseWriter) ping() error {
	return s.send("ping", nil)
}
