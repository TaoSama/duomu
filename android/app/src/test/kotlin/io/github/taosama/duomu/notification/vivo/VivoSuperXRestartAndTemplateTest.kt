package io.github.taosama.duomu.notification.vivo

import android.app.Application
import android.app.Notification
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.notification.Notice
import io.github.taosama.duomu.notification.NoticeKind
import io.github.taosama.duomu.ui.Routes
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import java.time.Instant

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], manifest = Config.NONE, application = Application::class)
class VivoSuperXRestartAndTemplateTest {

    private val context get() = RuntimeEnvironment.getApplication()
    private val scope = "a".repeat(64)
    private val tag = "collie-live/$scope"
    private var clockNow = Instant.parse("2026-12-06T04:00:00Z")

    private fun recordingNotifier(
        posts: MutableList<Notification>,
        scene: String = "COURSE",
    ): VivoSuperXNotifier = VivoSuperXNotifier(
        context = context,
        supportProbe = { true },
        sceneRegistrar = { _, _ -> true },
        cardPoster = { manager, notification ->
            posts += notification
            manager.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
        },
        throttle = SuperXThrottle(context) { clockNow },
        nowProvider = { clockNow },
        scene = scene,
    )

    private fun decisionNotice(count: Int): Notice {
        val decision = PendingDecision(
            id = "e101",
            summary = "是否批准接入",
            task = "SuperX 验收",
            options = listOf("同意", "稍后", "拒绝"),
        )
        return Notice(
            key = "decision-e101",
            kind = NoticeKind.Decision,
            route = Routes.decision("e101")!!,
            fetchedAt = clockNow,
            updatedAt = clockNow,
            title = "批准接入？",
            summary = "Duomu Hub 请求岛通道",
            pending = decision,
            count = count,
        )
    }

    private fun runningNotice(count: Int): Notice = Notice(
        key = "running:groups",
        kind = NoticeKind.Running,
        route = Routes.home(),
        fetchedAt = clockNow,
        updatedAt = clockNow,
        title = "duomu $count",
        summary = "后台同步",
        count = count,
    )

    @Test
    fun templateSwitchBetweenButtonsAndFocusEmitsEndThenCreateAndPreservesCourseScene() {
        val posts = mutableListOf<Notification>()
        val notifier = recordingNotifier(posts, scene = "COURSE")

        // 1. Start with template 8 (decision with buttons).
        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(tag, decisionNotice(count = 2), scope, "待确认 2"),
        )
        assertEquals(1, posts.size)
        assertEquals(VivoSuperX.OPERATION_CREATE, posts[0].extras.getInt(P + "operation"))
        assertEquals(VivoSuperX.TEMPLATE_BUTTONS, posts[0].extras.getInt(P + "template"))
        assertEquals(1, posts[0].extras.getInt(P + "changedRecord"))

