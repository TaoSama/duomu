package io.github.taosama.duomu.sync

import androidx.annotation.StringRes
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.PendingDecision
import org.json.JSONObject

internal const val MAX_NATIVE_CHOICES = 3
internal const val DELEGATE_REPLY_TEXT = "交给 Duomu"

private val DELEGATE_OPT_DUP_RE = Regex(
    """(?:交给\s*(?:duomu|collie)|就决定交给你了|决定交给你|全权交给你|交给你(?:了|吧|办|来定|决定|来决定|判断|来判断|处理|安排|拿主意|看着办|定)|^(?:那|好|行|直接|还是)?交给你$|你来定|由你(?:来定|定|决定|来决定|判断|拿主意|做主|来做主)|你看着办|你看着定|看着办|你来判断|你判断|你来决定|你决定|你拿主意|你拍板|你来做主|你做主|都?听你的|听你安排|随你(?:定|决定|便)?|\b(?:you\s+(?:decide|choose|pick|handle\s+it|make\s+the\s+call)|your\s+(?:call|choice|judgment|discretion)|up\s+to\s+you|leave\s+it\s+to\s+you|dealer'?s\s+choice|whatever\s+you\s+(?:think|prefer|recommend))\b)""",
    RegexOption.IGNORE_CASE,
)

internal fun normalizeDecisionOptionText(raw: String): String = raw
    .replace(Regex("""[*_`~]"""), "")
    .trim()
    .replace(Regex("""^[「『"'\[\(（【]+|[」』"'\])）】.。!！?？:：;；…~～]+$"""), "")
    .replace(Regex("""\s+"""), " ")
    .trim()
    .lowercase()

internal fun List<String>.hasDelegateOptionDuplicate(): Boolean =
    any { DELEGATE_OPT_DUP_RE.containsMatchIn(normalizeDecisionOptionText(it)) }

internal val PendingDecision.nativeChoices: List<String>
    get() = if (options.isNativeChoiceList()) options else emptyList()

internal val PendingDecision.canWriteReply: Boolean
    get() = !requireChoice && nativeChoices.isNotEmpty()

internal val PendingDecision.canDelegateToDuomu: Boolean
    get() = canWriteReply && nativeChoices.size >= 2 && !nativeChoices.hasDelegateOptionDuplicate()

internal data class DecisionAction(
    val id: String,
    val choice: String? = null,
    val reply: String? = null,
    val delegated: Boolean = false,
) {
    val trimmedReply: String? get() = reply?.trim()?.takeIf { it.isNotEmpty() }

    fun matches(pending: PendingDecision): Boolean = pending.id == id && when {
        trimmedReply != null -> if (delegated) pending.canDelegateToDuomu else pending.canWriteReply
        choice != null -> choice in pending.nativeChoices
        else -> pending.canAcknowledge
    }

    fun matchesOpen(detail: JSONObject): Boolean {
        if (detail.opt("id") != id || detail.opt("status") != "open") return false
        val choices = detail.optJSONArray("options")
        return when {
            trimmedReply != null -> {
                val options = choices?.let { values ->
                    (0 until values.length()).map { values.opt(it) as? String ?: return false }
                }.orEmpty()
                val requireChoice = detail.optBoolean("require_choice", false)
                detail.opt("kind") == "options" && !requireChoice && options.isNativeChoiceList() &&
                    (!delegated || (options.size >= 2 && !options.hasDelegateOptionDuplicate()))
            }
            choice != null -> {
                val options = choices?.let { values ->
                    (0 until values.length()).map { values.opt(it) as? String ?: return false }
                }.orEmpty()
                detail.opt("kind") == "options" && options.isNativeChoiceList() && choice in options
            }
            else -> detail.opt("kind") == "check" && (!detail.has("options") || choices?.length() == 0)
        }
    }
}

private fun List<String>.isNativeChoiceList(): Boolean =
    size in 1..MAX_NATIVE_CHOICES && all { it.isNotBlank() } && distinct().size == size

enum class DecisionPhase { CHECKING, SUBMITTING }

enum class AutoPickCancelResult(@get:StringRes val message: Int? = null) {
    CANCELLED,
    ALREADY_SETTLED,
    NOT_SCHEDULED,
    SESSION_CHANGED,
    UNREACHABLE(R.string.auto_pick_cancel_failed),
}

enum class DecisionResult(@get:StringRes val message: Int? = null) {
    ACKNOWLEDGED(R.string.decision_acknowledged),
    CHOSEN(R.string.decision_chosen),
    REPLIED(R.string.decision_replied),
    DELEGATED(R.string.decision_delegated),
    ALREADY_CLOSED(R.string.decision_already_closed),
    CHANGED(R.string.decision_changed),
    STILL_OPEN(R.string.decision_still_open),
    UNVERIFIED(R.string.decision_unverified),
    SESSION_CHANGED,
    IN_FLIGHT,
}
