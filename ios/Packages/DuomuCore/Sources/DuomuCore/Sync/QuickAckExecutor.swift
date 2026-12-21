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
            let checkResult = try? await runner.run(action: .acknowledge(id: decisionId), fresh: false)
            if checkResult == .sessionChanged {
                return false
            }
            let confirmedSettled: Bool = {
                switch checkResult {
                case .acknowledged, .chosen, .replied, .delegated, .alreadyClosed:
                    return true
                case .changed, .stillOpen, .unverified, .sessionChanged, .inFlight, .none:
                    return false
                }
            }()

            // Re-check credentials before fetching refreshed dashboard.
            guard let afterAck = readCreds(),
                  afterAck.origin == expectedOrigin,
                  afterAck.deviceId == expectedDeviceId else {
                return false
            }

            let fetchResult = try? await transport.fetchDashboardWithSelection(creds)
            let scope = DashboardSnapshotScope.live(creds)
            let committedSnapshot = snapshotStore.updateIfScopeMatches(
                expectedOrigin: expectedOrigin,
                expectedDeviceId: expectedDeviceId,
                currentCredentials: readCreds
            ) { latestSameScope in
                if let fetchResult {
                    var merged = DashboardFeedMerger.mergeScoped(
                        previous: latestSameScope?.dashboard,
                        previousScope: latestSameScope != nil ? scope : nil,
                        fetched: fetchResult.dashboard,
                        targetScope: scope,
                        selection: fetchResult.selection
                    )
                    if confirmedSettled {
                        merged.pending.removeAll { $0.id == decisionId }
                        merged.otherPending.removeAll { $0.id == decisionId }
                    }
                    return SharedDashboardSnapshot(
                        dashboard: merged,
                        origin: creds.origin,
                        deviceId: creds.deviceId,
                        isDemoMode: false,
                        privacyLockscreen: latestSameScope?.privacyLockscreen ?? true,
                        liveActivityEnabled: latestSameScope?.liveActivityEnabled ?? true,
                        liveRunningEnabled: latestSameScope?.liveRunningEnabled ?? true,
                        syncStatus: .synced,
                        savedAt: Date()
                    )
                }
                if confirmedSettled, let latestSameScope {
                    var updated = latestSameScope.dashboard
                    updated.pending.removeAll { $0.id == decisionId }
                    updated.otherPending.removeAll { $0.id == decisionId }
                    return SharedDashboardSnapshot(
                        dashboard: updated,
                        origin: creds.origin,
                        deviceId: creds.deviceId,
                        isDemoMode: false,
                        privacyLockscreen: latestSameScope.privacyLockscreen,
                        liveActivityEnabled: latestSameScope.liveActivityEnabled,
                        liveRunningEnabled: latestSameScope.liveRunningEnabled,
                        syncStatus: latestSameScope.syncStatus,
                        savedAt: Date()
                    )
                }
                return nil
            }
            if let committedSnapshot {
                onCommitted()
                await onSnapshotCommitted?(committedSnapshot)
                return true
            }
            return false

        case .demo(let demoSnapshot):
            let committedSnapshot = snapshotStore.updateIfScopeMatches(
                expectedOrigin: expectedOrigin,
                expectedDeviceId: expectedDeviceId,
                currentCredentials: readCurrentCredentials
            ) { latestDemo in
                let base = latestDemo ?? demoSnapshot
                var updated = base.dashboard
                updated.pending.removeAll { $0.id == decisionId }
                updated.otherPending.removeAll { $0.id == decisionId }
                return SharedDashboardSnapshot(
                    dashboard: updated,
                    origin: base.origin,
                    deviceId: base.deviceId,
                    isDemoMode: true,
                    privacyLockscreen: base.privacyLockscreen,
                    liveActivityEnabled: base.liveActivityEnabled,
                    liveRunningEnabled: base.liveRunningEnabled,
                    syncStatus: .synced,
                    savedAt: Date()
                )
            }
            if let committedSnapshot {
                onCommitted()
                await onSnapshotCommitted?(committedSnapshot)
                return true
            }
            return false

        case .rejected:
            return false
        }
    }
}