        // 2. Switch 8 -> 9 (running focus card): must END(8) then CREATE(9), never in-place UPDATE.
        clockNow = clockNow.plusSeconds(11)
        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(tag, runningNotice(count = 2), scope, "进行中 2"),
        )
        assertEquals(3, posts.size)
        assertEquals(VivoSuperX.OPERATION_END, posts[1].extras.getInt(P + "operation"))
        assertEquals(VivoSuperX.TEMPLATE_BUTTONS, posts[1].extras.getInt(P + "template"))
        assertEquals(2, posts[1].extras.getInt(P + "changedRecord"))
        assertEquals(VivoSuperX.OPERATION_CREATE, posts[2].extras.getInt(P + "operation"))
        assertEquals(VivoSuperX.TEMPLATE_FOCUS, posts[2].extras.getInt(P + "template"))
        assertEquals(3, posts[2].extras.getInt(P + "changedRecord"))

        // 3. Switch 9 -> 8 (back to decision with buttons): must END(9) then CREATE(8).
        clockNow = clockNow.plusSeconds(11)
        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(tag, decisionNotice(count = 1), scope, "待确认 1"),
        )
        assertEquals(5, posts.size)
        assertEquals(VivoSuperX.OPERATION_END, posts[3].extras.getInt(P + "operation"))
        assertEquals(VivoSuperX.TEMPLATE_FOCUS, posts[3].extras.getInt(P + "template"))
        assertEquals(4, posts[3].extras.getInt(P + "changedRecord"))
        assertEquals(VivoSuperX.OPERATION_CREATE, posts[4].extras.getInt(P + "operation"))
        assertEquals(VivoSuperX.TEMPLATE_BUTTONS, posts[4].extras.getInt(P + "template"))
        assertEquals(5, posts[4].extras.getInt(P + "changedRecord"))

        // Every post across the entire 8 <-> 9 lifecycle preserves the COURSE scene.
        val expectedEventInfo = """{"mode":"single","serviceCode":"COURSE","source":"collie"}"""
        for (post in posts) {
            assertEquals("COURSE", post.extras.getString(P + "scene"))
            assertEquals(expectedEventInfo, post.extras.getString(P + "eventInfo"))
            val island = requireNotNull(post.extras.getBundle(P + "island"))
            assertEquals(expectedEventInfo, island.getString(VivoSuperX.ISLAND_PREFIX + "eventInfo"))
            assertEquals("""{"serviceCodes":["COURSE"]}""", island.getString(VivoSuperX.ISLAND_PREFIX + "callbackInfos"))
        }
    }

    @Test
    fun processRestartPersistsMonotonicChangedRecordAndEndsOrphanBeforeCreate() {
        val firstProcessPosts = mutableListOf<Notification>()
        val firstProcess = recordingNotifier(firstProcessPosts, scene = "COURSE")
        assertEquals(
            SuperXPublishOutcome.POSTED,
            firstProcess.publishLive(tag, decisionNotice(count = 2), scope, "待确认 2"),
        )
        clockNow = clockNow.plusSeconds(11)
        assertEquals(
            SuperXPublishOutcome.POSTED,
            firstProcess.publishLive(tag, decisionNotice(count = 1), scope, "待确认 1"),
        )
        assertEquals(2, firstProcessPosts.last().extras.getInt(P + "changedRecord"))

        // Simulate process death and fresh VivoSuperXNotifier while OriginOS still hosts 4101.
        clockNow = clockNow.plusSeconds(15)
        val secondProcessPosts = mutableListOf<Notification>()
        val secondProcess = recordingNotifier(secondProcessPosts, scene = "COURSE")
        assertEquals(
            SuperXPublishOutcome.POSTED,
            secondProcess.publishLive(tag, runningNotice(count = 3), scope, "进行中 3"),
        )
        assertEquals(2, secondProcessPosts.size)
        assertEquals(VivoSuperX.OPERATION_END, secondProcessPosts[0].extras.getInt(P + "operation"))
        assertEquals(VivoSuperX.TEMPLATE_BUTTONS, secondProcessPosts[0].extras.getInt(P + "template"))
        assertEquals(3, secondProcessPosts[0].extras.getInt(P + "changedRecord"))
        assertEquals("COURSE", secondProcessPosts[0].extras.getString(P + "scene"))
        assertEquals(VivoSuperX.OPERATION_CREATE, secondProcessPosts[1].extras.getInt(P + "operation"))
        assertEquals(VivoSuperX.TEMPLATE_FOCUS, secondProcessPosts[1].extras.getInt(P + "template"))
        assertEquals(4, secondProcessPosts[1].extras.getInt(P + "changedRecord"))
        assertEquals("COURSE", secondProcessPosts[1].extras.getString(P + "scene"))

        // Clearing (e.g. unpair) emits END(5) and must NOT reset changedRecord back to 0.
        secondProcess.clear()
        assertEquals(3, secondProcessPosts.size)
        assertEquals(VivoSuperX.OPERATION_END, secondProcessPosts[2].extras.getInt(P + "operation"))
        assertEquals(5, secondProcessPosts[2].extras.getInt(P + "changedRecord"))

        // Clean restart after END has no orphan: emits CREATE(6) directly without a spurious END.
        clockNow = clockNow.plusSeconds(15)
        val thirdProcessPosts = mutableListOf<Notification>()
        val thirdProcess = recordingNotifier(thirdProcessPosts, scene = "COURSE")
        assertEquals(
            SuperXPublishOutcome.POSTED,
            thirdProcess.publishLive(tag, runningNotice(count = 3), scope, "进行中 3"),
        )
        assertEquals(1, thirdProcessPosts.size)
        assertEquals(VivoSuperX.OPERATION_CREATE, thirdProcessPosts[0].extras.getInt(P + "operation"))
        assertEquals(6, thirdProcessPosts[0].extras.getInt(P + "changedRecord"))
    }

    private companion object {
        const val P = VivoSuperX.PREFIX
    }
}
