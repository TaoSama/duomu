import Foundation

public struct LocalDayWindow: Equatable, Sendable {
    public let from: String
    public let to: String
    public let start: Date
    public let end: Date

    public func contains(_ date: Date) -> Bool {
        date >= start && date < end
    }

    public static func current(now: Date = Date(), timeZone: TimeZone = .current) -> LocalDayWindow {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = timeZone
        let start = calendar.startOfDay(for: now)
        let end = calendar.date(byAdding: .day, value: 1, to: start) ?? start.addingTimeInterval(86_400)
        let formatter = ISO8601DateFormatter()
        formatter.timeZone = timeZone
        formatter.formatOptions = [.withInternetDateTime]
        return LocalDayWindow(
            from: formatter.string(from: start),
            to: formatter.string(from: end),
            start: start,
            end: end
        )
    }
}

public enum HubDateParser {
    private static let fractionalFormatter: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }()

    private static let plainFormatter: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime]
        return f
    }()

    public static func parse(_ raw: String?) -> Date? {
        guard let value = raw?.trimmingCharacters(in: .whitespacesAndNewlines),
              !value.isEmpty,
              value != "0001-01-01T00:00:00Z"
        else {
            return nil
        }
        return fractionalFormatter.date(from: value) ?? plainFormatter.date(from: value)
    }
}

/// Projects raw Hub feed JSON dictionaries into a unified `Dashboard` snapshot.
/// Mirrors Android `SnapshotParts.kt`, `TaskProjection.kt`, `InboxAndHistory.kt`, and `DeliveryItem.kt`.
public struct SnapshotProjection {
    private struct WorkerSnapshot {
        let name: String
        let pane: String
        let createdAt: Date?
        let machineId: String
        let status: String
        let ended: Bool
        let statusFetchedAt: Date?
        let matchedPane: Bool
    }

    private static let busyStates: Set<String> = ["working", "compacting", "starting", "waiting"]
    private static let headingSeparator = try! NSRegularExpression(pattern: "^\\s*[·:：\\-—|]\\s*")
    private static let triggerRef = try! NSRegularExpression(pattern: "[（(][^（）()]*#?\\bt\\d+\\b[^（）()]*[）)]|#t\\d+\\b")
    private static let extraWhitespace = try! NSRegularExpression(pattern: "\\s{2,}")
    private static let goalField = try! NSRegularExpression(pattern: "^[-*>\\s]*(?:\\*\\*)?目标(?:\\*\\*)?\\s*[:：]\\s*(.+)$")
    private static let nextField = try! NSRegularExpression(pattern: "^[-*>\\s]*(?:\\*\\*)?下一步(?:\\*\\*)?\\s*[:：]\\s*(.+)$")
    private static let stampedLine = try! NSRegularExpression(pattern: "^[-*]\\s*\\d{1,2}:\\d{2}\\s")
    private static let waitingPhase = try! NSRegularExpression(pattern: "问人|等人|待人|人在场|给人选|待你|问你")
    private static let shippingPhase = try! NSRegularExpression(pattern: "合\\s*main|排队发版|待发版|随\\s*\\.\\d+|随\\s*v[\\d.]+\\s*上线")

