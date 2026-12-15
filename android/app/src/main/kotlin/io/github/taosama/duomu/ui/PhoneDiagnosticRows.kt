package io.github.taosama.duomu.ui

import android.app.NotificationManager
import android.app.usage.UsageStatsManager
import android.net.ConnectivityManager
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.produceState
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.repeatOnLifecycle
import io.github.taosama.duomu.R
import io.github.taosama.duomu.diagnostics.BackgroundExit
import io.github.taosama.duomu.diagnostics.DiagnosticChannel
import io.github.taosama.duomu.diagnostics.PhoneDetails
import io.github.taosama.duomu.diagnostics.PhoneReadiness
import io.github.taosama.duomu.diagnostics.PhoneRom
import io.github.taosama.duomu.diagnostics.PhoneSettingsPage
import io.github.taosama.duomu.diagnostics.phoneDetails
import io.github.taosama.duomu.notification.NotificationSettings
import io.github.taosama.duomu.sync.CompanionRuntime
import io.github.taosama.duomu.sync.CompanionState
import io.github.taosama.duomu.sync.ObservedNetwork
import io.github.taosama.duomu.sync.SyncStatus
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.time.Instant

@Composable
internal fun PhoneDiagnosticRows(
    report: PhoneReadiness,
    runtime: CompanionRuntime,
    state: CompanionState,
    settings: NotificationSettings,
    open: (PhoneSettingsPage) -> Unit,
) {
    val context = LocalContext.current.applicationContext
    val lifecycle = LocalLifecycleOwner.current.lifecycle
    val running by runtime.keepAliveRunning.collectAsStateWithLifecycle()
    val streamScope by runtime.hubStreamScope.collectAsStateWithLifecycle()
    val network by runtime.observedNetwork.collectAsStateWithLifecycle()
    val details by produceState<PhoneDetails?>(
        null, lifecycle, report, running, network, settings, state.lastSyncAt,
    ) {
        lifecycle.repeatOnLifecycle(Lifecycle.State.RESUMED) {
            value = withContext(Dispatchers.IO) {
                phoneDetails(
                    context,
                    report.rom,
                    supportsVivoLive = report.rom == PhoneRom.ORIGIN_OS && runtime.notifications.supportsVivoLive,
                )
            }
        }
    }

    DiagnosticRow(
        R.string.companion_notification_permission,
        toggleLabel(report.notifications.notificationsEnabled),
        warning = !report.notifications.notificationsEnabled,
        healthy = report.notifications.notificationsEnabled,
    ) { open(PhoneSettingsPage.NOTIFICATIONS) }
    details?.let {
        ChannelRow(R.string.companion_diagnostics_keepalive_channel, it.keepAlive, settings.keepAliveEnabled) {
            open(PhoneSettingsPage.KEEPALIVE_CHANNEL)
        }
        ChannelRow(R.string.companion_diagnostics_reminder_channel, it.reminder, settings.remindersEnabled) {
            open(PhoneSettingsPage.REMINDER_CHANNEL)
        }
    }
    val liveChannel = when (report.notifications.liveChannelVisible) {
        true -> DiagnosticChannel.ON
        false -> DiagnosticChannel.OFF
        null -> DiagnosticChannel.MISSING
    }
    ChannelRow(
        R.string.companion_diagnostics_live_channel,
        liveChannel,
        report.liveChannelNeedsAttention(settings.liveEnabled),
    ) { open(PhoneSettingsPage.LIVE_CHANNEL) }
    if (report.rom == PhoneRom.ORIGIN_OS && report.notifications.supportsVivoLive) {
        val superXChannel = when (report.notifications.superXChannelVisible) {
            true -> DiagnosticChannel.ON
            false -> DiagnosticChannel.OFF
            null -> DiagnosticChannel.MISSING
        }
        ChannelRow(
            R.string.companion_diagnostics_superx_channel,
            superXChannel,
            settings.liveEnabled,
        ) { open(PhoneSettingsPage.SUPERX_CHANNEL) }
    }

    val serviceStatus = when {
        running -> R.string.companion_diagnostics_running
        !settings.keepAliveEnabled -> R.string.companion_settings_off
        else -> R.string.companion_diagnostics_not_running
    }
    DiagnosticRow(R.string.companion_diagnostics_service, serviceStatus, healthy = running || !settings.keepAliveEnabled)
    details?.let {
        val posted = when (it.keepAlivePosted) {
            true -> R.string.companion_diagnostics_posted
            false -> R.string.companion_diagnostics_not_posted
            null -> R.string.companion_diagnostics_unknown
        }
        DiagnosticRow(
            R.string.companion_diagnostics_keepalive_post,
            posted,
            healthy = keepAlivePostedHealthy(it.keepAlivePosted, settings.keepAliveEnabled),
        )
    }
    val hubStatus = when {
        state.scopeKey != null && streamScope == state.scopeKey -> R.string.companion_settings_connected
        state.status == SyncStatus.OFFLINE -> R.string.companion_offline
        else -> R.string.companion_settings_syncing
    }
    val now = rememberHomeClock()
    DiagnosticRow(
        R.string.companion_diagnostics_hub,
        hubStatus,
        healthy = hubStatus == R.string.companion_settings_connected,
        detail = state.lastSyncAt?.let { stringResource(R.string.companion_sync_time, relativeTime(it, now)) }
            ?: stringResource(R.string.companion_sync_none),
    )
    DiagnosticRow(
        R.string.companion_diagnostics_battery,
        if (report.batteryUnrestricted) R.string.companion_diagnostics_battery_exempt
        else R.string.companion_diagnostics_battery_restricted,
        warning = !report.batteryUnrestricted,
        healthy = report.batteryUnrestricted,
    ) { open(PhoneSettingsPage.BATTERY) }
    DiagnosticRow(
        R.string.companion_diagnostics_background,
        if (report.backgroundRestricted) R.string.companion_diagnostics_background_restricted
        else R.string.companion_diagnostics_unrestricted,
        warning = report.backgroundRestricted,
        healthy = !report.backgroundRestricted,
    ) { open(PhoneSettingsPage.BACKGROUND_ACTIVITY) }
    details?.let {
        SystemDetailRows(it, network, now, open)
        NotificationDetailRows(it, report, settings.liveEnabled, open)
    }
    ManualRows(report.rom, open)
    DiagnosticRow(
        R.string.companion_diagnostics_exit,
        status = R.string.companion_diagnostics_attention.takeIf { report.previousExit.needsAttention },
        detail = stringResource(report.previousExit.label()),
        warning = report.previousExit.needsAttention,
    ) { open(PhoneSettingsPage.APP_DETAILS) }
}

