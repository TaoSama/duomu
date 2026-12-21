import Foundation
import DuomuCore

/// Synchronizes iOS APNs tokens (standard alert device token, iOS 17.2+ ActivityKit push-to-start token,
/// and active Live Activity push update token + activity ID) with the paired Hub's `/api/push/apns/*` endpoints.
/// All network mutations are strictly serialized per pairing session by `APNsSyncCoordinator`.
@MainActor
final class APNsSyncManager: ObservableObject {
    @Published private(set) var deviceTokenHex: String?
    @Published private(set) var pushToStartTokenHex: String?
    @Published private(set) var activityUpdateTokenHex: String?
    @Published private(set) var activeActivityId: String?
    @Published private(set) var status: APNsSyncStatus = .idle

    private let coordinator = APNsSyncCoordinator()
    private var activityTokenRevision: UInt64 = 0
    private var activityTokenUpdate: (revision: UInt64, directive: LiveActivityTokenDirective)?
    private var minValidSessionID: Int = 0
    private var sessionEpoch: Int = 0

    func primeInitialSession(_ sessionID: Int) {
        guard sessionID >= minValidSessionID else { return }
        if sessionID > minValidSessionID {
            minValidSessionID = sessionID
            sessionEpoch += 1
        }
        Task { await coordinator.activateSession(sessionID) }
    }

    func updateDeviceToken(_ tokenHex: String) {
        let normalized = tokenHex.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !normalized.isEmpty, normalized != deviceTokenHex else { return }
        deviceTokenHex = normalized
        Task { _ = await coordinator.updateDeviceToken(normalized) }
    }

    func updatePushToStartToken(_ tokenHex: String) {
        let normalized = tokenHex.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !normalized.isEmpty, normalized != pushToStartTokenHex else { return }
        pushToStartTokenHex = normalized
        Task { _ = await coordinator.updatePushToStartToken(normalized) }
    }

    func updateActivityUpdateToken(_ tokenHex: String, activityId: String, forSessionID sessionID: Int) {
        guard sessionID >= minValidSessionID else { return }
        activityUpdateTokenHex = tokenHex
        activeActivityId = activityId
        activityTokenRevision += 1
        activityTokenUpdate = (activityTokenRevision, .register(activityId: activityId, tokenHex: tokenHex))
    }

    func markNoActiveLiveActivity(forSessionID sessionID: Int) {
        guard sessionID >= minValidSessionID else { return }
        activityUpdateTokenHex = nil
        activeActivityId = nil
        activityTokenRevision += 1
        activityTokenUpdate = (activityTokenRevision, .clearOnHub)
    }

    func activateSession(_ sessionID: Int) async {
        guard sessionID >= minValidSessionID else { return }
        if sessionID > minValidSessionID {
            minValidSessionID = sessionID
            activityUpdateTokenHex = nil
            activeActivityId = nil
            status = .idle
        }
        sessionEpoch += 1
        let epoch = sessionEpoch
        activityTokenUpdate = nil
        await coordinator.activateSession(sessionID)
        if sessionEpoch == epoch {
            let state = await coordinator.currentState()
            apply(state)
        }
    }

    /// Synchronously clears local per-session APNs activity state BEFORE the first unpair `await`.
    /// Generation-isolated: if a newer session has already activated, this is a strict no-op.
    func endLocalSession(oldSessionID: Int, nextValidSessionID: Int) {
        let targetValid = max(oldSessionID + 1, nextValidSessionID)
        guard targetValid > minValidSessionID else { return }
        minValidSessionID = targetValid
        sessionEpoch += 1
        activityUpdateTokenHex = nil
        activeActivityId = nil
        activityTokenUpdate = nil
        status = .idle
    }

    func endCoordinatorSessionLocally(sessionID: Int) async {
        let epoch = sessionEpoch
        let state = await coordinator.endSessionLocally(sessionID: sessionID)
        if sessionEpoch == epoch && sessionID < minValidSessionID && minValidSessionID <= sessionID + 1 {
            apply(state)
        }
    }

    func syncIfNeeded(
        sessionID: Int,
        credentials: HubCredentials?,
        transport: HubTransportProtocol,
        alertsEnabled: Bool,
        liveActivityEnabled: Bool,
        liveRunningEnabled: Bool = true,
        privacyLockscreen: Bool,
        force: Bool = false,
        respectRetryBackoff: Bool = false
    ) async {
        guard sessionID >= minValidSessionID else { return }
        let epoch = sessionEpoch
        // Forward device-level tokens before sending the current activity directive.
        if let deviceTokenHex {
            _ = await coordinator.updateDeviceToken(deviceTokenHex)
        }
        if let pushToStartTokenHex {
            _ = await coordinator.updatePushToStartToken(pushToStartTokenHex)
        }
        guard sessionID >= minValidSessionID, sessionEpoch == epoch else { return }

        let prefs = APNsSyncCoordinator.PreferencesSnapshot(
            alertsEnabled: alertsEnabled,
            liveActivityEnabled: liveActivityEnabled,
            liveRunningEnabled: liveRunningEnabled,
            privacyLockscreen: privacyLockscreen
        )
        let state = await coordinator.sync(
            sessionID: sessionID,
            credentials: credentials,
            transport: transport,
            preferences: prefs,
            activityUpdate: activityTokenUpdate,
            force: force,
            respectRetryBackoff: respectRetryBackoff
        )
        if sessionID >= minValidSessionID && sessionEpoch == epoch {
            apply(state)
        }
    }

    func unregisterAndEndSession(
        sessionID: Int,
        credentials: HubCredentials?,
        transport: HubTransportProtocol
    ) async {
        let wasCurrent = sessionID >= minValidSessionID
        if wasCurrent {
            minValidSessionID = sessionID + 1
            sessionEpoch += 1
            activityUpdateTokenHex = nil
            activeActivityId = nil
            activityTokenUpdate = nil
            status = .idle
        }
        let epoch = sessionEpoch
        let state = await coordinator.unregisterAndEndSession(
            sessionID: sessionID,
            credentials: credentials,
            transport: transport
        )
        // Never overwrite `@Published` state if this session was already superseded before or
        // during the network unregister await (e.g. user paired a new Hub mid-teardown).
        if wasCurrent && sessionEpoch == epoch {
            apply(state)
        }
    }

    func unregisterOldHubAPNs(
        sessionID: Int,
        credentials: HubCredentials?,
        transport: HubTransportProtocol
    ) async {
        await unregisterAndEndSession(
            sessionID: sessionID,
            credentials: credentials,
            transport: transport
        )
    }

    func sendTestPush(credentials: HubCredentials, transport: HubTransportProtocol) async -> APNsTestResult {
        do {
            return try await transport.sendAPNsTest(credentials, deviceToken: deviceTokenHex)
        } catch let error as HubClientError where error.isNotFoundOrUnsupported {
            return APNsTestResult(
                ok: false,
                detail: String(localized: "apns.test.unsupported", defaultValue: "当前 Hub 未启用 APNs 推送接口")
            )
        } catch {
            return APNsTestResult(ok: false, detail: error.localizedDescription)
        }
    }

    private func apply(_ snapshot: APNsSyncCoordinator.StateSnapshot) {
        // Token callbacks remain authoritative while an older network request is suspended.
        status = snapshot.status
    }
}