    public static func project(
        superView: [String: Any]? = nil,
        state: [String: Any]? = nil,
        lastGoodState: [String: Any]? = nil,
        memory: [String: Any]? = nil,
        completed: [String: Any]? = nil,
        inbox: [String: Any]? = nil,
        timers: [String: Any]? = nil,
        asks: [String: [String: Any]] = [:],
        deliveries: [String: [String: Any]] = [:],
        pendingFetchedAt: Date? = nil,
        stateFetchedAt: Date? = nil,
        tasksFetchedAt: Date? = nil,
        inboxFetchedAt: Date? = nil,
        completedFetchedAt: Date? = nil,
        timersFetchedAt: Date? = nil,
        asksFetchedAt: Date? = nil,
        now: Date = Date(),
        timeZone: TimeZone = .current,
        previousTasks: [TaskItem]? = nil
    ) -> Dashboard {
        let stateAvailable = (state?["ok"] as? Bool) == true
        let paneState = stateAvailable ? state : lastGoodState
        let panes = objects(paneState, "agents").filter { !string($0, "pane_id").isEmpty }
        var paneById: [String: [String: Any]] = [:]
        for p in panes {
            paneById[string(p, "pane_id")] = p
        }
        let machineState = (state?["machines"] is [Any]) ? state : paneState
        let nodes = projectNodes(state: machineState, panes: panes, stateAvailable: stateAvailable)

        let activity = (superView?["activity"] as? [String: Any]) ?? projectSuperActivity(superView)
        let workers = objects(superView, "workers").compactMap {
            projectWorker($0, paneById: paneById, workerFetchedAt: pendingFetchedAt, paneFetchedAt: stateFetchedAt)
        }
        let pending = projectPending(superView, key: "pending")
        let rawOtherPending = projectPending(superView, key: "other_pending")
        let tasks = previousTasks ?? projectTasks(
            memory: memory,
            tasksFetchedAt: tasksFetchedAt,
            workers: workers,
            pending: pending,
            pendingFetchedAt: pendingFetchedAt
        )
        let leaders = projectLeaders(
            superView: superView,
            nodes: nodes,
            panes: paneById,
            tasks: tasks,
            cardActivity: activity["cards"] as? [String: Any]
        )

        func enrichPending(_ items: [PendingDecision]) -> [PendingDecision] {
            items.map { entry -> PendingDecision in
                let matchingTask = tasks.first(where: { $0.decision == entry.id })
                    ?? singleMatch(tasks) { !entry.task.isEmpty && $0.workerNames.contains(entry.task) }
                let matchingLeader = leaders.first(where: { $0.decision == entry.id })
                let matchingWorker = workers.filter {
                    $0.name == entry.task && (entry.at == nil || $0.createdAt == nil || ($0.createdAt! <= entry.at!))
                }.max { ($0.createdAt ?? .distantPast) < ($1.createdAt ?? .distantPast) }

                var copy = entry
                copy.taskPath = matchingTask?.path ?? matchingLeader?.taskPath ?? ""
                let taskMachine = matchingTask?.machineId ?? ""
                let leaderMachine = matchingLeader?.machineId ?? ""
                copy.machineId = !taskMachine.isEmpty ? taskMachine : (!leaderMachine.isEmpty ? leaderMachine : (matchingWorker?.machineId ?? ""))
                copy.taskTitle = matchingTask?.title ?? matchingLeader?.title ?? ""
                return copy
            }
        }

        let pendingWithTask = enrichPending(pending)
        let mainPendingIds = Set(pendingWithTask.map(\.id))
        let otherPendingWithTask = enrichPending(rawOtherPending.filter { !mainPendingIds.contains($0.id) })

        var workerByPane: [String: WorkerSnapshot] = [:]
        for w in workers.filter({ $0.matchedPane && !$0.pane.isEmpty && !$0.status.isEmpty })
            .sorted(by: { ($0.createdAt ?? .distantPast) < ($1.createdAt ?? .distantPast) }) {
            workerByPane[w.pane] = w
        }

        let blocked = projectBlockedPanes(
            panes: panes,
            workerByPane: workerByPane,
            stateFetchedAt: stateFetchedAt,
            nodes: nodes,
            tasks: tasks,
            dialogActivity: activity["dialogs"] as? [String: Any]
        )

        let openTaskCount = tasks.count

        var dashboard = Dashboard(
            pending: pendingWithTask,
            otherPending: otherPendingWithTask,
            blocked: blocked,
            tasks: tasks,
            openTaskCount: openTaskCount,
            leaders: leaders,
            inbox: projectInbox(inbox),
            completed: projectCompleted(completed, now: now, timeZone: timeZone),
            nodes: nodes,
            timers: projectTimers(timers),
            inboxChannels: projectInboxChannels(inbox),
            workbenchEnabled: (superView?["workbench"] as? Bool) == true,
            stateAvailable: stateAvailable,
            pendingFetchedAt: pendingFetchedAt,
            stateFetchedAt: stateFetchedAt,
            tasksFetchedAt: tasksFetchedAt,
            inboxFetchedAt: inboxFetchedAt,
            completedFetchedAt: completedFetchedAt,
            timersFetchedAt: timersFetchedAt
        )
        applyDetails(to: &dashboard, asks: asks, deliveries: deliveries)
        return dashboard
    }

    static func applyDetails(
        to dashboard: inout Dashboard,
        asks: [String: [String: Any]],
        deliveries: [String: [String: Any]]
    ) {
        if !asks.isEmpty {
            for index in dashboard.blocked.indices {
                let pane = dashboard.blocked[index]
                if let ask = asks[pane.id], let enriched = enrichingAsk(pane, with: ask) {
                    dashboard.blocked[index] = enriched
                }
            }
        }
        if !deliveries.isEmpty {
            for index in dashboard.tasks.indices {
                if let delivery = deliveries[dashboard.tasks[index].path] {
                    dashboard.tasks[index].delivery = parseDelivery(delivery)
                }
            }
        }
    }

