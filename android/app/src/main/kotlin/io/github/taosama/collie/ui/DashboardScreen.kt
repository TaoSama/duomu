package io.github.taosama.collie.ui

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.material3.pulltorefresh.rememberPullToRefreshState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import io.github.taosama.collie.R
import io.github.taosama.collie.data.activeLeaders
import io.github.taosama.collie.data.activeTasks
import io.github.taosama.collie.data.statusCounts
import io.github.taosama.collie.notification.decisionHeadline
import io.github.taosama.collie.sync.CompanionState
import io.github.taosama.collie.sync.AutoPickCancelResult
import io.github.taosama.collie.sync.DELEGATE_REPLY_TEXT
import io.github.taosama.collie.sync.DecisionResult
import io.github.taosama.collie.sync.SyncStatus
import io.github.taosama.collie.sync.canDelegateToCollie
import io.github.taosama.collie.sync.nativeChoices
import kotlinx.coroutines.launch

private const val COMPLETED_PREVIEW = 2

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun DashboardScreen(
    state: CompanionState,
    onSync: () -> Unit,
    onRoute: (String) -> Unit,
    onSettings: () -> Unit,
    showDiagnostics: Boolean,
    onDiagnostics: () -> Unit,
    onAcknowledge: (String) -> Unit,
    onDecide: (String, String) -> Unit,
    onReply: suspend (String, String) -> DecisionResult,
    onDelegate: (String) -> Unit,
    onCancelAutoPick: suspend (String) -> AutoPickCancelResult,
    onMessage: (Int) -> Unit,
) {
    val data = state.dashboard
    val counts = remember(data) { data.statusCounts() }
    val runningLeaders = remember(data) { data.activeLeaders }
    val runningTasks = remember(data) { data.activeTasks }
    val otherTasks = remember(data, runningTasks) {
        val runningPaths = runningTasks.map { it.path }.toSet()
        data.tasks.filterNot { it.path in runningPaths }
    }
    val pendingIds = remember(data) { data.pending.map { it.id }.toSet() }
    val now = rememberHomeClock()
    val colors = collieColors
    val pullState = rememberPullToRefreshState()
    val syncing = state.busy || state.status == SyncStatus.CONNECTING
    val offline = state.status == SyncStatus.OFFLINE
    val diagnosticsVisible = showDiagnostics && (offline || counts.attentionTotal > 0)

    var completedExpanded by rememberSaveable { mutableStateOf(false) }
    var tasksExpanded by rememberSaveable { mutableStateOf(false) }
    var confirmation by remember { mutableStateOf<ChoiceConfirmation?>(null) }
    var replyTarget by remember { mutableStateOf<ReplySheetTarget?>(null) }
    var replyDraft by remember { mutableStateOf("") }
    var replySubmitting by remember { mutableStateOf(false) }
    var replyError by remember { mutableStateOf<Int?>(null) }
    var autoPickCancelId by remember { mutableStateOf<String?>(null) }
    val sheetScope = rememberCoroutineScope()
    val cancelAutoPick: suspend (String) -> AutoPickCancelResult = { id ->
        onCancelAutoPick(id).also { result -> result.message?.let(onMessage) }
    }
    val runAutoPickCancel = { id: String, action: suspend () -> Unit ->
        if (autoPickCancelId == null) {
            autoPickCancelId = id
            sheetScope.launch {
                try {
                    action()
                } finally {
                    autoPickCancelId = null
                }
            }
        }
    }
    val requestAutoPickCancel = { id: String -> runAutoPickCancel(id) { cancelAutoPick(id) } }
    Column(Modifier.fillMaxSize()) {
        HomeHeader(state, now, syncing, onSync, { onRoute(Routes.home()) }, onSettings)
        PullToRefreshBox(
            isRefreshing = syncing,
            onRefresh = onSync,
            state = pullState,
            modifier = Modifier.fillMaxSize(),
            indicator = {
                if (!syncing && pullState.distanceFraction > 0.05f) {
                    HomePullLabel(
                        release = pullState.distanceFraction >= 1f,
                        modifier = Modifier.align(Alignment.TopCenter).padding(top = 8.dp),
                    )
                }
            },
        ) {
            LazyColumn(
                modifier = Modifier.fillMaxSize(),
                contentPadding = PaddingValues(horizontal = 16.dp, vertical = 14.dp),
                verticalArrangement = Arrangement.spacedBy(if (offline) 10.dp else 14.dp),
            ) {
                if (offline) {
                    item("offline") {
                        HomeNotice(
                            stringResource(
                                if (state.lastSyncAt == null) R.string.home_offline_initial
                                else R.string.home_offline_cached,
                            ),
                        )
                    }
                }
                item("pending") {
                    val known = data.pendingFetchedAt != null
                    CompanionCard {
                        Column {
                            HomeCardHeading(
                                stringResource(R.string.home_pending_count, counts.pendingConfirm),
                                if (counts.pendingConfirm > 0) colors.attn else colors.fg,
                            )
                            if (data.pending.isEmpty()) {
                                HomeEmpty(
                                    stringResource(
                                        if (known) R.string.companion_pending_empty
                                        else R.string.companion_sync_none,
                                    ),
                                )
                            }
                            data.pending.forEachIndexed { index, item ->
                                if (index > 0) CompanionDivider()
                                key("decision", item.id) {
                                    val fallback = stringResource(R.string.home_decision_source)
                                    val summaryFallback = stringResource(R.string.companion_attention_fallback)
                                    val headline = decisionHeadline(item.summary, item.taskTitle, item.task)
                                        .ifBlank { fallback }
                                    DecisionRow(
                                        item, state.decisionPhases[item.id], now, onRoute,
                                        onAcknowledge = { onAcknowledge(item.id) },
                                        onChoose = { option ->
                                            confirmation = ChoiceConfirmation(item.id, headline, option)
                                        },
                                        onWrite = {
                                            runAutoPickCancel(item.id) {
                                                openDecisionReply(
                                                    item = item,
                                                    summaryFallback = summaryFallback,
                                                    replySubmitting = replySubmitting,
                                                    onCancelAutoPick = cancelAutoPick,
                                                    onOpen = { target ->
                                                        replyTarget = target
                                                        replyDraft = ""
                                                        replyError = null
                                                    },
                                                )
                                            }
                                        },
                                        onDelegate = {
                                            confirmation = ChoiceConfirmation(
                                                item.id,
                                                headline,
                                                DELEGATE_REPLY_TEXT,
                                                delegated = true,
                                            )
                                        },
                                        autoPickCancelling = autoPickCancelId == item.id,
                                        onCancelAutoPick = { requestAutoPickCancel(item.id) },
                                    )
                                }
                            }
                        }
                    }
                }
                item("reply") {
                    val known = data.stateFetchedAt != null
                    CompanionCard {
                        Column {
                            HomeCardHeading(
                                stringResource(R.string.home_reply_count, counts.awaitingReply),
                                if (counts.awaitingReply > 0) colors.info else colors.fg,
                            )
                            if (data.blocked.isEmpty()) {
                                HomeEmpty(
                                    stringResource(
                                        if (known) R.string.home_reply_empty
                                        else R.string.companion_sync_none,
                                    ),
                                )
                            }
                            data.blocked.forEachIndexed { index, item ->
                                if (index > 0) CompanionDivider()
                                key("session", item.id) {
                                    SessionRow(item, now, onRoute)
                                }
                            }
                        }
                    }
                }
                if (diagnosticsVisible) {
                    item("diagnostics") {
                        HomeNotice(stringResource(R.string.home_diagnostics), onDiagnostics)
                    }
                }
                item("running") {
                    val count = runningLeaders.size + runningTasks.size
                    CompanionCard {
                        Column {
                            HomeCardHeading(
                                stringResource(R.string.home_running_count, counts.inProgress),
                                actionLabel = if (otherTasks.isNotEmpty()) {
                                    stringResource(if (tasksExpanded) R.string.home_collapse else R.string.home_all_tasks)
                                } else null,
                                expand = tasksExpanded,
                                onAction = { tasksExpanded = !tasksExpanded },
                            )
                            // The heading number follows the web's root-task-file count; the
                            // default rows only cover active leaders and status=work tasks, while
                            // other root tasks sit behind "全部任务". Only show the empty hint when
                            // the card has no rows at all, otherwise the heading would contradict it.
                            if (count == 0 && otherTasks.isEmpty()) {
                                HomeEmpty(stringResource(R.string.home_running_empty))
                            }
                            runningLeaders.forEachIndexed { index, item ->
                                key("leader", item.id) {
                                    if (index > 0) CompanionDivider()
                                    LeaderRow(item, onRoute)
                                }
                            }
                            runningTasks.forEachIndexed { index, item ->
                                key("task", item.path) {
                                    if (runningLeaders.isNotEmpty() || index > 0) CompanionDivider()
                                    TaskDashboardRow(item, item.decision.takeIf { it in pendingIds }, onRoute)
                                }
                            }
                            if (tasksExpanded) {
                                otherTasks.forEachIndexed { index, item ->
                                    key("task", item.path) {
                                        if (count > 0 || index > 0) CompanionDivider()
                                        TaskDashboardRow(item, item.decision.takeIf { it in pendingIds }, onRoute)
                                    }
                                }
                            }
                        }
                    }
                }
                item("completed") {
                    val canExpand = data.completed.size > COMPLETED_PREVIEW
                    CompanionCard {
                        Column {
                            HomeCardHeading(
                                stringResource(R.string.home_completed_count, counts.completedToday),
                                actionLabel = if (canExpand) {
                                    stringResource(if (completedExpanded) R.string.home_collapse else R.string.home_expand)
                                } else null,
                                expand = completedExpanded,
                                onAction = { completedExpanded = !completedExpanded },
                            )
                            if (data.completed.isEmpty()) HomeEmpty(stringResource(R.string.home_completed_empty))
                            val rows = if (completedExpanded) data.completed else data.completed.take(COMPLETED_PREVIEW)
                            rows.forEachIndexed { index, item ->
                                key(item.path) {
                                    if (index > 0) CompanionDivider()
                                    CompletedTaskRow(item.title, Routes.task(item.path), onRoute)
                                }
                            }
                        }
                    }
                }
                item("summary") { HomeSummary(data, onRoute) }
            }
        }
    }
    confirmation?.let { selected ->
        ChoiceConfirmationDialog(
            selected,
            onDismiss = { confirmation = null },
            onConfirm = {
                confirmation = null
                val current = data.pending.firstOrNull { it.id == selected.id }
                if (selected.delegated) {
                    if (current != null && current.canDelegateToCollie) {
                        onDelegate(selected.id)
                    } else {
                        onMessage(R.string.home_choice_unavailable)
                    }
                } else if (current != null && selected.option in current.nativeChoices) {
                    onDecide(selected.id, selected.option)
                } else {
                    onMessage(R.string.home_choice_unavailable)
                }
            },
        )
    }
    replyTarget?.let { target ->
        val phase = state.decisionPhases[target.id]
        val busy = replySubmitting || phase != null
        WriteReplySheet(
            summary = target.summary,
            draft = replyDraft,
            phase = phase,
            busy = busy,
            errorRes = replyError,
            onDraftChange = { next ->
                replyDraft = next
                if (replyError != null) replyError = null
            },
            onDismiss = {
                if (!busy) {
                    replyTarget = null
                    replyDraft = ""
                    replyError = null
                }
            },
            onSend = {
                if (busy || replyDraft.isBlank()) return@WriteReplySheet
                val text = replyDraft.trim()
                if (text.isEmpty()) return@WriteReplySheet
                replySubmitting = true
                replyError = null
                sheetScope.launch {
                    try {
                        val result = onReply(target.id, text)
                        when (result) {
                            DecisionResult.REPLIED, DecisionResult.ALREADY_CLOSED, DecisionResult.SESSION_CHANGED -> {
                                replyTarget = null
                                replyDraft = ""
                                replyError = null
                                result.message?.let(onMessage)
                            }
                            DecisionResult.IN_FLIGHT -> Unit
                            else -> {
                                replyError = result.message
                                result.message?.let(onMessage)
                            }
                        }
                    } finally {
                        replySubmitting = false
                    }
                }
            },
        )
    }
}

