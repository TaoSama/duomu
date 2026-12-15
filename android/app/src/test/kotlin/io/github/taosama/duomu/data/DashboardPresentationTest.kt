package io.github.taosama.duomu.data

import io.github.taosama.duomu.sync.Feed
import io.github.taosama.duomu.sync.projectPayload
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.Instant

class DashboardPresentationTest {
    private val now = Instant.parse("2026-12-04T09:00:00Z")

    @Test
    fun currentDialogWinsByEventTimeAndNeverUsesAnOlderDialogsCopy() {
        val superView = projectPayload(Feed.SUPER, JSONObject("""
            {"entries":[
                {"id":"e10","at":"2026-12-04T08:44:00Z","ask":{"pane":"pane-a","sig":"old"}},
                {"id":"e12","at":"2026-12-04T08:55:00Z","ask":{"pane":"pane-a","sig":"new","choices":["private-choice"]},
                 "text":"private-conversation"},
                {"id":"e13","at":"2026-12-04T08:58:00Z","text":"workflow"}
            ],"pending":[{"id":"e11","at":"2026-12-04T08:50:00Z","summary":"看一下方案","check":true},
                         {"id":"e14","summary":"请写下你的意见"}],
              "leaders":[{"id":"run1","title":"工作流","state":"running","card":"e13"}]}
        """.trimIndent()))
        val state = JSONObject("""
            {"ok":true,"agents":[{"pane_id":"pane-a","status":"blocked","name":"会话 A","human_at":"2026-12-04T08:00:00Z"}]}
        """.trimIndent())
        val parts = SnapshotParts(
            superView = superView, state = state, pendingFetchedAt = now,
            asks = mapOf("pane-a" to JSONObject("""{"asking":true,"sig":"old","approval":{"question":"上一个问题"}}""")),
        )
        val dashboard = parts.project(now)

        assertFalse(superView.has("entries"))
        assertFalse(superView.toString().contains("private-"))
        assertEquals(3, dashboard.attentionCount)
        assertEquals(listOf(Instant.parse("2026-12-04T08:55:00Z"), Instant.parse("2026-12-04T08:50:00Z"), null),
            dashboard.attentionItems.map { it.at })
        val session = dashboard.attentionItems.first() as AttentionItem.Session
        assertEquals("new", session.item.sig)
        assertEquals("", session.item.summary)
        assertEquals("会话 A", session.item.displayTitle)
        assertFalse(dashboard.pending.last().canAcknowledge)
        assertEquals(Instant.parse("2026-12-04T08:58:00Z"), dashboard.activeLeaders.single().updatedAt)

        val matched = parts.copy(asks = mapOf(
            "pane-a" to JSONObject("""{"asking":true,"sig":"new","approval":{"question":"当前问题"}}"""),
        )).project(now)
        assertEquals("当前问题", matched.blocked.single().summary)
    }

    @Test
    fun untrackedDialogObservationPersistsUntilItsSignatureOrBlockedStatusChanges() {
        val blocked = JSONObject("""{"ok":true,"agents":[{"pane_id":"pane-a","status":"blocked"}]}""")
        val idle = JSONObject("""{"ok":true,"agents":[{"pane_id":"pane-a","status":"idle"}]}""")
        val first = observeStateDialogs(blocked, null, null, now)
        val oldAsk = JSONObject("""{"pane-a":{"asking":true,"sig":"old"}}""")
        val sameDialog = observeStateDialogs(blocked, first, oldAsk, now.plusSeconds(10))
        assertEquals(now, SnapshotParts(state = blocked, lastGoodState = sameDialog).project(now).blocked.single().at)

        val nextAt = now.plusSeconds(20)
        val newAsk = JSONObject("""{"pane-a":{"asking":true,"sig":"new"}}""")
        val nextDialog = observeStateDialogs(blocked, sameDialog, newAsk, nextAt)
        assertEquals(nextAt, SnapshotParts(state = blocked, lastGoodState = nextDialog).project(nextAt).blocked.single().at)

        val cleared = observeStateDialogs(idle, nextDialog, null, now.plusSeconds(30))
        val blockedAgainAt = now.plusSeconds(40)
        val blockedAgain = observeStateDialogs(blocked, cleared, null, blockedAgainAt)
        val dialog = SnapshotParts(
            state = blocked, lastGoodState = blockedAgain, asksFetchedAt = nextAt,
            asks = mapOf("pane-a" to JSONObject("""{"asking":true,"sig":"new","approval":{"question":"上一个问题"}}""")),
        ).project(now).blocked.single()
        assertEquals(blockedAgainAt, dialog.at)
        assertEquals("", dialog.summary)
        assertEquals("", dialog.sig)
    }