    static func enrichingAsk(_ original: BlockedPane, with ask: [String: Any]) -> BlockedPane? {
        let sig = string(ask, "sig")
        guard bool(ask, "asking"), original.sig.isEmpty || original.sig == sig else { return nil }
        let approval = ask["approval"] as? [String: Any]
        var pane = original
        if pane.title.isEmpty { pane.title = string(approval, "title") }
        pane.summary = string(approval, "question")
        if pane.sig.isEmpty { pane.sig = sig }
        return pane
    }

    public static func isTaskPath(_ path: String, archived: Bool = false) -> Bool {
        let prefix = archived ? "tasks/done/" : "tasks/"
        guard path.hasPrefix(prefix) else { return false }
        let name = String(path.dropFirst(prefix.count))
        guard name.hasSuffix(".md"), name.count > 3, !name.contains("/"), !name.contains("\\") else {
            return false
        }
        return !name.unicodeScalars.contains { CharacterSet.controlCharacters.contains($0) }
    }

    public static func parseDelivery(_ payload: [String: Any]) -> DeliveryItem {
        let pull: DeliveryPull? = (payload["pr"] as? [String: Any]).map { pr in
            DeliveryPull(
                url: string(pr, "url"),
                title: string(pr, "title"),
                number: int(pr, "number"),
                repository: string(pr, "repository"),
                status: string(pr, "status"),
                base: string(pr, "base"),
                headRef: string(pr, "head_ref"),
                head: string(pr, "head"),
                files: int(pr, "files"),
                additions: int(pr, "additions"),
                deletions: int(pr, "deletions")
            )
        }
        let branch: DeliveryBranch? = (payload["branch"] as? [String: Any]).map { br in
            DeliveryBranch(
                name: string(br, "name"),
                sha: string(br, "sha"),
                title: string(br, "title"),
                merged: string(br, "merged")
            )
        }
        let change: DeliveryChange? = (payload["change"] as? [String: Any]).map { ch in
            DeliveryChange(
                title: string(ch, "title"),
                head: string(ch, "head"),
                base: string(ch, "base")
            )
        }
        let artifacts = objects(payload, "artifacts").compactMap { item -> DeliveryArtifact? in
            let path = string(item, "path")
            guard !path.isEmpty else { return nil }
            return DeliveryArtifact(
                path: path,
                name: string(item, "name"),
                kind: string(item, "kind"),
                version: string(item, "version"),
                old: bool(item, "old"),
                capturedAt: HubDateParser.parse(string(item, "captured"))
            )
        }
        return DeliveryItem(
            status: string(payload, "status"),
            pull: pull,
            branch: branch,
            change: change,
            artifacts: artifacts
        )
    }

    // MARK: - Private helpers

    private static func effectiveAgentStatus(_ status: String, quietAsk: Bool) -> String {
        (status == "blocked" && quietAsk) ? "working" : status
    }

    private static func isBlockingAgent(_ pane: [String: Any]) -> Bool {
        effectiveAgentStatus(string(pane, "status"), quietAsk: bool(pane, "quiet_ask")) == "blocked"
    }

    private static func isPaneBlocking(_ pane: [String: Any], workerByPane: [String: WorkerSnapshot]) -> Bool {
        if let matched = workerByPane[string(pane, "pane_id")] {
            return matched.status == "blocked"
        }
        return isBlockingAgent(pane)
    }

    private static func machineKey(_ raw: String) -> String {
        raw.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? localNodeID : raw
    }

    private static func projectPending(_ payload: [String: Any]?, key: String = "pending") -> [PendingDecision] {
        var seen: Set<String> = []
        return objects(payload, key).compactMap { entry in
            let id = string(entry, "id")
            guard !id.isEmpty, seen.insert(id).inserted else { return nil }
            return PendingDecision(
                id: id,
                summary: string(entry, "summary"),
                task: string(entry, "task"),
                check: bool(entry, "check"),
                at: HubDateParser.parse(string(entry, "at")),
                options: strings(entry, "options"),
                requireChoice: bool(entry, "require_choice"),
                explicit: bool(entry, "explicit"),
                autoPick: AutoPickInfo.parse(entry["auto_pick"] as? [String: Any])
            )
        }
    }

