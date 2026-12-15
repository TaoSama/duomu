package io.github.taosama.duomu.widget

import androidx.annotation.StringRes
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.AttentionItem
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.LeaderItem
import io.github.taosama.duomu.data.TaskItem
import io.github.taosama.duomu.data.attentionItems
import io.github.taosama.duomu.data.needsAttention
import io.github.taosama.duomu.data.onlineComputerCount
import io.github.taosama.duomu.notification.ProgressUnit
import io.github.taosama.duomu.notification.measuredProgress
import io.github.taosama.duomu.ui.Routes
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter

internal data class MailboxRow(
    val module: WidgetModule,
    val title: String,
    val summary: String,
    val route: String,
    val taskPath: String = "",
    val machineId: String = "",
    val checkId: String? = null,
)

internal data class MailboxRows(
    val pendingCount: Int,
    val selected: List<MailboxRow>,
)

internal fun interface MailboxStrings {
    fun get(@StringRes resource: Int, vararg arguments: Any): String
}

internal fun Dashboard.mailboxRows(
    config: WidgetConfig,
    size: WidgetSize,
    scale: Float,
    scope: String?,
    strings: MailboxStrings,
): MailboxRows {
    val candidates = attentionItems.mapNotNull { it.mailboxRow(strings) } +
        config.modules.sortedBy { it.ordinal }.flatMap { rowsFor(it, config.filter, scope, strings) }
    val rows = candidates.filter { it.module in config.modules && config.filter.accepts(it.module, scope, it.taskPath, it.machineId) }
    val priority = if (size.showCategories) {
        val primary = rows.filter { it.module.category == config.category }
        if (size == WidgetSize.WIDE_TALL && config.category == WidgetCategory.DECISIONS) {
            primary + rows.filter { it.module.category != WidgetCategory.DECISIONS }
        } else {
            primary
        }
    } else {
        rows
    }
    return MailboxRows(
        pendingCount = rows.count { it.module.category == WidgetCategory.DECISIONS },
        selected = priority.take(size.rowLimit(config.density, scale)),
    )
}

private fun AttentionItem.mailboxRow(strings: MailboxStrings): MailboxRow? = when (this) {
    is AttentionItem.Decision -> Routes.decision(item.id)?.let { route ->
        MailboxRow(
            WidgetModule.PENDING,
            item.displayTitle.ifBlank { strings.get(R.string.mailbox_pending) },
            item.summary.ifBlank { strings.get(R.string.companion_attention_fallback) },
            route, item.taskPath, item.machineId, item.id.takeIf { item.canAcknowledge },
        )
    }
    is AttentionItem.Session -> {
        val route = Routes.paneDecision(item.id).takeIf { item.sig.isNotBlank() } ?: Routes.pane(item.id)
        route?.let {
            MailboxRow(
                WidgetModule.BLOCKED,
                item.displayTitle.ifBlank { strings.get(R.string.mailbox_session_confirmation) },
                item.summary.ifBlank { strings.get(R.string.companion_attention_fallback) },
                it, item.taskPath, item.machineId,
            )
        }
    }
}

