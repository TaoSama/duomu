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
}
