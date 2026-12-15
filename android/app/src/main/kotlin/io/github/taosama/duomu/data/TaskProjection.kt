package io.github.taosama.duomu.data

import org.json.JSONObject
import java.time.Instant

internal data class WorkerSnapshot(
    val name: String,
    val pane: String,
    val createdAt: Instant?,
    val machineId: String,
    val status: String,
    val ended: Boolean,
    val statusFetchedAt: Instant?,
    val matchedPane: Boolean = false,
)

internal fun effectiveAgentStatus(status: String, quietAsk: Boolean): String =
    if (status == "blocked" && quietAsk) "working" else status

internal fun isBlockingAgent(payload: JSONObject): Boolean =
    effectiveAgentStatus(payload.string("status"), payload.optBoolean("quiet_ask")) == "blocked"

private fun preferWorkerStatus(workerObservedAt: Instant?, paneFetchedAt: Instant?): Boolean =
    workerObservedAt != null && (paneFetchedAt == null || workerObservedAt.isAfter(paneFetchedAt))

private fun workerStatusKey(payload: JSONObject): String = listOf(
    payload.string("name"),
    payload.string("pane_id"),
    payload.string("session"),
    payload.string("created_at"),
).joinToString("\u0000")

/**
 * Records when each active worker's `(status, quiet_ask)` was first observed on the SUPER feed.
 * Identical re-transmissions (for example, a standalone decision resync before the Hub's worker
 * tick runs) retain the prior observation timestamp so stale worker status cannot overtake a
 * fresher STATE frame.
 */
internal fun observeSuperWorkers(
    superView: JSONObject,
    previousSuper: JSONObject?,
    observedAt: Instant,
    previousSuperAt: Instant? = null,
): JSONObject {
    val previous = previousSuper?.optJSONObject("observed_workers")
    val legacyPrevious = if (previous == null && previousSuper != null && previousSuperAt != null) {
        previousSuper.objects("workers")
            .filterNot { it.optBoolean("ended") }
            .filter { it.string("name").isNotBlank() && it.string("status").isNotBlank() }
            .associateBy(::workerStatusKey)
    } else {
        emptyMap()
    }
    val observed = JSONObject()
    for (item in superView.objects("workers")) {
        if (item.optBoolean("ended")) continue
        val name = item.string("name")
        val status = item.string("status")
        if (name.isBlank() || status.isBlank()) continue
        val key = workerStatusKey(item)
        val quietAsk = item.optBoolean("quiet_ask")
        val prior = previous?.optJSONObject(key)
        val at = when {
            prior != null -> prior.instant("at").takeIf {
                prior.string("status") == status && prior.optBoolean("quiet_ask") == quietAsk
            } ?: observedAt
            else -> legacyPrevious[key]?.takeIf {
                it.string("status") == status && it.optBoolean("quiet_ask") == quietAsk
            }?.let { previousSuperAt } ?: observedAt
        }
        observed.put(
            key,
            JSONObject()
                .put("status", status)
                .put("quiet_ask", quietAsk)
                .put("at", at.toString()),
        )
    }
    return JSONObject().apply {
        superView.keys().forEach { put(it, superView.get(it)) }
        put("observed_workers", observed)
    }
}

internal fun worker(
    payload: JSONObject,
    panes: Map<String, JSONObject>,
    workerFetchedAt: Instant?,
    paneFetchedAt: Instant?,
    observedWorkers: JSONObject? = null,
): WorkerSnapshot? {
    val name = payload.string("name")
    if (name.isBlank()) return null
    val id = payload.string("pane_id")
    val session = payload.string("session")
    val ended = payload.optBoolean("ended")
    val pane = if (ended) null else panes[id]?.takeIf {
        it.string("name") == name &&
            (session.isEmpty() || it.string("session").isEmpty() || it.string("session") == session)
    }
    val machineId = when {
        pane != null -> machineKey(pane.string("machine"))
        id.isNotBlank() -> machineKey(id.substringAfterLast('@', ""))
        payload.has("machine") -> machineKey(payload.string("machine"))
        else -> ""
    }
    val paneStatus = pane.string("status")
    val workerStatus = payload.string("status")
    val workerObservedAt = observedWorkers?.optJSONObject(workerStatusKey(payload)).instant("at") ?: workerFetchedAt
    val usePane = paneStatus.isNotBlank() &&
        (workerStatus.isBlank() || !preferWorkerStatus(workerObservedAt, paneFetchedAt))
    val status = if (usePane) {
        effectiveAgentStatus(paneStatus, pane?.optBoolean("quiet_ask") == true)
    } else {
        effectiveAgentStatus(workerStatus, payload.optBoolean("quiet_ask"))
    }
    return WorkerSnapshot(
        name = name,
        pane = pane.string("pane_id").ifBlank { id },
        createdAt = payload.instant("created_at"),
        machineId = machineId,
        status = status,
        ended = ended,
        statusFetchedAt = if (usePane) paneFetchedAt else workerFetchedAt,
        matchedPane = pane != null,
    )
}