private fun Dashboard.rowsFor(
    module: WidgetModule,
    filter: WidgetFilter,
    scope: String?,
    strings: MailboxStrings,
): List<MailboxRow> = when (module) {
    WidgetModule.PENDING, WidgetModule.BLOCKED -> emptyList()
    WidgetModule.TASKS -> tasks.map { task ->
        val machine = task.machineIds.firstOrNull { filter.matches(scope, it) } ?: task.machineId
        MailboxRow(
            module, task.title.ifBlank { strings.get(module.label) }, task.widgetSummary(strings),
            Routes.deliveryFor(task) ?: Routes.task(task.path) ?: Routes.home(), task.path, machine,
        )
    }
    WidgetModule.LEADER -> leaders.filter { it.parent.isBlank() }.map { leader ->
        MailboxRow(
            module, leader.title.ifBlank { strings.get(module.label) }, leader.widgetSummary(strings),
            Routes.decision(leader.decision) ?: Routes.entry(leader.card) ?: Routes.pane(leader.pane) ?: Routes.home(),
            leader.taskPath, leader.machineId,
        )
    }
    WidgetModule.INBOX -> inbox.filter { it.needsAttention }.map { item ->
        val label = when {
            item.atMe && item.unread > 0 -> strings.get(R.string.mailbox_inbox_mention_unread, item.unread)
            item.atMe -> strings.get(R.string.mailbox_inbox_mention)
            else -> strings.get(R.string.mailbox_inbox_unread, item.unread)
        }
        MailboxRow(
            module, strings.get(R.string.mailbox_row_single_line, item.name, label), item.preview,
            Routes.inbox(item.channel, item.chat) ?: Routes.inbox(),
        )
    }
    WidgetModule.COMPLETED -> completed.take(1).map { item ->
        val route = if (workbenchEnabled && completed.size > 1) Routes.completed() else Routes.task(item.path)
        MailboxRow(
            module, strings.get(R.string.mailbox_completed_total, completed.size), item.title,
            route ?: Routes.home(), item.path,
        )
    }
    WidgetModule.NODES -> if (filter.type == WidgetFilterType.MACHINE) {
        nodes.filter { filter.matches(scope, it.id) }.map { node ->
            val summary = if (node.online) strings.get(R.string.mailbox_computer_sessions, node.sessions)
                else strings.get(R.string.mailbox_offline)
            MailboxRow(module, node.name, summary, Routes.devices(), machineId = node.id)
        }
    } else if (nodes.isNotEmpty()) {
        val offline = nodes.firstOrNull { !it.online }
        listOf(
            MailboxRow(
                module, strings.get(R.string.mailbox_online_total, onlineComputerCount, nodes.size),
                offline?.let { strings.get(R.string.mailbox_named_computer_offline, it.name) }
                    ?: strings.get(R.string.mailbox_computers_online),
                Routes.devices(),
            ),
        )
    } else {
        emptyList()
    }
    WidgetModule.TIMERS -> timers.filter { it.enabled }.take(1).map { item ->
        val time = item.nextRun?.let { shortClock(it) }
        MailboxRow(
            module, time?.let { strings.get(R.string.mailbox_timer_at, it) } ?: strings.get(module.label),
            item.text, Routes.timers(),
        )
    }
}

private fun TaskItem.widgetSummary(strings: MailboxStrings): String {
    val status = strings.get(when (status) {
        "wait" -> R.string.mailbox_pending
        "work" -> R.string.mailbox_status_work
        "ship" -> R.string.mailbox_status_ship
        "review" -> R.string.mailbox_status_review
        "offline" -> R.string.mailbox_computer_offline
        "stalled" -> R.string.mailbox_status_stalled
        else -> R.string.mailbox_status_idle
    })
    val detail = delivery?.let {
        it.summary.ifBlank {
            val count = it.currentArtifactCount
            if (count > 0) strings.get(R.string.mailbox_artifact_count, count) else ""
        }
    }.orEmpty().ifBlank { summary }
    return if (detail.isNotBlank()) strings.get(R.string.mailbox_row_single_line, status, detail) else status
}

private fun LeaderItem.widgetSummary(strings: MailboxStrings): String {
    val progress = measuredProgress(this) ?: return note.ifBlank { strings.get(R.string.mailbox_view_workflow) }
    return when {
        progress.unit == ProgressUnit.ChildSessions ->
            strings.get(R.string.mailbox_child_sessions, progress.completed, progress.total)
        progress.failed > 0 ->
            strings.get(R.string.mailbox_work_items_failed, progress.completed, progress.total, progress.failed)
        else -> strings.get(R.string.mailbox_work_items, progress.completed, progress.total)
    }
}

private val clockFormat = DateTimeFormatter.ofPattern("HH:mm")
private val datedClockFormat = DateTimeFormatter.ofPattern("MM-dd HH:mm")

internal fun shortClock(instant: Instant, now: Instant = Instant.now()): String {
    val zone = ZoneId.systemDefault()
    val time = instant.atZone(zone)
    val pattern = if (time.toLocalDate() == now.atZone(zone).toLocalDate()) clockFormat else datedClockFormat
    return pattern.format(time)
}
