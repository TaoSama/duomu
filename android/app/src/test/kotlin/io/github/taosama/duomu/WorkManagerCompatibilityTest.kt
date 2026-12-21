package io.github.taosama.duomu

import android.app.Application
import android.util.Log
import androidx.work.Configuration
import androidx.work.DefaultWorkerFactory
import androidx.work.ExistingWorkPolicy
import androidx.work.ListenableWorker
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkInfo
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import io.github.taosama.collie.notification.NotificationFreshnessWorker as LegacyNotificationFreshnessWorker
import io.github.taosama.collie.sync.HubSyncWorker as LegacyHubSyncWorker
import io.github.taosama.collie.sync.KeepAliveRetryWorker as LegacyKeepAliveRetryWorker
import io.github.taosama.duomu.notification.NotificationFreshnessWork
import io.github.taosama.duomu.notification.NotificationFreshnessWorker
import io.github.taosama.duomu.sync.HubSyncWorker
import io.github.taosama.duomu.sync.KeepAliveRetryWorker
import io.github.taosama.duomu.sync.SyncWork
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import java.time.Instant
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class, instrumentedPackages = ["io.github.taosama.duomu.wmcompat"])
class WorkManagerCompatibilityTest {
    private val context get() = RuntimeEnvironment.getApplication()

    @Before
    fun setUpWorkManager() {
        if (!WorkManager.isInitialized()) {
            val bgExecutor = Executors.newSingleThreadExecutor()
            val config = Configuration.Builder()
                .setMinimumLoggingLevel(Log.DEBUG)
                .setExecutor(bgExecutor)
                .setTaskExecutor(bgExecutor)
                .build()
            WorkManager.initialize(context, config)
        }
    }

    @Test
    fun persistedWorkerClassNamesStayReflectableForInPlaceUpgrade() {
        val persistedNames = listOf(
            "io.github.taosama.collie.sync.HubSyncWorker" to LegacyHubSyncWorker::class.java,
            "io.github.taosama.collie.sync.KeepAliveRetryWorker" to LegacyKeepAliveRetryWorker::class.java,
            "io.github.taosama.collie.notification.NotificationFreshnessWorker" to LegacyNotificationFreshnessWorker::class.java,
            "io.github.taosama.duomu.sync.HubSyncWorker" to HubSyncWorker::class.java,
            "io.github.taosama.duomu.sync.KeepAliveRetryWorker" to KeepAliveRetryWorker::class.java,
            "io.github.taosama.duomu.notification.NotificationFreshnessWorker" to NotificationFreshnessWorker::class.java,
        )
        val factory = DefaultWorkerFactory

        for ((fqn, expectedClass) in persistedNames) {
            assertEquals(fqn, expectedClass.name)
            val resolved = Class.forName(fqn).asSubclass(ListenableWorker::class.java)
            assertEquals(expectedClass, resolved)
            // Verify WorkManager's reflection constructor signature exists on each persisted FQN.
            val ctor = resolved.getDeclaredConstructor(
                android.content.Context::class.java,
                WorkerParameters::class.java,
            )
            assertNotNull(ctor)
            assertNotNull(factory)
        }
    }

