import Foundation
import XCTest
@testable import DuomuCore

final class IslandRefreshRegressionTests: XCTestCase {
    private final class PartialFeedURLProtocol: URLProtocol {
        private static let lock = NSLock()
        private static var handlers: [String: (Int, [String: Any])] = [:]

        static func setHandlers(_ next: [String: (Int, [String: Any])]) {
            lock.withLock { handlers = next }
        }

        private static func response(for path: String) -> (Int, [String: Any])? {
            lock.withLock { handlers[path] }
        }

        override class func canInit(with request: URLRequest) -> Bool {
            request.url?.host == "partial-feed-test.example.com"
        }

        override class func canonicalRequest(for request: URLRequest) -> URLRequest {
            request
        }

        override func startLoading() {
            guard let url = request.url else {
                client?.urlProtocol(self, didFailWithError: URLError(.badURL))
                return
            }
            let (status, body) = Self.response(for: url.path) ?? (503, ["error": "unavailable"])
            let data = (try? JSONSerialization.data(withJSONObject: body)) ?? Data("{}".utf8)
            guard let resp = HTTPURLResponse(
                url: url,
                statusCode: status,
                httpVersion: "HTTP/1.1",
                headerFields: ["Content-Type": "application/json"]
            ) else {
                client?.urlProtocol(self, didFailWithError: URLError(.badServerResponse))
                return
            }
            client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: data)
            client?.urlProtocolDidFinishLoading(self)
        }

        override func stopLoading() {}
    }

    func testStatusCountsExcludesArchivedBlockedPanes() {
        let now = Date()
        let dashboard = Dashboard(
            pending: [],
            blocked: [
                BlockedPane(id: "pane-archived", title: "Old", summary: "Done", archived: true, statusFetchedAt: now),
                BlockedPane(id: "pane-active", title: "Live", summary: "Confirm?", archived: false, statusFetchedAt: now)
            ],
            stateFetchedAt: now
        )
        XCTAssertEqual(dashboard.activeBlocked.count, 1)
        XCTAssertEqual(dashboard.statusCounts.awaitingReply, 1)
        XCTAssertEqual(dashboard.statusCounts.attentionTotal, 1)
    }

    func testSnapshotProjectionExcludesClosedTasksFromOpenTaskCount() {
        let now = Date(timeIntervalSince1970: 1_765_200_000)
        let memory: [String: Any] = [
            "files": [
                ["name": "tasks/open-a.md", "text": "# Active A\n- 目标：做 A"],
                ["name": "tasks/closed-before-move.md", "text": "# Closed B\n- 目标：已关闭"],
                ["name": "tasks/open-a.md", "text": "# Duplicate A"]
            ],
            "followup": [
                "tasks/open-a.md": ["status": "active"],
                "tasks/closed-before-move.md": [
                    "status": "closed",
                    "closed_at": "2026-12-21T05:00:00Z"
                ]
            ]
        ]

        let dashboard = SnapshotProjection.project(
            memory: memory,
            tasksFetchedAt: now,
            now: now
        )
        XCTAssertEqual(dashboard.tasks.count, 1)
        XCTAssertEqual(dashboard.openTaskCount, 1)
        XCTAssertEqual(dashboard.statusCounts.inProgress, 1)
    }

    func testSSEParserDispatchesNamedEmptyPingAndTimersVersion() throws {
        var parser = SSEParser()
        let stream = [
            "event: ping",
            "data: ",
            "",
            "event: timers-version",
            "data: \"t-42\"",
            "",
            ""
        ].joined(separator: "\n")

        let events = try parser.feedBytes(stream.utf8)
        XCTAssertEqual(events.count, 2)
        XCTAssertEqual(events.first, HubSSEEvent(type: "ping", rawData: "{}"))
        XCTAssertEqual(events.last, HubSSEEvent(type: "timers-version", rawData: "t-42"))
    }

    func testFetchDashboardDoesNotFailEntireSyncWhenStateEndpointIsUnavailable() async throws {
        PartialFeedURLProtocol.setHandlers([
            "/api/super": (200, [
                "pending": [
                    ["id": "e901", "summary": "需要确认", "task": "worker-1", "check": true]
                ],
                "workers": []
            ]),
            "/api/state": (503, ["error": "herdr busy"]),
            "/api/super/memory": (200, [
                "files": [["name": "tasks/work-1.md", "text": "# Work 1"]]
            ]),
            "/api/super/tasks/completed": (200, ["tasks": []]),
            "/api/inbox": (200, ["convs": []]),
            "/api/super/timers": (200, ["timers": []])
        ])
        defer { PartialFeedURLProtocol.setHandlers([:]) }

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [PartialFeedURLProtocol.self]
        let client = HubClient(configuration: config)
        let creds = HubCredentials(
            origin: "https://partial-feed-test.example.com",
            deviceId: "dev-partial-1",
            token: "tok-partial-12345678",
            deviceName: "Test iPhone"
        )

        let dashboard = try await client.fetchDashboard(creds)
        XCTAssertEqual(dashboard.pending.map(\.id), ["e901"])
        XCTAssertNotNil(dashboard.pendingFetchedAt)
        XCTAssertNil(dashboard.stateFetchedAt)
        XCTAssertEqual(dashboard.openTaskCount, 1)
    }

    func testSendAPNsTestSurfacesHubErrorMessageOn503() async throws {
        PartialFeedURLProtocol.setHandlers([
            "/api/push/apns/test": (503, ["error": "APNs 未启用。请在 Hub 配置直连凭证或中继地址。"])
        ])
        defer { PartialFeedURLProtocol.setHandlers([:]) }

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [PartialFeedURLProtocol.self]
        let client = HubClient(configuration: config)
        let creds = HubCredentials(
            origin: "https://partial-feed-test.example.com",
            deviceId: "dev-apns-1",
            token: "tok-apns-12345678",
            deviceName: "Test iPhone"
        )

        let result = try await client.sendAPNsTest(creds, deviceToken: nil)
        XCTAssertFalse(result.ok)
        XCTAssertEqual(result.detail, "APNs 未启用。请在 Hub 配置直连凭证或中继地址。")
    }
}
