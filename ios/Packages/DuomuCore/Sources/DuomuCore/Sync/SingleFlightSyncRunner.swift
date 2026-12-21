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

    public init(receivedAt: Date = Date(), budgetSeconds: TimeInterval = SilentPushRefreshBudget.defaultBudgetSeconds) {
        self.receivedAt = receivedAt
        self.budgetSeconds = budgetSeconds
    }

    public var deadline: Date {
        receivedAt.addingTimeInterval(budgetSeconds)
    }

    public func remainingSeconds(at now: Date = Date()) -> TimeInterval {
        // Baseline pre-fix behavior: ignores elapsed delay since receivedAt.
        return budgetSeconds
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

    public func sync(
        generation: Int,
        targetScope: DashboardSnapshotScope,
        followUpIfInFlight: Bool = false,
        timeoutSeconds: TimeInterval? = nil,
        fetch: @escaping @Sendable () async throws -> DashboardFetchResult,
        onPublished: @escaping @MainActor (DashboardSyncOutcome) async -> Void = { _ in }
    ) async -> DashboardSyncOutcome {
        // Baseline pre-fix behavior: captures previous dashboard eagerly at enqueue time (P1-4).
        let capturedPrevious: Dashboard? = (lastSyncAt != nil) ? dashboard : nil
        return await runner.run(
            generation: generation,
            followUpIfInFlight: followUpIfInFlight,
            timeoutSeconds: timeoutSeconds,
            operation: {
                let result = try await fetch()
                return DashboardFeedMerger.merge(
                    previous: capturedPrevious,
                    fetched: result.dashboard,
                    selection: result.selection
                )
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
/// Explicit session invalidation (`cancelInFlight()`) cancels any in-flight fetch so
/// unpair / Hub-switch teardown cannot publish stale snapshots or `.offline`.
@MainActor
public final class SingleFlightSyncRunner {
    private struct PendingFollowUp {
        let generation: Int
        var operation: @Sendable () async throws -> Dashboard
        var onComplete: @MainActor (DashboardSyncOutcome) async -> Void
        var waiters: [CheckedContinuation<DashboardSyncOutcome, Never>]
    }

    private var nextToken: UInt64 = 0
    private var inFlightToken: UInt64?
    private var inFlightGeneration: Int?
    private var inFlightTask: Task<DashboardSyncOutcome, Never>?
    private var pendingFollowUp: PendingFollowUp?

    public init() {}

    public var isRunning: Bool {
        inFlightTask != nil || pendingFollowUp != nil
    }

    public func cancelInFlight() {
        inFlightTask?.cancel()
        inFlightTask = nil
        inFlightToken = nil
        inFlightGeneration = nil
        if let followUp = pendingFollowUp {
            pendingFollowUp = nil
            for waiter in followUp.waiters {
                waiter.resume(returning: .cancelled)
            }
        }
    }

    /// Joins any in-flight sync for `generation`, or starts a new unstructured fetch task.
    /// Cancelling the *caller*'s task does NOT cancel the underlying network fetch.
    ///
    /// When `followUpIfInFlight` is `true` and a sync for `generation` is already in flight,
    /// coalesces a single fresh follow-up sync immediately after the in-flight sync finishes so
    /// updates (e.g. SSE events or foreground resume) that arrived after the in-flight request
    /// began are never silently dropped.
    ///
    /// `onComplete` runs at most once per executed fetch on the MainActor after `inFlightTask`
    /// is cleared, before any waiting caller resumes.
    @discardableResult
    public func run(
        generation: Int,
        followUpIfInFlight: Bool = false,
        timeoutSeconds: TimeInterval? = nil,
        operation: @escaping @Sendable () async throws -> Dashboard,
        onComplete: @escaping @MainActor (DashboardSyncOutcome) async -> Void = { _ in }
    ) async -> DashboardSyncOutcome {
        if let existing = inFlightTask, inFlightGeneration == generation {
            if !followUpIfInFlight {
                return await existing.value
            }
            return await withCheckedContinuation { continuation in
                if var pending = pendingFollowUp, pending.generation == generation {
                    pending.operation = operation
                    pending.onComplete = onComplete
                    pending.waiters.append(continuation)
                    pendingFollowUp = pending
                } else {
                    pendingFollowUp = PendingFollowUp(
                        generation: generation,
                        operation: operation,
                        onComplete: onComplete,
                        waiters: [continuation]
                    )
                }
            }
        }
        if inFlightGeneration != generation {
            cancelInFlight()
        }

        let task = startTask(generation: generation, operation: operation, onComplete: onComplete)
        return await task.value
    }

    private func startTask(
        generation: Int,
        operation: @escaping @Sendable () async throws -> Dashboard,
        onComplete: @escaping @MainActor (DashboardSyncOutcome) async -> Void
    ) -> Task<DashboardSyncOutcome, Never> {
        nextToken &+= 1
        let token = nextToken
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

            if let self, self.inFlightToken == token {
                self.inFlightTask = nil
                self.inFlightToken = nil
                self.inFlightGeneration = nil
            }
            await onComplete(outcome)

            if let self, let followUp = self.pendingFollowUp, followUp.generation == generation {
                self.pendingFollowUp = nil
                if outcome == .cancelled || outcome == .unauthorized {
                    for waiter in followUp.waiters {
                        waiter.resume(returning: outcome)
                    }
                } else {
                    let followUpTask = self.startTask(
                        generation: followUp.generation,
                        operation: followUp.operation,
                        onComplete: followUp.onComplete
                    )
                    Task { @MainActor in
                        let followUpOutcome = await followUpTask.value
                        for waiter in followUp.waiters {
                            waiter.resume(returning: followUpOutcome)
                        }
                    }
                }
            }
            return outcome
        }

        inFlightToken = token
        inFlightGeneration = generation
        inFlightTask = task
        return task
    }
}
