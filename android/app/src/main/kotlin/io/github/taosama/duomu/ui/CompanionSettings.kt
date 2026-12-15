package io.github.taosama.duomu.ui

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import androidx.activity.compose.LocalActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.RadioButton
import androidx.compose.material3.RadioButtonDefaults
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import androidx.core.app.ActivityCompat
import androidx.core.content.ContextCompat
import io.github.taosama.duomu.R
import io.github.taosama.duomu.diagnostics.PhoneReadiness
import io.github.taosama.duomu.diagnostics.PhoneRom
import io.github.taosama.duomu.diagnostics.PhoneSettingsPage
import io.github.taosama.duomu.diagnostics.openPhoneSettings
import io.github.taosama.duomu.notification.LiveNotifications
import io.github.taosama.duomu.notification.NotificationPermissionStatus
import io.github.taosama.duomu.notification.NotificationSettings
import io.github.taosama.duomu.sync.CompanionRuntime
import io.github.taosama.duomu.sync.CompanionState
import io.github.taosama.duomu.sync.SyncStatus
import io.github.taosama.duomu.update.AppUpdateController
import kotlin.math.abs

private const val DIAGNOSTICS_SECTION_INDEX = 5

@Composable
internal fun CompanionSettings(
    runtime: CompanionRuntime,
    updates: AppUpdateController,
    state: CompanionState,
    permissions: NotificationPermissionStatus,
    readiness: PhoneReadiness?,
    notificationSettings: NotificationSettings,
    openIntent: (Intent) -> Unit,
    showMessage: (Int) -> Unit,
    onPermissionChange: () -> Unit,
    onBack: () -> Unit,
    showDiagnostics: Boolean = false,
) {
    val context = LocalContext.current
    val notifications = runtime.notifications
    val openSystemPage: (PhoneSettingsPage) -> Unit = { page ->
        if (!openPhoneSettings(context, page, readiness?.rom ?: PhoneRom.ANDROID)) {
            showMessage(R.string.companion_no_activity)
        }
    }
    val listState = rememberLazyListState()
    LaunchedEffect(showDiagnostics) {
        if (showDiagnostics) listState.scrollToItem(DIAGNOSTICS_SECTION_INDEX)
    }
    var showUnpair by rememberSaveable { mutableStateOf(false) }
    if (showUnpair) UnpairDialog(runtime::unpair) { showUnpair = false }

    Column(Modifier.fillMaxWidth()) {
        SettingsTopBar(onBack)
        LazyColumn(
            Modifier.fillMaxWidth().weight(1f),
            state = listState,
            contentPadding = PaddingValues(horizontal = PagePadding, vertical = 14.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            item("notifications") {
                NotificationSection(
                    permissions = permissions,
                    notifications = notifications,
                    liveEnabled = notificationSettings.liveEnabled,
                    liveRunningEnabled = notificationSettings.liveRunningEnabled,
                    openSystemNotifications = { openSystemPage(PhoneSettingsPage.NOTIFICATIONS) },
                    onPermissionChange = {
                        onPermissionChange()
                        runtime.refreshSurfaces()
                    },
                )
            }
            item("reminders") {
                ReminderSection(notificationSettings.remindersEnabled, notifications::setRemindersEnabled)
            }
            item("keepalive") {
                KeepAliveSection(
                    enabled = notificationSettings.keepAliveEnabled,
                    onChanged = notifications::setKeepAliveEnabled,
                    rom = readiness?.rom ?: PhoneRom.ANDROID,
                    onOpenAutostart = { openSystemPage(PhoneSettingsPage.AUTOSTART) },
                )
            }
            item("widgets") { SettingsWidgets(openIntent, showMessage) }
            item("connection") {
                PairingInformation(state, onUnpair = { showUnpair = true })
            }
            item("diagnostics") {
                SettingsDiagnostics(
                    readiness,
                    runtime,
                    state,
                    notificationSettings,
                    showDiagnostics,
                    openSystemPage,
                )
            }
            item("version_update") {
                SettingsUpdateSection(updates, openIntent)
            }
        }
    }
}

@Composable
private fun SettingsTopBar(onBack: () -> Unit) {
    val backLabel = stringResource(R.string.companion_settings_back)
    val iconColor = duomuColors.fg2
    val rtl = LocalLayoutDirection.current == LayoutDirection.Rtl
    Row(
        Modifier.fillMaxWidth().heightIn(min = 53.dp).padding(horizontal = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        IconButton(
            onClick = onBack,
            modifier = Modifier.size(48.dp).semantics { contentDescription = backLabel },
        ) {
            Canvas(Modifier.size(18.dp)) {
                val tip = Offset(size.width * (if (rtl) 0.82f else 0.18f), center.y)
                val shaftEnd = Offset(size.width - tip.x, center.y)
                val arm = (shaftEnd.x - tip.x) / 2f
                val stroke = 1.6.dp.toPx()
                drawLine(iconColor, tip, shaftEnd, stroke, StrokeCap.Round)
                drawLine(iconColor, tip, Offset(tip.x + arm, tip.y - abs(arm)), stroke, StrokeCap.Round)
                drawLine(iconColor, tip, Offset(tip.x + arm, tip.y + abs(arm)), stroke, StrokeCap.Round)
            }
        }
        Text(
            stringResource(R.string.companion_settings),
            Modifier.semantics { heading() },
            style = MaterialTheme.typography.titleMedium,
        )
    }
    CompanionDivider()
}

@Composable
private fun NotificationSection(
    permissions: NotificationPermissionStatus,
    notifications: LiveNotifications,
    liveEnabled: Boolean,
    liveRunningEnabled: Boolean,
    openSystemNotifications: () -> Unit,
    onPermissionChange: () -> Unit,
) {
    val context = LocalContext.current
    val activity = LocalActivity.current
    val colors = duomuColors
    val permission = Manifest.permission.POST_NOTIFICATIONS
    var requestedPermission by rememberSaveable { mutableStateOf(false) }
    val permissionRequest = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) {
        onPermissionChange()
    }
    SettingsSection(R.string.companion_notifications) {
        Row(
            Modifier.fillMaxWidth().padding(end = 10.dp),
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Row(
                Modifier.weight(1f).heightIn(min = 48.dp)
                    .clickable(role = Role.Button, onClick = openSystemNotifications)
                    .padding(start = 14.dp, end = 4.dp, top = 6.dp, bottom = 6.dp),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    stringResource(R.string.companion_notification_permission),
                    Modifier.weight(1f),
                    style = MaterialTheme.typography.bodyMedium,
                )
                SettingsPill(
                    stringResource(
                        if (permissions.notificationsEnabled) R.string.companion_settings_on
                        else R.string.companion_settings_off,
                    ),
                    if (permissions.notificationsEnabled) colors.ok else colors.attn,
                )
                DisclosureChevron()
            }
            if (!permissions.notificationsEnabled) {
                CompanionButton(
                    text = stringResource(R.string.companion_allow_notification),
                    onClick = {
                        val alreadyGranted =
                            ContextCompat.checkSelfPermission(context, permission) == PackageManager.PERMISSION_GRANTED
                        val cannotAskAgain = requestedPermission && activity != null &&
                            !ActivityCompat.shouldShowRequestPermissionRationale(activity, permission)
                        if (alreadyGranted || cannotAskAgain) {
                            openSystemNotifications()
                        } else {
                            requestedPermission = true
                            permissionRequest.launch(permission)
                        }
                    },
                    primary = true,
                )
            }
        }
        CompanionDivider()
        Row(
            Modifier.fillMaxWidth().heightIn(min = 48.dp).padding(start = 14.dp, end = 8.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            SettingsText(
                stringResource(R.string.companion_live_switch),
                stringResource(R.string.companion_live_summary),
                Modifier.weight(1f).padding(vertical = 6.dp),
            )
            val toggleLabel = stringResource(R.string.companion_live_switch)
            CompanionSwitch(
                liveEnabled,
                notifications::setLiveEnabled,
                Modifier.semantics { contentDescription = toggleLabel },
            )
        }
        CompanionDivider()
        Row(
            Modifier.fillMaxWidth().heightIn(min = 48.dp).padding(start = 14.dp, end = 8.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            SettingsText(
                stringResource(R.string.companion_live_running_switch),
                stringResource(R.string.companion_live_running_summary),
                Modifier.weight(1f).padding(vertical = 6.dp).alpha(if (liveEnabled) 1f else 0.65f),
            )
            val runningToggleLabel = stringResource(R.string.companion_live_running_switch)
            CompanionSwitch(
                checked = liveRunningEnabled,
                onCheckedChange = notifications::setLiveRunningEnabled,
                modifier = Modifier.semantics { contentDescription = runningToggleLabel },
                enabled = liveEnabled,
            )
        }
    }
}

@Composable
private fun KeepAliveSection(
    enabled: Boolean,
    onChanged: (Boolean) -> Unit,
    rom: PhoneRom,
    onOpenAutostart: () -> Unit,
) {
    SettingsSection(R.string.companion_keepalive_section) {
        Row(
            Modifier.fillMaxWidth().heightIn(min = 48.dp).padding(start = 14.dp, end = 8.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            SettingsText(
                stringResource(R.string.companion_keepalive_switch),
                stringResource(R.string.companion_keepalive_summary),
                Modifier.weight(1f).padding(vertical = 6.dp),
            )
            val toggleLabel = stringResource(R.string.companion_keepalive_switch)
            CompanionSwitch(
                enabled,
                onChanged,
                Modifier.semantics { contentDescription = toggleLabel },
            )
        }
        CompanionDivider()
        SettingsActionRow(
            title = stringResource(R.string.companion_diagnostics_autostart),
            detail = stringResource(R.string.companion_diagnostics_autostart_help, stringResource(rom.label())),
        ) { onOpenAutostart() }
    }
}

@Composable
private fun ReminderSection(enabled: Boolean, onChange: (Boolean) -> Unit) {
    SettingsSection(R.string.companion_reminder_mode) {
        Column(Modifier.selectableGroup()) {
            ReminderOption(
                selected = !enabled,
                title = stringResource(R.string.companion_reminder_web),
                detail = stringResource(R.string.companion_reminder_web_help),
                onSelect = { onChange(false) },
            )
            CompanionDivider()
            ReminderOption(
                selected = enabled,
                title = stringResource(R.string.companion_reminder_local),
                detail = stringResource(R.string.companion_reminder_local_help),
                onSelect = { onChange(true) },
            )
        }
    }
}

@Composable
private fun ReminderOption(selected: Boolean, title: String, detail: String, onSelect: () -> Unit) {
    Row(
        Modifier.fillMaxWidth().heightIn(min = 48.dp)
            .selectable(selected = selected, onClick = onSelect, role = Role.RadioButton)
            .padding(horizontal = 14.dp, vertical = 7.dp),
        horizontalArrangement = Arrangement.spacedBy(10.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        RadioButton(
            selected = selected,
            onClick = null,
            modifier = Modifier.size(17.dp),
            colors = RadioButtonDefaults.colors(
                selectedColor = duomuColors.accent,
                unselectedColor = duomuColors.fg4,
            ),
        )
        SettingsText(title, detail, Modifier.weight(1f))
    }
}

@Composable
private fun PairingInformation(state: CompanionState, onUnpair: () -> Unit) {
    val now = rememberHomeClock()
    val colors = duomuColors
    val (label, tone) = when {
        state.busy || state.status == SyncStatus.CONNECTING -> R.string.companion_settings_syncing to colors.info
        state.status == SyncStatus.SYNCED -> R.string.companion_settings_connected to colors.ok
        else -> R.string.companion_offline to colors.attn
    }
    CompanionCard {
        Row(
            Modifier.fillMaxWidth().padding(horizontal = 14.dp, vertical = 8.dp),
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(3.dp)) {
                Row(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        stringResource(R.string.companion_settings_connection),
                        Modifier.semantics { heading() },
                        style = MaterialTheme.typography.titleSmall,
                    )
                    SettingsPill(stringResource(label), tone)
                }
                Text(
                    state.origin.orEmpty(),
                    style = MaterialTheme.typography.bodySmall.copy(fontFamily = FontFamily.Monospace),
                )
                SettingsDetail(
                    state.lastSyncAt?.let { stringResource(R.string.companion_sync_time, relativeTime(it, now)) }
                        ?: stringResource(R.string.companion_sync_none),
                )
            }
            CompanionButton(
                text = stringResource(R.string.companion_unpair),
                onClick = onUnpair,
                enabled = !state.busy,
                destructive = true,
            )
        }
    }
}

@Composable
internal fun SettingsPill(label: String, tone: Color) {
    Row(
        Modifier.background(tone.copy(alpha = 0.11f), CircleShape).padding(horizontal = 7.dp, vertical = 2.dp),
        horizontalArrangement = Arrangement.spacedBy(4.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(Modifier.size(5.dp).background(tone, CircleShape))
        Text(label, color = tone, style = MaterialTheme.typography.labelSmall)
    }
}
