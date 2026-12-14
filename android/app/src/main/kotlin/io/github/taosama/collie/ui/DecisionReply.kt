package io.github.taosama.collie.ui

import io.github.taosama.collie.data.PendingDecision

/** Opening a draft is a takeover: the auto-pick cancel finishes before the reply sheet opens. */
internal suspend fun openDecisionReply(
    item: PendingDecision,
    summaryFallback: String,
    replySubmitting: Boolean,
    onCancelAutoPick: suspend (String) -> Unit,
    onOpen: (ReplySheetTarget) -> Unit,
) {
    if (replySubmitting) return
    if (item.autoPick != null) onCancelAutoPick(item.id)
    onOpen(ReplySheetTarget(item.id, item.summary.ifBlank { summaryFallback }))
}
