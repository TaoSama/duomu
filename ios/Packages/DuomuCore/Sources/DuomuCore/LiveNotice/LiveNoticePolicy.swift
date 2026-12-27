import Foundation

/// 7-minute freshness window matching Android `LiveNoticePolicy.kt`.
public let noticeFreshnessSeconds: TimeInterval = 7 * 60
/// 15-minute exclusive anomaly priority window matching Android `StateEnteredStore.kt`.
public let anomalyExclusiveWindowSeconds: TimeInterval = 15 * 60

private let terminalWorkflowStates: Set<String> = ["completed", "failed", "cancelled", "canceled"]
private let anomalyTaskStatuses: Set<String> = ["stalled", "offline"]
private let keyMulti = "multi"
private let keyUnknown = "unknown"
private let nameMulti = "跨项目"
private let nameUnknown = "未识别项目"

public enum NoticeKind: String, Codable, Equatable, Sendable {
    case decision
    case session
    case anomaly
    case workflow
    case longTask
    case running

    public var requiresAttention: Bool {
        self == .decision || self == .session
    }
}

public enum ProgressUnit: String, Codable, Equatable, Sendable {
    case workItems = "work_items"
    case childSessions = "child_sessions"
}

public struct MeasuredProgress: Codable, Equatable, Sendable {
    public let completed: Int
    public let total: Int
    public let segments: [Int]
    public let failed: Int
    public let unit: ProgressUnit

    public init(completed: Int, total: Int, segments: [Int], failed: Int, unit: ProgressUnit) {
        self.completed = completed
        self.total = total
        self.segments = segments
        self.failed = failed
        self.unit = unit
    }

    public var percent: Int {
        guard total > 0 else { return 0 }
        return Int((Int64(completed) * 100) / Int64(total))
    }
}

public struct LiveNotice: Equatable, Sendable {
    public let key: String
    public let kind: NoticeKind
    public let route: String
    public let fetchedAt: Date
    public let updatedAt: Date?
    public let title: String
    public let summary: String
    public let progress: MeasuredProgress?
    public let pending: PendingDecision?
    public let leaderState: String?
    public let count: Int
    public let anomalyReason: String?

    public init(
        key: String,
        kind: NoticeKind,
        route: String,
        fetchedAt: Date,
        updatedAt: Date?,
        title: String,
        summary: String,
        progress: MeasuredProgress? = nil,
        pending: PendingDecision? = nil,
        leaderState: String? = nil,
        count: Int = 1,
        anomalyReason: String? = nil
    ) {
        self.key = key
        self.kind = kind
        self.route = route
        self.fetchedAt = fetchedAt
        self.updatedAt = updatedAt
        self.title = title
        self.summary = summary
        self.progress = progress
        self.pending = pending
        self.leaderState = leaderState
        self.count = count
        self.anomalyReason = anomalyReason
    }

    public var freshUntil: Date {
        fetchedAt.addingTimeInterval(noticeFreshnessSeconds)
    }

    public func isStale(at now: Date) -> Bool {
        now >= freshUntil
    }
}

public struct TaskGroup: Equatable, Sendable {
    public let key: String
    public let name: String
    public let tasks: [TaskItem]
    public var count: Int { tasks.count }
}

public struct TaskSummaryLine: Equatable, Sendable {
    public let title: String
    public let groupName: String
    public let updatedAt: Date?
    public let route: String
}

public struct TaskGroupSummary: Equatable, Sendable {
    public let groups: [TaskGroup]
    public let totalCount: Int
    public let recent: [TaskSummaryLine]

    public var latest: TaskSummaryLine? { recent.first }

    public func formatHeadline(restLabel: (Int) -> String = { "其余 \($0)" }, maxGroups: Int = 2) -> String {
        guard !groups.isEmpty else { return "" }
        let shown = Array(groups.prefix(maxGroups))
        var parts = shown.map { "\($0.name) \($0.count)" }
        if groups.count > maxGroups {
            let remaining = groups.dropFirst(maxGroups).reduce(0) { $0 + $1.count }
            if remaining > 0 {
                parts.append(restLabel(remaining))
            }
        }
        return parts.joined(separator: " · ")
    }
}

