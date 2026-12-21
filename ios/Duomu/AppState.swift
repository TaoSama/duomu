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

    let keychainStore = KeychainCredentialStore()
    let snapshotStore = SharedSnapshotStore()
    let privacyStore = SharedPrivacyStore()
    let stateEnteredStore = StateEnteredStore()
    let autoPickCursorStore = UserDefaultsAutoPickCursorStore()
    lazy var autoPickPoller = AutoPickReceiptPoller(storage: autoPickCursorStore)
    let hubClient = HubClient()
    let demoClient = DemoHubClient()
    let syncRunner = SingleFlightSyncRunner()
    private let pathMonitor = NWPathMonitor()
    private let monitorQueue = DispatchQueue(label: "site.taoai.duomu.network")

    var sseTask: Task<Void, Never>?
    var sseSyncTask: Task<Void, Never>?
    var sseProjectionTask: Task<Void, Never>?
    var streamAskTasks: [String: Task<Void, Never>] = [:]
    var streamBatch = DashboardStreamBatch()
    var streamNeedsProjection = false
    var hasLiveDashboardStream = false
    var resyncTask: Task<Void, Never>?
    private var toastClearTask: Task<Void, Never>?
    var unauthorizedRecheckTask: Task<Void, Never>?
    var sessionGeneration: Int = 0 {
        didSet {
            decisionPhases.removeAll()
            autoPickCancelInFlight.removeAll()
            pendingMutationAt = .distantPast
            lastActivitySnapshot = nil
            lastActivityAllowedStart = false
        }
    }
    var pendingMutationAt: Date = .distantPast
    var surfaceRevision = 0
    var lastActivitySnapshot: SharedDashboardSnapshot?
    var lastActivityAllowedStart = false
    var dashboardScope: DashboardSnapshotScope?
    var syncingIndicatorCount: Int = 0
    var hasPendingSSESync: Bool = false
    var isInForeground: Bool = false
    private var hasEnteredBackground: Bool = false
    var pendingAllowStartingLiveActivity: Bool = false
    private var lastNetworkPathSignature: String?
    private var suppressPrivacyStoreWriteInDidSet: Bool = false
    private var notificationObservers: [NSObjectProtocol] = []
    var autoPickPollInFlight: Bool = false
    var lastAutoPickPollErrorToastAt: Date = .distantPast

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

    var activeTransport: HubTransportProtocol {
        isDemoMode ? demoClient : hubClient
    }

    var activeCredentials: HubCredentials? {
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
            let restored = DashboardCacheRestore.restore(
                cached: snapshotStore.load(),
                targetScope: .live(stored)
            )
            self.dashboard = restored.dashboard
            self.lastSyncAt = restored.lastSyncAt
            self.dashboardScope = restored.scope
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
        sseProjectionTask?.cancel()
        for task in streamAskTasks.values { task.cancel() }
        resyncTask?.cancel()
        unauthorizedRecheckTask?.cancel()
        pathMonitor.cancel()
        for token in notificationObservers {
            NotificationCenter.default.removeObserver(token)
        }
    }

    private func wireManagers() {
        liveActivityManager.setActiveScope(
            origin: isDemoMode ? nil : credentials?.origin,
            deviceId: isDemoMode ? nil : credentials?.deviceId
        )
        liveActivityManager.onPushToStartToken = { [weak self] tokenHex in
            guard let self else { return }
            self.apnsSyncManager.updatePushToStartToken(tokenHex)
            Task { await self.syncAPNsTokens() }
        }
        liveActivityManager.onActivityUpdateToken = { [weak self] tokenHex, activityId in
            guard let self, !self.isDemoMode, self.credentials != nil else { return }
            let gen = self.sessionGeneration
            self.apnsSyncManager.updateActivityUpdateToken(tokenHex, activityId: activityId, forSessionID: gen)
            Task { await self.syncAPNsTokens(force: true, expectedGeneration: gen) }
        }
        liveActivityManager.onConfirmedNoActiveActivity = { [weak self] in
            guard let self, !self.isDemoMode, self.credentials != nil else { return }
            let gen = self.sessionGeneration
            self.apnsSyncManager.markNoActiveLiveActivity(forSessionID: gen)
            Task { await self.syncAPNsTokens(expectedGeneration: gen) }
        }
        liveActivityManager.startObservingTokens()
    }

    private func wireAppDelegateBridge() {
        let bridge = AppDelegateBridge.shared
        bridge.installRemoteRefreshHandler { [weak self] budget in
            guard let self else { return .noData }
            return await self.performRemoteNotificationRefresh(budget: budget)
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
            let restored = DashboardCacheRestore.restore(
                cached: snapshotStore.load(),
                targetScope: .live(stored)
            )
            dashboard = restored.dashboard
            lastSyncAt = restored.lastSyncAt
            dashboardScope = restored.scope
            liveActivityManager.setActiveScope(origin: stored.origin, deviceId: stored.deviceId)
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
            lastActivityAllowedStart = false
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
        let outcome = await syncNow(
            allowStartingLiveActivity: false,
            showSyncingIndicator: false,
            followUpIfInFlight: true,
            timeoutSeconds: 20,
            runOptionalPostSync: false
        )
        if case .synced = outcome {
            if !isDemoMode && credentials != nil {
                Task { @MainActor [weak self] in
                    await self?.syncAPNsTokens(respectRetryBackoff: true)
                }
            }
            return true
        }
        return false
    }

    func performRemoteNotificationRefresh(
        budget: SilentPushRefreshBudget = SilentPushRefreshBudget()
    ) async -> UIBackgroundFetchResult {
        guard isAuthenticated else { return .noData }
        let remaining = budget.remainingSeconds()
        guard remaining > 0 else { return .failed }
        let outcome = await syncNow(
            allowStartingLiveActivity: false,
            showSyncingIndicator: false,
            followUpIfInFlight: true,
            timeoutSeconds: remaining,
            runOptionalPostSync: false
        )
        if case .synced = outcome {
            return .newData
        }
        return .failed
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

    func setLockscreenPrivacyPreferenceWithoutStoreRewrite(_ value: Bool) {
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
