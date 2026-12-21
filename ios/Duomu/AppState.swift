import Foundation
import SwiftUI
import Network
import UIKit
import UserNotifications
import WidgetKit
import DuomuCore

@MainActor
final class AppState: ObservableObject {
    @Published var credentials: HubCredentials?
    @Published var isDemoMode: Bool = false
    @Published var dashboard: Dashboard = Dashboard()
    @Published var syncStatus: SyncStatus = .unpaired
    @Published var isSyncing: Bool = false
    @Published var lastSyncAt: Date?
    @Published var decisionPhases: [String: DecisionPhase] = [:]
    @Published var toastMessage: String?
    @Published var pairingBannerMessage: String?
    @Published var preferences: AppPreferences {
        didSet { persistPreferences() }
    }
    @Published var notificationAuthStatus: UNAuthorizationStatus = .notDetermined
    @Published var activeWebURL: URL?
    @Published var pendingWebRouteAwaitingTip: String?
    @Published var highlightedDecisionId: String?
    @Published var highlightedPaneId: String?
    @Published var showSettings: Bool = false
    @Published var openSettingsAtDiagnostics: Bool = false
    @Published var autoPickCancelInFlight: Set<String> = []

    let liveActivityManager = LiveActivityManager()
    let apnsSyncManager = APNsSyncManager()

    private let keychainStore = KeychainCredentialStore()
    private let snapshotStore = SharedSnapshotStore()
    private let privacyStore = SharedPrivacyStore()
    private let stateEnteredStore = StateEnteredStore()
    private let autoPickCursorStore = UserDefaultsAutoPickCursorStore()
    private lazy var autoPickPoller = AutoPickReceiptPoller(storage: autoPickCursorStore)
    private let hubClient = HubClient()
    private let demoClient = DemoHubClient()
    private let syncRunner = SingleFlightSyncRunner()
    private let pathMonitor = NWPathMonitor()
    private let monitorQueue = DispatchQueue(label: "site.taoai.duomu.network")

    private var sseTask: Task<Void, Never>?
    private var sseSyncTask: Task<Void, Never>?
    private var resyncTask: Task<Void, Never>?
    private var toastClearTask: Task<Void, Never>?
    private var sessionGeneration: Int = 0
    private var syncingIndicatorCount: Int = 0
    private var hasPendingSSESync: Bool = false
    private var isInForeground: Bool = false
    private var hasEnteredBackground: Bool = false
    private var pendingAllowStartingLiveActivity: Bool = false
    private var lastNetworkPathSignature: String?
    private var suppressPrivacyStoreWriteInDidSet: Bool = false
    private var notificationObservers: [NSObjectProtocol] = []
    private var autoPickPollInFlight: Bool = false
    private var lastAutoPickPollErrorToastAt: Date = .distantPast

    private static let prefsStorageKey = "duomu.app.preferences.v1"

    var isAuthenticated: Bool {
        credentials != nil || isDemoMode
    }

    var currentOrigin: String? {
        isDemoMode ? DemoHubClient.demoOrigin : credentials?.origin
    }

    var currentDeviceName: String {
        if isDemoMode { return DemoHubClient.demoCredentials.deviceName }
        return credentials?.deviceName ?? UIDevice.current.name
    }

    private var activeTransport: HubTransportProtocol {
        isDemoMode ? demoClient : hubClient
    }

    private var activeCredentials: HubCredentials? {
        isDemoMode ? DemoHubClient.demoCredentials : credentials
    }

    init() {
        if let data = UserDefaults.standard.data(forKey: Self.prefsStorageKey),
           let decoded = try? JSONDecoder().decode(AppPreferences.self, from: data) {
            self.preferences = decoded
        } else {
            self.preferences = AppPreferences()
        }
        let initOutcome = self.privacyStore.saveLockscreenPrivacyWithOutcome(self.preferences.lockscreenPrivacyEnabled)
        if initOutcome.effectivePrivacyEnabled != self.preferences.lockscreenPrivacyEnabled {
            self.preferences.lockscreenPrivacyEnabled = initOutcome.effectivePrivacyEnabled
        }

        if let stored = keychainStore.load() {
            self.credentials = stored
            self.sessionGeneration = 1
            self.apnsSyncManager.primeInitialSession(1)
            self.syncStatus = .connecting
            if let cached = snapshotStore.load(), cached.origin == stored.origin, !cached.isDemoMode {
                self.dashboard = cached.dashboard
                self.lastSyncAt = cached.savedAt
            }
        }

        wireManagers()
        wireAppDelegateBridge()
        setupNotificationCenterObservers()
        startNetworkMonitor()
        #if DEBUG
        applyDebugLaunchArguments()
        #endif
    }