    private static func projectWorker(
        _ payload: [String: Any],
        paneById: [String: [String: Any]],
        workerFetchedAt: Date?,
        paneFetchedAt: Date?
    ) -> WorkerSnapshot? {
        let name = string(payload, "name")
        guard !name.isEmpty else { return nil }
        let id = string(payload, "pane_id")
        let session = string(payload, "session")
        let ended = bool(payload, "ended")
        let pane: [String: Any]? = ended ? nil : paneById[id].flatMap { p in
            let pSession = string(p, "session")
            guard string(p, "name") == name,
                  session.isEmpty || pSession.isEmpty || pSession == session
            else { return nil }
            return p
        }

        let machineId: String
        if let pane {
            machineId = machineKey(string(pane, "machine"))
        } else if !id.isEmpty {
            let suffix = id.contains("@") ? String(id.split(separator: "@").last ?? "") : ""
            machineId = machineKey(suffix)
        } else if payload["machine"] != nil {
            machineId = machineKey(string(payload, "machine"))
        } else {
            machineId = ""
        }

        let paneStatus = pane.map { string($0, "status") } ?? ""
        let workerStatus = string(payload, "status")
        let preferWorker = workerFetchedAt != nil && (paneFetchedAt == nil || workerFetchedAt! > paneFetchedAt!)
        let usePane = !paneStatus.isEmpty && (workerStatus.isEmpty || !preferWorker)
        let status = usePane
            ? effectiveAgentStatus(paneStatus, quietAsk: pane.map { bool($0, "quiet_ask") } ?? false)
            : effectiveAgentStatus(workerStatus, quietAsk: bool(payload, "quiet_ask"))

        let paneId = pane.map { string($0, "pane_id") } ?? ""
        return WorkerSnapshot(
            name: name,
            pane: paneId.isEmpty ? id : paneId,
            createdAt: HubDateParser.parse(string(payload, "created_at")),
            machineId: machineId,
            status: status,
            ended: ended,
            statusFetchedAt: usePane ? paneFetchedAt : workerFetchedAt,
            matchedPane: pane != nil
        )
    }

    private static func projectNodes(
        state: [String: Any]?,
        panes: [[String: Any]],
        stateAvailable: Bool
    ) -> [NodeItem] {
        var counts: [String: Int] = [:]
        for pane in panes {
            counts[machineKey(string(pane, "machine")), default: 0] += 1
        }
        var seen: Set<String> = []
        return objects(state, "machines").compactMap { node in
            let local = bool(node, "local")
            let id = local ? localNodeID : string(node, "id")
            guard !id.isEmpty, seen.insert(id).inserted else { return nil }
            let rawName = string(node, "name")
            return NodeItem(
                id: id,
                name: rawName.isEmpty ? (local ? "Hub" : id) : rawName,
                os: string(node, "os"),
                version: string(node, "version"),
                local: local,
                online: local ? stateAvailable : bool(node, "online"),
                sessions: counts[id] ?? 0
            )
        }
    }

    private static func projectBlockedPanes(
        panes: [[String: Any]],
        workerByPane: [String: WorkerSnapshot],
        stateFetchedAt: Date?,
        nodes: [NodeItem],
        tasks: [TaskItem],
        dialogActivity: [String: Any]?
    ) -> [BlockedPane] {
        var seen: Set<String> = []
        let items = panes.filter { isPaneBlocking($0, workerByPane: workerByPane) }.compactMap { pane -> BlockedPane? in
            let id = string(pane, "pane_id")
            guard !id.isEmpty, seen.insert(id).inserted else { return nil }
            let matched = workerByPane[id]
            let rawDialog = dialogActivity?[id] as? [String: Any]
            let dialog = (rawDialog != nil && !bool(rawDialog, "done")) ? rawDialog : nil
            let dialogSig = string(dialog, "sig")
            let machineId = machineKey(string(pane, "machine"))
            let task = singleMatch(tasks) { $0.workerPanes.contains(id) }

            let title = [
                string(pane, "topic"),
                string(pane, "name"),
                string(pane, "title")
            ].first(where: { !$0.isEmpty }) ?? ""

            return BlockedPane(
                id: id,
                title: title,
                machineId: machineId,
                machineName: nodes.first(where: { $0.id == machineId })?.name ?? "",
                sig: dialogSig.isEmpty ? string(pane, "ask_sig") : dialogSig,
                at: HubDateParser.parse(string(dialog, "at")) ?? HubDateParser.parse(string(pane, "human_at")),
                taskPath: task?.path ?? "",
                taskTitle: task?.title ?? "",
                archived: bool(pane, "archived"),
                statusFetchedAt: matched?.statusFetchedAt ?? stateFetchedAt
            )
        }
        return items.sorted { ($0.at ?? .distantPast) > ($1.at ?? .distantPast) }
    }

