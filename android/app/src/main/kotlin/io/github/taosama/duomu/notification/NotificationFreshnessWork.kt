package io.github.taosama.duomu.notification

import android.content.Context
import androidx.work.ExistingWorkPolicy
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import io.github.taosama.collie.notification.NotificationFreshnessWorker as LegacyNotificationFreshnessWorker
import java.time.Duration
import java.time.Instant
import java.util.concurrent.TimeUnit

internal const val FRESHNESS_INPUT_SCOPE = "paired-scope"
// WorkManager tags requests with their worker class name; keep both v0.1.16+ (duomu)
// and pre-rename (collie) tags so clear() cancels requests persisted by either generation.
private val FRESHNESS_TAG = NotificationFreshnessWorker::class.java.name
private val LEGACY_FRESHNESS_TAG = LegacyNotificationFreshnessWorker::class.java.name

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
            .setInputData(workDataOf(FRESHNESS_INPUT_SCOPE to scope))
            .setInitialDelay((Duration.between(now, next.at).toMillis() + 1).coerceAtLeast(1), TimeUnit.MILLISECONDS)
            .build()
        WorkManager.getInstance(context).enqueueUniqueWork(name(next), ExistingWorkPolicy.KEEP, request)
    }

    fun clear() {
        val manager = WorkManager.getInstance(context)
        manager.cancelAllWorkByTag(FRESHNESS_TAG)
        manager.cancelAllWorkByTag(LEGACY_FRESHNESS_TAG)
        scheduled = null
    }

    private fun cancel(deadline: Deadline) =
        WorkManager.getInstance(context).cancelUniqueWork(name(deadline))

    private fun name(deadline: Deadline) = "collie-notification-freshness-${deadline.scope}-${deadline.at.toEpochMilli()}"
}

/** Thin wrapper preserving the v0.1.16+ duomu Worker FQN while delegating to the shared implementation. */
class NotificationFreshnessWorker(context: Context, parameters: WorkerParameters) :
    LegacyNotificationFreshnessWorker(context, parameters)
