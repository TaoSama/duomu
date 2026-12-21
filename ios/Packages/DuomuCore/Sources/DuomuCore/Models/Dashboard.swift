import Foundation

public let localNodeID = "@local"
public let githubInboxIDPrefix = "github:"

private let optionLifetimeSeconds: TimeInterval = 7 * 24 * 60 * 60
private let activeLeaderStates: Set<String> = [
    "creating", "booting", "ready", "activating", "running", "uncertain", "waiting_human"
]

public struct HubCredentials: Codable, Equatable, Sendable {
    public let origin: String
    public let deviceId: String
    public let token: String
    public let deviceName: String

    public init(origin: String, deviceId: String, token: String, deviceName: String = "") {
        self.origin = origin
        self.deviceId = deviceId
        self.token = token
        self.deviceName = deviceName
    }

    public var scope: String {
        "\(origin)|\(deviceId)"
    }
}

public struct Dashboard: Codable, Equatable, Sendable {
    public var pending: [PendingDecision]
    public var otherPending: [PendingDecision]
    public var blocked: [BlockedPane]
    public var tasks: [TaskItem]
    public var openTaskCount: Int
    public var leaders: [LeaderItem]
    public var inbox: [InboxItem]
    public var completed: [CompletedItem]
    public var nodes: [NodeItem]
    public var timers: [TimerItem]
    public var inboxChannels: [InboxChannel]
    public var workbenchEnabled: Bool
    public var stateAvailable: Bool
    public var pendingFetchedAt: Date?
    public var stateFetchedAt: Date?
    public var tasksFetchedAt: Date?
    public var inboxFetchedAt: Date?
    public var completedFetchedAt: Date?
    public var timersFetchedAt: Date?

    public init(
        pending: [PendingDecision] = [],
        otherPending: [PendingDecision] = [],
        blocked: [BlockedPane] = [],
        tasks: [TaskItem] = [],
        openTaskCount: Int = 0,
        leaders: [LeaderItem] = [],
        inbox: [InboxItem] = [],
        completed: [CompletedItem] = [],
        nodes: [NodeItem] = [],
        timers: [TimerItem] = [],
        inboxChannels: [InboxChannel] = [],
        workbenchEnabled: Bool = false,
        stateAvailable: Bool = false,
        pendingFetchedAt: Date? = nil,
        stateFetchedAt: Date? = nil,
        tasksFetchedAt: Date? = nil,
        inboxFetchedAt: Date? = nil,
        completedFetchedAt: Date? = nil,
        timersFetchedAt: Date? = nil
    ) {
        self.pending = pending
        self.otherPending = otherPending
        self.blocked = blocked
        self.tasks = tasks
        self.openTaskCount = openTaskCount
        self.leaders = leaders
        self.inbox = inbox
        self.completed = completed
        self.nodes = nodes
        self.timers = timers
        self.inboxChannels = inboxChannels
        self.workbenchEnabled = workbenchEnabled
        self.stateAvailable = stateAvailable
        self.pendingFetchedAt = pendingFetchedAt
        self.stateFetchedAt = stateFetchedAt
        self.tasksFetchedAt = tasksFetchedAt
        self.inboxFetchedAt = inboxFetchedAt
        self.completedFetchedAt = completedFetchedAt
        self.timersFetchedAt = timersFetchedAt
    }