private val busyStates = setOf("working", "compacting", "starting", "waiting")

internal fun taskItems(
    memory: JSONObject?,
    tasksFetchedAt: Instant?,
    workers: List<WorkerSnapshot>,
    pending: List<PendingDecision>,
    deliveries: Map<String, JSONObject>,
    pendingFetchedAt: Instant?,
): List<TaskItem> {
    val followups = memory?.optJSONObject("followup")
    val pendingIds = pending.mapTo(mutableSetOf()) { it.id }
    val pendingWorkerNames = pending.mapTo(mutableSetOf()) { it.task }
    val pendingAuthoritative = pendingFetchedAt != null &&
        (tasksFetchedAt == null || pendingFetchedAt >= tasksFetchedAt)
    val latestWorkers = workers.sortedByDescending { it.createdAt }.distinctBy { it.name }
    return memory.objects("files").mapNotNull { file ->
        val path = file.string("name")
        if (!isTaskPath(path)) return@mapNotNull null
        val followup = followups?.optJSONObject(path)
        val rawStatus = followup.string("status")
        if (rawStatus == "closed" || followup.instant("closed_at") != null) return@mapNotNull null
        val body = file.string("text")
        val markdown = taskMarkdown(path, body)
        val boundWorker = followup.string("worker")
        val assigned = if (boundWorker.isNotBlank()) {
            val createdAt = followup.instant("worker_created")
            val matching = if (createdAt != null) workers else latestWorkers
            matching.filter { it.name == boundWorker && (createdAt == null || it.createdAt == createdAt) }
        } else {
            latestWorkers.filter { workerNamePattern(it.name).containsMatchIn(body) }
        }
        val crew = assigned.filterNot { it.ended }
        val working = crew.filter { it.status in busyStates }
        val decision = followup.string("decision").takeIf { !pendingAuthoritative || it in pendingIds }.orEmpty()
        val hasSettledDecision = followup.string("last_decision").isNotBlank() ||
            (followup.string("decision").isNotBlank() && decision.isBlank())
        val needsHuman = decision.isNotBlank() || crew.any { it.status == "blocked" }
        val status = when {
            needsHuman || crew.any { it.name in pendingWorkerNames } -> "wait"
            working.isNotEmpty() -> "work"
            markdown.phase == "wait" && !hasSettledDecision -> "wait"
            markdown.phase == "ship" -> "ship"
            rawStatus in setOf("review", "offline", "stalled") -> rawStatus
            else -> "idle"
        }
        val machineIds = assigned.map { it.machineId }.filter { it.isNotBlank() }.toSet()
        val crewPanes = crew.map { it.pane }.filter { it.isNotBlank() }.toSet()
        TaskItem(
            path = path,
            title = markdown.title,
            summary = followup.string("detail").ifBlank { markdown.next.ifBlank { markdown.goal } },
            status = status,
            worker = boundWorker.ifBlank { crew.firstOrNull()?.name.orEmpty() },
            decision = decision,
            machineId = machineIds.singleOrNull().orEmpty(),
            long = followup?.optBoolean("long") == true,
            createdAt = followup.instant("created_at"),
            updatedAt = followup.instant("last_progress_at") ?: file.instant("mod"),
            nextAt = followup.instant("next_at"),
            delivery = deliveries[path]?.let(::parseDelivery),
            projects = projects(file).ifEmpty { projects(followup) },
            followupStatus = rawStatus,
            pane = crewPanes.singleOrNull().orEmpty(),
            goal = markdown.goal,
            next = markdown.next,
            workerNames = assigned.mapTo(mutableSetOf()) { it.name },
            machineIds = machineIds,
            workerPanes = crewPanes,
            statusFetchedAt = working.mapNotNull { it.statusFetchedAt }.maxOrNull()?.let {
                if (tasksFetchedAt == null) it else minOf(it, tasksFetchedAt)
            },
        ) to needsHuman
    }.distinctBy { it.first.path }
        .sortedWith(
            compareBy<Pair<TaskItem, Boolean>> { if (it.second) 0 else 1 }
                .thenByDescending { it.first.createdAt ?: Instant.EPOCH }
                .thenBy { it.first.path },
        )
        .map { it.first }
}

