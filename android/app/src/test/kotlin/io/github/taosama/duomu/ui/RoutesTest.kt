package io.github.taosama.duomu.ui

import io.github.taosama.duomu.data.DeliveryArtifact
import io.github.taosama.duomu.data.DeliveryBranch
import io.github.taosama.duomu.data.DeliveryItem
import io.github.taosama.duomu.data.TaskItem
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class RoutesTest {
    @Test fun acceptsWorkbenchEntryRoutesAlongsideTheStandaloneInbox() {
        val routes = listOf(
            Routes.workbench() to "#/wb",
            Routes.workbenchMessages() to "#/wb/_/messages",
            Routes.completed() to "#/wb/_/completed/all",
            Routes.inbox() to "#/auto/inbox",
        )
        for ((route, expected) in routes) {
            assertEquals(expected, route)
            assertTrue(Routes.valid(route))
        }
        assertFalse(Routes.valid("#/wb/_/messages?redirect=https://example.org"))
    }

    @Test fun encodesPaneDeliveryAndInboxSeparately() {
        assertEquals("#/devices/machines", Routes.devices())
        assertEquals("#/auto/timers", Routes.timers())
        assertTrue(Routes.valid(Routes.devices()))
        assertTrue(Routes.valid(Routes.timers()))
        assertTrue(Routes.valid("#/devices"))
        assertTrue(Routes.valid("#/auto"))
        assertEquals("#/d/e123", Routes.decision("e123"))
        assertEquals("#/d/pane/p-1%40remote", Routes.paneDecision("p-1@remote"))
        assertEquals("#/collie?delivery=tasks%2Fa%20b.md", Routes.delivery("tasks/a b.md"))
        assertEquals("#/auto/memory?file=tasks%2Fdone%2Fa.md", Routes.task("tasks/done/a.md"))
        assertEquals("#/inbox/larkx/a%2Fb/thread-one", Routes.inbox("larkx", "a/b", "thread-one"))
        assertTrue(Routes.valid(Routes.inbox("larkx", "a/b", "thread-one")!!))
        assertTrue(Routes.valid(Routes.delivery("tasks/阶段 (一).md")!!))
    }

    @Test fun acceptsTheMainChatUnderBothNames() {
        for (main in listOf("#/collie", "#/duomu")) {
            for (rest in listOf("", "?entry=e12", "?delivery=tasks%2Fa%20b.md")) {
                assertTrue(main + rest, Routes.valid(main + rest))
            }
            for (rest in listOf("x", "/x", "?entry=x", "?entry=e1&delivery=a", "?delivery=tasks%2F..%2Fa.md")) {
                assertFalse(main + rest, Routes.valid(main + rest))
            }
        }
    }

    @Test fun taskDeliveryRequiresEvidenceAndKeepsTheDeliveryDeepLink() {
        val task = TaskItem("tasks/a b.md")
        assertNull(Routes.deliveryFor(task))
        assertNull(Routes.deliveryFor(task.copy(delivery = DeliveryItem(status = "none"))))
        assertNull(Routes.deliveryFor(task.copy(delivery = DeliveryItem(status = "unknown"))))

        // The Hub can supply branch or archived evidence without a matching PR.
        val branch = DeliveryItem(status = "none", branch = DeliveryBranch("feature", "abc", "", ""))
        val archive = DeliveryItem(
            status = "none",
            artifacts = listOf(DeliveryArtifact("report.md", "Report", "report", "abc", true, null)),
        )
        assertEquals("#/collie?delivery=tasks%2Fa%20b.md", Routes.deliveryFor(task.copy(delivery = branch)))
        assertEquals("#/collie?delivery=tasks%2Fa%20b.md", Routes.deliveryFor(task.copy(delivery = archive)))
        assertNull(Routes.deliveryFor(task.copy(path = "tasks/../a.md", delivery = branch)))
    }

    @Test fun rejectsNonCollieRoutesAndUnsafeTaskPaths() {
        for (route in listOf(
            "https://example.org", "#//example.org", "#/collie?entry=e1&delivery=a",
            "#/collie?delivery=tasks%2F..%2Fa.md", "#/collie?delivery=%2Ftasks%2Fa.md",
            "#/auto/memory?file=tasks%2Fa%00.md", "#/p/%ZZ", "#/inbox/c//t",
        )) assertFalse(route, Routes.valid(route))
        assertNull(Routes.inbox("channel", "a/b", "thread-one"))
        assertEquals("#/inbox/channel/a%21b", Routes.inbox("channel", "a!b"))
        assertNull(Routes.delivery("tasks/done/a.md"))
        assertNull(Routes.task("tasks/sub/a.md"))
        assertNull(Routes.task("tasks/a\\b.md"))
    }
}
