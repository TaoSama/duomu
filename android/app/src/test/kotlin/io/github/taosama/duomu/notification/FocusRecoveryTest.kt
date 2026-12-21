package io.github.taosama.duomu.notification

import android.Manifest
import android.app.Application
import android.app.Notification
import android.app.NotificationManager
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.TaskItem
import io.github.taosama.duomu.notification.vivo.VivoSuperXNotifier
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import java.time.Instant

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class FocusRecoveryTest {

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

    @Test
    fun xiaomiFocusRecoveryBacksOffAndRetriesThenResetsWhenReadmitted() {
        var now = start
        var focusKeys: Set<String> = emptySet()
        val notifications = LiveNotifications(
            context = app,
            nowProvider = { now },
            superxIsland = inactiveSuperX(),
            canPromoteProvider = { true },
            focusAllowedProvider = { true },
            focusKeysProvider = { focusKeys },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        fun snap(at: Instant) = Dashboard(
            tasks = listOf(TaskItem("tasks/a.md", title = "背景任务", summary = "执行检查", status = "work", updatedAt = start)),
            openTaskCount = 1,
            pendingFetchedAt = at,
            stateFetchedAt = at,
            tasksFetchedAt = at,
            completedFetchedAt = at,
        )

        notifications.render(snap(start), scope, keepAliveRunning = false, offline = false)
        val liveSbn = requireNotNull(
            manager.activeNotifications.firstOrNull { it.tag == "collie-live/$scope" && it.id == 1 },
        )
        liveSbn.notification.flags = liveSbn.notification.flags or Notification.FLAG_PROMOTED_ONGOING
        focusKeys = setOf(liveSbn.key)
        notifications.render(snap(start), scope, keepAliveRunning = false, offline = false)
        assertTrue(activeLive() === liveSbn.notification)

        // Dropped from focus_notifs -> immediate 1st recovery attempt.
        focusKeys = emptySet()
        notifications.render(snap(start), scope, keepAliveRunning = false, offline = false)
        val firstRecovery = requireNotNull(activeLive())
        assertTrue(firstRecovery !== liveSbn.notification)

        // Inside 2-minute backoff -> no repost loop, and render returns the 2-minute retry deadline.
        now = start.plusSeconds(119)
        val deadline = notifications.render(snap(start), scope, keepAliveRunning = false, offline = false)
        assertTrue(activeLive() === firstRecovery)
        assertEquals(start.plusSeconds(120), deadline)

        // At +2 minutes -> retries recovery instead of permanent lock.
        now = start.plusSeconds(120)
        notifications.render(snap(now), scope, keepAliveRunning = false, offline = false)
        val secondRecovery = requireNotNull(activeLive())
        assertTrue("focus recovery must retry after initial backoff", secondRecovery !== firstRecovery)

        // Next backoff doubles to 4 minutes (+239s still suppressed, +240s retries).
        now = start.plusSeconds(120 + 239)
        notifications.render(snap(now), scope, keepAliveRunning = false, offline = false)
        assertTrue(activeLive() === secondRecovery)

        now = start.plusSeconds(120 + 240)
        notifications.render(snap(now), scope, keepAliveRunning = false, offline = false)
        val thirdRecovery = requireNotNull(activeLive())
        assertTrue("focus recovery must retry after doubled backoff", thirdRecovery !== secondRecovery)

        // Re-entering focus_notifs resets backoff so a subsequent drop recovers immediately.
        val currentSbn = requireNotNull(manager.activeNotifications.firstOrNull { it.tag == "collie-live/$scope" && it.id == 1 })
        focusKeys = setOf(currentSbn.key)
        notifications.render(snap(now), scope, keepAliveRunning = false, offline = false)
        focusKeys = emptySet()
        notifications.render(snap(now), scope, keepAliveRunning = false, offline = false)
        assertTrue("re-entering focus_notifs resets backoff immediately", activeLive() !== thirdRecovery)
    }
}
