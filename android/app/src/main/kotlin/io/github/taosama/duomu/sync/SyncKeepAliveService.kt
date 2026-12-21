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
    fun onKeepAliveForegroundChanged(running: Boolean)
    fun onKeepAliveStartFailed(): Boolean = false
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

    private fun binding(): KeepAliveRuntimeBinding? =
        bindingOverride ?: (application as? DuomuApplication)?.runtime

    override fun onCreate() {
        super.onCreate()
        KeepAliveNotificationViews.ensureChannel(this)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        stoppedIntentionally = false
        val runtime = binding() ?: run {
            stoppedIntentionally = true
            stopSelf()
            return START_NOT_STICKY
        }
        return try {
            startForeground(
                KeepAliveNotificationViews.NOTIFICATION_ID,
                runtime.keepAliveNotification(),
                ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE,
            )
            runtime.onKeepAliveForegroundChanged(true)
            reconcileJob?.cancel()
            if (runtime.isReady) {
                if (!runtime.shouldKeepAliveRunning()) {
                    stopSelfAndClear(runtime)
                    return START_NOT_STICKY
                }
            } else {
                reconcileJob = serviceScope.launch {
                    val ready = withTimeoutOrNull(restoreTimeoutMillis) {
                        runtime.awaitReady()
                        true
                    } ?: false
                    if (!ready) {
                        Log.w(TAG, "Timed out waiting for CompanionRuntime restore; scheduling WorkManager retry and stopping keep-alive service")
                        runCatching { onRestoreTimeout() }
                            .onFailure { Log.w(TAG, "Could not schedule keep-alive retry", it) }
                        stopSelfAndClear(runtime)
                    } else if (!runtime.shouldKeepAliveRunning()) {
                        stopSelfAndClear(runtime)
                    }
                }
            }
            Log.i(TAG, "Keep-alive foreground service started")
            START_STICKY
        } catch (error: RuntimeException) {
            // Background-start restrictions or a rejected foreground type must not crash the
            // process; report start failure to any awaiting single-flight caller first. When an
            // active KeepAliveRetryWorker owns this attempt, let it exit with Result.retry() on
            // WorkManager's bounded backoff instead of racing with ExistingWorkPolicy.KEEP.
            val retryOwnedByWorker = runtime.onKeepAliveStartFailed()
            if (!retryOwnedByWorker) {
                runtime.onKeepAliveForegroundChanged(false)
            }
            Log.w(TAG, "Could not start the keep-alive foreground service", error)
            if (!retryOwnedByWorker && (!runtime.isReady || runtime.shouldKeepAliveRunning())) {
                runCatching { onStartFailed() }
                    .onFailure { Log.w(TAG, "Could not schedule keep-alive retry after start failure", it) }
            }
            stoppedIntentionally = true
            stopSelf()
            START_NOT_STICKY
        }
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onDestroy() {
        serviceScope.cancel()
        val runtime = binding()
        runtime?.onKeepAliveForegroundChanged(false)
        if (!stoppedIntentionally && runtime != null && runtime.isReady && runtime.shouldKeepAliveRunning()) {
            Log.w(TAG, "Keep-alive foreground service destroyed unexpectedly; scheduling WorkManager retry")
            runCatching { onUnexpectedDestroy() }
                .onFailure { Log.w(TAG, "Could not schedule keep-alive retry after destroy", it) }
        }
        Log.i(TAG, "Keep-alive foreground service destroyed")
        super.onDestroy()
    }

    private fun stopSelfAndClear(runtime: KeepAliveRuntimeBinding) {
        stoppedIntentionally = true
        stopForeground(STOP_FOREGROUND_REMOVE)
        runtime.onKeepAliveForegroundChanged(false)
        stopSelf()
    }

    private companion object {
        const val TAG = "DuomuKeepAlive"
        const val RESTORE_TIMEOUT_MILLIS = 30_000L
    }
}
