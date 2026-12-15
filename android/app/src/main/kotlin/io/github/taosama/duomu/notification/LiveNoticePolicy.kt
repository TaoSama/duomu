package io.github.taosama.duomu.notification

import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.LeaderItem
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.data.WorkflowRun
import io.github.taosama.duomu.data.activeBlocked
import io.github.taosama.duomu.data.activeLeaders
import io.github.taosama.duomu.data.activeTasks
import io.github.taosama.duomu.ui.Routes
import java.time.Duration
import java.time.Instant

data class NotificationSettings(
    val liveEnabled: Boolean = true,
    val liveRunningEnabled: Boolean = true,
    val remindersEnabled: Boolean = true,
    // Ongoing status notification backed by a special-use foreground service that keeps SSE alive.
    val keepAliveEnabled: Boolean = true,
)

// Above the 5m SSE auth-recheck interval plus verifySession (20s REST timeout) and refresh (36s
// budget) = 5m56s worst case, leaving ~64s margin so a quiet, healthy stream never expires
// STATE/TASKS/COMPLETED, while catching stalled feeds ~3x faster alongside 20s decision resync
// and 2m reminder renewal.
internal val noticeFreshness: Duration = Duration.ofMinutes(7)
private const val MAX_REMINDERS = 8

private val terminalWorkflowStates = setOf("completed", "failed", "cancelled", "canceled")
private val anomalyTaskStatuses = setOf("stalled", "offline")

internal enum class NoticeKind {
    Decision, Session, Anomaly, Workflow, LongTask, Running;

    val requiresAttention: Boolean get() = this == Decision || this == Session
}

internal enum class ProgressUnit {
    WorkItems, ChildSessions
}

internal data class MeasuredProgress(
    val completed: Int,
    val total: Int,
    val segments: List<Int>,
    val failed: Int,
    val unit: ProgressUnit,
) {
    val boundaryPoints: List<Int>
        get() = segments.runningFold(0, Int::plus).drop(1).dropLast(1)

    val percent: Int
        get() = (completed.toLong() * 100 / total).toInt()
}

internal data class Notice(
    val key: String,
    val kind: NoticeKind,
    val route: String,
    val fetchedAt: Instant,
    val updatedAt: Instant?,
    val title: String,
    val summary: String,
    val progress: MeasuredProgress? = null,
    val pending: PendingDecision? = null,
    val leaderState: String? = null,
    val count: Int = 1,
    val anomalyReason: String? = null,
) {
    val freshUntil: Instant get() = fetchedAt.plus(noticeFreshness)

    fun isStale(now: Instant): Boolean = !now.isBefore(freshUntil)
}

internal fun isFresh(fetchedAt: Instant?, now: Instant): Boolean =
    fetchedAt != null && now.isBefore(fetchedAt.plus(noticeFreshness))

private val byUpdatedAt = compareBy(Notice::updatedAt)

internal data class NoticePlan(
    val primary: Notice?,
    val reminders: List<Notice>,
    val exclusiveAnomalies: List<Notice>,
    val totalAnomalyCount: Int,
    val groupSummary: TaskGroupSummary,
    val nextChangeAt: Instant?,
    val canWithdrawPrimary: Boolean,
)

internal fun measuredProgress(leader: LeaderItem): MeasuredProgress? {
    val progress = leader.progress
    if (progress != null && progress.state in setOf("", "observed")) {
        val current = progress.runs.singleOrNull()
            ?: progress.runs.filter { it.state !in terminalWorkflowStates }.singleOrNull()
        current?.measured()?.let { return it }
    }
    val children = leader.children ?: return null
    if (children.total <= 0 || children.completed !in 0..children.total) return null
    return MeasuredProgress(
        children.completed, children.total, listOf(children.total), 0, ProgressUnit.ChildSessions,
    )
}

private fun WorkflowRun.measured(): MeasuredProgress? {
    val count = total ?: return null
    if (partial || count <= 0 || started !in 0..count || failed !in 0..started ||
        completed !in 0..(started - failed)
    ) return null

    val segments = if (started in 1 until count) listOf(started, count - started) else listOf(count)
    return MeasuredProgress(completed, count, segments, failed, ProgressUnit.WorkItems)
}

