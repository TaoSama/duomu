package io.github.taosama.duomu

import android.app.Application
import android.util.Log
import androidx.work.Configuration
import androidx.work.DefaultWorkerFactory
import androidx.work.WorkInfo
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import io.github.taosama.collie.notification.NotificationFreshnessWorker
import io.github.taosama.collie.sync.HubSyncWorker
import io.github.taosama.collie.sync.KeepAliveRetryWorker
import io.github.taosama.duomu.notification.NotificationFreshnessWork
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
@Config(sdk = [36], application = Application::class)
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
            "io.github.taosama.collie.sync.HubSyncWorker" to HubSyncWorker::class.java,
            "io.github.taosama.collie.sync.KeepAliveRetryWorker" to KeepAliveRetryWorker::class.java,
            "io.github.taosama.collie.notification.NotificationFreshnessWorker" to NotificationFreshnessWorker::class.java,
        )
        val factory = DefaultWorkerFactory

        for ((fqn, expectedClass) in persistedNames) {
            assertEquals(fqn, expectedClass.name)
            val resolved = Class.forName(fqn)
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

        syncWork.queue(scope)
        syncWork.periodic(scope, active = true)
        SyncWork.scheduleKeepAliveRetry(context)

        val nowWork = manager.getWorkInfosForUniqueWork("collie-now-$scope").get(5, TimeUnit.SECONDS)
        assertEquals(1, nowWork.size)
        assertTrue(nowWork.single().tags.contains("io.github.taosama.collie.sync.HubSyncWorker"))

        val periodicWork = manager.getWorkInfosForUniqueWork("collie-periodic-$scope").get(5, TimeUnit.SECONDS)
        assertEquals(1, periodicWork.size)
        assertTrue(periodicWork.single().tags.contains("io.github.taosama.collie.sync.HubSyncWorker"))

        val retryWork = manager.getWorkInfosForUniqueWork("collie-keepalive-retry").get(5, TimeUnit.SECONDS)
        assertEquals(1, retryWork.size)
        assertTrue(retryWork.single().tags.contains("io.github.taosama.collie.sync.KeepAliveRetryWorker"))

        // Unpairing cancels all queued sync work and keep-alive retries via persisted tags/names.
        syncWork.cancelSyncWork()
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
        freshness.schedule(scope, deadline, now)

        val freshnessInfos = manager.getWorkInfosByTag("io.github.taosama.collie.notification.NotificationFreshnessWorker").get(5, TimeUnit.SECONDS)
        assertEquals(1, freshnessInfos.size)
        assertEquals(WorkInfo.State.ENQUEUED, freshnessInfos.single().state)

        freshness.clear()
        val afterClear = manager.getWorkInfosByTag("io.github.taosama.collie.notification.NotificationFreshnessWorker").get(5, TimeUnit.SECONDS)
        assertEquals(WorkInfo.State.CANCELLED, afterClear.single().state)
    }
}