    #if DEBUG
    private func applyDebugLaunchArguments() {
        let args = Set(ProcessInfo.processInfo.arguments)
        if args.contains("--ui-light") {
            preferences.themeMode = .light
        } else if args.contains("--ui-dark") {
            preferences.themeMode = .dark
        }
        if args.contains("--ui-demo") || args.contains("--ui-settings") {
            let openSettings = args.contains("--ui-settings")
            Task { @MainActor [weak self] in
                guard let self else { return }
                await self.enterDemoMode()
                self.toastMessage = nil
                if openSettings {
                    self.showSettings = true
                }
            }
        }
    }
    #endif

    deinit {
        sseTask?.cancel()
        sseSyncTask?.cancel()
        resyncTask?.cancel()
        pathMonitor.cancel()
        for token in notificationObservers {
            NotificationCenter.default.removeObserver(token)
        }
    }

    private func wireManagers() {
        liveActivityManager.onPushToStartToken = { [weak self] tokenHex in
            guard let self else { return }
            self.apnsSyncManager.updatePushToStartToken(tokenHex)
            Task { await self.syncAPNsTokens() }
        }
        liveActivityManager.onActivityUpdateToken = { [weak self] tokenHex, activityId in
            guard let self, !self.isDemoMode, self.credentials != nil else { return }
            let gen = self.sessionGeneration
            self.apnsSyncManager.updateActivityUpdateToken(tokenHex, activityId: activityId, forSessionID: gen)
            Task { await self.syncAPNsTokens() }
        }
        liveActivityManager.onConfirmedNoActiveActivity = { [weak self] in
            guard let self, !self.isDemoMode, self.credentials != nil else { return }
            let gen = self.sessionGeneration
            self.apnsSyncManager.markNoActiveLiveActivity(forSessionID: gen)
            Task { await self.syncAPNsTokens() }
        }
        liveActivityManager.startObservingTokens()
    }

    private func wireAppDelegateBridge() {
        let bridge = AppDelegateBridge.shared
        bridge.remoteRefreshHandler = { [weak self] in
            guard let self else { return .noData }
            return await self.performRemoteNotificationRefresh()
        }
        if let earlyToken = bridge.latestDeviceTokenHex {
            apnsSyncManager.updateDeviceToken(earlyToken)
        }
    }

    private func setupNotificationCenterObservers() {
        let nc = NotificationCenter.default
        notificationObservers.append(
            nc.addObserver(forName: .duomuDidReceiveAPNsDeviceToken, object: nil, queue: .main) { [weak self] note in
                guard let token = note.userInfo?["token"] as? String else { return }
                Task { @MainActor [weak self] in
                    self?.apnsSyncManager.updateDeviceToken(token)
                    await self?.syncAPNsTokens()
                }
            }
        )
        notificationObservers.append(
            nc.addObserver(forName: .duomuDidReceiveRemoteRoute, object: nil, queue: .main) { [weak self] note in
                guard let route = note.userInfo?["route"] as? String else { return }
                Task { @MainActor [weak self] in
                    self?.handleRoute(route)
                }
            }
        )
        notificationObservers.append(
            nc.addObserver(forName: .duomuDidReceiveRemoteRefresh, object: nil, queue: .main) { [weak self] _ in
                Task { @MainActor [weak self] in
                    _ = await self?.performRemoteNotificationRefresh()
                }
            }
        )
        notificationObservers.append(
            nc.addObserver(
                forName: UIApplication.protectedDataDidBecomeAvailableNotification,
                object: nil,
                queue: .main
            ) { [weak self] _ in
                Task { @MainActor [weak self] in
                    await self?.handleProtectedDataAvailable()
                }
            }
        )
    }

    private func handleProtectedDataAvailable() async {
        if credentials == nil && !isDemoMode, let stored = keychainStore.load() {
            sessionGeneration += 1
            credentials = stored
            syncStatus = .connecting
            if let cached = snapshotStore.load(), cached.origin == stored.origin, !cached.isDemoMode {
                dashboard = cached.dashboard
                lastSyncAt = cached.savedAt
            }
            await apnsSyncManager.activateSession(sessionGeneration)
        }
        guard isAuthenticated, isInForeground else { return }
        if sseTask == nil || resyncTask == nil {
            restartForegroundSyncLoops()
        }
        await syncNow(
            allowStartingLiveActivity: true,
            showSyncingIndicator: lastSyncAt == nil || syncStatus != .synced,
            followUpIfInFlight: true
        )
        await syncAPNsTokens()
    }

    nonisolated private static func networkPathSignature(_ path: NWPath) -> String {
        guard path.status == .satisfied else { return "unsatisfied" }
        var interfaces: [String] = []
        if path.usesInterfaceType(.wifi) { interfaces.append("wifi") }
        if path.usesInterfaceType(.cellular) { interfaces.append("cellular") }
        if path.usesInterfaceType(.wiredEthernet) { interfaces.append("wired") }
        if path.usesInterfaceType(.other) { interfaces.append("other") }
        let suffix = interfaces.isEmpty ? "unknown" : interfaces.joined(separator: "+")
        return "satisfied:\(suffix)"
    }

