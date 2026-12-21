package io.github.taosama.duomu.sync

import android.content.Context
import android.content.Intent
import android.os.SystemClock
import android.util.Log
import androidx.core.content.ContextCompat
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withTimeoutOrNull

internal const val KEEPALIVE_PROMOTION_TIMEOUT_MILLIS = 10_000L
internal const val EXTRA_KEEPALIVE_ATTEMPT_TOKEN = "io.github.taosama.duomu.sync.KEEPALIVE_ATTEMPT_TOKEN"
internal const val NO_KEEPALIVE_ATTEMPT_TOKEN = 0L

/**
 * Starts or stops [SyncKeepAliveService] for the current pairing and keep-alive preference,
 * single-flights concurrent start requests per pairing scope, tags each start attempt with a
 * monotonic token so stale callbacks from a superseded service instance can never corrupt a new
 * pairing's start wait, and tracks whether the service has actually entered the foreground.
 */
internal class KeepAliveController(
    private val context: Context,
    private val starter: (Context, Intent) -> Unit = { ctx, intent ->
        ContextCompat.startForegroundService(ctx, intent)
    },
    private val stopper: (Context, Intent) -> Unit = { ctx, intent ->
        ctx.stopService(intent)
    },
    private val onStartRejected: () -> Unit = {},
    private val promotionTimeoutMillis: Long = KEEPALIVE_PROMOTION_TIMEOUT_MILLIS,
    private val nowMillis: () -> Long = SystemClock::elapsedRealtime,
) {
    private class PendingStart(
        val token: Long,
        val scope: String,
        val startedAtMillis: Long,
        var ownedByRetryWorker: Boolean,
        val result: CompletableDeferred<Boolean> = CompletableDeferred(),
    )

    private sealed interface StartDispatch {
        data object AlreadyRunning : StartDispatch
        data class InFlight(val pending: PendingStart) : StartDispatch
        data object Rejected : StartDispatch
    }

    private val lock = Any()
    private val mutableRunning = MutableStateFlow(false)
    val running: StateFlow<Boolean> = mutableRunning.asStateFlow()
    private var nextAttemptToken = 1L
    private var activeAttemptToken: Long? = null
    private var activeScope: String? = null
    private var pendingStart: PendingStart? = null

    fun sync(
        keepAliveEnabled: Boolean,
        paired: Boolean,
        scheduleOnFailure: Boolean = true,
        scope: String? = if (paired) DEFAULT_SCOPE else null,
    ): Boolean {
        if (!keepAliveEnabled || !paired || scope == null) {
            stopService()
            return false
        }
        return when (initiateStart(scope, scheduleOnFailure, ownedByRetryWorker = false)) {
            StartDispatch.AlreadyRunning, is StartDispatch.InFlight -> true
            StartDispatch.Rejected -> false
        }
    }

    /**
     * Single-flight start that waits until [SyncKeepAliveService] confirms foreground promotion via
     * [onForegroundEntered], fails via [onForegroundStartFailed] / [onForegroundStopped], or
     * exceeds [timeoutMillis]. Used by `KeepAliveRetryWorker` so the worker never exits `success()`
     * before promotion is actually confirmed.
     */
    suspend fun startAndAwaitForeground(
        keepAliveEnabled: Boolean,
        paired: Boolean,
        scope: String? = if (paired) DEFAULT_SCOPE else null,
        timeoutMillis: Long = promotionTimeoutMillis,
        ownedByRetryWorker: Boolean = true,
    ): Boolean {
        if (!keepAliveEnabled || !paired || scope == null) {
            stopService()
            return false
        }
        return when (val dispatch = initiateStart(scope, scheduleOnFailure = false, ownedByRetryWorker = ownedByRetryWorker)) {
            StartDispatch.AlreadyRunning -> true
            StartDispatch.Rejected -> false
            is StartDispatch.InFlight -> {
                try {
                    val promoted = withTimeoutOrNull(timeoutMillis) {
                        dispatch.pending.result.await()
                    }
                    if (promoted == null) {
                        synchronized(lock) {
                            if (pendingStart === dispatch.pending) {
                                pendingStart = null
                                if (activeAttemptToken == dispatch.pending.token) {
                                    activeAttemptToken = null
                                }
                            }
                        }
                        dispatch.pending.result.complete(false)
                        false
                    } else {
                        promoted
                    }
                } catch (cancelled: CancellationException) {
                    synchronized(lock) {
                        if (pendingStart === dispatch.pending && ownedByRetryWorker) {
                            dispatch.pending.ownedByRetryWorker = false
                        }
                    }
                    throw cancelled
                }
            }
        }
    }

    fun isCurrentAttempt(attemptToken: Long): Boolean = synchronized(lock) {
        activeAttemptToken == attemptToken || pendingStart?.token == attemptToken
    }

    /**
     * Returns whether [attemptToken] is eligible to own the service instance right now: either it
     * matches the active/pending explicit start attempt, or it is an uncontested cold sticky
     * recreation (`NO_KEEPALIVE_ATTEMPT_TOKEN`) with no newer explicit start active or pending.
     */
    fun canAcceptAttempt(attemptToken: Long): Boolean = synchronized(lock) {
        canAcceptAttemptLocked(attemptToken)
    }

    private fun canAcceptAttemptLocked(attemptToken: Long): Boolean = when (attemptToken) {
        NO_KEEPALIVE_ATTEMPT_TOKEN ->
            pendingStart == null && (activeAttemptToken == null || activeAttemptToken == NO_KEEPALIVE_ATTEMPT_TOKEN)
        else ->
            pendingStart?.token == attemptToken || activeAttemptToken == attemptToken
    }

    fun onForegroundEntered(attemptToken: Long? = null) {
        val pending = synchronized(lock) {
            when {
                attemptToken == null -> {
                    mutableRunning.value = true
                    pendingStart.also { pendingStart = null }
                }
                !canAcceptAttemptLocked(attemptToken) -> {
                    Log.i(TAG, "Ignoring stale keep-alive foreground entry token=$attemptToken activeToken=$activeAttemptToken")
                    return
                }
                attemptToken == NO_KEEPALIVE_ATTEMPT_TOKEN -> {
                    mutableRunning.value = true
                    activeAttemptToken = NO_KEEPALIVE_ATTEMPT_TOKEN
                    null
                }
                else -> {
                    mutableRunning.value = true
                    activeAttemptToken = attemptToken
                    if (pendingStart?.token == attemptToken) pendingStart.also { pendingStart = null } else null
                }
            }
        }
        pending?.result?.complete(true)
    }

    fun onForegroundStopped(attemptToken: Long? = null) {
        val pending = synchronized(lock) {
            if (attemptToken != null && activeAttemptToken != attemptToken && pendingStart?.token != attemptToken) {
                Log.i(TAG, "Ignoring stale keep-alive stop callback token=$attemptToken activeToken=$activeAttemptToken")
                return
            }
            mutableRunning.value = false
            if (attemptToken == null || activeAttemptToken == attemptToken) {
                activeAttemptToken = null
            }
            if (attemptToken == null || pendingStart?.token == attemptToken) {
                pendingStart.also { pendingStart = null }
            } else {
                null
            }
        }
        pending?.result?.complete(false)
    }

    /**
     * Reports that `startForeground()` threw inside [SyncKeepAliveService.onStartCommand].
     * Returns `true` when the service must NOT schedule a `KEEP` retry — either because an active
     * `KeepAliveRetryWorker` owns bounded retry for this attempt, or because [attemptToken] belongs
     * to a superseded/stopped pairing whose failure must not interfere with the current attempt.
     * An uncontested cold sticky recreation (`NO_KEEPALIVE_ATTEMPT_TOKEN` with no newer explicit
     * start) returns `false` so the service schedules WorkManager self-heal.
     */
    fun onForegroundStartFailed(attemptToken: Long? = null): Boolean {
        var suppressServiceSchedule = false
        val pending = synchronized(lock) {
            if (attemptToken != null && !canAcceptAttemptLocked(attemptToken)) {
                Log.i(TAG, "Ignoring stale keep-alive start failure token=$attemptToken activeToken=$activeAttemptToken")
                return true
            }
            mutableRunning.value = false
            if (attemptToken == null || activeAttemptToken == attemptToken) {
                activeAttemptToken = null
            }
            val current = if (attemptToken == null || pendingStart?.token == attemptToken) {
                pendingStart.also { pendingStart = null }
            } else {
                null
            }
            suppressServiceSchedule = current?.ownedByRetryWorker == true
            current
        }
        pending?.result?.complete(false)
        return suppressServiceSchedule
    }

    private fun stopService() {
        val pending = synchronized(lock) {
            mutableRunning.value = false
            activeScope = null
            activeAttemptToken = null
            pendingStart.also { pendingStart = null }
        }
        pending?.result?.complete(false)
        try {
            stopper(context, Intent(context, SyncKeepAliveService::class.java))
        } catch (error: RuntimeException) {
            Log.w(TAG, "Could not stop the keep-alive service", error)
        }
    }

    private fun initiateStart(
        scope: String,
        scheduleOnFailure: Boolean,
        ownedByRetryWorker: Boolean,
    ): StartDispatch {
        val now = nowMillis()
        var superseded: PendingStart? = null
        var created: PendingStart? = null
        val earlyResult: StartDispatch? = synchronized(lock) {
            if (mutableRunning.value && (activeScope == null || activeScope == scope)) {
                activeScope = scope
                return@synchronized StartDispatch.AlreadyRunning
            }
            val existing = pendingStart
            val expired = existing != null && (now - existing.startedAtMillis) >= promotionTimeoutMillis
            if (existing != null && !existing.result.isCompleted && existing.scope == scope && !expired) {
                if (ownedByRetryWorker) existing.ownedByRetryWorker = true
                return@synchronized StartDispatch.InFlight(existing)
            }
            superseded = existing
            val token = nextAttemptToken++
            val next = PendingStart(
                token = token,
                scope = scope,
                startedAtMillis = now,
                ownedByRetryWorker = ownedByRetryWorker,
            )
            pendingStart = next
            activeScope = scope
            activeAttemptToken = token
            created = next
            null
        }
        superseded?.result?.complete(false)
        if (earlyResult != null) return earlyResult
        val active = requireNotNull(created)
        val intent = Intent(context, SyncKeepAliveService::class.java)
            .putExtra(EXTRA_KEEPALIVE_ATTEMPT_TOKEN, active.token)
        return try {
            starter(context, intent)
            StartDispatch.InFlight(active)
        } catch (error: RuntimeException) {
            synchronized(lock) {
                mutableRunning.value = false
                if (pendingStart === active) pendingStart = null
                if (activeAttemptToken == active.token) activeAttemptToken = null
            }
            active.result.complete(false)
            Log.w(TAG, "Could not update the keep-alive service", error)
            if (scheduleOnFailure) {
                runCatching { onStartRejected() }
                    .onFailure { Log.w(TAG, "Could not schedule keep-alive recovery after rejection", it) }
            }
            StartDispatch.Rejected
        }
    }

    private companion object {
        const val TAG = "DuomuSync"
        const val DEFAULT_SCOPE = "paired"
    }
}
