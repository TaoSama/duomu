package io.github.taosama.duomu.notification

import android.app.Application
import android.app.Notification
import android.app.PendingIntent
import android.content.Intent
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.ui.RouteActivity
import io.github.taosama.duomu.ui.Routes
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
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
 * Locks the Direction B pure-native `BigTextStyle` independent reminders on [REMINDER_CHANNEL]:
 * - Zero custom RemoteViews (`notification_decision.xml` removed);
 * - Decision notices expose up to 3 `distinctChoiceLabels` native actions with authentication;
 * - Session reply (`activeBlocked`) and anomaly fallback reminders carry 0 execution buttons;
 * - Lock-screen `publicVersion` uses label-first `待确认 1` / `待回复 1` / `异常 1`;
 * - Xiaomi omits `largeIcon` (fixed App icon per `#t23425`), vivo sets `ic_collie`.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class DecisionNotificationViewsTest {

    private val context get() = RuntimeEnvironment.getApplication()
    private val scope = "b".repeat(64)
    private val now = Instant.parse("2026-12-06T03:48:00Z")

    private fun deletePi(): PendingIntent = PendingIntent.getBroadcast(
        context, 1, Intent("collie.test.DELETE"), PendingIntent.FLAG_IMMUTABLE,
    )

    @Test
    fun decisionReminderUsesNativeBigTextStyleThreeAuthenticatedActionsAndLabelFirstPublicCopy() {
        val notice = Notice(
            key = "decision:e42",
            kind = NoticeKind.Decision,
            route = Routes.decision("e42")!!,
            fetchedAt = now,
            updatedAt = now,
            title = "发布 v2026.1206.1 到主站？",
            summary = "已通过 sh scripts/check.sh 与四平台校验，等待放行。",
            pending = PendingDecision("e42", options = listOf("同意发布", "暂缓", "取消")),
        )

        val xiaomi = DecisionNotificationViews.build(context, notice, scope, 60_000L, deletePi(), useLargeBrandIcon = false)
        assertNull("independent reminder must not use custom RemoteViews", xiaomi.contentView)
        assertNull("Xiaomi reminder must omit largeIcon to keep fixed App icon", xiaomi.getLargeIcon())
        assertEquals("发布 v2026.1206.1 到主站？", xiaomi.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        assertEquals(listOf("同意发布", "暂缓", "取消"), xiaomi.actions?.map { it.title.toString() })
        assertTrue(xiaomi.actions!!.all { it.isAuthenticationRequired })
        assertEquals("待确认 1", xiaomi.publicVersion?.extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString())

        val vivo = DecisionNotificationViews.build(context, notice, scope, 60_000L, deletePi(), useLargeBrandIcon = true)
        assertEquals(R.mipmap.ic_collie, vivo.getLargeIcon()?.resId)
    }

    @Test
    fun replyAndAnomalyRemindersCarryZeroExecutionButtonsAndCorrectPublicCopy() {
        val reply = Notice(
            key = "terminal:p1:s1",
            kind = NoticeKind.Session,
            route = Routes.paneDecision("p1")!!,
            fetchedAt = now,
            updatedAt = now,
            title = "会话确认 · devbox",
            summary = "Claude 等待确认目录信任提示",
        )
        val replyNotif = DecisionNotificationViews.build(context, reply, scope, 60_000L, deletePi())
        assertTrue("reply reminder must carry zero buttons", replyNotif.actions.isNullOrEmpty())
        assertEquals("待回复 1", replyNotif.publicVersion?.extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString())

        val anomaly = Notice(
            key = "anomaly:task:tasks/a.md",
            kind = NoticeKind.Anomaly,
            route = Routes.task("tasks/a.md")!!,
            fetchedAt = now,
            updatedAt = now,
            title = "devbox-workers-gone",
            summary = "worker 失联",
            anomalyReason = "offline",
        )
        val anomalyNotif = DecisionNotificationViews.build(context, anomaly, scope, 60_000L, deletePi())
        assertTrue("anomaly fallback reminder must carry zero buttons", anomalyNotif.actions.isNullOrEmpty())
        assertEquals("devbox-workers-gone 异常", anomalyNotif.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        assertEquals("异常 1", anomalyNotif.publicVersion?.extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString())
    }

    @Test
    fun ambiguousOrOversizedOptionsFallBackToSingleOpenDecisionButton() {
        val openLabel = context.getString(R.string.decision_open)

        val sharedPrefix = Notice(
            key = "decision:e99",
            kind = NoticeKind.Decision,
            route = Routes.decision("e99")!!,
            fetchedAt = now,
            updatedAt = now,
            title = "二选一",
            summary = "重复前缀选项",
            pending = PendingDecision("e99", options = listOf("继续执行当前计划然后补充第一段验证", "继续执行当前计划然后补充第二段验证")),
        )
        val sharedNotif = DecisionNotificationViews.build(context, sharedPrefix, scope, 60_000L, deletePi())
        assertEquals(listOf(openLabel), sharedNotif.actions?.map { it.title.toString() })
        val sharedShadow = shadowOf(sharedNotif.actions!!.single().actionIntent)
        assertTrue(sharedShadow.isActivity)
        assertFalse(sharedNotif.actions!!.single().isAuthenticationRequired)
        assertEquals(RouteActivity::class.java.name, sharedShadow.savedIntent.component?.className)
        assertEquals("#/d/e99", Routes.route(sharedShadow.savedIntent))
        assertEquals(scope, Routes.expectedScope(sharedShadow.savedIntent))

        val tooMany = Notice(
            key = "decision:e100",
            kind = NoticeKind.Decision,
            route = Routes.decision("e100")!!,
            fetchedAt = now,
            updatedAt = now,
            title = "四选一",
            summary = "超过三个选项",
            pending = PendingDecision("e100", options = listOf("方案 A", "方案 B", "方案 C", "方案 D")),
        )
        val tooManyNotif = DecisionNotificationViews.build(context, tooMany, scope, 60_000L, deletePi())
        assertEquals(listOf(openLabel), tooManyNotif.actions?.map { it.title.toString() })
        val tooManyShadow = shadowOf(tooManyNotif.actions!!.single().actionIntent)
        assertTrue(tooManyShadow.isActivity)
        assertEquals(RouteActivity::class.java.name, tooManyShadow.savedIntent.component?.className)
        assertEquals("#/d/e100", Routes.route(tooManyShadow.savedIntent))
        assertEquals(scope, Routes.expectedScope(tooManyShadow.savedIntent))
    }
}