    private func startNetworkMonitor() {
        pathMonitor.pathUpdateHandler = { [weak self] path in
            let signature = Self.networkPathSignature(path)
            let isSatisfied = path.status == .satisfied
            Task { @MainActor [weak self] in
                guard let self else { return }
                let previousSignature = self.lastNetworkPathSignature
                self.lastNetworkPathSignature = signature
                guard isSatisfied, self.isInForeground, self.credentials != nil, !self.isDemoMode else { return }

                let pathChanged = previousSignature != nil && previousSignature != signature
                let needsRecovery = pathChanged || self.syncStatus == .offline || self.sseTask == nil
                guard needsRecovery else { return }

                if pathChanged || self.syncStatus == .offline {
                    self.hubClient.rotateTransports()
                }
                self.restartForegroundSyncLoops()
                await self.syncNow(
                    allowStartingLiveActivity: true,
                    showSyncingIndicator: false,
                    followUpIfInFlight: true
                )
                await self.syncAPNsTokens()
            }
        }
        pathMonitor.start(queue: monitorQueue)
    }

    // MARK: - Scene Lifecycle

    func handleScenePhase(_ phase: ScenePhase) {
        switch phase {
        case .active:
            let returningFromBackground = hasEnteredBackground
            isInForeground = true
            hasEnteredBackground = false
            liveActivityManager.refreshAuthorizationStatus()

            Task {
                await refreshNotificationPermissions()
            }

            guard isAuthenticated else { return }
            if returningFromBackground && !isDemoMode {
                hubClient.rotateTransports()
                restartForegroundSyncLoops()
            } else if !isDemoMode && (sseTask == nil || resyncTask == nil || syncStatus == .offline) {
                restartForegroundSyncLoops()
            }

            Task {
                await syncNow(
                    allowStartingLiveActivity: true,
                    showSyncingIndicator: lastSyncAt == nil || syncStatus != .synced,
                    followUpIfInFlight: true
                )
                await syncAPNsTokens()
            }
        case .background:
            isInForeground = false
            hasEnteredBackground = true
            stopForegroundSyncLoops()
        case .inactive:
            break
        @unknown default:
            break
        }
    }

    func performBackgroundRefresh() async -> Bool {
        guard isAuthenticated else { return false }
        await syncNow(allowStartingLiveActivity: false, followUpIfInFlight: true)
        if !isDemoMode && credentials != nil {
            await syncAPNsTokens(respectRetryBackoff: true)
        }
        return syncStatus == .synced
    }

    func performRemoteNotificationRefresh() async -> UIBackgroundFetchResult {
        guard isAuthenticated else { return .noData }
        let ok = await performBackgroundRefresh()
        return ok ? .newData : .failed
    }

    // MARK: - Pairing, Demo Mode & Unpair

    func pair(origin: String, code: String, deviceName: String) async throws {
        let creds = try await hubClient.pair(origin: origin, code: code, deviceName: deviceName)
        try keychainStore.save(creds)
        stopForegroundSyncLoops()
        syncRunner.cancelInFlight()
        pendingAllowStartingLiveActivity = false
        sessionGeneration += 1
        isDemoMode = false
        credentials = creds
        pairingBannerMessage = nil
        highlightedDecisionId = nil
        highlightedPaneId = nil
        syncStatus = .connecting
        dashboard = Dashboard()
        lastSyncAt = nil

        await apnsSyncManager.activateSession(sessionGeneration)
        await requestNotificationsIfNeededAfterPairing()
        await syncNow(allowStartingLiveActivity: true, showSyncingIndicator: true)
        restartForegroundSyncLoops()
        await syncAPNsTokens(force: true)
        showToast(String(localized: "toast.paired", defaultValue: "已完成 Hub 配对"))
    }

    func enterDemoMode() async {
        stopForegroundSyncLoops()
        syncRunner.cancelInFlight()
        pendingAllowStartingLiveActivity = false
        sessionGeneration += 1
        isDemoMode = true
        demoClient.reset()
        syncStatus = .synced
        await syncNow(allowStartingLiveActivity: true)
        showToast(String(localized: "toast.demo_entered", defaultValue: "已进入演示模式（模拟数据）"))
    }

    func resetDemoData() async {
        guard isDemoMode else { return }
        demoClient.reset()
        await syncNow(allowStartingLiveActivity: true)
        showToast(String(localized: "toast.demo_reset", defaultValue: "已恢复模拟演示数据"))
    }

    func exitDemoMode() async {
        stopForegroundSyncLoops()
        syncRunner.cancelInFlight()
        pendingAllowStartingLiveActivity = false
        sessionGeneration += 1
        isDemoMode = false
        highlightedDecisionId = nil
        highlightedPaneId = nil
        await liveActivityManager.endAll(immediate: true)
        if let stored = keychainStore.load() {
            credentials = stored
            syncStatus = .connecting
            await apnsSyncManager.activateSession(sessionGeneration)
            await syncNow(allowStartingLiveActivity: true, showSyncingIndicator: true, followUpIfInFlight: true)
            restartForegroundSyncLoops()
            await syncAPNsTokens(force: true)
        } else {
            credentials = nil
            dashboard = Dashboard()
            syncStatus = .unpaired
            snapshotStore.clear()
            WidgetCenter.shared.reloadAllTimelines()
        }
    }

