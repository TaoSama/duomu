package io.github.taosama.duomu.notification.vivo

import android.app.Application
import android.app.KeyguardManager
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Intent
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.notification.DecisionNotificationActivity
import io.github.taosama.duomu.notification.Notice
import io.github.taosama.duomu.notification.NoticeKind
import io.github.taosama.duomu.notification.decisionActionUri
import io.github.taosama.duomu.notification.isDeviceLocked
import io.github.taosama.duomu.sync.DecisionAction
import io.github.taosama.duomu.ui.Routes
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.time.Instant

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], manifest = Config.NONE, application = Application::class)
class VivoSuperXCleanupTest {
    private val app get() = RuntimeEnvironment.getApplication()
    private val manager get() = requireNotNull(app.getSystemService(NotificationManager::class.java))
    private val scope = "f".repeat(64)
    private val tag = "collie-live/$scope"
    private val now = Instant.parse("2026-12-07T06:00:00Z")

    private fun postOrphanCarrier() {
        manager.createNotificationChannel(
            NotificationChannel(VivoSuperX.CHANNEL_ID, "Collie", NotificationManager.IMPORTANCE_HIGH),
        )
        val orphan = Notification.Builder(app, VivoSuperX.CHANNEL_ID)
            .setSmallIcon(android.R.drawable.ic_dialog_info)
            .setContentTitle("Collie")
            .setContentText("待确认 1")
            .build()
        manager.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, orphan)
        assertEquals(1, activeSuperXCount())
    }

    private fun activeSuperXCount(): Int = manager.activeNotifications.count {
        it.tag == VivoSuperX.TAG && it.id == VivoSuperX.NOTIFICATION_ID
    }

    @Test
    fun showNotifyIsFalseForBothButtonAndFocusTemplates() {
        val posts = mutableListOf<Notification>()
        var clock = now
        val notifier = VivoSuperXNotifier(
            context = app,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> true },
            cardPoster = { mgr, notification ->
                posts += notification
                mgr.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
            },
            throttle = SuperXThrottle(app) { clock },
            nowProvider = { clock },
        )
        val decision = Notice(
            key = "decision:e10",
            kind = NoticeKind.Decision,
            route = Routes.decision("e10")!!,
            fetchedAt = clock,
            updatedAt = clock,
            title = "批准接入",
            summary = "确认接入",
            pending = PendingDecision("e10", summary = "确认接入", options = listOf("同意", "拒绝")),
        )
        assertEquals(SuperXPublishOutcome.POSTED, notifier.publishLive(tag, decision, scope, "待确认 1"))
        assertFalse(posts.last().extras.getBoolean(VivoSuperX.PREFIX + "showNotify", true))
        assertEquals(VivoSuperX.DISPLAY_BIT_STATUS_BAR, posts.last().extras.getInt(VivoSuperX.PREFIX + "displays"))

        clock = clock.plusSeconds(11)
        val running = Notice(
            key = "running:groups",
            kind = NoticeKind.Running,
            route = Routes.home(),
            fetchedAt = clock,
            updatedAt = clock,
            title = "collie 1",
            summary = "任务 A",
        )
        assertEquals(SuperXPublishOutcome.POSTED, notifier.publishLive(tag, running, scope, "进行中 1"))
        assertFalse(posts.last().extras.getBoolean(VivoSuperX.PREFIX + "showNotify", true))
        assertEquals(VivoSuperX.DISPLAY_BIT_STATUS_BAR, posts.last().extras.getInt(VivoSuperX.PREFIX + "displays"))
    }

    @Test
    fun restartedProcessClearsOrphan4101OnTransientWithdrawIdleBoundaryAndHandoffExpired() {
        val posts = mutableListOf<Notification>()
        fun freshNotifier(throttle: SuperXThrottle = SuperXThrottle(app) { now }) = VivoSuperXNotifier(
            context = app,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> true },
            cardPoster = { mgr, notification ->
                posts += notification
                mgr.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
            },
            throttle = throttle,
            nowProvider = { now },
        )

        // 1. Offline/stale withdrawal after restart emits END(2) with advancing record and cancels carrier.
        postOrphanCarrier()
        freshNotifier().withdrawTransient()
        assertEquals(0, activeSuperXCount())
        assertEquals(1, posts.size)
        assertEquals(VivoSuperX.OPERATION_END, posts[0].extras.getInt(VivoSuperX.PREFIX + "operation"))
        assertEquals(1, posts[0].extras.getInt(VivoSuperX.PREFIX + "changedRecord"))

        // Withdrawing again with no orphan present must not emit spurious END posts.
        freshNotifier().withdrawTransient()
        assertEquals(1, posts.size)

        // 2. Idle boundary after restart emits END(2) with strictly greater record and cancels carrier.
        postOrphanCarrier()
        freshNotifier().onIdleBoundary()
        assertEquals(0, activeSuperXCount())
        assertEquals(2, posts.size)
        assertEquals(VivoSuperX.OPERATION_END, posts[1].extras.getInt(VivoSuperX.PREFIX + "operation"))
        assertEquals(2, posts[1].extras.getInt(VivoSuperX.PREFIX + "changedRecord"))

        // 3. Persisted 8h HANDOFF_EXPIRED after restart emits END(2), cancels carrier, and degrades.
        val throttle = SuperXThrottle(app) { now }
        throttle.forceExpire(scope)
        postOrphanCarrier()
        val running = Notice(
            key = "running:groups",
            kind = NoticeKind.Running,
            route = Routes.home(),
            fetchedAt = now,
            updatedAt = now,
            title = "collie 1",
            summary = "任务 A",
        )
        assertEquals(
            SuperXPublishOutcome.DEGRADED,
            freshNotifier(throttle).publishLive(tag, running, scope, "进行中 1", now = now),
        )
        assertEquals(0, activeSuperXCount())
        assertEquals(3, posts.size)
        assertEquals(VivoSuperX.OPERATION_END, posts[2].extras.getInt(VivoSuperX.PREFIX + "operation"))
        assertEquals(3, posts[2].extras.getInt(VivoSuperX.PREFIX + "changedRecord"))

        // 4. Unsupported builds do not post or cancel anything on withdraw/idle.
        postOrphanCarrier()
        val unsupported = VivoSuperXNotifier(app, supportProbe = { false })
        unsupported.withdrawTransient()
        unsupported.onIdleBoundary()
        assertEquals(1, activeSuperXCount())
        assertEquals(3, posts.size)
    }

    @Test
    fun superXDecisionButtonUsesDirectActivityPendingIntentWithoutBroadcastTrampoline() {
        val action = DecisionAction("e42", "同意")
        val pending = shadowOf(superXDecisionPendingIntent(app, scope, action, 0))
        assertTrue(pending.isActivity)
        assertFalse(pending.isBroadcast)
        assertEquals(DecisionNotificationActivity::class.java.name, pending.savedIntent.component?.className)
        assertEquals(decisionActionUri(scope, action), pending.savedIntent.data)
        assertEquals("同意", pending.savedIntent.getStringExtra("choice"))
        assertTrue(pending.savedIntent.flags and Intent.FLAG_ACTIVITY_NEW_TASK != 0)
    }

    @Test
    fun deviceLockCheckOnlyRequiresCredentialLockAndIgnoresKeyguardExitAnimation() {
        val keyguard = requireNotNull(app.getSystemService(KeyguardManager::class.java))
        shadowOf(keyguard).setKeyguardLocked(true)
        shadowOf(keyguard).setIsDeviceLocked(false)
        assertFalse("keyguard-only state (swipe or exit animation) must not block decision submit", isDeviceLocked(app))

        shadowOf(keyguard).setIsDeviceLocked(true)
        assertTrue("credential-locked device must require unlock before submit", isDeviceLocked(app))

        shadowOf(keyguard).setIsDeviceLocked(false)
        assertFalse(isDeviceLocked(app))
    }
}
