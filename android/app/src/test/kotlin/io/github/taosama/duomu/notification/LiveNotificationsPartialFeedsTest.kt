package io.github.taosama.duomu.notification

import android.Manifest
import android.app.Application
import android.app.Notification
import android.app.NotificationManager
import io.github.taosama.duomu.data.BlockedPane
import io.github.taosama.duomu.data.CompletedItem
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.NodeItem
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.data.TaskItem
import io.github.taosama.duomu.notification.vivo.VivoSuperXNotifier
import org.junit.Assert.assertEquals
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import java.time.Instant

/** #5 A: a secondary feed failing keeps the fresh island and omits only the counts it owns. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class LiveNotificationsPartialFeedsTest {
    private val app get() = RuntimeEnvironment.getApplication()
    private val scope = "c".repeat(64)
    private val start = Instant.parse("2026-12-06T03:46:00Z")
    private var now = start
    private var canPromote = true
    private val notifications by lazy {
        LiveNotifications(
            context = app,
            nowProvider = { now },
            superxIsland = VivoSuperXNotifier(app, supportProbe = { false }),
            canPromoteProvider = { canPromote },
            focusAllowedProvider = { null },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
    }

    @Before
    fun grantNotifications() {
        Shadows.shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
    }

    private fun active(tag: String?, id: Int): Notification? =
        app.getSystemService(NotificationManager::class.java).activeNotifications
            .firstOrNull { it.tag == tag && it.id == id }?.notification

    private fun live() = active("collie-live/$scope", 1)
    private fun keepAlive() = active(null, KeepAliveNotificationViews.NOTIFICATION_ID)
    private fun text(notification: Notification?) = notification?.extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString()

    @Test
    fun freshDecisionKeepsIslandWhenTaskAndStateSamplesAreMissing() {
        val snapshot = Dashboard(
            pending = listOf(PendingDecision("e42", summary = "确认发版", check = true)),
            blocked = listOf(BlockedPane(id = "old-pane", title = "旧会话")),
            tasks = listOf(TaskItem("tasks/old.md", title = "过期任务", status = "work")),
            openTaskCount = 7,
            completed = listOf(CompletedItem("tasks/done/a.md", "完成 1", start)),
            pendingFetchedAt = start,
            completedFetchedAt = start,
        )
        notifications.render(snapshot, scope, keepAliveRunning = true)
        assertEquals("待确认 1", requireNotNull(live()).shortCriticalText)
        assertEquals("待确认 1 · 今日完成 1", text(keepAlive()))

        canPromote = false
        notifications.render(snapshot, scope, keepAliveRunning = true)
        val fallback = requireNotNull(keepAlive())
        assertEquals(
            listOf("待确认 1 · 今日完成 1"),
            fallback.extras.getCharSequenceArray(Notification.EXTRA_TEXT_LINES)?.map(CharSequence::toString),
        )
        // Recent tasks and 看最新任务 come only from a fresh TASKS sample.
        assertEquals(listOf("打开 Duomu"), fallback.actions?.map { it.title.toString() })

        notifications.render(snapshot.copy(pending = emptyList()), scope, keepAliveRunning = true)
        assertEquals("今日完成 1", text(keepAlive()))
    }

    @Test
    fun runningMetadataDropsExpiredCountsAndRestoresThemWithoutRemovingTheIsland() {
        val snapshot = Dashboard(
            tasks = listOf(TaskItem("tasks/a.md", title = "任务 A", status = "work", updatedAt = start)),
            openTaskCount = 11,
            nodes = List(7) { NodeItem("n$it", "node $it", online = true) },
            stateAvailable = true,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start.minus(noticeFreshness).plusSeconds(1),
        )
        assertEquals(start.plusSeconds(1), notifications.render(snapshot, scope))
        assertEquals("进行中 11 · 今日完成 0 · 在线 7/7", text(live()))

        now = start.plusSeconds(1)
        notifications.render(snapshot, scope)
        assertEquals("进行中 11 · 在线 7/7", text(live()))

        // state.ok=false: the last good sample no longer proves who is online.
        notifications.render(snapshot.copy(stateAvailable = false), scope)
        assertEquals("进行中 11", text(live()))

        notifications.render(snapshot.copy(completedFetchedAt = now), scope)
        assertEquals("进行中 11 · 今日完成 0 · 在线 7/7", text(live()))
    }
}
