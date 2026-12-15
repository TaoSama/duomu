package io.github.taosama.duomu.notification.vivo

import android.Manifest
import android.app.Application
import android.app.Notification
import android.app.NotificationManager
import io.github.taosama.duomu.R
import io.github.taosama.duomu.notification.REMINDER_CHANNEL
import io.github.taosama.duomu.sync.DecisionResult
import io.github.taosama.duomu.ui.Routes
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class SuperXDecisionFeedbackTest {
    private val app get() = RuntimeEnvironment.getApplication()
    private val manager get() = requireNotNull(app.getSystemService(NotificationManager::class.java))
    private val scope = "a".repeat(64)
    private val id = "e12"
    private lateinit var feedback: SuperXDecisionFeedback

    @Before
    fun setUp() {
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        feedback = SuperXDecisionFeedback(app)
    }

    private fun titles() = manager.activeNotifications.map { it.notification.extras.getString(Notification.EXTRA_TITLE) }

    @Test
    fun unconfirmedTapPostsRedactedReminderChannelNoticeWithTimeoutBackToTheDecision() {
        feedback.report(scope, id, feedback.begin(), DecisionResult.STILL_OPEN, scope, decisionTitle = "确认发版")

        val posted = manager.activeNotifications.single()
        assertTrue(posted.tag.startsWith("collie-decision-feedback/"))
        assertTrue(posted.id !in setOf(1, 2, VivoSuperX.NOTIFICATION_ID))
        val notification = posted.notification
        assertEquals(REMINDER_CHANNEL, notification.channelId)
        assertEquals(
            NotificationManager.IMPORTANCE_DEFAULT,
            manager.getNotificationChannel(REMINDER_CHANNEL)?.importance,
        )
        assertEquals(null, manager.getNotificationChannel(LEGACY_DECISION_FEEDBACK_CHANNEL))
        assertEquals(DECISION_FEEDBACK_TIMEOUT.toMillis(), notification.timeoutAfter)
        assertEquals(Notification.VISIBILITY_PRIVATE, notification.visibility)
        assertEquals("操作未确认", notification.extras.getString(Notification.EXTRA_TITLE))
        assertEquals("确认发版 · 打开 Duomu 核对", notification.extras.getString(Notification.EXTRA_TEXT))
        val publicVersion = requireNotNull(notification.publicVersion)
        assertEquals(Notification.VISIBILITY_PUBLIC, publicVersion.visibility)
        assertEquals("操作未确认", publicVersion.extras.getString(Notification.EXTRA_TITLE))
        assertEquals("打开 Duomu 核对", publicVersion.extras.getString(Notification.EXTRA_TEXT))
        assertTrue("no resubmission button", notification.actions.isNullOrEmpty())
        assertTrue(notification.flags and Notification.FLAG_AUTO_CANCEL != 0)
        val intent = shadowOf(requireNotNull(notification.contentIntent)).savedIntent
        assertEquals("#/d/$id", Routes.route(intent))
        assertEquals(scope, Routes.expectedScope(intent))
    }

    @Test
    fun reconcileWithdrawsUnconfirmedFeedbackWhenClosedElsewhereAndKeepsAlreadyClosed() {
        val older = feedback.begin()
        feedback.report(scope, id, older, DecisionResult.UNVERIFIED, scope, decisionTitle = "确认发版")
        feedback.report(scope, "e13", feedback.begin(), DecisionResult.ALREADY_CLOSED, scope, decisionTitle = "旧确认")
        feedback.report(scope, "e14", feedback.begin(), DecisionResult.STILL_OPEN, scope, decisionTitle = "仍在等待")

        // e12 closed on another device; e14 stays open; e13 was explicit ALREADY_CLOSED feedback.
        feedback.reconcile(scope, openDecisionIds = setOf("e14"))
        assertEquals(listOf("这条确认已处理", "操作未确认"), titles())
        assertEquals(
            "仍在等待 · 打开 Duomu 核对",
            manager.activeNotifications.last().notification.extras.getString(Notification.EXTRA_TEXT),
        )

        // An older failure for the reconciled e12 cannot resurrect its notice.
        feedback.report(scope, id, older, DecisionResult.STILL_OPEN, scope)
        assertEquals(2, manager.activeNotifications.size)
    }

    @Test
    fun resultsMapToOneNoticePerDecisionAndSuccessWithdrawsIt() {
        for (result in listOf(DecisionResult.UNVERIFIED, DecisionResult.CHANGED, null)) {
            feedback.report(scope, id, feedback.begin(), result, scope)
        }
        assertEquals(listOf("操作未确认"), titles())
        feedback.report(scope, id, feedback.begin(), DecisionResult.ALREADY_CLOSED, scope)
        assertEquals(listOf(app.getString(R.string.decision_already_closed)), titles())
        feedback.report(scope, id, feedback.begin(), DecisionResult.IN_FLIGHT, scope)
        feedback.report(scope, id, feedback.begin(), DecisionResult.SESSION_CHANGED, scope)
        assertEquals(listOf("这条确认已处理"), titles())

        feedback.report(scope, "e13", feedback.begin(), DecisionResult.STILL_OPEN, scope)
        assertEquals(2, manager.activeNotifications.size)
        feedback.settle(scope, id)
        assertEquals(listOf("操作未确认"), titles())
    }

    /** R1 P1-1: an older failure finishing after a successful retry must not bring the notice back. */
    @Test
    fun olderFailureCannotRestoreFeedbackAfterSuccessfulRetryFinishes() {
        val first = feedback.begin()
        feedback.begin() // the retry that succeeds
        feedback.settle(scope, id)
        feedback.report(scope, id, first, DecisionResult.STILL_OPEN, scope)
        assertTrue(manager.activeNotifications.isEmpty())

        // A real new tap afterwards still reports that the decision is closed.
        feedback.report(scope, id, feedback.begin(), DecisionResult.ALREADY_CLOSED, scope)
        assertEquals(listOf("这条确认已处理"), titles())
    }

    /** Review r1 P1-2: an older failure cannot overwrite a newer 这条确认已处理. */
    @Test
    fun lateFailureCannotReplaceNewerAlreadyClosedFeedback() {
        val older = feedback.begin()
        feedback.report(scope, id, feedback.begin(), DecisionResult.ALREADY_CLOSED, scope)
        feedback.report(scope, id, older, DecisionResult.STILL_OPEN, scope)
        assertEquals(listOf("这条确认已处理"), titles())
        // In-flight and session changes do not advance the order; a newer real failure still shows.
        feedback.report(scope, id, feedback.begin(), DecisionResult.IN_FLIGHT, scope)
        feedback.report(scope, id, feedback.begin(), DecisionResult.UNVERIFIED, scope)
        assertEquals(listOf("操作未确认"), titles())
    }

    @Test
    fun replacedOrStaleScopeCannotPostAndClearingRemovesOnlyFeedback() {
        val otherScope = "b".repeat(64)
        feedback.report(scope, id, feedback.begin(), DecisionResult.UNVERIFIED, otherScope)
        feedback.report(scope, id, feedback.begin(), DecisionResult.UNVERIFIED, null)
        assertTrue(manager.activeNotifications.isEmpty())

        feedback.report(scope, id, feedback.begin(), DecisionResult.UNVERIFIED, scope)
        manager.notify(2, manager.activeNotifications.single().notification)
        feedback.clear()
        assertEquals(2, manager.activeNotifications.single().id)
    }

    /** R2 P1-1: the 9s wait expires before the runtime accepts the tap; a late success clears it. */
    @OptIn(ExperimentalCoroutinesApi::class)
    @Test
    fun timeoutAtNineSecondsBeforeRuntimeAcceptancePostsFeedbackAndLateSuccessClearsIt() = runTest {
        val accepted = CompletableDeferred<DecisionResult>()
        val attempt = feedback.begin()
        var done = false
        launch {
            val result = awaitSuperXDecision(9_000) { accepted.await() }
            feedback.report(scope, id, attempt, result, scope)
            done = true
        }
        advanceTimeBy(8_999)
        runCurrent()
        assertTrue(!done && manager.activeNotifications.isEmpty())
        advanceTimeBy(1)
        runCurrent()
        assertTrue(done)
        assertEquals(listOf("操作未确认"), titles())

        // The runtime accepts and settles the write later; its success path withdraws the notice.
        feedback.settle(scope, id)
        assertTrue(manager.activeNotifications.isEmpty())
    }

    @Test
    fun submissionFailureOffersTheFeedbackRoute() = runTest {
        val result = awaitSuperXDecision(9_000) { error("submission failed") }
        feedback.report(scope, id, feedback.begin(), result, scope)
        assertEquals(listOf("操作未确认"), titles())
        assertNotEquals(null, manager.activeNotifications.single().notification.contentIntent)
    }
}
