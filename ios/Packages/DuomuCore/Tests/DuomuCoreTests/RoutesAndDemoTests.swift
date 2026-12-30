import XCTest
@testable import DuomuCore

final class RoutesAndDemoTests: XCTestCase {
    func testRouteValidationAndDeepLinks() throws {
        let decisionRoute = try XCTUnwrap(DuomuRoutes.decision("e123"))
        XCTAssertEqual(decisionRoute, "#/d/e123")
        XCTAssertTrue(DuomuRoutes.isValid(decisionRoute))
        XCTAssertFalse(DuomuRoutes.isValid("#/d/invalid"))
        XCTAssertFalse(DuomuRoutes.isValid("#/auto/memory?file=../etc/passwd"))

        let deepURL = try XCTUnwrap(DuomuRoutes.deepLinkURL(route: decisionRoute))
        XCTAssertEqual(DuomuRoutes.parseDeepLink(deepURL), decisionRoute)

        let webURL = try XCTUnwrap(DuomuRoutes.webURL(origin: "https://hub.example.org", route: decisionRoute))
        XCTAssertEqual(webURL.absoluteString, "https://hub.example.org/#/d/e123")
    }

    func testMainChatIsAcceptedUnderBothNames() {
        for main in ["#/collie", "#/duomu"] {
            for rest in ["", "?entry=e12", "?delivery=tasks%2Fa%20b.md"] {
                XCTAssertTrue(DuomuRoutes.isValid(main + rest), main + rest)
                XCTAssertEqual(DuomuRoutes.normalized(main + rest), DuomuRoutes.home + rest)
            }
            for rest in ["x", "/x", "?entry=x", "?entry=e1&delivery=a", "?delivery=tasks%2F..%2Fa.md"] {
                XCTAssertFalse(DuomuRoutes.isValid(main + rest), main + rest)
            }
        }
    }

    func testWorkbenchAndStandaloneInboxDeepLinksReachTheirPages() throws {
        let origin = "https://hub.example.org"
        let routes = [
            (DuomuRoutes.workbench, "#/wb"),
            (DuomuRoutes.workbenchMessages, "#/wb/_/messages"),
            (DuomuRoutes.completed, "#/wb/_/completed/all"),
            (DuomuRoutes.inbox, "#/auto/inbox")
        ]
        for (route, expected) in routes {
            let deepLink = try XCTUnwrap(DuomuRoutes.deepLinkURL(route: route))
            XCTAssertEqual(DuomuRoutes.parseDeepLink(deepLink), expected)
            let webURL = try XCTUnwrap(DuomuRoutes.webURL(origin: origin, route: route))
            XCTAssertEqual(webURL.absoluteString, origin + "/" + expected)
        }
        XCTAssertFalse(DuomuRoutes.isValid("#/wb/_/messages?redirect=https://example.org"))
    }

    func testUnreadBadgeCountsFeishuAndWeChatConversations() {
        let dashboard = Dashboard(inbox: [
            InboxItem(id: "larkx:team", channel: "larkx", unread: 4),
            InboxItem(id: "wechat:direct", channel: "wechat", unread: 2),
            InboxItem(id: "larkx:muted", channel: "larkx", unread: 7, muted: true),
            InboxItem(id: "larkx:mention", channel: "larkx", atMe: true),
            InboxItem(id: "github:pr_42", channel: "github", unread: 1)
        ])
        XCTAssertEqual(dashboard.unreadCount, 2)
        XCTAssertEqual(dashboard.inboxCounts.attentionItems, 5)
    }

    func testDemoHubClientResolvesAndResetsDecisions() async throws {
        let demo = DemoHubClient()
        let initial = try await demo.fetchDashboard(DemoHubClient.demoCredentials)
        XCTAssertEqual(initial.pending.count, 2)
        XCTAssertEqual(initial.blocked.count, 1)

        try await demo.submitDecision(DemoHubClient.demoCredentials, id: "e1002", choice: nil, reply: nil)
        let afterAck = try await demo.fetchDashboard(DemoHubClient.demoCredentials)
        XCTAssertEqual(afterAck.pending.count, 1)

        demo.reset()
        let restored = try await demo.fetchDashboard(DemoHubClient.demoCredentials)
        XCTAssertEqual(restored.pending.count, 2)
    }

    func testSnapshotProjectionProjectsCoreFeeds() {
        let now = Date()
        let superView: [String: Any] = [
            "pending": [
                ["id": "e50", "summary": "确认发布", "task": "release", "check": true, "at": ISO8601DateFormatter().string(from: now)]
            ],
            "workers": [],
            "leaders": [],
            "workbench": true
        ]
        let state: [String: Any] = [
            "ok": true,
            "agents": [],
            "machines": [
                ["id": "hub", "name": "hub-primary", "local": true, "online": true]
            ]
        ]
        let dashboard = SnapshotProjection.project(
            superView: superView,
            state: state,
            lastGoodState: state,
            pendingFetchedAt: now,
            stateFetchedAt: now,
            now: now
        )
        XCTAssertEqual(dashboard.pending.count, 1)
        XCTAssertEqual(dashboard.pending.first?.id, "e50")
        XCTAssertEqual(dashboard.nodes.count, 1)
        XCTAssertTrue(dashboard.nodes.first?.online == true)
    }
}
