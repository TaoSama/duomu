package io.github.taosama.duomu.sync

import io.github.taosama.duomu.data.HubHttpException
import java.io.IOException
import java.time.Duration
import java.time.Instant
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.async
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

internal enum class SessionAuthStatus { VALID, REVOKED, UNREACHABLE }

internal object SyncPolicy {
    private val checkLifetime = Duration.ofSeconds(120)

    fun checkIsFresh(now: Instant, fetchedAt: Instant?): Boolean =
        fetchedAt != null && !fetchedAt.isAfter(now) && now < fetchedAt.plus(checkLifetime)

    fun backoffMillis(attempt: Int, jitter: Double): Long =
        (1_000L shl attempt.coerceIn(0, 6)).let { (it * (0.8 + 0.4 * jitter)).toLong() }
            .coerceIn(1_000, 60_000)

    fun settleStatus(status: Int): Boolean = status == 404 || status == 409

    const val UNAUTHORIZED_RECHECK_DELAY_MILLIS = 3_000L

    /**
     * Re-checks a 401 after a short pause so a single transient auth glitch or misrouted proxy
     * response does not wipe local pairing credentials or falsely mark an online session offline;
     * only a second 401 confirms revocation.
     */
    suspend fun recheckSessionAuth(
        delayMillis: Long = UNAUTHORIZED_RECHECK_DELAY_MILLIS,
        verifySession: suspend () -> Unit,
    ): SessionAuthStatus {
        delay(delayMillis)
        return try {
            verifySession()
            SessionAuthStatus.VALID
        } catch (error: HubHttpException) {
            if (error.status == 401) SessionAuthStatus.REVOKED else SessionAuthStatus.UNREACHABLE
        } catch (_: IOException) {
            SessionAuthStatus.UNREACHABLE
        }
    }

    suspend fun confirmSessionRevoked(
        delayMillis: Long = UNAUTHORIZED_RECHECK_DELAY_MILLIS,
        verifySession: suspend () -> Unit,
    ): Boolean = recheckSessionAuth(delayMillis, verifySession) == SessionAuthStatus.REVOKED
}

/**
 * Coalesces concurrent 401 re-checks within the same [PairedSession] so a burst of transient
 * unauthorized responses triggers one delayed `verifySession` probe, and unpairing cancels any
 * in-flight check immediately.
 *
 * [isCurrent] is evaluated inside the slot lock before replacing another session's entry: a
 * callback from an already superseded pairing neither takes the slot nor cancels the live
 * session's re-check.
 */
internal class SessionAuthRecheck(
    private val scope: CoroutineScope,
    private val isCurrent: (PairedSession) -> Boolean = { true },
) {
    private val lock = Any()
    private var active: Entry? = null

    private class Entry(
        val session: PairedSession,
        val deferred: Deferred<SessionAuthStatus>,
    )

    fun start(
        session: PairedSession,
        check: suspend () -> SessionAuthStatus,
        onRevoked: suspend () -> Unit,
        onUnreachable: suspend () -> Unit = {},
    ): Deferred<SessionAuthStatus> {
        var stale: Deferred<SessionAuthStatus>? = null
        val entry: Entry? = synchronized(lock) {
            val current = active?.takeIf {
                it.session === session && !it.deferred.isCompleted && !it.deferred.isCancelled
            }
            val slot = active
            when {
                current != null -> current
                slot != null && slot.session !== session && !isCurrent(session) ->
                    // A stale callback from an unpair/re-pair superseded session: the
                    // live session owns the slot and its check must keep running.
                    null
                else -> {
                    stale = active?.takeIf { it.session !== session }?.deferred
                    lateinit var created: Entry
                    val deferred = scope.async(start = CoroutineStart.LAZY) {
                        val status = try {
                            check()
                        } finally {
                            synchronized(lock) {
                                if (active === created) active = null
                            }
                        }
                        when (status) {
                            SessionAuthStatus.REVOKED -> withContext(NonCancellable) { onRevoked() }
                            SessionAuthStatus.UNREACHABLE -> onUnreachable()
                            SessionAuthStatus.VALID -> Unit
                        }
                        status
                    }
                    created = Entry(session, deferred)
                    active = created
                    created
                }
            }
        }
        if (entry == null) {
            return CompletableDeferred(SessionAuthStatus.REVOKED)
        }
        stale?.cancel()
        entry.deferred.start()
        return entry.deferred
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

internal class FeedVersions {
    private var sequence = 0L
    private val last = mutableMapOf<Feed, Long>()

    fun start(): Long = ++sequence

    fun accepts(feed: Feed, version: Long): Boolean {
        if (version < (last[feed] ?: 0L)) return false
        last[feed] = version
        return true
    }
}

internal class ReconnectBackoff {
    private var attempt = 0

    fun reset() {
        attempt = 0
    }

    fun next(connectedMillis: Long, jitter: Double): Long {
        if (connectedMillis >= 45_000) reset()
        return SyncPolicy.backoffMillis(attempt, jitter).also { attempt = (attempt + 1).coerceAtMost(6) }
    }
}

/**
 * Serializes read-only sync triggers and coalesces bursts while active. Assigning [activeJob]
 * before starting a [CoroutineStart.LAZY] job and clearing/restarting inside [Job.invokeOnCompletion]
 * guarantees that cancelling before dispatch never strands a lock and eager completion never
 * overwrites a successor job reference.
 */
internal class ReadSyncQueue(
    private val scope: CoroutineScope,
    private val run: suspend () -> Unit,
) {
    private val lock = Any()
    private var queued = false
    private var activeJob: Job? = null

    fun request() {
        val toStart = synchronized(lock) {
            if (!scope.isActive) {
                queued = false
                return
            }
            queued = true
            if (activeJob != null) return
            lateinit var launched: Job
            launched = scope.launch(start = CoroutineStart.LAZY) {
                while (true) {
                    val shouldRun = synchronized(lock) {
                        if (!queued) false else {
                            queued = false
                            true
                        }
                    }
                    if (!shouldRun) break
                    run()
                }
            }
            activeJob = launched
            launched.invokeOnCompletion {
                val restart = synchronized(lock) {
                    if (activeJob === launched) activeJob = null
                    if (!scope.isActive) {
                        queued = false
                        false
                    } else {
                        queued && activeJob == null
                    }
                }
                if (restart) request()
            }
            launched
        }
        toStart.start()
    }

    fun cancel() {
        val job = synchronized(lock) {
            queued = false
            activeJob
        }
        job?.cancel()
    }
}