    func setLockscreenPrivacyEnabled(_ enabled: Bool) async {
        let outcome = privacyStore.saveLockscreenPrivacyWithOutcome(enabled)
        let decision = LockscreenPrivacyToggleDecision.resolve(requested: enabled, outcome: outcome)

        if decision.didRollback {
            // Total write/invalidation/fallback failure: roll back UI toggle to the real effective
            // state widgets read instead of optimistically displaying an unpersisted switch state.
            objectWillChange.send()
        }
        setLockscreenPrivacyPreferenceWithoutStoreRewrite(decision.appliedPreference)
        await refreshLiveActivityAndWidgets(allowStartingNew: false)
        await syncAPNsTokens(force: true)

        switch decision.feedback {
        case .none:
            break
        case .enforcedFailClosedWarning:
            showToast(String(
                localized: "toast.privacy_enabled_disk_warn",
                defaultValue: "已隐藏锁屏敏感正文（存储空间不足，已通过安全兜底保持隐藏）"
            ))
        case .enableFailedRolledBack:
            showToast(String(
                localized: "toast.privacy_enable_failed",
                defaultValue: "锁屏隐藏设置保存失败，请检查存储空间或权限后重试"
            ))
        case .disableFailedKeptHidden:
            showToast(String(
                localized: "toast.privacy_save_failed_hidden",
                defaultValue: "锁屏隐私设置保存失败，已保持隐藏正文以保障隐私"
            ))
        }
    }

    func unpair() async {
        stopForegroundSyncLoops()
        syncRunner.cancelInFlight()
        pendingAllowStartingLiveActivity = false
        // Capture old session metadata AND existing activity IDs synchronously BEFORE the
        // first `await` so late APNs/ActivityKit callbacks, in-flight quick-ack intents, or
        // a newly paired Hub B's Live Activity can never be interfered with by old Hub A teardown.
        let oldGen = sessionGeneration
        let oldActivityIDs = liveActivityManager.currentActivityIDs()
        let oldCreds = credentials
        let wasDemo = isDemoMode

        sessionGeneration += 1
        let plan = ScopedUnpairPlan(
            oldSessionID: oldGen,
            unpairGeneration: sessionGeneration,
            oldCredentials: oldCreds,
            wasDemoMode: wasDemo,
            oldActivityIDs: oldActivityIDs
        )

        credentials = nil
        isDemoMode = false
        highlightedDecisionId = nil
        highlightedPaneId = nil
        keychainStore.clear()
        snapshotStore.clear()
        stateEnteredStore.clear()
        autoPickCursorStore.reset()
        autoPickPoller.reset()
        dashboard = Dashboard()
        lastSyncAt = nil
        syncStatus = .unpaired
        showSettings = false
        apnsSyncManager.endLocalSession(oldSessionID: oldGen, nextValidSessionID: sessionGeneration)
        WidgetCenter.shared.reloadAllTimelines()

        let stillUnpaired = await plan.executeAsyncCleanup(
            endLocalAPNsSession: { [weak self] sid in
                await self?.apnsSyncManager.endCoordinatorSessionLocally(sessionID: sid)
            },
            endScopedActivities: { [weak self] ids in
                await self?.liveActivityManager.endActivities(ids: ids, immediate: true, notifyIfEmpty: false)
            },
            unregisterAPNs: { [weak self] sid, creds in
                guard let self else { return }
                await self.apnsSyncManager.unregisterOldHubAPNs(
                    sessionID: sid,
                    credentials: creds,
                    transport: self.hubClient
                )
            },
            revokeDevice: { [weak self] creds in
                guard let self else { return }
                try? await self.hubClient.revokeDevice(creds)
            },
            currentGeneration: { [weak self] in
                await self?.currentSessionGeneration() ?? -1
            }
        )
        if stillUnpaired {
            showToast(String(localized: "toast.unpaired", defaultValue: "已解除配对并清除本机凭证"))
        }
    }

    // MARK: - Sync & SSE

