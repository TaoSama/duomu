package io.github.taosama.duomu.data

import org.json.JSONObject
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeParseException

/**
 * Responses from independent Hub feeds, with receipt times local to this device.
 * A failed state frame may contain current machines while herdr's panes are unavailable.
 */
data class SnapshotParts(
    val superView: JSONObject? = null,
    val state: JSONObject? = null,
    val lastGoodState: JSONObject? = null,
    val memory: JSONObject? = null,
    val completed: JSONObject? = null,
    val inbox: JSONObject? = null,
    val timers: JSONObject? = null,
    val asks: Map<String, JSONObject> = emptyMap(),
    val deliveries: Map<String, JSONObject> = emptyMap(),
    val pendingFetchedAt: Instant? = null,
    val stateFetchedAt: Instant? = null,
    val tasksFetchedAt: Instant? = null,
    val inboxFetchedAt: Instant? = null,
    val completedFetchedAt: Instant? = null,
    val timersFetchedAt: Instant? = null,
    val asksFetchedAt: Instant? = null,
) {
    fun project(now: Instant = Instant.now(), zone: ZoneId = ZoneId.systemDefault()): Dashboard {
        val stateAvailable = state?.optBoolean("ok") == true
        val paneState = if (stateAvailable) state else lastGoodState
        val panes = paneState.objects("agents").filter { it.string("pane_id").isNotBlank() }
        val paneById = panes.associateBy { it.string("pane_id") }
        val machineState = state?.takeIf { it.optJSONArray("machines") != null } ?: paneState
        val nodes = nodes(machineState, panes, stateAvailable)
        val activity = superView?.optJSONObject("activity") ?: projectSuperActivity(superView)
        val observedWorkers = superView?.optJSONObject("observed_workers")
        val workers = superView.objects("workers").mapNotNull {
            worker(it, paneById, pendingFetchedAt, stateFetchedAt, observedWorkers)
        }
        val pending = pendingDecisions(superView)
        val tasks = taskItems(
            memory, tasksFetchedAt, workers, pending, deliveries,
            pendingFetchedAt,
        )
        val leaders = leaders(superView, nodes, paneById, tasks, activity.optJSONObject("cards"))
        val pendingWithTask = pending.map { entry ->
            val task = tasks.firstOrNull { it.decision == entry.id }
                ?: tasks.singleOrNull { entry.task.isNotBlank() && entry.task in it.workerNames }
            val leader = leaders.firstOrNull { it.decision == entry.id }
            val worker = workers.filter {
                it.name == entry.task && (entry.at == null || it.createdAt == null || it.createdAt <= entry.at)
            }.maxByOrNull { it.createdAt ?: Instant.MIN }
            entry.copy(
                taskPath = task?.path ?: leader?.taskPath.orEmpty(),
                machineId = task?.machineId?.ifBlank { null } ?: leader?.machineId?.ifBlank { null }
                    ?: worker?.machineId.orEmpty(),
                taskTitle = task?.title ?: leader?.title.orEmpty(),
            )
        }
        val workerByPane = workers.byMatchedPane()
        return Dashboard(
            pending = pendingWithTask,
            blocked = blockedPanes(
                panes, workerByPane, stateFetchedAt, nodes, tasks, asks, asksFetchedAt,
                activity.optJSONObject("dialogs"),
                (lastGoodState ?: paneState)?.optJSONObject("observed_dialogs"),
            ),
            tasks = tasks,
            openTaskCount = memory.objects("files").count { isTaskPath(it.string("name")) },
            leaders = leaders,
            inbox = inboxItems(inbox),
            completed = completedItems(completed, now, zone),
            nodes = nodes,
            timers = timers(timers),
            inboxChannels = inboxChannels(inbox),
            workbenchEnabled = superView?.optBoolean("workbench") == true,
            stateAvailable = stateAvailable,
            pendingFetchedAt = pendingFetchedAt,
            stateFetchedAt = stateFetchedAt,
            tasksFetchedAt = tasksFetchedAt,
            inboxFetchedAt = inboxFetchedAt,
            completedFetchedAt = completedFetchedAt,
            timersFetchedAt = timersFetchedAt,
        )
    }
}

private fun pendingDecisions(payload: JSONObject?): List<PendingDecision> =
    payload.objects("pending").mapNotNull { entry ->
        val id = entry.string("id")
        val at = entry.instant("at")
        val check = entry.optBoolean("check")
        val requireChoice = entry.optBoolean("require_choice")
        val options = entry.strings("options")
        if (id.isBlank()) return@mapNotNull null
        PendingDecision(
            id = id,
            summary = entry.string("summary"),
            task = entry.string("task"),
            check = check,
            at = at,
            options = options,
            requireChoice = requireChoice,
            explicit = entry.optBoolean("explicit"),
            autoPick = entry.autoPick(),
        )
    }.distinctBy { it.id }

private fun List<WorkerSnapshot>.byMatchedPane(): Map<String, WorkerSnapshot> =
    filter { it.matchedPane && it.pane.isNotBlank() && it.status.isNotBlank() }
        .sortedBy { it.createdAt ?: Instant.MIN }
        .associateBy { it.pane }

