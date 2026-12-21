import Foundation

#if canImport(ActivityKit)
import ActivityKit
#endif

/// Shared ActivityKit ContentState matching Hub `internal/apns/types.go` (`apns.LiveState`) verbatim.
/// All optional/omitted keys default cleanly so both local ActivityKit updates and remote APNs
/// `aps.content-state` JSON payloads decode 1:1.
public struct DuomuLiveContentState: Codable, Hashable, Sendable {
    public var kind: String
    public var title: String
    public var summary: String
    public var route: String
    public var decisions: Int
    public var sessions: Int
    public var anomalies: Int
    public var running: Int
    public var completed: Int
    public var progressCompleted: Int?
    public var progressTotal: Int?
    public var updatedAt: Int64
    public var privacy: Bool
    public var decisionId: String?
    public var canAcknowledge: Bool

    public init(
        kind: String,
        title: String = "",
        summary: String = "",
        route: String = DuomuRoutes.home,
        decisions: Int = 0,
        sessions: Int = 0,
        anomalies: Int = 0,
        running: Int = 0,
        completed: Int = 0,
        progressCompleted: Int? = nil,
        progressTotal: Int? = nil,
        updatedAt: Int64 = Int64(Date().timeIntervalSince1970),
        privacy: Bool = false,
        decisionId: String? = nil,
        canAcknowledge: Bool = false
    ) {
        self.kind = kind
        self.title = title
        self.summary = summary
        self.route = route
        self.decisions = decisions
        self.sessions = sessions
        self.anomalies = anomalies
        self.running = running
        self.completed = completed
        self.progressCompleted = progressCompleted
        self.progressTotal = progressTotal
        self.updatedAt = updatedAt
        self.privacy = privacy
        self.decisionId = decisionId
        self.canAcknowledge = canAcknowledge
    }

    enum CodingKeys: String, CodingKey {
        case kind
        case title
        case summary
        case route
        case decisions
        case sessions
        case anomalies
        case running
        case completed
        case progressCompleted = "progress_completed"
        case progressTotal = "progress_total"
        case updatedAt = "updated_at"
        case privacy
        case decisionId = "decision_id"
        case canAcknowledge = "can_acknowledge"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.kind = try c.decodeIfPresent(String.self, forKey: .kind) ?? "idle"
        self.title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
        self.summary = try c.decodeIfPresent(String.self, forKey: .summary) ?? ""
        let decodedRoute = try c.decodeIfPresent(String.self, forKey: .route) ?? ""
        self.route = decodedRoute.isEmpty ? DuomuRoutes.home : decodedRoute
        self.decisions = try c.decodeIfPresent(Int.self, forKey: .decisions) ?? 0
        self.sessions = try c.decodeIfPresent(Int.self, forKey: .sessions) ?? 0
        self.anomalies = try c.decodeIfPresent(Int.self, forKey: .anomalies) ?? 0
        self.running = try c.decodeIfPresent(Int.self, forKey: .running) ?? 0
        self.completed = try c.decodeIfPresent(Int.self, forKey: .completed) ?? 0
        let pc = try c.decodeIfPresent(Int.self, forKey: .progressCompleted)
        let pt = try c.decodeIfPresent(Int.self, forKey: .progressTotal)
        self.progressCompleted = (pt ?? 0) > 0 ? pc : nil
        self.progressTotal = (pt ?? 0) > 0 ? pt : nil
        self.updatedAt = try c.decodeIfPresent(Int64.self, forKey: .updatedAt) ?? Int64(Date().timeIntervalSince1970)
        self.privacy = try c.decodeIfPresent(Bool.self, forKey: .privacy) ?? false
        self.decisionId = try c.decodeIfPresent(String.self, forKey: .decisionId)
        self.canAcknowledge = try c.decodeIfPresent(Bool.self, forKey: .canAcknowledge) ?? false
    }

    public func needsUpdate(from current: Self, now: Date = Date()) -> Bool {
        var content = self
        content.updatedAt = current.updatedAt
        if content != current { return true }
        if updatedAt == current.updatedAt { return false }
        // Renew identical content before it goes stale without sending an ActivityKit
        // update for each new fetch timestamp.
        let freshnessRenewalInterval = noticeFreshnessSeconds / 4
        return updatedAt < current.updatedAt ||
            now >= current.staleDate ||
            staleDate.timeIntervalSince(current.staleDate) >= freshnessRenewalInterval
    }

    public var staleDate: Date {
        Date(timeIntervalSince1970: TimeInterval(updatedAt)).addingTimeInterval(noticeFreshnessSeconds)
    }

    public var progressFraction: Double? {
        guard let completed = progressCompleted, let total = progressTotal, total > 0 else { return nil }
        return min(max(Double(completed) / Double(total), 0), 1)
    }
}

#if canImport(ActivityKit) && os(iOS)
/// Module-qualified ActivityAttributes type name matches Hub `apns.DefaultAttributesType = "DuomuCore.DuomuActivityAttributes"`.
/// Remote push-to-start sends `attributes: {"source": "duomu", ...}` so `source` decodes cleanly with optional fields.
public struct DuomuActivityAttributes: ActivityAttributes {
    public typealias ContentState = DuomuLiveContentState

    public let source: String
    public let hubOrigin: String?
    public let deviceId: String?

    public init(source: String = "duomu", hubOrigin: String? = nil, deviceId: String? = nil) {
        self.source = source
        self.hubOrigin = hubOrigin
        self.deviceId = deviceId
    }

    enum CodingKeys: String, CodingKey {
        case source
        case hubOrigin = "hub_origin"
        case deviceId = "device_id"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.source = try c.decodeIfPresent(String.self, forKey: .source) ?? "duomu"
        self.hubOrigin = try c.decodeIfPresent(String.self, forKey: .hubOrigin)
        self.deviceId = try c.decodeIfPresent(String.self, forKey: .deviceId)
    }
}
#endif
