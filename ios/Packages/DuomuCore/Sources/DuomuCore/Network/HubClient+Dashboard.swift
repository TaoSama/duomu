import Foundation

private struct SendableJSONBox: @unchecked Sendable {
    let object: [String: Any]
}

private enum OptionalDetailResult: Sendable {
    case ask(String, SendableJSONBox)
    case delivery(String, SendableJSONBox)
}

private enum FeedFetchOutcome: Sendable {
    case ok(SendableJSONBox)
    case unauthorized
    case cancelled
    case failed(HubClientError)

    var object: [String: Any]? {
        if case .ok(let box) = self { return box.object }
        return nil
    }

    var isUnauthorized: Bool {
        if case .unauthorized = self { return true }
        return false
    }

    var isCancelled: Bool {
        if case .cancelled = self { return true }
        return false
    }

    var failureError: HubClientError? {
        if case .failed(let error) = self { return error }
        return nil
    }
}

extension HubClient {
    public func fetchDashboard(_ credentials: HubCredentials) async throws -> Dashboard {
        try await fetchDashboard(credentials, previous: nil)
    }

    public func fetchDashboard(_ credentials: HubCredentials, previous: Dashboard?) async throws -> Dashboard {
        let result = try await fetchDashboardWithSelection(credentials)
        return DashboardFeedMerger.merge(
            previous: previous,
            fetched: result.dashboard,
            selection: result.selection
        )
    }

    public func fetchDashboardWithSelection(_ credentials: HubCredentials) async throws -> DashboardFetchResult {
        let fetchedAt = Date()
        let dayWindow = LocalDayWindow.current(now: fetchedAt)
        let timeout = feedTimeoutSeconds

        async let superRes = fetchFeedWithTimeout(
            credentials: credentials,
            path: "/api/super",
            query: ["workers": "summary", "entries": "0"],
            timeoutSeconds: timeout
        )
        async let stateRes = fetchFeedWithTimeout(
            credentials: credentials,
            path: "/api/state",
            timeoutSeconds: timeout
        )
        async let tasksRes = fetchFeedWithTimeout(
            credentials: credentials,
            path: "/api/super/memory",
            query: ["area": "tasks"],
            timeoutSeconds: timeout
        )
        async let completedRes = fetchFeedWithTimeout(
            credentials: credentials,
            path: "/api/super/tasks/completed",
            query: ["from": dayWindow.from, "to": dayWindow.to],
            timeoutSeconds: timeout
        )
        async let inboxRes = fetchFeedWithTimeout(
            credentials: credentials,
            path: "/api/inbox",
            timeoutSeconds: timeout
        )
        async let timersRes = fetchFeedWithTimeout(
            credentials: credentials,
            path: "/api/super/timers",
            timeoutSeconds: timeout
        )

        let superOutcome = await superRes
        let stateOutcome = await stateRes
        let tasksOutcome = await tasksRes
        let completedOutcome = await completedRes
        let inboxOutcome = await inboxRes
        let timersOutcome = await timersRes

        let allOutcomes = [superOutcome, stateOutcome, tasksOutcome, completedOutcome, inboxOutcome, timersOutcome]
        if allOutcomes.contains(where: \.isUnauthorized) {
            throw HubClientError.httpStatus(401)
        }
        if Task.isCancelled || allOutcomes.allSatisfy(\.isCancelled) {
            throw CancellationError()
        }

        let superView = superOutcome.object
        let state = stateOutcome.object
        let stateOK = (state?["ok"] as? Bool) == true
        let memory = tasksOutcome.object
        let completed = completedOutcome.object
        let inbox = inboxOutcome.object
        let timers = timersOutcome.object

        let selection = DashboardFeedSelection(
            hasSuper: superView != nil,
            hasState: stateOK,
            hasTasks: memory != nil,
            hasCompleted: completed != nil,
            hasInbox: inbox != nil,
            hasTimers: timers != nil
        )

        guard selection.hasAnyFeed else {
            let firstError = superOutcome.failureError
                ?? stateOutcome.failureError
                ?? tasksOutcome.failureError
                ?? completedOutcome.failureError
                ?? inboxOutcome.failureError
                ?? timersOutcome.failureError
                ?? HubClientError.network("Failed to reach Hub.")
            throw firstError
        }

        var projected = SnapshotProjection.project(
            superView: superView,
            state: state,
            lastGoodState: stateOK ? state : nil,
            memory: memory,
            completed: completed,
            inbox: inbox,
            timers: timers,
            pendingFetchedAt: superView != nil ? fetchedAt : nil,
            stateFetchedAt: stateOK ? fetchedAt : nil,
            tasksFetchedAt: memory != nil ? fetchedAt : nil,
            inboxFetchedAt: inbox != nil ? fetchedAt : nil,
            completedFetchedAt: completed != nil ? fetchedAt : nil,
            timersFetchedAt: timers != nil ? fetchedAt : nil,
            now: fetchedAt
        )

        // Fetch ask details for top 4 active blocked panes (when state succeeded) and delivery details
        // for top 6 active tasks (when tasks succeeded), each bounded by `detailTimeoutSeconds`.
        try Task.checkCancellation()
        let blockedPanes = selection.hasState ? Array(projected.activeBlocked.prefix(SyncPolicy.dashboardAskDetailLimit)) : []
        let recentTasks = selection.hasTasks
            ? Array(
                projected.tasks
                    .sorted { ($0.updatedAt ?? .distantPast) > ($1.updatedAt ?? .distantPast) }
                    .prefix(6)
            )
            : []

        var asks: [String: [String: Any]] = [:]
        var deliveries: [String: [String: Any]] = [:]
        let detailTimeout = detailTimeoutSeconds
        if !blockedPanes.isEmpty || !recentTasks.isEmpty {
            try await withThrowingTaskGroup(of: OptionalDetailResult?.self) { group in
                for pane in blockedPanes {
                    group.addTask {
                        guard let ask = try await self.fetchPaneAsk(credentials, paneID: pane.id) else { return nil }
                        return .ask(pane.id, ask)
                    }
                }
                for task in recentTasks {
                    let taskPath = task.path
                    group.addTask {
                        let outcome = await self.fetchFeedWithTimeout(
                            credentials: credentials,
                            path: "/api/super/task/delivery",
                            query: ["path": taskPath],
                            timeoutSeconds: detailTimeout
                        )
                        if outcome.isUnauthorized { throw HubClientError.httpStatus(401) }
                        if outcome.isCancelled { throw CancellationError() }
                        guard let delivery = outcome.object else { return nil }
                        return .delivery(taskPath, SendableJSONBox(object: delivery))
                    }
                }
                for try await result in group {
                    switch result {
                    case .ask(let paneID, let box):
                        asks[paneID] = box.object
                    case .delivery(let taskPath, let box):
                        deliveries[taskPath] = box.object
                    case nil:
                        break
                    }
                }
            }
        }

        SnapshotProjection.applyDetails(to: &projected, asks: asks, deliveries: deliveries)
        return DashboardFetchResult(dashboard: projected, selection: selection)
    }

