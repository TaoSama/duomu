package io.github.taosama.duomu.diagnostics

import android.app.Application
import android.content.ActivityNotFoundException
import android.content.ContextWrapper
import android.content.Intent
import android.provider.Settings
import io.github.taosama.duomu.notification.KEEPALIVE_CHANNEL
import io.github.taosama.duomu.notification.LIVE_CHANNEL
import io.github.taosama.duomu.notification.REMINDER_CHANNEL
import io.github.taosama.duomu.notification.vivo.VivoSuperX
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], manifest = Config.NONE, application = Application::class)
class PhoneSettingsTest {
    private val appBatteryAction = "android.settings.VIEW_ADVANCED_POWER_USAGE_DETAIL"
    private val vivoAutostartAction = "com.iqoo.secure.BGSTARTUPMANAGER"

    @Test
    fun channelsOpenTheCorrectSystemSettingsScreen() {
        val context = SettingsContext()
        val channels = mapOf(
            PhoneSettingsPage.KEEPALIVE_CHANNEL to KEEPALIVE_CHANNEL,
            PhoneSettingsPage.REMINDER_CHANNEL to REMINDER_CHANNEL,
            PhoneSettingsPage.LIVE_CHANNEL to LIVE_CHANNEL,
            PhoneSettingsPage.SUPERX_CHANNEL to VivoSuperX.CHANNEL_ID,
        )
        channels.forEach { (page, channel) ->
            assertTrue(openPhoneSettings(context, page, PhoneRom.ANDROID))
            val intent = context.starts.last()
            assertEquals(Settings.ACTION_CHANNEL_NOTIFICATION_SETTINGS, intent.action)
            assertEquals(context.packageName, intent.getStringExtra(Settings.EXTRA_APP_PACKAGE))
            assertEquals(channel, intent.getStringExtra(Settings.EXTRA_CHANNEL_ID))
        }
    }

    @Test
    fun appNotificationSettingsIncludesPackage() {
        val context = SettingsContext()
        assertTrue(openPhoneSettings(context, PhoneSettingsPage.NOTIFICATIONS, PhoneRom.ANDROID))
        val intent = context.starts.single()
        assertEquals(Settings.ACTION_APP_NOTIFICATION_SETTINGS, intent.action)
        assertEquals(context.packageName, intent.getStringExtra(Settings.EXTRA_APP_PACKAGE))
    }

    @Test
    fun batteryAndBackgroundOpenTheAppsBatteryUsageSwitch() {
        for (rom in listOf(PhoneRom.HYPER_OS, PhoneRom.ORIGIN_OS)) {
            for (page in listOf(PhoneSettingsPage.BATTERY, PhoneSettingsPage.BACKGROUND_ACTIVITY)) {
                val context = SettingsContext()
                assertTrue(openPhoneSettings(context, page, rom))
                val intent = context.starts.single()
                assertEquals(appBatteryAction, intent.action)
                assertEquals("package:${context.packageName}", intent.dataString)
            }
        }
    }

    @Test
    fun missingAppBatteryScreenFallsBackToTheOriginalBatteryList() {
        val context = SettingsContext { intent ->
            if (intent.action == appBatteryAction) throw ActivityNotFoundException()
        }
        assertTrue(openPhoneSettings(context, PhoneSettingsPage.BATTERY, PhoneRom.ANDROID))
        assertEquals(
            listOf(appBatteryAction, Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS),
            context.starts.map { it.action },
        )
    }

    @Test
    fun missingAppBatteryScreenAndBatteryListFallBackToAppDetails() {
        val context = SettingsContext { intent ->
            when (intent.action) {
                appBatteryAction -> throw SecurityException("Restricted by the system")
                Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS -> throw ActivityNotFoundException()
            }
        }
        assertTrue(openPhoneSettings(context, PhoneSettingsPage.BATTERY, PhoneRom.ANDROID))
        assertEquals(
            listOf(appBatteryAction, Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS,
                Settings.ACTION_APPLICATION_DETAILS_SETTINGS),
            context.starts.map { it.action },
        )
        assertAppDetails(context)
    }

    @Test
    fun restrictedBackgroundControlFallsBackToAppDetails() {
        val context = SettingsContext { intent ->
            if (intent.action == appBatteryAction) throw SecurityException("Restricted by the system")
        }
        assertTrue(openPhoneSettings(context, PhoneSettingsPage.BACKGROUND_ACTIVITY, PhoneRom.ORIGIN_OS))
        assertEquals(listOf(appBatteryAction, Settings.ACTION_APPLICATION_DETAILS_SETTINGS), context.starts.map { it.action })
        assertAppDetails(context)
    }

    @Test
    fun originOsAutostartOpensThePermissionManagersDedicatedPage() {
        val context = SettingsContext()
        assertTrue(openPhoneSettings(context, PhoneSettingsPage.AUTOSTART, PhoneRom.ORIGIN_OS))
        val intent = context.starts.single()
        assertEquals(vivoAutostartAction, intent.action)
        assertEquals("com.vivo.permissionmanager", intent.`package`)
    }

    @Test
    fun unavailableOriginOsAutostartFallsBackToAppDetails() {
        for (error in listOf(ActivityNotFoundException(), SecurityException("Restricted by the system"))) {
            val context = SettingsContext { intent ->
                if (intent.action == vivoAutostartAction) throw error
            }
            assertTrue(openPhoneSettings(context, PhoneSettingsPage.AUTOSTART, PhoneRom.ORIGIN_OS))
            assertEquals(
                listOf(vivoAutostartAction, Settings.ACTION_APPLICATION_DETAILS_SETTINGS),
                context.starts.map { it.action },
            )
            assertAppDetails(context)
        }
    }

