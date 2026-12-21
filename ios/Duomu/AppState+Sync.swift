import Foundation
import SwiftUI
import Network
import UIKit
import UserNotifications
import WidgetKit
import DuomuCore

extension AppState {
    // MARK: - Sync & SSE

    @discardableResult
    func syncNow(
        allowStartingLiveActivity: Bool = true,
        showSyncingIndicator: Bool = false,
        followUpIfInFlight: Bool = false,
        timeoutSeconds: TimeInterval? = nil,
        runOptionalPostSync: Bool = true
    ) async -> DashboardSyncOutcome {
        guard let creds = activeCredentials else { return .cancelled }
        let gen = sessionGeneration
        let transport = activeTransport
        let targetScope: DashboardSnapshotScope = isDemoMode ? .demo : .live(creds)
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

        return await syncRunner.run(
            generation: gen,
            followUpIfInFlight: followUpIfInFlight,
            timeoutSeconds: timeoutSeconds,
            operation: { [weak self, snapshotStore] in
                let fetched = try await transport.fetchDashboardWithSelection(creds)
                let persisted = await snapshotStore.loadForApp()
                return await MainActor.run { [weak self] in
                    guard let self, self.sessionGeneration == gen else {
                        return fetched.dashboard
                    }
                    let usePersisted = persisted.map {
                        $0.matchesScope(targetScope) &&
                            $0.savedAt >= Date(timeIntervalSince1970: floor((self.lastSyncAt ?? .distantPast).timeIntervalSince1970))
                    } ?? false
                    let merged = DashboardFeedMerger.mergeScoped(
                        previous: usePersisted ? persisted?.dashboard : self.lastSyncAt.map { _ in self.dashboard },
                        previousScope: usePersisted ? targetScope : self.dashboardScope,
                        fetched: fetched.dashboard,
                        targetScope: targetScope,
                        selection: fetched.selection
                    )
                    return self.mergingCurrentCore(merged, scope: targetScope)
                }
            },
            onComplete: { [weak self] outcome in
                guard let self, gen == self.sessionGeneration else { return }
                let allowStart = (self.isInForeground || self.isDemoMode) &&
                    (self.pendingAllowStartingLiveActivity || allowStartingLiveActivity)
                self.pendingAllowStartingLiveActivity = false
                switch outcome {
                case .synced(let next):
                    let recoveredFromOffline = self.syncStatus == .offline
                    let current = self.mergingCurrentCore(next, scope: targetScope)
                    if current != self.dashboard { self.dashboard = current }
                    self.dashboardScope = targetScope
                    self.syncStatus = .synced
                    self.lastSyncAt = Date()
                    await self.persistAndPublishSurfaces(allowStartingLiveActivity: allowStart)
                    let retryAPNs = recoveredFromOffline && !self.isDemoMode
                    if runOptionalPostSync || retryAPNs, !Task.isCancelled, gen == self.sessionGeneration {
                        // Run optional post-sync work outside the runner's core publish path so
                        // silent-push background wakeups and single-flight handoffs never stall
                        // on receipt polling or APNs token re-registration.
                        Task { @MainActor [weak self] in
                            guard let self, gen == self.sessionGeneration else { return }
                            if retryAPNs {
                                await self.syncAPNsTokens(respectRetryBackoff: !runOptionalPostSync)
                            }
                            if runOptionalPostSync, gen == self.sessionGeneration {
                                await self.pollAutoPickReceipts(credentials: creds, generation: gen)
                            }
                        }
                    }
                case .unauthorized:
                    self.scheduleUnauthorizedRecheck(credentials: creds, generation: gen)
                case .offline:
                    if self.syncStatus != .offline {
                        self.syncStatus = .offline
                        await self.persistAndPublishSurfaces(allowStartingLiveActivity: false)
                    }
                case .cancelled:
                    break
                }
            }
        )
    }

    private func mergingCurrentCore(_ fetched: Dashboard, scope: DashboardSnapshotScope) -> Dashboard {
        guard dashboardScope == scope else { return fetched }
        return DashboardFeedMerger.mergeCurrentCore(
            previous: dashboard,
            fetched: fetched,
            selection: DashboardFeedSelection(
                hasSuper: true, hasState: true, hasTasks: true, hasCompleted: true, hasInbox: true, hasTimers: true
            ),
            pendingMutationAt: pendingMutationAt
        )
    }

