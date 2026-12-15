package io.github.taosama.duomu.notification

import java.util.Locale

/**
 * Copy shaping for the island-style decision surfaces.
 *
 * Hub decision summaries are prose that may carry a markdown table tail
 * (`话题+目标方案三选一，推荐… | 方向 | 选项 | …`) and option labels often carry
 * a recommendation suffix (`B 一期：任务面板加目标（推荐）`). Notification
 * headlines and short buttons must stay on the crisp lead text.
 */

private val parenthesized = Regex("[（(][^（）()]*[）)]")
private val whitespace = Regex("\\s+")
private val clauseBreak = Regex("[，,。；;（(]")
private const val MAX_CHOICE_CODE_POINTS = 8
// Narrow equal-width button slots ellipsize long CJK labels from the end; require options to
// differ within the leading prefix that remains visible on narrow cards / larger font scales.
private const val SAFE_PREFIX_THREE_BUTTONS = 3
private const val SAFE_PREFIX_TWO_BUTTONS = 5

/**
 * Short button label for a raw decision option. Strips parenthesized notes, keeps the text after
 * the last colon, collapses whitespace and truncates to [MAX_CHOICE_CODE_POINTS] code points.
 * Returns null for blank input so callers can fall back to an acknowledged label.
 */
internal fun shortChoiceLabel(choice: String?): String? {
    val raw = choice?.trim().orEmpty()
    if (raw.isBlank()) return null
    val withoutNotes = raw.replace(parenthesized, "").replace(whitespace, " ").trim()
    if (withoutNotes.isBlank()) return null
    val lastColon = maxOf(withoutNotes.lastIndexOf('：'), withoutNotes.lastIndexOf(':'))
    val afterColon = if (lastColon >= 0) withoutNotes.substring(lastColon + 1) else withoutNotes
    val label = afterColon.replace(whitespace, " ").trim().ifBlank { withoutNotes }
    return truncateCodePoints(label, MAX_CHOICE_CODE_POINTS)
}

/**
 * Shapes button labels for all options on one decision card while ensuring two distinct options
 * never collapse to the same visible label — including after narrow-card end ellipsizing.
 *
 * 1. Try [shortChoiceLabel] per option; keep it if all leading prefixes within the slot budget
 *    are pairwise distinct.
 * 2. On collision, keep any leading option prefix (e.g. `A：保留` vs `B：保留`) while still
 *    stripping parenthesized notes, so the distinguishing option marker sits at the front.
 * 3. If that still collides (e.g. differences live inside parentheses like `保留（只限本次）` vs
 *    `保留（长期）`), keep the collapsed raw text including parenthesized qualifiers.
 * 4. If leading prefixes still collide within the narrow-slot budget, return null so callers omit
 *    direct-submit buttons and let tapping the card open the full decision screen.
 */
internal fun distinctChoiceLabels(choices: List<String?>, ackFallback: String): List<String>? {
    if (choices.isEmpty()) return emptyList()
    if (choices.size == 1) return listOf(shortChoiceLabel(choices.single()) ?: ackFallback)

    val prefixBudget = if (choices.size >= 3) SAFE_PREFIX_THREE_BUTTONS else SAFE_PREFIX_TWO_BUTTONS

    val short = choices.map { shortChoiceLabel(it) ?: ackFallback }
    if (areSafelyDistinct(short, prefixBudget)) return short

    val withPrefix = choices.map { keepPrefixLabel(it) ?: ackFallback }
    if (areSafelyDistinct(withPrefix, prefixBudget)) return withPrefix

    val withNotes = choices.map { rawCompactLabel(it) ?: ackFallback }
    if (areSafelyDistinct(withNotes, prefixBudget)) return withNotes

    return null
}

private fun keepPrefixLabel(choice: String?): String? {
    val raw = choice?.trim().orEmpty()
    if (raw.isBlank()) return null
    val withoutNotes = raw.replace(parenthesized, "").replace(whitespace, " ").trim()
    if (withoutNotes.isBlank()) return null
    return truncateCodePoints(withoutNotes, MAX_CHOICE_CODE_POINTS)
}

private fun rawCompactLabel(choice: String?): String? {
    val collapsed = choice?.replace(whitespace, " ")?.trim().orEmpty()
    if (collapsed.isBlank()) return null
    return truncateCodePoints(collapsed, MAX_CHOICE_CODE_POINTS)
}

private fun truncateCodePoints(value: String, limit: Int): String {
    val codePoints = value.codePoints().toArray()
    return if (codePoints.size > limit) {
        String(codePoints, 0, limit) + "…"
    } else {
        value
    }
}

private fun areSafelyDistinct(labels: List<String>, prefixBudget: Int): Boolean {
    val prefixes = labels.map { label ->
        val plain = label.removeSuffix("…")
        val codePoints = plain.codePoints().toArray()
        val end = minOf(codePoints.size, prefixBudget)
        String(codePoints, 0, end).lowercase(Locale.ROOT)
    }
    return prefixes.distinct().size == prefixes.size
}

/**
 * One-line headline for a decision card: the first clause of the summary's lead segment (before
 * any table separator), falling back to the associated task title and then the task name.
 */
internal fun decisionHeadline(summary: String?, taskTitle: String?, task: String?): String {
    val lead = cleanDecisionSummary(summary)
    val clause = lead.split(clauseBreak).firstOrNull { it.isNotBlank() }?.trim().orEmpty()
    if (clause.isNotBlank()) return clause
    return taskTitle?.trim()?.takeIf { it.isNotBlank() }
        ?: task?.trim()?.takeIf { it.isNotBlank() }
        ?: lead
}

/**
 * Card body text: the summary segment before the first table separator (`|` / `｜`), with
 * whitespace collapsed. Falls back to the whole collapsed summary when no separator exists.
 */
internal fun cleanDecisionSummary(summary: String?): String {
    val raw = summary.orEmpty()
    val lead = raw.split('|', '｜').firstOrNull { it.isNotBlank() }?.trim().orEmpty()
    val collapsed = lead.replace(whitespace, " ").trim()
    return collapsed.ifBlank { raw.replace(whitespace, " ").trim() }
}
