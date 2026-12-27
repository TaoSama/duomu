package io.github.taosama.duomu.ui

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.key
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.data.formatAutoPickRemaining
import java.time.Duration

/**
 * Hub-authoritative countdown line under a decision's options. The client only renders the
 * server deadline; reaching zero never submits anything locally, it switches to the waiting state
 * and keeps every option actionable.
 */
@Composable
internal fun AutoPickCountdownLine(
    item: PendingDecision,
    cancelling: Boolean,
    onCancel: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val autoPick = item.autoPick ?: return
    val now = rememberHomeClock(1_000L)
    val remaining = Duration.between(now, autoPick.deadline)
    val waiting = remaining <= Duration.ZERO
    val colors = duomuColors
    Row(
        modifier = modifier.fillMaxWidth().padding(top = 6.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(5.dp),
    ) {
        HomeIcon(R.drawable.ic_home_timer, null, 14, color = if (waiting) colors.fg3 else colors.info)
        val time = formatAutoPickRemaining(remaining)
        key(waiting) {
            Text(
                stringResource(if (waiting) R.string.auto_pick_waiting_hub else R.string.auto_pick_remaining, time),
                color = if (waiting) colors.fg3 else colors.fg2,
                style = MaterialTheme.typography.labelMedium.copy(fontFeatureSettings = "tnum"),
                modifier = if (waiting) Modifier.semantics { liveRegion = LiveRegionMode.Polite } else Modifier,
            )
        }
        if (!waiting) {
            Spacer(Modifier.weight(1f))
            Text(
                stringResource(R.string.auto_pick_cancel),
                color = if (cancelling) colors.fg4 else colors.info,
                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Medium),
                modifier = Modifier
                    .defaultMinSize(minHeight = 44.dp)
                    .clickable(
                        enabled = !cancelling,
                        role = Role.Button,
                        onClick = onCancel,
                    )
                    .padding(horizontal = 6.dp, vertical = 6.dp),
            )
        }
    }
}