    private static func projectLeaders(
        superView: [String: Any]?,
        nodes: [NodeItem],
        panes: [String: [String: Any]],
        tasks: [TaskItem],
        cardActivity: [String: Any]?
    ) -> [LeaderItem] {
        var seen: Set<String> = []
        return objects(superView, "leaders").compactMap { leader in
            let id = string(leader, "id")
            guard !id.isEmpty, seen.insert(id).inserted else { return nil }
            let paneId = string(leader, "pane")
            let machineName = string(leader, "machine_name")
            let machineId: String
            if let pane = panes[paneId] {
                machineId = machineKey(string(pane, "machine"))
            } else {
                machineId = singleMatch(nodes) { $0.name == machineName }?.id ?? ""
            }
            let decisionId = string(leader, "decision")
            let task = singleMatch(tasks) {
                (!decisionId.isEmpty && $0.decision == decisionId) || $0.workerPanes.contains(paneId)
            }
            let card = string(leader, "card")
            let progress = (leader["progress"] as? [String: Any]).map(projectLeaderProgress)
            let children: ChildCounts? = (leader["child_counts"] as? [String: Any]).flatMap { cc in
                let completed = int(cc, "completed", default: -1)
                let total = int(cc, "total", default: -1)
                guard total > 0, completed >= 0, completed <= total else { return nil }
                return ChildCounts(completed: completed, total: total)
            }
            let note = string(leader, "note")
            return LeaderItem(
                id: id,
                title: string(leader, "title"),
                state: string(leader, "state"),
                note: note.isEmpty ? string(leader, "evidence") : note,
                parent: string(leader, "parent"),
                card: card,
                decision: decisionId,
                pane: paneId,
                machineName: machineName,
                progress: progress,
                children: children,
                machineId: machineId,
                taskPath: task?.path ?? "",
                updatedAt: progress?.observedAt ?? task?.updatedAt ?? HubDateParser.parse(cardActivity?[card] as? String)
            )
        }
    }

    private static func projectLeaderProgress(_ payload: [String: Any]) -> LeaderProgress {
        let runs = objects(payload, "runs").compactMap { run -> WorkflowRun? in
            let id = string(run, "run")
            guard !id.isEmpty else { return nil }
            let total: Int? = (run["total"] as? NSNumber)?.intValue
            return WorkflowRun(
                id: id,
                state: string(run, "state"),
                started: int(run, "started", default: -1),
                completed: int(run, "completed", default: -1),
                failed: int(run, "failed", default: -1),
                total: total,
                partial: bool(run, "partial")
            )
        }
        return LeaderProgress(
            observedAt: HubDateParser.parse(string(payload, "observed_at")),
            runs: runs,
            state: string(payload, "state")
        )
    }

