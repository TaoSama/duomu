package io.github.taosama.duomu.notification

import android.Manifest
import android.app.Application
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.data.TaskItem
import io.github.taosama.duomu.diagnostics.BackgroundExit
import io.github.taosama.duomu.diagnostics.PhoneReadiness
import io.github.taosama.duomu.diagnostics.PhoneRom
import io.github.taosama.duomu.notification.vivo.LEGACY_DECISION_FEEDBACK_CHANNEL
import io.github.taosama.duomu.notification.vivo.SuperXThrottle
import io.github.taosama.duomu.notification.vivo.VivoSuperX
import io.github.taosama.duomu.notification.vivo.VivoSuperXNotifier
import io.github.taosama.duomu.sync.DecisionResult
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.time.Instant

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class NotificationCleanupTest {
    private val app get() = RuntimeEnvironment.getApplication()
    private val manager get() = requireNotNull(app.getSystemService(NotificationManager::class.java))
    private val scope = "e".repeat(64)
    private val start = Instant.parse("2026-12-07T06:00:00Z")

    @Before
    fun grantNotificationPermission() {
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
    }

    private fun activeLive(): Notification? =
        manager.activeNotifications.firstOrNull { it.tag == "collie-live/$scope" && it.id == 1 }?.notification

    private fun activeKeepAlive(): Notification? =
        manager.activeNotifications.firstOrNull { it.tag == null && it.id == KeepAliveNotificationViews.NOTIFICATION_ID }?.notification

    private fun activeReminders(): List<Notification> =
        manager.activeNotifications.filter { it.tag?.startsWith("collie-pending/") == true && it.id == 1 }
            .map { it.notification }

    private fun activeFeedback(): List<Notification> =
        manager.activeNotifications.filter { it.tag?.startsWith("collie-decision-feedback/") == true && it.id == 3 }
            .map { it.notification }

    private fun inactiveSuperX() = VivoSuperXNotifier(
        context = app,
        supportProbe = { false },
        sceneRegistrar = { _, _ -> false },
        cardPoster = { _, _ -> },
    )

    @Test
    fun reminderTimeoutDoesNotSuppressFutureRemindersWhileManualSwipeDoes() {
        var now = start
        val notifications = LiveNotifications(
            context = app,
            nowProvider = { now },
            superxIsland = inactiveSuperX(),
            canPromoteProvider = { true },
            romProvider = { PhoneRom.HYPER_OS },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        val decision = PendingDecision("e42", summary = "确认发版", at = start, check = true)
        val snapshot = Dashboard(
            pending = listOf(decision),
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )

        notifications.render(snapshot, scope, keepAliveRunning = true, offline = false)
        val posted = activeReminders().single()
        val deleteBroadcast = shadowOf(requireNotNull(posted.deleteIntent)).savedIntent

        // NMS REASON_TIMEOUT fires when the reminder expires at start + noticeFreshness.
        now = start.plus(noticeFreshness)
        handleDismissIntent(app, deleteBroadcast, now = now)
        manager.cancelAll()

        // Sync recovers later with the same decision still open -> reminder must reappear.
        val recovered = snapshot.copy(pendingFetchedAt = now, stateFetchedAt = now, tasksFetchedAt = now, completedFetchedAt = now)
        notifications.render(recovered, scope, keepAliveRunning = true, offline = false)
        val reposted = activeReminders().single()

        // Now the user swipes it away before its new expiry -> reminder stays suppressed.
        val swipeBroadcast = shadowOf(requireNotNull(reposted.deleteIntent)).savedIntent
        handleDismissIntent(app, swipeBroadcast, now = now.plusSeconds(30))
        manager.cancelAll()
        notifications.render(recovered, scope, keepAliveRunning = true, offline = false)
        assertTrue(activeReminders().isEmpty())
        assertNotNull("live island stays active after reminder swipe", activeLive())
    }

    @Test
    fun channelSetupDeletesLegacyFeedbackChannelAndRenderReconcilesOnlyOnFreshOnlinePending() {
        manager.createNotificationChannel(
            NotificationChannel(LEGACY_DECISION_FEEDBACK_CHANNEL, "Legacy", NotificationManager.IMPORTANCE_HIGH),
        )
        assertNotNull(manager.getNotificationChannel(LEGACY_DECISION_FEEDBACK_CHANNEL))

        var now = start
        val notifications = LiveNotifications(
            context = app,
            nowProvider = { now },
            superxIsland = inactiveSuperX(),
            canPromoteProvider = { true },
            romProvider = { PhoneRom.ORIGIN_OS },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        val openSnapshot = Dashboard(
            pending = listOf(PendingDecision("e42", summary = "确认发版", at = start, check = true)),
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )
        notifications.render(openSnapshot, scope, keepAliveRunning = true, offline = false)
        assertNull(manager.getNotificationChannel(LEGACY_DECISION_FEEDBACK_CHANNEL))

        notifications.decisionFeedback.report(scope, "e42", notifications.decisionFeedback.begin(), DecisionResult.UNVERIFIED, scope, "确认发版")
        notifications.decisionFeedback.report(scope, "e43", notifications.decisionFeedback.begin(), DecisionResult.ALREADY_CLOSED, scope, "旧确认")
        assertEquals(2, activeFeedback().size)

        // Offline or stale pending sample must not withdraw unconfirmed feedback.
        notifications.render(openSnapshot.copy(pending = emptyList()), scope, keepAliveRunning = true, offline = true)
        assertEquals(2, activeFeedback().size)
        now = start.plus(noticeFreshness)
        notifications.render(openSnapshot.copy(pending = emptyList()), scope, keepAliveRunning = true, offline = false)
        assertEquals(2, activeFeedback().size)

        // Fresh online pending sample without e42 withdraws unconfirmed e42, keeps ALREADY_CLOSED e43.
        notifications.render(openSnapshot.copy(pending = emptyList(), pendingFetchedAt = now), scope, keepAliveRunning = true, offline = false)
        val remaining = activeFeedback()
        assertEquals(1, remaining.size)
        assertEquals("这条确认已处理", remaining.single().extras.getString(Notification.EXTRA_TITLE))
    }

    @Test
    fun disablingVivoSuperXChannelDegradesToKeepAliveInboxAndUpdatesSelfCheckStatus() {
        var now = start
        val superxPosts = mutableListOf<Notification>()
        val superx = VivoSuperXNotifier(
            context = app,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> true },
            cardPoster = { mgr, notification ->
                superxPosts += notification
                mgr.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
            },
            throttle = SuperXThrottle(app) { now },
            nowProvider = { now },
        )
        val notifications = LiveNotifications(
            context = app,
            nowProvider = { now },
            superxIsland = superx,
            canPromoteProvider = { true },
            romProvider = { PhoneRom.ORIGIN_OS },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        val runningSnap = Dashboard(
            tasks = listOf(TaskItem("tasks/a.md", title = "任务 A", status = "work", updatedAt = start)),
            openTaskCount = 1,
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )

        notifications.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertTrue(superx.isMirroring("collie-live/$scope"))
        assertTrue(activeKeepAlive()?.actions.isNullOrEmpty())
        assertEquals(true, notifications.permissionStatus().superXChannelVisible)
        assertTrue(notifications.permissionStatus().supportsVivoLive)

        // User turns off the SuperX channel in system settings -> degrades cleanly to id=2 InboxStyle.
        manager.getNotificationChannel(VivoSuperX.CHANNEL_ID)!!.importance = NotificationManager.IMPORTANCE_NONE
        assertEquals(false, notifications.permissionStatus().superXChannelVisible)
        notifications.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertFalse(superx.isMirroring("collie-live/$scope"))
        assertNull(activeLive())
        assertEquals(listOf("打开 Duomu", "看最新任务"), activeKeepAlive()?.actions?.map { it.title.toString() })

        // With keep-alive off, falls back to non-promoted ordinary id=1 so running work stays visible.
        notifications.render(runningSnap, scope, keepAliveRunning = false, offline = false)
        val fallbackLive = requireNotNull(activeLive())
        assertFalse(fallbackLive.extras.getBoolean("android.requestPromotedOngoing", false))

        // Re-enabling the SuperX channel restores 4101 and contracts id=2 back to compact single-line.
        manager.getNotificationChannel(VivoSuperX.CHANNEL_ID)!!.importance = NotificationManager.IMPORTANCE_HIGH
        now = now.plusSeconds(11)
        notifications.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertTrue(superx.isMirroring("collie-live/$scope"))
        assertNull(activeLive())
        assertTrue(activeKeepAlive()?.actions.isNullOrEmpty())
    }

    @Test
    fun disablingXiaomiFocusDegradesToFallbackAndRecoversWhenReEnabled() {
        var focusAllowed = true
        val notifications = LiveNotifications(
            context = app,
            nowProvider = { start },
            superxIsland = inactiveSuperX(),
            canPromoteProvider = { true },
            focusAllowedProvider = { focusAllowed },
            romProvider = { PhoneRom.HYPER_OS },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        val runningSnap = Dashboard(
            tasks = listOf(TaskItem("tasks/a.md", title = "任务 A", status = "work", updatedAt = start)),
            openTaskCount = 1,
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )

        notifications.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertTrue(requireNotNull(activeLive()).extras.getBoolean("android.requestPromotedOngoing", false))
        assertTrue(activeKeepAlive()?.actions.isNullOrEmpty())
        assertEquals(true, notifications.permissionStatus().focusAllowed)

        // Focus turned OFF with keep-alive ON -> withdraws id=1 and upgrades id=2 to InboxStyle.
        focusAllowed = false
        assertEquals(false, notifications.permissionStatus().focusAllowed)
        notifications.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertNull(activeLive())
        assertEquals(listOf("打开 Duomu", "看最新任务"), activeKeepAlive()?.actions?.map { it.title.toString() })

        // Focus OFF with keep-alive OFF -> downgrades id=1 to non-promoted ordinary notification.
        notifications.render(runningSnap, scope, keepAliveRunning = false, offline = false)
        val ordinary = requireNotNull(activeLive())
        assertFalse(ordinary.extras.getBoolean("android.requestPromotedOngoing", false))

        // Focus turned back ON -> restores promoted id=1 and contracts id=2.
        focusAllowed = true
        notifications.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertTrue(requireNotNull(activeLive()).extras.getBoolean("android.requestPromotedOngoing", false))
        assertTrue(activeKeepAlive()?.actions.isNullOrEmpty())
    }

    @Test
    fun promotionSwitchIsReportedOnlyOnColorOs() {
        var promotionAllowed = false
        fun status(rom: PhoneRom) = LiveNotifications(
            context = app,
            nowProvider = { start },
            superxIsland = inactiveSuperX(),
            promotionAllowedProvider = { promotionAllowed },
            romProvider = { rom },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        ).permissionStatus()

        assertEquals(false, status(PhoneRom.COLOR_OS).promotionAllowed)
        promotionAllowed = true
        assertEquals(true, status(PhoneRom.COLOR_OS).promotionAllowed)
        PhoneRom.entries.filter { it != PhoneRom.COLOR_OS }.forEach { assertNull(status(it).promotionAllowed) }
    }

    @Test
    fun colorOsPromotionSwitchIgnoresDisabledOrMinLiveChannelWhilePostingStillChecksEligibility() {
        val notifications = LiveNotifications(
            context = app,
            nowProvider = { start },
            superxIsland = inactiveSuperX(),
            canPromoteProvider = { StandardLiveNotification.canPromote(it) { true } },
            promotionAllowedProvider = { true },
            romProvider = { PhoneRom.COLOR_OS },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        val runningSnap = Dashboard(
            tasks = listOf(TaskItem("tasks/coloros.md", title = "ColorOS channel check", status = "work", updatedAt = start)),
            openTaskCount = 1,
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )

        // Ensure LIVE_CHANNEL is created first, then restrict it to IMPORTANCE_NONE and IMPORTANCE_MIN.
        notifications.permissionStatus()

        requireNotNull(manager.getNotificationChannel(LIVE_CHANNEL)).importance = NotificationManager.IMPORTANCE_NONE
        val disabledStatus = notifications.permissionStatus()
        assertEquals(true, disabledStatus.promotionAllowed)
        assertEquals(false, disabledStatus.liveChannelVisible)
        assertFalse(StandardLiveNotification.canPromote(manager) { true })
        val disabledReadiness = PhoneReadiness(
            notifications = disabledStatus,
            batteryUnrestricted = true,
            backgroundRestricted = false,
            previousExit = BackgroundExit.NONE,
            rom = PhoneRom.COLOR_OS,
        )
        assertFalse(disabledReadiness.promotionNeedsAttention(liveEnabled = true))
        assertTrue(disabledReadiness.liveChannelNeedsAttention(liveEnabled = true))
        notifications.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertNull(activeLive())

        requireNotNull(manager.getNotificationChannel(LIVE_CHANNEL)).importance = NotificationManager.IMPORTANCE_MIN
        val minStatus = notifications.permissionStatus()
        assertEquals(true, minStatus.promotionAllowed)
        assertEquals(true, minStatus.liveChannelVisible)
        assertFalse(StandardLiveNotification.canPromote(manager) { true })
        val minReadiness = disabledReadiness.copy(notifications = minStatus)
        assertFalse(minReadiness.promotionNeedsAttention(liveEnabled = true))
        assertFalse(minReadiness.hasSelfCheckIssues(remindersEnabled = true, keepAliveEnabled = true, liveEnabled = true))
        notifications.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertNull(activeLive())

        requireNotNull(manager.getNotificationChannel(LIVE_CHANNEL)).importance = NotificationManager.IMPORTANCE_LOW
        assertTrue(StandardLiveNotification.canPromote(manager) { true })
        notifications.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertTrue(requireNotNull(activeLive()).extras.getBoolean("android.requestPromotedOngoing", false))
    }
}