    @Test
    fun agedCachedDecisionSurvivesUntilTheHubClearsItsLastSnapshot() {
        val parts = SnapshotParts(
            superView = JSONObject("""{"pending":[{"id":"e11","at":"2026-12-01T08:50:00Z","options":["继续"]}]}"""),
            pendingFetchedAt = now,
        )
        val offlineAt = now.plusSeconds(8 * 24 * 60 * 60)
        val cached = parts.project(offlineAt)
        assertEquals("e11", cached.pending.single().id)
        assertTrue(cached.pending.single().options.isNotEmpty())
        assertEquals("e11", parts.copy(pendingFetchedAt = offlineAt).project(offlineAt).pending.single().id)
        val fresh = parts.copy(superView = JSONObject("""{"pending":null}"""), pendingFetchedAt = offlineAt)
        assertTrue(fresh.project(offlineAt).pending.isEmpty())
    }

    @Test
    fun summariesAndRunningTasksUseActualPayloadCountsAndFreshness() {
        val snapshot = SnapshotParts(
            memory = JSONObject("""
                {"files":[{"name":"tasks/a.md","text":"# 编译"},{"name":"tasks/b.md","text":"# 待办"}],
                 "followup":{"tasks/a.md":{"worker":"a"},"tasks/b.md":{"worker":"b"}}}
            """.trimIndent()),
            superView = JSONObject("""
                {"workers":[{"name":"a","status":"working","pane_id":"pane-a"},{"name":"b","status":"idle"}],
                 "leaders":[{"id":"root","state":"running"},{"id":"child","state":"running","parent":"root"},
                            {"id":"done","state":"completed"}]}
            """.trimIndent()),
            state = JSONObject("""
                {"ok":true,"agents":[{"pane_id":"pane-a","name":"a","status":"compacting"}],
                 "machines":[{"id":"desktop","online":true},{"id":"laptop","online":false}]}
            """.trimIndent()),
            inbox = JSONObject("""
                {"convs":[{"id":"chat:a","ext":"chat","unread":4},{"id":"chat:b","ext":"chat","unread":0},
                          {"id":"chat:c","ext":"chat","muted":true,"unread":7},
                          {"id":"chat:d","ext":"chat","hidden":true,"unread":5}]}
            """.trimIndent()),
            timers = JSONObject("""{"timers":[{"id":"a","enabled":true},{"id":"b","enabled":false}]}"""),
            pendingFetchedAt = now,
            stateFetchedAt = now.minusSeconds(30),
            tasksFetchedAt = now.minusSeconds(10),
        )
        val dashboard = snapshot.project(now)

        assertEquals(listOf("root"), dashboard.activeLeaders.map { it.id })
        assertEquals(listOf("tasks/a.md"), dashboard.activeTasks.map { it.path })
        assertFalse(dashboard.activeTasks.single().long)
        // Super (now) is fresher than state (now - 30s), so worker status freshness comes from super
        // and is bounded by tasksFetchedAt (now - 10s).
        assertEquals(now.minusSeconds(10), dashboard.activeTasks.single().statusFetchedAt)
        val stateFresher = snapshot.copy(pendingFetchedAt = now.minusSeconds(40)).project(now)
        assertEquals(now.minusSeconds(30), stateFresher.activeTasks.single().statusFetchedAt)
        assertNull(dashboard.tasks.first { it.path == "tasks/b.md" }.statusFetchedAt)
        assertEquals(1, dashboard.unreadCount)
        assertEquals(1, dashboard.onlineComputerCount)
        assertEquals(1, dashboard.enabledTimerCount)
    }

    @Test
    fun homeUnreadCountAlignsWithWebBadgeAndExcludesSyntheticGithubItems() {
        // Reproduces the 2026-12-06 mismatch: the IM payload has one unread conversation while
        // the GitHub channel reports view.count=0 but four boolean-unread view items, which
        // inboxItems merges as synthetic github:<id> rows.
        val snapshot = SnapshotParts(
            superView = JSONObject("""{"workers":[],"leaders":[]}"""),
            state = JSONObject("""{"ok":true,"agents":[],"machines":[]}"""),
            inbox = JSONObject("""
                {"convs":[{"id":"chat:main","ext":"larkx","unread":1}],
                 "channels":{"github":{"on":true,"view":{"count":0,"items":[
                   {"id":"pr_42","unread":true},
                   {"id":"pr_43","unread":true},
                   {"id":"pr_44","unread":true},
                   {"id":"pr_45","unread":true}]}}}}
            """.trimIndent()),
            pendingFetchedAt = now,
            stateFetchedAt = now,
            tasksFetchedAt = now,
        )

        val dashboard = snapshot.project(now)

        // The merged inbox still carries all five rows for the inbox list and widget rows...
        assertEquals(5, dashboard.inbox.size)
        // ...but the home cell counts only the one non-muted IM conversation, matching the web
        // workbench badge (the old merge counted 1 + 4 = 5).
        assertEquals(1, dashboard.unreadCount)
        // The widget settings summary keeps the historical unread-or-mention row semantics.
        assertEquals(5, dashboard.inbox.inboxCounts().attentionItems)
    }
}