    private static func projectTasks(
        memory: [String: Any]?,
        tasksFetchedAt: Date?,
        workers: [WorkerSnapshot],
        pending: [PendingDecision],
        pendingFetchedAt: Date?
    ) -> [TaskItem] {
        let followups = memory?["followup"] as? [String: Any]
        let pendingIds = Set(pending.map(\.id))
        let pendingWorkerNames = Set(pending.map(\.task))
        let pendingAuthoritative = pendingFetchedAt != nil && (tasksFetchedAt == nil || pendingFetchedAt! >= tasksFetchedAt!)

        var latestByName: [String: WorkerSnapshot] = [:]
        for w in workers.sorted(by: { ($0.createdAt ?? .distantPast) > ($1.createdAt ?? .distantPast) }) {
            if latestByName[w.name] == nil { latestByName[w.name] = w }
        }
        let latestWorkers = Array(latestByName.values)

        var seen: Set<String> = []
        var items: [(TaskItem, Bool)] = []

        for file in objects(memory, "files") {
            let path = string(file, "name")
            guard isTaskPath(path), seen.insert(path).inserted else { continue }
            let followup = followups?[path] as? [String: Any]
            let rawStatus = string(followup, "status")
            if rawStatus == "closed" || HubDateParser.parse(string(followup, "closed_at")) != nil {
                continue
            }
            let body = string(file, "text")
            let md = parseTaskMarkdown(path: path, text: body)
            let boundWorker = string(followup, "worker")
            let assigned: [WorkerSnapshot]
            if !boundWorker.isEmpty {
                let createdAt = HubDateParser.parse(string(followup, "worker_created"))
                let pool = createdAt != nil ? workers : latestWorkers
                assigned = pool.filter { $0.name == boundWorker && (createdAt == nil || $0.createdAt == createdAt) }
            } else {
                assigned = latestWorkers.filter { matchesWorkerName($0.name, in: body) }
            }
            let crew = assigned.filter { !$0.ended }
            let working = crew.filter { busyStates.contains($0.status) }
            let rawDecision = string(followup, "decision")
            let decision = (!pendingAuthoritative || pendingIds.contains(rawDecision)) ? rawDecision : ""
            let hasSettledDecision = !string(followup, "last_decision").isEmpty || (!rawDecision.isEmpty && decision.isEmpty)
            let needsHuman = !decision.isEmpty || crew.contains(where: { $0.status == "blocked" })

            let status: String
            if needsHuman || crew.contains(where: { pendingWorkerNames.contains($0.name) }) {
                status = "wait"
            } else if !working.isEmpty {
                status = "work"
            } else if md.phase == "wait" && !hasSettledDecision {
                status = "wait"
            } else if md.phase == "ship" {
                status = "ship"
            } else if ["review", "offline", "stalled"].contains(rawStatus) {
                status = rawStatus
            } else {
                status = "idle"
            }

            let machineIds = Set(assigned.map(\.machineId).filter { !$0.isEmpty })
            let crewPanes = Set(crew.map(\.pane).filter { !$0.isEmpty })
            let detail = string(followup, "detail")
            let summary = !detail.isEmpty ? detail : (!md.next.isEmpty ? md.next : md.goal)
            let projectsList = projectList(file).isEmpty ? projectList(followup) : projectList(file)
            let workingFetched = working.compactMap(\.statusFetchedAt).max()
            let statusFetched: Date? = workingFetched.map { wf in
                tasksFetchedAt.map { min(wf, $0) } ?? wf
            }

            let task = TaskItem(
                path: path,
                title: md.title,
                summary: summary,
                status: status,
                worker: boundWorker.isEmpty ? (crew.first?.name ?? "") : boundWorker,
                decision: decision,
                machineId: machineIds.count == 1 ? (machineIds.first ?? "") : "",
                long: bool(followup, "long"),
                createdAt: HubDateParser.parse(string(followup, "created_at")),
                updatedAt: HubDateParser.parse(string(followup, "last_progress_at")) ?? HubDateParser.parse(string(file, "mod")),
                nextAt: HubDateParser.parse(string(followup, "next_at")),
                projects: projectsList,
                followupStatus: rawStatus,
                pane: crewPanes.count == 1 ? (crewPanes.first ?? "") : "",
                goal: md.goal,
                next: md.next,
                workerNames: Set(assigned.map(\.name)),
                machineIds: machineIds,
                workerPanes: crewPanes,
                statusFetchedAt: statusFetched
            )
            items.append((task, needsHuman))
        }

        items.sort { lhs, rhs in
            if lhs.1 != rhs.1 { return lhs.1 && !rhs.1 }
            let lt = lhs.0.createdAt ?? Date(timeIntervalSince1970: 0)
            let rt = rhs.0.createdAt ?? Date(timeIntervalSince1970: 0)
            if lt != rt { return lt > rt }
            return lhs.0.path < rhs.0.path
        }
        return items.map(\.0)
    }

    private static func projectCompleted(
        _ payload: [String: Any]?,
        now: Date,
        timeZone: TimeZone
    ) -> [CompletedItem] {
        let window = LocalDayWindow.current(now: now, timeZone: timeZone)
        var seen: Set<String> = []
        let items = objects(payload, "tasks").compactMap { entry -> CompletedItem? in
            let path = string(entry, "path")
            guard let at = HubDateParser.parse(string(entry, "at")),
                  isTaskPath(path, archived: true) || isTaskPath(path, archived: false),
                  window.contains(at),
                  seen.insert(path).inserted
            else { return nil }
            let title = string(entry, "title")
            let fallback = URL(fileURLWithPath: path).deletingPathExtension().lastPathComponent
            return CompletedItem(
                path: path,
                title: title.isEmpty ? fallback : title,
                at: at,
                projects: projectList(entry)
            )
        }
        return items.sorted { lhs, rhs in
            let lt = lhs.at ?? .distantPast
            let rt = rhs.at ?? .distantPast
            if lt != rt { return lt > rt }
            return lhs.path < rhs.path
        }
    }

