package io.github.taosama.collie.sync

import android.content.Context
import androidx.work.CoroutineWorker
import androidx.work.WorkerParameters
import io.github.taosama.duomu.DuomuApplication
import io.github.taosama.duomu.sync.KEEPALIVE_RETRY_READY_TIMEOUT_MILLIS
import io.github.taosama.duomu.sync.SYNC_WORK_SCOPE
import io.github.taosama.duomu.sync.ensureKeepAliveStarted
import io.github.taosama.duomu.sync.retryKeepAliveAndAwait
import io.github.taosama.duomu.sync.runKeepAliveRetry
import kotlinx.coroutines.withTimeoutOrNull

/**
 * Persisted WorkManager workers kept at their pre-rename package path so
 * in-place upgrades from pre-rename installs execute queued work via reflection.
 * Subclassed in `io.github.taosama.duomu.sync` for v0.1.16+ WorkSpecs.
 */
open class HubSyncWorker(context: Context, parameters: WorkerParameters) : CoroutineWorker(context, parameters) {
    override suspend fun doWork(): Result {
        val scope = inputData.getString(SYNC_WORK_SCOPE) ?: return Result.failure()
        val runtime = (applicationContext as DuomuApplication).runtime
        val synced = runtime.refresh(scope)
        if (runtime.shouldKeepAliveRunning() && !runtime.keepAliveRunning.value) {
            runtime.ensureKeepAliveStarted()
        }
        runtime.renderSurfaces()
        return if (synced) Result.success() else Result.retry()
    }
}

/**
 * Self-healing retry scheduled when SyncKeepAliveService times out waiting for
 * initial CompanionRuntime restore and stops itself.
 */
open class KeepAliveRetryWorker(context: Context, parameters: WorkerParameters) : CoroutineWorker(context, parameters) {
    override suspend fun doWork(): Result {
        val runtime = (applicationContext as? DuomuApplication)?.runtime ?: return Result.failure()
        return runKeepAliveRetry(
            attempt = runAttemptCount,
            awaitReady = {
                withTimeoutOrNull(KEEPALIVE_RETRY_READY_TIMEOUT_MILLIS) {
                    runtime.awaitReady()
                    true
                } ?: false
            },
            shouldKeepAliveRunning = runtime::shouldKeepAliveRunning,
            retryKeepAlive = runtime::retryKeepAliveAndAwait,
            fallbackRefresh = {
                runtime.state.value.scopeKey?.let { runtime.refresh(it) }
                runtime.renderSurfaces()
            },
        )
    }
}
