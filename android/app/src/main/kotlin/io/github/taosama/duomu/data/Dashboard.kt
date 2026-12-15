package io.github.taosama.duomu.data

import java.time.Duration
import java.time.Instant

const val LOCAL_NODE_ID = "@local"
private val optionLifetime = Duration.ofDays(7)
private val activeLeaderStates = setOf("creating", "booting", "ready", "activating", "running", "uncertain", "waiting_human")

data class Dashboard(
    val pending: List<PendingDecision> = emptyList(),
    val blocked: List<BlockedPane> = emptyList(),
    val tasks: List<TaskItem> = emptyList(),
    // Root task files (tasks/<name>.md) counted by the same path predicate as the web task panel.
    val openTaskCount: Int = 0,
    val leaders: List<LeaderItem> = emptyList(),
    val inbox: List<InboxItem> = emptyList(),
    val completed: List<CompletedItem> = emptyList(),
    val nodes: List<NodeItem> = emptyList(),
    val timers: List<TimerItem> = emptyList(),
    val inboxChannels: List<InboxChannel> = emptyList(),
    val workbenchEnabled: Boolean = false,
    val stateAvailable: Boolean = false,
    val pendingFetchedAt: Instant? = null,
    val stateFetchedAt: Instant? = null,
    val tasksFetchedAt: Instant? = null,
    val inboxFetchedAt: Instant? = null,
    val completedFetchedAt: Instant? = null,
    val timersFetchedAt: Instant? = null,
)

data class PendingDecision(
    val id: String,
    val summary: String = "",
    val task: String = "",
    val check: Boolean = false,
    val at: Instant? = null,
    val options: List<String> = emptyList(),
    val requireChoice: Boolean = false,
    val explicit: Boolean = false,
    val taskPath: String = "",
    val machineId: String = "",
    val taskTitle: String = "",
    val autoPick: AutoPick? = null,
) {
    val displayTitle: String get() = taskTitle.ifBlank { task }
    val canAcknowledge: Boolean get() = check && options.isEmpty() && !requireChoice
    val expiresAt: Instant?
        get() = at?.takeIf { options.isNotEmpty() && !check && !requireChoice }?.plus(optionLifetime)
}

data class BlockedPane(
    val id: String,
    val title: String = "",
    val summary: String = "",
    val machineId: String = "",
    val machineName: String = "",
    val sig: String = "",
    val at: Instant? = null,
    val taskPath: String = "",
    val taskTitle: String = "",
    val archived: Boolean = false,
    val statusFetchedAt: Instant? = null,
) {
    val displayTitle: String get() = taskTitle.ifBlank { title }
}

internal sealed interface AttentionItem {
    val at: Instant?

    data class Decision(val item: PendingDecision) : AttentionItem {
        override val at: Instant? get() = item.at
    }

    data class Session(val item: BlockedPane) : AttentionItem {
        override val at: Instant? get() = item.at
    }
}

/** Non-archived blocked panes for notifications, widgets, and ask-detail subscriptions. */
internal val Dashboard.activeBlocked: List<BlockedPane> get() = blocked.filterNot { it.archived }

internal val Dashboard.attentionItems: List<AttentionItem>
    get() = (pending.map { AttentionItem.Decision(it) } + activeBlocked.map { AttentionItem.Session(it) })
        .sortedByDescending { it.at }

internal val Dashboard.attentionCount: Int get() = pending.size + activeBlocked.size
internal val Dashboard.activeLeaders: List<LeaderItem> get() = leaders.filter { it.parent.isBlank() && it.active }
internal val Dashboard.activeTasks: List<TaskItem> get() = tasks.filter { it.status == "work" }
// Home inbox cell aligns with the web workbench badge: unread non-muted IM conversations only;
// synthetic GitHub market items are excluded (see InboxCounts).
internal val Dashboard.unreadCount: Int get() = inbox.inboxCounts().unreadConversations
internal val Dashboard.onlineComputerCount: Int get() = nodes.count { it.online }
internal val Dashboard.enabledTimerCount: Int get() = timers.count { it.enabled }

data class TaskItem(
    val path: String,
    val title: String = "",
    val summary: String = "",
    val status: String = "idle",
    val worker: String = "",
    val decision: String = "",
    val machineId: String = "",
    val long: Boolean = false,
    val createdAt: Instant? = null,
    val updatedAt: Instant? = null,
    val nextAt: Instant? = null,
    val delivery: DeliveryItem? = null,
    val projects: List<ProjectItem> = emptyList(),
    val followupStatus: String = "",
    val pane: String = "",
    val goal: String = "",
    val next: String = "",
    val workerNames: Set<String> = emptySet(),
    val machineIds: Set<String> = emptySet(),
    val workerPanes: Set<String> = emptySet(),
    val statusFetchedAt: Instant? = null,
)

data class ProjectItem(val id: String, val name: String, val context: String = "")

data class LeaderItem(
    val id: String,
    val title: String = "",
    val state: String = "",
    val note: String = "",
    val parent: String = "",
    val card: String = "",
    val decision: String = "",
    val pane: String = "",
    val machineName: String = "",
    val progress: LeaderProgress? = null,
    val children: ChildCounts? = null,
    val machineId: String = "",
    val taskPath: String = "",
    val updatedAt: Instant? = null,
) {
    val active: Boolean get() = state in activeLeaderStates
}

data class LeaderProgress(
    val observedAt: Instant? = null,
    val runs: List<WorkflowRun> = emptyList(),
    val state: String = "",
)

data class WorkflowRun(
    val id: String,
    val state: String = "",
    val started: Int = 0,
    val completed: Int = 0,
    val failed: Int = 0,
    val total: Int? = null,
    val partial: Boolean = false,
)

data class ChildCounts(val completed: Int, val total: Int)

data class InboxItem(
    val id: String,
    val channel: String = "",
    val chat: String = "",
    val name: String = "",
    val preview: String = "",
    val unread: Int = 0,
    val atMe: Boolean = false,
    val muted: Boolean = false,
    val pinned: Boolean = false,
    val at: Instant? = null,
)

data class InboxChannel(val id: String, val label: String, val on: Boolean, val hasView: Boolean)

data class CompletedItem(
    val path: String,
    val title: String,
    val at: Instant? = null,
    val projects: List<ProjectItem> = emptyList(),
)

data class NodeItem(
    val id: String,
    val name: String,
    val os: String = "",
    val version: String = "",
    val local: Boolean = false,
    val online: Boolean = false,
    val sessions: Int = 0,
)

data class TimerItem(
    val id: String,
    val spec: String = "",
    val text: String = "",
    val nextRun: Instant? = null,
    val enabled: Boolean = false,
    val lastRun: Instant? = null,
)
