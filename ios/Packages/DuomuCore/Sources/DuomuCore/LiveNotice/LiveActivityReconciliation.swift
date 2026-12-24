import Foundation

/// Platform-independent ActivityKit lifecycle state mirror for pure reconciliation planning and tests.
public enum LiveActivityLifecycleState: String, Codable, Equatable, Sendable {
    case active
    case stale
    case pending
    case ended
    case dismissed

    public var isAlive: Bool {
        switch self {
        case .active, .stale, .pending:
            return true
        case .ended, .dismissed:
            return false
        }
    }
}

/// Snapshot of an ActivityKit Live Activity inspected during reconciliation.
public struct LiveActivitySnapshot: Equatable, Sendable {
    public let id: String
    public let hubOrigin: String?
    public let deviceId: String?
    public let state: LiveActivityLifecycleState
    public let hasPushToken: Bool
    public let pushTokenHex: String?

    public init(
        id: String,
        hubOrigin: String? = nil,
        deviceId: String? = nil,
        state: LiveActivityLifecycleState,
        hasPushToken: Bool = false,
        pushTokenHex: String? = nil
    ) {
        let cleanToken = pushTokenHex?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let normalizedToken = (cleanToken?.isEmpty == true) ? nil : cleanToken
        self.id = id
        self.hubOrigin = hubOrigin
        self.deviceId = deviceId
        self.state = state
        self.pushTokenHex = normalizedToken
        self.hasPushToken = hasPushToken || (normalizedToken != nil)
    }
}

public struct LiveActivityScope: Equatable, Sendable {
    public let origin: String
    public let deviceId: String

    public init(origin: String, deviceId: String) {
        self.origin = origin.trimmingCharacters(in: .whitespacesAndNewlines)
        self.deviceId = deviceId.trimmingCharacters(in: .whitespacesAndNewlines)
    }
}

public enum LiveActivityStartOutcome: Equatable, Sendable {
    case startedWithPushToken(activityId: String, initialTokenHex: String?)
    case startedLocalOnly(activityId: String)
    case failed
}

public enum LiveActivityTokenDirective: Equatable, Sendable {
    case register(activityId: String, tokenHex: String)
    case clearOnHub
    case noChange
}

/// Scope-guarded token handoff coordinator for Duomu Live Activities.
///
/// Guarantees:
/// - Only the authoritative primary activity matching the active Hub `(origin, deviceId)` scope
///   can publish its `activity_update_token` to Hub. Explicit old-Hub orphans and duplicates
///   can never overwrite Hub's registered update token.
/// - After ending orphans/duplicates while retaining a primary activity, re-publishes the kept
///   primary's push token so Hub converges even if the token did not rotate.
/// - Whenever zero push-capable primary activity remains (idle withdrawal, failed `.startNew` or
///   `.recreate`, or `.startedLocalOnly` fallback with `pushType: nil`), emits `.clearOnHub` so
///   Hub clears any dead `activity_update_token` and falls back to Push-to-Start cleanly.
public struct LiveActivityTokenHandoff: Equatable, Sendable {
    public private(set) var activeScope: LiveActivityScope?
    public private(set) var primaryActivityId: String?
    public private(set) var primaryIsLocalOnly: Bool = false
    public private(set) var pendingPushTokenActivityId: String?
    public private(set) var lastPublishedActivityId: String?
    public private(set) var lastPublishedTokenHex: String?

    public init() {}

    public mutating func setActiveScope(origin: String?, deviceId: String?) {
        let cleanOrigin = origin?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let cleanDevice = deviceId?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let nextScope: LiveActivityScope? = (cleanOrigin.isEmpty || cleanDevice.isEmpty)
            ? nil
            : LiveActivityScope(origin: cleanOrigin, deviceId: cleanDevice)
        if nextScope != activeScope {
            activeScope = nextScope
            primaryActivityId = nil
            primaryIsLocalOnly = false
            pendingPushTokenActivityId = nil
            lastPublishedActivityId = nil
            lastPublishedTokenHex = nil
        }
    }

    public mutating func resetAfterEndAll() {
        primaryActivityId = nil
        primaryIsLocalOnly = false
        pendingPushTokenActivityId = nil
        lastPublishedActivityId = nil
        lastPublishedTokenHex = nil
    }

    public mutating func handleDiscoveredActivities(_ activities: [LiveActivitySnapshot]) -> LiveActivityTokenDirective {
        guard activeScope != nil else { return .noChange }
        return selectPrimary(rankedMatching(activities).first, force: true)
    }

