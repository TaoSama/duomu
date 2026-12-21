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

/**
 * Starts or stops [SyncKeepAliveService] for the current pairing and keep-alive preference,
 * single-flights concurrent start requests per pairing scope, and tracks whether the service has
 * actually entered the foreground.
 *
 * A background start rejection (either synchronous `ForegroundServiceStartNotAllowedException`
 * from `startForegroundService` or an asynchronous `startForeground()` failure inside the service)
 * leaves [running] false so background SSE and the id-2 ongoing bar fall back cleanly to
 * WorkManager retry with bounded backoff.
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
                            if (pendingStart === dispatch.pending) pendingStart = null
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

    fun onForegroundEntered() {
        val pending = synchronized(lock) {
            mutableRunning.value = true
            pendingStart.also { pendingStart = null }
        }
        pending?.result?.complete(true)
    }

    fun onForegroundStopped() {
        val pending = synchronized(lock) {
            mutableRunning.value = false
            pendingStart.also { pendingStart = null }
        }
        pending?.result?.complete(false)
    }

    /**
     * Reports that `startForeground()` threw inside [SyncKeepAliveService.onStartCommand].
     * Returns `true` when an active `KeepAliveRetryWorker` is already awaiting this attempt and
     * will own WorkManager's bounded retry loop, so the service must not race with `KEEP`.
     */
    fun onForegroundStartFailed(): Boolean {
        val pending = synchronized(lock) {
            mutableRunning.value = false
            pendingStart.also { pendingStart = null }
        }
        pending?.result?.complete(false)
        return pending?.ownedByRetryWorker == true
    }

    private fun stopService() {
        val pending = synchronized(lock) {
            mutableRunning.value = false
            activeScope = null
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
            val next = PendingStart(scope = scope, startedAtMillis = now, ownedByRetryWorker = ownedByRetryWorker)
            pendingStart = next
            activeScope = scope
            created = next
            null
        }
        superseded?.result?.complete(false)
        if (earlyResult != null) return earlyResult
        val active = requireNotNull(created)
        return try {
            starter(context, Intent(context, SyncKeepAliveService::class.java))
            StartDispatch.InFlight(active)
        } catch (error: RuntimeException) {
            synchronized(lock) {
                mutableRunning.value = false
                if (pendingStart === active) pendingStart = null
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
