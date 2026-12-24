import Foundation
import XCTest
@testable import DuomuCore

final class IslandRefreshRegressionTests: XCTestCase {
    private final class PartialFeedURLProtocol: URLProtocol {
        private static let lock = NSLock()
        private static var handlers: [String: (Int, [String: Any], TimeInterval)] = [:]

        static func setHandlers(_ next: [String: (Int, [String: Any])]) {
            let mapped = next.mapValues { ($0.0, $0.1, TimeInterval(0)) }
            lock.withLock { handlers = mapped }
        }

        static func setDelayedHandlers(_ next: [String: (Int, [String: Any], TimeInterval)]) {
            lock.withLock { handlers = next }
        }

        private static func response(for path: String) -> (Int, [String: Any], TimeInterval)? {
            lock.withLock { handlers[path] }
        }

        override class func canInit(with request: URLRequest) -> Bool {
            request.url?.host == "partial-feed-test.example.com"
        }

        override class func canonicalRequest(for request: URLRequest) -> URLRequest {
            request
        }

        private var cancelled = false

        override func startLoading() {
            guard let url = request.url else {
                client?.urlProtocol(self, didFailWithError: URLError(.badURL))
                return
            }
            let (status, body, delay) = Self.response(for: url.path) ?? (503, ["error": "unavailable"], 0)
            let deliver = { [weak self] in
                guard let self, !self.cancelled else { return }
                let data = (try? JSONSerialization.data(withJSONObject: body)) ?? Data("{}".utf8)
                guard let resp = HTTPURLResponse(
                    url: url,
                    statusCode: status,
                    httpVersion: "HTTP/1.1",
                    headerFields: ["Content-Type": "application/json"]
                ) else {
                    self.client?.urlProtocol(self, didFailWithError: URLError(.badServerResponse))
                    return
                }
                self.client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
                self.client?.urlProtocol(self, didLoad: data)
                self.client?.urlProtocolDidFinishLoading(self)
            }
            if delay > 0 {
                DispatchQueue.global().asyncAfter(deadline: .now() + delay, execute: deliver)
            } else {
                deliver()
            }
        }

        override func stopLoading() {
            cancelled = true
        }
    }

    private final class StallingSSEURLProtocol: URLProtocol {
        override class func canInit(with request: URLRequest) -> Bool {
            request.url?.host == "stalling-sse-test.example.com"
        }

        override class func canonicalRequest(for request: URLRequest) -> URLRequest {
            request
        }

        override func startLoading() {
            guard let url = request.url,
                  let response = HTTPURLResponse(
                      url: url,
                      statusCode: 200,
                      httpVersion: "HTTP/1.1",
                      headerFields: [
                          "Content-Type": "text/event-stream; charset=utf-8",
                          "X-Duomu-Heartbeat": "10"
                      ]
                  )
            else {
                client?.urlProtocol(self, didFailWithError: URLError(.badServerResponse))
                return
            }
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: Data("event: ping\ndata: \n\n".utf8))
            // Intentionally leave the stream open without further bytes to trigger the idle watchdog.
        }

