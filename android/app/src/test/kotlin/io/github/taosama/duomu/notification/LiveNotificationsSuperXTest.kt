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
import io.github.taosama.duomu.data.ProjectItem
import io.github.taosama.duomu.data.TaskItem
import io.github.taosama.duomu.diagnostics.PhoneRom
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
import java.time.Instant

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class LiveNotificationsSuperXTest {

    private val app get() = RuntimeEnvironment.getApplication()
    private val scope = "d".repeat(64)
    private val start = Instant.parse("2026-12-06T13:45:00Z")
    private val p = VivoSuperX.PREFIX

    @Before
    fun grantNotificationPermission() {
        Shadows.shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
    }

    @Test
    fun renderWiresSuperXHintCountsAndStructuredPrimaryGroupEndToEnd() {
        var now = start
        val posts = mutableListOf<Notification>()
        val superx = VivoSuperXNotifier(
            context = app,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> true },
            cardPoster = { mgr, notification ->
                posts += notification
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

        val linux = ProjectItem("p-linux", "collie", context = "~/Workspaces · linux")
        val mac = ProjectItem("p-mac", "collie", context = "~/Workspaces · mac")
        val other = ProjectItem("p-other", "herdr", context = "~/Workspaces · linux")
        val nodes = listOf(
            NodeItem("n1", "linux", online = true),
            NodeItem("n2", "mac", online = true),
            NodeItem("n3", "lab", online = false),
        )
        val completed = listOf(
            CompletedItem("tasks/done/c1.md", "完成 1", start.minusSeconds(600)),
            CompletedItem("tasks/done/c2.md", "完成 2", start.minusSeconds(300)),
        )

        // 1. Running (running:groups): status hint = 进行中, highlight = structured first group,
        //    normal = latest line, dirSubText = live_running_meta, capsule = 进行中 4.
        val runningSnap = Dashboard(
            tasks = listOf(
                TaskItem("tasks/t1.md", title = "任务浮层钉住", status = "work", updatedAt = start, projects = listOf(linux)),
                TaskItem("tasks/t2.md", title = "灵动岛对齐", status = "work", updatedAt = start.minusSeconds(60), projects = listOf(linux)),
                TaskItem("tasks/t3.md", title = "跨项目联调", status = "work", updatedAt = start.minusSeconds(120), projects = listOf(linux, other)),
                TaskItem("tasks/t4.md", title = "构建验证", status = "work", updatedAt = start.minusSeconds(180), projects = listOf(mac)),
            ),
            openTaskCount = 4,
            nodes = nodes,
            stateAvailable = true,
            completed = completed,
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )
        notifications.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        val runInfos = requireNotNull(posts.last().extras.getBundle(p + "infos"))
        val runShort = requireNotNull(posts.last().extras.getBundle(p + "shortInfos"))
        assertEquals("collie · linux", runInfos.getString(p + "infos.mainHighlightText"))
        assertEquals("进行中", runInfos.getString(p + "infos.dirAssistText"))
        assertEquals("进行中 4 · 今日完成 2 · 在线 2/3", runInfos.getString(p + "infos.dirSubText"))
        assertEquals("进行中 4", runShort.getString(p + "shortInfos.coreInfoShort"))
        assert(runInfos.getString(p + "infos.mainNormalText").orEmpty().startsWith("\n最新：任务浮层钉住"))

        // 2. Session (待你回复): status hint = 待你回复, numbered title kept verbatim.
        now = now.plusSeconds(15)
        val sessionSnap = runningSnap.copy(
            blocked = listOf(
                BlockedPane(
                    id = "pane-1",
                    title = "HyperOS 3 · 灵动岛适配",
                    summary = "确认是否继续",
                    at = now,
                ),
            ),
            pendingFetchedAt = now,
            stateFetchedAt = now,
            tasksFetchedAt = now,
            completedFetchedAt = now,
        )
        notifications.render(sessionSnap, scope, keepAliveRunning = true, offline = false)
        val sessionInfos = requireNotNull(posts.last().extras.getBundle(p + "infos"))
        assertEquals("HyperOS 3 · 灵动岛适配", sessionInfos.getString(p + "infos.mainHighlightText"))
        assertEquals("待你回复", sessionInfos.getString(p + "infos.dirAssistText"))

        // 3. Anomaly (任务异常): status hint = 任务异常, numbered title with 异常 kept verbatim.
        now = now.plusSeconds(15)
        val anomalySnap = runningSnap.copy(
            tasks = listOf(
                TaskItem("tasks/pr128.md", title = "PR 128 · 同步超时", status = "offline", updatedAt = now),
            ),
            openTaskCount = 1,
            pendingFetchedAt = now,
            stateFetchedAt = now,
            tasksFetchedAt = now,
            completedFetchedAt = now,
        )
        notifications.render(anomalySnap, scope, keepAliveRunning = true, offline = false)
        val anomalyInfos = requireNotNull(posts.last().extras.getBundle(p + "infos"))
        assertEquals("PR 128 · 同步超时 异常", anomalyInfos.getString(p + "infos.mainHighlightText"))
        assertEquals("任务异常", anomalyInfos.getString(p + "infos.dirAssistText"))

        // 4. Buttonless Decision (待你确认): status hint = 待你确认, full title kept verbatim.
        now = now.plusSeconds(15)
        val decisionSnap = runningSnap.copy(
            pending = listOf(
                PendingDecision(
                    id = "e128",
                    taskTitle = "批准 PR 128 · 生产发布？",
                    summary = "批准 PR 128 · 生产发布？",
                    at = now,
                ),
            ),
            pendingFetchedAt = now,
            stateFetchedAt = now,
            tasksFetchedAt = now,
            completedFetchedAt = now,
        )
        notifications.render(decisionSnap, scope, keepAliveRunning = true, offline = false)
        val decisionInfos = requireNotNull(posts.last().extras.getBundle(p + "infos"))
        assertEquals("批准 PR 128 · 生产发布？", decisionInfos.getString(p + "infos.mainHighlightText"))
        assertEquals("待你确认", decisionInfos.getString(p + "infos.dirAssistText"))
    }

    @Test
    fun disablingLiveRunningWithdrawsRunningIslandOnXiaomiAndSuperXWhileKeepingCountsAndDecisions() {
        var now = start
        val manager = app.getSystemService(NotificationManager::class.java)
        val posts = mutableListOf<Notification>()
        val superx = VivoSuperXNotifier(
            context = app,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> true },
            cardPoster = { mgr, notification ->
                posts += notification
                mgr.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
            },
            throttle = SuperXThrottle(app) { now },
            nowProvider = { now },
        )
        val collie = ProjectItem("p-collie", "collie")
        val runningSnap = Dashboard(
            tasks = listOf(TaskItem("tasks/t1.md", title = "构建中", status = "work", updatedAt = start, projects = listOf(collie))),
            openTaskCount = 1,
            pendingFetchedAt = start,
            stateFetchedAt = start,
            tasksFetchedAt = start,
            completedFetchedAt = start,
        )

        // 1. vivo SuperX: toggling liveRunningEnabled off immediately emits END and expands id=2.
        val vivoNotifications = LiveNotifications(
            context = app,
            nowProvider = { now },
            superxIsland = superx,
            canPromoteProvider = { true },
            romProvider = { PhoneRom.ORIGIN_OS },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        vivoNotifications.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertTrue(superx.isMirroring("collie-live/$scope"))

        vivoNotifications.setLiveRunningEnabled(false)
        vivoNotifications.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertFalse(superx.isMirroring("collie-live/$scope"))
        assertEquals(VivoSuperX.OPERATION_END, posts.last().extras.getInt(p + "operation"))
        val vivoBar = requireNotNull(
            manager.activeNotifications.firstOrNull { it.tag == null && it.id == KeepAliveNotificationViews.NOTIFICATION_ID }?.notification,
        )
        val vivoBarLines = vivoBar.extras.getCharSequenceArray(Notification.EXTRA_TEXT_LINES)?.map { it.toString() }.orEmpty()
        assertEquals("待确认 0 · 待回复 0 · 进行中 1 · 今日完成 0", vivoBarLines.first())

        // Re-enable liveRunningEnabled cleanly for Xiaomi test below.
        vivoNotifications.clear()
        vivoNotifications.setLiveRunningEnabled(true)

        // 2. Xiaomi promoted island: off withdraws running id=1, keeps pending decision & reminder, on restores running.
        val inactiveSuperx = VivoSuperXNotifier(
            context = app,
            supportProbe = { false },
            sceneRegistrar = { _, _ -> false },
            cardPoster = { _, _ -> },
        )
        val xiaomi = LiveNotifications(
            context = app,
            nowProvider = { now },
            superxIsland = inactiveSuperx,
            canPromoteProvider = { true },
            romProvider = { PhoneRom.HYPER_OS },
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
        fun activeLive() = manager.activeNotifications.firstOrNull { it.tag == "collie-live/$scope" && it.id == 1 }?.notification
        fun activeReminders() = manager.activeNotifications.filter { it.tag?.startsWith("collie-pending/") == true && it.id == 1 }

        xiaomi.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertNotNull(activeLive())

        xiaomi.setLiveRunningEnabled(false)
        xiaomi.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertNull("sub-toggle off must withdraw running id=1", activeLive())
        val xiaomiBar = requireNotNull(
            manager.activeNotifications.firstOrNull { it.tag == null && it.id == KeepAliveNotificationViews.NOTIFICATION_ID }?.notification,
        )
        val xiaomiBarLines = xiaomiBar.extras.getCharSequenceArray(Notification.EXTRA_TEXT_LINES)?.map { it.toString() }.orEmpty()
        assertEquals("待确认 0 · 待回复 0 · 进行中 1 · 今日完成 0", xiaomiBarLines.first())

        val withDecision = runningSnap.copy(
            pending = listOf(PendingDecision("e99", summary = "批准发布", at = now, check = true)),
        )
        xiaomi.render(withDecision, scope, keepAliveRunning = true, offline = false)
        assertEquals("批准发布", activeLive()?.extras?.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        assertEquals(1, activeReminders().size)

        xiaomi.setLiveRunningEnabled(true)
        xiaomi.render(runningSnap, scope, keepAliveRunning = true, offline = false)
        assertNotNull("re-enabling sub-toggle restores running id=1", activeLive())
    }
}
