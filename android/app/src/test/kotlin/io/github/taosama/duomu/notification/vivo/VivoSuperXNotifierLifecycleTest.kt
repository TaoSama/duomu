package io.github.taosama.duomu.notification.vivo

import android.app.Application
import android.app.Notification
import android.app.NotificationManager
import android.app.PendingIntent
import android.graphics.drawable.Icon
import android.os.Bundle
import android.os.Parcelable
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.notification.Notice
import io.github.taosama.duomu.notification.NoticeKind
import io.github.taosama.duomu.notification.publicCopy
import io.github.taosama.duomu.ui.RouteActivity
import io.github.taosama.duomu.ui.Routes
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.time.Instant

/**
 * Wires the SuperX lifecycle tokens to the actual notification extras the vendor service reads.
 *
 * The pure clock sequence is locked in [VivoSuperXProtocolTest]; this suite exercises
 * [VivoSuperXNotifier] end to end against Robolectric's NotificationManager with the vendor-only
 * environment seams replaced by fakes. A recording poster captures every post — including the
 * operation=2 END card that [VivoSuperXNotifier.cancel] immediately removes together with the
 * carrier — so the full 待确认 2 -> 待确认 1 -> END sequence is asserted on the extras themselves.
 */
@RunWith(RobolectricTestRunner::class)
// A plain Application keeps DuomuApplication's runtime/WorkManager bootstrap out of this
// adapter-level test; app resources are still served from the merged variant resources.
@Config(sdk = [36], manifest = Config.NONE, application = Application::class)
class VivoSuperXNotifierLifecycleTest {

    private val context get() = RuntimeEnvironment.getApplication()
    private val scope = "a".repeat(64)
    private val tag = "collie-live/$scope"

    private var clockNow = Instant.parse("2026-12-06T04:00:00Z")

    private fun recordingNotifier(
        posts: MutableList<Notification>,
        scene: String = VivoSuperX.SCENE_NAVIGATION,
    ): VivoSuperXNotifier =
        VivoSuperXNotifier(
            context,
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

    @Test
    fun androidCarrierOnlyShowsRedactedCopyAcrossTheLifecycle() {
        val posts = mutableListOf<Notification>()
        val notifier = recordingNotifier(posts)
        val notice = decisionNotice(count = 2)
        val publicCopy = notice.publicCopy(stale = false)
        notifier.publishLive(tag, notice, scope, "待确认 2")
        clockNow = clockNow.plusSeconds(11)
        notifier.publishLive(tag, notice, scope, "待确认 2")
        notifier.cancel(tag)

        assertEquals(3, posts.size)
        for (post in posts) {
            assertEquals(Notification.VISIBILITY_PUBLIC, post.visibility)
            assertEquals(publicCopy.title.resolve(context), post.extras.getCharSequence(Notification.EXTRA_TITLE))
            assertEquals(publicCopy.body.resolve(context), post.extras.getCharSequence(Notification.EXTRA_TEXT))
            assertEquals(0x100, post.extras.getInt(P + "displays"))
        }
    }

    @Test
    fun countChangeDrivesCreateUpdateAndEndWithGrowingRecordsAndFreshCopy() {
        val manager = context.getSystemService(NotificationManager::class.java)
        val posts = mutableListOf<Notification>()
        val notifier = recordingNotifier(posts)

        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(
                tag, decisionNotice(count = 2), scope,
                context.getString(R.string.ka_capsule_pending, "2"),
            ),
        )
        assertEquals(1, posts.size)
        assertCardExtras(
            posts[0].extras,
            operation = VivoSuperX.OPERATION_CREATE,
            record = 1,
            count = 2,
            buttonLabels = listOf("同意", "稍后", "拒绝"),
        )

        // Advance past the 10s SuperX throttle window so UPDATE posts immediately.
        clockNow = clockNow.plusSeconds(11)
        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(
                tag, decisionNotice(count = 1), scope,
                context.getString(R.string.ka_capsule_pending, "1"),
            ),
        )
        assertEquals(2, posts.size)
        assertCardExtras(
            posts[1].extras,
            operation = VivoSuperX.OPERATION_UPDATE,
            record = 2,
            count = 1,
            buttonLabels = listOf("同意", "稍后", "拒绝"),
        )
        assertTrue(notifier.isMirroring(tag))