    public mutating func handleTokenUpdate(
        activity: LiveActivitySnapshot,
        tokenHex: String,
        allAliveActivities: [LiveActivitySnapshot]
    ) -> LiveActivityTokenDirective {
        guard let scope = activeScope, activity.state.isAlive, matches(activity, scope: scope) else {
            return .noChange
        }
        let candidates = rankedMatching(allAliveActivities)
        let primary = candidates.first { $0.id == primaryActivityId } ?? candidates.first
        guard primary?.id == activity.id else { return .noChange }
        return publish(id: activity.id, token: tokenHex)
    }

    public mutating func applyReconcileOutcome(
        origin: String,
        deviceId: String,
        plan: LiveActivityReconcilePlan,
        keptPrimary: LiveActivitySnapshot?,
        startOutcome: LiveActivityStartOutcome?
    ) -> LiveActivityTokenDirective {
        guard activeScope == LiveActivityScope(origin: origin, deviceId: deviceId) else { return .noChange }
        switch plan.primaryAction {
        case .none, .update:
            let cleanedUp = !plan.orphanIDsToEnd.isEmpty || !plan.duplicateIDsToEnd.isEmpty
            return selectPrimary(keptPrimary, force: cleanedUp)
        case .recreate, .startNew:
            switch startOutcome {
            case .startedWithPushToken(let id, let token):
                let normalized = token?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
                if let normalized, !normalized.isEmpty {
                    return publish(id: id, token: normalized)
                }
                // Activity.request(..., pushType: .token) typically returns nil pushToken
                // synchronously and delivers the real token via pushTokenUpdates moments later.
                // Do not emit clearOnHub here or Hub will reset cooldown and fire a duplicate
                // Push-to-Start alert before the async token arrives.
                return awaitInitialToken(for: id)
            case .startedLocalOnly(let id):
                let directive = clearOnHub(keeping: id)
                primaryIsLocalOnly = true
                return directive
            case .failed, .none:
                return clearOnHub()
            }
        }
    }

    public mutating func handleActivityEnded(
        activityId: String,
        remainingAlive: [LiveActivitySnapshot],
        isExplicitlyEnding: Bool
    ) -> LiveActivityTokenDirective {
        guard activeScope != nil, !isExplicitlyEnding else { return .noChange }
        let remaining = rankedMatching(remainingAlive.filter { $0.id != activityId })
        if remaining.contains(where: { $0.id == primaryActivityId }) {
            return .noChange
        }
        return selectPrimary(remaining.first, force: true)
    }

    private func matches(_ activity: LiveActivitySnapshot, scope: LiveActivityScope) -> Bool {
        LiveActivityReconciliation.matchesScope(
            hubOrigin: activity.hubOrigin,
            deviceId: activity.deviceId,
            expectedOrigin: scope.origin,
            expectedDeviceId: scope.deviceId
        )
    }

    private func rankedMatching(_ activities: [LiveActivitySnapshot]) -> [LiveActivitySnapshot] {
        guard let scope = activeScope else { return [] }
        return LiveActivityReconciliation.rankAliveActivities(
            activities.filter { $0.state.isAlive && matches($0, scope: scope) },
            expectedOrigin: scope.origin,
            expectedDeviceId: scope.deviceId
        )
    }

    private mutating func selectPrimary(_ primary: LiveActivitySnapshot?, force: Bool) -> LiveActivityTokenDirective {
        guard let primary, primary.state.isAlive else { return clearOnHub() }
        return publish(id: primary.id, token: primary.pushTokenHex, force: force)
    }

    private mutating func awaitInitialToken(for id: String) -> LiveActivityTokenDirective {
        primaryActivityId = id
        primaryIsLocalOnly = false
        pendingPushTokenActivityId = id
        return .noChange
    }

    private mutating func publish(id: String, token: String?, force: Bool = false) -> LiveActivityTokenDirective {
        let normalized = token?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard let normalized, !normalized.isEmpty else {
            if lastPublishedActivityId == id || pendingPushTokenActivityId == id {
                primaryActivityId = id
                primaryIsLocalOnly = false
                return .noChange
            }
            if primaryActivityId == id && primaryIsLocalOnly {
                return force ? clearOnHub(keeping: id) : .noChange
            }
            return awaitInitialToken(for: id)
        }
        primaryActivityId = id
        primaryIsLocalOnly = false
        pendingPushTokenActivityId = nil
        guard force || lastPublishedActivityId != id || lastPublishedTokenHex != normalized else { return .noChange }
        lastPublishedActivityId = id
        lastPublishedTokenHex = normalized
        return .register(activityId: id, tokenHex: normalized)
    }

