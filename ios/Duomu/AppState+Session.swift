import Foundation
import OSLog
import SwiftUI
import Network
import UIKit
import UserNotifications
import WidgetKit
import DuomuCore

extension AppState {
    // MARK: - Pairing, Demo Mode & Unpair

    func pair(origin: String, code: String, deviceName: String) async throws {
        let creds = try await hubClient.pair(origin: origin, code: code, deviceName: deviceName)
        try keychainStore.save(creds)
        stopForegroundSyncLoops()
        unauthorizedRecheckTask?.cancel()
        unauthorizedRecheckTask = nil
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
        dashboardScope = nil
        liveActivityManager.setActiveScope(origin: creds.origin, deviceId: creds.deviceId)

        await apnsSyncManager.activateSession(sessionGeneration)
        await requestNotificationsIfNeededAfterPairing()
        await syncNow(allowStartingLiveActivity: true, showSyncingIndicator: true)
        restartForegroundSyncLoops()
        await syncAPNsTokens(force: true)
        showToast(String(localized: "toast.paired", defaultValue: "已完成 Hub 配对"))
    }

    func enterDemoMode() async {
        stopForegroundSyncLoops()
        unauthorizedRecheckTask?.cancel()
        unauthorizedRecheckTask = nil
        syncRunner.cancelInFlight()
        pendingAllowStartingLiveActivity = false
        sessionGeneration += 1
        isDemoMode = true
        dashboard = Dashboard()
        lastSyncAt = nil
        dashboardScope = nil
        liveActivityManager.setActiveScope(origin: nil, deviceId: nil)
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
        unauthorizedRecheckTask?.cancel()
        unauthorizedRecheckTask = nil
        syncRunner.cancelInFlight()
        pendingAllowStartingLiveActivity = false
        sessionGeneration += 1
        let generation = sessionGeneration
        credentials = nil
        isDemoMode = false
        highlightedDecisionId = nil
        highlightedPaneId = nil
        dashboard = Dashboard()
        lastSyncAt = nil
        dashboardScope = nil
        syncStatus = .connecting
        await liveActivityManager.endAll(immediate: true)
        guard generation == sessionGeneration else { return }
        if let stored = keychainStore.load() {
            credentials = stored
            let cached = await snapshotStore.loadForApp()
            guard generation == sessionGeneration else { return }
            let restored = DashboardCacheRestore.restore(cached: cached, targetScope: .live(stored))
            dashboard = restored.dashboard
            lastSyncAt = restored.lastSyncAt
            dashboardScope = restored.scope
            syncStatus = .connecting
            liveActivityManager.setActiveScope(origin: stored.origin, deviceId: stored.deviceId)
            await apnsSyncManager.activateSession(generation)
            guard generation == sessionGeneration else { return }
            await syncNow(allowStartingLiveActivity: true, showSyncingIndicator: true, followUpIfInFlight: true)
            guard generation == sessionGeneration else { return }
            restartForegroundSyncLoops()
            await syncAPNsTokens(force: true)
        } else {
            credentials = nil
            dashboard = Dashboard()
            lastSyncAt = nil
            dashboardScope = nil
            syncStatus = .unpaired
            liveActivityManager.setActiveScope(origin: nil, deviceId: nil)
            await snapshotStore.clearForApp()
            if generation == sessionGeneration {
                WidgetCenter.shared.reloadAllTimelines()
            }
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
        unauthorizedRecheckTask?.cancel()
        unauthorizedRecheckTask = nil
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
        stateEnteredStore.clear()
        autoPickCursorStore.reset()
        autoPickPoller.reset()
        dashboard = Dashboard()
        lastSyncAt = nil
        dashboardScope = nil
        syncStatus = .unpaired
        showSettings = false
        liveActivityManager.setActiveScope(origin: nil, deviceId: nil)
        apnsSyncManager.endLocalSession(oldSessionID: oldGen, nextValidSessionID: sessionGeneration)
        await snapshotStore.clearForApp()
        if plan.unpairGeneration == sessionGeneration {
            WidgetCenter.shared.reloadAllTimelines()
        }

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

    func syncAPNsTokens(
        force: Bool = false,
        respectRetryBackoff: Bool = false,
        expectedGeneration: Int? = nil
    ) async {
        if let expectedGeneration, expectedGeneration != sessionGeneration { return }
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
        await persistAndPublishSurfaces(
            allowStartingLiveActivity: allowStartingNew,
            forceActivityReconcile: true
        )
    }

    func persistAndPublishSurfaces(
        allowStartingLiveActivity: Bool,
        forceActivityReconcile: Bool = false
    ) async {
        let generation = sessionGeneration
        surfaceRevision += 1
        let revision = surfaceRevision
        let scope = activeCredentials?.scope ?? "demo"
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
        let publication = await snapshotStore.publishForApp(snapshot)
        guard generation == sessionGeneration else { return }
        switch publication {
        case .saved(reloadWidgets: true):
            WidgetCenter.shared.reloadAllTimelines()
        case .failed:
            Logger(subsystem: Bundle.main.bundleIdentifier ?? "Duomu", category: "SharedSurfaces")
                .error("Could not publish the shared dashboard snapshot")
        default:
            break
        }
        guard revision == surfaceRevision, !Task.isCancelled else { return }
        // Periodic reconciliation still advances expiry and lifetime even if the
        // dashboard has been quiet. A foreground start or change can run immediately.
        let canStart = allowStartingLiveActivity && (isInForeground || isDemoMode)
        let lastActivitySnapshot = self.lastActivitySnapshot
        let sinceReconcile = snapshot.savedAt.timeIntervalSince(lastActivitySnapshot?.savedAt ?? .distantPast)
        let due = forceActivityReconcile || (canStart && !lastActivityAllowedStart) ||
            sinceReconcile < 0 || sinceReconcile >= SyncPolicy.idleResyncIntervalSeconds
        let anomalyKeys = await Task.detached(priority: .utility) { () -> Set<String>? in
            if !due, let lastActivitySnapshot, snapshot.hasSameSurfaceContent(as: lastActivitySnapshot) {
                return nil
            }
            return LiveNoticePolicy.anomalyKeys(for: snapshot.dashboard)
        }.value
        guard let anomalyKeys, generation == sessionGeneration, revision == surfaceRevision,
              !Task.isCancelled else { return }
        let enteredMap = stateEnteredStore.sync(scope: scope, activeKeys: anomalyKeys, now: Date())

        let canStartNow = canStart && (isInForeground || isDemoMode)
        self.lastActivitySnapshot = nil
        await liveActivityManager.reconcile(
            dashboard: snapshot.dashboard,
            origin: snapshot.origin ?? "",
            deviceId: snapshot.deviceId ?? "demo",
            liveEnabled: snapshot.liveActivityEnabled,
            liveRunningEnabled: snapshot.liveRunningEnabled,
            privacyLockscreen: snapshot.privacyLockscreen,
            anomalyEnteredAt: enteredMap,
            allowStartingNew: canStartNow
        )
        if generation == sessionGeneration, revision == surfaceRevision, !Task.isCancelled {
            self.lastActivitySnapshot = snapshot
            lastActivityAllowedStart = canStartNow && (isInForeground || isDemoMode)
        }
    }
}