    func syncNow(
        allowStartingLiveActivity: Bool = true,
        showSyncingIndicator: Bool = false,
        followUpIfInFlight: Bool = false
    ) async {
        guard let creds = activeCredentials else { return }
        let gen = sessionGeneration
        let transport = activeTransport
        let previousDashboard: Dashboard? = (lastSyncAt != nil) ? dashboard : nil
        if allowStartingLiveActivity {
            pendingAllowStartingLiveActivity = true
        }
        if showSyncingIndicator {
            syncingIndicatorCount += 1
            isSyncing = true
        }
        defer {
            if showSyncingIndicator {
                syncingIndicatorCount = max(0, syncingIndicatorCount - 1)
                isSyncing = syncingIndicatorCount > 0
            }
        }

        await syncRunner.run(
            generation: gen,
            followUpIfInFlight: followUpIfInFlight,
            operation: {
                try await transport.fetchDashboard(creds, previous: previousDashboard)
            },
            onComplete: { [weak self] outcome in
                guard let self, gen == self.sessionGeneration else { return }
                let allowStart = self.pendingAllowStartingLiveActivity || allowStartingLiveActivity
                if !self.syncRunner.isRunning {
                    self.pendingAllowStartingLiveActivity = false
                }
                switch outcome {
                case .synced(let next):
                    let recoveredFromOffline = self.syncStatus == .offline
                    self.dashboard = next
                    self.syncStatus = .synced
                    self.lastSyncAt = Date()
                    await self.persistAndPublishSurfaces(allowStartingLiveActivity: allowStart)
                    if recoveredFromOffline && !self.isDemoMode {
                        await self.syncAPNsTokens()
                    }
                    await self.pollAutoPickReceipts(credentials: creds, generation: gen)
                case .unauthorized:
                    await self.handlePossibleUnauthorized(credentials: creds, generation: gen)
                case .offline:
                    self.syncStatus = .offline
                    await self.persistAndPublishSurfaces(allowStartingLiveActivity: false)
                case .cancelled:
                    break
                }
            }
        )
    }

    private func handlePossibleUnauthorized(credentials: HubCredentials, generation: Int) async {
        guard !isDemoMode else { return }
        // Match Android SyncPolicy: wait 3 seconds and re-verify /api/session before clearing credentials.
        try? await Task.sleep(nanoseconds: UInt64(SyncPolicy.unauthorizedRecheckDelaySeconds * 1_000_000_000))
        guard generation == sessionGeneration else { return }
        do {
            try await hubClient.verifySession(credentials)
            await syncNow(allowStartingLiveActivity: isInForeground)
        } catch let error as HubClientError where error.isUnauthorized {
            guard generation == sessionGeneration else { return }
            await unpair()
            pairingBannerMessage = String(
                localized: "pairing.session_revoked",
                defaultValue: "原设备会话已失效或已被撤销，请重新扫码或输入配对链接。"
            )
        } catch {
            if !Task.isCancelled && !HubClient.isCancellationError(error) && generation == sessionGeneration {
                syncStatus = .offline
            }
        }
    }

    private func scheduleSSESync(generation: Int) {
        guard sessionGeneration == generation, isInForeground, !isDemoMode, credentials != nil else { return }
        hasPendingSSESync = true
        guard sseSyncTask == nil else { return }

        sseSyncTask = Task { @MainActor [weak self] in
            guard let self else { return }
            defer { self.sseSyncTask = nil }
            while !Task.isCancelled && self.sessionGeneration == generation && self.hasPendingSSESync {
                try? await Task.sleep(nanoseconds: UInt64(SyncPolicy.sseSyncDebounceSeconds * 1_000_000_000))
                if Task.isCancelled || self.sessionGeneration != generation { break }
                self.hasPendingSSESync = false
                await self.syncNow(
                    allowStartingLiveActivity: true,
                    showSyncingIndicator: false,
                    followUpIfInFlight: true
                )
                if Task.isCancelled || self.sessionGeneration != generation { break }
                if self.hasPendingSSESync {
                    try? await Task.sleep(nanoseconds: UInt64(SyncPolicy.sseSyncMinCooldownSeconds * 1_000_000_000))
                }
            }
        }
    }

    private func restartForegroundSyncLoops() {
        stopForegroundSyncLoops()
        guard let creds = credentials, !isDemoMode, isInForeground else { return }
        let gen = sessionGeneration

        sseTask = Task { [weak self] in
            guard let self else { return }
            var backoff = SyncPolicy.sseReconnectBaseDelaySeconds
            while !Task.isCancelled && self.sessionGeneration == gen {
                do {
                    for try await event in self.hubClient.eventStream(creds) {
                        if Task.isCancelled || self.sessionGeneration != gen { break }
                        backoff = SyncPolicy.sseReconnectBaseDelaySeconds
                        let recoveredFromOffline = self.syncStatus == .offline
                        if event.type != "ping" || recoveredFromOffline {
                            self.scheduleSSESync(generation: gen)
                        }
                    }
                } catch let error as HubClientError where error.isUnauthorized {
                    await self.handlePossibleUnauthorized(credentials: creds, generation: gen)
                    break
                } catch {
                    if !Task.isCancelled && !HubClient.isCancellationError(error) && self.sessionGeneration == gen {
                        self.syncStatus = .offline
                        self.hubClient.rotateTransports()
                    }
                }
                if Task.isCancelled || self.sessionGeneration != gen { break }
                try? await Task.sleep(nanoseconds: UInt64(backoff * 1_000_000_000))
                backoff = min(backoff * 2, SyncPolicy.sseReconnectMaxDelaySeconds)
            }
        }

        resyncTask = Task { [weak self] in
            guard let self else { return }
            while !Task.isCancelled && self.sessionGeneration == gen {
                let interval = OverviewRecoveryPolicy.effectiveResyncInterval(
                    dashboard: self.dashboard,
                    syncStatus: self.syncStatus,
                    now: Date()
                )
                try? await Task.sleep(nanoseconds: UInt64(interval * 1_000_000_000))
                if Task.isCancelled || self.sessionGeneration != gen { break }
                await self.syncNow(allowStartingLiveActivity: true, showSyncingIndicator: false)
                if Task.isCancelled || self.sessionGeneration != gen { break }
                await self.syncAPNsTokens(respectRetryBackoff: true)
            }
        }
    }

