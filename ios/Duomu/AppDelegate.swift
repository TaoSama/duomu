import UIKit
import UserNotifications
import DuomuCore

extension Notification.Name {
    static let duomuDidReceiveAPNsDeviceToken = Notification.Name("duomu.apns.deviceToken")
    static let duomuDidReceiveRemoteRoute = Notification.Name("duomu.apns.route")
    static let duomuDidReceiveRemoteRefresh = Notification.Name("duomu.apns.refresh")
}

/// Coordinates UIApplicationDelegate callbacks with `AppState` so early device tokens are
/// never lost before observers attach and silent-push background wakeups wait for sync +
/// Live Activity updates before invoking iOS's `fetchCompletionHandler`.
@MainActor
final class AppDelegateBridge {
    static let shared = AppDelegateBridge()

    private(set) var latestDeviceTokenHex: String?
    var remoteRefreshHandler: (() async -> UIBackgroundFetchResult)?

    private init() {}

    func recordDeviceToken(_ hex: String) {
        let normalized = hex.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !normalized.isEmpty else { return }
        latestDeviceTokenHex = normalized
    }
}

private final class OnceFetchCompletion: @unchecked Sendable {
    private let lock = NSLock()
    private var completed = false
    private let handler: (UIBackgroundFetchResult) -> Void

    init(_ handler: @escaping (UIBackgroundFetchResult) -> Void) {
        self.handler = handler
    }

    func finish(_ result: UIBackgroundFetchResult) {
        let shouldRun = lock.withLock { () -> Bool in
            guard !completed else { return false }
            completed = true
            return true
        }
        guard shouldRun else { return }
        if Thread.isMainThread {
            handler(result)
        } else {
            DispatchQueue.main.async { [handler] in
                handler(result)
            }
        }
    }
}

final class AppDelegate: NSObject, UIApplicationDelegate, UNUserNotificationCenterDelegate {
    private static let silentPushWatchdogSeconds: TimeInterval = 25

    func application(
        _ application: UIApplication,
        didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]? = nil
    ) -> Bool {
        UNUserNotificationCenter.current().delegate = self
        return true
    }

    func application(
        _ application: UIApplication,
        didRegisterForRemoteNotificationsWithDeviceToken deviceToken: Data
    ) {
        let hex = deviceToken.hexTokenString
        Task { @MainActor in
            AppDelegateBridge.shared.recordDeviceToken(hex)
        }
        NotificationCenter.default.post(
            name: .duomuDidReceiveAPNsDeviceToken,
            object: nil,
            userInfo: ["token": hex]
        )
    }

    func application(
        _ application: UIApplication,
        didFailToRegisterForRemoteNotificationsWithError error: Error
    ) {
        // Registration may fail on Simulator or before push entitlements are provisioned;
        // foreground SSE + BGAppRefresh continue working seamlessly.
    }

    func application(
        _ application: UIApplication,
        didReceiveRemoteNotification userInfo: [AnyHashable: Any],
        fetchCompletionHandler completionHandler: @escaping (UIBackgroundFetchResult) -> Void
    ) {
        let once = OnceFetchCompletion(completionHandler)
        Task { @MainActor in
            guard let handler = AppDelegateBridge.shared.remoteRefreshHandler else {
                NotificationCenter.default.post(name: .duomuDidReceiveRemoteRefresh, object: nil, userInfo: userInfo)
                once.finish(.noData)
                return
            }

            let watchdog = Task {
                try? await Task.sleep(nanoseconds: UInt64(Self.silentPushWatchdogSeconds * 1_000_000_000))
                once.finish(.failed)
            }
            let result = await handler()
            watchdog.cancel()
            once.finish(result)
        }
    }

    func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        willPresent notification: UNNotification
    ) async -> UNNotificationPresentationOptions {
        [.banner, .sound, .badge]
    }

    func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        didReceive response: UNNotificationResponse
    ) async {
        let userInfo = response.notification.request.content.userInfo
        // Match Hub APNs payload (`root["duomu"] = {hash, decision_id, pane_id}`) and top-level fallbacks.
        let duomuDict = userInfo["duomu"] as? [AnyHashable: Any]
        let rawRoute: String? =
            (duomuDict?["hash"] as? String) ??
            (duomuDict?["decision_id"] as? String).flatMap { DuomuRoutes.decision($0) } ??
            (duomuDict?["pane_id"] as? String).flatMap { DuomuRoutes.paneDecision($0) } ??
            (userInfo["hash"] as? String) ??
            (userInfo["route"] as? String)

        if let rawRoute, DuomuRoutes.isValid(rawRoute) {
            NotificationCenter.default.post(
                name: .duomuDidReceiveRemoteRoute,
                object: nil,
                userInfo: ["route": rawRoute]
            )
        }
    }
}