@Composable
private fun SystemDetailRows(
    details: PhoneDetails,
    network: ObservedNetwork?,
    now: Instant,
    open: (PhoneSettingsPage) -> Unit,
) {
    DiagnosticRow(
        R.string.companion_diagnostics_power_saver,
        toggleLabel(details.powerSave),
        healthy = !details.powerSave,
    ) { open(PhoneSettingsPage.POWER_SAVER) }
    DiagnosticRow(R.string.companion_diagnostics_idle, toggleLabel(details.deviceIdle), healthy = !details.deviceIdle)
    DiagnosticRow(
        R.string.companion_diagnostics_standby,
        standbyBucketLabel(details.standbyBucket),
        detail = stringResource(R.string.companion_diagnostics_sample, relativeTime(details.sampledAt, now)),
        healthy = standbyBucketHealthy(details.standbyBucket),
    )
    val data = when (details.backgroundData) {
        ConnectivityManager.RESTRICT_BACKGROUND_STATUS_DISABLED -> R.string.companion_diagnostics_data_disabled
        ConnectivityManager.RESTRICT_BACKGROUND_STATUS_WHITELISTED -> R.string.companion_diagnostics_data_exempt
        ConnectivityManager.RESTRICT_BACKGROUND_STATUS_ENABLED -> R.string.companion_diagnostics_data_restricted
        else -> R.string.companion_diagnostics_unknown
    }
    DiagnosticRow(
        R.string.companion_diagnostics_data,
        data,
        healthy = backgroundDataHealthy(details.backgroundData),
    ) { open(PhoneSettingsPage.BACKGROUND_DATA) }
    val networkStatus = when (network) {
        ObservedNetwork.ABSENT -> R.string.companion_diagnostics_network_absent
        ObservedNetwork.BLOCKED -> R.string.companion_diagnostics_network_blocked
        ObservedNetwork.UNVALIDATED -> R.string.companion_diagnostics_network_unvalidated
        ObservedNetwork.VALIDATED -> R.string.companion_diagnostics_network_validated
        null -> R.string.companion_diagnostics_unknown
    }
    val metered = when (details.metered) {
        true -> stringResource(R.string.companion_diagnostics_metered)
        false -> stringResource(R.string.companion_diagnostics_unmetered)
        null -> ""
    }
    DiagnosticRow(
        R.string.companion_diagnostics_network,
        networkStatus,
        metered,
        healthy = network == ObservedNetwork.VALIDATED,
    )
    val dnd = when (details.interruptionFilter) {
        NotificationManager.INTERRUPTION_FILTER_ALL -> R.string.companion_settings_off
        NotificationManager.INTERRUPTION_FILTER_PRIORITY, NotificationManager.INTERRUPTION_FILTER_NONE,
        NotificationManager.INTERRUPTION_FILTER_ALARMS -> R.string.companion_settings_on
        else -> R.string.companion_diagnostics_unknown
    }
    DiagnosticRow(
        R.string.companion_diagnostics_dnd,
        dnd,
        healthy = details.interruptionFilter == NotificationManager.INTERRUPTION_FILTER_ALL,
    ) { open(PhoneSettingsPage.DND) }
}

