package io.github.taosama.duomu.notification.vivo

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.util.Log
import io.github.taosama.duomu.DuomuApplication
import io.github.taosama.duomu.notification.ScopedNotificationDecision
import io.github.taosama.duomu.notification.isDeviceLocked
import io.github.taosama.duomu.sync.DecisionResult
import io.github.taosama.duomu.sync.decisionTitle
import io.github.taosama.duomu.sync.reportDecisionFeedback
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull

/**
 * Receives taps on the SuperX template-8 option buttons.
 *
 * Each button PendingIntent carries the same scope / decision / action-key / choice identity
 * as the ordinary notification actions. The intent is validated through
 * [ScopedNotificationDecision] (same scope hash, route id and choice hash checks) and then handed
 * to the exact same CompanionRuntime decision path — check freshness, submit to the Hub,
 * reconcile the snapshot, re-render notifications — that the transparent
 * DecisionNotificationActivity uses for the standard notification buttons.
 *
 * A broadcast destination is used instead of an Activity so tapping an island option stays
 * silent (no activity flash, no extra system prompt) and the island card updates from
 * the resulting snapshot refresh. A result that is not confirmed within the wait, or a decision
 * that was already closed, is surfaced through [SuperXDecisionFeedback].
 */
internal class SuperXDecisionReceiver : BroadcastReceiver() {

    override fun onReceive(context: Context, intent: Intent) {
        val request = requestFrom(intent)
        if (request == null) {
            Log.w(VivoSuperX.LOG_TAG, "SuperX button intent failed validation: $intent")
            return
        }
        val application = context.applicationContext as? DuomuApplication
        if (application == null) {
            Log.w(VivoSuperX.LOG_TAG, "DuomuApplication unavailable while handling SuperX decision")
            return
        }

        val runtime = application.runtime
        val (id, choice) = request.action
        val title = runtime.decisionTitle(request.scope, id)
        val attempt = runtime.notifications.decisionFeedback.begin()
        val pendingResult = goAsync()
        if (isDeviceLocked(context)) {
            Log.i(VivoSuperX.LOG_TAG, "SuperX broadcast decision blocked while device locked id=$id")
            runtime.appScope.launch {
                try {
                    runtime.reportDecisionFeedback(request.scope, id, attempt, DecisionResult.UNVERIFIED, title)
                } finally {
                    pendingResult.finish()
                }
            }
            return
        }
        runtime.appScope.launch {
            try {
                val result = awaitSuperXDecision(DECISION_WAIT_MILLIS) {
                    if (choice == null) runtime.acknowledge(id, request.scope) else runtime.decide(id, choice, request.scope)
                }
                Log.i(
                    VivoSuperX.LOG_TAG,
                    "SuperX decision submitted id=$id choice=${choice ?: "<ack>"} result=${result ?: "TIMEOUT"} " +
                        "scope=${request.scope.take(SCOPE_PREFIX_LENGTH)}…",
                )
                runtime.reportDecisionFeedback(request.scope, id, attempt, result, title)
            } finally {
                pendingResult.finish()
            }
        }
    }

    private fun requestFrom(intent: Intent): ScopedNotificationDecision? {
        val scope = intent.getStringExtra(EXTRA_SCOPE) ?: return null
        val decisionId = intent.getStringExtra(EXTRA_DECISION_ID) ?: return null
        val actionKey = intent.getStringExtra(EXTRA_ACTION_KEY) ?: return null
        val choice = intent.getStringExtra(EXTRA_CHOICE)
        return ScopedNotificationDecision.from(scope, decisionId, actionKey, choice)
    }

    companion object {
        const val ACTION_SUPERX_DECISION = "io.github.taosama.collie.action.SUPERX_DECISION"

        const val EXTRA_SCOPE = "collie.superx.scope"
        const val EXTRA_DECISION_ID = "collie.superx.decisionId"
        const val EXTRA_ACTION_KEY = "collie.superx.actionKey"
        const val EXTRA_CHOICE = "collie.superx.choice"

        private const val SCOPE_PREFIX_LENGTH = 8
        private const val DECISION_WAIT_MILLIS = 9_000L
    }
}

/**
 * Stay inside the BroadcastReceiver goAsync budget (~10s). The runtime performs an accepted
 * write on its own appScope, so a timeout here only stops waiting; a later success still
 * settles the feedback. Returns null on timeout or failure.
 */
internal suspend fun awaitSuperXDecision(waitMillis: Long, submit: suspend () -> DecisionResult): DecisionResult? =
    try {
        withTimeoutOrNull(waitMillis) { submit() }
    } catch (error: CancellationException) {
        throw error
    } catch (error: Exception) {
        Log.w(VivoSuperX.LOG_TAG, "SuperX decision processing failed", error)
        null
    }
