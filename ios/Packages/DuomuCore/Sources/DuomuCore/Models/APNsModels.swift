import Foundation

public enum APNsEnvironment: String, Codable, Equatable, Sendable {
    case sandbox
    case production

    public static var current: APNsEnvironment {
        #if DEBUG
        return .sandbox
        #else
        return .production
        #endif
    }
}

/// Request payload for `POST /api/push/apns/register`.
/// Matches Hub `internal/duomu/apnsapi.go` (`apnsRegisterBody`) verbatim.
public struct APNsRegistrationPayload: Codable, Equatable, Sendable {
    public let deviceToken: String?
    public let activityPushToStartToken: String?
    public let activityUpdateToken: String?
    public let activityId: String?
    public let environment: APNsEnvironment
    public let bundleId: String?
    public let hubOrigin: String?
    public let privacyLockscreen: Bool
    public let liveActivityEnabled: Bool
    public let liveRunningEnabled: Bool
    public let alertsEnabled: Bool
    public let clearActivityUpdate: Bool

    public init(
        deviceToken: String? = nil,
        activityPushToStartToken: String? = nil,
        activityUpdateToken: String? = nil,
        activityId: String? = nil,
        environment: APNsEnvironment = .current,
        bundleId: String? = nil,
        hubOrigin: String? = nil,
        privacyLockscreen: Bool = false,
        liveActivityEnabled: Bool = true,
        liveRunningEnabled: Bool = true,
        alertsEnabled: Bool = true,
        clearActivityUpdate: Bool = false
    ) {
        self.deviceToken = deviceToken
        self.activityPushToStartToken = activityPushToStartToken
        self.activityUpdateToken = activityUpdateToken
        self.activityId = activityId
        self.environment = environment
        self.bundleId = bundleId
        self.hubOrigin = hubOrigin
        self.privacyLockscreen = privacyLockscreen
        self.liveActivityEnabled = liveActivityEnabled
        self.liveRunningEnabled = liveRunningEnabled
        self.alertsEnabled = alertsEnabled
        self.clearActivityUpdate = clearActivityUpdate
    }

    enum CodingKeys: String, CodingKey {
        case deviceToken = "device_token"
        case activityPushToStartToken = "activity_push_to_start_token"
        case activityUpdateToken = "activity_update_token"
        case activityId = "activity_id"
        case environment
        case bundleId = "bundle_id"
        case hubOrigin = "hub_origin"
        case privacyLockscreen = "privacy_lockscreen"
        case liveActivityEnabled = "live_activity_enabled"
        case liveRunningEnabled = "live_running_enabled"
        case alertsEnabled = "alerts_enabled"
        case clearActivityUpdate = "clear_activity_update"
    }

    public var hasAnyToken: Bool {
        !(deviceToken ?? "").isEmpty ||
        !(activityPushToStartToken ?? "").isEmpty ||
        !(activityUpdateToken ?? "").isEmpty
    }
}

public enum APNsSyncStatus: Equatable, Sendable {
    case idle
    case registering
    case registered(Date)
    case unsupportedOnHub
    case failed(String)
}

public struct APNsTestResult: Equatable, Sendable {
    public let ok: Bool
    public let detail: String

    public init(ok: Bool, detail: String) {
        self.ok = ok
        self.detail = detail
    }
}

public extension Data {
    /// Converts APNs raw device / activity push token bytes into lowercase hexadecimal string.
    var hexTokenString: String {
        map { String(format: "%02x", $0) }.joined()
    }
}
