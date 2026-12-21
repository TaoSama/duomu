package io.github.taosama.duomu.sync

import android.util.Log
import io.github.taosama.duomu.data.HubHttpException
import io.github.taosama.duomu.data.PendingDecision
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import org.json.JSONObject
import java.io.IOException
import java.time.Duration
import java.time.Instant

/**
 * While the event stream is held open, the decision snapshot is also re-read on a tiered cadence so
 * a missed or stalled stream frame cannot keep a closed decision on the screen, island, or bar.
 */
internal const val DECISION_RESYNC_FOREGROUND_PENDING_MILLIS = 3_000L
internal const val DECISION_RESYNC_BACKGROUND_PENDING_MILLIS = 8_000L
internal const val DECISION_RESYNC_IDLE_MILLIS = 25_000L
internal const val OVERVIEW_RECOVERY_FEED_TIMEOUT_MILLIS = 15_000L
internal val OVERVIEW_STALE_REFRESH_AGE: Duration = Duration.ofMinutes(3)

internal const val SYNC_LOG_TAG = "DuomuSync"

internal data class DecisionResyncCadence(
    val foregroundPendingMillis: Long = DECISION_RESYNC_FOREGROUND_PENDING_MILLIS,
    val backgroundPendingMillis: Long = DECISION_RESYNC_BACKGROUND_PENDING_MILLIS,
    val idleMillis: Long = DECISION_RESYNC_IDLE_MILLIS,
) {
    fun intervalMillis(visible: Boolean, hasPending: Boolean): Long = when {
        !hasPending -> idleMillis
        visible -> foregroundPendingMillis
        else -> backgroundPendingMillis
    }

    companion object {
        fun fixed(intervalMillis: Long) = DecisionResyncCadence(
            foregroundPendingMillis = intervalMillis,
            backgroundPendingMillis = intervalMillis,
            idleMillis = intervalMillis,
        )
    }
}

internal fun CompanionRuntime.decisionResyncIntervals(
    session: PairedSession,
    cadence: DecisionResyncCadence = DecisionResyncCadence(),
): Flow<Long> = combine(
    visible,
    state.map { it.scopeKey == session.scope && it.dashboard.pending.isNotEmpty() }.distinctUntilChanged(),
) { isVisible, hasPending ->
    cadence.intervalMillis(visible = isVisible, hasPending = hasPending)
}.distinctUntilChanged()

/**
 * Runs until cancelled with the stream session and immediately reschedules whenever visibility or
 * pending presence changes. A failed read waits for the next interval rather than tearing down a
 * stream that may still be healthy; only a revoked session ends the session.
 */
internal suspend fun CompanionRuntime.resyncDecisions(
    session: PairedSession,
    cadence: DecisionResyncCadence = DecisionResyncCadence(),
    onTick: (suspend () -> Unit)? = null,
) {
    var lastOverviewRecoveryAt: Instant? = null
    decisionResyncIntervals(session, cadence).collectLatest { intervalMillis ->
        while (true) {
            delay(intervalMillis)
            if (onTick != null) {
                try {
                    onTick()
                } catch (error: IOException) {
                    if (error is HubHttpException && error.status == 401) {
                        scheduleAuthRecheck(session)
                    }
                    Log.w(SYNC_LOG_TAG, "Decision resync failed; retrying next interval", error)
                }
            } else {
                val now = Instant.now()
                val allowOverviewRetry = lastOverviewRecoveryAt == null ||
                    !now.isBefore(lastOverviewRecoveryAt!!.plusMillis(OVERVIEW_STEADY_INTERVAL_MILLIS))
                val shouldRefreshOverview = allowOverviewRetry && needsOverviewRecovery(session, now)
                var decisionsError: IOException? = null
                try {
                    refreshDecisions(session, DecisionSource.RESYNC)
                } catch (error: IOException) {
                    decisionsError = error
                    if (error is HubHttpException && error.status == 401) {
                        scheduleAuthRecheck(session)
                    }
                    Log.w(SYNC_LOG_TAG, "Decision resync failed; retrying next interval", error)
                }
                val unauthorized = decisionsError is HubHttpException && decisionsError.status == 401
                if (shouldRefreshOverview && !unauthorized && paired.value === session) {
                    lastOverviewRecoveryAt = now
                    if (decisionsError == null) {
                        requestSync()
                    } else {
                        recoverOverviewFeeds(session)
                    }
                }
            }
        }
    }
}

