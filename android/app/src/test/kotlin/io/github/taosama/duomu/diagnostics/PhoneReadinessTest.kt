package io.github.taosama.duomu.diagnostics

import android.app.ApplicationExitInfo
import android.app.NotificationManager
import android.app.usage.UsageStatsManager
import android.net.ConnectivityManager
import io.github.taosama.duomu.R
import io.github.taosama.duomu.notification.NotificationPermissionStatus
import io.github.taosama.duomu.notification.channelVisible
import io.github.taosama.duomu.ui.backgroundDataHealthy
import io.github.taosama.duomu.ui.diagnosticChannelHealthy
import io.github.taosama.duomu.ui.keepAlivePostedHealthy
import io.github.taosama.duomu.ui.standbyBucketHealthy
import io.github.taosama.duomu.ui.standbyBucketLabel
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class PhoneReadinessTest {
    private val permission = NotificationPermissionStatus(
        notificationsEnabled = true,
        keepAliveChannelVisible = true,
        reminderChannelVisible = true,
        liveChannelVisible = true,
    )
    private val healthy = PhoneReadiness(permission, true, false, BackgroundExit.NONE, PhoneRom.ANDROID)

    @Test
    fun eachRestrictionIndependentlyFlagsSelfCheck() {
        assertFalse(healthy.hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true))
        listOf(
            healthy.copy(notifications = permission.copy(notificationsEnabled = false)),
            healthy.copy(notifications = permission.copy(keepAliveChannelVisible = false)),
            healthy.copy(notifications = permission.copy(reminderChannelVisible = false)),
            healthy.copy(batteryUnrestricted = false),
            healthy.copy(backgroundRestricted = true),
            healthy.copy(previousExit = BackgroundExit.FROZEN),
        ).forEach {
            assertTrue(it.hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true))
        }
    }

    @Test
    fun unavailableExitHistoryIsInformational() {
        assertFalse(
            healthy.copy(previousExit = BackgroundExit.UNAVAILABLE)
                .hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true),
        )
    }

    @Test
    fun disabledReminderChannelOnlyWarnsWhenAppRemindersAreEnabled() {
        val report = healthy.copy(notifications = permission.copy(reminderChannelVisible = false))
        assertFalse(report.hasIssues(remindersEnabled = false, keepAliveEnabled = true, liveEnabled = true))
        assertTrue(report.hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true))
        assertTrue(
            report.copy(backgroundRestricted = true)
                .hasIssues(remindersEnabled = false, keepAliveEnabled = true, liveEnabled = true),
        )
    }

    @Test
    fun disabledKeepAliveChannelOnlyWarnsWhenKeepAliveIsEnabled() {
        val report = healthy.copy(notifications = permission.copy(keepAliveChannelVisible = false))
        assertFalse(report.hasIssues(remindersEnabled = true, keepAliveEnabled = false, liveEnabled = true))
        assertTrue(report.hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true))
    }

    @Test
    fun explicitlyDisabledLiveChannelWarnsOnEveryRomThatUsesIt() {
        val disabled = healthy.copy(notifications = permission.copy(liveChannelVisible = false))
        for (rom in PhoneRom.entries) {
            val report = disabled.copy(rom = rom)
            val expected = rom != PhoneRom.ORIGIN_OS
            assertEquals(expected, report.liveChannelNeedsAttention(liveEnabled = true))
            assertEquals(expected, report.hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true))
            assertFalse(report.hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = false))
        }
        val missing = healthy.copy(notifications = permission.copy(liveChannelVisible = null))
        assertFalse(missing.hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true))
    }

    @Test
    fun disabledSuperXChannelWarnsOnlyWhenVivoLiveIsSupportedAndEnabled() {
        val disabled = healthy.copy(
            rom = PhoneRom.ORIGIN_OS,
            notifications = permission.copy(supportsVivoLive = true, superXChannelVisible = false),
        )
        assertTrue(disabled.superXChannelNeedsAttention(liveEnabled = true))
        assertTrue(disabled.hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true))
        assertFalse(disabled.hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = false))
        assertFalse(
            disabled.copy(notifications = disabled.notifications.copy(supportsVivoLive = false))
                .hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true),
        )
        assertFalse(
            disabled.copy(rom = PhoneRom.HYPER_OS)
                .hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true),
        )
    }

    @Test
    fun disabledXiaomiFocusWarnsOnlyOnXiaomiWhenLiveIsEnabled() {
        for (rom in PhoneRom.entries) {
            val report = healthy.copy(
                rom = rom,
                notifications = permission.copy(focusAllowed = false),
            )
            val expected = rom.isXiaomi
            assertEquals(expected, report.focusNeedsAttention(liveEnabled = true))
            assertEquals(expected, report.hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true))
            assertFalse(report.hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = false))
        }
        assertFalse(
            healthy.copy(rom = PhoneRom.HYPER_OS, notifications = permission.copy(focusAllowed = null))
                .hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true),
        )
    }

    @Test
    fun disabledColorOsPromotionWarnsOnlyInSettingsSelfCheckOnColorOsWhenLiveIsEnabled() {
        for (rom in PhoneRom.entries) {
            val report = healthy.copy(
                rom = rom,
                notifications = permission.copy(promotionAllowed = false),
            )
            val expected = rom == PhoneRom.COLOR_OS
            assertEquals(expected, report.promotionNeedsAttention(liveEnabled = true))
            // Keep the home-screen readiness banner scoped to pre-existing issues only.
            assertFalse(report.hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true))
            assertEquals(
                expected,
                report.hasSelfCheckIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true),
            )
            assertFalse(report.hasSelfCheckIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = false))
        }
        listOf(true, null).forEach { allowed ->
            val report = healthy.copy(
                rom = PhoneRom.COLOR_OS,
                notifications = permission.copy(promotionAllowed = allowed),
            )
            assertFalse(report.hasIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true))
            assertFalse(report.hasSelfCheckIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true))
        }
    }

    @Test
    fun mapsStandbyBucketThresholdsIncludingBatteryExemption() {
        val labels = mapOf(
            -1 to R.string.companion_diagnostics_unknown,
            0 to R.string.companion_diagnostics_unknown,
            5 to R.string.companion_diagnostics_battery_exempt,
            UsageStatsManager.STANDBY_BUCKET_ACTIVE to R.string.companion_diagnostics_bucket_active,
            UsageStatsManager.STANDBY_BUCKET_ACTIVE + 1 to R.string.companion_diagnostics_bucket_working,
            UsageStatsManager.STANDBY_BUCKET_WORKING_SET to R.string.companion_diagnostics_bucket_working,
            UsageStatsManager.STANDBY_BUCKET_FREQUENT to R.string.companion_diagnostics_bucket_frequent,
            UsageStatsManager.STANDBY_BUCKET_RARE to R.string.companion_diagnostics_bucket_rare,
            UsageStatsManager.STANDBY_BUCKET_RESTRICTED to R.string.companion_diagnostics_bucket_restricted,
            UsageStatsManager.STANDBY_BUCKET_RESTRICTED + 1 to R.string.companion_diagnostics_unknown,
        )
        labels.forEach { (bucket, label) -> assertEquals(label, standbyBucketLabel(bucket)) }
    }

    @Test
    fun aDisabledNotificationChannelIsHealthyOnlyWhenItIsNotNeeded() {
        assertTrue(diagnosticChannelHealthy(DiagnosticChannel.OFF, relevant = false))
        assertFalse(diagnosticChannelHealthy(DiagnosticChannel.OFF, relevant = true))
        assertTrue(diagnosticChannelHealthy(DiagnosticChannel.ON, relevant = true))
        assertFalse(diagnosticChannelHealthy(DiagnosticChannel.MISSING, relevant = false))
    }

    @Test
    fun diagnosticHealthPredicatesCoverStandbyDataAndKeepAlivePost() {
        assertTrue(standbyBucketHealthy(5))
        assertTrue(standbyBucketHealthy(UsageStatsManager.STANDBY_BUCKET_ACTIVE))
        assertTrue(standbyBucketHealthy(UsageStatsManager.STANDBY_BUCKET_WORKING_SET))
        assertFalse(standbyBucketHealthy(0))
        assertFalse(standbyBucketHealthy(-1))
        assertFalse(standbyBucketHealthy(UsageStatsManager.STANDBY_BUCKET_FREQUENT))
        assertFalse(standbyBucketHealthy(UsageStatsManager.STANDBY_BUCKET_RARE))
        assertFalse(standbyBucketHealthy(UsageStatsManager.STANDBY_BUCKET_RESTRICTED))

        assertTrue(backgroundDataHealthy(ConnectivityManager.RESTRICT_BACKGROUND_STATUS_DISABLED))
        assertTrue(backgroundDataHealthy(ConnectivityManager.RESTRICT_BACKGROUND_STATUS_WHITELISTED))
        assertFalse(backgroundDataHealthy(ConnectivityManager.RESTRICT_BACKGROUND_STATUS_ENABLED))
        assertFalse(backgroundDataHealthy(-1))

        assertTrue(keepAlivePostedHealthy(posted = true, keepAliveEnabled = true))
        assertTrue(keepAlivePostedHealthy(posted = false, keepAliveEnabled = false))
        assertFalse(keepAlivePostedHealthy(posted = false, keepAliveEnabled = true))
        assertFalse(keepAlivePostedHealthy(posted = null, keepAliveEnabled = true))
    }

    @Test
    fun channelMustExistWithPositiveImportanceAndAnUnblockedGroup() {
        assertFalse(channelVisible(null, groupBlocked = false))
        assertFalse(channelVisible(NotificationManager.IMPORTANCE_NONE, groupBlocked = false))
        assertFalse(channelVisible(NotificationManager.IMPORTANCE_DEFAULT, groupBlocked = true))
        assertTrue(channelVisible(NotificationManager.IMPORTANCE_MIN, groupBlocked = false))
    }

    @Test
    fun diagnosticDistinguishesMissingChannelFromDisabledChannel() {
        assertEquals(DiagnosticChannel.MISSING, diagnosticChannel(null, groupBlocked = false))
        assertEquals(DiagnosticChannel.OFF, diagnosticChannel(NotificationManager.IMPORTANCE_NONE, groupBlocked = false))
        assertEquals(DiagnosticChannel.OFF, diagnosticChannel(NotificationManager.IMPORTANCE_HIGH, groupBlocked = true))
        assertEquals(DiagnosticChannel.ON, diagnosticChannel(NotificationManager.IMPORTANCE_MIN, groupBlocked = false))
    }

    @Test
    fun classifiesSystemTerminationAndIgnoresNormalExits() {
        val reasons = mapOf(
            ApplicationExitInfo.REASON_LOW_MEMORY to BackgroundExit.LOW_MEMORY,
            ApplicationExitInfo.REASON_EXCESSIVE_RESOURCE_USAGE to BackgroundExit.RESOURCE_LIMIT,
            ApplicationExitInfo.REASON_FREEZER to BackgroundExit.FROZEN,
            ApplicationExitInfo.REASON_USER_REQUESTED to BackgroundExit.NONE,
            ApplicationExitInfo.REASON_USER_STOPPED to BackgroundExit.NONE,
            ApplicationExitInfo.REASON_EXIT_SELF to BackgroundExit.NONE,
            ApplicationExitInfo.REASON_PACKAGE_UPDATED to BackgroundExit.NONE,
            ApplicationExitInfo.REASON_SIGNALED to BackgroundExit.NONE,
            null to BackgroundExit.NONE,
        )
        reasons.forEach { (reason, expected) -> assertEquals(expected, backgroundExit(reason)) }
        assertEquals(BackgroundExit.KILLED, backgroundExit(ApplicationExitInfo.REASON_SIGNALED, killedBySignal = true))
    }

    @Test
    fun romIdentificationUsesSpecificPropertiesBeforeFallbacks() {
        assertEquals(
            PhoneRom.HYPER_OS,
            identifyRom(mapOf("ro.mi.os.version.name" to "OS3.0", "ro.miui.ui.version.name" to "V816")),
        )
        assertEquals(PhoneRom.MIUI, identifyRom(mapOf("ro.miui.ui.version.name" to "V14")))
        assertEquals(PhoneRom.COLOR_OS, identifyRom(mapOf("ro.build.version.opporom" to "V16")))
        assertEquals(PhoneRom.ORIGIN_OS, identifyRom(mapOf("ro.vivo.os.name" to "originos")))
        assertEquals(PhoneRom.MAGIC_OS, identifyRom(mapOf("ro.build.version.magicos" to "10")))
        assertEquals(PhoneRom.ANDROID, identifyRom(mapOf("ro.vivo.os.name" to "Funtouch OS")))
        assertEquals(PhoneRom.ANDROID, identifyRom(emptyMap()))
    }
}
