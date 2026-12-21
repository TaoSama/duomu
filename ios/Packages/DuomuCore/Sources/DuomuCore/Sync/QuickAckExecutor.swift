import Foundation

/// Scope-guarded quick-acknowledge executor shared by Live Activity and Widget intents.
///
/// Guarantees:
/// - Never touches `SharedPrivacyStore` (Settings owns lock-screen privacy exclusively).
/// - Validates active credentials before `CheckProtocol` submission, during `isCurrent`,
///   AND inside the exclusive file-lock commit boundary (`saveIfScopeMatches`) after
///   `fetchDashboard` returns, so unpairing or switching Hubs while requests are in flight
///   can never post to the wrong Hub, overwrite a new Hub's snapshot, or resurrect a
///   cleared snapshot.
public struct QuickAckExecutor: Sendable {
    private let snapshotStore: SharedSnapshotStore
    private let readCurrentCredentials: @Sendable () -> HubCredentials?
    private let transport: HubTransportProtocol
    private let onCommitted: @Sendable () -> Void
    private let onSnapshotCommitted: (@Sendable (SharedDashboardSnapshot) async -> Void)?

    public init(
        snapshotStore: SharedSnapshotStore = SharedSnapshotStore(),
        readCurrentCredentials: @escaping @Sendable () -> HubCredentials?,
        transport: HubTransportProtocol = HubClient(),
        onCommitted: @escaping @Sendable () -> Void = {},
        onSnapshotCommitted: (@Sendable (SharedDashboardSnapshot) async -> Void)? = nil
    ) {
        self.snapshotStore = snapshotStore
        self.readCurrentCredentials = readCurrentCredentials
        self.transport = transport
        self.onCommitted = onCommitted
        self.onSnapshotCommitted = onSnapshotCommitted
    }

    @discardableResult
    public func execute(
        decisionId: String,
        expectedOrigin: String,
        expectedDeviceId: String
    ) async -> Bool {
        guard !decisionId.isEmpty else { return false }

        let cachedSnapshot = snapshotStore.load()
        let target = QuickAckScopeGuard.resolve(
            expectedOrigin: expectedOrigin,
            expectedDeviceId: expectedDeviceId,
            activeCredentials: readCurrentCredentials(),
            cachedSnapshot: cachedSnapshot
        )

        switch target {
        case .hub(let creds):
            let readCreds = self.readCurrentCredentials
            let transport = self.transport
            let runner = CheckProtocol(
                readDecision: { id in try await transport.fetchDecisionDetail(creds, id: id) },
                refreshPending: { id in
                    let pending = try await transport.fetchPending(creds)
                    return pending.first(where: { $0.id == id })
                },
                postDecision: { action in
                    try await transport.submitDecision(
                        creds,
                        id: action.id,
                        choice: action.choice,
                        reply: action.trimmedReply
                    )
                    return true
                },
                isCurrent: {
                    guard let current = readCreds() else { return false }
                    return current.origin == expectedOrigin && current.deviceId == expectedDeviceId
                }
            )
            _ = try? await runner.run(action: .acknowledge(id: decisionId), fresh: false)

            // Re-check credentials before fetching refreshed dashboard.
            guard let afterAck = readCreds(),
                  afterAck.origin == expectedOrigin,
                  afterAck.deviceId == expectedDeviceId else {
                return false
            }

            let previousDashboard = (cachedSnapshot?.origin == creds.origin && cachedSnapshot?.isDemoMode == false)
                ? cachedSnapshot?.dashboard
                : nil
            if let refreshed = try? await transport.fetchDashboard(creds, previous: previousDashboard) {
                let nextSnapshot = SharedDashboardSnapshot(
                    dashboard: refreshed,
                    origin: creds.origin,
                    deviceId: creds.deviceId,
                    isDemoMode: false,
                    liveActivityEnabled: cachedSnapshot?.liveActivityEnabled ?? true,
                    liveRunningEnabled: cachedSnapshot?.liveRunningEnabled ?? true,
                    syncStatus: .synced,
                    savedAt: Date()
                )
                let committed = snapshotStore.saveIfScopeMatches(
                    nextSnapshot,
                    expectedOrigin: expectedOrigin,
                    expectedDeviceId: expectedDeviceId,
                    currentCredentials: readCreds
                )
                if committed {
                    onCommitted()
                    await onSnapshotCommitted?(nextSnapshot)
                }
                return committed
            }
            return false

        case .demo(let demoSnapshot):
            var updated = demoSnapshot.dashboard
            updated.pending.removeAll { $0.id == decisionId }
            let nextSnapshot = SharedDashboardSnapshot(
                dashboard: updated,
                origin: demoSnapshot.origin,
                deviceId: demoSnapshot.deviceId,
                isDemoMode: true,
                liveActivityEnabled: demoSnapshot.liveActivityEnabled,
                liveRunningEnabled: demoSnapshot.liveRunningEnabled,
                syncStatus: .synced,
                savedAt: Date()
            )
            let committed = snapshotStore.saveIfScopeMatches(
                nextSnapshot,
                expectedOrigin: expectedOrigin,
                expectedDeviceId: expectedDeviceId,
                currentCredentials: readCurrentCredentials
            )
            if committed {
                onCommitted()
                await onSnapshotCommitted?(nextSnapshot)
            }
            return committed

        case .rejected:
            return false
        }
    }
}
