package io.github.taosama.duomu.diagnostics

import android.app.Notification
import android.app.NotificationManager
import android.app.usage.UsageStatsManager
import android.content.Context
import android.net.ConnectivityManager
import android.os.PowerManager
import android.util.Log
import io.github.taosama.duomu.notification.KeepAliveNotificationViews
import io.github.taosama.duomu.notification.KEEPALIVE_CHANNEL
import io.github.taosama.duomu.notification.LIVE_CHANNEL
import io.github.taosama.duomu.notification.REMINDER_CHANNEL
import io.github.taosama.duomu.notification.channelVisible
import io.github.taosama.duomu.notification.queryXiaomiFocusAllowed
import io.github.taosama.duomu.notification.vivo.VivoSuperX
import java.time.Instant

internal enum class DiagnosticChannel {
    MISSING, OFF, ON,
}

internal fun diagnosticChannel(importance: Int?, groupBlocked: Boolean) = when {
    importance == null -> DiagnosticChannel.MISSING
    channelVisible(importance, groupBlocked) -> DiagnosticChannel.ON
    else -> DiagnosticChannel.OFF
}

internal data class PhoneDetails(
    val keepAlive: DiagnosticChannel,
    val reminder: DiagnosticChannel,
    val promotionAllowed: Boolean,
    val promoted: Boolean?,
    val supportsVivoLive: Boolean,
    val focusAllowed: Boolean?,
    val keepAlivePosted: Boolean?,
    val powerSave: Boolean,
    val deviceIdle: Boolean,
    val standbyBucket: Int,
    val backgroundData: Int,
    val metered: Boolean?,
    val interruptionFilter: Int,
    val lockscreenHiddenChannels: Int,
    val sampledAt: Instant,
)

internal fun phoneDetails(context: Context, rom: PhoneRom, supportsVivoLive: Boolean): PhoneDetails {
    val notifications = requireNotNull(context.getSystemService(NotificationManager::class.java))
    val power = requireNotNull(context.getSystemService(PowerManager::class.java))
    val usage = requireNotNull(context.getSystemService(UsageStatsManager::class.java))
    val network = requireNotNull(context.getSystemService(ConnectivityManager::class.java))
    val keepAlive = notifications.getNotificationChannel(KEEPALIVE_CHANNEL)
    val reminder = notifications.getNotificationChannel(REMINDER_CHANNEL)
    val live = notifications.getNotificationChannel(LIVE_CHANNEL)
    val superX = if (supportsVivoLive) notifications.getNotificationChannel(VivoSuperX.CHANNEL_ID) else null
    val active = try {
        notifications.activeNotifications
    } catch (error: RuntimeException) {
        Log.i(DIAGNOSTICS_TAG, "Active notification records unavailable", error)
        null
    }
    return PhoneDetails(
        keepAlive = diagnosticChannel(keepAlive?.importance, notifications.isGroupBlocked(keepAlive?.group)),
        reminder = diagnosticChannel(reminder?.importance, notifications.isGroupBlocked(reminder?.group)),
        promotionAllowed = notifications.canPostPromotedNotifications(),
        promoted = active?.any {
            it.notification.channelId in setOf(LIVE_CHANNEL, VivoSuperX.CHANNEL_ID) &&
                it.notification.flags and Notification.FLAG_PROMOTED_ONGOING != 0
        },
        supportsVivoLive = supportsVivoLive,
        focusAllowed = if (rom.isXiaomi) queryXiaomiFocusAllowed(context) else null,
        keepAlivePosted = active?.any {
            it.tag == null && it.id == KeepAliveNotificationViews.NOTIFICATION_ID &&
                it.notification.channelId == KEEPALIVE_CHANNEL
        },
        powerSave = power.isPowerSaveMode,
        deviceIdle = power.isDeviceIdleMode,
        standbyBucket = usage.appStandbyBucket,
        backgroundData = network.restrictBackgroundStatus,
        metered = if (network.activeNetwork != null) network.isActiveNetworkMetered else null,
        interruptionFilter = notifications.currentInterruptionFilter,
        // An unspecified channel cannot establish the OEM package's lockscreen switch.
        lockscreenHiddenChannels = listOfNotNull(keepAlive, reminder, live, superX)
            .count { it.lockscreenVisibility == Notification.VISIBILITY_SECRET },
        sampledAt = Instant.now(),
    )
}

private fun NotificationManager.isGroupBlocked(group: String?) =
    group?.let { getNotificationChannelGroup(it)?.isBlocked } == true
