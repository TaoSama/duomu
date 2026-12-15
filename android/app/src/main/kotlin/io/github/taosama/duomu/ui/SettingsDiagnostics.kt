package io.github.taosama.duomu.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LifecycleEventEffect
import io.github.taosama.duomu.R
import io.github.taosama.duomu.diagnostics.PhoneReadiness
import io.github.taosama.duomu.diagnostics.PhoneSettingsPage
import io.github.taosama.duomu.diagnostics.phoneReadiness
import io.github.taosama.duomu.notification.NotificationPermissionStatus
import io.github.taosama.duomu.notification.NotificationSettings
import io.github.taosama.duomu.sync.CompanionRuntime
import io.github.taosama.duomu.sync.CompanionState

@Composable
internal fun rememberPhoneReadiness(permissions: NotificationPermissionStatus?): PhoneReadiness? {
    val context = LocalContext.current
    var revision by remember { mutableIntStateOf(0) }
    LifecycleEventEffect(Lifecycle.Event.ON_RESUME) { revision++ }
    val readiness by produceState<PhoneReadiness?>(null, context, permissions, revision) {
        value = permissions?.let { phoneReadiness(context, it) }
    }
    return readiness.takeIf { permissions != null }
}

@Composable
internal fun SettingsDiagnostics(
    report: PhoneReadiness?,
    runtime: CompanionRuntime,
    state: CompanionState,
    settings: NotificationSettings,
    initiallyExpanded: Boolean,
    open: (PhoneSettingsPage) -> Unit,
) {
    var expandedOverride by rememberSaveable(initiallyExpanded) { mutableStateOf<Boolean?>(null) }
    val hasIssues = report?.hasSelfCheckIssues(
        settings.remindersEnabled,
        settings.keepAliveEnabled,
        settings.liveEnabled,
    ) == true
    val expanded = expandedOverride ?: (hasIssues || initiallyExpanded)
    val status = when {
        report == null -> R.string.companion_diagnostics_checking
        hasIssues -> R.string.companion_diagnostics_attention
        else -> R.string.companion_diagnostics_normal
    }
    val expansion = stringResource(
        if (expanded) R.string.companion_diagnostics_expanded else R.string.companion_diagnostics_collapsed,
    )
    val rightToLeft = LocalLayoutDirection.current == LayoutDirection.Rtl
    CompanionCard {
        Column {
            val header = if (hasIssues) Modifier.background(duomuColors.attnSoft) else Modifier
            Row(
                header.fillMaxWidth().heightIn(min = 48.dp)
                    .clickable(
                        role = Role.Button,
                        onClickLabel = stringResource(
                            if (expanded) R.string.companion_diagnostics_collapse
                            else R.string.companion_diagnostics_expand,
                        ),
                    ) { expandedOverride = !expanded }
                    .semantics { stateDescription = expansion }
                    .padding(horizontal = 14.dp, vertical = 6.dp),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    stringResource(R.string.companion_diagnostics_heading, stringResource(status)),
                    Modifier.weight(1f),
                    style = MaterialTheme.typography.titleSmall,
                    color = if (hasIssues) duomuColors.attn else duomuColors.fg,
                )
                val rotation = if (expanded == rightToLeft) 90f else -90f
                Box(Modifier.rotate(rotation)) { DisclosureChevron() }
            }
            if (expanded && report != null) {
                PhoneDiagnosticRows(report, runtime, state, settings, open)
            }
        }
    }
}
