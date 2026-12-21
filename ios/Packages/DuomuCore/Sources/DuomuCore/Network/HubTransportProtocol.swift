import Foundation

public enum HubClientError: Error, LocalizedError, Equatable, Sendable {
    case httpStatus(Int)
    case invalidJSON
    case invalidCredentials
    case unauthorizedRedirect
    case invalidResponse(String)
    case network(String)

    public var errorDescription: String? {
        switch self {
        case .httpStatus(let code): return "Hub HTTP \(code)"
        case .invalidJSON: return "Hub returned invalid JSON."
        case .invalidCredentials: return "Hub returned invalid pairing credentials."
        case .unauthorizedRedirect: return "Hub redirected to an unauthorized URL."
        case .invalidResponse(let msg): return msg
        case .network(let msg): return msg
        }
    }

    public var isUnauthorized: Bool {
        if case .httpStatus(401) = self { return true }
        return false
    }

    public var isNotFoundOrUnsupported: Bool {
        if case .httpStatus(let code) = self, code == 404 || code == 405 || code == 501 {
            return true
        }
        return false
    }

    public var isConflict: Bool {
        if case .httpStatus(409) = self { return true }
        return false
    }
}

public protocol HubTransportProtocol: AutoPickReceiptSource, Sendable {
    func pair(origin: String, code: String, deviceName: String) async throws -> HubCredentials
    func verifySession(_ credentials: HubCredentials) async throws
    func fetchDashboard(_ credentials: HubCredentials) async throws -> Dashboard
    func fetchDashboard(_ credentials: HubCredentials, previous: Dashboard?) async throws -> Dashboard
    func fetchDashboardWithSelection(_ credentials: HubCredentials) async throws -> DashboardFetchResult
    func fetchDecisionDetail(_ credentials: HubCredentials, id: String) async throws -> [String: Any]
    func fetchPending(_ credentials: HubCredentials) async throws -> [PendingDecision]
    func submitDecision(_ credentials: HubCredentials, id: String, choice: String?, reply: String?) async throws
    func revokeDevice(_ credentials: HubCredentials) async throws
    func registerAPNs(_ credentials: HubCredentials, payload: APNsRegistrationPayload) async throws
    func unregisterAPNs(_ credentials: HubCredentials, deviceToken: String?) async throws
    func sendAPNsTest(_ credentials: HubCredentials, deviceToken: String?) async throws -> APNsTestResult
    /// Cancels a scheduled auto-pick. Throws `HubClientError.httpStatus(409)` when already settled.
    func cancelAutoPick(_ credentials: HubCredentials, id: String) async throws
}

public extension HubTransportProtocol {
    func fetchDashboard(_ credentials: HubCredentials, previous: Dashboard?) async throws -> Dashboard {
        try await fetchDashboard(credentials)
    }

    func fetchDashboardWithSelection(_ credentials: HubCredentials) async throws -> DashboardFetchResult {
        let dashboard = try await fetchDashboard(credentials)
        return DashboardFetchResult(
            dashboard: dashboard,
            selection: DashboardFeedSelection(
                hasSuper: true,
                hasState: true,
                hasTasks: true,
                hasCompleted: true,
                hasInbox: true,
                hasTimers: true
            )
        )
    }
}