    enum CodingKeys: String, CodingKey {
        case pending
        case otherPending
        case blocked
        case tasks
        case openTaskCount
        case leaders
        case inbox
        case completed
        case nodes
        case timers
        case inboxChannels
        case workbenchEnabled
        case stateAvailable
        case pendingFetchedAt
        case stateFetchedAt
        case tasksFetchedAt
        case inboxFetchedAt
        case completedFetchedAt
        case timersFetchedAt
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.pending = try c.decodeIfPresent([PendingDecision].self, forKey: .pending) ?? []
        self.otherPending = try c.decodeIfPresent([PendingDecision].self, forKey: .otherPending) ?? []
        self.blocked = try c.decodeIfPresent([BlockedPane].self, forKey: .blocked) ?? []
        self.tasks = try c.decodeIfPresent([TaskItem].self, forKey: .tasks) ?? []
        self.openTaskCount = try c.decodeIfPresent(Int.self, forKey: .openTaskCount) ?? 0
        self.leaders = try c.decodeIfPresent([LeaderItem].self, forKey: .leaders) ?? []
        self.inbox = try c.decodeIfPresent([InboxItem].self, forKey: .inbox) ?? []
        self.completed = try c.decodeIfPresent([CompletedItem].self, forKey: .completed) ?? []
        self.nodes = try c.decodeIfPresent([NodeItem].self, forKey: .nodes) ?? []
        self.timers = try c.decodeIfPresent([TimerItem].self, forKey: .timers) ?? []
        self.inboxChannels = try c.decodeIfPresent([InboxChannel].self, forKey: .inboxChannels) ?? []
        self.workbenchEnabled = try c.decodeIfPresent(Bool.self, forKey: .workbenchEnabled) ?? false
        self.stateAvailable = try c.decodeIfPresent(Bool.self, forKey: .stateAvailable) ?? false
        self.pendingFetchedAt = try c.decodeIfPresent(Date.self, forKey: .pendingFetchedAt)
        self.stateFetchedAt = try c.decodeIfPresent(Date.self, forKey: .stateFetchedAt)
        self.tasksFetchedAt = try c.decodeIfPresent(Date.self, forKey: .tasksFetchedAt)
        self.inboxFetchedAt = try c.decodeIfPresent(Date.self, forKey: .inboxFetchedAt)
        self.completedFetchedAt = try c.decodeIfPresent(Date.self, forKey: .completedFetchedAt)
        self.timersFetchedAt = try c.decodeIfPresent(Date.self, forKey: .timersFetchedAt)
    }

    /// Main-thread and non-main-thread pending items combined (deduplicated by ID),
    /// for targeted decision verification (`CheckProtocol` / deep links).
    public var allPending: [PendingDecision] {
        guard !otherPending.isEmpty else { return pending }
        var seen = Set(pending.map(\.id))
        var combined = pending
        for item in otherPending where seen.insert(item.id).inserted {
            combined.append(item)
        }
        return combined
    }

    public var activeBlocked: [BlockedPane] {
        blocked.filter { !$0.archived }
    }

    public var attentionCount: Int {
        pending.count + activeBlocked.count
    }

    public var activeLeaders: [LeaderItem] {
        leaders.filter { $0.parent.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && $0.isActive }
    }

    public var activeTasks: [TaskItem] {
        tasks.filter { $0.status == "work" }
    }

    public var otherTasks: [TaskItem] {
        let activePaths = Set(activeTasks.map(\.path))
        return tasks.filter { !activePaths.contains($0.path) }
    }

    public var inboxCounts: InboxCounts {
        inbox.inboxCounts
    }

    public var unreadCount: Int {
        inboxCounts.unreadConversations
    }

    public var onlineComputerCount: Int {
        nodes.filter(\.online).count
    }

    public var enabledTimerCount: Int {
        timers.filter(\.enabled).count
    }

    public var statusCounts: CompanionStatusCounts {
        CompanionStatusCounts(
            pendingConfirm: pending.count,
            awaitingReply: activeBlocked.count,
            inProgress: max(openTaskCount, tasks.count),
            completedToday: completed.count,
            onlineComputers: onlineComputerCount,
            totalComputers: nodes.count
        )
    }
}

public struct CompanionStatusCounts: Codable, Equatable, Sendable {
    public let pendingConfirm: Int
    public let awaitingReply: Int
    public let inProgress: Int
    public let completedToday: Int
    public let onlineComputers: Int
    public let totalComputers: Int

    public init(
        pendingConfirm: Int,
        awaitingReply: Int,
        inProgress: Int,
        completedToday: Int,
        onlineComputers: Int,
        totalComputers: Int
    ) {
        self.pendingConfirm = pendingConfirm
        self.awaitingReply = awaitingReply
        self.inProgress = inProgress
        self.completedToday = completedToday
        self.onlineComputers = onlineComputers
        self.totalComputers = totalComputers
    }

    public var attentionTotal: Int {
        pendingConfirm + awaitingReply
    }
}