    public func fetchAskDetails(_ credentials: HubCredentials, for pane: BlockedPane) async throws -> BlockedPane? {
        guard let ask = try await fetchPaneAsk(credentials, paneID: pane.id) else { return nil }
        return SnapshotProjection.enrichingAsk(pane, with: ask.object)
    }

    private func fetchPaneAsk(_ credentials: HubCredentials, paneID: String) async throws -> SendableJSONBox? {
        guard let encoded = paneID.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) else { return nil }
        let outcome = await fetchFeedWithTimeout(
            credentials: credentials, path: "/api/panes/\(encoded)/ask", timeoutSeconds: detailTimeoutSeconds
        )
        if outcome.isUnauthorized { throw HubClientError.httpStatus(401) }
        if outcome.isCancelled { throw CancellationError() }
        guard case .ok(let ask) = outcome else { return nil }
        return ask
    }

    private func fetchFeedWithTimeout(
        credentials: HubCredentials,
        path: String,
        query: [String: String] = [:],
        timeoutSeconds: TimeInterval
    ) async -> FeedFetchOutcome {
        do {
            let box = try await withThrowingTaskGroup(of: SendableJSONBox.self) { group in
                group.addTask {
                    let obj = try await self.getJSON(credentials: credentials, path: path, query: query)
                    return SendableJSONBox(object: obj)
                }
                group.addTask {
                    let nanos = UInt64(max(timeoutSeconds, 0.05) * 1_000_000_000)
                    try await Task.sleep(nanoseconds: nanos)
                    throw HubClientError.network("Hub feed \(path) timed out.")
                }
                defer { group.cancelAll() }
                guard let first = try await group.next() else {
                    throw HubClientError.network("Hub feed \(path) returned no result.")
                }
                return first
            }
            return .ok(box)
        } catch let error as HubClientError {
            if error.isUnauthorized { return .unauthorized }
            return .failed(error)
        } catch {
            if Self.isCancellationError(error) || Task.isCancelled {
                return .cancelled
            }
            return .failed(.network(error.localizedDescription))
        }
    }
}
