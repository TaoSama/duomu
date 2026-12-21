import Foundation

public enum DashboardSyncOutcome: Equatable, Sendable {
    case synced(Dashboard)
    case unauthorized
    case offline
    case cancelled
}

public struct SilentPushRefreshBudget: Equatable, Sendable {
    public static let defaultBudgetSeconds: TimeInterval = 25

    public let receivedAt: Date
    public let budgetSeconds: TimeInterval
    private let monotonicDeadline: ContinuousClock.Instant

    public init() {
        self.init(receivedAt: Date())
    }

    public init(receivedAt: Date, budgetSeconds: TimeInterval = SilentPushRefreshBudget.defaultBudgetSeconds) {
        self.receivedAt = receivedAt
        self.budgetSeconds = budgetSeconds
        let remaining = min(budgetSeconds, receivedAt.addingTimeInterval(budgetSeconds).timeIntervalSinceNow)
        self.monotonicDeadline = ContinuousClock.now.advanced(by: .seconds(max(0, remaining)))
    }

    public var deadline: Date {
        receivedAt.addingTimeInterval(budgetSeconds)
    }

    public func remainingSeconds() -> TimeInterval {
        let remaining = ContinuousClock.now.duration(to: monotonicDeadline).components
        return max(0, Double(remaining.seconds) + Double(remaining.attoseconds) / 1e18)
    }

    public func remainingSeconds(at now: Date) -> TimeInterval {
        max(0, deadline.timeIntervalSince(now))
    }
}

/// Coordinates scoped dashboard synchronization so queued follow-up syncs resolve their
/// merge baseline from the latest committed same-scope snapshot instead of stale enqueue state.
@MainActor
public final class ScopedDashboardSyncCoordinator {
    public private(set) var dashboard: Dashboard
    public private(set) var lastSyncAt: Date?
    public private(set) var scope: DashboardSnapshotScope?

    private let runner: SingleFlightSyncRunner

    public init(
        runner: SingleFlightSyncRunner? = nil,
        initialDashboard: Dashboard = Dashboard(),
        initialLastSyncAt: Date? = nil,
        initialScope: DashboardSnapshotScope? = nil
    ) {
        self.runner = runner ?? SingleFlightSyncRunner()
        self.dashboard = initialDashboard
        self.lastSyncAt = initialLastSyncAt
        self.scope = initialScope
    }

    public func reset(
        dashboard: Dashboard = Dashboard(),
        lastSyncAt: Date? = nil,
        scope: DashboardSnapshotScope? = nil
    ) {
        runner.cancelInFlight()
        self.dashboard = dashboard
        self.lastSyncAt = lastSyncAt
        self.scope = scope
    }

    public func sync(
        generation: Int,
        targetScope: DashboardSnapshotScope,
        followUpIfInFlight: Bool = false,
        timeoutSeconds: TimeInterval? = nil,
        fetch: @escaping @Sendable () async throws -> DashboardFetchResult,
        onPublished: @escaping @MainActor (DashboardSyncOutcome) async -> Void = { _ in }
    ) async -> DashboardSyncOutcome {
        return await runner.run(
            generation: generation,
            followUpIfInFlight: followUpIfInFlight,
            timeoutSeconds: timeoutSeconds,
            operation: { [weak self] in
                let result = try await fetch()
                return await MainActor.run { [weak self] in
                    guard let self else { return result.dashboard }
                    let baseline: Dashboard? = (self.lastSyncAt != nil) ? self.dashboard : nil
                    return DashboardFeedMerger.mergeScoped(
                        previous: baseline,
                        previousScope: self.scope,
                        fetched: result.dashboard,
                        targetScope: targetScope,
                        selection: result.selection
                    )
                }
            },
            onComplete: { [weak self] outcome in
                if let self, case .synced(let next) = outcome {
                    self.dashboard = next
                    self.scope = targetScope
                    self.lastSyncAt = Date()
                }
                await onPublished(outcome)
            }
        )
    }
}

