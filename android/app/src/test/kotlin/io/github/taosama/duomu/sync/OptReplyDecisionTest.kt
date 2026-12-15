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

class OptReplyDecisionTest {
    private val twoOptions = PendingDecision("e1", options = listOf("移到 archive 留档", "直接删掉"))
    private val oneOption = PendingDecision("e2", options = listOf("继续"))
    private val threeOptions = PendingDecision("e3", options = listOf("直接开 PR", "我先看看", "先不发"))
    private val fourOptions = PendingDecision("e4", options = listOf("打包体积", "接口瀑布", "字体", "图片"))
    private val requireChoice = PendingDecision("e5", options = listOf("先做任务面板", "先做通知"), requireChoice = true)
    private val checkOnly = PendingDecision("e6", check = true)

    private val openOptions = JSONObject(
        """{"id":"e1","kind":"options","status":"open","options":["移到 archive 留档","直接删掉"]}""",
    )
    private val openRequireChoice = JSONObject(
        """{"id":"e1","kind":"options","status":"open","require_choice":true,"options":["移到 archive 留档","直接删掉"]}""",
    )

    @Test fun visibilityFollowsNativeChoiceAndDuplicateRules() {
        assertTrue(twoOptions.canWriteReply)
        assertTrue(twoOptions.canDelegateToDuomu)

        assertTrue(oneOption.canWriteReply)
        assertFalse(oneOption.canDelegateToDuomu)

        assertTrue(threeOptions.canWriteReply)
        assertTrue(threeOptions.canDelegateToDuomu)

        assertFalse(fourOptions.canWriteReply)
        assertFalse(fourOptions.canDelegateToDuomu)

        assertFalse(requireChoice.canWriteReply)
        assertFalse(requireChoice.canDelegateToDuomu)

        assertFalse(checkOnly.canWriteReply)
        assertFalse(checkOnly.canDelegateToDuomu)

        val dupSamples = listOf(
            "你来定吧",
            "「你来定」！",
            "交给 Collie",
            "就决定交给你了",
            "都听你的",
            "**Up to you**.",
            "Your call!",
            "dealer's choice",
        )
        for (sample in dupSamples) {
            val item = PendingDecision("dup", options = listOf("保留", sample))
            assertTrue("canWriteReply should remain true for $sample", item.canWriteReply)
            assertFalse("canDelegateToDuomu should hide for $sample", item.canDelegateToDuomu)
        }
    }

    @Test fun freshCustomReplyPostsReplyFieldAndReturnsReplied() = runTest {
        val action = DecisionAction("e1", reply = "  先别删，查下 CI  ")
        val calls = mutableListOf<String>()
        val flow = CheckProtocol(
            readDecision = { calls.add("detail:$it"); openOptions },
            refreshPending = { error("unexpected refresh") },
            postDecision = { calls.add("post:${it.trimmedReply}"); true },
            isCurrent = { true },
        )
        assertEquals(DecisionResult.REPLIED, flow.run(action, fresh = true))
        assertEquals(listOf("detail:e1", "post:先别删，查下 CI"), calls)
    }

    @Test fun freshDelegatePostsCollieReplyAndReturnsDelegated() = runTest {
        val action = DecisionAction("e1", reply = DELEGATE_REPLY_TEXT, delegated = true)
        val calls = mutableListOf<String>()
        val flow = CheckProtocol(
            readDecision = { calls.add("detail:$it"); openOptions },
            refreshPending = { error("unexpected refresh") },
            postDecision = { calls.add("post:${it.trimmedReply}"); true },
            isCurrent = { true },
        )
        assertEquals(DecisionResult.DELEGATED, flow.run(action, fresh = true))
        assertEquals(listOf("detail:e1", "post:交给 Duomu"), calls)
    }

    @Test fun requireChoiceOnServerRejectsReplyAndDelegateBeforePosting() = runTest {
        for (action in listOf(
            DecisionAction("e1", reply = "补充说明"),
            DecisionAction("e1", reply = DELEGATE_REPLY_TEXT, delegated = true),
        )) {
            val flow = CheckProtocol(
                readDecision = { openRequireChoice },
                refreshPending = { twoOptions },
                postDecision = { error("unexpected submit") },
                isCurrent = { true },
            )
            assertEquals(DecisionResult.CHANGED, flow.run(action, fresh = true))
        }
    }

    @Test fun replyFailureWhileStillOpenReturnsStillOpenWithoutRetrying() = runTest {
        var posts = 0
        val action = DecisionAction("e1", reply = "先别删")
        val flow = CheckProtocol(
            readDecision = { openOptions },
            refreshPending = { twoOptions },
            postDecision = { posts++; throw IOException("timeout") },
            isCurrent = { true },
        )
        assertEquals(DecisionResult.STILL_OPEN, flow.run(action, fresh = true))
        assertEquals(1, posts)
    }

    @Test fun replyConflictReconcilesToAlreadyClosed() = runTest {
        var reads = 0
        val action = DecisionAction("e1", reply = DELEGATE_REPLY_TEXT, delegated = true)
        val flow = CheckProtocol(
            readDecision = {
                if (reads++ == 0) openOptions
                else JSONObject("""{"id":"e1","kind":"options","status":"done","options":["移到 archive 留档","直接删掉"]}""")
            },
            refreshPending = { null },
            postDecision = { throw HubHttpException(409) },
            isCurrent = { true },
        )
        assertEquals(DecisionResult.ALREADY_CLOSED, flow.run(action, fresh = true))
    }
}