    private static func projectInbox(_ payload: [String: Any]?) -> [InboxItem] {
        var seen: Set<String> = []
        var items: [InboxItem] = []

        for entry in objects(payload, "convs") {
            if bool(entry, "hidden") || bool(entry, "folded") { continue }
            let id = string(entry, "id")
            let channel = string(entry, "ext")
            let rawChat = string(entry, "chat")
            let chat = rawChat.isEmpty ? (id.hasPrefix("\(channel):") ? String(id.dropFirst(channel.count + 1)) : id) : rawChat
            guard !id.isEmpty, !channel.isEmpty, !chat.isEmpty, seen.insert(id).inserted else { continue }
            let name = string(entry, "name")
            items.append(InboxItem(
                id: id,
                channel: channel,
                chat: chat,
                name: name.isEmpty ? chat : name,
                preview: string(entry, "preview"),
                unread: max(0, int(entry, "unread")),
                atMe: bool(entry, "at_me"),
                muted: bool(entry, "muted"),
                pinned: bool(entry, "pinned"),
                at: HubDateParser.parse(string(entry, "last_at"))
            ))
        }

        if let channels = payload?["channels"] as? [String: Any],
           let github = channels["github"] as? [String: Any],
           bool(github, "on"),
           let view = github["view"] as? [String: Any] {
            for entry in objects(view, "items") {
                let itemId = string(entry, "id")
                guard !itemId.isEmpty, HubDateParser.parse(string(entry, "done_at")) == nil else { continue }
                let fullId = "\(githubInboxIDPrefix)\(itemId)"
                guard seen.insert(fullId).inserted else { continue }
                let title = string(entry, "title")
                items.append(InboxItem(
                    id: fullId,
                    channel: "github",
                    chat: itemId,
                    name: title.isEmpty ? itemId : title,
                    preview: string(entry, "repo"),
                    unread: bool(entry, "unread") ? 1 : 0,
                    atMe: false,
                    muted: false,
                    pinned: false,
                    at: HubDateParser.parse(string(entry, "at"))
                ))
            }
        }

        return items.sorted { lhs, rhs in
            let la = lhs.atMe && !lhs.muted
            let ra = rhs.atMe && !rhs.muted
            if la != ra { return la && !ra }
            if lhs.pinned != rhs.pinned { return lhs.pinned && !rhs.pinned }
            let lu = lhs.unread > 0 && !lhs.muted
            let ru = rhs.unread > 0 && !rhs.muted
            if lu != ru { return lu && !ru }
            return (lhs.at ?? .distantPast) > (rhs.at ?? .distantPast)
        }
    }

    private static func projectInboxChannels(_ payload: [String: Any]?) -> [InboxChannel] {
        guard let channels = payload?["channels"] as? [String: Any] else { return [] }
        return channels.keys.sorted().compactMap { key in
            guard let ch = channels[key] as? [String: Any] else { return nil }
            let label = string(ch, "label")
            return InboxChannel(
                id: key,
                label: label.isEmpty ? key : label,
                on: bool(ch, "on"),
                hasView: ch["view"] is [String: Any]
            )
        }
    }

    private static func projectTimers(_ payload: [String: Any]?) -> [TimerItem] {
        var seen: Set<String> = []
        let items = objects(payload, "timers").compactMap { entry -> TimerItem? in
            let id = string(entry, "id")
            guard !id.isEmpty, seen.insert(id).inserted else { return nil }
            return TimerItem(
                id: id,
                spec: string(entry, "spec"),
                text: string(entry, "text"),
                nextRun: HubDateParser.parse(string(entry, "next_run")),
                enabled: bool(entry, "enabled"),
                lastRun: HubDateParser.parse(string(entry, "last_run"))
            )
        }
        return items.sorted { lhs, rhs in
            if lhs.enabled != rhs.enabled { return lhs.enabled && !rhs.enabled }
            return (lhs.nextRun ?? .distantFuture) < (rhs.nextRun ?? .distantFuture)
        }
    }

    private static func projectSuperActivity(_ payload: [String: Any]?) -> [String: Any] {
        var cards: [String: String] = [:]
        var dialogs: [String: [String: Any]] = [:]
        let cardIds = Set(objects(payload, "leaders").map { string($0, "card") }.filter { !$0.isEmpty })
        for entry in objects(payload, "entries") {
            if bool(entry, "removed") { continue }
            let atStr = string(entry, "at")
            guard let at = HubDateParser.parse(atStr) else { continue }
            let id = string(entry, "id")
            if cardIds.contains(id) { cards[id] = atStr }
            if let ask = entry["ask"] as? [String: Any] {
                let pane = string(ask, "pane")
                guard !pane.isEmpty else { continue }
                if let prevStr = dialogs[pane]?["at"] as? String,
                   let prevAt = HubDateParser.parse(prevStr),
                   at < prevAt {
                    continue
                }
                dialogs[pane] = [
                    "at": atStr,
                    "sig": string(ask, "sig"),
                    "done": (ask["done"] as? [String: Any]) != nil
                ]
            }
        }
        return ["cards": cards, "dialogs": dialogs]
    }

