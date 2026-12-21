import XCTest
@testable import DuomuCore

final class ActivityTokenRegistrationTests: XCTestCase {
    func testDelayedRegistrationCannotReplaceLatestActivityDirective() async {
        let coordinator = APNsSyncCoordinator(environment: .sandbox)
        let transport = DemoHubClient()
        let preferences = APNsSyncCoordinator.PreferencesSnapshot(
            alertsEnabled: true, liveActivityEnabled: true, privacyLockscreen: true
        )
        let registered = await coordinator.sync(
            sessionID: 1, credentials: nil, transport: transport, preferences: preferences,
            activityUpdate: (1, .register(activityId: "old", tokenHex: "aa11"))
        )
        XCTAssertEqual(registered.activeActivityId, "old")

        _ = await coordinator.sync(
            sessionID: 1, credentials: nil, transport: transport, preferences: preferences,
            activityUpdate: (3, .clearOnHub)
        )
        let stale = await coordinator.sync(
            sessionID: 1, credentials: nil, transport: transport, preferences: preferences,
            activityUpdate: (2, .register(activityId: "late", tokenHex: "bb22"))
        )
        XCTAssertNil(stale.activeActivityId)
        XCTAssertNil(stale.activityUpdateTokenHex)

        let replacement = await coordinator.sync(
            sessionID: 1, credentials: nil, transport: transport, preferences: preferences,
            activityUpdate: (4, .register(activityId: "new", tokenHex: "cc33"))
        )
        XCTAssertEqual(replacement.activeActivityId, "new")
    }
}