public struct LiveNoticePlan: Equatable, Sendable {
    public let primary: LiveNotice?
    public let exclusiveAnomalies: [LiveNotice]
    public let totalAnomalyCount: Int
    public let groupSummary: TaskGroupSummary
    public let nextChangeAt: Date?
    public let canWithdrawPrimary: Bool
}

public enum LiveNoticePolicy {
    private static let shortHashRegex = try! NSRegularExpression(pattern: "^[0-9a-f]{8}$")

    public static func isFresh(_ fetchedAt: Date?, at now: Date) -> Bool {
        guard let fetchedAt else { return false }
        return now < fetchedAt.addingTimeInterval(noticeFreshnessSeconds)
    }

    public static func isAnomalyExclusive(enteredAt: Date, now: Date, latestTaskUpdatedAt: Date?) -> Bool {
        let deadline = enteredAt.addingTimeInterval(anomalyExclusiveWindowSeconds)
        if now < deadline { return true }
        guard let latest = latestTaskUpdatedAt else { return true }
        return latest <= deadline
    }

    public static func measuredProgress(for leader: LeaderItem) -> MeasuredProgress? {
        if let progress = leader.progress, progress.state.isEmpty || progress.state == "observed" {
            let candidate: WorkflowRun?
            if progress.runs.count == 1 {
                candidate = progress.runs[0]
            } else {
                let active = progress.runs.filter { !terminalWorkflowStates.contains($0.state) }
                candidate = active.count == 1 ? active[0] : nil
            }
            if let run = candidate, let measured = measureRun(run) {
                return measured
            }
        }
        guard let children = leader.children,
              children.total > 0,
              children.completed >= 0,
              children.completed <= children.total
        else { return nil }
        return MeasuredProgress(
            completed: children.completed,
            total: children.total,
            segments: [children.total],
            failed: 0,
            unit: .childSessions
        )
    }

    private static func measureRun(_ run: WorkflowRun) -> MeasuredProgress? {
        guard let count = run.total,
              !run.partial,
              count > 0,
              (0...count).contains(run.started),
              (0...run.started).contains(run.failed),
              (0...(run.started - run.failed)).contains(run.completed)
        else { return nil }
        let segments = (run.started > 0 && run.started < count) ? [run.started, count - run.started] : [count]
        return MeasuredProgress(
            completed: run.completed,
            total: count,
            segments: segments,
            failed: run.failed,
            unit: .workItems
        )
    }

    public static func summarizeTaskGroups(_ tasks: [TaskItem], openTaskCount: Int? = nil) -> TaskGroupSummary {
        let open = tasks.filter { $0.followupStatus != "closed" }
        var idsByName: [String: Set<String>] = [:]
        for task in open {
            for project in task.projects {
                idsByName[project.name, default: []].insert(project.id)
            }
        }

        func projectLabel(_ project: ProjectItem) -> String {
            let ctx = conciseProjectContext(project.context)
            if (idsByName[project.name]?.count ?? 0) > 1 && !ctx.isEmpty {
                return "\(project.name) · \(ctx)"
            }
            return project.name
        }

        var grouped: [String: (String, [TaskItem])] = [:]
        var groupNameByPath: [String: String] = [:]
        for task in open {
            let key: String
            let label: String
            if task.projects.count > 1 {
                key = keyMulti
                label = nameMulti
            } else if let first = task.projects.first {
                key = "project:\(first.id)"
                label = projectLabel(first)
            } else {
                key = keyUnknown
                label = nameUnknown
            }
            var entry = grouped[key] ?? (label, [])
            entry.1.append(task)
            grouped[key] = entry
            groupNameByPath[task.path] = label
        }

        func tier(_ key: String) -> Int {
            switch key {
            case keyUnknown: return 2
            case keyMulti: return 1
            default: return 0
            }
        }

        let groups = grouped.map { TaskGroup(key: $0.key, name: $0.value.0, tasks: $0.value.1) }
            .sorted { lhs, rhs in
                let lt = tier(lhs.key), rt = tier(rhs.key)
                if lt != rt { return lt < rt }
                if lhs.name != rhs.name { return lhs.name < rhs.name }
                return lhs.key < rhs.key
            }

        let recent = open.sorted { lhs, rhs in
            let lt = lhs.createdAt ?? Date(timeIntervalSince1970: 0)
            let rt = rhs.createdAt ?? Date(timeIntervalSince1970: 0)
            if lt != rt { return lt > rt }
            return lhs.path < rhs.path
        }.prefix(3).map { task -> TaskSummaryLine in
            let fallback = URL(fileURLWithPath: task.path).deletingPathExtension().lastPathComponent
            let route = DuomuRoutes.task(task.path) ?? DuomuRoutes.pane(task.pane) ?? DuomuRoutes.home
            return TaskSummaryLine(
                title: task.title.isEmpty ? fallback : task.title,
                groupName: groupNameByPath[task.path] ?? nameUnknown,
                updatedAt: task.updatedAt,
                route: route
            )
        }

        return TaskGroupSummary(
            groups: groups,
            totalCount: max(openTaskCount ?? open.count, open.count),
            recent: recent
        )
    }