    @Test
    fun syncAndFreshnessWorkQueueAndCancelByPersistedTags() {
        val manager = WorkManager.getInstance(context)
        val syncWork = SyncWork(context)
        val scope = "hub-scope-1"

        // Simulate pre-rename (collie) persisted work alongside v0.1.16+ (duomu) work.
        val legacySyncReq = OneTimeWorkRequestBuilder<LegacyHubSyncWorker>()
            .setInitialDelay(10, TimeUnit.MINUTES)
            .build()
        manager.enqueueUniqueWork("collie-now-legacy-scope", ExistingWorkPolicy.KEEP, legacySyncReq)

        syncWork.queue(scope)
        syncWork.periodic(scope, active = true)
        SyncWork.scheduleKeepAliveRetry(context)

        val legacyNowWork = manager.getWorkInfosForUniqueWork("collie-now-legacy-scope").get(5, TimeUnit.SECONDS)
        assertEquals(1, legacyNowWork.size)
        assertTrue(legacyNowWork.single().tags.contains("io.github.taosama.collie.sync.HubSyncWorker"))

        val nowWork = manager.getWorkInfosForUniqueWork("collie-now-$scope").get(5, TimeUnit.SECONDS)
        assertEquals(1, nowWork.size)
        assertTrue(nowWork.single().tags.contains("io.github.taosama.duomu.sync.HubSyncWorker"))

        val periodicWork = manager.getWorkInfosForUniqueWork("collie-periodic-$scope").get(5, TimeUnit.SECONDS)
        assertEquals(1, periodicWork.size)
        assertTrue(periodicWork.single().tags.contains("io.github.taosama.duomu.sync.HubSyncWorker"))

        val retryWork = manager.getWorkInfosForUniqueWork("collie-keepalive-retry").get(5, TimeUnit.SECONDS)
        assertEquals(1, retryWork.size)
        assertTrue(retryWork.single().tags.contains("io.github.taosama.duomu.sync.KeepAliveRetryWorker"))

        // Unpairing cancels both pre-rename (collie) and v0.1.16+ (duomu) sync work and keep-alive retries.
        syncWork.cancelSyncWork()
        assertEquals(
            WorkInfo.State.CANCELLED,
            manager.getWorkInfosForUniqueWork("collie-now-legacy-scope").get(5, TimeUnit.SECONDS).single().state,
        )
        assertEquals(
            WorkInfo.State.CANCELLED,
            manager.getWorkInfosForUniqueWork("collie-now-$scope").get(5, TimeUnit.SECONDS).single().state,
        )
        assertEquals(
            WorkInfo.State.CANCELLED,
            manager.getWorkInfosForUniqueWork("collie-periodic-$scope").get(5, TimeUnit.SECONDS).single().state,
        )
        assertEquals(
            WorkInfo.State.CANCELLED,
            manager.getWorkInfosForUniqueWork("collie-keepalive-retry").get(5, TimeUnit.SECONDS).single().state,
        )

        val freshness = NotificationFreshnessWork(context)
        val now = Instant.parse("2026-12-16T04:00:00Z")
        val deadline = now.plusSeconds(300)

        // Simulate a pre-rename freshness check alongside a v0.1.16+ one.
        val legacyFreshnessReq = OneTimeWorkRequestBuilder<LegacyNotificationFreshnessWorker>()
            .setInitialDelay(5, TimeUnit.MINUTES)
            .build()
        manager.enqueueUniqueWork("collie-notification-freshness-legacy", ExistingWorkPolicy.KEEP, legacyFreshnessReq)
        freshness.schedule(scope, deadline, now)

        val legacyFreshnessInfos = manager.getWorkInfosByTag("io.github.taosama.collie.notification.NotificationFreshnessWorker").get(5, TimeUnit.SECONDS)
        assertEquals(1, legacyFreshnessInfos.size)
        assertEquals(WorkInfo.State.ENQUEUED, legacyFreshnessInfos.single().state)

        val freshnessInfos = manager.getWorkInfosByTag("io.github.taosama.duomu.notification.NotificationFreshnessWorker").get(5, TimeUnit.SECONDS)
        assertEquals(1, freshnessInfos.size)
        assertEquals(WorkInfo.State.ENQUEUED, freshnessInfos.single().state)

        freshness.clear()
        val afterClearLegacy = manager.getWorkInfosByTag("io.github.taosama.collie.notification.NotificationFreshnessWorker").get(5, TimeUnit.SECONDS)
        assertEquals(WorkInfo.State.CANCELLED, afterClearLegacy.single().state)
        val afterClearCurrent = manager.getWorkInfosByTag("io.github.taosama.duomu.notification.NotificationFreshnessWorker").get(5, TimeUnit.SECONDS)
        assertEquals(WorkInfo.State.CANCELLED, afterClearCurrent.single().state)
    }
}
