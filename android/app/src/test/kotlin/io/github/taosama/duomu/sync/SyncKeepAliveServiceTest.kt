package io.github.taosama.duomu.sync

import android.app.Application
import android.app.Notification
import io.github.taosama.duomu.data.CompanionStatusCounts
import io.github.taosama.duomu.notification.KeepAliveNotificationViews
import io.github.taosama.duomu.notification.NotificationCounts
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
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
        private val onStartFailedOverride: ((Long?) -> Boolean)? = null,
        private val onForegroundChangedOverride: ((Boolean, Long?) -> Unit)? = null,
        private val isCurrentAttemptOverride: ((Long) -> Boolean)? = null,
        private val canAcceptAttemptOverride: ((Long) -> Boolean)? = null,
    ) : KeepAliveRuntimeBinding {
        val foregroundEvents = mutableListOf<Boolean>()
        var isForeground = false

        override val isReady: Boolean get() = readyDeferred.isCompleted
        override suspend fun awaitReady() = readyDeferred.await()
        override fun shouldKeepAliveRunning(): Boolean = keepRunning
        override fun keepAliveNotification(): Notification = notificationProvider()
        override fun onKeepAliveForegroundChanged(running: Boolean, attemptToken: Long?) {
            isForeground = running
            foregroundEvents += running
            onForegroundChangedOverride?.invoke(running, attemptToken)
        }

        override fun onKeepAliveStartFailed(attemptToken: Long?): Boolean =
            onStartFailedOverride?.invoke(attemptToken) ?: false

        override fun isCurrentKeepAliveAttempt(attemptToken: Long): Boolean =
            isCurrentAttemptOverride?.invoke(attemptToken) ?: true

        override fun canAcceptKeepAliveAttempt(attemptToken: Long): Boolean =
            canAcceptAttemptOverride?.invoke(attemptToken) ?: true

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

    /** P1-5: Start request accepted, but startForeground() throws while KeepAliveRetryWorker is still running. */
    @Test
    fun keepAliveRetryWorkerRetriesBoundedWhenPromotionFailsWhileWorkerIsRunning() = kotlinx.coroutines.runBlocking {
        var serviceReschedules = 0
        var fallbackCalls = 0
        lateinit var keepAliveController: KeepAliveController
        var failPromotion = true

        val binding = FakeBinding(
            notificationProvider = {
                if (failPromotion) throw SecurityException("simulated startForeground rejection")
                barNotification()
            },
            readyDeferred = CompletableDeferred(Unit),
            keepRunning = true,
            onStartFailedOverride = { token -> keepAliveController.onForegroundStartFailed(token) },
            onForegroundChangedOverride = { running, token ->
                if (running) keepAliveController.onForegroundEntered(token) else keepAliveController.onForegroundStopped(token)
            },
            isCurrentAttemptOverride = { token -> keepAliveController.isCurrentAttempt(token) },
            canAcceptAttemptOverride = { token -> keepAliveController.canAcceptAttempt(token) },
        )
        val serviceController = Robolectric.buildService(SyncKeepAliveService::class.java)
        val service = serviceController.get()
        service.bindingOverride = binding
        service.onStartFailed = { serviceReschedules++ }
        serviceController.create()

        keepAliveController = KeepAliveController(
            context = app,
            starter = { _, intent ->
                // Simulate startForegroundService() returning normally and AMS delivering onStartCommand
                // while the KeepAliveRetryWorker is still RUNNING and awaiting foreground confirmation.
                service.onStartCommand(intent, 0, 1)
            },
            stopper = { _, _ -> },
        )

        // 1. Start request succeeds, but startForeground() throws inside service -> worker retries
        //    on its own bounded backoff without racing ExistingWorkPolicy.KEEP via service.onStartFailed.
        val retryResult = runKeepAliveRetry(
            attempt = 0,
            awaitReady = { true },
            shouldKeepAliveRunning = { true },
            retryKeepAlive = {
                keepAliveController.startAndAwaitForeground(
                    keepAliveEnabled = true,
                    paired = true,
                    scope = "scope-a",
                    timeoutMillis = 500L,
                    ownedByRetryWorker = true,
                )
            },
            fallbackRefresh = { fallbackCalls++ },
        )
        assertEquals(androidx.work.ListenableWorker.Result.retry(), retryResult)
        assertEquals(1, fallbackCalls)
        assertFalse(keepAliveController.running.value)
        assertEquals("active retry worker owns retry; service must not race KEEP", 0, serviceReschedules)

        // 2. Reaching max attempts returns bounded failure instead of looping forever.
        val exhaustedResult = runKeepAliveRetry(
            attempt = 4,
            awaitReady = { true },
            shouldKeepAliveRunning = { true },
            retryKeepAlive = {
                keepAliveController.startAndAwaitForeground(
                    keepAliveEnabled = true,
                    paired = true,
                    scope = "scope-a",
                    timeoutMillis = 500L,
                    ownedByRetryWorker = true,
                )
            },
            fallbackRefresh = { fallbackCalls++ },
        )
        assertEquals(androidx.work.ListenableWorker.Result.failure(), exhaustedResult)
        assertEquals(2, fallbackCalls)
        assertEquals(0, serviceReschedules)

        // 3. When promotion actually succeeds, worker exits success without fallback refresh.
        failPromotion = false
        val successResult = runKeepAliveRetry(
            attempt = 1,
            awaitReady = { true },
            shouldKeepAliveRunning = { true },
            retryKeepAlive = {
                keepAliveController.startAndAwaitForeground(
                    keepAliveEnabled = true,
                    paired = true,
                    scope = "scope-a",
                    timeoutMillis = 500L,
                    ownedByRetryWorker = true,
                )
            },
            fallbackRefresh = { fallbackCalls++ },
        )
        assertEquals(androidx.work.ListenableWorker.Result.success(), successResult)
        assertTrue(keepAliveController.running.value)
        assertEquals(2, fallbackCalls)

        // 4. If start request succeeds but service never promotes before timeout -> retry.
        val hangingController = KeepAliveController(
            context = app,
            starter = { _, _ -> },
            stopper = { _, _ -> },
        )
        val timedOutResult = runKeepAliveRetry(
            attempt = 0,
            awaitReady = { true },
            shouldKeepAliveRunning = { true },
            retryKeepAlive = {
                hangingController.startAndAwaitForeground(
                    keepAliveEnabled = true,
                    paired = true,
                    scope = "scope-a",
                    timeoutMillis = 50L,
                    ownedByRetryWorker = true,
                )
            },
            fallbackRefresh = { fallbackCalls++ },
        )
        assertEquals(androidx.work.ListenableWorker.Result.retry(), timedOutResult)
        assertEquals(3, fallbackCalls)
    }

    /** R2 P1-2: Late destroy and late foreground-enter callbacks from an old pairing must not corrupt a new start. */
    @Test
    fun lateDestroyAndLateEnterFromOldPairingDoNotCorruptNewStart() = kotlinx.coroutines.runBlocking {
        val capturedIntents = mutableListOf<android.content.Intent>()
        lateinit var keepAliveController: KeepAliveController
        var unexpectedDestroys = 0

        val binding = FakeBinding(
            notificationProvider = ::barNotification,
            readyDeferred = CompletableDeferred(Unit),
            keepRunning = true,
            onStartFailedOverride = { token -> keepAliveController.onForegroundStartFailed(token) },
            onForegroundChangedOverride = { running, token ->
                if (running) keepAliveController.onForegroundEntered(token) else keepAliveController.onForegroundStopped(token)
            },
            isCurrentAttemptOverride = { token -> keepAliveController.isCurrentAttempt(token) },
            canAcceptAttemptOverride = { token -> keepAliveController.canAcceptAttempt(token) },
        )
        keepAliveController = KeepAliveController(
            context = app,
            starter = { _, intent -> capturedIntents += android.content.Intent(intent) },
            stopper = { _, _ -> },
        )

        // 1. Start pairing A and promote service A to foreground.
        assertTrue(keepAliveController.sync(keepAliveEnabled = true, paired = true, scope = "scope-a"))
        val serviceControllerA = Robolectric.buildService(SyncKeepAliveService::class.java)
        val serviceA = serviceControllerA.get()
        serviceA.bindingOverride = binding
        serviceA.onUnexpectedDestroy = { unexpectedDestroys++ }
        serviceControllerA.create()
        serviceA.onStartCommand(capturedIntents[0], 0, 1)
        assertTrue(keepAliveController.running.value)

        // 2. Stop pairing A (before Android delivers serviceA.onDestroy).
        assertFalse(keepAliveController.sync(keepAliveEnabled = true, paired = false, scope = null))
        assertFalse(keepAliveController.running.value)

        // 3. Start pairing B and await foreground promotion.
        val startB = async(kotlinx.coroutines.Dispatchers.Default) {
            keepAliveController.startAndAwaitForeground(
                keepAliveEnabled = true,
                paired = true,
                scope = "scope-b",
                timeoutMillis = 2_000L,
                ownedByRetryWorker = true,
            )
        }
        kotlinx.coroutines.withTimeout(1_000L) {
            while (capturedIntents.size < 2) kotlinx.coroutines.delay(10)
        }

        // 4. Late onDestroy from old service A fires while pairing B is awaiting promotion.
        serviceControllerA.destroy()

        // 5. Service B now promotes to foreground with its own intent.
        val serviceControllerB = Robolectric.buildService(SyncKeepAliveService::class.java)
        val serviceB = serviceControllerB.get()
        serviceB.bindingOverride = binding
        serviceControllerB.create()
        serviceB.onStartCommand(capturedIntents[1], 0, 2)

        assertTrue("old service destruction must not finish the new start", startB.await())
        assertTrue(keepAliveController.running.value)
        assertEquals("superseded service destruction must not trigger unexpected-destroy retry", 0, unexpectedDestroys)

        // 6. Late onStartCommand from old pairing A while pairing C awaits promotion must not
        //    prematurely complete C's start when C itself never promotes.
        assertFalse(keepAliveController.sync(keepAliveEnabled = true, paired = false, scope = null))
        val startC = async(kotlinx.coroutines.Dispatchers.Default) {
            keepAliveController.startAndAwaitForeground(
                keepAliveEnabled = true,
                paired = true,
                scope = "scope-c",
                timeoutMillis = 120L,
                ownedByRetryWorker = true,
            )
        }
        kotlinx.coroutines.withTimeout(1_000L) {
            while (capturedIntents.size < 3) kotlinx.coroutines.delay(10)
        }
        val staleServiceA = Robolectric.buildService(SyncKeepAliveService::class.java).get().apply {
            bindingOverride = binding
        }
        staleServiceA.onStartCommand(capturedIntents[0], 0, 3)

        assertFalse("stale foreground entry from old pairing must not satisfy new start", startC.await())
        assertFalse(keepAliveController.running.value)

        // 7. Sticky OS recreation (null intent) still promotes cleanly when no explicit start is active.
        val stickyService = Robolectric.buildService(SyncKeepAliveService::class.java).get().apply {
            bindingOverride = binding
        }
        stickyService.onStartCommand(null, 0, 4)
        assertTrue("sticky OS recreation with null intent must enter foreground", keepAliveController.running.value)
    }
}