internal fun noticePlan(
    snapshot: Dashboard,
    settings: NotificationSettings,
    now: Instant,
    anomalyEnteredAt: Map<String, Instant> = emptyMap(),
    isReminderDismissed: (String) -> Boolean = { false },
): NoticePlan {
    // Every candidate follows its own feed: an expired one yields to the next fresh one.
    val decisions = snapshot.decisions().filterNot { it.isStale(now) }
    val sessions = snapshot.sessions().filterNot { it.isStale(now) }
    val needs = (decisions + sessions).sortedWith(byUpdatedAt.reversed())
    val anomalies = snapshot.anomalies(now).sortedWith(byUpdatedAt.reversed())
    val tasksFresh = isFresh(snapshot.tasksFetchedAt, now)
    val freshTasks = if (tasksFresh) snapshot.tasks else emptyList()
    val latestTaskUpdatedAt = freshTasks.mapNotNull { it.updatedAt }.maxOrNull()
    val exclusiveAnomalies = anomalies.filter { anomaly ->
        val enteredAt = anomalyEnteredAt[anomaly.key] ?: now
        StateEnteredStore.isExclusive(enteredAt, now, latestTaskUpdatedAt)
    }
    val groupSummary = summarizeTaskGroups(freshTasks, if (tasksFresh) snapshot.openTaskCount else 0)

    val primary = if (settings.liveEnabled) {
        when {
            decisions.isNotEmpty() -> decisions.maxWithOrNull(byUpdatedAt)?.copy(count = decisions.size)
            sessions.isNotEmpty() -> sessions.maxWithOrNull(byUpdatedAt)?.copy(count = sessions.size)
            exclusiveAnomalies.isNotEmpty() -> exclusiveAnomalies.first().copy(count = exclusiveAnomalies.size)
            settings.liveRunningEnabled -> snapshot.runningGroupNotice(groupSummary)?.takeUnless { it.isStale(now) }
            else -> null
        }
    } else {
        null
    }

    val reminders = if (settings.remindersEnabled) {
        needs.asSequence()
            .filter { !isReminderDismissed(it.key) }
            .take(MAX_REMINDERS)
            .toList()
    } else {
        emptyList()
    }

    val anomalyTransitions = anomalies.mapNotNull { anomaly ->
        val enteredAt = anomalyEnteredAt[anomaly.key] ?: now
        StateEnteredStore.nextTransitionAt(enteredAt, now)
    }
    // Shown anomaly counts drop when their own sample expires, even when no anomaly is the primary.
    val nextChange = (listOfNotNull(primary?.freshUntil) + reminders.map(Notice::freshUntil) + anomalyTransitions +
        anomalies.map(Notice::freshUntil))
        .filter { now.isBefore(it) }
        .minOrNull()
    // Turning the island off, or a fresh idle sample, ends the session; expired or missing samples
    // only withdraw transiently.
    val hasActivitySamples = listOf(snapshot.pendingFetchedAt, snapshot.stateFetchedAt, snapshot.tasksFetchedAt)
        .all { isFresh(it, now) }
    return NoticePlan(
        primary = primary,
        reminders = reminders,
        exclusiveAnomalies = exclusiveAnomalies,
        totalAnomalyCount = anomalies.size,
        groupSummary = groupSummary,
        nextChangeAt = nextChange,
        canWithdrawPrimary = !settings.liveEnabled || hasActivitySamples,
    )
}

/** Every sampled anomaly, fresh or not and before task-path dedup, so entry timers persist. */
internal fun Dashboard.anomalyKeys(): Set<String> = anomalies().mapTo(linkedSetOf(), Notice::key)

private fun Dashboard.decisions(): List<Notice> {
    val fetched = pendingFetchedAt ?: return emptyList()
    return pending.mapNotNull { item ->
        val route = Routes.decision(item.id) ?: return@mapNotNull null
        Notice(
            key = "decision:${item.id}",
            kind = NoticeKind.Decision,
            route = route,
            fetchedAt = fetched,
            updatedAt = item.at,
            title = decisionHeadline(item.summary, item.taskTitle, item.task),
            summary = item.summary,
            pending = item,
        )
    }
}

private fun Dashboard.sessions(): List<Notice> = activeBlocked.mapNotNull { pane ->
    val fetched = pane.statusFetchedAt ?: stateFetchedAt ?: return@mapNotNull null
    val route = Routes.paneDecision(pane.id) ?: return@mapNotNull null
    Notice(
        key = "terminal:${pane.id}:${pane.sig}",
        kind = NoticeKind.Session,
        route = route,
        fetchedAt = fetched,
        updatedAt = pane.at,
        title = pane.displayTitle,
        summary = pane.summary,
    )
}

/**
 * Task and leader anomalies. With [now], only fresh ones are returned and a leader is shown
 * through a fresh task anomaly on the same task path instead of twice.
 */
