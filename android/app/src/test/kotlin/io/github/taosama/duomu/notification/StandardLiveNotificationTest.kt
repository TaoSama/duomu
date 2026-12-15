package io.github.taosama.duomu.notification

import android.app.Application
import android.app.Notification
import android.os.Bundle
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.ui.RouteActivity
import io.github.taosama.duomu.ui.Routes
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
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
 * Locks the Direction B Xiaomi island carrier (`id=1`): native [Notification.BigTextStyle] with
 * NO `Notification.ProgressStyle` and NO custom `RemoteViews`, using the paw-less Collie icons
 * (`ic_collie_notification` + `ic_collie`) per `#t23425` and strict label-first capsules.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class StandardLiveNotificationTest {

    private val context get() = RuntimeEnvironment.getApplication()
    private val scope = "a".repeat(64)
    private val now = Instant.parse("2026-12-06T03:46:00Z")

    @Test
    fun missingXiaomiFocusResultDoesNotReportNotificationsDisabled() {
        assertNull(parseXiaomiFocusAllowed(null))
        assertNull(parseXiaomiFocusAllowed(Bundle()))
        assertEquals(false, parseXiaomiFocusAllowed(Bundle().apply { putBoolean("canShowFocus", false) }))
        assertEquals(true, parseXiaomiFocusAllowed(Bundle().apply { putBoolean("canShowFocus", true) }))
    }

    @Test
    fun buildUsesBigTextStyleNeverProgressStyleAndUsesPawLessIslandIcons() {
        val notice = Notice(
            key = "running:groups",
            kind = NoticeKind.Running,
            route = Routes.home(),
            fetchedAt = now,
            updatedAt = now,
            title = "collie 2 · 跨项目 7",
            summary = "android-keepalive-island",
            count = 9,
        )
        val notification = StandardLiveNotification.build(
            context = context,
            notice = notice,
            scope = scope,
            capsule = "进行中 9",
            runningMeta = "进行中 9 · 今日完成 4 · 在线 7/7",
            promoted = true,
        )

        assertTrue(
            "carrier must use native BigTextStyle",
            notification.isFrameworkStyle(Notification.BigTextStyle::class.java),
        )
        assertFalse(
            "Direction B must completely remove ProgressStyle",
            notification.isFrameworkStyle(Notification.ProgressStyle::class.java),
        )
        assertNull("carrier must not attach custom RemoteViews", notification.contentView)
        assertTrue(notification.flags and Notification.FLAG_ONGOING_EVENT != 0)
        assertFalse("promotion eligibility requires colorized=false", notification.isFrameworkColorized())
        assertEquals(R.drawable.ic_collie_notification, notification.smallIcon?.resId)
        assertEquals(StandardLiveNotification.BRAND_ACCENT_COLOR, notification.color)
        assertEquals(StandardLiveNotification.BRAND_ACCENT_COLOR, notification.publicVersion?.color)
        assertEquals(R.mipmap.ic_collie, notification.getLargeIcon()?.resId)
        assertEquals("collie 2 · 跨项目 7", notification.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        assertEquals("进行中 9 · 今日完成 4 · 在线 7/7", notification.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString())
        val bigLines = notification.extras.getCharSequence(Notification.EXTRA_BIG_TEXT)?.toString().orEmpty().lines()
        assertEquals(2, bigLines.size)
        assertTrue(bigLines[0].startsWith("最新：android-keepalive-island"))
        assertEquals("进行中 9 · 今日完成 4 · 在线 7/7", bigLines[1])
        assertEquals("进行中 9", notification.shortCriticalText)
    }

    @Test
    fun decisionCarrierExposesDistinctActionsWhileSessionReplyHasZeroButtons() {
        val decision = Notice(
            key = "decision:e1",
            kind = NoticeKind.Decision,
            route = Routes.decision("e1")!!,
            fetchedAt = now,
            updatedAt = now,
            title = "发布到主站？",
            summary = "已通过检查",
            pending = PendingDecision("e1", options = listOf("同意发布", "暂缓", "取消")),
        )
        val decisionNotif = StandardLiveNotification.build(context, decision, scope, "待确认 2", promoted = true)
        assertEquals(listOf("同意发布", "暂缓", "取消"), decisionNotif.actions?.map { it.title.toString() })
        assertTrue(decisionNotif.actions!!.all { it.isAuthenticationRequired })
        assertEquals("待确认 2", decisionNotif.shortCriticalText)

        val session = Notice(
            key = "terminal:p1:s1",
            kind = NoticeKind.Session,
            route = Routes.paneDecision("p1")!!,
            fetchedAt = now,
            updatedAt = now,
            title = "会话确认 · devbox",
            summary = "等待确认目录信任提示",
            count = 1,
        )
        val sessionNotif = StandardLiveNotification.build(context, session, scope, "待回复 1", promoted = true)
        assertTrue("reply carrier must have zero terminal actions", sessionNotif.actions.isNullOrEmpty())
        assertEquals("待回复 1", sessionNotif.publicVersion?.extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString())
    }

    @Test
    fun decisionCarrierFallsBackToSingleOpenButtonWhenOptionsExceedLimitOrCollide() {
        val openLabel = context.getString(R.string.decision_open)

        val oversized = Notice(
            key = "decision:e2",
            kind = NoticeKind.Decision,
            route = Routes.decision("e2")!!,
            fetchedAt = now,
            updatedAt = now,
            title = "四选一",
            summary = "超过三个选项",
            pending = PendingDecision("e2", options = listOf("方案 A", "方案 B", "方案 C", "方案 D")),
        )
        val oversizedNotif = StandardLiveNotification.build(context, oversized, scope, "待确认 1", promoted = true)
        assertEquals(listOf(openLabel), oversizedNotif.actions?.map { it.title.toString() })
        val oversizedShadow = shadowOf(oversizedNotif.actions!!.single().actionIntent)
        assertTrue(oversizedShadow.isActivity)
        assertEquals(RouteActivity::class.java.name, oversizedShadow.savedIntent.component?.className)
        assertEquals("#/d/e2", Routes.route(oversizedShadow.savedIntent))
        assertEquals(scope, Routes.expectedScope(oversizedShadow.savedIntent))

        val colliding = oversized.copy(
            key = "decision:e3",
            route = Routes.decision("e3")!!,
            pending = PendingDecision("e3", options = listOf("修 C-05（推荐）", "修 C-05 并补测试", "先不修")),
        )
        val collidingNotif = StandardLiveNotification.build(context, colliding, scope, "待确认 1", promoted = true)
        assertEquals(listOf(openLabel), collidingNotif.actions?.map { it.title.toString() })
        val collidingShadow = shadowOf(collidingNotif.actions!!.single().actionIntent)
        assertEquals("#/d/e3", Routes.route(collidingShadow.savedIntent))
        assertEquals(scope, Routes.expectedScope(collidingShadow.savedIntent))
    }

    @Test
    fun expandedSecondLineTruncatesByCodePointsAcrossSupplementaryPlaneAndKeeps48Exact() {
        val overBudget = "进度".repeat(22) + "A" + "🚀🔥✅✨"
        val truncatedNotice = Notice(
            key = "leader:run-2",
            kind = NoticeKind.Running,
            route = Routes.home(),
            fetchedAt = now,
            updatedAt = now,
            title = "话题+类 OKR 目标",
            summary = overBudget,
        )
        val truncated = StandardLiveNotification.build(context, truncatedNotice, scope, "进行中 7")
        val secondLine = truncated.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString().orEmpty()
        assertNotEquals("the count capsule must not be the expanded second line", "进行中 7", secondLine)
        assertEquals("进度".repeat(22) + "A" + "🚀🔥…", secondLine)
        assertEquals(48, secondLine.codePointCount(0, secondLine.length))

        val exactBudget = "进度".repeat(22) + "🚀🔥✅✨"
        val exact = StandardLiveNotification.build(context, truncatedNotice.copy(summary = exactBudget), scope, "进行中 7")
        assertEquals(exactBudget, exact.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString())
    }

    @Test
    fun staleCarrierRedactsPrivateCopyOmitsActionsAndSetsStalePromotedText() {
        val notice = Notice(
            key = "decision:e99",
            kind = NoticeKind.Decision,
            route = Routes.decision("e99")!!,
            fetchedAt = now,
            updatedAt = now,
            title = "机密标题",
            summary = "机密详情",
            pending = PendingDecision("e99", check = true),
        )
        val notification = StandardLiveNotification.build(
            context, notice, scope, "待确认 1", stale = true, promoted = true,
        )
        assertEquals(
            context.getString(R.string.notification_stale_title),
            notification.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString(),
        )
        assertEquals(
            context.getString(R.string.notification_stale_description),
            notification.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString(),
        )
        assertTrue(notification.actions.isNullOrEmpty())
        assertTrue(notification.extras.getBoolean("android.requestPromotedOngoing"))
        assertEquals(context.getString(R.string.notification_short_stale), notification.shortCriticalText)
    }

    @Test
    fun normalAndSilentBuildsKeepStableNonSummaryGroupAndToggleAlertBehavior() {
        val notice = Notice(
            key = "task:tasks/a.md",
            kind = NoticeKind.Running,
            route = Routes.home(),
            fetchedAt = now,
            updatedAt = now,
            title = "整理上下文",
            summary = "执行检查",
        )
        val normal = StandardLiveNotification.build(context, notice, scope, "进行中 1", silent = false)
        val silent = StandardLiveNotification.build(context, notice, scope, "进行中 1", silent = true)
        assertEquals("collie-live:$scope", normal.group)
        assertEquals(normal.group, silent.group)
        assertEquals(0, normal.flags and Notification.FLAG_GROUP_SUMMARY)
        assertEquals(0, silent.flags and Notification.FLAG_GROUP_SUMMARY)
        assertEquals(Notification.GROUP_ALERT_ALL, normal.groupAlertBehavior)
        assertEquals(Notification.GROUP_ALERT_SUMMARY, silent.groupAlertBehavior)
        assertNotNull(normal.publicVersion)
    }

    private fun Notification.isFrameworkStyle(styleClass: Class<out Notification.Style>): Boolean =
        Notification::class.java
            .getMethod("isStyle", Class::class.java)
            .invoke(this, styleClass) as Boolean

    private fun Notification.isFrameworkColorized(): Boolean =
        Notification::class.java.getMethod("isColorized").invoke(this) as Boolean
}
