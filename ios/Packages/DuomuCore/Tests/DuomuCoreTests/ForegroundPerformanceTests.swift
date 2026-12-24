import Foundation
import XCTest
@testable import DuomuCore

final class ForegroundPerformanceTests: XCTestCase {
    // The UIKit app target is built separately by Xcode. Check the integration sites
    // from SwiftPM so these regressions also run on the hosted macOS test step.
    private func appSource(_ name: String) throws -> String {
        let ios = (0..<5).reduce(URL(fileURLWithPath: #filePath)) { path, _ in
            path.deletingLastPathComponent()
        }
        return try String(contentsOf: ios.appendingPathComponent("Duomu/\(name).swift"), encoding: .utf8)
    }

    func testSharedSurfacePublicationDoesNotWriteOnMainActor() throws {
        let source = try appSource("AppState+Session")
        let publish = try XCTUnwrap(source.range(of: "func persistAndPublishSurfaces("))
        XCTAssertFalse(source[publish.lowerBound...].contains("snapshotStore.save(snapshot)"),
                       "Foreground publication synchronously writes the shared snapshot on MainActor")
    }

    func testConfirmedDecisionActionsDoNotAwaitDashboardRefresh() throws {
        let source = try appSource("AppState+Decisions")
        let start = try XCTUnwrap(source.range(of: "func cancelAutoPick("))
        let end = try XCTUnwrap(source.range(of: "func pollAutoPickReceipts("))
        let cancellation = source[start.upperBound..<end.lowerBound]
        let confirmed = try XCTUnwrap(cancellation.range(of: "return true"))
        XCTAssertFalse(source[..<start.lowerBound].contains("await syncNow(") ||
                       cancellation[..<confirmed.lowerBound].contains("await syncNow("),
                       "A successful decision or cancellation waits for a dashboard refresh before returning")
    }

    func testForegroundStreamDoesNotTreatEveryPayloadAsFullRefresh() throws {
        let source = try appSource("AppState+Sync")
        XCTAssertFalse(source.contains("if event.type != \"ping\" || recoveredFromOffline"),
                       "The SSE loop discards every dashboard payload and requests a full refresh")
    }
}

extension ForegroundPerformanceTests {
    func testStreamCoalescesCorePayloadsAndPreservesRESTOnlyFeeds() throws {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let previous = Dashboard(
            pending: [PendingDecision(id: "old")],
            tasks: [TaskItem(path: "tasks/one.md", title: "One", decision: "last")],
            timers: [TimerItem(id: "timer")],
            pendingFetchedAt: now.addingTimeInterval(-1),
            tasksFetchedAt: now.addingTimeInterval(-1)
        )
        var batch = DashboardStreamBatch()
        batch.receive(HubSSEEvent(type: "super", rawData: #"{"pending":[{"id":"first"}]}"#), at: now)
        batch.receive(HubSSEEvent(type: "super", rawData: #"{"pending":[{"id":"last"}]}"#), at: now)
        batch.receive(
            HubSSEEvent(type: "state", rawData: #"{"ok":true,"agents":[],"machines":[{"local":true,"name":"Hub"}]}"#),
            at: now
        )
        let result = try XCTUnwrap(batch.project(over: previous))
        let merged = DashboardFeedMerger.mergeCurrentCore(
            previous: previous, fetched: result.dashboard, selection: result.selection, pendingMutationAt: .distantPast
        )

        XCTAssertTrue(batch.hasBothFeeds)
        XCTAssertEqual(merged.pending.map(\.id), ["last"])
        XCTAssertEqual(merged.pending.first?.taskTitle, "One")
        XCTAssertEqual(merged.nodes.map(\.id), [localNodeID])
        XCTAssertEqual(merged.pendingFetchedAt, now)
        XCTAssertEqual(merged.stateFetchedAt, now)
        XCTAssertEqual(merged.tasks, previous.tasks)
        XCTAssertEqual(merged.timers, previous.timers)
        XCTAssertEqual(merged.tasksFetchedAt, previous.tasksFetchedAt)
    }

    func testStreamAcceptsEmptyPendingAndRejectsInvalidPayload() throws {
        var batch = DashboardStreamBatch()
        batch.receive(HubSSEEvent(type: "super", rawData: #"{"pending":null}"#))
        let result = try XCTUnwrap(batch.project(over: Dashboard()))
        XCTAssertTrue(result.selection.hasSuper)
        XCTAssertTrue(result.dashboard.pending.isEmpty)
        batch.receive(HubSSEEvent(type: "super", rawData: #"{"error":"not a dashboard"}"#))
        XCTAssertNil(batch.project(over: Dashboard()))
    }

    func testStreamStateNotOKDoesNotPoisonBatchOrDropLiveStream() throws {
        let t1 = Date(timeIntervalSince1970: 1_800_000_000)
        let t2 = t1.addingTimeInterval(5)
        let t3 = t1.addingTimeInterval(10)
        let t4 = t1.addingTimeInterval(15)

        var batch = DashboardStreamBatch()
        batch.receive(HubSSEEvent(type: "super", rawData: #"{"pending":[{"id":"d1"}]}"#), at: t1)
        batch.receive(
            HubSSEEvent(
                type: "state",
                rawData: #"{"ok":true,"agents":[{"pane_id":"pane-1","status":"blocked","is_agent":true}],"machines":[{"local":true,"name":"Hub"}]}"#
            ),
            at: t1
        )
        let initial = try XCTUnwrap(batch.project(over: Dashboard()))
        let current = DashboardFeedMerger.mergeCurrentCore(
            previous: Dashboard(),
            fetched: initial.dashboard,
            selection: initial.selection,
            pendingMutationAt: .distantPast
        )
        XCTAssertTrue(batch.hasBothFeeds)
        XCTAssertEqual(current.blocked.map(\.id), ["pane-1"])
        XCTAssertEqual(current.stateFetchedAt, t1)

        // Hub emits a well-formed degraded `ok: false` state frame while local daemon restarts.
        batch.receive(
            HubSSEEvent(type: "state", rawData: #"{"ok":false,"agents":[],"machines":[{"local":true,"name":"Hub"}]}"#),
            at: t2
        )
        XCTAssertTrue(batch.hasBothFeeds, "Valid degraded state frame must keep stream live instead of falling back to 3s polling")
        let degraded = try XCTUnwrap(batch.project(over: current))
        XCTAssertFalse(degraded.selection.hasState)
        let afterDegraded = DashboardFeedMerger.mergeCurrentCore(
            previous: current,
            fetched: degraded.dashboard,
            selection: degraded.selection,
            pendingMutationAt: .distantPast
        )
        XCTAssertEqual(afterDegraded.blocked.map(\.id), ["pane-1"])
        XCTAssertEqual(afterDegraded.stateFetchedAt, t1)

        // Subsequent super updates must still project cleanly while state remains degraded.
        batch.receive(HubSSEEvent(type: "super", rawData: #"{"pending":[{"id":"d2"}]}"#), at: t3)
        let withNewSuper = try XCTUnwrap(batch.project(over: afterDegraded))
        let afterSuper = DashboardFeedMerger.mergeCurrentCore(
            previous: afterDegraded,
            fetched: withNewSuper.dashboard,
            selection: withNewSuper.selection,
            pendingMutationAt: .distantPast
        )
        XCTAssertEqual(afterSuper.pending.map(\.id), ["d2"])
        XCTAssertEqual(afterSuper.blocked.map(\.id), ["pane-1"])
        XCTAssertEqual(afterSuper.stateFetchedAt, t1)

        // Recovery `ok: true` state frame updates blocked panes and stateFetchedAt normally.
        batch.receive(
            HubSSEEvent(type: "state", rawData: #"{"ok":true,"agents":[],"machines":[{"local":true,"name":"Hub"}]}"#),
            at: t4
        )
        let recovered = try XCTUnwrap(batch.project(over: afterSuper))
        let afterRecovery = DashboardFeedMerger.mergeCurrentCore(
            previous: afterSuper,
            fetched: recovered.dashboard,
            selection: recovered.selection,
            pendingMutationAt: .distantPast
        )
        XCTAssertTrue(afterRecovery.blocked.isEmpty)
        XCTAssertEqual(afterRecovery.stateFetchedAt, t4)

        // Genuinely malformed state frame still rejects the batch to trigger REST recovery.
        batch.receive(HubSSEEvent(type: "state", rawData: #"{"error":"malformed"}"#), at: t4.addingTimeInterval(1))
        XCTAssertFalse(batch.hasBothFeeds)
        XCTAssertNil(batch.project(over: afterRecovery))
    }

    func testOldFeedCannotRestoreOptimisticallySettledDecision() {
        let fetchedAt = Date(timeIntervalSince1970: 1_800_000_000)
        let settled = Dashboard(pendingFetchedAt: fetchedAt)
        let older = Dashboard(
            pending: [PendingDecision(id: "settled")],
            nodes: [NodeItem(id: localNodeID, name: "Hub")],
            pendingFetchedAt: fetchedAt,
            stateFetchedAt: fetchedAt
        )
        let merged = DashboardFeedMerger.mergeCurrentCore(
            previous: settled,
            fetched: older,
            selection: DashboardFeedSelection(hasSuper: true, hasState: true),
            pendingMutationAt: fetchedAt.addingTimeInterval(1)
        )
        XCTAssertTrue(merged.pending.isEmpty)
        XCTAssertEqual(merged.nodes, older.nodes)
    }

    func testSlowerRESTKeepsDetailsForTheCurrentStreamDialog() {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let streamed = Dashboard(
            blocked: [BlockedPane(id: "one", sig: "same"), BlockedPane(id: "two", sig: "current")],
            stateFetchedAt: now
        )
        let rest = Dashboard(
            blocked: [
                BlockedPane(id: "one", summary: "Current details", sig: "same"),
                BlockedPane(id: "two", summary: "Old details", sig: "expired")
            ],
            stateFetchedAt: now.addingTimeInterval(-1)
        )
        let merged = DashboardFeedMerger.mergeCurrentCore(
            previous: streamed,
            fetched: rest,
            selection: DashboardFeedSelection(hasState: true),
            pendingMutationAt: .distantPast
        )
        XCTAssertEqual(merged.stateFetchedAt, now)
        XCTAssertEqual(merged.blocked.map(\.summary), ["Current details", ""])
    }

    func testUnmanagedStreamPaneKeepsKnownAskDetails() throws {
        let previous = Dashboard(blocked: [
            BlockedPane(id: "external", title: "Approval", summary: "Proceed?", machineId: localNodeID, sig: "ask")
        ])
        var batch = DashboardStreamBatch()
        batch.receive(HubSSEEvent(
            type: "state",
            rawData: #"{"ok":true,"agents":[{"pane_id":"external","status":"blocked","is_agent":true}],"machines":[]}"#
        ))
        let result = try XCTUnwrap(batch.project(over: previous))
        let pane = try XCTUnwrap(result.dashboard.blocked.first)
        XCTAssertEqual([pane.sig, pane.summary, pane.title], ["ask", "Proceed?", "Approval"])
    }

    func testSlowerRESTFillsAskDetailsForUnsignedStreamDialog() throws {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let streamed = Dashboard(blocked: [BlockedPane(id: "external", at: now)], stateFetchedAt: now)
        let rest = Dashboard(
            blocked: [BlockedPane(id: "external", title: "Approval", summary: "Proceed?", sig: "ask", at: now)],
            stateFetchedAt: now.addingTimeInterval(-1)
        )
        let merged = DashboardFeedMerger.mergeCurrentCore(
            previous: streamed,
            fetched: rest,
            selection: DashboardFeedSelection(hasState: true),
            pendingMutationAt: .distantPast
        )
        let pane = try XCTUnwrap(merged.blocked.first)
        XCTAssertEqual([pane.sig, pane.summary, pane.title], ["ask", "Proceed?", "Approval"])
    }

    func testAcceptedStreamUpdateSchedulesTargetedAskDetails() throws {
        let source = try appSource("AppState+Sync")
        let start = try XCTUnwrap(source.range(of: "if next != baseline {"))
        let end = try XCTUnwrap(source.range(of: "private func resetDashboardStream()"))
        let publish = source[start.lowerBound..<end.lowerBound]
        XCTAssertTrue(publish.contains("refreshStreamAskDetails(") &&
                       !publish.contains("scheduleSSESync(") && !publish.contains("syncNow("),
                       "Publishing a stream update must schedule targeted ask details without a full refresh")
    }

    func testNewBlockedPaneAndChangedSignatureRequestOnlyTheirAskRoutes() async throws {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let previous = Dashboard(blocked: [
            BlockedPane(id: "changed", machineId: localNodeID, sig: "old"),
            BlockedPane(id: "unchanged", machineId: localNodeID)
        ], stateFetchedAt: now)
        var batch = DashboardStreamBatch()
        batch.receive(HubSSEEvent(
            type: "state",
            rawData: """
            {"ok":true,"agents":[{"pane_id":"new","status":"blocked"},
            {"pane_id":"changed","status":"blocked","ask_sig":"current"},
            {"pane_id":"unchanged","status":"blocked"}],"machines":[]}
            """
        ), at: now.addingTimeInterval(1))
        let result = try XCTUnwrap(batch.project(over: previous))
        let targets = DashboardFeedMerger.streamAskTargets(previous: previous, current: result.dashboard)
        XCTAssertEqual(Set(targets.map(\.id)), ["new", "changed"])
        XCTAssertTrue(DashboardFeedMerger.streamAskTargets(previous: result.dashboard, current: result.dashboard).isEmpty)

        StreamAskURLProtocol.reset()
        let configuration = URLSessionConfiguration.ephemeral
        configuration.protocolClasses = [StreamAskURLProtocol.self]
        let client = HubClient(configuration: configuration)
        let credentials = HubCredentials(origin: "https://stream-ask.example.invalid", deviceId: "test-device", token: "test-token")
        var updated = result.dashboard
        for pane in targets {
            let response = try await client.fetchAskDetails(credentials, for: pane)
            let detail = try XCTUnwrap(response)
            XCTAssertTrue(DashboardFeedMerger.applyStreamAskDetails(detail, requested: pane, to: &updated))
        }
        XCTAssertEqual(StreamAskURLProtocol.requestPaths.sorted(), ["/api/panes/changed/ask", "/api/panes/new/ask"])
        XCTAssertEqual(updated.blocked.filter { !$0.summary.isEmpty }.map(\.summary), ["Proceed?", "Proceed?"])
    }

    func testSuperFrameCanChangeDialogWithoutANewStateFrame() throws {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let previous = Dashboard(blocked: [
            BlockedPane(id: "worker", summary: "Old question", machineId: localNodeID, sig: "old")
        ], pendingFetchedAt: now, stateFetchedAt: now)
        var batch = DashboardStreamBatch()
        batch.receive(HubSSEEvent(
            type: "state", rawData: #"{"ok":true,"agents":[{"pane_id":"worker","status":"blocked"}],"machines":[]}"#
        ), at: now)
        batch.receive(HubSSEEvent(
            type: "super", rawData: #"{"pending":[],"activity":{"dialogs":{"worker":{"sig":"current"}}}}"#
        ), at: now.addingTimeInterval(1))
        let result = try XCTUnwrap(batch.project(over: previous))
        let merged = DashboardFeedMerger.mergeCurrentCore(
            previous: previous, fetched: result.dashboard, selection: result.selection, pendingMutationAt: .distantPast
        )
        XCTAssertEqual(merged.blocked.first?.sig, "current")
        XCTAssertEqual(DashboardFeedMerger.streamAskTargets(previous: previous, current: merged).map(\.id), ["worker"])
    }

    func testTargetedAskResponseDoesNotOverwriteNewerDialog() {
        let original = BlockedPane(id: "pane", sig: "old")
        let response = BlockedPane(id: "pane", summary: "Old details", sig: "old")
        let current = BlockedPane(id: "pane", sig: "current")
        var dashboard = Dashboard(blocked: [current])
        XCTAssertFalse(DashboardFeedMerger.applyStreamAskDetails(response, requested: original, to: &dashboard))
        XCTAssertEqual(dashboard.blocked, [current])
    }

    func testHealthyStreamUsesPeriodicRecoveryEvenWithPendingDecision() {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let dashboard = Dashboard(
            pending: [PendingDecision(id: "waiting")],
            pendingFetchedAt: now, stateFetchedAt: now, tasksFetchedAt: now, completedFetchedAt: now
        )
        XCTAssertEqual(OverviewRecoveryPolicy.effectiveResyncInterval(
            dashboard: dashboard, syncStatus: .synced, now: now, hasLiveDashboardStream: true
        ), SyncPolicy.idleResyncIntervalSeconds)
        XCTAssertEqual(OverviewRecoveryPolicy.effectiveResyncInterval(
            dashboard: dashboard, syncStatus: .offline, now: now
        ), SyncPolicy.activeResyncIntervalSeconds)
    }

    @MainActor
    func testSharedPublicationSkipsTimestampOnlyChangesThenPersistsFreshness() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try FileManager.default.removeItem(at: dir) }
        let store = SharedSnapshotStore(fileURL: dir.appendingPathComponent("dashboard.json"))
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        func snapshot(_ elapsed: TimeInterval, privacy: Bool = true) -> SharedDashboardSnapshot {
            let time = now.addingTimeInterval(elapsed)
            return SharedDashboardSnapshot(
                dashboard: Dashboard(pendingFetchedAt: time),
                origin: "https://example.invalid",
                deviceId: "test-device",
                isDemoMode: false,
                privacyLockscreen: privacy,
                syncStatus: .synced,
                savedAt: time
            )
        }

        let initial = await store.publishForApp(snapshot(0))
        let duplicate = await store.publishForApp(snapshot(1))
        let renewal = await store.publishForApp(snapshot(61))
        let privacyChange = await store.publishForApp(snapshot(62, privacy: false))
        let persisted = await store.loadForApp()
        XCTAssertEqual(initial, .saved(reloadWidgets: true))
        XCTAssertEqual(duplicate, .unchanged)
        XCTAssertEqual(renewal, .saved(reloadWidgets: false))
        XCTAssertEqual(privacyChange, .saved(reloadWidgets: true))
        XCTAssertEqual(persisted, snapshot(62, privacy: false))
        await store.clearForApp()
        let cleared = await store.loadForApp()
        XCTAssertNil(cleared)
    }

    func testLiveActivityRenewsFreshnessWithoutUpdatingEverySample() {
        let state = DuomuLiveContentState(kind: "decision", title: "One", updatedAt: 1_800_000_000)
        let now = Date(timeIntervalSince1970: TimeInterval(state.updatedAt))
        var refreshed = state
        refreshed.updatedAt += 1
        XCTAssertFalse(refreshed.needsUpdate(from: state, now: now))
        refreshed.privacy.toggle()
        XCTAssertTrue(refreshed.needsUpdate(from: state, now: now))
        refreshed.privacy.toggle()
        XCTAssertTrue(refreshed.needsUpdate(from: state, now: state.staleDate))
    }

    func testDetailEnrichmentKeepsDialogSignatureAndTaskDelivery() {
        var dashboard = Dashboard(
            blocked: [BlockedPane(id: "pane", sig: "current")],
            tasks: [TaskItem(path: "tasks/one.md")]
        )
        SnapshotProjection.applyDetails(to: &dashboard, asks: [
            "pane": ["asking": true, "sig": "old", "approval": ["question": "Outdated question"]]
        ], deliveries: ["tasks/one.md": ["status": "ready"]])
        XCTAssertEqual(dashboard.blocked.first?.summary, "")
        XCTAssertEqual(dashboard.tasks.first?.delivery?.status, "ready")
        SnapshotProjection.applyDetails(to: &dashboard, asks: [
            "pane": ["asking": true, "sig": "current", "approval": ["title": "Approval", "question": "Proceed?"]]
        ], deliveries: [:])
        XCTAssertEqual(dashboard.blocked.first?.title, "Approval")
        XCTAssertEqual(dashboard.blocked.first?.summary, "Proceed?")
    }
}

private final class StreamAskURLProtocol: URLProtocol {
    private static let lock = NSLock()
    private static var paths: [String] = []

    static var requestPaths: [String] { lock.withLock { paths } }

    static func reset() {
        lock.withLock { paths.removeAll() }
    }

    override class func canInit(with request: URLRequest) -> Bool {
        request.url?.host == "stream-ask.example.invalid"
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        guard let url = request.url,
              let response = HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil) else {
            client?.urlProtocol(self, didFailWithError: URLError(.badServerResponse))
            return
        }
        Self.lock.withLock { Self.paths.append(url.path) }
        let payload = #"{"asking":true,"sig":"current","approval":{"title":"Approval","question":"Proceed?"}}"#
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Data(payload.utf8))
        client?.urlProtocolDidFinishLoading(self)
    }

    override func stopLoading() {}
}