private fun Dashboard.anomalies(now: Instant? = null): List<Notice> {
    val out = mutableListOf<Notice>()
    val seenTaskPaths = hashSetOf<String>()
    tasksFetchedAt?.let { fetched ->
        tasks.filter { it.followupStatus != "closed" && it.status in anomalyTaskStatuses }.forEach { task ->
            val notice = Notice(
                key = "anomaly:task:${task.path}",
                kind = NoticeKind.Anomaly,
                route = Routes.task(task.path) ?: Routes.pane(task.pane) ?: Routes.home(),
                fetchedAt = listOfNotNull(task.statusFetchedAt, fetched).min(),
                updatedAt = task.updatedAt,
                title = task.title.ifBlank { task.path.substringAfterLast('/').removeSuffix(".md") },
                summary = task.summary,
                anomalyReason = task.status,
            )
            if (now != null && !notice.isStale(now)) seenTaskPaths.add(task.path)
            out.add(notice)
        }
    }
    pendingFetchedAt?.let { fetched ->
        activeLeaders.filter { leader ->
            leader.state == "uncertain" ||
                leader.progress?.runs?.any { it.failed > 0 || it.state == "failed" } == true
        }.forEach { leader ->
            if (leader.taskPath.isNotEmpty() && leader.taskPath in seenTaskPaths) return@forEach
            val reason = if (leader.state == "uncertain") "uncertain" else "failed"
            out.add(
                Notice(
                    key = "anomaly:leader:${leader.id}",
                    kind = NoticeKind.Anomaly,
                    route = Routes.entry(leader.card) ?: Routes.pane(leader.pane) ?: Routes.home(),
                    fetchedAt = fetched,
                    updatedAt = leader.updatedAt ?: leader.progress?.observedAt,
                    title = leader.title,
                    summary = leader.note,
                    progress = measuredProgress(leader),
                    leaderState = leader.state,
                    anomalyReason = reason,
                ),
            )
        }
    }
    return if (now == null) out else out.filterNot { it.isStale(now) }
}

/**
 * Direction B running focus notice: aggregates open tasks by Web-aligned project groups
 * (`collie 2 · 跨项目 7`) and surfaces the latest task progress, routing taps to the Home task
 * overview. Falls back to an active leader when open tasks are empty.
 */
private fun Dashboard.runningGroupNotice(groupSummary: TaskGroupSummary): Notice? {
    val tasksFetched = tasksFetchedAt
    if (groupSummary.groups.isNotEmpty() && tasksFetched != null) {
        val latest = groupSummary.latest
        val latestAt = latest?.updatedAt ?: tasks.mapNotNull { it.updatedAt }.maxOrNull()
        val fetchedAt = (tasks.mapNotNull { it.statusFetchedAt } + tasksFetched).min()
        val headline = groupSummary.formatHeadline(restLabel = { "其余 $it" })
        return Notice(
            key = "running:groups",
            kind = NoticeKind.Running,
            route = Routes.home(),
            fetchedAt = fetchedAt,
            updatedAt = latestAt,
            title = headline,
            summary = latest?.title.orEmpty(),
            count = groupSummary.totalCount,
        )
    }

    val leaders = pendingFetchedAt?.let { fetched ->
        activeLeaders.filter { it.state != "waiting_human" }.map { leader ->
            Notice(
                key = "leader:${leader.id}",
                kind = NoticeKind.Running,
                route = Routes.entry(leader.card) ?: Routes.pane(leader.pane) ?: Routes.home(),
                fetchedAt = fetched,
                updatedAt = leader.updatedAt ?: leader.progress?.observedAt,
                title = leader.title,
                summary = leader.note,
                leaderState = leader.state,
            )
        }
    }.orEmpty()
    if (leaders.isNotEmpty()) {
        return leaders.maxWithOrNull(byUpdatedAt)?.copy(count = leaders.size)
    }

    val active = tasksFetched?.let { fetched ->
        activeTasks.map { task ->
            Notice(
                key = "task:${task.path}",
                kind = if (task.long) NoticeKind.LongTask else NoticeKind.Running,
                route = Routes.task(task.path) ?: Routes.pane(task.pane) ?: Routes.home(),
                fetchedAt = task.statusFetchedAt ?: fetched,
                updatedAt = task.updatedAt,
                title = task.title,
                summary = task.summary,
            )
        }
    }.orEmpty()
    return active.maxWithOrNull(byUpdatedAt)?.copy(count = active.size)
}
