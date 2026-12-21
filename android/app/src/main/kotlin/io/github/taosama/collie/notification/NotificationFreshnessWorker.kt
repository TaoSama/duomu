package io.github.taosama.collie.notification

import android.content.Context
import androidx.work.CoroutineWorker
import androidx.work.WorkerParameters
import io.github.taosama.duomu.DuomuApplication
import io.github.taosama.duomu.notification.FRESHNESS_INPUT_SCOPE
import io.github.taosama.duomu.sync.ensureKeepAliveStarted

/**
 * Persisted WorkManager worker kept at its pre-rename package path so in-place
 * upgrades from pre-rename installs execute queued freshness checks.
 * Subclassed in `io.github.taosama.duomu.notification` for v0.1.16+ WorkSpecs.
 */
open class NotificationFreshnessWorker(context: Context, parameters: WorkerParameters) :
    CoroutineWorker(context, parameters) {
    override suspend fun doWork(): Result {
        val scope = inputData.getString(FRESHNESS_INPUT_SCOPE) ?: return Result.failure()
        val runtime = (applicationContext as DuomuApplication).runtime
        runtime.awaitReady()
        if (runtime.state.value.scopeKey == scope) {
            if (runtime.shouldKeepAliveRunning() && !runtime.keepAliveRunning.value) {
                runtime.ensureKeepAliveStarted()
                runtime.refresh(scope)
            }
            runtime.renderSurfaces()
        }
        return Result.success()
    }
}