public struct PendingDecision: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public var summary: String
    public var task: String
    public var check: Bool
    public var at: Date?
    public var options: [String]
    public var requireChoice: Bool
    public var explicit: Bool
    public var taskPath: String
    public var machineId: String
    public var taskTitle: String
    public var autoPick: AutoPickInfo?

    public init(
        id: String,
        summary: String = "",
        task: String = "",
        check: Bool = false,
        at: Date? = nil,
        options: [String] = [],
        requireChoice: Bool = false,
        explicit: Bool = false,
        taskPath: String = "",
        machineId: String = "",
        taskTitle: String = "",
        autoPick: AutoPickInfo? = nil
    ) {
        self.id = id
        self.summary = summary
        self.task = task
        self.check = check
        self.at = at
        self.options = options
        self.requireChoice = requireChoice
        self.explicit = explicit
        self.taskPath = taskPath
        self.machineId = machineId
        self.taskTitle = taskTitle
        self.autoPick = autoPick
    }

    public var displayTitle: String {
        let trimmed = taskTitle.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? task : trimmed
    }

    public var canAcknowledge: Bool {
        check && options.isEmpty && !requireChoice
    }

    public var expiresAt: Date? {
        guard let at, !options.isEmpty, !check, !requireChoice else { return nil }
        return at.addingTimeInterval(optionLifetimeSeconds)
    }
}

public struct BlockedPane: Codable, Equatable, Hashable, Identifiable, Sendable {
    public let id: String
    public var title: String
    public var summary: String
    public var machineId: String
    public var machineName: String
    public var sig: String
    public var at: Date?
    public var taskPath: String
    public var taskTitle: String
    public var archived: Bool
    public var statusFetchedAt: Date?

    public init(
        id: String,
        title: String = "",
        summary: String = "",
        machineId: String = "",
        machineName: String = "",
        sig: String = "",
        at: Date? = nil,
        taskPath: String = "",
        taskTitle: String = "",
        archived: Bool = false,
        statusFetchedAt: Date? = nil
    ) {
        self.id = id
        self.title = title
        self.summary = summary
        self.machineId = machineId
        self.machineName = machineName
        self.sig = sig
        self.at = at
        self.taskPath = taskPath
        self.taskTitle = taskTitle
        self.archived = archived
        self.statusFetchedAt = statusFetchedAt
    }

    public var displayTitle: String {
        let trimmed = taskTitle.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? title : trimmed
    }
}

public struct ProjectItem: Codable, Equatable, Hashable, Identifiable, Sendable {
    public let id: String
    public var name: String
    public var context: String

    public init(id: String, name: String, context: String = "") {
        self.id = id
        self.name = name
        self.context = context
    }
}

public struct DeliveryItem: Codable, Equatable, Hashable, Sendable {
    public var status: String
    public var pull: DeliveryPull?
    public var branch: DeliveryBranch?
    public var change: DeliveryChange?
    public var artifacts: [DeliveryArtifact]

    public init(
        status: String = "",
        pull: DeliveryPull? = nil,
        branch: DeliveryBranch? = nil,
        change: DeliveryChange? = nil,
        artifacts: [DeliveryArtifact] = []
    ) {
        self.status = status
        self.pull = pull
        self.branch = branch
        self.change = change
        self.artifacts = artifacts
    }

    public var currentArtifactCount: Int {
        artifacts.filter { !$0.old }.count
    }

    public var summary: String {
        if let pull, pull.number > 0 {
            let text = "PR #\(pull.number) · \(pull.title)"
            return text.trimmingCharacters(in: CharacterSet(charactersIn: " ·"))
        }
        if let branch, !branch.name.isEmpty {
            return branch.name
        }
        if let change, !change.title.isEmpty {
            return change.title
        }
        return ""
    }
}

public struct DeliveryPull: Codable, Equatable, Hashable, Sendable {
    public var url: String
    public var title: String
    public var number: Int
    public var repository: String
    public var status: String
    public var base: String
    public var headRef: String
    public var head: String
    public var files: Int
    public var additions: Int
    public var deletions: Int

    public init(
        url: String = "",
        title: String = "",
        number: Int = 0,
        repository: String = "",
        status: String = "",
        base: String = "",
        headRef: String = "",
        head: String = "",
        files: Int = 0,
        additions: Int = 0,
        deletions: Int = 0
    ) {
        self.url = url
        self.title = title
        self.number = number
        self.repository = repository
        self.status = status
        self.base = base
        self.headRef = headRef
        self.head = head
        self.files = files
        self.additions = additions
        self.deletions = deletions
    }
}

