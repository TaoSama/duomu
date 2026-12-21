import Foundation

/// The latest compact feeds for one SSE connection. A burst can be projected once,
/// with the other feed available for task, pane, and leader associations.
public struct DashboardStreamBatch: Sendable {
    private struct Frame: Sendable {
        let event: HubSSEEvent
        let receivedAt: Date
    }

    private var superFrame: Frame?
    private var stateFrame: Frame?

    public init() {}

    public mutating func receive(_ event: HubSSEEvent, at receivedAt: Date = Date()) {
        let frame = Frame(event: event, receivedAt: receivedAt)
        switch event.type {
        case "super": superFrame = frame
        case "state": stateFrame = frame
        default: break
        }
    }

    public var hasBothFeeds: Bool { superFrame != nil && stateFrame != nil }

    public func project(over previous: Dashboard) -> DashboardFetchResult? {
        let superView = superFrame?.event.jsonObject()
        let state = stateFrame?.event.jsonObject()
        // The compact Hub contract always includes pending (null for an empty Go slice).
        if superFrame != nil {
            guard let pending = superView?["pending"], pending is [Any] || pending is NSNull else { return nil }
        }
        if stateFrame != nil {
            guard (state?["ok"] as? Bool) == true else { return nil }
        }

        var projected = SnapshotProjection.project(
            superView: superView,
            state: state,
            pendingFetchedAt: superFrame?.receivedAt,
            stateFetchedAt: stateFrame?.receivedAt,
            previousTasks: previous.tasks
        )
        // Ask details are fetched via REST. Reuse them only for the same dialog.
        let blockedByID = Dictionary(previous.blocked.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
        for index in projected.blocked.indices {
            let pane = projected.blocked[index]
            guard let old = blockedByID[pane.id],
                  old.machineId == pane.machineId, old.at == pane.at,
                  !pane.sig.isEmpty, old.sig == pane.sig else { continue }
            projected.blocked[index].summary = old.summary
            if pane.title.isEmpty { projected.blocked[index].title = old.title }
        }

        return DashboardFetchResult(
            dashboard: projected,
            selection: DashboardFeedSelection(
                hasSuper: superFrame.map { $0.receivedAt > (previous.pendingFetchedAt ?? .distantPast) } ?? false,
                hasState: stateFrame.map { $0.receivedAt > (previous.stateFetchedAt ?? .distantPast) } ?? false
            )
        )
    }
}