    public static func conciseProjectContext(_ raw: String) -> String {
        let parts = raw.components(separatedBy: " · ")
            .map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
            .filter { !$0.isEmpty }
        guard !parts.isEmpty else { return "" }
        if parts.count == 1 {
            let single = parts[0]
            if single.hasPrefix("~") || single.contains("/") || single.contains("\\") { return "" }
            return single
        }
        let tail = parts.last ?? ""
        let range = NSRange(location: 0, length: tail.utf16.count)
        if parts.count == 2 && shortHashRegex.firstMatch(in: tail, options: [], range: range) != nil {
            return ""
        }
        return tail
    }

    public static func anomalyKeys(for dashboard: Dashboard) -> Set<String> {
        Set(extractAnomalies(dashboard, now: nil).map(\.key))
    }

    public static func plan(
        dashboard: Dashboard,
        liveEnabled: Bool,
        liveRunningEnabled: Bool,
        now: Date = Date(),
        anomalyEnteredAt: [String: Date] = [:]
    ) -> LiveNoticePlan {
        let decisions = extractDecisions(dashboard).filter { !$0.isStale(at: now) }
        let sessions = extractSessions(dashboard).filter { !$0.isStale(at: now) }
        let anomalies = extractAnomalies(dashboard, now: now).sorted { ($0.updatedAt ?? .distantPast) > ($1.updatedAt ?? .distantPast) }
        let tasksFresh = isFresh(dashboard.tasksFetchedAt, at: now)
        let freshTasks = tasksFresh ? dashboard.tasks : []
        let latestTaskUpdatedAt = freshTasks.compactMap(\.updatedAt).max()
        let exclusiveAnomalies = anomalies.filter { item in
            let enteredAt = anomalyEnteredAt[item.key] ?? now
            return isAnomalyExclusive(enteredAt: enteredAt, now: now, latestTaskUpdatedAt: latestTaskUpdatedAt)
        }
        let groupSummary = summarizeTaskGroups(freshTasks, openTaskCount: tasksFresh ? dashboard.openTaskCount : 0)

        var primary: LiveNotice?
        if liveEnabled {
            if let latestDecision = latestNotice(in: decisions) {
                primary = counted(latestDecision, count: decisions.count)
            } else if let latestSession = latestNotice(in: sessions) {
                primary = counted(latestSession, count: sessions.count)
            } else if let topAnomaly = exclusiveAnomalies.first {
                primary = counted(topAnomaly, count: exclusiveAnomalies.count)
            } else if liveRunningEnabled,
                      let running = extractRunningNotice(dashboard, groupSummary: groupSummary),
                      !running.isStale(at: now) {
                primary = running
            }
        }

        var transitions: [Date] = []
        if let p = primary { transitions.append(p.freshUntil) }
        for a in anomalies {
            transitions.append(a.freshUntil)
            let enteredAt = anomalyEnteredAt[a.key] ?? now
            let deadline = enteredAt.addingTimeInterval(anomalyExclusiveWindowSeconds)
            if now < deadline { transitions.append(deadline) }
        }
        let nextChange = transitions.filter { now < $0 }.min()
        let hasFreshSamples = [dashboard.pendingFetchedAt, dashboard.stateFetchedAt, dashboard.tasksFetchedAt]
            .allSatisfy { isFresh($0, at: now) }

        return LiveNoticePlan(
            primary: primary,
            exclusiveAnomalies: exclusiveAnomalies,
            totalAnomalyCount: anomalies.count,
            groupSummary: groupSummary,
            nextChangeAt: nextChange,
            canWithdrawPrimary: !liveEnabled || hasFreshSamples
        )
    }