public struct DeliveryBranch: Codable, Equatable, Hashable, Sendable {
    public var name: String
    public var sha: String
    public var title: String
    public var merged: String

    public init(name: String = "", sha: String = "", title: String = "", merged: String = "") {
        self.name = name
        self.sha = sha
        self.title = title
        self.merged = merged
    }
}

public struct DeliveryChange: Codable, Equatable, Hashable, Sendable {
    public var title: String
    public var head: String
    public var base: String

    public init(title: String = "", head: String = "", base: String = "") {
        self.title = title
        self.head = head
        self.base = base
    }
}

public struct DeliveryArtifact: Codable, Equatable, Hashable, Identifiable, Sendable {
    public var id: String { path }
    public var path: String
    public var name: String
    public var kind: String
    public var version: String
    public var old: Bool
    public var capturedAt: Date?

    public init(
        path: String,
        name: String = "",
        kind: String = "",
        version: String = "",
        old: Bool = false,
        capturedAt: Date? = nil
    ) {
        self.path = path
        self.name = name
        self.kind = kind
        self.version = version
        self.old = old
        self.capturedAt = capturedAt
    }
}

public struct TaskItem: Codable, Equatable, Hashable, Identifiable, Sendable {
    public var id: String { path }
    public let path: String
    public var title: String
    public var summary: String
    public var status: String
    public var worker: String
    public var decision: String
    public var machineId: String
    public var long: Bool
    public var createdAt: Date?
    public var updatedAt: Date?
    public var nextAt: Date?
    public var delivery: DeliveryItem?
    public var projects: [ProjectItem]
    public var followupStatus: String
    public var pane: String
    public var goal: String
    public var next: String
    public var workerNames: Set<String>
    public var machineIds: Set<String>
    public var workerPanes: Set<String>
    public var statusFetchedAt: Date?

    public init(
        path: String,
        title: String = "",
        summary: String = "",
        status: String = "idle",
        worker: String = "",
        decision: String = "",
        machineId: String = "",
        long: Bool = false,
        createdAt: Date? = nil,
        updatedAt: Date? = nil,
        nextAt: Date? = nil,
        delivery: DeliveryItem? = nil,
        projects: [ProjectItem] = [],
        followupStatus: String = "",
        pane: String = "",
        goal: String = "",
        next: String = "",
        workerNames: Set<String> = [],
        machineIds: Set<String> = [],
        workerPanes: Set<String> = [],
        statusFetchedAt: Date? = nil
    ) {
        self.path = path
        self.title = title
        self.summary = summary
        self.status = status
        self.worker = worker
        self.decision = decision
        self.machineId = machineId
        self.long = long
        self.createdAt = createdAt
        self.updatedAt = updatedAt
        self.nextAt = nextAt
        self.delivery = delivery
        self.projects = projects
        self.followupStatus = followupStatus
        self.pane = pane
        self.goal = goal
        self.next = next
        self.workerNames = workerNames
        self.machineIds = machineIds
        self.workerPanes = workerPanes
        self.statusFetchedAt = statusFetchedAt
    }
}

public struct LeaderItem: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public var title: String
    public var state: String
    public var note: String
    public var parent: String
    public var card: String
    public var decision: String
    public var pane: String
    public var machineName: String
    public var progress: LeaderProgress?
    public var children: ChildCounts?
    public var machineId: String
    public var taskPath: String
    public var updatedAt: Date?

    public init(
        id: String,
        title: String = "",
        state: String = "",
        note: String = "",
        parent: String = "",
        card: String = "",
        decision: String = "",
        pane: String = "",
        machineName: String = "",
        progress: LeaderProgress? = nil,
        children: ChildCounts? = nil,
        machineId: String = "",
        taskPath: String = "",
        updatedAt: Date? = nil
    ) {
        self.id = id
        self.title = title
        self.state = state
        self.note = note
        self.parent = parent
        self.card = card
        self.decision = decision
        self.pane = pane
        self.machineName = machineName
        self.progress = progress
        self.children = children
        self.machineId = machineId
        self.taskPath = taskPath
        self.updatedAt = updatedAt
    }

    public var isActive: Bool {
        activeLeaderStates.contains(state)
    }
}