    private static func projectList(_ payload: [String: Any]?) -> [ProjectItem] {
        var seen: Set<String> = []
        return objects(payload, "projects").compactMap { item in
            let id = string(item, "id")
            guard !id.isEmpty, seen.insert(id).inserted else { return nil }
            let name = string(item, "name")
            return ProjectItem(id: id, name: name.isEmpty ? id : name, context: string(item, "context"))
        }
    }

    private struct TaskMarkdown {
        let title: String
        let goal: String
        let next: String
        let phase: String
    }

    private static func parseTaskMarkdown(path: String, text: String) -> TaskMarkdown {
        let slug = URL(fileURLWithPath: path).deletingPathExtension().lastPathComponent
        let lines = text.split(omittingEmptySubsequences: false, whereSeparator: \.isNewline)
            .map { $0.trimmingCharacters(in: .whitespaces) }
        let rawHeading = lines.first(where: { $0.hasPrefix("# ") }).map { String($0.dropFirst(2)) } ?? ""
        let headingNoSlug = rawHeading.hasPrefix(slug) ? String(rawHeading.dropFirst(slug.count)) : rawHeading
        let title = tidyMarkdown(replacing(headingSeparator, in: headingNoSlug, with: ""))
        let goal = firstField(lines, regex: goalField)
        let next = firstField(lines, regex: nextField)
        let firstGoalClause = goal.split(whereSeparator: { "。；;→".contains($0) }).first.map(String.init)?.trimmingCharacters(in: .whitespaces) ?? ""
        let taskTitle = !title.isEmpty ? title : (!firstGoalClause.isEmpty ? firstGoalClause : slug)
        let latest = lines.last(where: { matches(stampedLine, $0) }) ?? ""
        let phase: String
        if matches(waitingPhase, latest) {
            phase = "wait"
        } else if matches(shippingPhase, latest) {
            phase = "ship"
        } else {
            phase = ""
        }
        let filteredGoal = goal.hasPrefix(taskTitle) ? "" : goal
        return TaskMarkdown(title: taskTitle, goal: filteredGoal, next: next, phase: phase)
    }

    private static func firstField(_ lines: [String], regex: NSRegularExpression) -> String {
        for line in lines {
            let range = NSRange(location: 0, length: line.utf16.count)
            if let match = regex.firstMatch(in: line, options: [], range: range),
               match.numberOfRanges > 1,
               let swiftRange = Range(match.range(at: 1), in: line) {
                return tidyMarkdown(String(line[swiftRange]))
            }
        }
        return ""
    }

    private static func tidyMarkdown(_ value: String) -> String {
        let noTrigger = replacing(triggerRef, in: value, with: "")
            .replacingOccurrences(of: "`", with: "")
            .replacingOccurrences(of: "**", with: "")
        return replacing(extraWhitespace, in: noTrigger, with: " ").trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private static func matchesWorkerName(_ name: String, in body: String) -> Bool {
        let escaped = NSRegularExpression.escapedPattern(for: name)
        guard let regex = try? NSRegularExpression(pattern: "(^|[^\\w-])\(escaped)(?![\\w-])") else { return false }
        return matches(regex, body)
    }

    private static func singleMatch<T>(_ items: [T], where predicate: (T) -> Bool) -> T? {
        let found = items.filter(predicate)
        return found.count == 1 ? found[0] : nil
    }

    private static func matches(_ regex: NSRegularExpression, _ text: String) -> Bool {
        let range = NSRange(location: 0, length: text.utf16.count)
        return regex.firstMatch(in: text, options: [], range: range) != nil
    }

    private static func replacing(_ regex: NSRegularExpression, in text: String, with template: String) -> String {
        let range = NSRange(location: 0, length: text.utf16.count)
        return regex.stringByReplacingMatches(in: text, options: [], range: range, withTemplate: template)
    }

    private static func string(_ dict: [String: Any]?, _ key: String) -> String {
        (dict?[key] as? String) ?? ""
    }

    private static func bool(_ dict: [String: Any]?, _ key: String) -> Bool {
        (dict?[key] as? Bool) ?? false
    }

    private static func int(_ dict: [String: Any]?, _ key: String, default fallback: Int = 0) -> Int {
        (dict?[key] as? NSNumber)?.intValue ?? fallback
    }

    private static func objects(_ dict: [String: Any]?, _ key: String) -> [[String: Any]] {
        (dict?[key] as? [[String: Any]]) ?? []
    }

    private static func strings(_ dict: [String: Any]?, _ key: String) -> [String] {
        ((dict?[key] as? [Any]) ?? []).compactMap { $0 as? String }.filter { !$0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }
    }
}