/**
 * Single-flight, session-scoped queue for foreground-resume decision refreshes: rapid background
 * and foreground toggles coalesce into at most one follow-up read, and unpairing cancels any
 * in-flight call immediately.
 */
internal class ForegroundDecisionRefresh(private val scope: CoroutineScope) {
    private val lock = Any()
    private var session: PairedSession? = null
    private var queue: ReadSyncQueue? = null

    fun request(target: PairedSession, refresh: suspend (PairedSession) -> Unit) {
        val active = synchronized(lock) {
            if (session !== target) {
                queue?.cancel()
                session = target
                queue = ReadSyncQueue(scope) { refresh(target) }
            }
            queue
        }
        active?.request()
    }

    fun cancel(target: PairedSession? = null) {
        val toCancel = synchronized(lock) {
            if (target != null && session !== target) return
            session = null
            queue.also { queue = null }
        }
        toCancel?.cancel()
    }

    fun cancelUnless(active: PairedSession?) {
        val toCancel = synchronized(lock) {
            if (active != null && session === active) return
            session = null
            queue.also { queue = null }
        }
        toCancel?.cancel()
    }
}

internal fun CompanionRuntime.refreshDecisionsOnForeground(session: PairedSession) {
    foregroundRefresh.request(session) { target ->
        if (paired.value !== target) return@request
        try {
            refreshDecisions(target, DecisionSource.CHECK)
        } catch (error: IOException) {
            if (error is HubHttpException && error.status == 401) {
                scheduleAuthRecheck(target)
            }
            Log.w(SYNC_LOG_TAG, "Foreground decision refresh failed", error)
        }
    }
}

internal data class VersionedSuper(val version: Long, val payload: JSONObject)

/**
 * Shares an in-flight `Feed.SUPER` read (and the version assigned when that HTTP request started)
 * across callers within the same [PairedSession]. Waiters that join mid-flight reuse the original
 * read's version so a stale REST response can never overwrite a newer SSE snapshot. If one waiter
 * cancels, the HTTP call stays alive for remaining waiters; once the last waiter cancels or the
 * session ends, it cancels at once.
 *
 * [isCurrent] is evaluated inside the slot lock before replacing another session's entry, so a
 * read from an already superseded pairing cannot cancel the live session's in-flight read.
 */
internal class SharedSuperRead(
    private val scope: CoroutineScope,
    private val isCurrent: (PairedSession) -> Boolean = { true },
) {
    private val lock = Any()
    private var active: Entry? = null

    private class Entry(
        val session: PairedSession,
        val deferred: Deferred<VersionedSuper>,
        var waiters: Int = 0,
    )

    suspend fun await(session: PairedSession, read: suspend () -> VersionedSuper): VersionedSuper {
        var stale: Deferred<VersionedSuper>? = null
        val entry: Entry? = synchronized(lock) {
            val current = active?.takeIf {
                it.session === session && !it.deferred.isCompleted && !it.deferred.isCancelled
            }
            val slot = active
            when {
                current != null -> {
                    current.waiters++
                    current
                }
                slot != null && slot.session !== session && !isCurrent(session) ->
                    // The caller's pairing was superseded: never replace or
                    // cancel the live session's read.
                    null
                else -> {
                    stale = active?.takeIf { it.session !== session }?.deferred
                    lateinit var created: Entry
                    val deferred = scope.async(start = CoroutineStart.LAZY) {
                        try {
                            read()
                        } finally {
                            synchronized(lock) {
                                if (active === created) active = null
                            }
                        }
                    }
                    created = Entry(session, deferred, waiters = 1)
                    active = created
                    created
                }
            }
        }
        if (entry == null) {
            throw CancellationException("super read superseded by a newer pairing session")
        }
        stale?.cancel()
        entry.deferred.start()
        return try {
            entry.deferred.await()
        } catch (error: CancellationException) {
            val shouldCancel = synchronized(lock) {
                entry.waiters--
                if (entry.waiters <= 0) {
                    if (active === entry) active = null
                    true
                } else {
                    false
                }
            }
            if (shouldCancel) entry.deferred.cancel()
            throw error
        }
    }

    fun cancel(session: PairedSession? = null) {
        val toCancel = synchronized(lock) {
            val current = active ?: return
            if (session != null && current.session !== session) return
            active = null
            current.deferred
        }
        toCancel.cancel()
    }

    fun cancelUnless(session: PairedSession?) {
        val toCancel = synchronized(lock) {
            val current = active ?: return
            if (session != null && current.session === session) return
            active = null
            current.deferred
        }
        toCancel.cancel()
    }
}

