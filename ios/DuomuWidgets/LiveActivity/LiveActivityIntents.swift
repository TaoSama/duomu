import Foundation
import AppIntents
import WidgetKit
import DuomuCore
#if canImport(ActivityKit) && os(iOS)
import ActivityKit
#endif

/// Interactive Live Activity intent for acknowledging a check-type decision directly from
/// the Expanded Dynamic Island, Lock Screen Live Activity, or Home Screen Widget.
/// Compiled into BOTH `Duomu` (where iOS executes `LiveActivityIntent`) and `DuomuWidgets`.
struct AcknowledgeDecisionLiveIntent: LiveActivityIntent {
    static var title: LocalizedStringResource = "确认已看"
    static var description = IntentDescription("快速将待查看事项标记为已看")

    @Parameter(title: "Decision ID")
    var decisionId: String

    @Parameter(title: "Hub Origin")
    var expectedOrigin: String

    @Parameter(title: "Device ID")
    var expectedDeviceId: String

    init() {
        self.decisionId = ""
        self.expectedOrigin = ""
        self.expectedDeviceId = ""
    }

    init(decisionId: String, expectedOrigin: String, expectedDeviceId: String) {
        self.decisionId = decisionId
        self.expectedOrigin = expectedOrigin
        self.expectedDeviceId = expectedDeviceId
    }

    func perform() async throws -> some IntentResult {
        let targetOrigin = expectedOrigin
        let targetDeviceId = expectedDeviceId
        let keychain = KeychainCredentialStore()
        let executor = QuickAckExecutor(
            snapshotStore: SharedSnapshotStore(),
            readCurrentCredentials: { keychain.load() },
            transport: HubClient(),
            onCommitted: { WidgetCenter.shared.reloadAllTimelines() },
            onSnapshotCommitted: { snapshot in
                await Self.reconcileLiveActivities(
                    snapshot: snapshot,
                    expectedOrigin: targetOrigin,
                    expectedDeviceId: targetDeviceId
                )
            }
        )
        _ = await executor.execute(
            decisionId: decisionId,
            expectedOrigin: targetOrigin,
            expectedDeviceId: targetDeviceId
        )
        return .result()
    }

    private static func reconcileLiveActivities(
        snapshot: SharedDashboardSnapshot,
        expectedOrigin: String,
        expectedDeviceId: String
    ) async {
        #if canImport(ActivityKit) && os(iOS)
        let privacy = SharedPrivacyStore().loadLockscreenPrivacy()
        let now = Date()
        let noticePlan = LiveNoticePolicy.plan(
            dashboard: snapshot.dashboard,
            liveEnabled: snapshot.liveActivityEnabled,
            liveRunningEnabled: snapshot.liveRunningEnabled,
            now: now
        )
        let contentState = LiveNoticePolicy.makeContentState(
            dashboard: snapshot.dashboard,
            plan: noticePlan,
            privacyLockscreen: privacy
        )
        let matching = Activity<DuomuActivityAttributes>.activities.filter { activity in
            switch activity.activityState {
            case .active, .stale, .pending:
                return LiveActivityReconciliation.matchesScope(
                    hubOrigin: activity.attributes.hubOrigin,
                    deviceId: activity.attributes.deviceId,
                    expectedOrigin: expectedOrigin,
                    expectedDeviceId: expectedDeviceId
                )
            case .ended, .dismissed:
                return false
            @unknown default:
                return false
            }
        }
        guard !matching.isEmpty else { return }

        if let contentState {
            let content = ActivityContent(state: contentState, staleDate: contentState.staleDate)
            for activity in matching {
                await activity.update(content)
            }
        } else if noticePlan.canWithdrawPrimary {
            for activity in matching {
                await activity.end(nil, dismissalPolicy: .immediate)
            }
        }
        #endif
    }
}
