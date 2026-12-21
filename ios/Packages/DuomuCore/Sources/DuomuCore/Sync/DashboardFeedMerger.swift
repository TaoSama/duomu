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

/// Preserves previously fetched healthy slices when an individual Hub feed fails or times out,
/// preventing transient errors on `/api/state`, `/api/super/memory`, `/api/super/tasks/completed`,
/// `/api/inbox`, or `/api/super/timers` from wiping Live Activity counts to zero or falsifying
/// freshness timestamps.
public enum DashboardFeedMerger {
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
        now: Date = Date()
    ) -> TimeInterval {
        if dashboard.attentionCount > 0 {
            return SyncPolicy.activeResyncIntervalSeconds
        }
        if needsRecovery(dashboard: dashboard, syncStatus: syncStatus, now: now) {
            return SyncPolicy.recoveryResyncIntervalSeconds
        }
        return SyncPolicy.idleResyncIntervalSeconds
    }
}
