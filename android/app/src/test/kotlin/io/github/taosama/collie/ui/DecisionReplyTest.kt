package io.github.taosama.collie.ui

import io.github.taosama.collie.data.AutoPick
import io.github.taosama.collie.data.PendingDecision
import io.github.taosama.collie.sync.AutoPickCancelResult
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Test
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import java.time.Instant

class DecisionReplyTest {
    @Test
    fun openingDraftCancelsAutoPickBeforeOpeningSheet() = runBlocking {
        val item = PendingDecision(
            id = "e1",
            summary = "Choose the next step",
            autoPick = AutoPick(
                choice = "Continue",
                deadline = Instant.parse("2026-12-12T00:00:30Z"),
            ),
        )
        val events = mutableListOf<String>()

        openDecisionReply(
            item = item,
            summaryFallback = "Fallback",
            replySubmitting = false,
            onCancelAutoPick = { id ->
                events += "cancel:$id"
                AutoPickCancelResult.CANCELLED
            },
            onOpen = { target ->
                events += "open:${target.id}"
                assertEquals("Choose the next step", target.summary)
            },
        )

        assertEquals(listOf("cancel:e1", "open:e1"), events)
    }

    @Test
    fun openingDraftForOrdinaryCardDoesNotCallCancel() = runBlocking {
        var cancelCalled = false
        var opened: ReplySheetTarget? = null
        openDecisionReply(
            item = PendingDecision(id = "e2"),
            summaryFallback = "Fallback summary",
            replySubmitting = false,
            onCancelAutoPick = {
                cancelCalled = true
                AutoPickCancelResult.CANCELLED
            },
            onOpen = { opened = it },
        )

        assertFalse(cancelCalled)
        assertEquals(ReplySheetTarget("e2", "Fallback summary"), opened)
    }

    @Test
    fun submittingReplyDoesNotOpenAnotherSheetOrCancel() = runBlocking {
        var opened = false
        openDecisionReply(
            item = PendingDecision(
                id = "e3",
                autoPick = AutoPick("Continue", Instant.parse("2026-12-12T00:00:30Z")),
            ),
            summaryFallback = "Fallback",
            replySubmitting = true,
            onCancelAutoPick = { throw AssertionError("cancel must not be called") },
            onOpen = { opened = true },
        )

        assertFalse(opened)
    }

    @Test
    fun draftSheetWaitsForTheCancelRequestToFinish() = runBlocking {
        val cancelDone = CompletableDeferred<AutoPickCancelResult>()
        var opened = false
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            openDecisionReply(
                item = PendingDecision(
                    id = "e4",
                    autoPick = AutoPick("Continue", Instant.parse("2026-12-12T00:00:30Z")),
                ),
                summaryFallback = "Fallback",
                replySubmitting = false,
                onCancelAutoPick = { cancelDone.await() },
                onOpen = { opened = true },
            )
        }

        assertFalse(opened)
        cancelDone.complete(AutoPickCancelResult.CANCELLED)
        job.join()
        assertEquals(true, opened)
    }

    @Test
    fun draftSheetStaysShutWhenTheCancelDidNotTakeOver() = runBlocking {
        for (result in listOf(
            AutoPickCancelResult.ALREADY_SETTLED,
            AutoPickCancelResult.SESSION_CHANGED,
            AutoPickCancelResult.UNREACHABLE,
        )) {
            var opened = false
            openDecisionReply(
                item = PendingDecision(
                    id = "e5",
                    autoPick = AutoPick("Continue", Instant.parse("2026-12-12T00:00:30Z")),
                ),
                summaryFallback = "Fallback",
                replySubmitting = false,
                onCancelAutoPick = { result },
                onOpen = { opened = true },
            )
            assertFalse("$result opened the sheet", opened)
        }
        var opened = false
        openDecisionReply(
            item = PendingDecision(
                id = "e6",
                autoPick = AutoPick("Continue", Instant.parse("2026-12-12T00:00:30Z")),
            ),
            summaryFallback = "Fallback",
            replySubmitting = false,
            onCancelAutoPick = { AutoPickCancelResult.NOT_SCHEDULED },
            onOpen = { opened = true },
        )
        assertEquals(true, opened)
    }
}
