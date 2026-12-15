package io.github.taosama.duomu.sync

import io.github.taosama.duomu.data.HubHttpException
import io.github.taosama.duomu.data.PendingDecision
import kotlinx.coroutines.test.runTest
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.IOException
import java.time.Instant

class CheckProtocolTest {
    private val checkSnapshot = PendingDecision("e1", check = true)
    private val optionSnapshot = PendingDecision("e1", options = listOf("按原计划", "先审阅"))
    private val ack = DecisionAction("e1")
    private val choose = DecisionAction("e1", "先审阅")
    private val openCheck = JSONObject("""{"id":"e1","kind":"check","status":"open"}""")
    private val openOptions =
        JSONObject("""{"id":"e1","kind":"options","status":"open","options":["按原计划","先审阅"]}""")

    @Test fun freshCheckPostsOnlyAfterMatchingOpenCheck() = runTest {
        val calls = mutableListOf<String>()
        val flow = CheckProtocol(
            readDecision = { calls.add("detail:$it"); openCheck },
            refreshPending = { error("unexpected refresh") },
            postDecision = { calls.add("post:${it.id}"); assertEquals(ack, it); true },
            isCurrent = { true },
        )
        assertEquals(DecisionResult.ACKNOWLEDGED, flow.run(ack, fresh = true))
        assertEquals(listOf("detail:e1", "post:e1"), calls)
    }

    @Test fun staleCheckSilentlyRefreshesAndSubmitsAfterRecheckingOpen() = runTest {
        val calls = mutableListOf<String>()
        val flow = CheckProtocol(
            readDecision = { calls.add("detail"); openCheck },
            refreshPending = { calls.add("refresh"); checkSnapshot },
            postDecision = { calls.add("post"); assertEquals(ack, it); true },
            isCurrent = { true },
        )
        assertEquals(DecisionResult.ACKNOWLEDGED, flow.run(ack, fresh = false))
        assertEquals(listOf("refresh", "detail", "post"), calls)
    }

    @Test fun staleCheckNeverWritesWhenTheRefreshedSnapshotChanged() = runTest {
        for ((refreshed, result) in listOf(
            null to DecisionResult.ALREADY_CLOSED, optionSnapshot to DecisionResult.CHANGED,
        )) {
            val flow = CheckProtocol(
                readDecision = { error("unexpected detail") },
                refreshPending = { refreshed },
                postDecision = { error("unexpected submit") },
                isCurrent = { true },
            )
            assertEquals(result, flow.run(ack, fresh = false))
        }
    }

    @Test fun choiceWritesTheExactOptionAfterTheDetailCheck() = runTest {
        val calls = mutableListOf<String>()
        val flow = CheckProtocol(
            readDecision = { calls.add("detail:$it"); openOptions },
            refreshPending = { error("unexpected refresh") },
            postDecision = { calls.add("post:${it.choice}"); true },
            isCurrent = { true },
        )
        assertEquals(DecisionResult.CHOSEN, flow.run(choose, fresh = true))
        assertEquals(listOf("detail:e1", "post:先审阅"), calls)
    }

    @Test fun mismatchedClosedOrOversizedDecisionsCannotBeChosen() = runTest {
        val incompatible = listOf(
            """{"id":"e2","kind":"options","status":"open","options":["先审阅"]}""",
            """{"id":"e1","kind":"options","status":"done","options":["先审阅"]}""",
            """{"id":"e1","kind":"options","status":"open","options":["按原计划"]}""",
            """{"id":"e1","kind":"options","status":"open","options":["1","2","3","先审阅"]}""",
            """{"id":"e1","kind":"dialog","status":"open","options":["先审阅"]}""",
        )
        for (detail in incompatible) {
            val flow = CheckProtocol(
                readDecision = { JSONObject(detail) },
                refreshPending = { optionSnapshot },
                postDecision = { error("unexpected submit") },
                isCurrent = { true },
            )
            assertEquals(DecisionResult.CHANGED, flow.run(choose, fresh = true))
        }
    }

    @Test fun expiredSessionCannotCommitEvenIfItChangedDuringARead() = runTest {
        var current = true
        val flow = CheckProtocol(
            readDecision = { current = false; openCheck },
            refreshPending = { error("unexpected refresh") },
            postDecision = { error("old scope submit") },
            isCurrent = { current },
        )
        assertEquals(DecisionResult.SESSION_CHANGED, flow.run(ack, fresh = true))
    }

    @Test fun bothConflictAndMissingResponseReconcileWithoutPostingAgain() = runTest {
        for (status in listOf(409, 404)) {
            var details = 0
            var posts = 0
            var lists = 0
            val flow = CheckProtocol(
                readDecision = { if (details++ == 0) openOptions else throw HubHttpException(404) },
                refreshPending = { lists++; null },
                postDecision = { posts++; throw HubHttpException(status) },
                isCurrent = { true },
            )
            assertEquals(DecisionResult.ALREADY_CLOSED, flow.run(choose, fresh = true))
            assertEquals(2, details)
            assertEquals(1, lists)
            assertEquals(1, posts)
        }
    }

    @Test fun uncertainOfflineReceiptRetainsCacheAndDoesNotRetry() = runTest {
        var posts = 0
        val flow = CheckProtocol(
            readDecision = { if (posts == 0) openCheck else throw IOException("offline") },
            refreshPending = { throw IOException("offline") },
            postDecision = { posts++; throw IOException("response lost") },
            isCurrent = { true },
        )
        assertEquals(DecisionResult.UNVERIFIED, flow.run(ack, fresh = true))
        assertEquals(1, posts)
    }

    @Test fun twoMinuteFreshnessAndPairScopedDuplicateGuard() {
        val now = Instant.parse("2026-12-01T10:00:00Z")
        assertFalse(SyncPolicy.checkIsFresh(now, null))
        assertFalse(SyncPolicy.checkIsFresh(now, now.plusSeconds(1)))
        assertFalse(SyncPolicy.checkIsFresh(now, now.minusSeconds(120)))
        assertTrue(SyncPolicy.checkIsFresh(now, now.minusSeconds(119)))
        assertTrue(ack.matches(checkSnapshot))
        assertFalse(ack.matches(optionSnapshot))
        assertFalse(ack.matches(optionSnapshot.copy(check = true)))
        val pairOne = CheckInFlight()
        val pairTwo = CheckInFlight()
        assertTrue(pairOne.begin("e1"))
        assertFalse(pairOne.begin("e1"))
        assertTrue(pairTwo.begin("e1"))
        pairOne.end("e1")
        assertTrue(pairOne.begin("e1"))
    }
}
