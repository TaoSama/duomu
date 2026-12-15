package io.github.taosama.duomu.notification

import io.github.taosama.duomu.data.ProjectItem
import io.github.taosama.duomu.data.TaskItem
import io.github.taosama.duomu.ui.Routes
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter

private const val KEY_MULTI = "multi"
private const val KEY_UNKNOWN = "unknown"
private const val NAME_MULTI = "跨项目"
private const val NAME_UNKNOWN = "未识别项目"

private val recentTimeFormat: DateTimeFormatter = DateTimeFormatter.ofPattern("HH:mm")

internal data class TaskGroup(
    val key: String,
    val name: String,
    val tasks: List<TaskItem>,
) {
    val count: Int get() = tasks.size
}

internal data class TaskSummaryLine(
    val title: String,
    val groupName: String,
    val updatedAt: Instant?,
    val route: String,
) {
    fun formatLine(zone: ZoneId = ZoneId.systemDefault()): String {
        val time = updatedAt?.atZone(zone)?.format(recentTimeFormat)
        val meta = if (time != null) "$groupName · $time" else groupName
        return "$title（$meta）"
    }
}

internal data class TaskGroupSummary(
    val groups: List<TaskGroup>,
    val totalCount: Int,
    val recent: List<TaskSummaryLine>,
) {
    val latest: TaskSummaryLine? get() = recent.firstOrNull()

    /**
     * Label-first group headline (`collie 2 · 跨项目 7`, or `a 2 · b 1 · 其余 3` when more than
     * [maxGroups] groups exist). Returns empty when no open tasks are present.
     */
    fun formatHeadline(
        restLabel: (Int) -> String,
        maxGroups: Int = 2,
    ): String {
        if (groups.isEmpty()) return ""
        val shown = groups.take(maxGroups)
        val parts = shown.map { "${it.name} ${it.count}" }.toMutableList()
        if (groups.size > maxGroups) {
            val remaining = groups.drop(maxGroups).sumOf(TaskGroup::count)
            if (remaining > 0) parts.add(restLabel(remaining))
        }
        return parts.joinToString(" · ")
    }
}

/**
 * Mirrors `web/tasks.js:64-86` grouping and ordering:
 * - `projects.size > 1` -> `multi` (`跨项目`, without deduplicating project ids);
 * - `projects.size == 1` -> `project:<id>` (disambiguating shared names with `name · machine`
 *   via [conciseProjectContext], stripping leading parent directory paths and bare 8-char hashes);
 * - `projects.isEmpty()` -> `unknown` (`未识别项目`).
 * Sorted by tier (`single -> multi -> unknown`), then ascending by group name, then key.
 */
internal fun summarizeTaskGroups(
    tasks: List<TaskItem>,
    openTaskCount: Int = tasks.size,
): TaskGroupSummary {
    val open = tasks.filter { it.followupStatus != "closed" }
    val names = mutableMapOf<String, MutableSet<String>>()
    open.forEach { task ->
        task.projects.forEach { project ->
            names.getOrPut(project.name) { linkedSetOf() }.add(project.id)
        }
    }
    fun projectLabel(project: ProjectItem): String {
        val ctx = conciseProjectContext(project.context)
        return if ((names[project.name]?.size ?: 0) > 1 && ctx.isNotEmpty()) {
            "${project.name} · $ctx"
        } else {
            project.name
        }
    }

    val grouped = linkedMapOf<String, Pair<String, MutableList<TaskItem>>>()
    val groupNameByPath = hashMapOf<String, String>()
    open.forEach { task ->
        val projects = task.projects
        val first = projects.firstOrNull()
        val key = when {
            projects.size > 1 -> KEY_MULTI
            first != null -> "project:${first.id}"
            else -> KEY_UNKNOWN
        }
        val groupName = when {
            key == KEY_MULTI -> NAME_MULTI
            first != null -> projectLabel(first)
            else -> NAME_UNKNOWN
        }
        grouped.getOrPut(key) { groupName to mutableListOf() }.second.add(task)
        groupNameByPath[task.path] = groupName
    }

    fun tier(key: String): Int = when (key) {
        KEY_UNKNOWN -> 2
        KEY_MULTI -> 1
        else -> 0
    }

    val groups = grouped.entries
        .sortedWith(
            compareBy<Map.Entry<String, Pair<String, MutableList<TaskItem>>>> { tier(it.key) }
                .thenBy { it.value.first }
                .thenBy { it.key },
        )
        .map { (key, value) -> TaskGroup(key, value.first, value.second) }

    val recent = open
        .sortedWith(
            compareByDescending<TaskItem> { it.createdAt ?: Instant.EPOCH }
                .thenBy { it.path },
        )
        .take(3)
        .map { task ->
            TaskSummaryLine(
                title = task.title.ifBlank { task.path.substringAfterLast('/').removeSuffix(".md") },
                groupName = groupNameByPath[task.path] ?: NAME_UNKNOWN,
                updatedAt = task.updatedAt,
                route = Routes.task(task.path) ?: Routes.pane(task.pane) ?: Routes.home(),
            )
        }

    return TaskGroupSummary(
        groups = groups,
        totalCount = openTaskCount.coerceAtLeast(open.size),
        recent = recent,
    )
}

private val shortContextHash = Regex("^[0-9a-f]{8}$")

internal fun conciseProjectContext(raw: String): String {
    val parts = raw.split(" · ").map { it.trim() }.filter { it.isNotEmpty() }
    if (parts.isEmpty()) return ""
    if (parts.size == 1) {
        val single = parts[0]
        return if (single.startsWith("~") || '/' in single || '\\' in single) "" else single
    }
    val tail = parts.last()
    if (parts.size == 2 && shortContextHash.matches(tail)) return ""
    return tail
}