/// Runs dashboard fetches in an unstructured, single-flight task isolated from caller
/// cancellation (for example, SwiftUI `.refreshable` cancelling its structured child task
/// during pull-to-refresh view updates or scroll bounce).
///
/// Guarantees:
/// - Explicit session invalidation (`cancelInFlight()`) cancels any in-flight fetch so
///   unpair / Hub-switch teardown cannot publish stale snapshots or `.offline`.
/// - Active task ownership (`inFlightToken` / `inFlightGeneration`) is held across both
///   `operation()` and `onComplete()`, then handed off atomically to `pendingFollowUp`, so
///   same-generation callers arriving while `onComplete()` is suspended can never cancel
///   queued follow-ups or overwrite in-flight state.
/// - Per-waiter `timeoutSeconds` (used by silent-push background wakeups) releases only the
///   timed-out waiter, drops an unneeded queued follow-up when no other caller awaits it,
///   cancels a sole-owner background fetch past deadline, and leaves shared fetches intact.
@MainActor
public final class SingleFlightSyncRunner {
    private struct Waiter {
        let id: UInt64
        let continuation: CheckedContinuation<DashboardSyncOutcome, Never>
        let timeoutTask: Task<Void, Never>?
    }

    private struct PendingFollowUp {
        let generation: Int
        var operation: @Sendable () async throws -> Dashboard
        var onComplete: @MainActor (DashboardSyncOutcome) async -> Void
        var waiters: [Waiter]
    }

    private var nextToken: UInt64 = 0
    private var nextWaiterID: UInt64 = 0
    private var inFlightToken: UInt64?
    private var inFlightGeneration: Int?
    private var inFlightTask: Task<DashboardSyncOutcome, Never>?
    private var waitersByToken: [UInt64: [Waiter]] = [:]
    private var pendingFollowUp: PendingFollowUp?

    public init() {}

    public var isRunning: Bool {
        inFlightTask != nil || pendingFollowUp != nil
    }

    public var hasPendingFollowUp: Bool {
        pendingFollowUp != nil
    }

    public func cancelInFlight() {
        inFlightTask?.cancel()
        inFlightTask = nil
        inFlightToken = nil
        inFlightGeneration = nil
        if let followUp = pendingFollowUp {
            pendingFollowUp = nil
            for waiter in followUp.waiters {
                waiter.timeoutTask?.cancel()
                waiter.continuation.resume(returning: .cancelled)
            }
        }
    }

    /// Joins any in-flight sync for `generation`, or starts a new unstructured fetch task.
    /// Cancelling the *caller*'s task does NOT cancel the underlying network fetch.
    ///
    /// When `followUpIfInFlight` is `true` and a sync for `generation` is already in flight
    /// (fetching or publishing), coalesces a single fresh follow-up sync immediately after the
    /// in-flight sync finishes `onComplete` so updates arriving mid-flight are never dropped.
    ///
    /// When `timeoutSeconds` is set, the caller's wait is bounded by that deadline without
    /// cancelling a shared fetch awaited by other callers. If the timed-out caller was the sole
    /// waiter on a queued follow-up or an active fetch, that unneeded work is dropped/cancelled.
    @discardableResult
    public func run(
        generation: Int,
        followUpIfInFlight: Bool = false,
        timeoutSeconds: TimeInterval? = nil,
        operation: @escaping @Sendable () async throws -> Dashboard,
        onComplete: @escaping @MainActor (DashboardSyncOutcome) async -> Void = { _ in }
    ) async -> DashboardSyncOutcome {
        if let timeoutSeconds, !timeoutSeconds.isFinite || timeoutSeconds <= 0 {
            return .cancelled
        }

        return await withCheckedContinuation { continuation in
            nextWaiterID &+= 1
            let waiterID = nextWaiterID
            let timeoutTask: Task<Void, Never>?
            if let timeoutSeconds {
                let deadline = ContinuousClock.now.advanced(by: .seconds(timeoutSeconds))
                timeoutTask = Task { @MainActor [weak self] in
                    do {
                        try await Task.sleep(until: deadline, clock: .continuous)
                    } catch {
                        return
                    }
                    self?.expireWaiter(id: waiterID)
                }
            } else {
                timeoutTask = nil
            }
            let waiter = Waiter(id: waiterID, continuation: continuation, timeoutTask: timeoutTask)

            if let token = inFlightToken, inFlightTask != nil, inFlightGeneration == generation {
                if !followUpIfInFlight {
                    waitersByToken[token, default: []].append(waiter)
                } else if var pending = pendingFollowUp, pending.generation == generation {
                    pending.operation = operation
                    pending.onComplete = onComplete
                    pending.waiters.append(waiter)
                    pendingFollowUp = pending
                } else {
                    pendingFollowUp = PendingFollowUp(
                        generation: generation,
                        operation: operation,
                        onComplete: onComplete,
                        waiters: [waiter]
                    )
                }
                return
            }

            if inFlightTask != nil, inFlightGeneration != generation {
                cancelInFlight()
            }

            _ = startTask(
                generation: generation,
                operation: operation,
                onComplete: onComplete,
                initialWaiters: [waiter]
            )
        }
    }

