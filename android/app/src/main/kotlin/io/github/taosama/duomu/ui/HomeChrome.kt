package io.github.taosama.duomu.ui

import androidx.annotation.DrawableRes
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.VerticalDivider
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.produceState
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.compositeOver
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.enabledTimerCount
import io.github.taosama.duomu.data.onlineComputerCount
import io.github.taosama.duomu.data.unreadCount
import io.github.taosama.duomu.sync.CompanionState
import io.github.taosama.duomu.sync.SyncStatus
import kotlinx.coroutines.delay
import java.time.Duration
import java.time.Instant

@Composable
internal fun rememberHomeClock(intervalMillis: Long = 15_000L): Instant {
    val lifecycle = LocalLifecycleOwner.current.lifecycle
    val now by produceState(Instant.now(), lifecycle, intervalMillis) {
        lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (true) {
                value = Instant.now()
                delay(intervalMillis)
            }
        }
    }
    return now
}

@Composable
internal fun relativeTime(at: Instant, now: Instant): String {
    val age = Duration.between(at, now)
    return when {
        age.toMinutes() < 1 -> stringResource(R.string.home_sync_just_now)
        age.toHours() < 1 -> stringResource(R.string.home_time_minutes, age.toMinutes())
        age.toDays() < 1 -> stringResource(R.string.home_time_hours, age.toHours())
        else -> stringResource(R.string.home_time_days, age.toDays())
    }
}