    private mutating func clearOnHub(keeping primary: String? = nil) -> LiveActivityTokenDirective {
        let wasLocalOnly = primaryActivityId == primary && primaryIsLocalOnly
        resetAfterEndAll()
        primaryActivityId = primary
        primaryIsLocalOnly = wasLocalOnly
        return .clearOnHub
    }
}

public enum LiveActivityPrimaryAction: Equatable, Sendable {
    case none
    case startNew
    case update(id: String)
    case recreate(endingId: String)
}

public struct LiveActivityReconcilePlan: Equatable, Sendable {
    /// Mismatched-scope alive activities (e.g. from an old Hub/device or crashed unpair) to end immediately.
    public let orphanIDsToEnd: [String]
    /// Redundant or withdrawn matching alive activities to end immediately.
    public let duplicateIDsToEnd: [String]
    /// Already-terminal (`.ended` / `.dismissed`) activity IDs whose observation tasks should be torn down.
    public let terminalIDsToStopObserving: [String]
    /// Action for the single primary Live Activity slot.
    public let primaryAction: LiveActivityPrimaryAction
    /// Whether callers should inform Hub that zero active Live Activities remain after executing this plan.
    public let shouldConfirmNoActiveActivity: Bool

    public init(
        orphanIDsToEnd: [String],
        duplicateIDsToEnd: [String],
        terminalIDsToStopObserving: [String],
        primaryAction: LiveActivityPrimaryAction,
        shouldConfirmNoActiveActivity: Bool
    ) {
        self.orphanIDsToEnd = orphanIDsToEnd
        self.duplicateIDsToEnd = duplicateIDsToEnd
        self.terminalIDsToStopObserving = terminalIDsToStopObserving
        self.primaryAction = primaryAction
        self.shouldConfirmNoActiveActivity = shouldConfirmNoActiveActivity
    }
}

/// Pure reconciliation planner for Duomu Live Activities.
///
/// Guarantees:
/// - Remote push-to-start activities with nil/partial scope attributes (`hubOrigin == nil` and/or
///   `deviceId == nil`) are cleanly adopted instead of ignored and duplicated.
/// - Activities explicitly bound to a DIFFERENT Hub origin or device ID are classified as orphans
///   and ended immediately so they can never remain stuck on the Dynamic Island.
/// - Terminal (`.ended` / `.dismissed`) activities are never selected ahead of alive activities
///   and never cause an alive activity to be mistakenly ended as a duplicate.
/// - Activities approaching Apple's 8-hour hard cap (using persisted start timestamps across app
///   restarts) are proactively recreated when foreground start is allowed.
public enum LiveActivityReconciliation {
    public static let defaultMaxLifetimeBeforeRefresh: TimeInterval = 7.5 * 60 * 60
    public static let clockRollbackToleranceSeconds: TimeInterval = 60

    public static func matchesScope(
        hubOrigin: String?,
        deviceId: String?,
        expectedOrigin: String,
        expectedDeviceId: String
    ) -> Bool {
        let cleanOrigin = normalized(hubOrigin)
        let cleanDevice = normalized(deviceId)
        let targetOrigin = normalized(expectedOrigin) ?? ""
        let targetDevice = normalized(expectedDeviceId) ?? ""

        let originMatches = (cleanOrigin == nil) || (!targetOrigin.isEmpty && cleanOrigin == targetOrigin)
        let deviceMatches = (cleanDevice == nil) || (!targetDevice.isEmpty && cleanDevice == targetDevice)
        return originMatches && deviceMatches
    }

