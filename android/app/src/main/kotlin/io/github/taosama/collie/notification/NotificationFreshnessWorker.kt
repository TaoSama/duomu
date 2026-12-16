package io.github.taosama.collie.notification

import android.content.Context
import androidx.work.CoroutineWorker
import androidx.work.WorkerParameters
import io.github.taosama.duomu.DuomuApplication
import io.github.taosama.duomu.notification.FRESHNESS_INPUT_SCOPE

/**
 * Persisted WorkManager worker kept at its pre-rename package path so in-place
 * upgrades execute pre-upgrade freshness checks and tag-based clear() cancels them.
 */
class NotificationFreshnessWorker(context: Context, parameters: WorkerParameters) :
    CoroutineWorker(context, parameters) {
    override suspend fun doWork(): Result {
        val scope = inputData.getString(FRESHNESS_INPUT_SCOPE) ?: return Result.failure()
        val runtime = (applicationContext as DuomuApplication).runtime
        runtime.awaitReady()
        if (runtime.state.value.scopeKey == scope) runtime.renderSurfaces()
        return Result.success()
    }
}