@Composable
private fun HomeCardHeading(
    title: String,
    color: Color = collieColors.fg,
    actionLabel: String? = null,
    expand: Boolean? = null,
    onAction: () -> Unit = {},
) {
    val action = if (actionLabel == null) Modifier
        else Modifier.clickable(role = Role.Button, onClick = onAction)
    Row(
        Modifier.fillMaxWidth().heightIn(min = if (actionLabel == null) 41.dp else 48.dp)
            .then(action).padding(horizontal = 14.dp, vertical = 5.dp),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(
            title,
            Modifier.weight(1f).semantics { heading() },
            color = color,
            style = MaterialTheme.typography.labelLarge.copy(fontFeatureSettings = "tnum"),
        )
        if (actionLabel != null) {
            Text(actionLabel, color = collieColors.fg3, style = MaterialTheme.typography.labelMedium)
            val down = if (LocalLayoutDirection.current == LayoutDirection.Ltr) 90f else -90f
            val rotation = when (expand) {
                null -> 0f
                true -> -down
                false -> down
            }
            Box(Modifier.rotate(rotation)) { DisclosureChevron() }
        }
    }
    CompanionDivider()
}

@Composable
private fun HomeEmpty(text: String) {
    Text(
        text,
        Modifier.padding(horizontal = 14.dp, vertical = 13.dp),
        style = MaterialTheme.typography.bodySmall,
        color = collieColors.fg3,
    )
}
