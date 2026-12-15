package io.github.taosama.duomu.sync

import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.withTimeoutOrNull

internal const val TASKS_VERSION_DEBOUNCE_MILLIS = 300L
internal const val OVERVIEW_FALLBACK_INTERVAL_MILLIS = 6_000L
internal const val OVERVIEW_STEADY_INTERVAL_MILLIS = 30_000L
private const val TASKS_RETRY_DELAY_MILLIS = 1_000L
private val taskFeeds = setOf(Feed.TASKS, Feed.COMPLETED)

/** Tracks invalidations for one SSE connection, with a single reader of the task feeds. */
internal class TaskVersionSync(
    private val refresh: suspend (Set<Feed>) -> Set<Feed>,
) {
    private val version = MutableStateFlow<String?>(null)

    fun onVersion(value: String) {
        val clean = value.trim()
        if (clean.isNotEmpty()) version.value = clean
    }

    suspend fun run() {
        var pending: String? = null
        var applied: String? = null
        while (true) {
            val changed = when {
                pending == null -> withTimeoutOrNull(OVERVIEW_FALLBACK_INTERVAL_MILLIS) { version.first { it != pending } }
                pending != applied -> withTimeoutOrNull(OVERVIEW_STEADY_INTERVAL_MILLIS) { version.first { it != pending } }
                else -> version.first { it != pending }
            }
            if (changed != null) {
                delay(TASKS_VERSION_DEBOUNCE_MILLIS)
                pending = version.value
                if (pending == applied) continue
            }

            // A partial refresh can change one feed, so the previously applied version no longer
            // describes the pair until both feeds succeed for the pending version.
            applied = null
            val missing = refresh(taskFeeds)
            val remaining = if (missing.isEmpty() || pending == null) missing else {
                delay(TASKS_RETRY_DELAY_MILLIS)
                refresh(missing)
            }
            if (remaining.isEmpty()) applied = pending
        }
    }
}

internal suspend fun CompanionRuntime.syncTasksAndCompleted(session: PairedSession, feeds: Set<Feed>): Set<Feed> {
    if (paired.value !== session) return feeds
    val version = nextVersion(session)
    val payloads = fetch.readOptionalFeeds(session.credentials, feeds) { scheduleAuthRecheck(session) }
    apply(session, version, payloads)
    return feeds - payloads.keys
}