    @Test
    fun hyperOsAttemptsAutostartBeforeFallingBackOnAccessDenied() {
        val context = SettingsContext { intent ->
            if (intent.component != null) throw SecurityException("Restricted by the system")
        }
        assertTrue(openPhoneSettings(context, PhoneSettingsPage.AUTOSTART, PhoneRom.HYPER_OS))
        val component = requireNotNull(context.starts.first().component)
        assertEquals("com.miui.securitycenter", component.packageName)
        assertEquals("com.miui.permcenter.autostart.AutoStartManagementActivity", component.className)
        assertEquals(2, context.starts.size)
        assertAppDetails(context)
    }

    @Test
    fun otherRomsGoStraightToAppDetailsAndReportIfUnavailable() {
        val context = SettingsContext { throw ActivityNotFoundException() }
        assertFalse(openPhoneSettings(context, PhoneSettingsPage.AUTOSTART, PhoneRom.COLOR_OS))
        assertEquals(1, context.starts.size)
        assertAppDetails(context)
    }

    @Test
    fun newAndroidSettingsUseTheExpectedActionsAndArguments() {
        val context = SettingsContext()
        val cases = mapOf(
            PhoneSettingsPage.PROMOTION to Settings.ACTION_APP_NOTIFICATION_PROMOTION_SETTINGS,
            PhoneSettingsPage.POWER_SAVER to Settings.ACTION_BATTERY_SAVER_SETTINGS,
            PhoneSettingsPage.BACKGROUND_DATA to Settings.ACTION_IGNORE_BACKGROUND_DATA_RESTRICTIONS_SETTINGS,
            PhoneSettingsPage.DND to "android.settings.ZEN_MODE_SETTINGS",
        )
        cases.forEach { (page, action) ->
            assertTrue(openPhoneSettings(context, page, PhoneRom.ANDROID))
            assertEquals(action, context.starts.last().action)
        }
        assertEquals(context.packageName, context.starts[0].getStringExtra(Settings.EXTRA_APP_PACKAGE))
        assertEquals("package:${context.packageName}", context.starts[2].dataString)
    }

    @Test
    fun unavailableNotificationSubpageFallsBackToAppNotificationsFirst() {
        for (page in listOf(PhoneSettingsPage.LIVE_CHANNEL, PhoneSettingsPage.SUPERX_CHANNEL, PhoneSettingsPage.PROMOTION)) {
            val context = SettingsContext { intent ->
                if (intent.action != Settings.ACTION_APP_NOTIFICATION_SETTINGS) throw ActivityNotFoundException()
            }
            assertTrue(openPhoneSettings(context, page, PhoneRom.ANDROID))
            assertEquals(2, context.starts.size)
            assertEquals(Settings.ACTION_APP_NOTIFICATION_SETTINGS, context.starts.last().action)
            assertEquals(context.packageName, context.starts.last().getStringExtra(Settings.EXTRA_APP_PACKAGE))
        }
    }

    @Test
    fun restrictedAppNotificationsFallsBackToAppDetailsAfterMissingChannel() {
        val context = SettingsContext { intent ->
            when (intent.action) {
                Settings.ACTION_CHANNEL_NOTIFICATION_SETTINGS -> throw ActivityNotFoundException()
                Settings.ACTION_APP_NOTIFICATION_SETTINGS -> throw SecurityException("Restricted by the system")
            }
        }
        assertTrue(openPhoneSettings(context, PhoneSettingsPage.LIVE_CHANNEL, PhoneRom.ANDROID))
        assertEquals(
            listOf(
                Settings.ACTION_CHANNEL_NOTIFICATION_SETTINGS,
                Settings.ACTION_APP_NOTIFICATION_SETTINGS,
                Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
            ),
            context.starts.map { it.action },
        )
        assertAppDetails(context)
    }

    @Test
    fun vendorPagesUseTheMatchingRomAndFallBackToDetailsOnOtherRoms() {
        val xiaomi = SettingsContext()
        assertTrue(openPhoneSettings(xiaomi, PhoneSettingsPage.RECENTS_LOCK, PhoneRom.HYPER_OS))
        assertEquals("miui.intent.action.OPTIMIZE_MANAGE_SETTINGS", xiaomi.starts.single().action)
        assertEquals("com.miui.securitycenter", xiaomi.starts.single().`package`)
        assertTrue(openPhoneSettings(xiaomi, PhoneSettingsPage.VENDOR_BATTERY, PhoneRom.HYPER_OS))
        assertAppDetails(xiaomi)

        val vivo = SettingsContext()
        assertTrue(openPhoneSettings(vivo, PhoneSettingsPage.VENDOR_BATTERY, PhoneRom.ORIGIN_OS))
        assertEquals("com.iqoo.powersaving.battery.high.power.jump", vivo.starts.single().action)
        assertEquals("com.iqoo.powersaving", vivo.starts.single().`package`)
        assertTrue(openPhoneSettings(vivo, PhoneSettingsPage.RECENTS_LOCK, PhoneRom.ORIGIN_OS))
        assertAppDetails(vivo)
    }

    private fun assertAppDetails(context: SettingsContext) {
        val intent = context.starts.last()
        assertEquals(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, intent.action)
        assertEquals("package:${context.packageName}", intent.dataString)
    }

    private class SettingsContext(private val tryStart: (Intent) -> Unit = {}) :
        ContextWrapper(RuntimeEnvironment.getApplication()) {
        val starts = mutableListOf<Intent>()

        override fun startActivity(intent: Intent) {
            starts += intent
            tryStart(intent)
        }
    }
}
