package io.github.taosama.duomu.diagnostics

import android.app.ActivityManager
import android.app.ApplicationExitInfo
import android.app.ApplicationExitInfo.REASON_EXCESSIVE_RESOURCE_USAGE
import android.app.ApplicationExitInfo.REASON_FREEZER
import android.app.ApplicationExitInfo.REASON_LOW_MEMORY
import android.app.ApplicationExitInfo.REASON_SIGNALED
import android.content.Context
import android.os.PowerManager
import android.system.OsConstants.SIGKILL
import android.util.Log
import io.github.taosama.duomu.notification.NotificationPermissionStatus
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

internal const val DIAGNOSTICS_TAG = "DuomuDiagnostics"

internal enum class BackgroundExit {
    NONE, LOW_MEMORY, RESOURCE_LIMIT, FROZEN, KILLED, UNAVAILABLE,
    ;

    val needsAttention: Boolean get() = this != NONE && this != UNAVAILABLE
}

internal data class PhoneReadiness(
    val notifications: NotificationPermissionStatus,
    val batteryUnrestricted: Boolean,
    val backgroundRestricted: Boolean,
    val previousExit: BackgroundExit,
    val rom: PhoneRom,
) {
    fun liveChannelNeedsAttention(liveEnabled: Boolean): Boolean =
        liveEnabled && rom != PhoneRom.ORIGIN_OS && notifications.liveChannelVisible == false

    fun superXChannelNeedsAttention(liveEnabled: Boolean): Boolean =
        liveEnabled && rom == PhoneRom.ORIGIN_OS && notifications.supportsVivoLive &&
            notifications.superXChannelVisible == false

    fun focusNeedsAttention(liveEnabled: Boolean): Boolean =
        liveEnabled && rom.isXiaomi && notifications.focusAllowed == false

    fun promotionNeedsAttention(liveEnabled: Boolean): Boolean =
        liveEnabled && rom == PhoneRom.COLOR_OS && notifications.promotionAllowed == false

    fun hasIssues(remindersEnabled: Boolean, keepAliveEnabled: Boolean, liveEnabled: Boolean): Boolean =
        !notifications.notificationsEnabled ||
            (keepAliveEnabled && !notifications.keepAliveChannelVisible) ||
            (remindersEnabled && !notifications.reminderChannelVisible) ||
            liveChannelNeedsAttention(liveEnabled) ||
            superXChannelNeedsAttention(liveEnabled) ||
            focusNeedsAttention(liveEnabled) ||
            !batteryUnrestricted || backgroundRestricted || previousExit.needsAttention

    fun hasSelfCheckIssues(remindersEnabled: Boolean, keepAliveEnabled: Boolean, liveEnabled: Boolean): Boolean =
        hasIssues(remindersEnabled, keepAliveEnabled, liveEnabled) || promotionNeedsAttention(liveEnabled)
}

internal suspend fun phoneReadiness(
    context: Context,
    notifications: NotificationPermissionStatus,
): PhoneReadiness = withContext(Dispatchers.IO) {
    val app = context.applicationContext
    val activity = requireNotNull(app.getSystemService(ActivityManager::class.java))
    val power = requireNotNull(app.getSystemService(PowerManager::class.java))
    PhoneReadiness(
        notifications = notifications,
        batteryUnrestricted = power.isIgnoringBatteryOptimizations(app.packageName),
        backgroundRestricted = activity.isBackgroundRestricted,
        previousExit = previousBackgroundExit(activity, app.packageName, app.applicationInfo.processName),
        rom = deviceRom(),
    )
}

private fun previousBackgroundExit(
    activity: ActivityManager,
    packageName: String,
    processName: String,
): BackgroundExit {
    val lastExit: ApplicationExitInfo? = try {
        activity.getHistoricalProcessExitReasons(packageName, 0, 0)
            .firstOrNull { it.processName == processName }
    } catch (error: SecurityException) {
        Log.i(DIAGNOSTICS_TAG, "Process exit history unavailable", error)
        return BackgroundExit.UNAVAILABLE
    }
    return backgroundExit(lastExit?.reason, lastExit?.status == SIGKILL)
}

internal fun backgroundExit(reason: Int?, killedBySignal: Boolean = false): BackgroundExit = when (reason) {
    REASON_LOW_MEMORY -> BackgroundExit.LOW_MEMORY
    REASON_EXCESSIVE_RESOURCE_USAGE -> BackgroundExit.RESOURCE_LIMIT
    REASON_FREEZER -> BackgroundExit.FROZEN
    // Some devices report memory pressure as SIGKILL. The signal alone does
    // not establish why the previous process was terminated.
    REASON_SIGNALED -> if (killedBySignal) BackgroundExit.KILLED else BackgroundExit.NONE
    else -> BackgroundExit.NONE
}