@Composable
internal fun HomeHeader(
    state: CompanionState,
    now: Instant,
    syncing: Boolean,
    onSync: () -> Unit,
    onOpenWeb: () -> Unit,
    onSettings: () -> Unit,
) {
    BoxWithConstraints(Modifier.fillMaxWidth()) {
        val compactOpenButton = maxWidth <= 365.dp && LocalDensity.current.fontScale >= 1.25f
        Row(
            Modifier.fillMaxWidth().heightIn(min = 52.dp).padding(
                start = if (compactOpenButton) 16.dp else 20.dp,
                end = if (compactOpenButton) 6.dp else 10.dp,
            ),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Row(
                Modifier.weight(1f),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                CollieMark(Modifier.size(25.dp))
                Text(
                    stringResource(R.string.home_brand),
                    style = MaterialTheme.typography.titleLarge.copy(fontWeight = FontWeight.Medium),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            SyncPill(state, now, syncing, onSync)
            HomeOpenCollieButton(onClick = onOpenWeb, iconOnly = compactOpenButton)
            IconButton(onClick = onSettings) {
                HomeIcon(R.drawable.ic_settings_gear, stringResource(R.string.companion_settings), 19)
            }
        }
    }
    if (syncing) {
        val colors = duomuColors
        val position by rememberInfiniteTransition(label = "sync").animateFloat(
            initialValue = 0f,
            targetValue = 1f,
            animationSpec = infiniteRepeatable(tween(900), RepeatMode.Reverse),
            label = "sync position",
        )
        Canvas(Modifier.fillMaxWidth().height(1.dp).background(colors.line)) {
            val segment = size.width * 0.28f
            drawRect(colors.info, Offset((size.width - segment) * position, 0f), Size(segment, size.height))
        }
    } else {
        CompanionDivider()
    }
}

internal enum class SyncPillTone { OK, INFO, ATTN, MUTED }

internal fun syncPillTone(
    status: SyncStatus,
    lastSyncAt: Instant?,
    now: Instant,
    syncing: Boolean,
): SyncPillTone = when {
    syncing -> SyncPillTone.INFO
    status == SyncStatus.OFFLINE -> SyncPillTone.ATTN
    status == SyncStatus.SYNCED && lastSyncAt != null && Duration.between(lastSyncAt, now).toMinutes() < 1 ->
        SyncPillTone.OK
    else -> SyncPillTone.MUTED
}

@Composable
internal fun HomeOpenCollieButton(onClick: () -> Unit, iconOnly: Boolean = false) {
    val colors = duomuColors
    val accessibilityLabel = stringResource(R.string.companion_open_web)
    Box(
        Modifier.defaultMinSize(minWidth = 48.dp, minHeight = 48.dp)
            .clip(CompanionControlShape)
            .clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = 2.dp)
            .semantics(mergeDescendants = true) { contentDescription = accessibilityLabel },
        contentAlignment = Alignment.Center,
    ) {
        Row(
            Modifier.heightIn(min = 24.dp)
                .clip(CompanionControlShape)
                .background(colors.info.copy(alpha = 0.11f).compositeOver(colors.bg))
                .padding(horizontal = 8.dp, vertical = 3.dp),
            horizontalArrangement = Arrangement.spacedBy(4.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            HomeIcon(R.drawable.ic_open_web, null, if (iconOnly) 14 else 12, color = colors.info)
            if (!iconOnly) {
                Text(
                    stringResource(R.string.ka_action_open_collie),
                    style = MaterialTheme.typography.labelMedium,
                    color = colors.info,
                    maxLines = 1,
                )
            }
        }
    }
}

@Composable
private fun SyncPill(state: CompanionState, now: Instant, syncing: Boolean, onSync: () -> Unit) {
    val colors = duomuColors
    val tint = when (syncPillTone(state.status, state.lastSyncAt, now, syncing)) {
        SyncPillTone.OK -> colors.ok
        SyncPillTone.INFO -> colors.info
        SyncPillTone.ATTN -> colors.attn
        SyncPillTone.MUTED -> colors.fg2
    }
    val text = when {
        syncing -> stringResource(R.string.home_syncing)
        state.status == SyncStatus.OFFLINE -> stringResource(R.string.companion_offline)
        state.lastSyncAt != null -> relativeTime(state.lastSyncAt, now)
        else -> stringResource(R.string.companion_sync_none)
    }
    val pulse = if (syncing) {
        val alpha by rememberInfiniteTransition(label = "pulse").animateFloat(
            initialValue = 1f,
            targetValue = 0.35f,
            animationSpec = infiniteRepeatable(tween(800), RepeatMode.Reverse),
            label = "pulse alpha",
        )
        alpha
    } else {
        1f
    }
    Box(
        Modifier.heightIn(min = 48.dp).clip(CompanionControlShape)
            .clickable(
                enabled = !syncing,
                onClickLabel = stringResource(R.string.companion_refresh),
                role = Role.Button,
                onClick = onSync,
            ).padding(horizontal = 4.dp)
            .semantics { liveRegion = LiveRegionMode.Polite },
        contentAlignment = Alignment.Center,
    ) {
        Row(
            Modifier.clip(CircleShape).background(tint.copy(alpha = 0.11f).compositeOver(colors.bg))
                .padding(horizontal = 8.dp, vertical = 3.dp),
            horizontalArrangement = Arrangement.spacedBy(5.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Box(Modifier.size(6.dp).alpha(pulse).background(tint, CircleShape))
            Text(text, style = MaterialTheme.typography.labelMedium, color = tint, maxLines = 1)
        }
    }
}

@Composable
internal fun HomeNotice(text: String, onDiagnostics: (() -> Unit)? = null) {
    val colors = duomuColors
    val action = onDiagnostics?.let {
        Modifier.heightIn(min = 48.dp).clickable(role = Role.Button, onClick = it)
    } ?: Modifier
    Row(
        Modifier.fillMaxWidth().clip(CompanionControlShape).background(colors.attnSoft)
            .then(action).padding(horizontal = 12.dp, vertical = 9.dp)
            .semantics { liveRegion = LiveRegionMode.Polite },
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        HomeIcon(R.drawable.ic_home_notice, null, 15, colors.attn)
        Text(text, Modifier.weight(1f), style = MaterialTheme.typography.bodySmall, color = colors.attn)
        if (onDiagnostics != null) DisclosureChevron()
    }
}

@Composable
internal fun HomeSummary(data: Dashboard, onRoute: (String) -> Unit) {
    val unknown = stringResource(R.string.home_count_unknown)
    CompanionCard {
        Row(Modifier.fillMaxWidth().height(IntrinsicSize.Min).padding(vertical = 4.dp)) {
            SummaryCell(
                stringResource(R.string.companion_inbox),
                if (data.inboxFetchedAt != null) stringResource(R.string.home_unread, data.unreadCount) else unknown,
                R.drawable.ic_home_inbox,
                Modifier.weight(1f),
                detailColor = if (data.unreadCount > 0) duomuColors.info else duomuColors.fg3,
            ) { onRoute(Routes.inbox()) }
            SummarySeparator()
            SummaryCell(
                stringResource(R.string.home_computers),
                if (data.stateFetchedAt != null) {
                    stringResource(R.string.home_online, data.onlineComputerCount, data.nodes.size)
                } else {
                    unknown
                },
                R.drawable.ic_home_computer,
                Modifier.weight(1f),
            ) { onRoute(Routes.devices()) }
            SummarySeparator()
            SummaryCell(
                stringResource(R.string.home_timers),
                if (data.timersFetchedAt != null) stringResource(R.string.home_number, data.enabledTimerCount) else unknown,
                R.drawable.ic_home_timer,
                Modifier.weight(1f),
            ) { onRoute(Routes.timers()) }
        }
    }
}

@Composable
private fun SummarySeparator() {
    VerticalDivider(Modifier.fillMaxHeight(), color = duomuColors.line, thickness = 1.dp)
}

@Composable
private fun SummaryCell(
    title: String,
    detail: String,
    @DrawableRes icon: Int,
    modifier: Modifier,
    detailColor: Color = duomuColors.fg3,
    onClick: () -> Unit,
) {
    Column(
        modifier.fillMaxHeight().heightIn(min = 58.dp).clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = 10.dp, vertical = 6.dp),
        verticalArrangement = Arrangement.Center,
    ) {
        Row(horizontalArrangement = Arrangement.spacedBy(4.dp), verticalAlignment = Alignment.CenterVertically) {
            HomeIcon(icon, null, 15)
            Text(title, style = MaterialTheme.typography.labelLarge, maxLines = 2, overflow = TextOverflow.Ellipsis)
        }
        Text(
            detail,
            style = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum"),
            color = detailColor,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
internal fun HomeIcon(@DrawableRes icon: Int, description: String?, size: Int, color: Color = duomuColors.fg3) {
    Icon(painterResource(icon), contentDescription = description, Modifier.size(size.dp), tint = color)
}

@Composable
internal fun HomePullLabel(release: Boolean, modifier: Modifier = Modifier) {
    Text(
        stringResource(if (release) R.string.home_pull_release else R.string.home_pull),
        modifier = modifier.clip(CircleShape).background(duomuColors.bg3)
            .padding(horizontal = 10.dp, vertical = 5.dp),
        color = duomuColors.fg2,
        style = MaterialTheme.typography.labelMedium,
    )
}