@Composable
private fun NotificationDetailRows(
    details: PhoneDetails,
    report: PhoneReadiness,
    liveEnabled: Boolean,
    open: (PhoneSettingsPage) -> Unit,
) {
    val rom = report.rom
    val promotion = when (details.promoted) {
        true -> R.string.companion_diagnostics_promoted
        false -> R.string.companion_diagnostics_no_promotion
        null -> R.string.companion_diagnostics_unknown
    }
    val promotionAllowed = report.notifications.promotionAllowed ?: details.promotionAllowed
    DiagnosticRow(
        R.string.companion_diagnostics_promotion,
        toggleLabel(promotionAllowed),
        detail = stringResource(promotion),
        warning = report.promotionNeedsAttention(liveEnabled),
        healthy = promotionAllowed,
    ) { open(PhoneSettingsPage.PROMOTION) }
    if (rom.isXiaomi) {
        val focusAllowed = details.focusAllowed ?: report.notifications.focusAllowed
        DiagnosticRow(
            R.string.companion_diagnostics_focus,
            focusAllowed?.let(::toggleLabel) ?: R.string.companion_diagnostics_unknown,
            warning = liveEnabled && focusAllowed == false,
            healthy = focusAllowed == true || (!liveEnabled && focusAllowed == false),
        ) { open(PhoneSettingsPage.NOTIFICATIONS) }
    } else if (rom == PhoneRom.ORIGIN_OS) {
        val detail = if (details.supportsVivoLive) R.string.companion_diagnostics_vivo_island_help
        else R.string.companion_diagnostics_vivo_fallback
        DiagnosticRow(
            R.string.companion_diagnostics_vivo_island,
            detail = stringResource(detail),
            open = if (details.supportsVivoLive) ({ open(PhoneSettingsPage.NOTIFICATIONS) }) else null,
        )
    }
    val lockscreenPath = stringResource(R.string.companion_diagnostics_lockscreen_help)
    val lockscreenDetail = if (details.lockscreenHiddenChannels > 0) {
        stringResource(R.string.companion_diagnostics_lockscreen_hidden, details.lockscreenHiddenChannels, lockscreenPath)
    } else lockscreenPath
    DiagnosticRow(
        R.string.companion_diagnostics_lockscreen,
        R.string.companion_diagnostics_manual,
        lockscreenDetail,
    ) { open(PhoneSettingsPage.NOTIFICATIONS) }
}

@Composable
private fun ManualRows(rom: PhoneRom, open: (PhoneSettingsPage) -> Unit) {
    val recent = when {
        rom.isXiaomi -> R.string.companion_diagnostics_recents_xiaomi
        rom == PhoneRom.ORIGIN_OS -> R.string.companion_diagnostics_recents_vivo
        else -> R.string.companion_diagnostics_recents_help
    }
    val auto = when {
        rom.isXiaomi -> R.string.companion_diagnostics_autostart_xiaomi
        rom == PhoneRom.ORIGIN_OS -> R.string.companion_diagnostics_autostart_vivo
        else -> R.string.companion_diagnostics_autostart_generic
    }
    val battery = when {
        rom.isXiaomi -> R.string.companion_diagnostics_vendor_battery_xiaomi
        rom == PhoneRom.ORIGIN_OS -> R.string.companion_diagnostics_vendor_battery_vivo
        else -> R.string.companion_diagnostics_vendor_battery_help
    }
    DiagnosticRow(R.string.companion_diagnostics_recents, R.string.companion_diagnostics_manual, stringResource(recent)) {
        open(PhoneSettingsPage.RECENTS_LOCK)
    }
    DiagnosticRow(R.string.companion_diagnostics_autostart, R.string.companion_diagnostics_manual, stringResource(auto)) {
        open(PhoneSettingsPage.AUTOSTART)
    }
    DiagnosticRow(
        R.string.companion_diagnostics_vendor_battery,
        R.string.companion_diagnostics_manual,
        stringResource(battery),
    ) { open(PhoneSettingsPage.VENDOR_BATTERY) }
}

