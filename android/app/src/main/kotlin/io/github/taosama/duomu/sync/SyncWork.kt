package io.github.taosama.duomu.sync

import android.content.Context
import androidx.work.BackoffPolicy
import androidx.work.Constraints
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import io.github.taosama.collie.sync.HubSyncWorker as LegacyHubSyncWorker
import io.github.taosama.collie.sync.KeepAliveRetryWorker as LegacyKeepAliveRetryWorker
import java.util.concurrent.TimeUnit

internal const val SYNC_WORK_SCOPE = "paired-scope"
private const val KEEPALIVE_RETRY_WORK = "collie-keepalive-retry"
private const val KEEPALIVE_RETRY_DELAY_SECONDS = 30L
internal const val KEEPALIVE_RETRY_READY_TIMEOUT_MILLIS = 30_000L
private const val KEEPALIVE_RETRY_MAX_ATTEMPTS = 4

internal class SyncWork(context: Context) {
    private val manager = WorkManager.getInstance(context)
    private val networkRequired = Constraints.Builder()
        .setRequiredNetworkType(NetworkType.CONNECTED).build()

    fun queue(scope: String) {
        val work = OneTimeWorkRequestBuilder<HubSyncWorker>()
            .setConstraints(networkRequired)
            .setInputData(workDataOf(SYNC_WORK_SCOPE to scope))
            .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 30, TimeUnit.SECONDS)
            .build()
        manager.enqueueUniqueWork("collie-now-$scope", ExistingWorkPolicy.KEEP, work)
    }

    fun periodic(scope: String, active: Boolean) {
        val minutes = if (active) 15L else 60L
        val work = PeriodicWorkRequestBuilder<HubSyncWorker>(minutes, TimeUnit.MINUTES)
            .setInitialDelay(minutes, TimeUnit.MINUTES)
            .setConstraints(networkRequired)
            .setInputData(workDataOf(SYNC_WORK_SCOPE to scope))
            .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 30, TimeUnit.SECONDS)
            .build()
        manager.enqueueUniquePeriodicWork("collie-periodic-$scope", ExistingPeriodicWorkPolicy.UPDATE, work)
    }

    fun cancel(scope: String) {
        manager.cancelUniqueWork("collie-now-$scope")
        manager.cancelUniqueWork("collie-periodic-$scope")
    }

    fun cancelSyncWork() {
        // WorkManager tags requests with their worker class name; cancel both
        // pre-rename (collie) and v0.1.16+ (duomu) FQNs so unpair clears all queued sync work.
        manager.cancelAllWorkByTag(HubSyncWorker::class.java.name)
        manager.cancelAllWorkByTag(LegacyHubSyncWorker::class.java.name)
        manager.cancelUniqueWork(KEEPALIVE_RETRY_WORK)
    }

    companion object {
        fun scheduleKeepAliveRetry(
            context: Context,
            policy: ExistingWorkPolicy = ExistingWorkPolicy.REPLACE,
        ) {
            val work = OneTimeWorkRequestBuilder<KeepAliveRetryWorker>()
                .setInitialDelay(KEEPALIVE_RETRY_DELAY_SECONDS, TimeUnit.SECONDS)
                .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, KEEPALIVE_RETRY_DELAY_SECONDS, TimeUnit.SECONDS)
                .build()
            WorkManager.getInstance(context)
                .enqueueUniqueWork(KEEPALIVE_RETRY_WORK, policy, work)
        }
    }
}

/** Thin wrapper preserving the v0.1.16+ duomu Worker FQN while delegating to the shared implementation. */
class HubSyncWorker(context: Context, parameters: WorkerParameters) :
    LegacyHubSyncWorker(context, parameters)

/** Thin wrapper preserving the v0.1.16+ duomu Worker FQN while delegating to the shared implementation. */
class KeepAliveRetryWorker(context: Context, parameters: WorkerParameters) :
    LegacyKeepAliveRetryWorker(context, parameters)

internal suspend fun runKeepAliveRetry(
    attempt: Int,
    awaitReady: suspend () -> Boolean,
    shouldKeepAliveRunning: () -> Boolean,
    retryKeepAlive: suspend () -> Boolean,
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