private fun isPaneBlocking(pane: JSONObject, workerByPane: Map<String, WorkerSnapshot>): Boolean {
    val matched = workerByPane[pane.string("pane_id")]
    return if (matched != null) matched.status == "blocked" else isBlockingAgent(pane)
}

private fun blockedPanes(
    panes: List<JSONObject>,
    workerByPane: Map<String, WorkerSnapshot>,
    stateFetchedAt: Instant?,
    nodes: List<NodeItem>,
    tasks: List<TaskItem>,
    asks: Map<String, JSONObject>,
    asksFetchedAt: Instant?,
    dialogActivity: JSONObject?,
    observedDialogs: JSONObject?,
): List<BlockedPane> = panes.filter { pane ->
    // Mirrors web panePrompts(): blocked agents that are not quiet asks; archived panes still count.
    // Reuse the matched worker's unified projection so a newer super frame overrides a stale pane status.
    isPaneBlocking(pane, workerByPane)
}.map { pane ->
    val id = pane.string("pane_id")
    val matched = workerByPane[id]
    val dialog = dialogActivity?.optJSONObject(id)?.takeUnless { it.optBoolean("done") }
    val dialogSig = dialog.string("sig")
    val locallyObservedAt = observedDialogs?.optJSONObject(id).instant("at")
    val ask = asks[id]?.takeIf {
        it.optBoolean("asking") && (dialogSig.isBlank() || dialogSig == it.string("sig")) &&
            (asksFetchedAt == null || locallyObservedAt == null || asksFetchedAt >= locallyObservedAt)
    }
    val approval = ask?.optJSONObject("approval")
    val machineId = machineKey(pane.string("machine"))
    val task = tasks.singleOrNull { id in it.workerPanes }
    BlockedPane(
        id = id,
        title = pane.string("topic").ifBlank { pane.string("name") }
            .ifBlank { pane.string("title") }.ifBlank { approval.string("title") },
        summary = approval.string("question"),
        machineId = machineId,
        machineName = nodes.firstOrNull { it.id == machineId }?.name.orEmpty(),
        sig = dialogSig.ifBlank { ask.string("sig") },
        at = dialog.instant("at") ?: locallyObservedAt ?: pane.instant("human_at"),
        taskPath = task?.path.orEmpty(),
        taskTitle = task?.title.orEmpty(),
        archived = pane.optBoolean("archived"),
        statusFetchedAt = if (matched != null) matched.statusFetchedAt else stateFetchedAt,
    )
}.distinctBy { it.id }.sortedByDescending { it.at }

private fun nodes(state: JSONObject?, panes: List<JSONObject>, stateAvailable: Boolean): List<NodeItem> {
    val counts = panes.groupingBy { machineKey(it.string("machine")) }.eachCount()
    return state.objects("machines").mapNotNull { node ->
        val local = node.optBoolean("local")
        val id = if (local) LOCAL_NODE_ID else node.string("id")
        if (id.isBlank()) return@mapNotNull null
        NodeItem(
            id = id,
            name = node.string("name").ifBlank { if (local) "Hub" else id },
            os = node.string("os"),
            version = node.string("version"),
            local = local,
            online = if (local) stateAvailable else node.optBoolean("online"),
            sessions = counts[id] ?: 0,
        )
    }.distinctBy { it.id }
}

private fun leaders(
    payload: JSONObject?,
    nodes: List<NodeItem>,
    panes: Map<String, JSONObject>,
    tasks: List<TaskItem>,
    cardActivity: JSONObject?,
): List<LeaderItem> = payload.objects("leaders").mapNotNull { leader ->
    val id = leader.string("id")
    if (id.isBlank()) return@mapNotNull null
    val paneId = leader.string("pane")
    val machineName = leader.string("machine_name")
    val machineId = panes[paneId]?.let { machineKey(it.string("machine")) }
        ?: nodes.singleOrNull { it.name == machineName }?.id.orEmpty()
    val decisionId = leader.string("decision")
    val task = tasks.singleOrNull {
        (decisionId.isNotBlank() && it.decision == decisionId) || paneId in it.workerPanes
    }
    val card = leader.string("card")
    val progress = leader.optJSONObject("progress")?.let(::leaderProgress)
    LeaderItem(
        id = id,
        title = leader.string("title"),
        state = leader.string("state"),
        note = leader.string("note").ifBlank { leader.string("evidence") },
        parent = leader.string("parent"),
        card = card,
        decision = decisionId,
        pane = paneId,
        machineName = machineName,
        progress = progress,
        children = leader.optJSONObject("child_counts")?.let {
            ChildCounts(it.optInt("completed", -1), it.optInt("total", -1))
        }?.takeIf { it.total > 0 && it.completed in 0..it.total },
        machineId = machineId,
        taskPath = task?.path.orEmpty(),
        updatedAt = progress?.observedAt ?: task?.updatedAt ?: cardActivity.instant(card),
    )
}.distinctBy { it.id }