    private func scheduleUnauthorizedRecheck(credentials: HubCredentials, generation: Int) {
        guard !isDemoMode, generation == sessionGeneration else { return }
        guard unauthorizedRecheckTask == nil else { return }
        unauthorizedRecheckTask = Task { @MainActor [weak self] in
            guard let self else { return }
            defer {
                if generation == self.sessionGeneration {
                    self.unauthorizedRecheckTask = nil
                }
            }
            await self.handlePossibleUnauthorized(credentials: credentials, generation: generation)
        }
    }

    func handlePossibleUnauthorized(credentials: HubCredentials, generation: Int) async {
        guard !isDemoMode else { return }
        // Match Android SyncPolicy: wait 3 seconds and re-verify /api/session before clearing credentials.
        try? await Task.sleep(nanoseconds: UInt64(SyncPolicy.unauthorizedRecheckDelaySeconds * 1_000_000_000))
        guard generation == sessionGeneration else { return }
        do {
            try await hubClient.verifySession(credentials)
            guard !Task.isCancelled, generation == sessionGeneration else { return }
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
            defer {
                if !Task.isCancelled {
                    self.sseSyncTask = nil
                }
            }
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

    private func enqueueDashboardFrame(_ event: HubSSEEvent, credentials: HubCredentials, generation: Int) {
        streamBatch.receive(event)
        streamNeedsProjection = true
        guard sseProjectionTask == nil else { return }

        sseProjectionTask = Task { @MainActor [weak self] in
            guard let self else { return }
            defer {
                if !Task.isCancelled { self.sseProjectionTask = nil }
            }
            let scope = DashboardSnapshotScope.live(credentials)
            while self.streamNeedsProjection {
                do {
                    try await Task.sleep(for: .seconds(SyncPolicy.sseSyncDebounceSeconds))
                } catch {
                    return
                }
                guard !Task.isCancelled, generation == self.sessionGeneration else { return }
                self.streamNeedsProjection = false
                let batch = self.streamBatch
                let previous = self.dashboardScope == scope ? self.dashboard : Dashboard()
                let result = await Task.detached(priority: .utility) {
                    batch.project(over: previous)
                }.value
                guard !Task.isCancelled, generation == self.sessionGeneration else { return }

                guard let result else {
                    self.hasLiveDashboardStream = false
                    self.scheduleSSESync(generation: generation)
                    continue
                }
                self.hasLiveDashboardStream = batch.hasBothFeeds
                let baseline = self.dashboardScope == scope ? self.dashboard : Dashboard()
                let next = DashboardFeedMerger.mergeCurrentCore(
                    previous: baseline,
                    fetched: result.dashboard,
                    selection: result.selection,
                    pendingMutationAt: self.pendingMutationAt
                )
                if next != baseline {
                    let autoPicks = baseline.allPending.filter { $0.autoPick != nil }.map(\.id)
                    let nextAutoPicks = Set(next.allPending.filter { $0.autoPick != nil }.map(\.id))
                    self.dashboard = next
                    self.dashboardScope = scope
                    self.lastSyncAt = Date()
                    self.refreshStreamAskDetails(
                        previous: baseline, current: next, credentials: credentials, generation: generation
                    )
                    if !nextAutoPicks.isSuperset(of: autoPicks) {
                        Task { @MainActor [weak self] in
                            guard let self, generation == self.sessionGeneration else { return }
                            await self.pollAutoPickReceipts(credentials: credentials, generation: generation)
                        }
                    }
                    await self.persistAndPublishSurfaces(allowStartingLiveActivity: true)
                }
            }
        }
    }

    private func resetDashboardStream() {
        sseProjectionTask?.cancel()
        sseProjectionTask = nil
        for task in streamAskTasks.values { task.cancel() }
        streamAskTasks.removeAll()
        streamBatch = DashboardStreamBatch()
        streamNeedsProjection = false
        hasLiveDashboardStream = false
    }

    private func refreshStreamAskDetails(
        previous: Dashboard, current: Dashboard, credentials: HubCredentials, generation: Int
    ) {
        let eligibleIDs = Set(current.activeBlocked.prefix(SyncPolicy.dashboardAskDetailLimit).map(\.id))
        for id in streamAskTasks.keys where !eligibleIDs.contains(id) {
            streamAskTasks.removeValue(forKey: id)?.cancel()
        }
        let scope = DashboardSnapshotScope.live(credentials)
        for pane in DashboardFeedMerger.streamAskTargets(previous: previous, current: current) {
            streamAskTasks.removeValue(forKey: pane.id)?.cancel()
            streamAskTasks[pane.id] = Task { @MainActor [weak self] in
                guard let self else { return }
                defer {
                    if !Task.isCancelled { self.streamAskTasks.removeValue(forKey: pane.id) }
                }
                do {
                    guard let details = try await self.hubClient.fetchAskDetails(credentials, for: pane),
                          !Task.isCancelled, generation == self.sessionGeneration,
                          self.dashboardScope == scope, self.isInForeground else { return }
                    var next = self.dashboard
                    guard DashboardFeedMerger.applyStreamAskDetails(details, requested: pane, to: &next) else { return }
                    self.dashboard = next
                    await self.persistAndPublishSurfaces(allowStartingLiveActivity: true)
                } catch let error as HubClientError where error.isUnauthorized {
                    if !Task.isCancelled {
                        self.scheduleUnauthorizedRecheck(credentials: credentials, generation: generation)
                    }
                } catch {
                    // Cancelled or unavailable details are recovered by a later dashboard refresh.
                    return
                }
            }
        }
    }

    func restartForegroundSyncLoops() {
        stopForegroundSyncLoops()
        guard let creds = credentials, !isDemoMode, isInForeground else { return }
        let gen = sessionGeneration

        sseTask = Task { [weak self] in
            guard let self else { return }
            var backoff = SyncPolicy.sseReconnectBaseDelaySeconds
            while !Task.isCancelled && self.sessionGeneration == gen {
                var versions: [String: String] = [:]
                do {
                    for try await event in self.hubClient.eventStream(creds) {
                        if Task.isCancelled || self.sessionGeneration != gen { break }
                        backoff = SyncPolicy.sseReconnectBaseDelaySeconds
                        switch event.type {
                        case "super", "state":
                            self.enqueueDashboardFrame(event, credentials: creds, generation: gen)
                        case "tasks-version", "timers-version", "session-lifecycle":
                            if let previous = versions.updateValue(event.rawData, forKey: event.type),
                               previous != event.rawData {
                                self.scheduleSSESync(generation: gen)
                            }
                        default:
                            break
                        }
                        if self.syncStatus == .offline { self.scheduleSSESync(generation: gen) }
                    }
                } catch let error as HubClientError where error.isUnauthorized {
                    guard !Task.isCancelled, self.sessionGeneration == gen else { break }
                    self.resetDashboardStream()
                    await self.handlePossibleUnauthorized(credentials: creds, generation: gen)
                    break
                } catch {
                    if !Task.isCancelled && !HubClient.isCancellationError(error) && self.sessionGeneration == gen {
                        let wasOffline = self.syncStatus == .offline
                        self.syncStatus = .offline
                        self.hubClient.rotateTransports()
                        if !wasOffline {
                            self.scheduleSSESync(generation: gen)
                            await self.persistAndPublishSurfaces(allowStartingLiveActivity: false)
                        }
                    }
                }
                if Task.isCancelled || self.sessionGeneration != gen { break }
                if self.hasLiveDashboardStream && self.syncStatus != .offline {
                    self.scheduleSSESync(generation: gen)
                }
                self.resetDashboardStream()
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
                    now: Date(),
                    hasLiveDashboardStream: self.hasLiveDashboardStream
                )
                try? await Task.sleep(nanoseconds: UInt64(interval * 1_000_000_000))
                if Task.isCancelled || self.sessionGeneration != gen { break }
                await self.syncNow(allowStartingLiveActivity: true, showSyncingIndicator: false)
                if Task.isCancelled || self.sessionGeneration != gen { break }
                await self.syncAPNsTokens(respectRetryBackoff: true)
            }
        }
    }

    func stopForegroundSyncLoops() {
        sseTask?.cancel()
        sseTask = nil
        sseSyncTask?.cancel()
        sseSyncTask = nil
        hasPendingSSESync = false
        resetDashboardStream()
        resyncTask?.cancel()
        resyncTask = nil
    }
}
