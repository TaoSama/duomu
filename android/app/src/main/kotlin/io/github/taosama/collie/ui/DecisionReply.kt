package io.github.taosama.collie.ui

import io.github.taosama.collie.data.PendingDecision
import io.github.taosama.collie.sync.AutoPickCancelResult

/**
 * Opening a draft is a takeover: the auto-pick cancel finishes before the reply sheet opens, and
 * the sheet stays shut unless the countdown was cancelled or there was none to cancel.
 */
internal suspend fun openDecisionReply(
    item: PendingDecision,
    summaryFallback: String,
    replySubmitting: Boolean,
    onCancelAutoPick: suspend (String) -> AutoPickCancelResult,
    onOpen: (ReplySheetTarget) -> Unit,
) {
    if (replySubmitting) return
    if (item.autoPick != null) {
        val result = onCancelAutoPick(item.id)
        if (result != AutoPickCancelResult.CANCELLED && result != AutoPickCancelResult.NOT_SCHEDULED) return
    }
    onOpen(ReplySheetTarget(item.id, item.summary.ifBlank { summaryFallback }))
}