    private func stopForegroundSyncLoops() {
        sseTask?.cancel()
        sseTask = nil
        sseSyncTask?.cancel()
        sseSyncTask = nil
        hasPendingSSESync = false
        resyncTask?.cancel()
        resyncTask = nil
    }

    // MARK: - 4 Native Decision Actions

    func acknowledgeDecision(id: String) async -> DecisionResult {
        await runDecisionAction(.acknowledge(id: id))
    }

    func chooseDecision(id: String, option: String) async -> DecisionResult {
        await runDecisionAction(.choose(id: id, option: option))
    }

    func replyToDecision(id: String, text: String) async -> DecisionResult {
        await runDecisionAction(.writeReply(id: id, text: text))
    }

    func delegateDecisionToDuomu(id: String) async -> DecisionResult {
        await runDecisionAction(.delegateToDuomu(id: id))
    }

    private func runDecisionAction(_ action: DecisionAction) async -> DecisionResult {
        guard let creds = activeCredentials else { return .sessionChanged }
        guard decisionPhases[action.id] == nil else { return .inFlight }

        let gen = sessionGeneration
        let transport = activeTransport
        decisionPhases[action.id] = .checking
        defer { decisionPhases.removeValue(forKey: action.id) }

        let isFresh = dashboard.pendingFetchedAt.map {
            Date().timeIntervalSince($0) <= CheckProtocol.freshnessWindowSeconds
        } ?? false

        let runner = CheckProtocol(
            readDecision: { id in
                try await transport.fetchDecisionDetail(creds, id: id)
            },
            refreshPending: { id in
                let pending = try await transport.fetchPending(creds)
                return pending.first(where: { $0.id == id })
            },
            postDecision: { [weak self] act in
                await self?.markDecisionSubmitting(act.id)
                try await transport.submitDecision(creds, id: act.id, choice: act.choice, reply: act.trimmedReply)
                return true
            },
            isCurrent: { [weak self] in
                await self?.isGenerationCurrent(gen) ?? false
            }
        )

        do {
            let result = try await runner.run(action: action, fresh: isFresh)
            if result.isSettled {
                // Optimistically remove settled decision then sync from Hub.
                dashboard.pending.removeAll { $0.id == action.id }
                await persistAndPublishSurfaces(allowStartingLiveActivity: isInForeground)
                await syncNow(allowStartingLiveActivity: isInForeground)
            }
            showDecisionToast(result)
            return result
        } catch let error as HubClientError where error.isUnauthorized {
            await handlePossibleUnauthorized(credentials: creds, generation: gen)
            return .sessionChanged
        } catch {
            showToast(String(localized: "decision.unverified", defaultValue: "提交状态未确认，请下拉刷新核对"))
            return .unverified
        }
    }

    private func showDecisionToast(_ result: DecisionResult) {
        let message: String? = switch result {
        case .acknowledged: String(localized: "decision.acknowledged", defaultValue: "已标记为已看")
        case .chosen: String(localized: "decision.chosen", defaultValue: "已提交选择")
        case .replied: String(localized: "decision.replied", defaultValue: "已发送回复")
        case .delegated: String(localized: "decision.delegated", defaultValue: "已交给 Duomu 处理")
        case .alreadyClosed: String(localized: "decision.already_closed", defaultValue: "这条已处理完成")
        case .changed: String(localized: "decision.changed", defaultValue: "选项已更新，请重新查看")
        case .stillOpen: String(localized: "decision.still_open", defaultValue: "尚未提交成功，请重试")
        case .unverified: String(localized: "decision.unverified", defaultValue: "状态暂未确认，请刷新查看")
        case .sessionChanged, .inFlight: nil
        }
        if let message { showToast(message) }
    }

    // MARK: - Auto-pick countdown & receipts