internal fun projects(payload: JSONObject?): List<ProjectItem> =
    payload.objects("projects").mapNotNull {
        val id = it.string("id")
        if (id.isBlank()) return@mapNotNull null
        ProjectItem(id, it.string("name").ifBlank { id }, it.string("context"))
    }.distinctBy { it.id }

internal fun isTaskPath(path: String, archived: Boolean = false): Boolean {
    val prefix = if (archived) "tasks/done/" else "tasks/"
    if (!path.startsWith(prefix)) return false
    val name = path.removePrefix(prefix)
    return name.endsWith(".md") && name.length > 3 &&
        '/' !in name && '\\' !in name && name.none { it.isISOControl() }
}

private data class TaskMarkdown(val title: String, val goal: String, val next: String, val phase: String)

private val headingSeparator = Regex("""^\s*[·:：\-—|]\s*""")
private val triggerRef = Regex("""[（(][^（）()]*#?\bt\d+\b[^（）()]*[）)]|#t\d+\b""")
private val extraWhitespace = Regex("""\s{2,}""")
private val goalField = fieldPattern("目标")
private val nextField = fieldPattern("下一步")
private val stampedLine = Regex("""^[-*]\s*\d{1,2}:\d{2}\s""")
private val waitingPhase = Regex("""问人|等人|待人|人在场|给人选|待你|问你""")
private val shippingPhase = Regex("""合\s*main|排队发版|待发版|随\s*\.\d+|随\s*v[\d.]+\s*上线""")
private val sentenceEnd = Regex("[。；;]|→")

private fun taskMarkdown(path: String, text: String): TaskMarkdown {
    val slug = path.substringAfterLast('/').removeSuffix(".md")
    val lines = text.lineSequence().map(String::trim).toList()
    val heading = lines.firstOrNull { it.startsWith("# ") }?.removePrefix("# ").orEmpty()
    val title = tidy(heading.removePrefix(slug).replaceFirst(headingSeparator, ""))
    val goal = firstField(lines, goalField)
    val next = firstField(lines, nextField)
    val taskTitle = title.ifBlank { goal.split(sentenceEnd, limit = 2).first().trim() }
    val latest = lines.lastOrNull { stampedLine.containsMatchIn(it) }.orEmpty()
    val phase = when {
        waitingPhase.containsMatchIn(latest) -> "wait"
        shippingPhase.containsMatchIn(latest) -> "ship"
        else -> ""
    }
    return TaskMarkdown(taskTitle.ifBlank { slug }, goal.takeUnless { it.startsWith(taskTitle) }.orEmpty(), next, phase)
}

private fun fieldPattern(name: String): Regex =
    Regex("""^[-*>\s]*(?:\*\*)?${Regex.escape(name)}(?:\*\*)?\s*[:：]\s*(.+)$""")

private fun firstField(lines: List<String>, pattern: Regex): String =
    tidy(lines.firstNotNullOfOrNull { pattern.matchEntire(it)?.groupValues?.get(1) }.orEmpty())

private fun tidy(value: String): String =
    value.replace(triggerRef, "").replace("`", "").replace("**", "").replace(extraWhitespace, " ").trim()

private fun workerNamePattern(name: String): Regex = Regex("""(^|[^\w-])${Regex.escape(name)}(?![\w-])""")