        // Withdrawing a different logical tag must not touch this card.
        notifier.cancel("collie-live/${"b".repeat(64)}")
        assertEquals(2, posts.size)
        assertTrue(notifier.isMirroring(tag))

        // All decisions handled: cancel emits exactly one END (same body, record advances) and
        // then removes the carrier record from NotificationManager.
        notifier.cancel(tag)
        assertEquals(3, posts.size)
        assertCardExtras(
            posts[2].extras,
            operation = VivoSuperX.OPERATION_END,
            record = 3,
            count = 1,
            buttonLabels = listOf("同意", "稍后", "拒绝"),
        )
        assertFalse(notifier.isMirroring(tag))
        assertEquals(
            0,
            manager.activeNotifications.count {
                it.tag == VivoSuperX.TAG && it.id == VivoSuperX.NOTIFICATION_ID
            },
        )
    }

    @Test
    fun closedCapabilityProbeReturnsFalseAndPostsNothing() {
        val posts = mutableListOf<Notification>()
        val notifier = VivoSuperXNotifier(
            context,
            supportProbe = { false },
            sceneRegistrar = { _, _ -> error("scene registration must not run when the probe is closed") },
            cardPoster = { _, notification -> posts += notification },
        )

        assertEquals(
            SuperXPublishOutcome.UNSUPPORTED,
            notifier.publishLive(
                tag, decisionNotice(count = 2), scope,
                context.getString(R.string.ka_capsule_pending, "2"),
            ),
        )
        assertTrue(posts.isEmpty())
    }

    @Test
    fun rejectedSceneRegistrationFallsBackAndALaterAcceptanceOpensWithCreate() {
        var scenesAccepted = false
        val posts = mutableListOf<Notification>()
        val notifier = VivoSuperXNotifier(
            context,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> scenesAccepted },
            cardPoster = { manager, notification ->
                posts += notification
                manager.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
            },
            throttle = SuperXThrottle(context) { clockNow },
            nowProvider = { clockNow },
        )

        assertEquals(
            SuperXPublishOutcome.DEGRADED,
            notifier.publishLive(
                tag, decisionNotice(count = 2), scope,
                context.getString(R.string.ka_capsule_pending, "2"),
            ),
        )
        assertTrue(posts.isEmpty())

        scenesAccepted = true
        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(
                tag, decisionNotice(count = 2), scope,
                context.getString(R.string.ka_capsule_pending, "2"),
            ),
        )
        assertEquals(1, posts.size)
        assertEquals(VivoSuperX.OPERATION_CREATE, posts[0].extras.getInt(P + "operation"))
        assertEquals(1, posts[0].extras.getInt(P + "changedRecord"))
    }

    @Test
    fun stockUnitTestIdentityKeepsTheDefaultProbeDormant() {
        // Plain unit-test/CI builds inject an empty SuperX selfuse package list (the machine-local
        // vivo profile is never active here), so the production default probe must stay closed and
        // publishLive reports that the island cannot be hosted.
        assertFalse(defaultSuperXSupportProbe(context))
    }

    @Test
    fun collidingAndOversizedOptionsUseSingleOpenDecisionButtonCard() {
        val posts = mutableListOf<Notification>()
        val notifier = recordingNotifier(posts)
        val openLabel = context.getString(R.string.decision_open)

        val cases = listOf(
            "e99" to listOf("这是一个非常非常长的选项甲", "这是一个非常非常长的选项乙"),
            "e102" to listOf("#4 A + #5 A（推荐）", "#4 A + #5 B", "#4 B + #5 A", "#4 B + #5 B"),
        )
        cases.forEachIndexed { index, (id, options) ->
            if (index > 0) clockNow = clockNow.plusSeconds(11)
            val notice = decisionNotice(count = 1).copy(
                key = "decision-$id",
                route = Routes.decision(id)!!,
                pending = PendingDecision(id = id, summary = "请选择保留策略", options = options),
            )
            assertEquals(
                SuperXPublishOutcome.POSTED,
                notifier.publishLive(tag, notice, scope, context.getString(R.string.ka_capsule_pending, "1")),
            )
            val extras = posts.last().extras
            assertEquals(VivoSuperX.TEMPLATE_BUTTONS, extras.getInt(P + "template"))
            val infos = requireNotNull(extras.getBundle(P + "infos"))
            assertEquals(listOf(openLabel), infos.getStringArrayList(P + "infos.btnTextList"))
            val clicks = infos.getParcelableArrayList(P + "infos.btnClickRespList", PendingIntent::class.java)
            val clickShadow = shadowOf(clicks!!.single())
            assertTrue(clickShadow.isActivity)
            assertEquals(RouteActivity::class.java.name, clickShadow.savedIntent.component?.className)
            assertEquals("#/d/$id", Routes.route(clickShadow.savedIntent))
            assertEquals(scope, Routes.expectedScope(clickShadow.savedIntent))
        }
    }

    @Test
    fun decisionlessNoticeUsesTheFocusTemplateWithoutButtonRow() {
        val posts = mutableListOf<Notification>()
        val notifier = recordingNotifier(posts)
        val running = Notice(
            key = "running-1",
            kind = NoticeKind.Running,
            route = Routes.home(),
            fetchedAt = Instant.parse("2026-12-05T10:00:00Z"),
            updatedAt = null,
            title = "正在同步",
            summary = "Hub 同步进行中",
            count = 1,
        )

        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(tag, running, scope, context.getString(R.string.ka_capsule_idle)),
        )
        assertEquals(1, posts.size)
        val extras = posts[0].extras
        assertEquals(VivoSuperX.TEMPLATE_FOCUS, extras.getInt(P + "template"))
        assertEquals(VivoSuperX.OPERATION_CREATE, extras.getInt(P + "operation"))
        assertEquals(1, extras.getInt(P + "changedRecord"))
        assertEquals(VivoSuperX.DISPLAY_BIT_STATUS_BAR, extras.getInt(P + "displays"))
        val idleCapsule = requireNotNull(extras.getBundle(P + "capsule"))
        assertEquals(context.getString(R.string.ka_capsule_idle), idleCapsule.getString(P + "capsule.content"))

        val infos = requireNotNull(extras.getBundle(P + "infos"))
        assertNotNull(infos.getParcelable(P + "infos.dirIcon", Icon::class.java))
        assertNull(infos.getStringArrayList(P + "infos.btnTextList"))
    }

    @Test
    fun configuredSceneFlowsIntoCardEventAndCallbackExtras() {
        val posts = mutableListOf<Notification>()
        val notifier = recordingNotifier(posts, scene = "COURSE")

        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(
                tag,
                decisionNotice(count = 1),
                scope,
                context.getString(R.string.ka_capsule_pending, "1"),
            ),
        )
        assertEquals(1, posts.size)
        val extras = posts.single().extras
        val expectedEventInfo = """{"mode":"single","serviceCode":"COURSE","source":"collie"}"""
        assertEquals("COURSE", extras.getString(P + "scene"))
        assertEquals(expectedEventInfo, extras.getString(P + "eventInfo"))
        val island = requireNotNull(extras.getBundle(P + "island"))
        assertEquals(expectedEventInfo, island.getString(VivoSuperX.ISLAND_PREFIX + "eventInfo"))
        assertEquals(
            """{"serviceCodes":["COURSE"]}""",
            island.getString(VivoSuperX.ISLAND_PREFIX + "callbackInfos"),
        )
    }

    @Test
    fun runningGroupsUsesStructuredPrimaryGroupNameAndPreservesNonGroupTitles() {
        val posts = mutableListOf<Notification>()
        var now = Instant.parse("2026-12-06T13:45:00Z")
        val notifier = recordingNotifier(posts)
        val running = Notice(
            key = "running:groups",
            kind = NoticeKind.Running,
            route = Routes.home(),
            fetchedAt = now,
            updatedAt = null,
            title = "app 2 · server 3 · 跨项目 2",
            summary = "任务浮层「钉住」到右侧",
            count = 6,
        )

        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(
                tag = tag,
                notice = running,
                scope = scope,
                capsule = "进行中 6",
                runningMeta = "进行中 6 · 今日完成 50 · 在线 7/7",
                primaryGroupName = "app 2 · server",
                hint = context.getString(R.string.live_summary_running),
                now = now,
            ),
        )
        val extras = posts.last().extras
        val baseInfos = requireNotNull(extras.getBundle(P + "baseInfos"))
        val infos = requireNotNull(extras.getBundle(P + "infos"))
        val shortInfos = requireNotNull(extras.getBundle(P + "shortInfos"))
        assertEquals("app 2 · server 3 · 跨项目 2", baseInfos.getCharSequence(P + "baseInfos.title")?.toString())
        assertEquals("app 2 · server", infos.getString(P + "infos.mainHighlightText"))
        assertEquals("\n最新：任务浮层「钉住」到右侧", infos.getString(P + "infos.mainNormalText"))
        assertEquals("进行中 6 · 今日完成 50 · 在线 7/7", infos.getString(P + "infos.dirSubText"))
        assertEquals("进行中", infos.getString(P + "infos.dirAssistText"))
        assertEquals("进行中 6", shortInfos.getString(P + "shortInfos.coreInfoShort"))

        // Non-running:groups cards (Session / Anomaly with digits or long CJK) keep mainHighlightText verbatim.
        now = now.plusSeconds(15)
        val anomaly = Notice(
            key = "anomaly:tasks/pr-128.md",
            kind = NoticeKind.Anomaly,
            route = Routes.home(),
            fetchedAt = now,
            updatedAt = now,
            title = "PR 128 · 同步超时",
            summary = "检查节点连接",
        )
        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(
                tag = tag,
                notice = anomaly,
                scope = scope,
                capsule = "异常 1",
                primaryGroupName = "app 2 · server",
                hint = context.getString(R.string.live_summary_anomaly),
                now = now,
            ),
        )
        val anomalyInfos = requireNotNull(posts.last().extras.getBundle(P + "infos"))
        assertEquals("PR 128 · 同步超时 异常", anomalyInfos.getString(P + "infos.mainHighlightText"))
        assertEquals("异常 1", anomalyInfos.getString(P + "infos.dirSubText"))
        assertEquals("任务异常", anomalyInfos.getString(P + "infos.dirAssistText"))
    }

    private fun assertCardExtras(
        extras: Bundle,
        operation: Int,
        record: Int,
        count: Int,
        buttonLabels: List<String>,
    ) {
        assertEquals(operation, extras.getInt(P + "operation"))
        assertEquals(record, extras.getInt(P + "changedRecord"))
        assertEquals(VivoSuperX.TEMPLATE_BUTTONS, extras.getInt(P + "template"))
        assertEquals(VivoSuperX.DISPLAY_BIT_STATUS_BAR, extras.getInt(P + "displays"))
        assertFalse(extras.getBoolean(P + "showNotify"))
        assertEquals(VivoSuperX.SCENE_NAVIGATION, extras.getString(P + "scene"))

        // Label-first capsule format ("待确认 %1$s").
        val expectedStatus = context.getString(R.string.ka_capsule_pending, count.toString())
        val capsule = requireNotNull(extras.getBundle(P + "capsule"))
        assertEquals(expectedStatus, capsule.getString(P + "capsule.content"))
        val shortInfos = requireNotNull(extras.getBundle(P + "shortInfos"))
        assertEquals(expectedStatus, shortInfos.getString(P + "shortInfos.coreInfoShort"))

        val infos = requireNotNull(extras.getBundle(P + "infos"))
        assertEquals(buttonLabels, infos.getStringArrayList(P + "infos.btnTextList"))
        assertEquals(
            buttonLabels.size,
            infos.getIntegerArrayList(P + "infos.btnColorList")?.size,
        )
        val clickResponses = infos.getParcelableArrayList(
            P + "infos.btnClickRespList",
            PendingIntent::class.java,
        )
        assertEquals(buttonLabels.size, clickResponses?.size)
        assertTrue(clickResponses.orEmpty().all { it != null })
        // Text-only buttons occupy null icon slots positionally.
        val iconSlots = infos.getParcelableArrayList(P + "infos.btnIconList", Parcelable::class.java)
        assertEquals(buttonLabels.size, iconSlots?.size)
        assertTrue(iconSlots.orEmpty().all { it == null })

        // The island landing payload carries the sending identity used by the vendor entry.
        val island = requireNotNull(extras.getBundle(P + "island"))
        assertEquals(
            """{"type":"app","pkn":"${context.packageName}"}""",
            island.getString(VivoSuperX.ISLAND_PREFIX + "landingInfo"),
        )
    }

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
            fetchedAt = Instant.parse("2026-12-05T10:00:00Z"),
            updatedAt = Instant.parse("2026-12-05T10:00:00Z"),
            title = "批准接入？",
            summary = "Collie Hub 请求岛通道",
            pending = decision,
            count = count,
        )
    }

    private companion object {
        const val P = VivoSuperX.PREFIX
    }
}