    private func expireWaiter(id waiterID: UInt64) {
        if var pending = pendingFollowUp,
           let idx = pending.waiters.firstIndex(where: { $0.id == waiterID }) {
            let waiter = pending.waiters.remove(at: idx)
            pendingFollowUp = pending.waiters.isEmpty ? nil : pending
            waiter.continuation.resume(returning: .cancelled)
            cancelIfUnobserved()
            return
        }

        for (token, var list) in waitersByToken {
            if let idx = list.firstIndex(where: { $0.id == waiterID }) {
                let waiter = list.remove(at: idx)
                if list.isEmpty {
                    waitersByToken.removeValue(forKey: token)
                } else {
                    waitersByToken[token] = list
                }
                waiter.continuation.resume(returning: .cancelled)

                cancelIfUnobserved()
                return
            }
        }
    }

    private func cancelIfUnobserved() {
        guard let token = inFlightToken, waitersByToken[token] == nil, pendingFollowUp == nil else { return }
        cancelInFlight()
    }

    private func startTask(
        generation: Int,
        operation: @escaping @Sendable () async throws -> Dashboard,
        onComplete: @escaping @MainActor (DashboardSyncOutcome) async -> Void,
        initialWaiters: [Waiter]
    ) -> Task<DashboardSyncOutcome, Never> {
        nextToken &+= 1
        let token = nextToken
        waitersByToken[token] = initialWaiters

        let task = Task<DashboardSyncOutcome, Never> { @MainActor [weak self] in
            let outcome: DashboardSyncOutcome
            do {
                let dashboard = try await operation()
                outcome = Task.isCancelled ? .cancelled : .synced(dashboard)
            } catch let error as HubClientError where error.isUnauthorized {
                outcome = Task.isCancelled ? .cancelled : .unauthorized
            } catch {
                if Task.isCancelled || HubClient.isCancellationError(error) {
                    outcome = .cancelled
                } else {
                    outcome = .offline
                }
            }

            await onComplete(outcome)

            guard let self else { return outcome }

            let finalOutcome = Task.isCancelled ? DashboardSyncOutcome.cancelled : outcome
            if let waiters = self.waitersByToken.removeValue(forKey: token) {
                for waiter in waiters {
                    waiter.timeoutTask?.cancel()
                    waiter.continuation.resume(returning: finalOutcome)
                }
            }

            // Only the active owner of `inFlightToken` may transition or clear the slot.
            guard self.inFlightToken == token else {
                return outcome
            }

            if let followUp = self.pendingFollowUp, followUp.generation == generation {
                self.pendingFollowUp = nil
                if finalOutcome == .cancelled || finalOutcome == .unauthorized {
                    self.inFlightTask = nil
                    self.inFlightToken = nil
                    self.inFlightGeneration = nil
                    for waiter in followUp.waiters {
                        waiter.timeoutTask?.cancel()
                        waiter.continuation.resume(returning: finalOutcome)
                    }
                } else {
                    _ = self.startTask(
                        generation: followUp.generation,
                        operation: followUp.operation,
                        onComplete: followUp.onComplete,
                        initialWaiters: followUp.waiters
                    )
                }
            } else {
                self.inFlightTask = nil
                self.inFlightToken = nil
                self.inFlightGeneration = nil
            }

            return outcome
        }

        inFlightToken = token
        inFlightGeneration = generation
        inFlightTask = task
        return task
    }
}