internal suspend fun CompanionRuntime.readSuper(session: PairedSession): VersionedSuper =
    superRead.await(session) {
        val version = nextVersion(session)
        VersionedSuper(version, fetch.read(session.credentials, Feed.SUPER))
    }

internal suspend fun CompanionRuntime.applyCore(session: PairedSession) = coroutineScope {
    val stateVersion = nextVersion(session)
    val superTask = async { readSuper(session) }
    val stateTask = async { fetch.read(session.credentials, Feed.STATE) }
    val superResult = superTask.await()
    val statePayload = stateTask.await()
    apply(session, superResult.version, mapOf(Feed.SUPER to superResult.payload))
    apply(session, stateVersion, mapOf(Feed.STATE to statePayload))
}

internal suspend fun CompanionRuntime.refreshPending(session: PairedSession, id: String): PendingDecision? {
    refreshDecisions(session, DecisionSource.CHECK)
    return state.value.takeIf { it.scopeKey == session.scope }?.dashboard?.pending?.find { it.id == id }
}

internal enum class DecisionSource { STREAM, RESYNC, CHECK }

internal suspend fun CompanionRuntime.refreshDecisions(session: PairedSession, source: DecisionSource): Boolean {
    val result = readSuper(session)
    return applyDecisions(session, result.version, result.payload, source)
}

/**
 * Applies a decision snapshot and logs only when it was dropped or changed what is shown, so a
 * device log tells a stream that never delivered (RESYNC changed it) from one that delivered but
 * was not applied, and from one applied whose island did not follow (see the SuperX post log).
 */
internal suspend fun CompanionRuntime.applyDecisions(
    session: PairedSession,
    version: Long,
    payload: JSONObject,
    source: DecisionSource,
): Boolean {
    val before = pendingIds(session)
    val applied = apply(session, version, mapOf(Feed.SUPER to payload))
    val after = pendingIds(session)
    when {
        !applied -> Log.i(SYNC_LOG_TAG, "Decision snapshot from $source not applied (superseded or session changed)")
        before != after -> Log.i(
            SYNC_LOG_TAG,
            "Decision snapshot from $source applied pending=${after.size} " +
                "closed=${(before - after.toSet()).joinToString(",")} opened=${(after - before.toSet()).joinToString(",")}",
        )
    }
    return applied
}

private fun CompanionRuntime.pendingIds(session: PairedSession): List<String> =
    state.value.takeIf { it.scopeKey == session.scope }?.dashboard?.pending?.map { it.id }.orEmpty()

internal fun CompanionRuntime.needsOverviewRecovery(
    session: PairedSession,
    now: Instant = Instant.now(),
): Boolean {
    val current = state.value
    if (current.scopeKey != session.scope) return false
    if (current.status == SyncStatus.OFFLINE) return true
    val cutoff = now.minus(OVERVIEW_STALE_REFRESH_AGE)
    val dash = current.dashboard
    return listOf(dash.stateFetchedAt, dash.tasksFetchedAt, dash.completedFetchedAt)
        .any { it == null || it.isBefore(cutoff) }
}

/**
 * Best-effort recovery for independent overview feeds when `/api/super` is failing or unreachable.
 * Each feed runs with its own timeout and is applied immediately on completion, so a slow or
 * hanging optional feed (such as `INBOX`) never discards already-completed healthy feeds (`STATE`,
 * `TASKS`, `COMPLETED`) while still preserving session identity, feed versioning, and 401 recheck.
 */
internal suspend fun CompanionRuntime.recoverOverviewFeeds(
    session: PairedSession,
    feedTimeoutMillis: Long = overviewRecoveryFeedTimeoutMillis,
) = coroutineScope {
    val version = nextVersion(session)
    setOf(Feed.STATE, Feed.TASKS, Feed.COMPLETED, Feed.INBOX, Feed.TIMERS).map { feed ->
        async {
            val payload = withTimeoutOrNull(feedTimeoutMillis) {
                fetch.readOptionalFeed(session.credentials, feed) { scheduleAuthRecheck(session) }
            }
            if (payload != null) {
                apply(session, version, mapOf(feed to payload))
            }
        }
    }.awaitAll()
    Unit
}