    public static func makeContentState(
        dashboard: Dashboard,
        plan: LiveNoticePlan,
        privacyLockscreen: Bool
    ) -> DuomuLiveContentState? {
        guard let primary = plan.primary else { return nil }
        let counts = dashboard.statusCounts
        let activeProgress = primary.progress ?? dashboard.activeLeaders.compactMap(measuredProgress(for:)).first

        return DuomuLiveContentState(
            kind: primary.kind.rawValue,
            title: primary.title,
            summary: primary.summary,
            route: primary.route,
            decisions: counts.pendingConfirm,
            sessions: counts.awaitingReply,
            anomalies: plan.totalAnomalyCount,
            running: counts.inProgress,
            completed: counts.completedToday,
            progressCompleted: activeProgress?.completed,
            progressTotal: activeProgress?.total,
            updatedAt: Int64(primary.fetchedAt.timeIntervalSince1970),
            privacy: privacyLockscreen,
            decisionId: primary.pending?.id,
            canAcknowledge: primary.pending?.canAcknowledge ?? false
        )
    }

    private static func extractDecisions(_ dashboard: Dashboard) -> [LiveNotice] {
        guard let fetched = dashboard.pendingFetchedAt else { return [] }
        return dashboard.pending.compactMap { item in
            guard let route = DuomuRoutes.decision(item.id) else { return nil }
            let title = ChoiceLabels.decisionHeadline(summary: item.summary, taskTitle: item.taskTitle, task: item.task)
            return LiveNotice(
                key: "decision:\(item.id)",
                kind: .decision,
                route: route,
                fetchedAt: fetched,
                updatedAt: item.at,
                title: title,
                summary: item.summary,
                pending: item
            )
        }
    }

    private static func extractSessions(_ dashboard: Dashboard) -> [LiveNotice] {
        dashboard.activeBlocked.compactMap { pane in
            guard let fetched = pane.statusFetchedAt ?? dashboard.stateFetchedAt,
                  let route = DuomuRoutes.paneDecision(pane.id)
            else { return nil }
            return LiveNotice(
                key: "terminal:\(pane.id):\(pane.sig)",
                kind: .session,
                route: route,
                fetchedAt: fetched,
                updatedAt: pane.at,
                title: pane.displayTitle,
                summary: pane.summary
            )
        }
    }

    private static func extractAnomalies(_ dashboard: Dashboard, now: Date?) -> [LiveNotice] {
        var out: [LiveNotice] = []
        var seenTaskPaths: Set<String> = []
        if let fetched = dashboard.tasksFetchedAt {
            for task in dashboard.tasks where task.followupStatus != "closed" && anomalyTaskStatuses.contains(task.status) {
                let fallback = URL(fileURLWithPath: task.path).deletingPathExtension().lastPathComponent
                let route = DuomuRoutes.task(task.path) ?? DuomuRoutes.pane(task.pane) ?? DuomuRoutes.home
                let fetchedAt = [task.statusFetchedAt, fetched].compactMap { $0 }.min() ?? fetched
                let notice = LiveNotice(
                    key: "anomaly:task:\(task.path)",
                    kind: .anomaly,
                    route: route,
                    fetchedAt: fetchedAt,
                    updatedAt: task.updatedAt,
                    title: task.title.isEmpty ? fallback : task.title,
                    summary: task.summary,
                    anomalyReason: task.status
                )
                if let now, !notice.isStale(at: now) { seenTaskPaths.insert(task.path) }
                out.append(notice)
            }
        }
        if let fetched = dashboard.pendingFetchedAt {
            for leader in dashboard.activeLeaders {
                let hasFailed = leader.progress?.runs.contains(where: { $0.failed > 0 || $0.state == "failed" }) == true
                guard leader.state == "uncertain" || hasFailed else { continue }
                if !leader.taskPath.isEmpty && seenTaskPaths.contains(leader.taskPath) { continue }
                let reason = leader.state == "uncertain" ? "uncertain" : "failed"
                let route = DuomuRoutes.entry(leader.card) ?? DuomuRoutes.pane(leader.pane) ?? DuomuRoutes.home
                out.append(LiveNotice(
                    key: "anomaly:leader:\(leader.id)",
                    kind: .anomaly,
                    route: route,
                    fetchedAt: fetched,
                    updatedAt: leader.updatedAt ?? leader.progress?.observedAt,
                    title: leader.title,
                    summary: leader.note,
                    progress: measuredProgress(for: leader),
                    leaderState: leader.state,
                    anomalyReason: reason
                ))
            }
        }
        guard let now else { return out }
        return out.filter { !$0.isStale(at: now) }
    }