        override func stopLoading() {}
    }

    private actor SelfHealingAPNSTransport: HubTransportProtocol {
        private(set) var registerPayloads: [APNsRegistrationPayload] = []
        private var nextError: Error?

        func setNextError(_ error: Error?) {
            nextError = error
        }

        func pair(origin: String, code: String, deviceName: String) async throws -> HubCredentials {
            HubCredentials(origin: origin, deviceId: "dev", token: "tok-12345678", deviceName: deviceName)
        }
        func verifySession(_ credentials: HubCredentials) async throws {}
        func fetchDashboard(_ credentials: HubCredentials) async throws -> Dashboard { Dashboard() }
        func fetchDecisionDetail(_ credentials: HubCredentials, id: String) async throws -> [String: Any] { [:] }
        func fetchPending(_ credentials: HubCredentials) async throws -> [PendingDecision] { [] }
        func submitDecision(_ credentials: HubCredentials, id: String, choice: String?, reply: String?) async throws {}
        func revokeDevice(_ credentials: HubCredentials) async throws {}
        func unregisterAPNs(_ credentials: HubCredentials, deviceToken: String?) async throws {}
        func sendAPNsTest(_ credentials: HubCredentials, deviceToken: String?) async throws -> APNsTestResult {
            APNsTestResult(ok: true, detail: "ok")
        }
        func cancelAutoPick(_ credentials: HubCredentials, id: String) async throws {}
        func fetchAutoPickReceipts(_ credentials: HubCredentials, after cursor: Int?) async throws -> AutoPickReceiptPage? {
            AutoPickReceiptPage()
        }

        func registerAPNs(_ credentials: HubCredentials, payload: APNsRegistrationPayload) async throws {
            registerPayloads.append(payload)
            if let err = nextError {
                throw err
            }
        }
    }

    private actor QuickAckTestTransport: HubTransportProtocol {
        private let refreshedDashboard: Dashboard

        init(refreshedDashboard: Dashboard) {
            self.refreshedDashboard = refreshedDashboard
        }

        func pair(origin: String, code: String, deviceName: String) async throws -> HubCredentials {
            HubCredentials(origin: origin, deviceId: "dev", token: "tok-12345678", deviceName: deviceName)
        }
        func verifySession(_ credentials: HubCredentials) async throws {}
        func fetchDashboard(_ credentials: HubCredentials) async throws -> Dashboard { refreshedDashboard }
        func fetchDecisionDetail(_ credentials: HubCredentials, id: String) async throws -> [String: Any] {
            ["id": id, "status": "open", "kind": "check", "options": []]
        }
        func fetchPending(_ credentials: HubCredentials) async throws -> [PendingDecision] {
            [PendingDecision(id: "d-ack-1", summary: "检查通过", check: true)]
        }
        func submitDecision(_ credentials: HubCredentials, id: String, choice: String?, reply: String?) async throws {}
        func revokeDevice(_ credentials: HubCredentials) async throws {}
        func registerAPNs(_ credentials: HubCredentials, payload: APNsRegistrationPayload) async throws {}
        func unregisterAPNs(_ credentials: HubCredentials, deviceToken: String?) async throws {}
        func sendAPNsTest(_ credentials: HubCredentials, deviceToken: String?) async throws -> APNsTestResult {
            APNsTestResult(ok: true, detail: "ok")
        }
        func cancelAutoPick(_ credentials: HubCredentials, id: String) async throws {}
        func fetchAutoPickReceipts(_ credentials: HubCredentials, after cursor: Int?) async throws -> AutoPickReceiptPage? {
            AutoPickReceiptPage()
        }
    }

    private final class LockedDateBox: @unchecked Sendable {
        private let lock = NSLock()
        private var value: Date

        init(_ initial: Date) {
            self.value = initial
        }

        func get() -> Date {
            lock.withLock { value }
        }

        func advance(by seconds: TimeInterval) {
            lock.withLock { value = value.addingTimeInterval(seconds) }
        }
    }

    private final class LockedFlagBox<T>: @unchecked Sendable {
        private let lock = NSLock()
        private var value: T

        init(_ initial: T) {
            self.value = initial
        }

        func set(_ next: T) {
            lock.withLock { value = next }
        }

        func get() -> T {
            lock.withLock { value }
        }
    }

    // MARK: - Count Parity & Projection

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

    func testSnapshotProjectionParsesOtherPendingWithoutInflatingMainCount() {
        let now = Date()
        let superView: [String: Any] = [
            "pending": [
                ["id": "e-main-1", "summary": "主线程确认", "task": "w1", "check": true]
            ],
            "other_pending": [
                ["id": "e-other-1", "summary": "子线程确认", "task": "w2", "check": true],
                ["id": "e-main-1", "summary": "重复主线程项", "task": "w1", "check": true]
            ],
            "workers": []
        ]
        let dashboard = SnapshotProjection.project(superView: superView, pendingFetchedAt: now, now: now)
        XCTAssertEqual(dashboard.pending.map(\.id), ["e-main-1"])
        XCTAssertEqual(dashboard.otherPending.map(\.id), ["e-other-1"])
        XCTAssertEqual(dashboard.statusCounts.pendingConfirm, 1)
        XCTAssertEqual(dashboard.allPending.map(\.id), ["e-main-1", "e-other-1"])
    }

    func testDashboardLegacyJSONDecodingDefaultsOtherPendingEmpty() throws {
        let legacyJSON = """
        {
          "pending": [],
          "blocked": [],
          "tasks": [],
          "openTaskCount": 2,
          "leaders": [],
          "inbox": [],
          "completed": [],
          "nodes": [],
          "timers": [],
          "inboxChannels": [],
          "workbenchEnabled": false,
          "stateAvailable": true
        }
        """.data(using: .utf8)!
        let decoded = try JSONDecoder().decode(Dashboard.self, from: legacyJSON)
        XCTAssertEqual(decoded.openTaskCount, 2)
        XCTAssertEqual(decoded.otherPending, [])
        XCTAssertTrue(decoded.stateAvailable)
    }

    // MARK: - SSE Heartbeat & Watchdog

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

    func testSSEParserIdleTimeoutReadsDualDuomuAndCollieHeaders() {
        XCTAssertEqual(SSEParser.idleTimeoutSeconds(headers: ["X-Duomu-Heartbeat": "10"]), 15)
        XCTAssertEqual(SSEParser.idleTimeoutSeconds(headers: ["x-collie-heartbeat": "12"]), 17)
        XCTAssertEqual(SSEParser.idleTimeoutSeconds(headers: [:]), 25)
    }

    func testHubClientEventStreamEnforcesHeartbeatIdleWatchdog() async {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StallingSSEURLProtocol.self]
        let client = HubClient(configuration: config, sseIdleTimeoutOverride: 0.15)
        let creds = HubCredentials(
            origin: "https://stalling-sse-test.example.com",
            deviceId: "dev-sse-wd",
            token: "tok-sse-12345678",
            deviceName: "Test iPhone"
        )

        var receivedTypes: [String] = []
        var caughtTimeout = false
        do {
            for try await event in client.eventStream(creds) {
                receivedTypes.append(event.type)
            }
        } catch let error as HubClientError {
            if case .network(let msg) = error, msg.contains("timeout") {
                caughtTimeout = true
            }
        } catch {
            XCTFail("Unexpected error: \(error)")
        }
        XCTAssertEqual(receivedTypes, ["ping"])
        XCTAssertTrue(caughtTimeout, "Stalled SSE connection must terminate via idle watchdog")
    }

    // MARK: - Partial-Feed Isolation & Previous-Feed Preservation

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

    func testFetchDashboardPreservesPreviousHealthyFeedsOnPartialTimeoutAndFailure() async throws {
        let prevTime = Date(timeIntervalSince1970: 1_765_200_000)
        let previous = Dashboard(
            pending: [PendingDecision(id: "old-pending", summary: "Old", check: true)],
            blocked: [BlockedPane(id: "pane-prev", title: "Prev", statusFetchedAt: prevTime)],
            tasks: [TaskItem(path: "tasks/keep.md", title: "Keep Task", status: "work", statusFetchedAt: prevTime)],
            openTaskCount: 1,
            completed: [CompletedItem(path: "tasks/done/c1.md", title: "Done 1", at: prevTime)],
            pendingFetchedAt: prevTime,
            stateFetchedAt: prevTime,
            tasksFetchedAt: prevTime,
            completedFetchedAt: prevTime
        )

        PartialFeedURLProtocol.setDelayedHandlers([
            "/api/super": (200, [
                "pending": [
                    ["id": "new-pending", "summary": "New", "task": "w1", "check": true]
                ],
                "workers": []
            ], 0),
            "/api/state": (503, ["error": "transient error"], 0),
            "/api/super/memory": (200, ["files": []], 0.5), // Exceeds 0.15s per-feed timeout
            "/api/super/tasks/completed": (500, ["error": "db busy"], 0),
            "/api/inbox": (200, ["convs": []], 0),
            "/api/super/timers": (200, ["timers": []], 0)
        ])
        defer { PartialFeedURLProtocol.setHandlers([:]) }

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [PartialFeedURLProtocol.self]
        let client = HubClient(configuration: config, feedTimeoutSeconds: 0.15, detailTimeoutSeconds: 0.15)
        let creds = HubCredentials(
            origin: "https://partial-feed-test.example.com",
            deviceId: "dev-partial-2",
            token: "tok-partial-12345678",
            deviceName: "Test iPhone"
        )

        let merged = try await client.fetchDashboard(creds, previous: previous)
        XCTAssertEqual(merged.pending.map(\.id), ["new-pending"], "Healthy /api/super must update immediately")
        XCTAssertEqual(merged.tasks.map(\.path), ["tasks/keep.md"], "Timed-out tasks feed must NOT wipe previous tasks")
        XCTAssertEqual(merged.openTaskCount, 1)
        XCTAssertEqual(merged.tasksFetchedAt, prevTime, "Preserved feed must keep its true previous timestamp")
        XCTAssertEqual(merged.blocked.map(\.id), ["pane-prev"], "Failed /api/state must preserve previous blocked panes")
        XCTAssertEqual(merged.stateFetchedAt, prevTime)
        XCTAssertEqual(merged.completed.map(\.path), ["tasks/done/c1.md"], "Failed completed feed must preserve previous count")
        XCTAssertEqual(merged.completedFetchedAt, prevTime)
    }

    func testOverviewRecoveryPolicyAcceleratesWhenOfflineOrFeedStale() {
        let now = Date(timeIntervalSince1970: 1_765_201_000)
        let fresh = Dashboard(
            pendingFetchedAt: now.addingTimeInterval(-30),
            stateFetchedAt: now.addingTimeInterval(-30),
            tasksFetchedAt: now.addingTimeInterval(-30),
            completedFetchedAt: now.addingTimeInterval(-30)
        )
        XCTAssertFalse(OverviewRecoveryPolicy.needsRecovery(dashboard: fresh, syncStatus: .synced, now: now))
        XCTAssertEqual(
            OverviewRecoveryPolicy.effectiveResyncInterval(dashboard: fresh, syncStatus: .synced, now: now),
            SyncPolicy.idleResyncIntervalSeconds
        )

        var staleTasks = fresh
        staleTasks.tasksFetchedAt = now.addingTimeInterval(-(OverviewRecoveryPolicy.staleFeedAgeSeconds + 5))
        XCTAssertTrue(OverviewRecoveryPolicy.needsRecovery(dashboard: staleTasks, syncStatus: .synced, now: now))
        XCTAssertEqual(
            OverviewRecoveryPolicy.effectiveResyncInterval(dashboard: staleTasks, syncStatus: .synced, now: now),
            SyncPolicy.recoveryResyncIntervalSeconds
        )

        XCTAssertTrue(OverviewRecoveryPolicy.needsRecovery(dashboard: fresh, syncStatus: .offline, now: now))
    }

    // MARK: - Live Activity Reconciliation & 7.5h Cap Persistence

    func testLiveActivityReconciliationAdoptsRemotePartialScopeAndEndsOrphansAndDuplicates() {
        let now = Date(timeIntervalSince1970: 1_765_200_000)
        let activities = [
            LiveActivitySnapshot(id: "dead-first", hubOrigin: "https://hub-a.example.com", deviceId: "dev-a", state: .ended),
            LiveActivitySnapshot(id: "orphan-old-hub", hubOrigin: "https://hub-old.example.com", deviceId: "dev-old", state: .active, hasPushToken: true),
            LiveActivitySnapshot(id: "remote-partial", hubOrigin: nil, deviceId: "dev-a", state: .stale, hasPushToken: true),
            LiveActivitySnapshot(id: "remote-dup", hubOrigin: nil, deviceId: nil, state: .active, hasPushToken: false)
        ]

        let plan = LiveActivityReconciliation.plan(
            activities: activities,
            expectedOrigin: "https://hub-a.example.com",
            expectedDeviceId: "dev-a",
            hasDesiredContent: true,
            canWithdrawPrimary: true,
            allowStartingNew: false,
            startedAtByID: [:],
            now: now
        )

        XCTAssertEqual(plan.terminalIDsToStopObserving, ["dead-first"])
        XCTAssertEqual(plan.orphanIDsToEnd, ["orphan-old-hub"])
        XCTAssertEqual(plan.primaryAction, .update(id: "remote-partial"), "Must adopt partial-scope remote activity with push token instead of ignoring or ending it")
        XCTAssertEqual(plan.duplicateIDsToEnd, ["remote-dup"])
        XCTAssertFalse(plan.shouldConfirmNoActiveActivity)
    }

    func testLiveActivityLifetimeStorePersistsStartTimeAcrossRestartForSevenPointFiveHourRefresh() {
        let suiteName = "duomu.test.lifetime.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        defer { defaults.removePersistentDomain(forName: suiteName) }

        let start = Date(timeIntervalSince1970: 1_765_200_000)
        let storeBeforeKill = LiveActivityLifetimeStore(defaults: defaults, storageKey: "started")
        storeBeforeKill.recordStarted(id: "act-long", at: start)

        // Simulate process restart with a brand new store instance reading the same UserDefaults.
        let storeAfterRestart = LiveActivityLifetimeStore(defaults: defaults, storageKey: "started")
        let afterSevenHalfHours = start.addingTimeInterval(LiveActivityReconciliation.defaultMaxLifetimeBeforeRefresh + 1)

        let fgPlan = LiveActivityReconciliation.plan(
            activities: [
                LiveActivitySnapshot(id: "act-long", hubOrigin: "https://hub.example.com", deviceId: "dev-1", state: .active, hasPushToken: true)
            ],
            expectedOrigin: "https://hub.example.com",
            expectedDeviceId: "dev-1",
            hasDesiredContent: true,
            canWithdrawPrimary: true,
            allowStartingNew: true,
            startedAtByID: storeAfterRestart.allStartedAt(),
            now: afterSevenHalfHours
        )
        XCTAssertEqual(fgPlan.primaryAction, .recreate(endingId: "act-long"))

        let bgPlan = LiveActivityReconciliation.plan(
            activities: [
                LiveActivitySnapshot(id: "act-long", hubOrigin: "https://hub.example.com", deviceId: "dev-1", state: .active, hasPushToken: true)
            ],
            expectedOrigin: "https://hub.example.com",
            expectedDeviceId: "dev-1",
            hasDesiredContent: true,
            canWithdrawPrimary: true,
            allowStartingNew: false,
            startedAtByID: storeAfterRestart.allStartedAt(),
            now: afterSevenHalfHours
        )
        XCTAssertEqual(bgPlan.primaryAction, .update(id: "act-long"), "Background refresh updates existing activity without attempting disallowed background start")
    }

    func testLiveActivityReconciliationWithdrawsMatchingAndOrphansWhenIdle() {
        let plan = LiveActivityReconciliation.plan(
            activities: [
                LiveActivitySnapshot(id: "act-cur", hubOrigin: "https://hub.example.com", deviceId: "dev-1", state: .active),
                LiveActivitySnapshot(id: "act-orphan", hubOrigin: "https://other.example.com", deviceId: "dev-2", state: .active)
            ],
            expectedOrigin: "https://hub.example.com",
            expectedDeviceId: "dev-1",
            hasDesiredContent: false,
            canWithdrawPrimary: true,
            allowStartingNew: true
        )
        XCTAssertEqual(plan.orphanIDsToEnd, ["act-orphan"])
        XCTAssertEqual(plan.duplicateIDsToEnd, ["act-cur"])
        XCTAssertEqual(plan.primaryAction, .none)
        XCTAssertTrue(plan.shouldConfirmNoActiveActivity)
    }

    // MARK: - SingleFlightSyncRunner Follow-Up Coalescing

    @MainActor
    func testSingleFlightSyncRunnerCoalescesMidFlightFollowUpIntoOneFreshFetch() async {
        actor Gate {
            private var fetchCount = 0
            private var firstStarted = false
            private var firstReleased = false
            private var startCont: CheckedContinuation<Void, Never>?
            private var releaseCont: CheckedContinuation<Void, Never>?

            func runFetch() async -> Int {
                fetchCount += 1
                let index = fetchCount
                if index == 1 {
                    firstStarted = true
                    startCont?.resume()
                    startCont = nil
                    if !firstReleased {
                        await withCheckedContinuation { cont in
                            releaseCont = cont
                        }
                    }
                }
                return index
            }

            func waitFirstStarted() async {
                if firstStarted { return }
                await withCheckedContinuation { cont in
                    startCont = cont
                }
            }

            func releaseFirst() {
                firstReleased = true
                releaseCont?.resume()
                releaseCont = nil
            }

            func totalFetches() -> Int { fetchCount }
        }

        let runner = SingleFlightSyncRunner()
        let gate = Gate()

        let first = Task { @MainActor in
            await runner.run(generation: 1, followUpIfInFlight: false) {
                let n = await gate.runFetch()
                return Dashboard(openTaskCount: n)
            }
        }
        await gate.waitFirstStarted()

        // Two updates arrive while the first fetch is in flight -> must coalesce into ONE fresh follow-up.
        let sseA = Task { @MainActor in
            await runner.run(generation: 1, followUpIfInFlight: true) {
                let n = await gate.runFetch()
                return Dashboard(openTaskCount: n)
            }
        }
        let sseB = Task { @MainActor in
            await runner.run(generation: 1, followUpIfInFlight: true) {
                let n = await gate.runFetch()
                return Dashboard(openTaskCount: n)
            }
        }
        await Task.yield()

        await gate.releaseFirst()
        let firstOutcome = await first.value
        let sseAOutcome = await sseA.value
        let sseBOutcome = await sseB.value
        let total = await gate.totalFetches()

        XCTAssertEqual(firstOutcome, .synced(Dashboard(openTaskCount: 1)))
        XCTAssertEqual(sseAOutcome, .synced(Dashboard(openTaskCount: 2)))
        XCTAssertEqual(sseBOutcome, .synced(Dashboard(openTaskCount: 2)))
        XCTAssertEqual(total, 2, "Mid-flight SSE updates must trigger exactly one fresh follow-up fetch")
    }

    // MARK: - APNs 501 Self-Healing & Diagnostics

    func testAPNsCoordinatorRetainsTokensAcross501AppliesBackoffAndSelfHeals() async {
        let clock = LockedDateBox(Date(timeIntervalSince1970: 1_765_200_000))
        let transport = SelfHealingAPNSTransport()
        await transport.setNextError(HubClientError.httpStatus(501))

        let coordinator = APNsSyncCoordinator(
            bundleId: "org.example.duomu",
            environment: .production,
            now: { clock.get() },
            retryBaseSeconds: 30,
            retryMaxSeconds: 300
        )
        let creds = HubCredentials(
            origin: "https://hub.example.com",
            deviceId: "dev-ios-501",
            token: "tok-501-12345678",
            deviceName: "iPhone"
        )
        let prefs = APNsSyncCoordinator.PreferencesSnapshot(
            alertsEnabled: true,
            liveActivityEnabled: true,
            liveRunningEnabled: false,
            privacyLockscreen: true
        )

        await coordinator.activateSession(1)
        _ = await coordinator.updateDeviceToken("aaaa1111bbbb2222")
        _ = await coordinator.updatePushToStartToken("cccc3333dddd4444")
        _ = await coordinator.updateActivityUpdateToken("eeee5555ffff6666", activityId: "act-1", forSessionID: 1)

        // 1. Initial sync hits Hub 501 -> retains ALL tokens and enters .unsupportedOnHub.
        let stateAfter501 = await coordinator.sync(
            sessionID: 1,
            credentials: creds,
            transport: transport,
            preferences: prefs,
            force: false,
            respectRetryBackoff: true
        )
        XCTAssertEqual(stateAfter501.status, .unsupportedOnHub)
        XCTAssertEqual(stateAfter501.deviceTokenHex, "aaaa1111bbbb2222")
        XCTAssertEqual(stateAfter501.pushToStartTokenHex, "cccc3333dddd4444")
        XCTAssertEqual(stateAfter501.activityUpdateTokenHex, "eeee5555ffff6666")
        XCTAssertEqual(stateAfter501.activeActivityId, "act-1")

        // 2. Periodic poll inside 30s backoff window -> skipped (no 501 spam).
        clock.advance(by: 10)
        _ = await coordinator.sync(
            sessionID: 1,
            credentials: creds,
            transport: transport,
            preferences: prefs,
            force: false,
            respectRetryBackoff: true
        )
        var payloads = await transport.registerPayloads
        XCTAssertEqual(payloads.count, 1, "Periodic poll must respect 30s backoff after 501")

        // 3. Hub enables APNs (.p8 configured); advancing past 30s self-heals automatically with full payload!
        await transport.setNextError(nil)
        clock.advance(by: 25)
        let healedState = await coordinator.sync(
            sessionID: 1,
            credentials: creds,
            transport: transport,
            preferences: prefs,
            force: false,
            respectRetryBackoff: true
        )
        if case .registered = healedState.status {
            // Expected self-heal.
        } else {
            XCTFail("Expected self-healed .registered status, got \(healedState.status)")
        }

        payloads = await transport.registerPayloads
        XCTAssertEqual(payloads.count, 2)
        XCTAssertEqual(payloads[1].hubOrigin, "https://hub.example.com")
        XCTAssertFalse(payloads[1].liveRunningEnabled)
        XCTAssertEqual(payloads[1].deviceToken, "aaaa1111bbbb2222")
        XCTAssertEqual(payloads[1].activityPushToStartToken, "cccc3333dddd4444")
        XCTAssertEqual(payloads[1].activityUpdateToken, "eeee5555ffff6666")

        // 4. Subsequent foreground/reconnect sync with unchanged state is an idempotent no-op.
        _ = await coordinator.sync(
            sessionID: 1,
            credentials: creds,
            transport: transport,
            preferences: prefs,
            force: false,
            respectRetryBackoff: false
        )
        let finalPayloads = await transport.registerPayloads
        XCTAssertEqual(finalPayloads.count, 2)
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

    func testQuickAckExecutorInvokesOnSnapshotCommittedAndPreservesLivePreferences() async {
        let tempDir = FileManager.default.temporaryDirectory.appendingPathComponent("duomu-quickack-\(UUID().uuidString)")
        let fileURL = tempDir.appendingPathComponent("shared-dashboard.json")
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let store = SharedSnapshotStore(fileURL: fileURL)
        let creds = HubCredentials(
            origin: "https://hub.example.com",
            deviceId: "dev-ack-1",
            token: "tok-ack-12345678",
            deviceName: "iPhone"
        )
        store.save(SharedDashboardSnapshot(
            dashboard: Dashboard(pending: [PendingDecision(id: "d-ack-1", summary: "待看", check: true)]),
            origin: creds.origin,
            deviceId: creds.deviceId,
            isDemoMode: false,
            privacyLockscreen: true,
            liveActivityEnabled: true,
            liveRunningEnabled: false,
            syncStatus: .synced
        ))

        let committedSnapshot = LockedFlagBox<SharedDashboardSnapshot?>(nil)
        let transport = QuickAckTestTransport(refreshedDashboard: Dashboard(pending: [], pendingFetchedAt: Date()))
        let executor = QuickAckExecutor(
            snapshotStore: store,
            readCurrentCredentials: { creds },
            transport: transport,
            onSnapshotCommitted: { snap in
                committedSnapshot.set(snap)
            }
        )

        let ok = await executor.execute(
            decisionId: "d-ack-1",
            expectedOrigin: creds.origin,
            expectedDeviceId: creds.deviceId
        )
        XCTAssertTrue(ok)
        XCTAssertNotNil(committedSnapshot.get())
        XCTAssertEqual(committedSnapshot.get()?.dashboard.pending, [])
        XCTAssertEqual(committedSnapshot.get()?.liveRunningEnabled, false)
    }

    // MARK: - R1 Review Regressions (P1-1 through P1-6 & P2)

    private final class QuickAckPartialURLProtocol: URLProtocol {
        private static let lock = NSLock()
        private static var superCallCount = 0
        private static var onSubmitDecision: (() -> Void)?

        static func reset(onSubmitDecision: (() -> Void)? = nil) {
            lock.withLock {
                superCallCount = 0
                self.onSubmitDecision = onSubmitDecision
            }
        }

        override class func canInit(with request: URLRequest) -> Bool {
            request.url?.host == "quickack-partial.example.com"
        }

        override class func canonicalRequest(for request: URLRequest) -> URLRequest {
            request
        }

        override func startLoading() {
            guard let url = request.url else {
                client?.urlProtocol(self, didFailWithError: URLError(.badURL))
                return
            }
            let status: Int
            let body: [String: Any]
            switch url.path {
            case "/api/super":
                let n = Self.lock.withLock { () -> Int in
                    Self.superCallCount += 1
                    return Self.superCallCount
                }
                if n == 1 {
                    status = 200
                    body = [
                        "pending": [
                            ["id": "d-last-1", "summary": "最后一条待看", "task": "w1", "check": true]
                        ],
                        "other_pending": [
                            ["id": "d-other-1", "summary": "子线程待看", "task": "w2", "check": true]
                        ],
                        "workers": []
                    ]
                } else {
                    // Simulate /api/super returning 503 during post-ack dashboard refresh.
                    status = 503
                    body = ["error": "super busy"]
                }
            case "/api/super/decision":
                status = 200
                body = ["id": "d-last-1", "status": "open", "kind": "check", "options": []]
            case "/api/super/decide":
                let callback = Self.lock.withLock { Self.onSubmitDecision }
                callback?()
                status = 200
                body = ["ok": true]
            case "/api/state":
                status = 200
                body = ["ok": true, "agents": [], "machines": []]
            default:
                status = 503
                body = ["error": "unavailable"]
            }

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

    /// P1-1: Cold start discovers both current Hub activity A and old Hub orphan B, plus failure
    /// and local-only fallback branches during reconcile.
    func testLiveActivityTokenHandoffRejectsOrphanTokenReassertsPrimaryAndClearsOnLocalOnlyOrFailedStart() {
        var handoff = LiveActivityTokenHandoff()
        handoff.setActiveScope(origin: "https://hub-a.example.com", deviceId: "dev-a")

        let actA = LiveActivitySnapshot(
            id: "act-a",
            hubOrigin: "https://hub-a.example.com",
            deviceId: "dev-a",
            state: .active,
            pushTokenHex: "aaaa1111"
        )
        let actOldOrphan = LiveActivitySnapshot(
            id: "act-old",
            hubOrigin: "https://hub-old.example.com",
            deviceId: "dev-old",
            state: .active,
            pushTokenHex: "bbbb2222"
        )

        // 1. Cold start discovery with [A, oldOrphan]: must pick A (never oldOrphan's token).
        let discovered = handoff.handleDiscoveredActivities([actA, actOldOrphan])
        XCTAssertEqual(discovered, .register(activityId: "act-a", tokenHex: "aaaa1111"))

        // 2. Late token callback from oldOrphan must be ignored so Hub never points to B.
        let orphanCallback = handoff.handleTokenUpdate(
            activity: actOldOrphan,
            tokenHex: "bbbb2222",
            allAliveActivities: [actA, actOldOrphan]
        )
        XCTAssertEqual(orphanCallback, .noChange)

        // 3. Reconcile ends orphan B and keeps A: must re-assert A's token to Hub after cleanup.
        let keepAPlan = LiveActivityReconciliation.plan(
            activities: [actA, actOldOrphan],
            expectedOrigin: "https://hub-a.example.com",
            expectedDeviceId: "dev-a",
            hasDesiredContent: true,
            canWithdrawPrimary: true,
            allowStartingNew: true
        )
        let afterCleanup = handoff.applyReconcileOutcome(
            origin: "https://hub-a.example.com",
            deviceId: "dev-a",
            plan: keepAPlan,
            keptPrimary: actA,
            startOutcome: nil
        )
        XCTAssertEqual(afterCleanup, .register(activityId: "act-a", tokenHex: "aaaa1111"))

        // 4. Reconcile ends orphan B and `.startNew` fails -> must clear stale update token on Hub.
        let startNewPlan = LiveActivityReconciliation.plan(
            activities: [actOldOrphan],
            expectedOrigin: "https://hub-a.example.com",
            expectedDeviceId: "dev-a",
            hasDesiredContent: true,
            canWithdrawPrimary: true,
            allowStartingNew: true
        )
        XCTAssertEqual(startNewPlan.primaryAction, .startNew)
        let afterFailedStart = handoff.applyReconcileOutcome(
            origin: "https://hub-a.example.com",
            deviceId: "dev-a",
            plan: startNewPlan,
            keptPrimary: nil,
            startOutcome: .failed
        )
        XCTAssertEqual(afterFailedStart, .clearOnHub)

        // 5. `.recreate` falls back to local-only (`pushType: nil`) -> old activity ended and new
        // activity has no push token, so Hub must clear the dead update token.
        let recreatePlan = LiveActivityReconcilePlan(
            orphanIDsToEnd: [],
            duplicateIDsToEnd: [],
            terminalIDsToStopObserving: [],
            primaryAction: .recreate(endingId: "act-a"),
            shouldConfirmNoActiveActivity: false
        )
        let afterLocalFallback = handoff.applyReconcileOutcome(
            origin: "https://hub-a.example.com",
            deviceId: "dev-a",
            plan: recreatePlan,
            keptPrimary: nil,
            startOutcome: .startedLocalOnly(activityId: "act-local")
        )
        XCTAssertEqual(afterLocalFallback, .clearOnHub)
    }

    /// P1-2: Exiting demo mode and merging partial failures must never leak demo or wrong-device
    /// slices into a real Hub snapshot.
    func testExitDemoModeAndScopedMergeNeverLeakDemoSlicesIntoRealHub() {
        let demoTime = Date(timeIntervalSince1970: 1_765_200_000)
        let stateTime = Date(timeIntervalSince1970: 1_765_200_120)
        let realCreds = HubCredentials(
            origin: "https://hub-real.example.com",
            deviceId: "dev-real-1",
            token: "tok-real-12345678",
            deviceName: "iPhone"
        )
        let realScope = DashboardSnapshotScope.live(realCreds)

        let demoDashboard = Dashboard(
            pending: [PendingDecision(id: "demo-d1", summary: "演示待确认", check: true)],
            tasks: [TaskItem(path: "tasks/demo.md", title: "演示任务", status: "work", statusFetchedAt: demoTime)],
            openTaskCount: 1,
            pendingFetchedAt: demoTime,
            tasksFetchedAt: demoTime
        )

        // 1. Restoring cache when cached snapshot is demo OR different deviceId must return empty state.
        let demoCached = SharedDashboardSnapshot(
            dashboard: demoDashboard,
            origin: DemoHubClient.demoOrigin,
            deviceId: DemoHubClient.demoCredentials.deviceId,
            isDemoMode: true,
            syncStatus: .synced,
            savedAt: demoTime
        )
        let restoredFromDemo = DashboardCacheRestore.restore(cached: demoCached, targetScope: realScope)
        XCTAssertEqual(restoredFromDemo.dashboard.pending, [])
        XCTAssertNil(restoredFromDemo.lastSyncAt)
        XCTAssertNil(restoredFromDemo.scope)

        let wrongDeviceCached = SharedDashboardSnapshot(
            dashboard: demoDashboard,
            origin: realCreds.origin,
            deviceId: "dev-old-repaired",
            isDemoMode: false,
            syncStatus: .synced,
            savedAt: demoTime
        )
        let restoredWrongDevice = DashboardCacheRestore.restore(cached: wrongDeviceCached, targetScope: realScope)
        XCTAssertEqual(restoredWrongDevice.dashboard.pending, [])
        XCTAssertNil(restoredWrongDevice.lastSyncAt)
        XCTAssertNil(restoredWrongDevice.scope)

        // 2. Partial real-Hub sync (/api/super 503, /api/state 200) must ignore previous demo slices.
        let partialFetched = Dashboard(
            blocked: [BlockedPane(id: "pane-real", title: "Real Pane", statusFetchedAt: stateTime)],
            stateAvailable: true,
            stateFetchedAt: stateTime
        )
        let merged = DashboardFeedMerger.mergeScoped(
            previous: demoDashboard,
            previousScope: .demo,
            fetched: partialFetched,
            targetScope: realScope,
            selection: DashboardFeedSelection(hasState: true)
        )
        XCTAssertEqual(merged.pending, [], "Demo pending must NEVER leak into real Hub")
        XCTAssertEqual(merged.tasks, [], "Demo tasks must NEVER leak into real Hub")
        XCTAssertNil(merged.pendingFetchedAt, "Demo pending timestamp must NEVER leak into real Hub")
        XCTAssertEqual(merged.blocked.map(\.id), ["pane-real"])
    }

    /// P1-3: A same-generation sync arriving while `onComplete` is suspended must NOT cancel
    /// a queued follow-up or overwrite in-flight ownership.
    @MainActor
    func testSingleFlightSyncRunnerPreservesQueuedFollowUpWhenSameGenArrivesDuringSuspendedOnComplete() async {
        actor SyncGate {
            private var fetchCount = 0
            private var firstFetchStarted = false
            private var firstFetchReleased = false
            private var firstCompleteEntered = false
            private var firstCompleteReleased = false

            private var fetchStartCont: CheckedContinuation<Void, Never>?
            private var fetchReleaseCont: CheckedContinuation<Void, Never>?
            private var completeEnterCont: CheckedContinuation<Void, Never>?
            private var completeReleaseCont: CheckedContinuation<Void, Never>?

            func runFetch() async -> Int {
                fetchCount += 1
                let idx = fetchCount
                if idx == 1 {
                    firstFetchStarted = true
                    fetchStartCont?.resume()
                    fetchStartCont = nil
                    if !firstFetchReleased {
                        await withCheckedContinuation { cont in
                            fetchReleaseCont = cont
                        }
                    }
                }
                return idx
            }

            func waitFirstFetchStarted() async {
                if firstFetchStarted { return }
                await withCheckedContinuation { cont in
                    fetchStartCont = cont
                }
            }

            func releaseFirstFetch() {
                firstFetchReleased = true
                fetchReleaseCont?.resume()
                fetchReleaseCont = nil
            }

            func enterFirstComplete() async {
                firstCompleteEntered = true
                completeEnterCont?.resume()
                completeEnterCont = nil
                if !firstCompleteReleased {
                    await withCheckedContinuation { cont in
                        completeReleaseCont = cont
                    }
                }
            }

            func waitFirstCompleteEntered() async {
                if firstCompleteEntered { return }
                await withCheckedContinuation { cont in
                    completeEnterCont = cont
                }
            }

            func releaseFirstComplete() {
                firstCompleteReleased = true
                completeReleaseCont?.resume()
                completeReleaseCont = nil
            }

            func totalFetches() -> Int { fetchCount }
        }

        let runner = SingleFlightSyncRunner()
        let gate = SyncGate()

        // 1. Start fetch A whose onComplete suspends (simulating LiveActivity reconcile await).
        let callerA = Task { @MainActor in
            await runner.run(
                generation: 1,
                followUpIfInFlight: false,
                operation: {
                    let n = await gate.runFetch()
                    return Dashboard(openTaskCount: n)
                },
                onComplete: { _ in
                    await gate.enterFirstComplete()
                }
            )
        }
        await gate.waitFirstFetchStarted()

        // 2. SSE trigger B queues into pendingFollowUp while A is fetching.
        let callerB = Task { @MainActor in
            await runner.run(generation: 1, followUpIfInFlight: true) {
                let n = await gate.runFetch()
                return Dashboard(openTaskCount: n)
            }
        }
        await Task.yield()

        // 3. Let A finish fetching and suspend inside `onComplete`.
        await gate.releaseFirstFetch()
        await gate.waitFirstCompleteEntered()

        // 4. While A is suspended in `onComplete`, same-generation caller C (join) and caller D (follow-up) arrive.
        let callerC = Task { @MainActor in
            await runner.run(generation: 1, followUpIfInFlight: false) {
                let n = await gate.runFetch()
                return Dashboard(openTaskCount: n)
            }
        }
        let callerD = Task { @MainActor in
            await runner.run(generation: 1, followUpIfInFlight: true) {
                let n = await gate.runFetch()
                return Dashboard(openTaskCount: n)
            }
        }
        await Task.yield()

        // 5. Release A's `onComplete`.
        await gate.releaseFirstComplete()

        let outA = await callerA.value
        let outB = await callerB.value
        let outC = await callerC.value
        let outD = await callerD.value
        let total = await gate.totalFetches()

        XCTAssertEqual(outA, .synced(Dashboard(openTaskCount: 1)))
        XCTAssertEqual(outC, .synced(Dashboard(openTaskCount: 1)), "Non-follow-up caller arriving during A's publish joins A without cancelling B")
        XCTAssertEqual(outB, .synced(Dashboard(openTaskCount: 2)), "Queued follow-up B must NOT be cancelled during A's onComplete")
        XCTAssertEqual(outD, .synced(Dashboard(openTaskCount: 2)), "Follow-up D coalesces cleanly with B into the single follow-up fetch")
        XCTAssertEqual(total, 2, "Must execute exactly 2 fetches total (A + coalesced B/D)")
        XCTAssertFalse(runner.isRunning)
    }

    /// P1-4: Queued follow-up sync hitting partial failure (/api/super fails, /api/state succeeds)
    /// must merge against the latest committed snapshot (0 pending), never the stale enqueue snapshot (1 pending).
    @MainActor
    func testQueuedFollowUpPartialFailureUsesLatestCommittedSnapshotNotStaleEnqueueSnapshot() async {
        actor SequentialFetchGate {
            private var callCount = 0
            private var firstStarted = false
            private var firstReleased = false
            private var startCont: CheckedContinuation<Void, Never>?
            private var releaseCont: CheckedContinuation<Void, Never>?

            func nextFetch(t1: Date, t2: Date) async -> DashboardFetchResult {
                callCount += 1
                if callCount == 1 {
                    firstStarted = true
                    startCont?.resume()
                    startCont = nil
                    if !firstReleased {
                        await withCheckedContinuation { cont in
                            releaseCont = cont
                        }
                    }
                    // Round 1 succeeds and clears pending count to 0.
                    return DashboardFetchResult(
                        dashboard: Dashboard(pending: [], pendingFetchedAt: t1, stateFetchedAt: t1),
                        selection: DashboardFeedSelection(hasSuper: true, hasState: true)
                    )
                }
                // Round 2 (/api/super fails 503, /api/state succeeds 200).
                return DashboardFetchResult(
                    dashboard: Dashboard(blocked: [], stateAvailable: true, stateFetchedAt: t2),
                    selection: DashboardFeedSelection(hasSuper: false, hasState: true)
                )
            }

            func waitFirstStarted() async {
                if firstStarted { return }
                await withCheckedContinuation { cont in
                    startCont = cont
                }
            }

            func releaseFirst() {
                firstReleased = true
                releaseCont?.resume()
                releaseCont = nil
            }
        }

        let t0 = Date(timeIntervalSince1970: 1_765_200_000)
        let t1 = t0.addingTimeInterval(30)
        let t2 = t0.addingTimeInterval(60)
        let scope = DashboardSnapshotScope(origin: "https://hub.example.com", deviceId: "dev-1", isDemoMode: false)
        let initial = Dashboard(
            pending: [PendingDecision(id: "stale-p1", summary: "旧待确认", check: true)],
            pendingFetchedAt: t0,
            stateFetchedAt: t0
        )

        let coordinator = ScopedDashboardSyncCoordinator(
            initialDashboard: initial,
            initialLastSyncAt: t0,
            initialScope: scope
        )
        let gate = SequentialFetchGate()

        let first = Task { @MainActor in
            await coordinator.sync(generation: 1, targetScope: scope, followUpIfInFlight: false) {
                await gate.nextFetch(t1: t1, t2: t2)
            }
        }
        await gate.waitFirstStarted()

        // SSE queues follow-up B while coordinator.dashboard still holds 1 pending item (`stale-p1`).
        let followUp = Task { @MainActor in
            await coordinator.sync(generation: 1, targetScope: scope, followUpIfInFlight: true) {
                await gate.nextFetch(t1: t1, t2: t2)
            }
        }
        await Task.yield()

        await gate.releaseFirst()
        _ = await first.value
        let followUpOutcome = await followUp.value

        guard case .synced(let finalDashboard) = followUpOutcome else {
            return XCTFail("Expected follow-up to succeed, got \(followUpOutcome)")
        }
        XCTAssertEqual(finalDashboard.pending, [], "Partial follow-up must NOT resurrect pending item cleared by round 1")
        XCTAssertEqual(finalDashboard.pendingFetchedAt, t1, "Must keep round 1's newer pendingFetchedAt, not enqueue-time t0")
        XCTAssertEqual(finalDashboard.stateFetchedAt, t2)
    }

    /// P1-5: Quick-ack succeeding on Hub followed by partial dashboard refresh (/api/super 503,
    /// /api/state 200) must remove the acknowledged decision and read the latest same-scope snapshot.
    func testQuickAckRemovesSettledDecisionWhenRefreshSuperFailsAndReadsLatestSameScopeSnapshot() async throws {
        let tempDir = FileManager.default.temporaryDirectory.appendingPathComponent("duomu-quickack-r1-\(UUID().uuidString)")
        let fileURL = tempDir.appendingPathComponent("shared-dashboard.json")
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let tBefore = Date(timeIntervalSince1970: 1_765_200_000)
        let tAppFresh = tBefore.addingTimeInterval(25)
        let store = SharedSnapshotStore(fileURL: fileURL)
        let creds = HubCredentials(
            origin: "https://quickack-partial.example.com",
            deviceId: "dev-ack-r1",
            token: "tok-ack-r1-12345678",
            deviceName: "iPhone"
        )

        // Pre-click snapshot contains the last pending item.
        store.save(SharedDashboardSnapshot(
            dashboard: Dashboard(
                pending: [PendingDecision(id: "d-last-1", summary: "最后一条待看", check: true)],
                otherPending: [PendingDecision(id: "d-last-1", summary: "重复子线程项", check: true)],
                tasks: [TaskItem(path: "tasks/old.md", title: "Old Task", status: "work", statusFetchedAt: tBefore)],
                openTaskCount: 1,
                pendingFetchedAt: tBefore,
                tasksFetchedAt: tBefore
            ),
            origin: creds.origin,
            deviceId: creds.deviceId,
            isDemoMode: false,
            liveActivityEnabled: true,
            liveRunningEnabled: false,
            syncStatus: .synced,
            savedAt: tBefore
        ))

        // While QuickAckExecutor is submitting to Hub, simulate main app saving a fresher snapshot.
        QuickAckPartialURLProtocol.reset {
            store.save(SharedDashboardSnapshot(
                dashboard: Dashboard(
                    pending: [PendingDecision(id: "d-last-1", summary: "最后一条待看", check: true)],
                    otherPending: [PendingDecision(id: "d-last-1", summary: "重复子线程项", check: true)],
                    tasks: [TaskItem(path: "tasks/newer.md", title: "Newer App Task", status: "work", statusFetchedAt: tAppFresh)],
                    openTaskCount: 1,
                    pendingFetchedAt: tBefore,
                    tasksFetchedAt: tAppFresh
                ),
                origin: creds.origin,
                deviceId: creds.deviceId,
                isDemoMode: false,
                liveActivityEnabled: true,
                liveRunningEnabled: false,
                syncStatus: .synced,
                savedAt: tAppFresh
            ))
        }
        defer { QuickAckPartialURLProtocol.reset() }

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [QuickAckPartialURLProtocol.self]
        let client = HubClient(configuration: config)
        let committedBox = LockedFlagBox<SharedDashboardSnapshot?>(nil)
        let executor = QuickAckExecutor(
            snapshotStore: store,
            readCurrentCredentials: { creds },
            transport: client,
            onSnapshotCommitted: { snap in
                committedBox.set(snap)
            }
        )

        let ok = await executor.execute(
            decisionId: "d-last-1",
            expectedOrigin: creds.origin,
            expectedDeviceId: creds.deviceId
        )
        XCTAssertTrue(ok)

        let committed = try XCTUnwrap(committedBox.get())
        XCTAssertEqual(committed.dashboard.pending, [], "Settled decision must be removed even when /api/super returns 503")
        XCTAssertEqual(committed.dashboard.otherPending, [], "Settled decision must also be removed from otherPending")
        XCTAssertEqual(committed.dashboard.tasks.map(\.path), ["tasks/newer.md"], "Must merge against latest same-scope snapshot written while ack was in flight")
        XCTAssertEqual(committed.dashboard.tasksFetchedAt, tAppFresh, "Must preserve original per-feed freshness timestamp")
        XCTAssertEqual(committed.dashboard.pendingFetchedAt, tBefore, "Failed /api/super must keep original pendingFetchedAt")
    }

    /// P1-6: Silent push budget measures from receipt timestamp; timing out releases only the timed-out
    /// waiter, drops its unneeded queued follow-up without cancelling a shared fetch, and cancels a sole fetch.
    @MainActor
    func testSingleFlightSyncRunnerTimeoutReleasesTimedOutWaiterCancelsSoleFollowUpAndPreservesSharedFetch() async {
        // Part A: Wall-clock budget accounts for dispatch delay since receipt.
        let receivedAt = Date(timeIntervalSince1970: 1_765_200_000)
        let budget = SilentPushRefreshBudget(receivedAt: receivedAt, budgetSeconds: 25)
        XCTAssertEqual(budget.remainingSeconds(at: receivedAt.addingTimeInterval(4)), 21, accuracy: 0.001)
        XCTAssertEqual(budget.remainingSeconds(at: receivedAt.addingTimeInterval(30)), 0, accuracy: 0.001)

        // Part B: Shared slow foreground fetch A + silent push B (followUpIfInFlight: true, short timeout).
        // When B times out: B returns `.cancelled` promptly, follow-up is dropped (total fetches == 1),
        // and foreground fetch A still completes `.synced`.
        actor SlowFetchGate {
            private var count = 0
            private var firstStarted = false
            private var firstReleased = false
            private var startCont: CheckedContinuation<Void, Never>?
            private var releaseCont: CheckedContinuation<Void, Never>?

            func runFetch() async -> Int {
                count += 1
                if count == 1 {
                    firstStarted = true
                    startCont?.resume()
                    startCont = nil
                    if !firstReleased {
                        await withCheckedContinuation { cont in
                            releaseCont = cont
                        }
                    }
                }
                return count
            }

            func waitFirstStarted() async {
                if firstStarted { return }
                await withCheckedContinuation { cont in
                    startCont = cont
                }
            }

            func releaseFirst() {
                firstReleased = true
                releaseCont?.resume()
                releaseCont = nil
            }

            func totalCount() -> Int { count }
        }

        let runner = SingleFlightSyncRunner()
        let gate = SlowFetchGate()

        let foregroundTask = Task { @MainActor in
            await runner.run(generation: 1, followUpIfInFlight: false) {
                let n = await gate.runFetch()
                return Dashboard(openTaskCount: n)
            }
        }
        await gate.waitFirstStarted()

        // Safety auto-release after 0.35s so the RED run fails cleanly instead of waiting indefinitely
        // if timeoutSeconds is ignored; in the GREEN run the 0.08s timeout fires well before 0.35s.
        let safetyRelease = Task {
            try? await Task.sleep(nanoseconds: 350_000_000)
            await gate.releaseFirst()
        }
        defer { safetyRelease.cancel() }

        let silentPushOutcome = await runner.run(
            generation: 1,
            followUpIfInFlight: true,
            timeoutSeconds: 0.08
        ) {
            let n = await gate.runFetch()
            return Dashboard(openTaskCount: n)
        }
        XCTAssertEqual(silentPushOutcome, .cancelled, "Timed-out silent push waiter must release promptly at deadline")

        // Now let the foreground fetch complete: it must succeed AND no orphan follow-up fetch may run.
        await gate.releaseFirst()
        let fgOutcome = await foregroundTask.value
        let total = await gate.totalCount()
        XCTAssertEqual(fgOutcome, .synced(Dashboard(openTaskCount: 1)), "Shared foreground fetch must survive silent-push timeout")
        XCTAssertEqual(total, 1, "Unneeded queued follow-up from timed-out silent push must be dropped")

        // Part C: Silent push as SOLE caller on a stalled fetch must cancel the underlying fetch on timeout.
        let soleCancelled = LockedFlagBox<Bool>(false)
        let soleOutcome = await runner.run(
            generation: 1,
            followUpIfInFlight: false,
            timeoutSeconds: 0.08
        ) {
            do {
                try await Task.sleep(nanoseconds: 450_000_000)
                return Dashboard(openTaskCount: 99)
            } catch {
                soleCancelled.set(true)
                throw error
            }
        }
        XCTAssertEqual(soleOutcome, .cancelled)
        try? await Task.sleep(nanoseconds: 50_000_000)
        XCTAssertTrue(soleCancelled.get(), "Sole-owner background fetch must be cancelled when its deadline expires")
    }

    /// P2: Clock rollback (e.g. 7.5h elapsed then -1h rollback -> apparent 6.5h) and corrupted
    /// lifetime storage must proactively schedule foreground recreation instead of hitting Apple's 8h cap.
    func testLiveActivityLifetimeStoreDetectsClockRollbackAndCorruptStoreRecovery() {
        let suiteName = "duomu.test.lifetime.p2.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        defer { defaults.removePersistentDomain(forName: suiteName) }

        // Case A: Clock rollback by 1 hour after 7.5 hours elapsed.
        let start = Date(timeIntervalSince1970: 1_765_200_000)
        let store = LiveActivityLifetimeStore(defaults: defaults, storageKey: "started-rollback")
        store.recordStarted(id: "act-rollback", at: start)
        store.observeWallClock(start.addingTimeInterval(7.5 * 3600))

        let rolledBackNow = start.addingTimeInterval(6.5 * 3600)
        store.observeWallClock(rolledBackNow)

        let rollbackPlan = LiveActivityReconciliation.plan(
            activities: [
                LiveActivitySnapshot(id: "act-rollback", hubOrigin: "https://hub.example.com", deviceId: "dev-1", state: .active, hasPushToken: true)
            ],
            expectedOrigin: "https://hub.example.com",
            expectedDeviceId: "dev-1",
            hasDesiredContent: true,
            canWithdrawPrimary: true,
            allowStartingNew: true,
            startedAtByID: store.allStartedAt(),
            untrustedAgeIDs: store.allUntrustedAgeIDs(),
            now: rolledBackNow
        )
        XCTAssertEqual(rollbackPlan.primaryAction, .recreate(endingId: "act-rollback"))

        // Case B: Corrupt persisted storage -> adopting existing alive activity must treat age as untrusted.
        defaults.set(Data("{corrupt-json".utf8), forKey: "started-corrupt")
        let corruptStore = LiveActivityLifetimeStore(defaults: defaults, storageKey: "started-corrupt")
        corruptStore.recordAdoptedIfMissing(id: "act-corrupt", at: start)

        let corruptFgPlan = LiveActivityReconciliation.plan(
            activities: [
                LiveActivitySnapshot(id: "act-corrupt", hubOrigin: "https://hub.example.com", deviceId: "dev-1", state: .active, hasPushToken: true)
            ],
            expectedOrigin: "https://hub.example.com",
            expectedDeviceId: "dev-1",
            hasDesiredContent: true,
            canWithdrawPrimary: true,
            allowStartingNew: true,
            startedAtByID: corruptStore.allStartedAt(),
            untrustedAgeIDs: corruptStore.allUntrustedAgeIDs(),
            now: start.addingTimeInterval(10)
        )
        XCTAssertEqual(corruptFgPlan.primaryAction, .recreate(endingId: "act-corrupt"))

        let corruptBgPlan = LiveActivityReconciliation.plan(
            activities: [
                LiveActivitySnapshot(id: "act-corrupt", hubOrigin: "https://hub.example.com", deviceId: "dev-1", state: .active, hasPushToken: true)
            ],
            expectedOrigin: "https://hub.example.com",
            expectedDeviceId: "dev-1",
            hasDesiredContent: true,
            canWithdrawPrimary: true,
            allowStartingNew: false,
            startedAtByID: corruptStore.allStartedAt(),
            untrustedAgeIDs: corruptStore.allUntrustedAgeIDs(),
            now: start.addingTimeInterval(10)
        )
        XCTAssertEqual(corruptBgPlan.primaryAction, .update(id: "act-corrupt"))
    }

    /// Regression: foreground `.startNew` or 7.5h `.recreate` with `pushType: .token` typically
    /// observes `activity.pushToken == nil` synchronously before `pushTokenUpdates` fires.
    /// `LiveActivityTokenHandoff` must wait without emitting `.clearOnHub`, otherwise Hub resets
    /// its cooldown and fires a duplicate Push-to-Start alert.
    func testLiveActivityTokenHandoffWaitsForAsyncPushTokenWithoutClearingHubOnStartOrRecreate() {
        var handoff = LiveActivityTokenHandoff()
        handoff.setActiveScope(origin: "https://hub-a.example.com", deviceId: "dev-a")

        // 1. Foreground .startNew with initialTokenHex == nil -> must NOT emit .clearOnHub.
        let startNewPlan = LiveActivityReconcilePlan(
            orphanIDsToEnd: [],
            duplicateIDsToEnd: [],
            terminalIDsToStopObserving: [],
            primaryAction: .startNew,
            shouldConfirmNoActiveActivity: false
        )
        let afterStart = handoff.applyReconcileOutcome(
            origin: "https://hub-a.example.com",
            deviceId: "dev-a",
            plan: startNewPlan,
            keptPrimary: nil,
            startOutcome: .startedWithPushToken(activityId: "act-fg", initialTokenHex: nil)
        )
        XCTAssertEqual(afterStart, .noChange)
        XCTAssertEqual(handoff.primaryActivityId, "act-fg")
        XCTAssertEqual(handoff.pendingPushTokenActivityId, "act-fg")

        // 2. Intermediate .update before async token arrives -> must still emit .noChange.
        let pendingSnap = LiveActivitySnapshot(
            id: "act-fg",
            hubOrigin: "https://hub-a.example.com",
            deviceId: "dev-a",
            state: .active,
            hasPushToken: false,
            pushTokenHex: nil
        )
        let updatePlan = LiveActivityReconcilePlan(
            orphanIDsToEnd: [],
            duplicateIDsToEnd: [],
            terminalIDsToStopObserving: [],
            primaryAction: .update(id: "act-fg"),
            shouldConfirmNoActiveActivity: false
        )
        let whileWaiting = handoff.applyReconcileOutcome(
            origin: "https://hub-a.example.com",
            deviceId: "dev-a",
            plan: updatePlan,
            keptPrimary: pendingSnap,
            startOutcome: nil
        )
        XCTAssertEqual(whileWaiting, .noChange)

        // 3. Async pushTokenUpdates arrives -> registers directly on Hub.
        let registered = handoff.handleTokenUpdate(
            activity: pendingSnap,
            tokenHex: "1122aabb",
            allAliveActivities: [pendingSnap]
        )
        XCTAssertEqual(registered, .register(activityId: "act-fg", tokenHex: "1122aabb"))
        XCTAssertNil(handoff.pendingPushTokenActivityId)

        // 4. 7.5h .recreate with initialTokenHex == nil -> must NOT emit .clearOnHub.
        let recreatePlan = LiveActivityReconcilePlan(
            orphanIDsToEnd: [],
            duplicateIDsToEnd: [],
            terminalIDsToStopObserving: [],
            primaryAction: .recreate(endingId: "act-fg"),
            shouldConfirmNoActiveActivity: false
        )
        let afterRecreate = handoff.applyReconcileOutcome(
            origin: "https://hub-a.example.com",
            deviceId: "dev-a",
            plan: recreatePlan,
            keptPrimary: nil,
            startOutcome: .startedWithPushToken(activityId: "act-renew", initialTokenHex: nil)
        )
        XCTAssertEqual(afterRecreate, .noChange)
        XCTAssertEqual(handoff.primaryActivityId, "act-renew")
        XCTAssertEqual(handoff.pendingPushTokenActivityId, "act-renew")

        // 5. Async token for recreated activity arrives -> registers and overwrites Hub directly.
        let renewedSnap = LiveActivitySnapshot(
            id: "act-renew",
            hubOrigin: "https://hub-a.example.com",
            deviceId: "dev-a",
            state: .active,
            hasPushToken: true,
            pushTokenHex: "3344ccdd"
        )
        let renewedReg = handoff.handleTokenUpdate(
            activity: renewedSnap,
            tokenHex: "3344ccdd",
            allAliveActivities: [renewedSnap]
        )
        XCTAssertEqual(renewedReg, .register(activityId: "act-renew", tokenHex: "3344ccdd"))
        XCTAssertNil(handoff.pendingPushTokenActivityId)

        // 6. If a recreated activity is dismissed before its token ever arrives, clear Hub cleanly.
        _ = handoff.applyReconcileOutcome(
            origin: "https://hub-a.example.com",
            deviceId: "dev-a",
            plan: LiveActivityReconcilePlan(
                orphanIDsToEnd: [],
                duplicateIDsToEnd: [],
                terminalIDsToStopObserving: [],
                primaryAction: .recreate(endingId: "act-renew"),
                shouldConfirmNoActiveActivity: false
            ),
            keptPrimary: nil,
            startOutcome: .startedWithPushToken(activityId: "act-dismissed", initialTokenHex: nil)
        )
        let afterDismiss = handoff.handleActivityEnded(
            activityId: "act-dismissed",
            remainingAlive: [],
            isExplicitlyEnding: false
        )
        XCTAssertEqual(afterDismiss, .clearOnHub)
        XCTAssertNil(handoff.pendingPushTokenActivityId)
    }

    /// Regression: HTTP 200 `/api/state` with `ok: false` must NOT set `hasState = true`,
    /// forge `stateFetchedAt`, or wipe previously known awaiting-reply sessions.
    func testFetchDashboardPreservesBlockedPanesAndFreshnessWhenStateReturnsOKFalse() async throws {
        let prevTime = Date(timeIntervalSince1970: 1_765_200_000)
        let previous = Dashboard(
            pending: [PendingDecision(id: "old-pending", summary: "Old", check: true)],
            blocked: [BlockedPane(id: "pane-await", title: "Wait Reply", statusFetchedAt: prevTime)],
            stateAvailable: true,
            pendingFetchedAt: prevTime,
            stateFetchedAt: prevTime
        )

        PartialFeedURLProtocol.setHandlers([
            "/api/super": (200, [
                "pending": [
                    ["id": "new-pending", "summary": "New", "task": "w1", "check": true]
                ],
                "workers": []
            ]),
            "/api/state": (200, [
                "ok": false,
                "error": "local daemon temporarily unreachable",
                "agents": [],
                "machines": [["id": "", "local": true, "name": "Hub"]]
            ]),
            "/api/super/memory": (200, ["files": []]),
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
            deviceId: "dev-state-ok-false",
            token: "tok-state-ok-false-1234",
            deviceName: "Test iPhone"
        )

        let raw = try await client.fetchDashboardWithSelection(creds)
        XCTAssertTrue(raw.selection.hasSuper)
        XCTAssertFalse(raw.selection.hasState)
        XCTAssertFalse(raw.dashboard.stateAvailable)
        XCTAssertNil(raw.dashboard.stateFetchedAt)

        let merged = try await client.fetchDashboard(creds, previous: previous)
        XCTAssertEqual(merged.pending.map(\.id), ["new-pending"])
        XCTAssertEqual(merged.blocked.map(\.id), ["pane-await"])
        XCTAssertEqual(merged.stateFetchedAt, prevTime)
    }
}
