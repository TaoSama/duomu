import Foundation

/// Records which independent Hub feeds succeeded during a dashboard sync attempt.
public struct DashboardFeedSelection: Equatable, Sendable {
    public let hasSuper: Bool
    public let hasState: Bool
    public let hasTasks: Bool
    public let hasCompleted: Bool
    public let hasInbox: Bool
    public let hasTimers: Bool

    public init(
        hasSuper: Bool = false,
        hasState: Bool = false,
        hasTasks: Bool = false,
        hasCompleted: Bool = false,
        hasInbox: Bool = false,
        hasTimers: Bool = false
    ) {
        self.hasSuper = hasSuper
        self.hasState = hasState
        self.hasTasks = hasTasks
        self.hasCompleted = hasCompleted
        self.hasInbox = hasInbox
        self.hasTimers = hasTimers
    }

    public var hasAnyFeed: Bool {
        hasSuper || hasState || hasTasks || hasCompleted || hasInbox || hasTimers
    }

    public var hasAnyCoreFeed: Bool {
        hasSuper || hasState || hasTasks
    }
}

public struct DashboardSnapshotScope: Equatable, Sendable {
    public let origin: String
    public let deviceId: String
    public let isDemoMode: Bool

    public init(origin: String, deviceId: String, isDemoMode: Bool) {
        self.origin = origin.trimmingCharacters(in: .whitespacesAndNewlines)
        self.deviceId = deviceId.trimmingCharacters(in: .whitespacesAndNewlines)
        self.isDemoMode = isDemoMode
    }

    public static func live(_ credentials: HubCredentials) -> DashboardSnapshotScope {
        DashboardSnapshotScope(
            origin: credentials.origin,
            deviceId: credentials.deviceId,
            isDemoMode: false
        )
    }

    public static let demo = DashboardSnapshotScope(
        origin: DemoHubClient.demoOrigin,
        deviceId: DemoHubClient.demoCredentials.deviceId,
        isDemoMode: true
    )
}

public struct DashboardFetchResult: Equatable, Sendable {
    public let dashboard: Dashboard
    public let selection: DashboardFeedSelection

    public init(dashboard: Dashboard, selection: DashboardFeedSelection) {
        self.dashboard = dashboard
        self.selection = selection
    }
}

public struct RestoredDashboardState: Equatable, Sendable {
    public let dashboard: Dashboard
    public let lastSyncAt: Date?
    public let scope: DashboardSnapshotScope?

    public init(dashboard: Dashboard, lastSyncAt: Date?, scope: DashboardSnapshotScope?) {
        self.dashboard = dashboard
        self.lastSyncAt = lastSyncAt
        self.scope = scope
    }
}

public enum DashboardCacheRestore {
    /// Restores a cached dashboard snapshot only when origin, deviceId, and demo-mode flags
    /// all match `targetScope`. Otherwise returns an empty state so demo or previous-device
    /// slices can never leak into a newly active Hub session.
    public static func restore(
        cached: SharedDashboardSnapshot?,
        targetScope: DashboardSnapshotScope
    ) -> RestoredDashboardState {
        guard let cached, cached.matchesScope(targetScope) else {
            return RestoredDashboardState(dashboard: Dashboard(), lastSyncAt: nil, scope: nil)
        }
        return RestoredDashboardState(
            dashboard: cached.dashboard,
            lastSyncAt: cached.savedAt,
            scope: targetScope
        )
    }
}

/// Preserves previously fetched healthy slices when an individual Hub feed fails or times out,
/// preventing transient errors on `/api/state`, `/api/super/memory`, `/api/super/tasks/completed`,
/// `/api/inbox`, or `/api/super/timers` from wiping Live Activity counts to zero or falsifying
/// freshness timestamps.
public enum DashboardFeedMerger {
    /// Merges partial feed updates ONLY when `previousScope == targetScope`. Any scope mismatch
    /// (for example demo -> real Hub, or repaired device ID) discards `previous` completely.
    public static func mergeScoped(
        previous: Dashboard?,
        previousScope: DashboardSnapshotScope?,
        fetched: Dashboard,
        targetScope: DashboardSnapshotScope,
        selection: DashboardFeedSelection
    ) -> Dashboard {
        guard let previous, previousScope == targetScope else {
            return fetched
        }
        return merge(previous: previous, fetched: fetched, selection: selection)
    }

    /// Rejects core slices produced before the current dashboard or a confirmed
    /// local decision mutation. REST and SSE can complete in either order.
    public static func mergeCurrentCore(
        previous: Dashboard,
        fetched: Dashboard,
        selection: DashboardFeedSelection,
        pendingMutationAt: Date
    ) -> Dashboard {
        let pendingFloor = max(previous.pendingFetchedAt ?? .distantPast, pendingMutationAt)
        let stateFloor = previous.stateFetchedAt ?? .distantPast
        let acceptsState = selection.hasState && (fetched.stateFetchedAt ?? .distantPast) >= stateFloor
        var merged = merge(
            previous: previous,
            fetched: fetched,
            selection: DashboardFeedSelection(
                hasSuper: selection.hasSuper && (fetched.pendingFetchedAt ?? .distantPast) >= pendingFloor,
                hasState: acceptsState,
                hasTasks: selection.hasTasks,
                hasCompleted: selection.hasCompleted,
                hasInbox: selection.hasInbox,
                hasTimers: selection.hasTimers
            )
        )
        if selection.hasState {
            // A slower response may still provide details for the same dialog.
            keepAskDetails(in: &merged.blocked, from: acceptsState ? previous.blocked : fetched.blocked)
        }
        return merged
    }