    /// Cancels only the Hub-side automatic execution; the decision stays open for manual choice.
    /// The Hub transaction is authoritative: 200 confirms cancellation, 409 means it already settled
    /// (we refresh and let the receipt toast report the outcome). Returns true only when the
    /// countdown was cancelled or the Hub has none to cancel, so a draft may take the card over.
    @discardableResult
    func cancelAutoPick(id: String, silentSuccess: Bool = false) async -> Bool {
        guard let creds = activeCredentials else { return false }
        guard !autoPickCancelInFlight.contains(id) else { return false }
        autoPickCancelInFlight.insert(id)
        defer { autoPickCancelInFlight.remove(id) }

        do {
            try await activeTransport.cancelAutoPick(creds, id: id)
            if let index = dashboard.pending.firstIndex(where: { $0.id == id }) {
                dashboard.pending[index].autoPick = nil
            }
            await persistAndPublishSurfaces(allowStartingLiveActivity: isInForeground)
            if !silentSuccess {
                showToast(String(localized: "autopick.cancel.done", defaultValue: "已取消代选，仍会等你手动选择"))
            }
            await syncNow(allowStartingLiveActivity: isInForeground)
            return true
        } catch let error as HubClientError where error.isConflict {
            // The timer settled first: refresh the authoritative snapshot; receipt polling toasts it.
            await syncNow(allowStartingLiveActivity: isInForeground)
            return false
        } catch let error as HubClientError where error.isNotFoundOrUnsupported {
            // Old Hub without the cancel route cannot schedule auto-pick either; just resync.
            await syncNow(allowStartingLiveActivity: isInForeground)
            return true
        } catch let error as HubClientError where error.isUnauthorized {
            await handlePossibleUnauthorized(credentials: creds, generation: sessionGeneration)
            return false
        } catch {
            showToast(String(localized: "autopick.cancel.failed", defaultValue: "取消代选失败，请检查网络后重试"))
            return false
        }
    }

    private func pollAutoPickReceipts(credentials creds: HubCredentials, generation gen: Int) async {
        guard !autoPickPollInFlight else { return }
        autoPickPollInFlight = true
        defer { autoPickPollInFlight = false }

        do {
            let receipts = try await autoPickPoller.poll(
                scope: creds.scope,
                credentials: creds,
                source: activeTransport
            )
            guard gen == sessionGeneration else { return }
            presentAutoPickReceipts(receipts)
        } catch let error as HubClientError where error.isUnauthorized {
            await handlePossibleUnauthorized(credentials: creds, generation: gen)
        } catch is CancellationError {
            return
        } catch {
            if HubClient.isCancellationError(error) || Task.isCancelled { return }
            // Cursor is only advanced after a successful page, so the next sync retries.
            // Throttle the user-visible error so a flaky endpoint cannot spam the toast.
            let now = Date()
            if now.timeIntervalSince(lastAutoPickPollErrorToastAt) > 30 {
                lastAutoPickPollErrorToastAt = now
                showToast(String(localized: "autopick.receipts.failed", defaultValue: "代选结果同步失败，将稍后重试"))
            }
        }
    }

    private func presentAutoPickReceipts(_ receipts: [AutoPickReceipt]) {
        guard !receipts.isEmpty else { return }
        if receipts.count == 1, let receipt = receipts.first {
            let choice = AutoPickToastChoice.label(receipt.choice)
            showToast(String(
                format: String(localized: "autopick.receipt.toast", defaultValue: "Duomu 已按推荐选择：%@"),
                choice
            ))
        } else {
            showToast(String(
                format: String(localized: "autopick.receipt.batch_toast", defaultValue: "Duomu 已按推荐完成 %d 项选择"),
                receipts.count
            ))
        }
    }

    // MARK: - Notifications, APNs & Live Activities

    func refreshNotificationPermissions() async {
        let settings = await UNUserNotificationCenter.current().notificationSettings()
        notificationAuthStatus = settings.authorizationStatus
        if settings.authorizationStatus == .authorized || settings.authorizationStatus == .provisional {
            if preferences.remotePushEnabled {
                UIApplication.shared.registerForRemoteNotifications()
            }
        }
    }