    public static func plan(
        activities: [LiveActivitySnapshot],
        endingIDs: Set<String> = [],
        expectedOrigin: String,
        expectedDeviceId: String,
        hasDesiredContent: Bool,
        canWithdrawPrimary: Bool,
        allowStartingNew: Bool,
        startedAtByID: [String: Date] = [:],
        untrustedAgeIDs: Set<String> = [],
        now: Date = Date(),
        maxLifetimeBeforeRefresh: TimeInterval = defaultMaxLifetimeBeforeRefresh
    ) -> LiveActivityReconcilePlan {
        let candidates = activities.filter { !endingIDs.contains($0.id) }

        var matchingAlive: [LiveActivitySnapshot] = []
        var orphanAliveIDs: [String] = []
        var terminalIDs: [String] = []

        for activity in candidates {
            if !activity.state.isAlive {
                terminalIDs.append(activity.id)
                continue
            }
            if matchesScope(
                hubOrigin: activity.hubOrigin,
                deviceId: activity.deviceId,
                expectedOrigin: expectedOrigin,
                expectedDeviceId: expectedDeviceId
            ) {
                matchingAlive.append(activity)
            } else {
                orphanAliveIDs.append(activity.id)
            }
        }

        let rankedMatching = rankAliveActivities(
            matchingAlive,
            expectedOrigin: expectedOrigin,
            expectedDeviceId: expectedDeviceId
        )

        if !hasDesiredContent {
            if canWithdrawPrimary {
                let withdrawIDs = rankedMatching.map(\.id)
                let hadAnyAlive = !withdrawIDs.isEmpty || !orphanAliveIDs.isEmpty
                return LiveActivityReconcilePlan(
                    orphanIDsToEnd: orphanAliveIDs,
                    duplicateIDsToEnd: withdrawIDs,
                    terminalIDsToStopObserving: terminalIDs,
                    primaryAction: .none,
                    shouldConfirmNoActiveActivity: hadAnyAlive
                )
            }
            let extraDuplicates = rankedMatching.count > 1 ? Array(rankedMatching.dropFirst().map(\.id)) : []
            return LiveActivityReconcilePlan(
                orphanIDsToEnd: orphanAliveIDs,
                duplicateIDsToEnd: extraDuplicates,
                terminalIDsToStopObserving: terminalIDs,
                primaryAction: .none,
                shouldConfirmNoActiveActivity: false
            )
        }

        if let primary = rankedMatching.first {
            let duplicateIDs = Array(rankedMatching.dropFirst().map(\.id))
            let approachingCap: Bool
            if untrustedAgeIDs.contains(primary.id) {
                approachingCap = true
            } else if let started = startedAtByID[primary.id] {
                let elapsed = now.timeIntervalSince(started)
                let invalidOrFuture = !started.timeIntervalSince1970.isFinite
                    || started.timeIntervalSince1970 <= 0
                    || elapsed < -clockRollbackToleranceSeconds
                approachingCap = invalidOrFuture || elapsed >= maxLifetimeBeforeRefresh
            } else {
                approachingCap = false
            }

            let action: LiveActivityPrimaryAction = (allowStartingNew && approachingCap)
                ? .recreate(endingId: primary.id)
                : .update(id: primary.id)

            return LiveActivityReconcilePlan(
                orphanIDsToEnd: orphanAliveIDs,
                duplicateIDsToEnd: duplicateIDs,
                terminalIDsToStopObserving: terminalIDs,
                primaryAction: action,
                shouldConfirmNoActiveActivity: false
            )
        }

        return LiveActivityReconcilePlan(
            orphanIDsToEnd: orphanAliveIDs,
            duplicateIDsToEnd: [],
            terminalIDsToStopObserving: terminalIDs,
            primaryAction: allowStartingNew ? .startNew : .none,
            shouldConfirmNoActiveActivity: !allowStartingNew && !orphanAliveIDs.isEmpty
        )
    }

    public static func rankAliveActivities(
        _ activities: [LiveActivitySnapshot],
        expectedOrigin: String,
        expectedDeviceId: String
    ) -> [LiveActivitySnapshot] {
        let targetOrigin = normalized(expectedOrigin)
        let targetDevice = normalized(expectedDeviceId)
        return activities.enumerated().sorted { lhs, rhs in
            let lScore = keepPriorityScore(lhs.element, targetOrigin: targetOrigin, targetDevice: targetDevice)
            let rScore = keepPriorityScore(rhs.element, targetOrigin: targetOrigin, targetDevice: targetDevice)
            if lScore != rScore {
                return lScore > rScore
            }
            return lhs.offset < rhs.offset
        }.map(\.element)
    }

    private static func keepPriorityScore(
        _ activity: LiveActivitySnapshot,
        targetOrigin: String?,
        targetDevice: String?
    ) -> Int {
        var score = 0
        let hasFullScope = targetOrigin != nil
            && targetDevice != nil
            && normalized(activity.hubOrigin) == targetOrigin
            && normalized(activity.deviceId) == targetDevice
        if hasFullScope { score += 8 }
        if activity.hasPushToken { score += 4 }
        if activity.state == .active || activity.state == .pending { score += 2 }
        return score
    }

    private static func normalized(_ value: String?) -> String? {
        guard let value else { return nil }
        let trimmed = value.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? nil : trimmed
    }
}