private fun leaderProgress(payload: JSONObject): LeaderProgress = LeaderProgress(
    observedAt = payload.instant("observed_at"),
    runs = payload.objects("runs").mapNotNull { run ->
        val id = run.string("run")
        if (id.isBlank()) return@mapNotNull null
        WorkflowRun(
            id = id,
            state = run.string("state"),
            started = run.optInt("started", -1),
            completed = run.optInt("completed", -1),
            failed = run.optInt("failed", -1),
            total = (run.opt("total") as? Number)?.toInt(),
            partial = run.optBoolean("partial"),
        )
    },
    state = payload.string("state"),
)

// Keep event times and fingerprints without writing the conversation or terminal text to disk.
internal fun projectSuperActivity(payload: JSONObject?): JSONObject {
    val cards = JSONObject()
    val dialogs = JSONObject()
    payload?.optJSONObject("activity")?.let { serverActivity ->
        val rawCards = serverActivity.optJSONObject("cards")
        rawCards?.keys()?.forEach { id ->
            val at = rawCards.instant(id) ?: return@forEach
            if (id.isNotBlank()) cards.put(id, at.toString())
        }
        val rawDialogs = serverActivity.optJSONObject("dialogs")
        rawDialogs?.keys()?.forEach { pane ->
            if (pane.isBlank()) return@forEach
            val dialog = rawDialogs.optJSONObject(pane) ?: return@forEach
            val at = dialog.instant("at") ?: return@forEach
            dialogs.put(
                pane,
                JSONObject().put("at", at.toString()).put("sig", dialog.string("sig"))
                    .put("done", dialog.optBoolean("done")),
            )
        }
        return JSONObject().put("cards", cards).put("dialogs", dialogs)
    }
    val cardIds = payload.objects("leaders").map { it.string("card") }.filter(String::isNotBlank).toSet()
    for (entry in payload.objects("entries")) {
        if (entry.optBoolean("removed")) continue
        val at = entry.instant("at") ?: continue
        val id = entry.string("id")
        if (id in cardIds) cards.put(id, at.toString())
        val ask = entry.optJSONObject("ask") ?: continue
        val pane = ask.string("pane")
        if (pane.isBlank()) continue
        val previous = dialogs.optJSONObject(pane)?.instant("at")
        if (previous != null && at < previous) continue
        dialogs.put(
            pane,
            JSONObject().put("at", at.toString()).put("sig", ask.string("sig"))
                .put("done", ask.optJSONObject("done") != null),
        )
    }
    return JSONObject().put("cards", cards).put("dialogs", dialogs)
}

internal fun observeStateDialogs(
    state: JSONObject,
    previousState: JSONObject?,
    asks: JSONObject?,
    observedAt: Instant,
    superView: JSONObject? = null,
    superFetchedAt: Instant? = null,
    stateFetchedAt: Instant? = null,
): JSONObject {
    val previous = previousState?.optJSONObject("observed_dialogs")
    val panes = state.objects("agents").filter { it.string("pane_id").isNotBlank() }
    val observedWorkers = superView?.optJSONObject("observed_workers")
    val workerByPane = if (superView == null) {
        emptyMap()
    } else {
        val paneById = panes.associateBy { it.string("pane_id") }
        superView.objects("workers")
            .mapNotNull { worker(it, paneById, superFetchedAt, stateFetchedAt, observedWorkers) }
            .byMatchedPane()
    }
    val observed = JSONObject()
    for (pane in panes) {
        if (pane.optBoolean("archived") || !isPaneBlocking(pane, workerByPane)) continue
        val id = pane.string("pane_id")
        val prior = previous?.optJSONObject(id)
        val priorSig = prior.string("sig")
        val sig = asks?.optJSONObject(id)?.takeIf { it.optBoolean("asking") }.string("sig")
        val changed = sig.isNotBlank() && priorSig.isNotBlank() && sig != priorSig
        val at = prior.instant("at").takeUnless { changed } ?: observedAt
        observed.put(id, JSONObject().put("at", at.toString()).put("sig", sig.ifBlank { priorSig }))
    }
    return JSONObject().apply {
        state.keys().forEach { put(it, state.get(it)) }
        put("observed_dialogs", observed)
    }
}

internal fun machineKey(raw: String): String = raw.ifBlank { LOCAL_NODE_ID }

internal fun JSONObject?.string(key: String): String = this?.opt(key) as? String ?: ""

internal fun JSONObject?.objects(key: String): List<JSONObject> =
    this?.optJSONArray(key)?.let { array -> (0 until array.length()).mapNotNull(array::optJSONObject) }
        .orEmpty()

internal fun JSONObject?.strings(key: String): List<String> =
    this?.optJSONArray(key)?.let { array ->
        (0 until array.length()).mapNotNull { array.opt(it) as? String }.filter { it.isNotBlank() }
    }.orEmpty()

internal fun JSONObject?.instant(key: String): Instant? {
    val value = string(key)
    if (value.isBlank() || value == "0001-01-01T00:00:00Z") return null
    return try {
        Instant.parse(value)
    } catch (_: DateTimeParseException) {
        null
    }
}
