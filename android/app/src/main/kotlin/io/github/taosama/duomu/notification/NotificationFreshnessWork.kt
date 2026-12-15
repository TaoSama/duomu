package io.github.taosama.duomu.notification

import android.content.Context
import androidx.work.CoroutineWorker
import androidx.work.ExistingWorkPolicy
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import io.github.taosama.duomu.DuomuApplication
import java.time.Duration
import java.time.Instant
import java.util.concurrent.TimeUnit

private const val INPUT_SCOPE = "paired-scope"
// WorkManager also assigns the worker class name to requests persisted by older versions.
private val FRESHNESS_TAG = NotificationFreshnessWorker::class.java.name

internal class NotificationFreshnessWork(private val context: Context) {
    private data class Deadline(val scope: String, val at: Instant)

    private var scheduled: Deadline? = null

    fun schedule(scope: String, deadline: Instant?, now: Instant) {
        val previous = scheduled
        if (previous != null && previous.scope == scope && previous.at > now &&
            deadline != null && previous.at <= deadline
        ) {
            // A recent sync extended freshness. Re-evaluate at the existing wake-up.
            return
        }
        if (previous != null && previous.at > now) cancel(previous)
        scheduled = deadline?.let { Deadline(scope, it) }
        val next = scheduled ?: return

        val request = OneTimeWorkRequestBuilder<NotificationFreshnessWorker>()
            .addTag(FRESHNESS_TAG)
            .setInputData(workDataOf(INPUT_SCOPE to scope))
            .setInitialDelay((Duration.between(now, next.at).toMillis() + 1).coerceAtLeast(1), TimeUnit.MILLISECONDS)
            .build()
        WorkManager.getInstance(context).enqueueUniqueWork(name(next), ExistingWorkPolicy.KEEP, request)
    }

    fun clear() {
        WorkManager.getInstance(context).cancelAllWorkByTag(FRESHNESS_TAG)
        scheduled = null
    }

    private fun cancel(deadline: Deadline) =
        WorkManager.getInstance(context).cancelUniqueWork(name(deadline))

    private fun name(deadline: Deadline) = "collie-notification-freshness-${deadline.scope}-${deadline.at.toEpochMilli()}"
}

class NotificationFreshnessWorker(context: Context, parameters: WorkerParameters) :
    CoroutineWorker(context, parameters) {
    override suspend fun doWork(): Result {
        val scope = inputData.getString(INPUT_SCOPE) ?: return Result.failure()
        val runtime = (applicationContext as DuomuApplication).runtime
        runtime.awaitReady()
        if (runtime.state.value.scopeKey == scope) runtime.renderSurfaces()
        return Result.success()
    }
}
