package io.github.taosama.duomu.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.progressSemantics
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.PathEffect
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.BlockedPane
import io.github.taosama.duomu.data.LeaderItem
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.data.TaskItem
import io.github.taosama.duomu.notification.ProgressUnit
import io.github.taosama.duomu.notification.decisionHeadline
import io.github.taosama.duomu.notification.measuredProgress
import io.github.taosama.duomu.notification.shortChoiceLabel
import io.github.taosama.duomu.sync.DecisionPhase
import io.github.taosama.duomu.sync.MAX_NATIVE_CHOICES
import io.github.taosama.duomu.sync.canDelegateToDuomu
import io.github.taosama.duomu.sync.canWriteReply
import io.github.taosama.duomu.sync.nativeChoices
import java.time.Instant

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun DecisionRow(
    item: PendingDecision,
    phase: DecisionPhase?,
    now: Instant,
    onRoute: (String) -> Unit,
    onAcknowledge: () -> Unit,
    onChoose: (String) -> Unit,
    onWrite: () -> Unit = {},
    onDelegate: () -> Unit = {},
    autoPickCancelling: Boolean = false,
    onCancelAutoPick: () -> Unit = {},
) {
    val route = Routes.decision(item.id)
    val title = decisionHeadline(item.summary, item.taskTitle, item.task)
        .ifBlank { stringResource(R.string.home_decision_source) }
    val summary = item.summary.ifBlank { stringResource(R.string.companion_attention_fallback) }
    val options = item.nativeChoices
    val phaseLabel = when (phase) {
        DecisionPhase.CHECKING -> stringResource(R.string.home_checking)
        DecisionPhase.SUBMITTING -> stringResource(R.string.home_submitting)
        null -> null
    }
    Column(Modifier.fillMaxWidth().padding(horizontal = 14.dp, vertical = 9.dp)) {
        val source = stringResource(
            if (item.canAcknowledge) R.string.companion_attention_fallback else R.string.home_decision_source,
        )
        AttentionMetadata(source, item.at, now)
        Row(
            Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            DashboardRowLink(title, summary, route, onRoute, Modifier.weight(1f), chevron = !item.canAcknowledge)
            if (item.canAcknowledge && route != null) {
                CompanionButton(
                    phaseLabel ?: stringResource(R.string.home_acknowledge),
                    onAcknowledge,
                    modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                    enabled = phase == null,
                )
            }
        }
        if (options.isNotEmpty() && route != null) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(2.dp),
            ) {
                if (phaseLabel != null) {
                    CompanionButton(
                        phaseLabel, {},
                        modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                        enabled = false,
                    )
                } else {
                    options.forEachIndexed { index, option ->
                        CompanionButton(
                            shortChoiceLabel(option) ?: option,
                            { onChoose(option) },
                            primary = index == 0,
                        )
                    }
                    if (options.size == MAX_NATIVE_CHOICES && item.canWriteReply && item.canDelegateToDuomu) {
                        Row(
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            WriteReplyButton(onWrite)
                            DelegateCollieButton(onDelegate)
                        }
                    } else {
                        if (item.canWriteReply) {
                            WriteReplyButton(onWrite)
                        }
                        if (item.canDelegateToDuomu) {
                            DelegateCollieButton(onDelegate)
                        }
                    }
                }
            }
            if (item.autoPick != null) {
                AutoPickCountdownLine(
                    item = item,
                    cancelling = autoPickCancelling || phase != null,
                    onCancel = onCancelAutoPick,
                )
            }
        }
    }
}

