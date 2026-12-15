package io.github.taosama.duomu.sync

import android.content.Context
import androidx.work.BackoffPolicy
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import io.github.taosama.duomu.DuomuApplication
import kotlinx.coroutines.withTimeoutOrNull
import java.util.concurrent.TimeUnit

private const val SCOPE = "paired-scope"
private const val KEEPALIVE_RETRY_WORK = "collie-keepalive-retry"
private const val KEEPALIVE_RETRY_DELAY_SECONDS = 30L
private const val KEEPALIVE_RETRY_READY_TIMEOUT_MILLIS = 30_000L
private const val KEEPALIVE_RETRY_MAX_ATTEMPTS = 4

internal class SyncWork(context: Context) {
    private val manager = WorkManager.getInstance(context)
    private val networkRequired = Constraints.Builder()
        .setRequiredNetworkType(NetworkType.CONNECTED).build()

    fun queue(scope: String) {
        val work = OneTimeWorkRequestBuilder<HubSyncWorker>()
            .setConstraints(networkRequired)
            .setInputData(workDataOf(SCOPE to scope))
            .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 30, TimeUnit.SECONDS)
            .build()
        manager.enqueueUniqueWork("collie-now-$scope", ExistingWorkPolicy.KEEP, work)
    }

    fun periodic(scope: String, active: Boolean) {
        val minutes = if (active) 15L else 60L
        val work = PeriodicWorkRequestBuilder<HubSyncWorker>(minutes, TimeUnit.MINUTES)
            .setInitialDelay(minutes, TimeUnit.MINUTES)
            .setConstraints(networkRequired)
            .setInputData(workDataOf(SCOPE to scope))
            .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 30, TimeUnit.SECONDS)
            .build()
        manager.enqueueUniquePeriodicWork("collie-periodic-$scope", ExistingPeriodicWorkPolicy.UPDATE, work)
    }

    fun cancel(scope: String) {
        manager.cancelUniqueWork("collie-now-$scope")
        manager.cancelUniqueWork("collie-periodic-$scope")
    }

    fun cancelSyncWork() {
        // WorkManager tags requests with their worker class name, including existing requests.
        manager.cancelAllWorkByTag(HubSyncWorker::class.java.name)
        manager.cancelUniqueWork(KEEPALIVE_RETRY_WORK)
    }

    companion object {
        fun scheduleKeepAliveRetry(context: Context) {
            val work = OneTimeWorkRequestBuilder<KeepAliveRetryWorker>()
                .setInitialDelay(KEEPALIVE_RETRY_DELAY_SECONDS, TimeUnit.SECONDS)
                .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, KEEPALIVE_RETRY_DELAY_SECONDS, TimeUnit.SECONDS)
                .build()
            WorkManager.getInstance(context)
                .enqueueUniqueWork(KEEPALIVE_RETRY_WORK, ExistingWorkPolicy.REPLACE, work)
        }
    }
}

class HubSyncWorker(context: Context, parameters: WorkerParameters) : CoroutineWorker(context, parameters) {
    override suspend fun doWork(): Result {
        val scope = inputData.getString(SCOPE) ?: return Result.failure()
        val runtime = (applicationContext as DuomuApplication).runtime
        val synced = runtime.refresh(scope)
        runtime.renderSurfaces()
        return if (synced) Result.success() else Result.retry()
    }
}

/**
 * Self-healing retry scheduled when [SyncKeepAliveService] times out waiting for initial
 * [CompanionRuntime] restore and stops itself. Once restore finishes, this retries starting the
 * keep-alive foreground service (and refreshes surfaces if background FGS start is still blocked).
 */
class KeepAliveRetryWorker(context: Context, parameters: WorkerParameters) : CoroutineWorker(context, parameters) {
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
            retryKeepAlive = runtime::retryKeepAlive,
            fallbackRefresh = {
                runtime.state.value.scopeKey?.let { runtime.refresh(it) }
                runtime.renderSurfaces()
            },
        )
    }
}

internal suspend fun runKeepAliveRetry(
    attempt: Int,
    awaitReady: suspend () -> Boolean,
    shouldKeepAliveRunning: () -> Boolean,
    retryKeepAlive: () -> Boolean,
    fallbackRefresh: suspend () -> Unit,
): androidx.work.ListenableWorker.Result {
    if (!awaitReady()) {
        return if (attempt < KEEPALIVE_RETRY_MAX_ATTEMPTS) {
            androidx.work.ListenableWorker.Result.retry()
        } else {
            androidx.work.ListenableWorker.Result.failure()
        }
    }
    if (!shouldKeepAliveRunning()) return androidx.work.ListenableWorker.Result.success()
    if (retryKeepAlive()) return androidx.work.ListenableWorker.Result.success()
    fallbackRefresh()
    return if (attempt < KEEPALIVE_RETRY_MAX_ATTEMPTS) {
        androidx.work.ListenableWorker.Result.retry()
    } else {
        androidx.work.ListenableWorker.Result.failure()
    }
}