    func requestNotificationPermission() async {
        do {
            let granted = try await UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound, .badge])
            await refreshNotificationPermissions()
            if granted && preferences.remotePushEnabled {
                UIApplication.shared.registerForRemoteNotifications()
            }
        } catch {
            await refreshNotificationPermissions()
        }
    }

    private func requestNotificationsIfNeededAfterPairing() async {
        let settings = await UNUserNotificationCenter.current().notificationSettings()
        notificationAuthStatus = settings.authorizationStatus
        if settings.authorizationStatus == .notDetermined {
            await requestNotificationPermission()
        } else if settings.authorizationStatus == .authorized && preferences.remotePushEnabled {
            UIApplication.shared.registerForRemoteNotifications()
        }
    }

    func syncAPNsTokens(force: Bool = false, respectRetryBackoff: Bool = false) async {
        guard !isDemoMode, let creds = credentials else { return }
        let gen = sessionGeneration
        await apnsSyncManager.syncIfNeeded(
            sessionID: gen,
            credentials: creds,
            transport: hubClient,
            alertsEnabled: preferences.remotePushEnabled,
            liveActivityEnabled: preferences.liveActivityEnabled,
            liveRunningEnabled: preferences.liveRunningEnabled,
            privacyLockscreen: preferences.lockscreenPrivacyEnabled,
            force: force,
            respectRetryBackoff: respectRetryBackoff
        )
    }

    func sendTestPush() async -> APNsTestResult {
        guard let creds = activeCredentials else {
            return APNsTestResult(ok: false, detail: String(localized: "apns.test.unpaired", defaultValue: "请先配对 Hub"))
        }
        return await apnsSyncManager.sendTestPush(credentials: creds, transport: activeTransport)
    }

    func refreshLiveActivityAndWidgets(allowStartingNew: Bool = true) async {
        await persistAndPublishSurfaces(allowStartingLiveActivity: allowStartingNew)
    }

    private func persistAndPublishSurfaces(allowStartingLiveActivity: Bool) async {
        let snapshot = SharedDashboardSnapshot(
            dashboard: dashboard,
            origin: currentOrigin,
            deviceId: activeCredentials?.deviceId,
            isDemoMode: isDemoMode,
            privacyLockscreen: preferences.lockscreenPrivacyEnabled,
            liveActivityEnabled: preferences.liveActivityEnabled,
            liveRunningEnabled: preferences.liveRunningEnabled,
            syncStatus: syncStatus,
            savedAt: Date()
        )
        snapshotStore.save(snapshot)
        WidgetCenter.shared.reloadAllTimelines()

        let scope = activeCredentials?.scope ?? "demo"
        let anomalyKeys = LiveNoticePolicy.anomalyKeys(for: dashboard)
        let enteredMap = stateEnteredStore.sync(scope: scope, activeKeys: anomalyKeys, now: Date())

        await liveActivityManager.reconcile(
            dashboard: dashboard,
            origin: currentOrigin ?? "",
            deviceId: activeCredentials?.deviceId ?? "demo",
            liveEnabled: preferences.liveActivityEnabled,
            liveRunningEnabled: preferences.liveRunningEnabled,
            privacyLockscreen: preferences.lockscreenPrivacyEnabled,
            anomalyEnteredAt: enteredMap,
            allowStartingNew: allowStartingLiveActivity
        )
    }

    // MARK: - Routes, Deep Links & Web Handoff

    func handleIncomingURL(_ url: URL) {
        if let route = DuomuRoutes.parseDeepLink(url) {
            handleRoute(route)
        }
    }

    func handleRoute(_ route: String) {
        guard DuomuRoutes.isValid(route) else { return }
        if route.hasPrefix("#/d/pane/") {
            highlightedPaneId = String(route.dropFirst("#/d/pane/".count)).removingPercentEncoding
            showSettings = false
        } else if route.hasPrefix("#/d/") {
            highlightedDecisionId = String(route.dropFirst("#/d/".count))
            showSettings = false
        } else if route == DuomuRoutes.home {
            showSettings = false
        } else {
            openWebRoute(route)
        }
    }

    func openWebRoute(_ route: String = DuomuRoutes.home) {
        guard let origin = currentOrigin else { return }
        if isDemoMode {
            showToast(String(localized: "demo.web_hint", defaultValue: "演示模式为离线模拟；配对真实 Hub 后可打开完整网页终端"))
            return
        }
        if !preferences.hasShownBrowserLoginTip {
            pendingWebRouteAwaitingTip = route
            return
        }
        if let url = DuomuRoutes.webURL(origin: origin, route: route) {
            activeWebURL = url
        }
    }

    func confirmBrowserLoginTipAndOpenWeb() {
        preferences.hasShownBrowserLoginTip = true
        let route = pendingWebRouteAwaitingTip ?? DuomuRoutes.home
        pendingWebRouteAwaitingTip = nil
        if let origin = currentOrigin, let url = DuomuRoutes.webURL(origin: origin, route: route) {
            activeWebURL = url
        }
    }

    func showToast(_ message: String) {
        toastMessage = message
        toastClearTask?.cancel()
        toastClearTask = Task { [weak self] in
            try? await Task.sleep(nanoseconds: 2_600_000_000)
            if !Task.isCancelled {
                self?.toastMessage = nil
            }
        }
    }

    private func markDecisionSubmitting(_ id: String) {
        decisionPhases[id] = .submitting
    }

    private func isGenerationCurrent(_ generation: Int) -> Bool {
        sessionGeneration == generation
    }

    private func currentSessionGeneration() -> Int {
        sessionGeneration
    }

    private func setLockscreenPrivacyPreferenceWithoutStoreRewrite(_ value: Bool) {
        suppressPrivacyStoreWriteInDidSet = true
        defer { suppressPrivacyStoreWriteInDidSet = false }
        preferences.lockscreenPrivacyEnabled = value
    }

    private func persistPreferences() {
        if !suppressPrivacyStoreWriteInDidSet {
            _ = privacyStore.saveLockscreenPrivacyWithOutcome(preferences.lockscreenPrivacyEnabled)
        }
        if let data = try? JSONEncoder().encode(preferences) {
            UserDefaults.standard.set(data, forKey: Self.prefsStorageKey)
        }
    }
}