@Composable
private fun ChannelRow(title: Int, channel: DiagnosticChannel, relevant: Boolean, open: () -> Unit) {
    val status = when (channel) {
        DiagnosticChannel.ON -> R.string.companion_settings_on
        DiagnosticChannel.OFF -> R.string.companion_settings_off
        DiagnosticChannel.MISSING -> R.string.companion_diagnostics_channel_missing
    }
    DiagnosticRow(
        title,
        status,
        warning = relevant && channel == DiagnosticChannel.OFF,
        healthy = diagnosticChannelHealthy(channel, relevant),
        open = open,
    )
}

@Composable
private fun DiagnosticRow(
    title: Int,
    status: Int? = null,
    detail: String = "",
    warning: Boolean = false,
    healthy: Boolean = false,
    open: (() -> Unit)? = null,
) {
    CompanionDivider()
    SettingsActionRow(
        title = stringResource(title),
        status = status?.let { stringResource(it) },
        detail = detail,
        statusTone = when {
            warning -> duomuColors.attn
            healthy -> duomuColors.ok
            else -> duomuColors.fg3
        },
        onClick = open,
    )
}

internal fun standbyBucketLabel(bucket: Int): Int = when {
    bucket <= 0 -> R.string.companion_diagnostics_unknown
    bucket < UsageStatsManager.STANDBY_BUCKET_ACTIVE -> R.string.companion_diagnostics_battery_exempt
    bucket <= UsageStatsManager.STANDBY_BUCKET_ACTIVE -> R.string.companion_diagnostics_bucket_active
    bucket <= UsageStatsManager.STANDBY_BUCKET_WORKING_SET -> R.string.companion_diagnostics_bucket_working
    bucket <= UsageStatsManager.STANDBY_BUCKET_FREQUENT -> R.string.companion_diagnostics_bucket_frequent
    bucket <= UsageStatsManager.STANDBY_BUCKET_RARE -> R.string.companion_diagnostics_bucket_rare
    bucket <= UsageStatsManager.STANDBY_BUCKET_RESTRICTED -> R.string.companion_diagnostics_bucket_restricted
    else -> R.string.companion_diagnostics_unknown
}

internal fun standbyBucketHealthy(bucket: Int): Boolean =
    bucket in 1..UsageStatsManager.STANDBY_BUCKET_WORKING_SET

internal fun backgroundDataHealthy(status: Int): Boolean =
    status == ConnectivityManager.RESTRICT_BACKGROUND_STATUS_DISABLED ||
        status == ConnectivityManager.RESTRICT_BACKGROUND_STATUS_WHITELISTED

internal fun keepAlivePostedHealthy(posted: Boolean?, keepAliveEnabled: Boolean): Boolean =
    posted == true || (!keepAliveEnabled && posted == false)

internal fun diagnosticChannelHealthy(channel: DiagnosticChannel, relevant: Boolean): Boolean =
    channel == DiagnosticChannel.ON || (channel == DiagnosticChannel.OFF && !relevant)

private fun toggleLabel(enabled: Boolean) = if (enabled) R.string.companion_settings_on else R.string.companion_settings_off

private fun BackgroundExit.label(): Int = when (this) {
    BackgroundExit.NONE -> R.string.companion_diagnostics_exit_none
    BackgroundExit.LOW_MEMORY -> R.string.companion_diagnostics_exit_memory
    BackgroundExit.RESOURCE_LIMIT -> R.string.companion_diagnostics_exit_resource
    BackgroundExit.FROZEN -> R.string.companion_diagnostics_exit_frozen
    BackgroundExit.KILLED -> R.string.companion_diagnostics_exit_killed
    BackgroundExit.UNAVAILABLE -> R.string.companion_diagnostics_exit_unavailable
}

internal fun PhoneRom.label(): Int = when (this) {
    PhoneRom.HYPER_OS -> R.string.companion_diagnostics_rom_hyper
    PhoneRom.MIUI -> R.string.companion_diagnostics_rom_miui
    PhoneRom.COLOR_OS -> R.string.companion_diagnostics_rom_color
    PhoneRom.ORIGIN_OS -> R.string.companion_diagnostics_rom_origin
    PhoneRom.MAGIC_OS -> R.string.companion_diagnostics_rom_magic
    PhoneRom.ANDROID -> R.string.companion_diagnostics_rom_android
}
