import Foundation

/// Pre-submit verification & conflict reconciliation matching Android `CheckProtocol.kt`.
public struct CheckProtocol: Sendable {
    public static let freshnessWindowSeconds: TimeInterval = 120

    private let readDecision: @Sendable (String) async throws -> [String: Any]
    private let refreshPending: @Sendable (String) async throws -> PendingDecision?
    private let postDecision: @Sendable (DecisionAction) async throws -> Bool
    private let isCurrent: @Sendable () async -> Bool

    public init(
        readDecision: @escaping @Sendable (String) async throws -> [String: Any],
        refreshPending: @escaping @Sendable (String) async throws -> PendingDecision?,
        postDecision: @escaping @Sendable (DecisionAction) async throws -> Bool,
        isCurrent: @escaping @Sendable () async -> Bool
    ) {
        self.readDecision = readDecision
        self.refreshPending = refreshPending
        self.postDecision = postDecision
        self.isCurrent = isCurrent
    }

    public func run(action: DecisionAction, fresh: Bool) async throws -> DecisionResult {
        guard await isCurrent() else { return .sessionChanged }
        do {
            if !fresh {
                let pending = try await refreshPending(action.id)
                guard await isCurrent() else { return .sessionChanged }
                guard let pending else { return .alreadyClosed }
                guard action.matches(pending) else { return .changed }
            }
            let detail = try await readDecision(action.id)
            guard action.matchesOpen(detail: detail) else {
                return try await refreshedResult(action: action)
            }
            guard await isCurrent() else { return .sessionChanged }
            let posted = try await postDecision(action)
            guard posted, await isCurrent() else { return .sessionChanged }

            if action.trimmedReply != nil {
                return action.delegated ? .delegated : .replied
            }
            if action.choice != nil {
                return .chosen
            }
            return .acknowledged
        } catch {
            let failure = try recoverableError(error)
            return try await reconcile(action: action, error: failure)
        }
    }

    private func recoverableError(_ error: Error) throws -> HubClientError? {
        let failure = error as? HubClientError
        if let failure, failure.isUnauthorized { throw failure }
        return failure
    }

    private func refreshedResult(action: DecisionAction) async throws -> DecisionResult {
        let pending = try await refreshPending(action.id)
        guard await isCurrent() else { return .sessionChanged }
        return pending == nil ? .alreadyClosed : .changed
    }

    private func reconcile(action: DecisionAction, error: HubClientError?) async throws -> DecisionResult {
        guard await isCurrent() else { return .sessionChanged }
        let open: Bool?
        do {
            let detail = try await readDecision(action.id)
            open = action.matchesOpen(detail: detail)
        } catch {
            let failure = try recoverableError(error)
            open = failure == .httpStatus(404) ? false : nil
        }

        let pending: PendingDecision?
        do {
            pending = try await refreshPending(action.id)
        } catch {
            _ = try recoverableError(error)
            return (await isCurrent()) ? .unverified : .sessionChanged
        }

        guard await isCurrent() else { return .sessionChanged }
        guard let pending else { return .alreadyClosed }
        let settledStatus: Bool
        if case .httpStatus(let code) = error {
            settledStatus = code == 400 || code == 404 || code == 409 || code == 410
        } else {
            settledStatus = false
        }
        if !action.matches(pending) || open == false || settledStatus {
            return .changed
        }
        if open == true {
            return .stillOpen
        }
        return .unverified
    }
}
