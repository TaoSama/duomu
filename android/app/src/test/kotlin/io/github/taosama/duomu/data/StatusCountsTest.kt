package io.github.taosama.duomu.data

import org.junit.Assert.assertEquals
import org.junit.Test

class StatusCountsTest {
    @Test
    fun mapsDashboardCountersUsingTheWebPredicates() {
        val dashboard = Dashboard(
            pending = listOf(PendingDecision("e1"), PendingDecision("e2")),
            blocked = listOf(BlockedPane("p1")),
            openTaskCount = 4,
            completed = listOf(
                CompletedItem("tasks/done/a.md", "A"),
                CompletedItem("tasks/done/b.md", "B"),
                CompletedItem("tasks/done/c.md", "C"),
            ),
            nodes = listOf(
                NodeItem(LOCAL_NODE_ID, "Hub", online = true, local = true),
                NodeItem("n2", "Mac", online = false),
            ),
        )

        val counts = dashboard.statusCounts()

        assertEquals(2, counts.pendingConfirm)
        assertEquals(1, counts.awaitingReply)
        assertEquals(4, counts.inProgress)
        assertEquals(3, counts.completedToday)
        assertEquals(1, counts.onlineComputers)
        assertEquals(2, counts.totalComputers)
        assertEquals(3, counts.attentionTotal)
    }

    @Test
    fun emptyDashboardYieldsZeroCountsAndIdleAttention() {
        val counts = Dashboard().statusCounts()

        assertEquals(0, counts.pendingConfirm)
        assertEquals(0, counts.awaitingReply)
        assertEquals(0, counts.inProgress)
        assertEquals(0, counts.completedToday)
        assertEquals(0, counts.onlineComputers)
        assertEquals(0, counts.totalComputers)
        assertEquals(0, counts.attentionTotal)
    }
}
