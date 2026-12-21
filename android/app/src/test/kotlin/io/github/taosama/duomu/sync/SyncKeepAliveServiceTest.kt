package io.github.taosama.duomu.sync

import android.app.Application
import android.app.Notification
import io.github.taosama.duomu.data.CompanionStatusCounts
import io.github.taosama.duomu.notification.KeepAliveNotificationViews
import io.github.taosama.duomu.notification.NotificationCounts
import kotlinx.coroutines.CompletableDeferred
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class SyncKeepAliveServiceTest {

    private val app get() = RuntimeEnvironment.getApplication()

    private class FakeBinding(
        private val notificationProvider: () -> Notification,
        private val readyDeferred: CompletableDeferred<Unit> = CompletableDeferred(),
        var keepRunning: Boolean = false,
    ) : KeepAliveRuntimeBinding {
        val foregroundEvents = mutableListOf<Boolean>()
        var isForeground = false

        override val isReady: Boolean get() = readyDeferred.isCompleted
        override suspend fun awaitReady() = readyDeferred.await()
        override fun shouldKeepAliveRunning(): Boolean = keepRunning
        override fun keepAliveNotification(): Notification = notificationProvider()
        override fun onKeepAliveForegroundChanged(running: Boolean) {
            isForeground = running
            foregroundEvents += running
        }

        fun completeRestore(shouldKeepRunning: Boolean) {
            keepRunning = shouldKeepRunning
            readyDeferred.complete(Unit)
        }
    }

    private fun buildService(binding: FakeBinding): SyncKeepAliveService {
        val controller = Robolectric.buildService(SyncKeepAliveService::class.java)
        val service = controller.get()
        service.bindingOverride = binding
        controller.create()
        return service
    }

    private fun barNotification(): Notification =
        KeepAliveNotificationViews.build(app, NotificationCounts(CompanionStatusCounts(0, 0, 1, 0, 1, 1)))

    @Test
    fun stickyRecreationWaitsForRestoreAndStaysRunningWhenPairedAndEnabled() {
        val binding = FakeBinding(::barNotification)
        val service = buildService(binding)
        val shadow = Shadows.shadowOf(service)

        val mode = service.onStartCommand(null, 0, 1)

        assertEquals(android.app.Service.START_STICKY, mode)
        assertTrue("must promote to foreground before restore finishes", shadow.isLastForegroundNotificationAttached)
        assertTrue(binding.isForeground)
        assertFalse(shadow.isStoppedBySelf)

        binding.completeRestore(shouldKeepRunning = true)
        assertFalse("must stay up once restore confirms paired + enabled", shadow.isStoppedBySelf)
        assertTrue(binding.isForeground)
    }

    @Test
    fun stickyRecreationStopsItselfAfterRestoreConfirmsUnpairedOrDisabled() {
        val binding = FakeBinding(::barNotification)
        val service = buildService(binding)
        val shadow = Shadows.shadowOf(service)

        val mode = service.onStartCommand(null, 0, 1)
        assertEquals(android.app.Service.START_STICKY, mode)
        assertTrue(binding.isForeground)
        assertFalse(shadow.isStoppedBySelf)

        binding.completeRestore(shouldKeepRunning = false)
        assertTrue("must stop itself once restore sees unpaired/disabled", shadow.isStoppedBySelf)
        assertFalse(binding.isForeground)
    }

    @Test
    fun readyRuntimeWithDisabledKeepAliveStopsImmediately() {
        val ready = CompletableDeferred(Unit)
        val binding = FakeBinding(::barNotification, readyDeferred = ready, keepRunning = false)
        val service = buildService(binding)
        val shadow = Shadows.shadowOf(service)

        val mode = service.onStartCommand(null, 0, 1)

        assertEquals(android.app.Service.START_NOT_STICKY, mode)
        assertTrue(shadow.isStoppedBySelf)
        assertFalse(binding.isForeground)
    }

    @Test
    fun stickyRecreationStopsItselfWhenRestoreTimesOut() {
        val binding = FakeBinding(::barNotification)
        val controller = Robolectric.buildService(SyncKeepAliveService::class.java)
        val service = controller.get()
        var retryScheduled = 0
        service.bindingOverride = binding
        service.restoreTimeoutMillis = 50L
        service.onRestoreTimeout = { retryScheduled++ }
        controller.create()
        val shadow = Shadows.shadowOf(service)

        val mode = service.onStartCommand(null, 0, 1)
        assertEquals(android.app.Service.START_STICKY, mode)
        assertTrue(binding.isForeground)

        // Advance Robolectric main looper past the bounded wait without completing restore.
        val deadline = System.currentTimeMillis() + 500L
        while (!shadow.isStoppedBySelf && System.currentTimeMillis() < deadline) {
            Shadows.shadowOf(android.os.Looper.getMainLooper()).idleFor(java.time.Duration.ofMillis(20))
            Thread.sleep(20)
        }
        assertTrue("service must exit when restore hangs past timeout", shadow.isStoppedBySelf)
        assertFalse(binding.isForeground)
        assertEquals("timeout must schedule WorkManager self-heal retry once", 1, retryScheduled)
    }

    @Test
    fun keepAliveRetryWorkerCoversReadyDisabledSuccessAndBoundedBackoff() = kotlinx.coroutines.runBlocking {
        // Still not ready -> retry until max attempts, then failure.
        assertEquals(
            androidx.work.ListenableWorker.Result.retry(),
            runKeepAliveRetry(0, { false }, { true }, { true }, {}),
        )
        assertEquals(
            androidx.work.ListenableWorker.Result.failure(),
            runKeepAliveRetry(4, { false }, { true }, { true }, {}),
        )

        // User disabled keep-alive or unpaired before retry -> clean success without restarting.
        var restartCalls = 0
        assertEquals(
            androidx.work.ListenableWorker.Result.success(),
            runKeepAliveRetry(0, { true }, { false }, { restartCalls++; true }, {}),
        )
        assertEquals(0, restartCalls)

        // Service restarts cleanly -> success, no fallback refresh needed.
        var fallbackCalls = 0
        assertEquals(
            androidx.work.ListenableWorker.Result.success(),
            runKeepAliveRetry(0, { true }, { true }, { restartCalls++; true }, { fallbackCalls++ }),
        )
        assertEquals(1, restartCalls)
        assertEquals(0, fallbackCalls)

        // Background FGS start rejected -> fallback refresh runs and retries up to cap.
        assertEquals(
            androidx.work.ListenableWorker.Result.retry(),
            runKeepAliveRetry(0, { true }, { true }, { false }, { fallbackCalls++ }),
        )
        assertEquals(1, fallbackCalls)
        assertEquals(
            androidx.work.ListenableWorker.Result.failure(),
            runKeepAliveRetry(4, { true }, { true }, { false }, { fallbackCalls++ }),
        )
        assertEquals(2, fallbackCalls)
    }

    @Test
    fun destroyingServiceWhileWaitingForRestoreCancelsWaitAndClearsForeground() {
        val binding = FakeBinding(::barNotification)
        val controller = Robolectric.buildService(SyncKeepAliveService::class.java)
        val service = controller.get()
        service.bindingOverride = binding
        controller.create()

        service.onStartCommand(null, 0, 1)
        assertTrue(binding.isForeground)

        controller.destroy()
        assertFalse(binding.isForeground)

        val eventsAtDestroy = binding.foregroundEvents.size
        binding.completeRestore(shouldKeepRunning = false)
        assertEquals(eventsAtDestroy, binding.foregroundEvents.size)
    }

    @Test
    fun unexpectedDestroyWhilePairedAndEnabledSchedulesSelfHealWhileIntentionalStopDoesNot() {
        val ready = CompletableDeferred(Unit)
        val binding = FakeBinding(::barNotification, readyDeferred = ready, keepRunning = true)
        val controller = Robolectric.buildService(SyncKeepAliveService::class.java)
        val service = controller.get()
        var unexpectedDestroys = 0
        service.bindingOverride = binding
        service.onUnexpectedDestroy = { unexpectedDestroys++ }
        controller.create()
        service.onStartCommand(null, 0, 1)

        // OS destroys the service while pairing + keep-alive remain enabled -> schedules self-heal.
        controller.destroy()
        assertEquals(1, unexpectedDestroys)

        // Intentional stop (keep-alive turned off or unpaired before destroy) -> no self-heal.
        val controller2 = Robolectric.buildService(SyncKeepAliveService::class.java)
        val service2 = controller2.get()
        val binding2 = FakeBinding(::barNotification, readyDeferred = CompletableDeferred(Unit), keepRunning = true)
        service2.bindingOverride = binding2
        service2.onUnexpectedDestroy = { unexpectedDestroys++ }
        controller2.create()
        service2.onStartCommand(null, 0, 1)
        binding2.keepRunning = false
        controller2.destroy()
        assertEquals(1, unexpectedDestroys)
    }
}