    static func keepAskDetails(in panes: inout [BlockedPane], from previous: [BlockedPane]) {
        guard !panes.isEmpty, !previous.isEmpty else { return }
        let byID = Dictionary(previous.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
        for index in panes.indices {
            let pane = panes[index]
            guard let old = byID[pane.id], samePaneOccurrence(pane, old),
                  pane.sig.isEmpty || old.sig == pane.sig else { continue }
            fillAskDetails(in: &panes[index], from: old)
        }
    }

    public static func streamAskTargets(previous: Dashboard, current: Dashboard) -> [BlockedPane] {
        let previousPanes = previous.activeBlocked.prefix(SyncPolicy.dashboardAskDetailLimit)
        let byID = Dictionary(previousPanes.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
        return Array(current.activeBlocked.prefix(SyncPolicy.dashboardAskDetailLimit)).filter { pane in
            guard pane.summary.isEmpty else { return false }
            guard let old = byID[pane.id] else { return true }
            return !samePaneOccurrence(pane, old) || pane.sig != old.sig
        }
    }

    @discardableResult
    public static func applyStreamAskDetails(
        _ details: BlockedPane,
        requested: BlockedPane,
        to dashboard: inout Dashboard
    ) -> Bool {
        guard let index = dashboard.blocked.firstIndex(where: { $0.id == requested.id && !$0.archived }) else {
            return false
        }
        let current = dashboard.blocked[index]
        guard samePaneOccurrence(current, requested),
              current.sig == requested.sig || (requested.sig.isEmpty && current.sig == details.sig) else {
            return false
        }
        fillAskDetails(in: &dashboard.blocked[index], from: details)
        return dashboard.blocked[index] != current
    }

    private static func samePaneOccurrence(_ pane: BlockedPane, _ other: BlockedPane) -> Bool {
        pane.id == other.id && pane.machineId == other.machineId && pane.at == other.at
    }

    private static func fillAskDetails(in pane: inout BlockedPane, from details: BlockedPane) {
        if pane.sig.isEmpty { pane.sig = details.sig }
        if pane.summary.isEmpty { pane.summary = details.summary }
        if pane.title.isEmpty { pane.title = details.title }
    }

    public static func merge(
        previous: Dashboard?,
        fetched: Dashboard,
        selection: DashboardFeedSelection
    ) -> Dashboard {
        guard let previous else { return fetched }
        return Dashboard(
            pending: selection.hasSuper ? fetched.pending : previous.pending,
            otherPending: selection.hasSuper ? fetched.otherPending : previous.otherPending,
            blocked: selection.hasState ? fetched.blocked : previous.blocked,
            tasks: selection.hasTasks ? fetched.tasks : previous.tasks,
            openTaskCount: selection.hasTasks ? fetched.openTaskCount : previous.openTaskCount,
            leaders: selection.hasSuper ? fetched.leaders : previous.leaders,
            inbox: selection.hasInbox ? fetched.inbox : previous.inbox,
            completed: selection.hasCompleted ? fetched.completed : previous.completed,
            nodes: selection.hasState ? fetched.nodes : previous.nodes,
            timers: selection.hasTimers ? fetched.timers : previous.timers,
            inboxChannels: selection.hasInbox ? fetched.inboxChannels : previous.inboxChannels,
            workbenchEnabled: selection.hasSuper ? fetched.workbenchEnabled : previous.workbenchEnabled,
            stateAvailable: selection.hasState ? fetched.stateAvailable : previous.stateAvailable,
            pendingFetchedAt: selection.hasSuper ? fetched.pendingFetchedAt : previous.pendingFetchedAt,
            stateFetchedAt: selection.hasState ? fetched.stateFetchedAt : previous.stateFetchedAt,
            tasksFetchedAt: selection.hasTasks ? fetched.tasksFetchedAt : previous.tasksFetchedAt,
            inboxFetchedAt: selection.hasInbox ? fetched.inboxFetchedAt : previous.inboxFetchedAt,
            completedFetchedAt: selection.hasCompleted ? fetched.completedFetchedAt : previous.completedFetchedAt,
            timersFetchedAt: selection.hasTimers ? fetched.timersFetchedAt : previous.timersFetchedAt
        )
    }
}

/// Determines when overview recovery should accelerate resync cadence, mirroring Android's
/// 3-minute `OVERVIEW_STALE_REFRESH_AGE` recovery policy.
public enum OverviewRecoveryPolicy {
    public static let staleFeedAgeSeconds: TimeInterval = 3 * 60

    public static func needsRecovery(
        dashboard: Dashboard,
        syncStatus: SyncStatus,
        now: Date = Date()
    ) -> Bool {
        if syncStatus == .offline {
            return true
        }
        let coreTimestamps: [Date?] = [
            dashboard.pendingFetchedAt,
            dashboard.stateFetchedAt,
            dashboard.tasksFetchedAt,
            dashboard.completedFetchedAt
        ]
        return coreTimestamps.contains { ts in
            guard let ts else { return true }
            return now.timeIntervalSince(ts) >= staleFeedAgeSeconds
        }
    }

    public static func effectiveResyncInterval(
        dashboard: Dashboard,
        syncStatus: SyncStatus,
        now: Date = Date(),
        hasLiveDashboardStream: Bool = false
    ) -> TimeInterval {
        if !hasLiveDashboardStream && dashboard.attentionCount > 0 {
            return SyncPolicy.activeResyncIntervalSeconds
        }
        if needsRecovery(dashboard: dashboard, syncStatus: syncStatus, now: now) {
            return SyncPolicy.recoveryResyncIntervalSeconds
        }
        return SyncPolicy.idleResyncIntervalSeconds
    }
}
