package io.github.taosama.duomu.notification

import android.Manifest
import android.app.Application
import android.app.Notification
import android.app.NotificationManager
import android.provider.Settings
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.data.ProjectItem
import io.github.taosama.duomu.data.TaskItem
import io.github.taosama.duomu.diagnostics.PhoneRom
import io.github.taosama.duomu.notification.vivo.SUPERX_MAX_SESSION_DURATION
import io.github.taosama.duomu.notification.vivo.SuperXThrottle
import io.github.taosama.duomu.notification.vivo.VivoSuperX
import io.github.taosama.duomu.notification.vivo.VivoSuperXNotifier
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
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import java.time.Duration
import java.time.Instant

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class LiveNotificationsTest {

    private val app get() = RuntimeEnvironment.getApplication()
    private val manager get() = app.getSystemService(NotificationManager::class.java)
    private val scope = "c".repeat(64)
    private val start = Instant.parse("2026-12-06T03:46:00Z")

    @Before
    fun grantNotificationPermission() {
        Shadows.shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
    }

    private fun inactiveSuperX(): VivoSuperXNotifier = VivoSuperXNotifier(
        context = app,
        supportProbe = { false },
        sceneRegistrar = { _, _ -> false },
        cardPoster = { _, _ -> },
    )

    private fun activeLive(): Notification? =
        manager.activeNotifications.firstOrNull { it.tag == "collie-live/$scope" && it.id == 1 }?.notification

    private fun activeKeepAlive(): Notification? =
        manager.activeNotifications.firstOrNull { it.tag == null && it.id == KeepAliveNotificationViews.NOTIFICATION_ID }?.notification

    private fun activeReminders(): List<Notification> =
        manager.activeNotifications.filter { it.tag?.startsWith("collie-pending/") == true && it.id == 1 }
            .map { it.notification }

    @Test
    fun freshStaleOfflineAndIdleDriveIslandWithdrawalAndFixedTitleNativeId2() {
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
        val freshSnapshot = Dashboard(
            pending = listOf(PendingDecision("e42", summary = "确认发版", at = start, check = true)),
            tasks = listOf(TaskItem("tasks/a.md", title = "任务 A", status = "work", updatedAt = start)),
            openTaskCount = 1,
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )

        // 1. Fresh render posts id=1 island + compact native id=2 (fixed title, no RemoteViews).
        notifications.render(freshSnapshot, scope, keepAliveRunning = true, offline = false)
        val freshLive = requireNotNull(activeLive())
        assertEquals("确认发版", freshLive.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        assertEquals("待确认 1", freshLive.shortCriticalText)
        assertEquals(1, freshLive.actions?.size)
        val freshBar = requireNotNull(activeKeepAlive())
        assertNull(freshBar.contentView)
        assertNull("Xiaomi id=2 keeps fixed App icon", freshBar.getLargeIcon())
        assertEquals("Duomu 正在后台同步", freshBar.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        assertEquals("待确认 1 · 进行中 1 · 今日完成 0", freshBar.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString())

        // 2. Offline: withdraws id=1 completely; id=2 keeps fixed title & shows waiting-reconnect copy.
        notifications.render(freshSnapshot, scope, keepAliveRunning = true, offline = true)
        assertNull("offline must withdraw id=1", activeLive())
        val offlineBar = requireNotNull(activeKeepAlive())
        assertEquals("Duomu 正在后台同步", offlineBar.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        assertEquals(app.getString(R.string.ka_body_offline), offlineBar.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString())

        // 3. Online but past freshness window: withdraws id=1; id=2 shows stale copy.
        now = start.plus(noticeFreshness).plusSeconds(1)
        notifications.render(freshSnapshot, scope, keepAliveRunning = true, offline = false)
        assertNull("stale notice must withdraw id=1", activeLive())
        val staleBar = requireNotNull(activeKeepAlive())
        assertEquals("Duomu 正在后台同步", staleBar.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        assertEquals(
            app.getString(R.string.ka_body_stale, noticeFreshness.toMinutes()),
            staleBar.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString(),
        )

        // 4. Authoritative empty snapshot (idle): withdraws id=1; id=2 shows idle copy.
        val emptyFresh = Dashboard(
            stateAvailable = true,
            pendingFetchedAt = now.plusSeconds(10),
            stateFetchedAt = now.plusSeconds(10),
            tasksFetchedAt = now.plusSeconds(10),
            completedFetchedAt = now.plusSeconds(10),
        )
        now = now.plusSeconds(10)
        notifications.render(emptyFresh, scope, keepAliveRunning = true, offline = false)
        assertNull(activeLive())
        assertEquals(
            "空闲 · 在线 0/0 · 今日完成 0",
            activeKeepAlive()?.extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString(),
        )
    }

    @Test
    fun xiaomiProbeFailWithdrawsId1AndUpgradesId2ToInboxStyleThenRestoresOnPromote() {
        var promotionAllowed = false
        val notifications = LiveNotifications(
            context = app,
            nowProvider = { start },
            superxIsland = inactiveSuperX(),
            canPromoteProvider = { promotionAllowed },
            romProvider = { PhoneRom.HYPER_OS },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        val collie = ProjectItem("p-collie", "collie")
        val snapshot = Dashboard(
            tasks = listOf(
                TaskItem("tasks/a.md", title = "android-keepalive", projects = listOf(collie), status = "work", updatedAt = start),
            ),
            openTaskCount = 1,
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )

        // Probe failed: id=1 is withdrawn completely, id=2 upgrades to InboxStyle with 2 actions.
        notifications.render(snapshot, scope, keepAliveRunning = true, offline = false)
        assertNull("probe fail must not leave an ordinary id=1", activeLive())
        val fallbackBar = requireNotNull(activeKeepAlive())
        assertEquals(listOf("打开 Duomu", "看最新任务"), fallbackBar.actions?.map { it.title.toString() })
        val lines = fallbackBar.extras.getCharSequenceArray(Notification.EXTRA_TEXT_LINES)?.map { it.toString() }.orEmpty()
        assertEquals("待确认 0 · 待回复 0 · 进行中 1 · 今日完成 0", lines.first())

        // Probe passes: id=1 posts promoted BigTextStyle, id=2 contracts to compact single-line.
        promotionAllowed = true
        notifications.render(snapshot, scope, keepAliveRunning = true, offline = false)
        val promoted = requireNotNull(activeLive())
        assertTrue(promoted.extras.getBoolean("android.requestPromotedOngoing", false))
        assertEquals("进行中 1", promoted.shortCriticalText)
        assertEquals("collie 1", promoted.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        val compactBar = requireNotNull(activeKeepAlive())
        assertTrue("compact id=2 omits fallback actions when island is active", compactBar.actions.isNullOrEmpty())
    }

    @Test
    fun unchangedEligibilityDoesNotCancelOrRepostOnRepeatedRenders() {
        val notifications = LiveNotifications(
            context = app,
            nowProvider = { start },
            superxIsland = inactiveSuperX(),
            canPromoteProvider = { true },
            focusAllowedProvider = { true },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        val snapshot = Dashboard(
            tasks = listOf(TaskItem("tasks/a.md", title = "背景任务", summary = "执行检查", status = "work", updatedAt = start)),
            openTaskCount = 1,
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )

        notifications.render(snapshot, scope, keepAliveRunning = false, offline = false)
        val firstPosted = requireNotNull(activeLive())
        firstPosted.flags = firstPosted.flags or Notification.FLAG_PROMOTED_ONGOING
        notifications.render(snapshot, scope, keepAliveRunning = false, offline = false)
        notifications.render(snapshot, scope, keepAliveRunning = false, offline = false)
        assertTrue(activeLive() === firstPosted)
    }

    @Test
    fun xiaomiFocusRecoveryDetectsDroppedIslandKeyWithoutIntermediateRender() {
        var focusKeys: Set<String> = emptySet()
        val notifications = LiveNotifications(
            context = app,
            nowProvider = { start },
            superxIsland = inactiveSuperX(),
            canPromoteProvider = { true },
            focusAllowedProvider = { true },
            focusKeysProvider = { focusKeys },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        val snapshot = Dashboard(
            tasks = listOf(TaskItem("tasks/a.md", title = "背景任务", summary = "执行检查", status = "work", updatedAt = start)),
            openTaskCount = 1,
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )

        notifications.render(snapshot, scope, keepAliveRunning = false, offline = false)
        val liveSbn = requireNotNull(
            manager.activeNotifications.firstOrNull { it.tag == "collie-live/$scope" && it.id == 1 },
        )
        liveSbn.notification.flags = liveSbn.notification.flags or Notification.FLAG_PROMOTED_ONGOING
        focusKeys = setOf(liveSbn.key)
        notifications.render(snapshot, scope, keepAliveRunning = false, offline = false)
        assertTrue(activeLive() === liveSbn.notification)

        // Focus toggled OFF -> ON with zero intermediate renders: focus_notifs no longer has key.
        focusKeys = emptySet()
        notifications.render(snapshot, scope, keepAliveRunning = false, offline = false)
        val recovered = requireNotNull(activeLive())
        assertTrue(recovered !== liveSbn.notification)
        assertEquals("collie-live:$scope", recovered.group)
        assertEquals(Notification.GROUP_ALERT_SUMMARY, recovered.groupAlertBehavior)
        assertEquals(0, recovered.flags and Notification.FLAG_GROUP_SUMMARY)

        // Guard prevents repost loops; re-entering focus_notifs resets guard.
        notifications.render(snapshot, scope, keepAliveRunning = false, offline = false)
        assertTrue(activeLive() === recovered)
    }

    @Test
    fun queryXiaomiFocusKeysParsesHyperOsSecureSetting() {
        assertNull(queryXiaomiFocusKeys(app))
        Settings.System.putInt(app.contentResolver, "notification_focus_protocol", 3)
        Settings.Secure.putString(
            app.contentResolver,
            "focus_notifs",
            """["0|io.github.taosama.collie.dev|1|collie-live\/abc|10393"]""",
        )
        assertEquals(
            setOf("0|io.github.taosama.collie.dev|1|collie-live/abc|10393"),
            queryXiaomiFocusKeys(app),
        )
    }

    @Test
    fun vivo4101ThrottledAnomalyPostsFallbackReminderAnd8hCeilingHandsOffToId2() {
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
            // Realistic Android 16 OriginOS 6 path: canPostPromotedNotifications() is true.
            canPromoteProvider = { true },
            romProvider = { PhoneRom.ORIGIN_OS },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        val runningTask = TaskItem("tasks/a.md", title = "任务 A", status = "work", updatedAt = start)
        val runningSnap = Dashboard(
            tasks = listOf(runningTask),
            openTaskCount = 1,
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )

        // 1. t=0: SuperX 4101 posts running card; id=2 stays compact native with vivo brand icon.
        notifications.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertEquals(1, superxPosts.size)
        assertEquals(VivoSuperX.OPERATION_CREATE, superxPosts[0].extras.getInt(VivoSuperX.PREFIX + "operation"))
        assertEquals(R.mipmap.ic_collie, activeKeepAlive()?.getLargeIcon()?.resId)
        assertTrue(activeKeepAlive()?.actions.isNullOrEmpty())

        // 2. t=+3s (inside 10s throttle window): new anomaly triggers independent collie_pending fallback!
        now = start.plusSeconds(3)
        val anomalyTask = TaskItem("tasks/lost.md", title = "devbox-workers-gone", status = "offline", updatedAt = now)
        val anomalySnap = runningSnap.copy(
            tasks = listOf(runningTask, anomalyTask),
            openTaskCount = 2,
            pendingFetchedAt = now,
            stateFetchedAt = now,
            tasksFetchedAt = now,
            completedFetchedAt = now,
        )
        notifications.render(anomalySnap, scope, keepAliveRunning = true, offline = false)
        assertEquals("4101 must remain throttled inside 10s window", 1, superxPosts.size)
        val reminders = activeReminders()
        assertEquals("new anomaly inside 10s window must fire native fallback reminder", 1, reminders.size)
        assertEquals("devbox-workers-gone 异常", reminders.single().extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        assertTrue(reminders.single().actions.isNullOrEmpty())

        // 3. t=+7h55m: 8h ceiling reached -> 4101 emits END, NO ordinary id=1 is posted even
        //    though canPromote=true, and id=2 immediately upgrades to full InboxStyle!
        now = start.plus(SUPERX_MAX_SESSION_DURATION)
        val at8hSnap = runningSnap.copy(
            pendingFetchedAt = now,
            stateFetchedAt = now,
            tasksFetchedAt = now,
            completedFetchedAt = now,
        )
        notifications.render(at8hSnap, scope, keepAliveRunning = true, offline = false)
        assertEquals(VivoSuperX.OPERATION_END, superxPosts.last().extras.getInt(VivoSuperX.PREFIX + "operation"))
        assertNull("vivo 8h handoff must not post ordinary id=1 even when canPromote=true", activeLive())
        assertEquals(listOf("打开 Duomu", "看最新任务"), activeKeepAlive()?.actions?.map { it.title.toString() })

        // 4. Turning keep-alive OFF after 8h handoff (DEGRADED, no id=2): fall back to a
        //    non-promoted native BigTextStyle id=1 so running tasks stay visible (ccx B-r3 P2).
        notifications.render(at8hSnap, scope, keepAliveRunning = false, offline = false)
        assertNull(activeKeepAlive())
        val degradedLive = requireNotNull(activeLive())
        assertFalse(degradedLive.extras.getBoolean("android.requestPromotedOngoing", false))
        assertTrue((degradedLive.flags and Notification.FLAG_ONGOING_EVENT) != 0)
        assertEquals("未识别项目 1", degradedLive.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())

        // Re-enabling keep-alive withdraws id=1 again and hands back to id=2 InboxStyle.
        notifications.render(at8hSnap, scope, keepAliveRunning = true, offline = false)
        assertNull(activeLive())
        assertEquals(listOf("打开 Duomu", "看最新任务"), activeKeepAlive()?.actions?.map { it.title.toString() })
    }

    @Test
    fun xiaomiAndNonSuperXAnomaliesDoNotFireExtraPendingReminder() {
        val notifications = LiveNotifications(
            context = app,
            nowProvider = { start },
            superxIsland = inactiveSuperX(),
            canPromoteProvider = { true },
            romProvider = { PhoneRom.HYPER_OS },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        val anomalyTask = TaskItem("tasks/lost.md", title = "devbox-workers-gone", status = "offline", updatedAt = start)
        val snapshot = Dashboard(
            tasks = listOf(anomalyTask),
            openTaskCount = 1,
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )

        notifications.render(snapshot, scope, keepAliveRunning = true, offline = false)
        assertNotNull("Xiaomi island id=1 should display the exclusive anomaly", activeLive())
        assertEquals("异常 1", activeLive()?.shortCriticalText?.toString())
        assertTrue(
            "Xiaomi / non-SuperX devices must not fire an extra collie_pending reminder for anomalies",
            activeReminders().isEmpty(),
        )
        assertNull("Xiaomi id=2 keeps fixed App icon without largeIcon override", activeKeepAlive()?.getLargeIcon())
    }

    @Test
    fun vivoStandardBuildWithdrawsId1AndUpgradesId2ToInboxStyleEvenWhenCanPromoteIsTrue() {
        val notifications = LiveNotifications(
            context = app,
            nowProvider = { start },
            superxIsland = inactiveSuperX(),
            canPromoteProvider = { true },
            romProvider = { PhoneRom.ORIGIN_OS },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        val runningTask = TaskItem("tasks/a.md", title = "任务 A", status = "work", updatedAt = start)
        val snapshot = Dashboard(
            tasks = listOf(runningTask),
            openTaskCount = 1,
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )

        notifications.render(snapshot, scope, keepAliveRunning = true, offline = false)
        assertNull("vivo standard APK without 4101 must not leave an ordinary id=1 card", activeLive())
        assertEquals(
            listOf("打开 Duomu", "看最新任务"),
            activeKeepAlive()?.actions?.map { it.title.toString() },
        )
        assertEquals(R.mipmap.ic_collie, activeKeepAlive()?.getLargeIcon()?.resId)
        assertTrue("vivo standard APK without 4101 must not emit extra anomaly reminders", activeReminders().isEmpty())

        // Turning keep-alive OFF withdraws id=2, so vivo standard APK falls back to a non-promoted
        // native BigTextStyle id=1 to keep running tasks visible (ccx B-r2 P2).
        notifications.render(snapshot, scope, keepAliveRunning = false, offline = false)
        assertNull(activeKeepAlive())
        val fallbackLive = requireNotNull(activeLive())
        assertFalse(fallbackLive.extras.getBoolean("android.requestPromotedOngoing", false))
        assertTrue((fallbackLive.flags and Notification.FLAG_ONGOING_EVENT) != 0)
        assertEquals("未识别项目 1", fallbackLive.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())

        // Re-enabling keep-alive withdraws id=1 again and hands back to id=2 InboxStyle.
        notifications.render(snapshot, scope, keepAliveRunning = true, offline = false)
        assertNull(activeLive())
        assertEquals(
            listOf("打开 Duomu", "看最新任务"),
            activeKeepAlive()?.actions?.map { it.title.toString() },
        )
    }

    @Test
    fun channelsKeepExistingIdsAndImportancesAndPermissionLossDoesNotPoisonBarSignature() {
        val notifications = LiveNotifications(
            context = app,
            nowProvider = { start },
            superxIsland = inactiveSuperX(),
            canPromoteProvider = { false },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        val snapshot = Dashboard(
            tasks = listOf(TaskItem("tasks/a.md", title = "任务 A", status = "work", updatedAt = start)),
            openTaskCount = 1,
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )

        // Deny POST_NOTIFICATIONS -> id=2 is not posted and signature is not poisoned.
        Shadows.shadowOf(app).denyPermissions(Manifest.permission.POST_NOTIFICATIONS)
        notifications.render(snapshot, scope, keepAliveRunning = true, offline = false)
        assertNull(activeKeepAlive())

        // Re-grant POST_NOTIFICATIONS -> identical snapshot now posts id=2 cleanly.
        Shadows.shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        notifications.render(snapshot, scope, keepAliveRunning = true, offline = false)
        assertNotNull(activeKeepAlive())

        // Verify channel IDs and importances match existing baseline verbatim.
        assertEquals(NotificationManager.IMPORTANCE_LOW, manager.getNotificationChannel(KEEPALIVE_CHANNEL)?.importance)
        assertEquals(NotificationManager.IMPORTANCE_LOW, manager.getNotificationChannel(LIVE_CHANNEL)?.importance)
        assertEquals(NotificationManager.IMPORTANCE_DEFAULT, manager.getNotificationChannel(REMINDER_CHANNEL)?.importance)
    }

    @Test
    fun missingCompletedFeedOmitsOnlyItsCountWhileKeepingFreshIslandCapsule() {
        val notifications = LiveNotifications(
            context = app,
            nowProvider = { start },
            superxIsland = inactiveSuperX(),
            canPromoteProvider = { true },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        val missingCompleted = Dashboard(
            pending = listOf(PendingDecision("e42", summary = "确认发版", at = start, check = true)),
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = null,
        )
        notifications.render(missingCompleted, scope, keepAliveRunning = true, offline = false)
        assertEquals("待确认 1 · 进行中 0", activeKeepAlive()?.extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString())
        assertEquals("待确认 1", requireNotNull(activeLive()).shortCriticalText)
    }
}
