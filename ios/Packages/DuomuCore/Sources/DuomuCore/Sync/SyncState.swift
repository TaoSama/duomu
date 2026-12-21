import Foundation

public enum SyncStatus: String, Codable, Equatable, Sendable {
    case unpaired
    case connecting
    case synced
    case offline
}

public enum AppThemeMode: String, Codable, CaseIterable, Identifiable, Sendable {
    case system
    case light
    case dark

    public var id: String { rawValue }
}

public struct AppPreferences: Codable, Equatable, Sendable {
    public var liveActivityEnabled: Bool
    public var liveRunningEnabled: Bool
    public var lockscreenPrivacyEnabled: Bool
    public var remotePushEnabled: Bool
    public var themeMode: AppThemeMode
    public var hasShownBrowserLoginTip: Bool

    public init(
        liveActivityEnabled: Bool = true,
        liveRunningEnabled: Bool = true,
        lockscreenPrivacyEnabled: Bool = true,
        remotePushEnabled: Bool = true,
        themeMode: AppThemeMode = .system,
        hasShownBrowserLoginTip: Bool = false
    ) {
        self.liveActivityEnabled = liveActivityEnabled
        self.liveRunningEnabled = liveRunningEnabled
        self.lockscreenPrivacyEnabled = lockscreenPrivacyEnabled
        self.remotePushEnabled = remotePushEnabled
        self.themeMode = themeMode
        self.hasShownBrowserLoginTip = hasShownBrowserLoginTip
    }
}

public enum SyncPolicy {
    public static let dashboardAskDetailLimit = 4
    public static let unauthorizedRecheckDelaySeconds: TimeInterval = 3
    public static let activeResyncIntervalSeconds: TimeInterval = 3
    public static let recoveryResyncIntervalSeconds: TimeInterval = 10
    public static let idleResyncIntervalSeconds: TimeInterval = 25
    public static let sseReconnectBaseDelaySeconds: TimeInterval = 2
    public static let sseReconnectMaxDelaySeconds: TimeInterval = 30
    public static let sseSyncDebounceSeconds: TimeInterval = 0.25
    public static let sseSyncMinCooldownSeconds: TimeInterval = 1.5
}
