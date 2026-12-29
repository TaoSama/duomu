package io.github.taosama.duomu.notification

import android.app.Application
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.CompanionStatusCounts
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class StatusCapsuleTest {
    private val context get() = RuntimeEnvironment.getApplication()

    private fun counts(
        pending: Int = 0,
        reply: Int = 0,
        running: Int = 0,
        done: Int = 0,
    ) = CompanionStatusCounts(
        pendingConfirm = pending,
        awaitingReply = reply,
        inProgress = running,
        completedToday = done,
        onlineComputers = 7,
        totalComputers = 7,
    )

    @Test
    fun priorityIsPendingThenReplyThenExclusiveAnomalyThenRunningThenIdle() {
        assertEquals("待确认 3", statusCapsuleText(context, counts(pending = 1, reply = 2, running = 4), exclusiveAnomalyCount = 1))
        assertEquals("待确认 99+", statusCapsuleText(context, counts(pending = 120)))
        assertEquals("待回复 2", statusCapsuleText(context, counts(reply = 2, running = 4), exclusiveAnomalyCount = 1))
        assertEquals("异常 1", statusCapsuleText(context, counts(running = 9), exclusiveAnomalyCount = 1))
        assertEquals(
            "进行中 9（异常 1）",
            statusCapsuleText(context, counts(running = 9), exclusiveAnomalyCount = 0, totalAnomalyCount = 1),
        )
        assertEquals("进行中 4", statusCapsuleText(context, counts(running = 4, done = 6)))
        assertEquals("运行中", statusCapsuleText(context, counts(done = 6)))
    }

    @Test
    fun attentionUsesOnlyFreshCountsAndFallsBackToRunning() {
        fun label(pending: Int, reply: Int, missing: CountField? = null) = statusCapsuleText(
            context, counts(pending, reply, running = 4), available = CountField.entries.filterNot { it == missing }.toSet(),
        )
        assertEquals("待确认 2", label(2, 0))
        assertEquals("待回复 3", label(0, 3))
        assertEquals("待确认 5", label(2, 3))
        assertEquals("进行中 4", label(0, 0))
        assertEquals("待确认 2", label(2, 3, CountField.REPLY))
        assertEquals("待回复 3", label(2, 3, CountField.PENDING))
        assertEquals("待确认 99+", label(98, 2))
    }

    @Test
    fun compactCountCapsAt99Plus() {
        assertEquals("0", compactCount(0))
        assertEquals("1", compactCount(1))
        assertEquals("99", compactCount(99))
        assertEquals("99+", compactCount(100))
        assertEquals("99+", compactCount(120))
    }

    @Test
    fun homeAndMailboxStringsFollowLabelFirstOrderWithoutRenaming() {
        // Home strings (§4.4B)
        assertEquals("会话 2/5", context.getString(R.string.home_child_sessions, 2, 5))
        assertEquals("在线 7/7", context.getString(R.string.home_online, 7, 7))
        assertEquals("未读会话 3", context.getString(R.string.home_unread, 3))
        assertEquals("2/5 项", context.getString(R.string.home_work_items, 2, 5))

        // Mailbox widget strings (§4.4B)
        assertEquals("待确认 2", context.getString(R.string.mailbox_pending_count, "2"))
        assertEquals("未读 4", context.getString(R.string.mailbox_inbox_unread, 4))
        assertEquals("在线 · 会话 3", context.getString(R.string.mailbox_computer_sessions, 3))
        assertEquals("在线 7 / 7", context.getString(R.string.mailbox_online_total, 7, 7))
        assertEquals("交付成果 2", context.getString(R.string.mailbox_artifact_count, 2))
        assertEquals("2 / 5 项 · 失败 1", context.getString(R.string.mailbox_work_items_failed, 2, 5, 1))
        assertEquals("子会话 2 / 5", context.getString(R.string.mailbox_child_sessions, 2, 5))
        assertEquals("待你确认 2 · 可点已看 1", context.getString(R.string.mailbox_settings_pending_summary, 2, 1))
        assertEquals("等待继续的会话 1", context.getString(R.string.mailbox_settings_blocked_summary, 1))
        assertEquals("任务 9 · 有交付 2", context.getString(R.string.mailbox_settings_tasks_summary, 9, 2))
        assertEquals("正在运行的工作流 1 / 3", context.getString(R.string.mailbox_settings_workflows_summary, 1, 3))
        assertEquals("有未读或提及的会话 2", context.getString(R.string.mailbox_settings_inbox_summary, 2))
        assertEquals("今天完成任务 4", context.getString(R.string.mailbox_settings_completed_summary, 4))
        assertEquals("启用 3", context.getString(R.string.mailbox_settings_timers_summary, 3))
        assertEquals("启用 3 · 下次 09:00", context.getString(R.string.mailbox_settings_timers_summary_next, 3, "09:00"))
    }
}