@Composable
private fun WriteReplyButton(onClick: () -> Unit) {
    val colors = duomuColors
    val dashBorderColor = colors.line2
    Box(
        Modifier.defaultMinSize(minWidth = 48.dp, minHeight = 48.dp)
            .clip(CompanionControlShape)
            .clickable(role = Role.Button, onClick = onClick)
            .padding(vertical = 5.dp),
        contentAlignment = Alignment.Center,
    ) {
        Row(
            Modifier.clip(CompanionControlShape)
                .drawBehind {
                    val strokeWidth = 1.dp.toPx()
                    val radius = 8.dp.toPx()
                    drawRoundRect(
                        color = dashBorderColor,
                        topLeft = Offset(strokeWidth / 2f, strokeWidth / 2f),
                        size = Size(size.width - strokeWidth, size.height - strokeWidth),
                        cornerRadius = CornerRadius(radius, radius),
                        style = Stroke(
                            width = strokeWidth,
                            pathEffect = PathEffect.dashPathEffect(floatArrayOf(4.dp.toPx(), 3.dp.toPx()), 0f),
                        ),
                    )
                }
                .padding(horizontal = 12.dp, vertical = 7.dp),
            horizontalArrangement = Arrangement.spacedBy(5.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            HomeIcon(R.drawable.ic_opt_write, null, 14, color = colors.fg3)
            Text(
                stringResource(R.string.home_reply_write),
                style = MaterialTheme.typography.labelLarge,
                color = colors.fg3,
            )
        }
    }
}

@Composable
private fun DelegateCollieButton(onClick: () -> Unit) {
    val colors = duomuColors
    Box(
        Modifier.defaultMinSize(minWidth = 48.dp, minHeight = 48.dp)
            .clip(CompanionControlShape)
            .clickable(role = Role.Button, onClick = onClick)
            .padding(vertical = 5.dp),
        contentAlignment = Alignment.Center,
    ) {
        Row(
            Modifier.clip(CompanionControlShape)
                .padding(horizontal = 8.dp, vertical = 7.dp),
            horizontalArrangement = Arrangement.spacedBy(5.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            HomeIcon(R.drawable.ic_delegate_paw, null, 14, color = colors.fg3.copy(alpha = 0.84f))
            Text(
                stringResource(R.string.home_delegate_collie),
                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Normal),
                color = colors.fg3,
            )
        }
    }
}

@Composable
internal fun SessionRow(item: BlockedPane, now: Instant, onRoute: (String) -> Unit) {
    val route = Routes.paneDecision(item.id)
    val source = if (item.machineName.isBlank()) stringResource(R.string.home_session_source)
        else stringResource(R.string.home_session_computer, item.machineName)
    Column(
        Modifier.fillMaxWidth().clickableRoute(route, onRoute).padding(horizontal = 14.dp, vertical = 9.dp),
    ) {
        AttentionMetadata(source, item.at, now)
        Row(
            Modifier.heightIn(min = 38.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            DashboardRowText(
                item.displayTitle.ifBlank { stringResource(R.string.home_session_source) },
                item.summary.ifBlank { stringResource(R.string.companion_attention_fallback) },
                Modifier.weight(1f),
            )
            if (route != null) DisclosureChevron()
        }
    }
}

@Composable
private fun AttentionMetadata(source: String, time: Instant?, now: Instant) {
    val colors = duomuColors
    val typography = MaterialTheme.typography
    Row(
        Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(
            source,
            modifier = Modifier.weight(1f),
            color = colors.fg3,
            style = typography.labelMedium,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        if (time != null) {
            Text(
                relativeTime(time, now),
                color = colors.fg3,
                style = typography.bodySmall.copy(fontFeatureSettings = "tnum"),
                maxLines = 1,
            )
        }
    }
}

@Composable
internal fun LeaderRow(item: LeaderItem, onRoute: (String) -> Unit) {
    val colors = duomuColors
    val progress = measuredProgress(item)
    val route = Routes.entry(item.card) ?: Routes.pane(item.pane) ?: Routes.home()
    val title = item.title.ifBlank { stringResource(R.string.home_workflow) }
    Row(
        Modifier.fillMaxWidth().heightIn(min = 48.dp).clickable(role = Role.Button) { onRoute(route) }
            .padding(horizontal = 14.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(5.dp)) {
            if (progress == null) {
                DashboardRowText(title, item.note)
            } else {
                Row(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    RowTitle(title, Modifier.weight(1f))
                    Text(
                        stringResource(
                            if (progress.unit == ProgressUnit.WorkItems) R.string.home_work_items
                            else R.string.home_child_sessions,
                            progress.completed, progress.total,
                        ),
                        style = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum"),
                        color = colors.fg3,
                    )
                }
                val fraction = progress.completed.toFloat() / progress.total
                Box(
                    Modifier.fillMaxWidth().height(3.dp).clip(CircleShape).background(colors.line2)
                        .progressSemantics(fraction),
                ) {
                    Box(Modifier.fillMaxWidth(fraction).fillMaxHeight().background(colors.info))
                }
            }
        }
        DisclosureChevron()
    }
}

@Composable
internal fun TaskDashboardRow(item: TaskItem, pendingDecision: String?, onRoute: (String) -> Unit) {
    val colors = duomuColors
    val route = pendingDecision?.let(Routes::decision) ?: Routes.task(item.path)
    val delivery = Routes.deliveryFor(item)
    Row(
        Modifier.fillMaxWidth().clickableRoute(route.takeIf { delivery == null }, onRoute)
            .padding(horizontal = 14.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Column(
            Modifier.weight(1f).heightIn(min = 54.dp)
                .clickableRoute(route.takeIf { delivery != null }, onRoute)
                .padding(vertical = 7.dp),
            verticalArrangement = Arrangement.Center,
        ) {
            RowTitle(item.title)
            val status = stringResource(
                when (item.status) {
                    "wait" -> R.string.companion_task_wait
                    "work" -> R.string.companion_task_work
                    "ship" -> R.string.companion_task_ship
                    "review" -> R.string.companion_task_review
                    "offline" -> R.string.companion_task_offline
                    "stalled" -> R.string.companion_task_stalled
                    else -> R.string.companion_task_idle
                },
            )
            val copy = if (item.summary.isBlank()) status
                else stringResource(R.string.home_working_summary, status, item.summary)
            Text(
                buildAnnotatedString {
                    append(copy)
                    val start = copy.indexOf(status)
                    val tone = when (item.status) {
                        "work" -> colors.info
                        "wait", "offline", "stalled" -> colors.attn
                        else -> colors.fg3
                    }
                    if (start >= 0) addStyle(SpanStyle(color = tone), start, start + status.length)
                },
                color = colors.fg3,
                style = MaterialTheme.typography.bodySmall,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
        if (delivery != null) {
            Row(
                Modifier.heightIn(min = 48.dp).clickable(role = Role.Button) { onRoute(delivery) },
                horizontalArrangement = Arrangement.spacedBy(4.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    stringResource(R.string.companion_delivery),
                    style = MaterialTheme.typography.labelLarge,
                    color = colors.fg2,
                )
                DisclosureChevron()
            }
        } else if (route != null) {
            DisclosureChevron()
        }
    }
}

@Composable
internal fun CompletedTaskRow(title: String, route: String?, onRoute: (String) -> Unit) {
    DashboardRowLink(
        title, "", route, onRoute,
        modifier = Modifier.fillMaxWidth(),
        chevron = true,
        contentInset = 14,
    )
}

@Composable
private fun DashboardRowLink(
    title: String,
    summary: String,
    route: String?,
    onRoute: (String) -> Unit,
    modifier: Modifier,
    chevron: Boolean,
    contentInset: Int = 0,
) {
    Row(
        modifier.heightIn(min = 46.dp).clickableRoute(route, onRoute).padding(horizontal = contentInset.dp),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        DashboardRowText(title, summary, Modifier.weight(1f).padding(vertical = 2.dp))
        if (chevron && route != null) DisclosureChevron()
    }
}

@Composable
private fun DashboardRowText(title: String, summary: String, modifier: Modifier = Modifier) {
    Column(modifier, verticalArrangement = Arrangement.spacedBy(1.dp)) {
        RowTitle(title)
        if (summary.isNotBlank()) {
            Text(
                summary,
                style = MaterialTheme.typography.bodySmall,
                color = duomuColors.fg3,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

@Composable
private fun RowTitle(title: String, modifier: Modifier = Modifier) {
    Text(
        title,
        modifier,
        style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Medium),
        maxLines = 2,
        overflow = TextOverflow.Ellipsis,
    )
}

private fun Modifier.clickableRoute(route: String?, onRoute: (String) -> Unit): Modifier =
    if (route == null) this else clickable(role = Role.Button) { onRoute(route) }
