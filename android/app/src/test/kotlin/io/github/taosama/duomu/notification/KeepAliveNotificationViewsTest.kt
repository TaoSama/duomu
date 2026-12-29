package io.github.taosama.duomu.notification

import android.app.Application
import android.app.Notification
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.CompanionStatusCounts
import io.github.taosama.duomu.data.ProjectItem
import io.github.taosama.duomu.data.TaskItem
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import java.time.Instant

/**
 * Locks the Direction B pure-native id=2 keep-alive notification:
 * - Zero custom RemoteViews (`contentView == null`, `bigContentView == null`);
 * - Title fixed to `Duomu 正在后台同步` across every state;
 * - Compact single-line when an island is active vs full native [Notification.InboxStyle] with
 *   `打开 Duomu` + `看最新任务` when falling back / handed off;
 * - Xiaomi omits `largeIcon` (fixed App icon per `#t23425`), vivo sets `ic_collie`.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class KeepAliveNotificationViewsTest {

    private val context get() = RuntimeEnvironment.getApplication()
    private val scope = "k".repeat(64)
    private val t0 = Instant.parse("2026-12-06T03:46:00Z")

    private fun known(values: CompanionStatusCounts, missing: Set<CountField> = emptySet()) =
        NotificationCounts(values, CountField.entries.toSet() - missing)

    private fun sampleSummary(): TaskGroupSummary {
        val collie = ProjectItem("p-collie", "collie")
        val other = ProjectItem("p-other", "other")
        val tasks = listOf(
            TaskItem("tasks/a.md", title = "android-keepalive-island", projects = listOf(collie, other), updatedAt = t0),
            TaskItem("tasks/b.md", title = "devbox-android-env", projects = listOf(collie), updatedAt = t0.minusSeconds(480)),
            TaskItem("tasks/c.md", title = "cleanup-test-threads", projects = listOf(collie), updatedAt = t0.minusSeconds(1560)),
        )
        return summarizeTaskGroups(tasks, openTaskCount = 9)
    }

    @Test
    fun compactNativeKeepAliveUsesFixedTitleLabelFirstCountsAndNoRemoteViews() {
        val counts = known(CompanionStatusCounts(0, 0, 9, 4, 7, 7))
        val notification = KeepAliveNotificationViews.build(
            context = context,
            counts = counts,
            groupSummary = sampleSummary(),
            expandedFallback = false,
            scope = scope,
            useLargeBrandIcon = false,
        )

        assertNull("id=2 must be pure native with no custom contentView", notification.contentView)
        assertNull("id=2 must be pure native with no custom bigContentView", notification.bigContentView)
        assertNull("Xiaomi id=2 must omit largeIcon to keep fixed App icon", notification.getLargeIcon())
        assertEquals("Duomu 正在后台同步", notification.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        assertEquals(
            "进行中 9（collie 2 · 跨项目 1）· 今日完成 4",
            notification.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString(),
        )
        assertTrue(notification.actions.isNullOrEmpty())
        assertEquals(Notification.VISIBILITY_PRIVATE, notification.visibility)
        assertEquals(
            "运行中",
            notification.publicVersion?.extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString(),
        )
    }

    @Test
    fun fallbackInboxStyleIncludesFourCountsRecentTasksTwoActionsAndVivoBrandIcon() {
        val counts = known(CompanionStatusCounts(0, 0, 9, 4, 7, 7))
        val notification = KeepAliveNotificationViews.build(
            context = context,
            counts = counts,
            groupSummary = sampleSummary(),
            expandedFallback = true,
            scope = scope,
            useLargeBrandIcon = true,
        )

        assertEquals(R.mipmap.ic_collie, notification.getLargeIcon()?.resId)
        assertEquals("Duomu 正在后台同步", notification.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        val lines = notification.extras.getCharSequenceArray(Notification.EXTRA_TEXT_LINES)
            ?.map { it.toString() }.orEmpty()
        assertEquals(4, lines.size)
        assertEquals("待确认 0 · 待回复 0 · 进行中 9 · 今日完成 4", lines[0])
        assertTrue(lines[1].contains("android-keepalive-island"))
        assertEquals(listOf("打开 Duomu", "看最新任务"), notification.actions?.map { it.title.toString() })
    }

    @Test
    fun offlineStaleAndIdleKeepFixedTitleAndRedactedPublicVersion() {
        val counts = CompanionStatusCounts(2, 1, 5, 4, 7, 7)
        val offline = KeepAliveNotificationViews.build(context, NotificationCounts(counts), offline = true)
        assertEquals("Duomu 正在后台同步", offline.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        assertEquals(
            context.getString(R.string.ka_body_offline),
            offline.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString(),
        )
        assertTrue(offline.actions.isNullOrEmpty())
        assertEquals("等待重连", offline.publicVersion?.extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString())

        val stale = KeepAliveNotificationViews.build(context, NotificationCounts(counts), offline = false)
        assertEquals("Duomu 正在后台同步", stale.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        assertEquals(
            context.getString(R.string.ka_body_stale, noticeFreshness.toMinutes()),
            stale.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString(),
        )
        assertEquals("待同步", stale.publicVersion?.extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString())

        val idle = KeepAliveNotificationViews.build(context, known(CompanionStatusCounts(0, 0, 0, 4, 7, 7)))
        assertEquals("Duomu 正在后台同步", idle.extras.getCharSequence(Notification.EXTRA_TITLE)?.toString())
        assertEquals("空闲 · 在线 7/7 · 今日完成 4", idle.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString())
        assertEquals("空闲", idle.publicVersion?.extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString())
    }

    @Test
    fun compactAndExpandedBarsShareOneAttentionCount() {
        val counts = known(CompanionStatusCounts(2, 3, 4, 1, 1, 1))
        val bar = KeepAliveNotificationViews.build(context, counts, expandedFallback = true)
        val expected = "待确认 5 · 进行中 4 · 今日完成 1"
        assertEquals(expected, bar.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString())
        assertEquals(expected, bar.extras.getCharSequenceArray(Notification.EXTRA_TEXT_LINES)?.first()?.toString())
    }

    @Test
    fun missingFeedsOmitTheirCountsInsteadOfShowingZero() {
        val values = CompanionStatusCounts(1, 0, 11, 28, 7, 7)
        fun body(counts: NotificationCounts, expanded: Boolean = false) =
            KeepAliveNotificationViews.build(context, counts, expandedFallback = expanded)

        // 05-omit-tasks: fresh pending stays, 进行中 is dropped.
        assertEquals(
            "待确认 1 · 今日完成 28",
            body(known(values, setOf(CountField.IN_PROGRESS))).extras.getCharSequence(Notification.EXTRA_TEXT)?.toString(),
        )
        // 05-omit-completed: 今日完成 is dropped, never 0.
        assertEquals(
            "待确认 1 · 进行中 11",
            body(known(values, setOf(CountField.COMPLETED))).extras.getCharSequence(Notification.EXTRA_TEXT)?.toString(),
        )
        // 05-omit-state: InboxStyle drops 待回复, and idle is not inferred without STATE.
        val noState = setOf(CountField.REPLY, CountField.ONLINE)
        val inbox = body(known(values, noState), expanded = true)
        assertEquals(
            listOf("待确认 1 · 进行中 11 · 今日完成 28"),
            inbox.extras.getCharSequenceArray(Notification.EXTRA_TEXT_LINES)?.map(CharSequence::toString),
        )
        val idleWithoutState = body(known(CompanionStatusCounts(0, 0, 0, 28, 0, 0), noState))
        assertEquals("今日完成 28", idleWithoutState.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString())
        assertEquals("运行中", idleWithoutState.publicVersion?.extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString())
        // An ok STATE with stale replies-only sample still keeps the known fields; a sampled 0 stays 0.
        assertEquals(
            "空闲 · 在线 7/7",
            body(known(CompanionStatusCounts(0, 0, 0, 0, 7, 7), setOf(CountField.COMPLETED)))
                .extras.getCharSequence(Notification.EXTRA_TEXT)?.toString(),
        )
        assertEquals(
            "进行中 11（collie 2 · 跨项目 1）",
            KeepAliveNotificationViews.build(
                context, known(CompanionStatusCounts(0, 0, 11, 0, 7, 7), setOf(CountField.COMPLETED)),
                groupSummary = sampleSummary(),
            ).extras.getCharSequence(Notification.EXTRA_TEXT)?.toString(),
        )
    }

    /** Review r1 P1-4: a sampled 0 that is the only known field is shown, not 待同步. */
    @Test
    fun onlySampledZeroIsShownInsteadOfStale() {
        val onlyTasks = NotificationCounts(CompanionStatusCounts(0, 0, 0, 0, 0, 0), setOf(CountField.IN_PROGRESS))
        assertEquals(
            "进行中 0",
            KeepAliveNotificationViews.build(context, onlyTasks).extras.getCharSequence(Notification.EXTRA_TEXT)?.toString(),
        )
        assertEquals(
            listOf("进行中 0"),
            KeepAliveNotificationViews.build(context, onlyTasks, expandedFallback = true)
                .extras.getCharSequenceArray(Notification.EXTRA_TEXT_LINES)?.map(CharSequence::toString),
        )
    }
}