public struct LeaderProgress: Codable, Equatable, Sendable {
    public var observedAt: Date?
    public var runs: [WorkflowRun]
    public var state: String

    public init(observedAt: Date? = nil, runs: [WorkflowRun] = [], state: String = "") {
        self.observedAt = observedAt
        self.runs = runs
        self.state = state
    }
}

public struct WorkflowRun: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public var state: String
    public var started: Int
    public var completed: Int
    public var failed: Int
    public var total: Int?
    public var partial: Bool

    public init(
        id: String,
        state: String = "",
        started: Int = 0,
        completed: Int = 0,
        failed: Int = 0,
        total: Int? = nil,
        partial: Bool = false
    ) {
        self.id = id
        self.state = state
        self.started = started
        self.completed = completed
        self.failed = failed
        self.total = total
        self.partial = partial
    }
}

public struct ChildCounts: Codable, Equatable, Sendable {
    public let completed: Int
    public let total: Int

    public init(completed: Int, total: Int) {
        self.completed = completed
        self.total = total
    }
}

public struct InboxItem: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public var channel: String
    public var chat: String
    public var name: String
    public var preview: String
    public var unread: Int
    public var atMe: Bool
    public var muted: Bool
    public var pinned: Bool
    public var at: Date?

    public init(
        id: String,
        channel: String = "",
        chat: String = "",
        name: String = "",
        preview: String = "",
        unread: Int = 0,
        atMe: Bool = false,
        muted: Bool = false,
        pinned: Bool = false,
        at: Date? = nil
    ) {
        self.id = id
        self.channel = channel
        self.chat = chat
        self.name = name
        self.preview = preview
        self.unread = unread
        self.atMe = atMe
        self.muted = muted
        self.pinned = pinned
        self.at = at
    }

    public var needsAttention: Bool {
        unread > 0 || atMe
    }

    public var isUnreadConversation: Bool {
        !id.hasPrefix(githubInboxIDPrefix) && unread > 0 && !muted
    }
}

public struct InboxCounts: Codable, Equatable, Sendable {
    public let unreadConversations: Int
    public let attentionItems: Int

    public init(unreadConversations: Int, attentionItems: Int) {
        self.unreadConversations = unreadConversations
        self.attentionItems = attentionItems
    }
}

public extension Array where Element == InboxItem {
    var inboxCounts: InboxCounts {
        var unreadConversations = 0
        var attentionItems = 0
        for item in self {
            if item.needsAttention { attentionItems += 1 }
            if item.isUnreadConversation { unreadConversations += 1 }
        }
        return InboxCounts(unreadConversations: unreadConversations, attentionItems: attentionItems)
    }
}

public struct InboxChannel: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public var label: String
    public var on: Bool
    public var hasView: Bool

    public init(id: String, label: String, on: Bool, hasView: Bool) {
        self.id = id
        self.label = label
        self.on = on
        self.hasView = hasView
    }
}

public struct CompletedItem: Codable, Equatable, Identifiable, Sendable {
    public var id: String { path }
    public let path: String
    public var title: String
    public var at: Date?
    public var projects: [ProjectItem]

    public init(path: String, title: String, at: Date? = nil, projects: [ProjectItem] = []) {
        self.path = path
        self.title = title
        self.at = at
        self.projects = projects
    }
}

public struct NodeItem: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public var name: String
    public var os: String
    public var version: String
    public var local: Bool
    public var online: Bool
    public var sessions: Int

    public init(
        id: String,
        name: String,
        os: String = "",
        version: String = "",
        local: Bool = false,
        online: Bool = false,
        sessions: Int = 0
    ) {
        self.id = id
        self.name = name
        self.os = os
        self.version = version
        self.local = local
        self.online = online
        self.sessions = sessions
    }
}

public struct TimerItem: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public var spec: String
    public var text: String
    public var nextRun: Date?
    public var enabled: Bool
    public var lastRun: Date?

    public init(
        id: String,
        spec: String = "",
        text: String = "",
        nextRun: Date? = nil,
        enabled: Bool = false,
        lastRun: Date? = nil
    ) {
        self.id = id
        self.spec = spec
        self.text = text
        self.nextRun = nextRun
        self.enabled = enabled
        self.lastRun = lastRun
    }
}
