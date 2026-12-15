package io.github.taosama.duomu.diagnostics

import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.provider.Settings
import android.util.Log
import io.github.taosama.duomu.notification.KEEPALIVE_CHANNEL
import io.github.taosama.duomu.notification.LIVE_CHANNEL
import io.github.taosama.duomu.notification.REMINDER_CHANNEL
import io.github.taosama.duomu.notification.vivo.VivoSuperX

private const val ACTION_VIEW_ADVANCED_POWER_USAGE_DETAIL = "android.settings.VIEW_ADVANCED_POWER_USAGE_DETAIL"
private const val ACTION_VIVO_AUTOSTART = "com.iqoo.secure.BGSTARTUPMANAGER"
private const val VIVO_PERMISSION_MANAGER = "com.vivo.permissionmanager"

private const val ACTION_ZEN_MODE_SETTINGS = "android.settings.ZEN_MODE_SETTINGS"

internal enum class PhoneSettingsPage {
    NOTIFICATIONS, KEEPALIVE_CHANNEL, REMINDER_CHANNEL, LIVE_CHANNEL, SUPERX_CHANNEL, PROMOTION,
    BATTERY, BACKGROUND_ACTIVITY, POWER_SAVER, BACKGROUND_DATA, DND, AUTOSTART, RECENTS_LOCK, VENDOR_BATTERY, APP_DETAILS,
}

internal fun openPhoneSettings(
    context: Context,
    destination: PhoneSettingsPage,
    rom: PhoneRom,
): Boolean {
    val packageName = context.packageName
    val primary = destination.intent(packageName, rom)
    if (primary != null && launch(context, destination, primary)) return true

    val fallback = when {
        destination == PhoneSettingsPage.BATTERY -> Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS)
        destination in notificationPages -> PhoneSettingsPage.NOTIFICATIONS.intent(packageName, rom)
        else -> null
    }
    if (fallback != null && launch(context, destination, fallback)) return true

    return destination != PhoneSettingsPage.APP_DETAILS &&
        launch(context, PhoneSettingsPage.APP_DETAILS, appDetails(packageName))
}

private val notificationPages = setOf(
    PhoneSettingsPage.KEEPALIVE_CHANNEL, PhoneSettingsPage.REMINDER_CHANNEL,
    PhoneSettingsPage.LIVE_CHANNEL, PhoneSettingsPage.SUPERX_CHANNEL, PhoneSettingsPage.PROMOTION,
)

private fun launch(context: Context, page: PhoneSettingsPage, intent: Intent): Boolean = try {
    context.startActivity(intent)
    true
} catch (error: ActivityNotFoundException) {
    Log.i(DIAGNOSTICS_TAG, "Settings activity unavailable for $page", error)
    false
} catch (error: SecurityException) {
    Log.i(DIAGNOSTICS_TAG, "Settings activity inaccessible for $page", error)
    false
}

private fun PhoneSettingsPage.intent(packageName: String, rom: PhoneRom): Intent? = when (this) {
    PhoneSettingsPage.NOTIFICATIONS -> Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS)
        .putExtra(Settings.EXTRA_APP_PACKAGE, packageName)
    PhoneSettingsPage.KEEPALIVE_CHANNEL -> channelIntent(packageName, KEEPALIVE_CHANNEL)
    PhoneSettingsPage.REMINDER_CHANNEL -> channelIntent(packageName, REMINDER_CHANNEL)
    PhoneSettingsPage.LIVE_CHANNEL -> channelIntent(packageName, LIVE_CHANNEL)
    PhoneSettingsPage.SUPERX_CHANNEL -> channelIntent(packageName, VivoSuperX.CHANNEL_ID)
    PhoneSettingsPage.PROMOTION -> Intent(Settings.ACTION_APP_NOTIFICATION_PROMOTION_SETTINGS)
        .putExtra(Settings.EXTRA_APP_PACKAGE, packageName)
    PhoneSettingsPage.BATTERY, PhoneSettingsPage.BACKGROUND_ACTIVITY ->
        Intent(ACTION_VIEW_ADVANCED_POWER_USAGE_DETAIL, packageUri(packageName))
    PhoneSettingsPage.POWER_SAVER -> Intent(Settings.ACTION_BATTERY_SAVER_SETTINGS)
    PhoneSettingsPage.BACKGROUND_DATA -> Intent(
        Settings.ACTION_IGNORE_BACKGROUND_DATA_RESTRICTIONS_SETTINGS, packageUri(packageName),
    )
    PhoneSettingsPage.DND -> Intent(ACTION_ZEN_MODE_SETTINGS)
    PhoneSettingsPage.AUTOSTART -> when {
        rom == PhoneRom.ORIGIN_OS -> Intent(ACTION_VIVO_AUTOSTART).setPackage(VIVO_PERMISSION_MANAGER)
        rom.isXiaomi ->
            Intent().setClassName("com.miui.securitycenter", "com.miui.permcenter.autostart.AutoStartManagementActivity")
        else -> null
    }
    PhoneSettingsPage.RECENTS_LOCK -> if (rom.isXiaomi) {
        Intent("miui.intent.action.OPTIMIZE_MANAGE_SETTINGS").setPackage("com.miui.securitycenter")
    } else null
    PhoneSettingsPage.VENDOR_BATTERY -> if (rom == PhoneRom.ORIGIN_OS) {
        Intent("com.iqoo.powersaving.battery.high.power.jump").setPackage("com.iqoo.powersaving")
    } else null
    PhoneSettingsPage.APP_DETAILS -> appDetails(packageName)
}

private fun packageUri(packageName: String) = Uri.fromParts("package", packageName, null)

private fun appDetails(packageName: String) =
    Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, packageUri(packageName))

private fun channelIntent(packageName: String, channel: String): Intent =
    Intent(Settings.ACTION_CHANNEL_NOTIFICATION_SETTINGS)
        .putExtra(Settings.EXTRA_APP_PACKAGE, packageName)
        .putExtra(Settings.EXTRA_CHANNEL_ID, channel)
