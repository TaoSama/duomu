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

/// Token handoff coordinator separating Live Activity token publication from ActivityKit observers.
/// (Baseline pre-fix behavior mirrored here for RED regression testing.)
public struct LiveActivityTokenHandoff: Equatable, Sendable {
    public private(set) var activeScope: LiveActivityScope?
    public private(set) var primaryActivityId: String?
    public private(set) var primaryIsLocalOnly: Bool = false
    public private(set) var lastPublishedActivityId: String?
    public private(set) var lastPublishedTokenHex: String?

    public init() {}

    public mutating func setActiveScope(origin: String?, deviceId: String?) {
        let cleanOrigin = origin?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let cleanDevice = deviceId?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if cleanOrigin.isEmpty || cleanDevice.isEmpty {
            activeScope = nil
        } else {
            activeScope = LiveActivityScope(origin: cleanOrigin, deviceId: cleanDevice)
        }
    }

    public mutating func handleDiscoveredActivities(_ activities: [LiveActivitySnapshot]) -> LiveActivityTokenDirective {
        let alive = activities.filter { $0.state.isAlive }
        if alive.isEmpty {
            return .clearOnHub
        }
        if let lastWithToken = alive.last(where: { $0.pushTokenHex != nil }), let token = lastWithToken.pushTokenHex {
            lastPublishedActivityId = lastWithToken.id
            lastPublishedTokenHex = token
            return .register(activityId: lastWithToken.id, tokenHex: token)
        }
        return .noChange
    }

    public mutating func handleTokenUpdate(
        activity: LiveActivitySnapshot,
        tokenHex: String,
        allAliveActivities: [LiveActivitySnapshot]
    ) -> LiveActivityTokenDirective {
        let normalized = tokenHex.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !normalized.isEmpty, activity.state.isAlive else { return .noChange }
        lastPublishedActivityId = activity.id
        lastPublishedTokenHex = normalized
        return .register(activityId: activity.id, tokenHex: normalized)
    }

    public mutating func applyReconcileOutcome(
        origin: String,
        deviceId: String,
        plan: LiveActivityReconcilePlan,
        keptPrimary: LiveActivitySnapshot?,
        startOutcome: LiveActivityStartOutcome?
    ) -> LiveActivityTokenDirective {
        switch plan.primaryAction {
        case .none:
            return plan.shouldConfirmNoActiveActivity ? .clearOnHub : .noChange
        case .update(let id):
            primaryActivityId = id
            return .noChange
        case .recreate:
            if case .failed = startOutcome {
                return .clearOnHub
            }
            return .noChange
        case .startNew:
            return .noChange
        }
    }

    public mutating func handleActivityEnded(
        activityId: String,
        remainingAlive: [LiveActivitySnapshot],
        isExplicitlyEnding: Bool
    ) -> LiveActivityTokenDirective {
        if let remaining = remainingAlive.first(where: { $0.state.isAlive }) {
            if let token = remaining.pushTokenHex {
                lastPublishedActivityId = remaining.id
                lastPublishedTokenHex = token
                return .register(activityId: remaining.id, tokenHex: token)
            }
            return .noChange
        }
        return isExplicitlyEnding ? .noChange : .clearOnHub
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
            if let started = startedAtByID[primary.id] {
                approachingCap = now.timeIntervalSince(started) >= maxLifetimeBeforeRefresh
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

    private static func rankAliveActivities(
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

/// Persists Live Activity creation/adoption timestamps across app terminations so the 7.5-hour
/// proactive refresh before Apple's 8-hour ActivityKit cap works reliably after process restarts.
public final class LiveActivityLifetimeStore: @unchecked Sendable {
    private let defaults: UserDefaults
    private let storageKey: String
    private let lock = NSLock()
    private var startedAtEpochs: [String: TimeInterval]

    public static let defaultStorageKey = "duomu.live_activity.started_at.v1"

    public init(
        defaults: UserDefaults = .standard,
        storageKey: String = LiveActivityLifetimeStore.defaultStorageKey
    ) {
        self.defaults = defaults
        self.storageKey = storageKey
        if let data = defaults.data(forKey: storageKey),
           let decoded = try? JSONDecoder().decode([String: TimeInterval].self, from: data) {
            self.startedAtEpochs = decoded
        } else {
            self.startedAtEpochs = [:]
        }
    }

    public func recordStarted(id: String, at date: Date = Date()) {
        guard !id.isEmpty else { return }
        lock.withLock {
            startedAtEpochs[id] = date.timeIntervalSince1970
            persistLocked()
        }
    }

    public func recordAdoptedIfMissing(id: String, at date: Date = Date()) {
        guard !id.isEmpty else { return }
        lock.withLock {
            guard startedAtEpochs[id] == nil else { return }
            startedAtEpochs[id] = date.timeIntervalSince1970
            persistLocked()
        }
    }

    public func startedAt(for id: String) -> Date? {
        lock.withLock {
            startedAtEpochs[id].map { Date(timeIntervalSince1970: $0) }
        }
    }

    public func allStartedAt() -> [String: Date] {
        lock.withLock {
            startedAtEpochs.mapValues { Date(timeIntervalSince1970: $0) }
        }
    }

    public func observeWallClock(_ now: Date = Date()) {
        // Baseline pre-fix no-op for RED regression testing.
    }

    public func allUntrustedAgeIDs() -> Set<String> {
        []
    }

    public func remove(id: String) {
        lock.withLock {
            guard startedAtEpochs.removeValue(forKey: id) != nil else { return }
            persistLocked()
        }
    }

    public func prune(keeping activeIDs: Set<String>) {
        lock.withLock {
            let before = startedAtEpochs.count
            startedAtEpochs = startedAtEpochs.filter { activeIDs.contains($0.key) }
            if startedAtEpochs.count != before {
                persistLocked()
            }
        }
    }

    public func clear() {
        lock.withLock {
            startedAtEpochs.removeAll()
            defaults.removeObject(forKey: storageKey)
        }
    }

    private func persistLocked() {
        if startedAtEpochs.isEmpty {
            defaults.removeObject(forKey: storageKey)
        } else if let data = try? JSONEncoder().encode(startedAtEpochs) {
            defaults.set(data, forKey: storageKey)
        }
    }
}
