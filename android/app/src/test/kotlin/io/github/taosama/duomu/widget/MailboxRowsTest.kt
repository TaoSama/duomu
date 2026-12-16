package io.github.taosama.duomu.widget

import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.BlockedPane
import io.github.taosama.duomu.data.CompletedItem
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.DeliveryBranch
import io.github.taosama.duomu.data.DeliveryItem
import io.github.taosama.duomu.data.InboxItem
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.data.TaskItem
import io.github.taosama.duomu.ui.Routes
import java.time.Instant
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class MailboxRowsTest {
    private val task = "tasks/sample review.md"
    private val dashboard = Dashboard(
        pending = listOf(
            PendingDecision(id = "e123", summary = "Build complete", check = true, taskPath = task, taskTitle = "Review"),
            PendingDecision(id = "e124", summary = "Choose approach", options = listOf("One", "Two")),
        ),
        blocked = listOf(
            BlockedPane(id = "pane@node-a", sig = "current"),
            BlockedPane(id = "pane-other"),
        ),
        tasks = listOf(
            TaskItem(
                path = task, title = "Review", status = "review",
                delivery = DeliveryItem(branch = DeliveryBranch("sample-branch", "", "", "")),
            ),
        ),
        inbox = listOf(InboxItem(id = "example:team", channel = "example", chat = "team", unread = 2)),
    )

    @Test fun decisionRowsOnlyExposeQuickConfirmationForCheckItems() {
        val rows = dashboard.rows().selected

        assertEquals(Routes.decision("e123"), rows[0].route)
        assertEquals("Review", rows[0].title)
        assertEquals("Build complete", rows[0].summary)
        assertEquals("e123", rows[0].checkId)
        assertEquals(Routes.decision("e124"), rows[1].route)
        assertNull(rows[1].checkId)
        assertEquals(Routes.paneDecision("pane@node-a"), rows[2].route)
        assertNull(rows[2].checkId)
        assertEquals(Routes.pane("pane-other"), rows[3].route)
        assertEquals("#/collie?delivery=tasks%2Fsample%20review.md", rows[4].route)
    }

    @Test fun mixedCheckFlagDoesNotExposeOptionSubmission() {
        val mixed = PendingDecision(id = "e200", check = true, options = listOf("One"))
        val rows = Dashboard(pending = listOf(mixed)).rows()
        assertNull(rows.selected.single().checkId)
    }

    @Test fun inexactOrRetiredFilterDoesNotLeakUnrelatedRows() {
        val config = WidgetConfig(filter = WidgetFilter.bound(WidgetFilterType.TASK, "current", task))
        val rows = dashboard.rows(config, "current")
        val retired = dashboard.rows(config, "retired")

        assertEquals(1, rows.pendingCount)
        assertEquals(listOf(WidgetModule.PENDING, WidgetModule.TASKS), rows.selected.map { it.module })
        assertEquals(MailboxRows(0, emptyList()), retired)
    }

    @Test fun inboxSelectionAndHiddenDecisionCountAreLocalToWidget() {
        val config = WidgetConfig(modules = setOf(WidgetModule.INBOX), categoryName = WidgetCategory.INBOX.name)
        val rows = dashboard.rows(config)
        assertEquals(0, rows.pendingCount)
        assertEquals("#/inbox/example/team", rows.selected.single().route)
    }

    @Test fun multipleCompletedTasksOpenWorkbenchOnlyWhenEnabled() {
        val config = WidgetConfig(modules = setOf(WidgetModule.COMPLETED))
        val latest = CompletedItem("tasks/done/review.md", "Review")
        val history = Dashboard(
            completed = listOf(latest, CompletedItem("tasks/done/build.md", "Build")),
        )
        assertEquals(Routes.task(latest.path), history.rows(config).selected.single().route)
        assertEquals(Routes.completed(), history.copy(workbenchEnabled = true).rows(config).selected.single().route)
    }

    @Test fun archivedBlockedPanesStayOutOfMailboxRows() {
        val rows = Dashboard(
            blocked = listOf(
                BlockedPane(id = "pane-live", sig = "s1"),
                BlockedPane(id = "pane-archived", sig = "s2", archived = true),
            ),
        ).rows()

        assertEquals(1, rows.pendingCount)
        assertEquals(listOf(Routes.paneDecision("pane-live")), rows.selected.map { it.route })
    }

    @Test fun countAndOrderIncludeBothDecisionAndSessionRows() {
        val rows = dashboard.copy(
            blocked = listOf(BlockedPane(id = "pane-new", at = Instant.parse("2026-12-04T00:00:00Z"))),
        ).rows()

        assertEquals(3, rows.pendingCount)
        assertEquals(listOf(WidgetModule.BLOCKED, WidgetModule.PENDING, WidgetModule.PENDING), rows.selected.take(3).map { it.module })
        assertEquals("会话确认", rows.selected.first().title)
        assertEquals("待你查看", rows.selected.first().summary)
        assertEquals("电脑", strings.get(WidgetCategory.NODES.label))
    }

    private fun Dashboard.rows(config: WidgetConfig = WidgetConfig(), scope: String = "test"): MailboxRows =
        mailboxRows(config, WidgetSize.WIDE_TALL, 1f, scope, strings)

    private val strings = MailboxStrings { resource, _ ->
        when (resource) {
            R.string.mailbox_pending -> "待你确认"
            R.string.mailbox_session_confirmation -> "会话确认"
            R.string.companion_attention_fallback -> "待你查看"
            R.string.mailbox_computers -> "电脑"
            else -> resource.toString()
        }
    }
}