    private static func extractRunningNotice(_ dashboard: Dashboard, groupSummary: TaskGroupSummary) -> LiveNotice? {
        if !groupSummary.groups.isEmpty, let tasksFetched = dashboard.tasksFetchedAt {
            let latest = groupSummary.latest
            let latestAt = latest?.updatedAt ?? dashboard.tasks.compactMap(\.updatedAt).max()
            let fetchedAt = (dashboard.tasks.compactMap(\.statusFetchedAt) + [tasksFetched]).min() ?? tasksFetched
            let progress = dashboard.activeLeaders.compactMap(measuredProgress(for:)).first
            return LiveNotice(
                key: "running:groups",
                kind: .running,
                route: DuomuRoutes.home,
                fetchedAt: fetchedAt,
                updatedAt: latestAt,
                title: groupSummary.formatHeadline(),
                summary: latest?.title ?? "",
                progress: progress,
                count: groupSummary.totalCount
            )
        }
        if let fetched = dashboard.pendingFetchedAt {
            let leaders = dashboard.activeLeaders.filter { $0.state != "waiting_human" }.map { leader in
                LiveNotice(
                    key: "leader:\(leader.id)",
                    kind: .running,
                    route: DuomuRoutes.entry(leader.card) ?? DuomuRoutes.pane(leader.pane) ?? DuomuRoutes.home,
                    fetchedAt: fetched,
                    updatedAt: leader.updatedAt ?? leader.progress?.observedAt,
                    title: leader.title,
                    summary: leader.note,
                    progress: measuredProgress(for: leader),
                    leaderState: leader.state
                )
            }
            if let latest = latestNotice(in: leaders) {
                return counted(latest, count: leaders.count)
            }
        }
        if let fetched = dashboard.tasksFetchedAt {
            let active = dashboard.activeTasks.map { task in
                LiveNotice(
                    key: "task:\(task.path)",
                    kind: task.long ? .longTask : .running,
                    route: DuomuRoutes.task(task.path) ?? DuomuRoutes.pane(task.pane) ?? DuomuRoutes.home,
                    fetchedAt: task.statusFetchedAt ?? fetched,
                    updatedAt: task.updatedAt,
                    title: task.title,
                    summary: task.summary
                )
            }
            if let latest = latestNotice(in: active) {
                return counted(latest, count: active.count)
            }
        }
        return nil
    }

    private static func latestNotice(in notices: [LiveNotice]) -> LiveNotice? {
        notices.max { ($0.updatedAt ?? .distantPast) < ($1.updatedAt ?? .distantPast) }
    }

    private static func counted(_ notice: LiveNotice, count: Int) -> LiveNotice {
        LiveNotice(
            key: notice.key,
            kind: notice.kind,
            route: notice.route,
            fetchedAt: notice.fetchedAt,
            updatedAt: notice.updatedAt,
            title: notice.title,
            summary: notice.summary,
            progress: notice.progress,
            pending: notice.pending,
            leaderState: notice.leaderState,
            count: count,
            anomalyReason: notice.anomalyReason
        )
    }
}
