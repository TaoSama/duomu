package io.github.taosama.duomu.sync

import android.app.Notification
import android.app.Service
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.IBinder
import android.util.Log
import androidx.work.ExistingWorkPolicy
import io.github.taosama.duomu.DuomuApplication
import io.github.taosama.duomu.notification.KeepAliveNotificationViews
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull

internal interface KeepAliveRuntimeBinding {
    val isReady: Boolean
    suspend fun awaitReady()
    fun shouldKeepAliveRunning(): Boolean
    fun keepAliveNotification(): Notification
    fun onKeepAliveForegroundChanged(running: Boolean, attemptToken: Long? = null)
    fun onKeepAliveStartFailed(attemptToken: Long? = null): Boolean = false
    fun isCurrentKeepAliveAttempt(attemptToken: Long): Boolean = true
    fun canAcceptKeepAliveAttempt(attemptToken: Long): Boolean = true
}

/**
 * Special-use foreground service that owns the ongoing four-counter status notification.
 *
 * Keeping the process in the foreground state lets [ForegroundSync] maintain the paired Hub SSE
 * connection while the app is backgrounded, so cross-device decisions reach the counters within
 * seconds instead of waiting for the periodic WorkManager tick. When Android recreates this sticky
 * service in a fresh process before [CompanionRuntime] finishes restoring saved credentials, the
 * service still promotes to foreground immediately (satisfying the 5s FGS contract) and waits for
 * initial restore before deciding whether to stay up or stop itself.
 */
class SyncKeepAliveService : Service() {
    internal var bindingOverride: KeepAliveRuntimeBinding? = null
    internal var restoreTimeoutMillis: Long = RESTORE_TIMEOUT_MILLIS
    internal var onRestoreTimeout: () -> Unit = { SyncWork.scheduleKeepAliveRetry(this) }
    internal var onStartFailed: () -> Unit = {
        SyncWork.scheduleKeepAliveRetry(this, ExistingWorkPolicy.KEEP)
    }
    internal var onUnexpectedDestroy: () -> Unit = {
        SyncWork.scheduleKeepAliveRetry(this, ExistingWorkPolicy.KEEP)
    }
    private val serviceScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private var reconcileJob: Job? = null
    private var stoppedIntentionally: Boolean = false
    private var hasPromotedForeground: Boolean = false
    private var currentAttemptToken: Long = NO_KEEPALIVE_ATTEMPT_TOKEN

    private fun binding(): KeepAliveRuntimeBinding? =
        bindingOverride ?: (application as? DuomuApplication)?.runtime

    override fun onCreate() {
        super.onCreate()
        KeepAliveNotificationViews.ensureChannel(this)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val attemptToken = intent?.getLongExtra(EXTRA_KEEPALIVE_ATTEMPT_TOKEN, NO_KEEPALIVE_ATTEMPT_TOKEN)
            ?: NO_KEEPALIVE_ATTEMPT_TOKEN
        val runtime = binding() ?: run {
            stoppedIntentionally = true
            stopSelf(startId)
            return START_NOT_STICKY
        }
        if (!runtime.canAcceptKeepAliveAttempt(attemptToken)) {
            if (hasPromotedForeground && runtime.isCurrentKeepAliveAttempt(currentAttemptToken)) {
                // Late command for a superseded attempt arrived on a service instance already
                // promoted for a newer owner: preserve the current owner and foreground state.
                Log.i(TAG, "Ignoring stale keep-alive start token=$attemptToken; keeping owner=$currentAttemptToken")
                return START_STICKY
            }
            // Fresh service instance received only a stale start command: satisfy Android's FGS
            // contract best-effort and stop this startId without disturbing the controller.
            runCatching {
                startForeground(
                    KeepAliveNotificationViews.NOTIFICATION_ID,
                    runtime.keepAliveNotification(),
                    ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE,
                )
            }
            stoppedIntentionally = true
            stopSelf(startId)
            return START_NOT_STICKY
        }
        stoppedIntentionally = false
        currentAttemptToken = attemptToken
        return try {
            startForeground(
                KeepAliveNotificationViews.NOTIFICATION_ID,
                runtime.keepAliveNotification(),
                ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE,
            )
            hasPromotedForeground = true
            runtime.onKeepAliveForegroundChanged(true, attemptToken)
            reconcileJob?.cancel()
            if (runtime.isReady) {
                if (!runtime.shouldKeepAliveRunning()) {
                    stopSelfAndClear(runtime, attemptToken, startId)
                    return START_NOT_STICKY
                }
            } else {
                reconcileJob = serviceScope.launch {
                    val ready = withTimeoutOrNull(restoreTimeoutMillis) {
                        runtime.awaitReady()
                        true
                    } ?: false
                    if (currentAttemptToken != attemptToken) return@launch
                    if (!ready) {
                        Log.w(TAG, "Timed out waiting for CompanionRuntime restore; scheduling WorkManager retry and stopping keep-alive service")
                        runCatching { onRestoreTimeout() }
                            .onFailure { Log.w(TAG, "Could not schedule keep-alive retry", it) }
                        stopSelfAndClear(runtime, attemptToken, startId)
                    } else if (!runtime.shouldKeepAliveRunning()) {
                        stopSelfAndClear(runtime, attemptToken, startId)
                    }
                }
            }
            Log.i(TAG, "Keep-alive foreground service started")
            START_STICKY
        } catch (error: RuntimeException) {
            // Background-start restrictions or a rejected foreground type must not crash the
            // process; report start failure with this attempt token first. When an active
            // KeepAliveRetryWorker owns this attempt (or the attempt is already superseded), skip
            // KEEP re-enqueue so the active worker or newer pairing remains undisturbed.
            val suppressReschedule = runtime.onKeepAliveStartFailed(attemptToken)
            if (!suppressReschedule) {
                runtime.onKeepAliveForegroundChanged(false, attemptToken)
            }
            Log.w(TAG, "Could not start the keep-alive foreground service", error)
            if (!suppressReschedule && (!runtime.isReady || runtime.shouldKeepAliveRunning())) {
                runCatching { onStartFailed() }
                    .onFailure { Log.w(TAG, "Could not schedule keep-alive retry after start failure", it) }
            }
            stoppedIntentionally = true
            hasPromotedForeground = false
            stopSelf(startId)
            START_NOT_STICKY
        }
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onDestroy() {
        serviceScope.cancel()
        hasPromotedForeground = false
        val runtime = binding()
        if (runtime != null) {
            val wasCurrent = runtime.isCurrentKeepAliveAttempt(currentAttemptToken)
            runtime.onKeepAliveForegroundChanged(false, currentAttemptToken)
            if (wasCurrent && !stoppedIntentionally && runtime.isReady && runtime.shouldKeepAliveRunning()) {
                Log.w(TAG, "Keep-alive foreground service destroyed unexpectedly; scheduling WorkManager retry")
                runCatching { onUnexpectedDestroy() }
                    .onFailure { Log.w(TAG, "Could not schedule keep-alive retry after destroy", it) }
            }
        }
        Log.i(TAG, "Keep-alive foreground service destroyed")
        super.onDestroy()
    }

    private fun stopSelfAndClear(runtime: KeepAliveRuntimeBinding, attemptToken: Long, startId: Int) {
        stoppedIntentionally = true
        hasPromotedForeground = false
        stopForeground(STOP_FOREGROUND_REMOVE)
        runtime.onKeepAliveForegroundChanged(false, attemptToken)
        stopSelf(startId)
    }

    private companion object {
        const val TAG = "DuomuKeepAlive"
        const val RESTORE_TIMEOUT_MILLIS = 30_000L
    }
}
