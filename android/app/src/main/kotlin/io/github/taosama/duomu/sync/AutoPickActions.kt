package io.github.taosama.duomu.sync

import android.os.Handler
import android.os.Looper
import android.util.Log
import android.widget.Toast
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.AutoPickReceipt
import io.github.taosama.duomu.data.HubHttpException
import io.github.taosama.duomu.data.compactAutoPickChoice
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.withLock
import java.io.IOException

private val mainHandler = Handler(Looper.getMainLooper())

/** Keeps a slow receipt feed from consuming the core refresh budget or flipping status offline. */
internal const val AUTO_PICK_RECEIPT_REFRESH_TIMEOUT_MILLIS = 8_000L

/**
 * Cancels the Hub-owned countdown. The native client never settles the pick locally: a 200
 * converges via a refreshed snapshot, and a 409 means the Hub already settled it (the same
 * authoritative refresh plus receipt feed reconcile the card and Toast).
 */
internal suspend fun CompanionRuntime.cancelAutoPick(
    id: String,
    expectedScope: String,
): AutoPickCancelResult {
    awaitReady()
    val session = paired.value?.takeIf { it.scope == expectedScope }
        ?: return AutoPickCancelResult.SESSION_CHANGED
    val scheduled = lock.withLock {
        if (paired.value !== session) return@withLock false
        state.value.dashboard.pending.find { it.id == id }?.autoPick != null
    }
    if (!scheduled) {
        refreshDecisions(session, DecisionSource.CHECK)
        return AutoPickCancelResult.NOT_SCHEDULED
    }
    val current = auth.withLock { lock.withLock { paired.value === session } }
    if (!current) return AutoPickCancelResult.SESSION_CHANGED
    return try {
        api.cancelAutoPick(session.credentials, id)
        refreshDecisions(session, DecisionSource.CHECK)
        pollAutoPickReceipts(session)
        AutoPickCancelResult.CANCELLED
    } catch (error: HubHttpException) {
        when (error.status) {
            409 -> {
                refreshDecisions(session, DecisionSource.CHECK)
                pollAutoPickReceipts(session)
                AutoPickCancelResult.ALREADY_SETTLED
            }
            401 -> if (handleConnectionError(session, error)) {
                AutoPickCancelResult.SESSION_CHANGED
            } else {
                AutoPickCancelResult.UNREACHABLE
            }
            else -> AutoPickCancelResult.UNREACHABLE
        }
    } catch (error: IOException) {
        AutoPickCancelResult.UNREACHABLE
    }
}

/**
 * Polls the bounded receipt feed under a session-wide single flight. Errors never escape: receipt
 * sync must not disturb the core snapshot refresh or the SSE stream.
 */
internal suspend fun CompanionRuntime.pollAutoPickReceipts(session: PairedSession) {
    autoPickReceiptLock.withLock { pollAutoPickReceiptsLocked(session) }
}

/**
 * Non-blocking trigger for the SSE path: a receipt poll is already running (or queued) when the
 * lock is held, so a burst of super frames cannot pile up serialized polls or stall event reading.
 */
internal fun CompanionRuntime.kickAutoPickReceiptPoll(session: PairedSession) {
    if (!autoPickReceiptLock.tryLock()) return
    appScope.launch {
        try {
            pollAutoPickReceiptsLocked(session)
        } finally {
            autoPickReceiptLock.unlock()
        }
    }
}

private suspend fun CompanionRuntime.pollAutoPickReceiptsLocked(session: PairedSession) {
    if (paired.value !== session) return
    try {
        val receipts = autoPickReceipts.poll(session.credentials, session.scope)
        if (paired.value === session) showAutoPickReceiptToasts(receipts)
    } catch (error: HubHttpException) {
        if (error.status == 401) scheduleAuthRecheck(session)
        else Log.w(SYNC_LOG_TAG, "Auto-pick receipt poll failed", error)
    } catch (error: IOException) {
        Log.w(SYNC_LOG_TAG, "Auto-pick receipt poll failed", error)
    }
}

private fun CompanionRuntime.showAutoPickReceiptToasts(receipts: List<AutoPickReceipt>) {
    receipts.forEach { receipt ->
        val choice = compactAutoPickChoice(receipt.choice)
        val text = if (choice.isBlank()) {
            context.getString(R.string.auto_pick_receipt_toast_plain)
        } else {
            context.getString(R.string.auto_pick_receipt_toast, choice)
        }
        mainHandler.post {
            try {
                Toast.makeText(context, text, Toast.LENGTH_SHORT).show()
            } catch (error: Exception) {
                Log.w(SYNC_LOG_TAG, "Could not show the auto-pick receipt Toast", error)
            }
        }
    }
}
