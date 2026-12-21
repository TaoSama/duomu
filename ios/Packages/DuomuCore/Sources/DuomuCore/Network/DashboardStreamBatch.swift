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
            guard let pending = superView?["pending"], pending is [[String: Any]] || pending is NSNull else { return nil }
        }
        if stateFrame != nil {
            guard (state?["ok"] as? Bool) == true,
                  let agents = state?["agents"], agents is [[String: Any]] || agents is NSNull,
                  let machines = state?["machines"], machines is [[String: Any]] || machines is NSNull else { return nil }
        }

        var projected = SnapshotProjection.project(
            superView: superView,
            state: state,
            pendingFetchedAt: superFrame?.receivedAt,
            stateFetchedAt: stateFrame?.receivedAt,
            previousTasks: previous.tasks
        )
        DashboardFeedMerger.keepAskDetails(in: &projected.blocked, from: previous.blocked)

        let hasNewSuper = superFrame.map { $0.receivedAt > (previous.pendingFetchedAt ?? .distantPast) } ?? false
        let previousStateAt = previous.stateFetchedAt ?? .distantPast
        let hasStateUpdate = stateFrame.map {
            $0.receivedAt > previousStateAt || (hasNewSuper && $0.receivedAt == previousStateAt)
        } ?? false
        return DashboardFetchResult(
            dashboard: projected,
            selection: DashboardFeedSelection(hasSuper: hasNewSuper, hasState: hasStateUpdate)
        )
    }
}
