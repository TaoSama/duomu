import UIKit
import UserNotifications
import DuomuCore

extension Notification.Name {
    static let duomuDidReceiveAPNsDeviceToken = Notification.Name("duomu.apns.deviceToken")
    static let duomuDidReceiveRemoteRoute = Notification.Name("duomu.apns.route")
}

/// Coordinates UIApplicationDelegate callbacks with `AppState` so early device tokens are
/// never lost before observers attach and silent-push background wakeups measure their budget
/// from notification receipt and wait only for core snapshot + Live Activity publication.
@MainActor
final class AppDelegateBridge {
    typealias RemoteRefreshHandler = (SilentPushRefreshBudget) async -> UIBackgroundFetchResult

    static let shared = AppDelegateBridge()

    private(set) var latestDeviceTokenHex: String?
    private(set) var remoteRefreshHandler: RemoteRefreshHandler?
    private var handlerWaiters: [UInt64: CheckedContinuation<RemoteRefreshHandler?, Never>] = [:]
    private var nextWaiterID: UInt64 = 0

    private init() {}

    func recordDeviceToken(_ hex: String) {
        let normalized = hex.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !normalized.isEmpty else { return }
        latestDeviceTokenHex = normalized
    }

    func installRemoteRefreshHandler(_ handler: @escaping RemoteRefreshHandler) {
        remoteRefreshHandler = handler
        let waiters = handlerWaiters
        handlerWaiters.removeAll()
        for continuation in waiters.values {
            continuation.resume(returning: handler)
        }
    }

    func waitForRemoteRefreshHandler(budget: SilentPushRefreshBudget) async -> RemoteRefreshHandler? {
        if let handler = remoteRefreshHandler {
            return handler
        }
        let maxWait = min(budget.remainingSeconds(), 3.0)
        guard maxWait > 0.05 else { return nil }
        return await withCheckedContinuation { continuation in
            nextWaiterID &+= 1
            let id = nextWaiterID
            handlerWaiters[id] = continuation
            Task { @MainActor [weak self] in
                do {
                    try await Task.sleep(for: .seconds(maxWait))
                } catch {
                    return
                }
                guard let self, let pending = self.handlerWaiters.removeValue(forKey: id) else { return }
                pending.resume(returning: self.remoteRefreshHandler)
            }
        }
    }
}

final class AppDelegate: NSObject, UIApplicationDelegate, UNUserNotificationCenterDelegate {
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
        let budget = SilentPushRefreshBudget()
        Task { @MainActor in
            guard let handler = await AppDelegateBridge.shared.waitForRemoteRefreshHandler(budget: budget) else {
                completionHandler(budget.remainingSeconds() > 0 ? .noData : .failed)
                return
            }
            completionHandler(await handler(budget))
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
