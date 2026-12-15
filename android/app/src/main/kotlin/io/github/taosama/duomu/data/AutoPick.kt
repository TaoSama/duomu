package io.github.taosama.duomu.data

import org.json.JSONObject
import java.time.Duration
import java.time.Instant
import java.util.Locale

/**
 * Hub-owned countdown attached to an open options decision. The absolute [deadline] is the single
 * source of truth; the client never schedules the pick itself.
 */
data class AutoPick(
    val choice: String,
    val deadline: Instant,
)

/** One durable auto-pick settlement receipt from the Hub's bounded paginated feed. */
data class AutoPickReceipt(
    val id: String,
    val choice: String = "",
    val settledAt: Instant? = null,
    val cursor: Long = 0L,
)

data class AutoPickReceiptPage(
    val receipts: List<AutoPickReceipt>,
    /** Cursor to pass as `after` on the next page; null when the Hub omits it. */
    val cursor: Long?,
    val hasMore: Boolean,
)

/** Parses the `auto_pick: {choice, deadline}` object; absent or malformed fields yield null. */
internal fun JSONObject?.autoPick(): AutoPick? {
    val payload = this?.optJSONObject("auto_pick") ?: return null
    val choice = payload.string("choice")
    val deadline = payload.instant("deadline")
    if (choice.isBlank() || deadline == null) return null
    return AutoPick(choice, deadline)
}

internal fun parseAutoPickReceiptPage(json: JSONObject): AutoPickReceiptPage {
    val receipts = json.objects("receipts").mapNotNull { row ->
        val id = row.string("id")
        if (id.isBlank()) return@mapNotNull null
        AutoPickReceipt(
            id = id,
            choice = row.string("choice"),
            settledAt = row.instant("settled_at"),
            cursor = row.cursorLong("cursor") ?: 0L,
        )
    }
    return AutoPickReceiptPage(
        receipts = receipts,
        cursor = json.cursorLong("cursor"),
        hasMore = json.optBoolean("has_more", false),
    )
}

internal fun JSONObject.cursorLong(key: String): Long? = when (val value = opt(key)) {
    is Number -> value.toLong()
    is String -> value.trim().toLongOrNull()
    else -> null
}

/**
 * Formats a remaining countdown with the design's thresholds: under one hour `MM:SS`,
 * otherwise `H:MM:SS`. Negative or zero durations render as `00:00` (waiting for Hub settlement).
 */
internal fun formatAutoPickRemaining(remaining: Duration): String {
    val clamped = remaining.coerceAtLeast(Duration.ZERO)
    val totalSeconds = clamped.seconds + if (clamped.nano > 0) 1L else 0L
    val hours = totalSeconds / SECONDS_PER_HOUR
    val minutes = (totalSeconds % SECONDS_PER_HOUR) / SECONDS_PER_MINUTE
    val seconds = totalSeconds % SECONDS_PER_MINUTE
    return if (hours > 0L) {
        String.format(Locale.ROOT, "%d:%02d:%02d", hours, minutes, seconds)
    } else {
        String.format(Locale.ROOT, "%02d:%02d", minutes, seconds)
    }
}

/** Single-line choice preview for Toasts; code-point safe with an ellipsis when truncated. */
internal fun compactAutoPickChoice(choice: String, maxCodePoints: Int = 24): String {
    val collapsed = choice.replace(WHITESPACE, " ").trim()
    val codePoints = collapsed.codePoints().toArray()
    if (codePoints.size <= maxCodePoints) return collapsed
    return String(codePoints, 0, maxCodePoints) + "…"
}

private val WHITESPACE = Regex("\\s+")
private const val SECONDS_PER_MINUTE = 60L
private const val SECONDS_PER_HOUR = 3_600L

/** Persisted cursor state per paired Hub scope. */
internal data class AutoPickCursorState(
    val initialized: Boolean = false,
    val cursor: Long? = null,
    val seen: List<String> = emptyList(),
)

/**
 * Pure cursor/identity state machine for receipt polling. The first contact adopts the Hub's
 * latest cursor silently; later pages advance the cursor and filter receipts by decision id.
 */
internal class AutoPickReceiptTracker(
    initial: AutoPickCursorState = AutoPickCursorState(),
    private val maxSeen: Int = 500,
) {
    var initialized: Boolean = initial.initialized
        private set
    var cursor: Long? = initial.cursor
        private set
    private val seen: LinkedHashSet<String> = LinkedHashSet(initial.seen)

    /** First no-`after` response: never replays history, but absorbs ids as known. */
    fun initialize(page: AutoPickReceiptPage) {
        initialized = true
        ingest(page)
    }

    /** Merges one page, returning receipts not seen before; advances the cursor. */
    fun ingest(page: AutoPickReceiptPage): List<AutoPickReceipt> {
        val fresh = page.receipts.filter { receipt ->
            receipt.id.isNotBlank() && seen.add(receipt.id)
        }
        val nextCursor = page.cursor ?: page.receipts.lastOrNull()?.cursor?.takeIf { it > 0L }
        if (nextCursor != null) cursor = nextCursor
        trimSeen()
        return fresh
    }

    fun state(): AutoPickCursorState =
        AutoPickCursorState(initialized = initialized, cursor = cursor, seen = seen.toList())

    private fun trimSeen() {
        while (seen.size > maxSeen) {
            val iterator = seen.iterator()
            iterator.next()
            iterator.remove()
        }
    }
}
