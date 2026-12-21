package io.github.taosama.duomu.sync

import android.app.Application
import android.app.Notification
import android.app.Service
import android.content.Intent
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
import java.util.Collections
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class KeepAliveAttemptTokenTest {

    private val app get() = RuntimeEnvironment.getApplication()

    private fun barNotification(): Notification =
        KeepAliveNotificationViews.build(app, NotificationCounts(CompanionStatusCounts(0, 0, 1, 0, 1, 1)))

    private class ControllerBackedBinding(
        private val controller: KeepAliveController,
        private val notificationProvider: () -> Notification,
        private val readyDeferred: CompletableDeferred<Unit> = CompletableDeferred(),
        var keepRunning: Boolean = true,
    ) : KeepAliveRuntimeBinding {
        override val isReady: Boolean get() = readyDeferred.isCompleted
        override suspend fun awaitReady() = readyDeferred.await()
        override fun shouldKeepAliveRunning(): Boolean = keepRunning
        override fun keepAliveNotification(): Notification = notificationProvider()
        override fun onKeepAliveForegroundChanged(running: Boolean, attemptToken: Long?) {
            if (running) controller.onForegroundEntered(attemptToken) else controller.onForegroundStopped(attemptToken)
        }

        override fun onKeepAliveStartFailed(attemptToken: Long?): Boolean =
            controller.onForegroundStartFailed(attemptToken)

        override fun isCurrentKeepAliveAttempt(attemptToken: Long): Boolean =
            controller.isCurrentAttempt(attemptToken)

        override fun canAcceptKeepAliveAttempt(attemptToken: Long): Boolean =
            controller.canAcceptAttempt(attemptToken)
    }

    /** R3 P1-1: Cold sticky recreation whose foreground promotion throws must still schedule WorkManager self-heal. */
    @Test
    fun coldStickyPromotionFailureSchedulesSelfHeal() {
        val controller = KeepAliveController(
            context = app,
            starter = { _, _ -> },
            stopper = { _, _ -> },
        )
        val binding = ControllerBackedBinding(
            controller = controller,
            notificationProvider = { throw SecurityException("simulated cold sticky startForeground rejection") },
            readyDeferred = CompletableDeferred(),
            keepRunning = true,
        )
        val serviceController = Robolectric.buildService(SyncKeepAliveService::class.java)
        val service = serviceController.get()
        var retrySchedules = 0
        service.bindingOverride = binding
        service.onStartFailed = { retrySchedules++ }
        serviceController.create()

        val mode = service.onStartCommand(null, 0, 1)

        assertEquals(Service.START_NOT_STICKY, mode)
        assertTrue(Shadows.shadowOf(service).isStoppedBySelf)
        assertFalse(controller.running.value)
        assertEquals("cold sticky promotion failure must schedule self-heal retry", 1, retrySchedules)
    }

    /**
     * R3 P1-2: A late Intent from superseded pairing A delivered to the SAME already-promoted
     * service instance for pairing B must not overwrite B's ownership token, stop B, or swallow B's
     * eventual unexpected destroy.
     */
    @Test
    fun lateOldIntentMustNotReplacePromotedServiceOwner() {
        val deliveredIntents = Collections.synchronizedList(mutableListOf<Intent>())
        val aEnteredStarter = CountDownLatch(1)
        val releaseA = CountDownLatch(1)
        val aFinished = CountDownLatch(1)

        val controller = KeepAliveController(
            context = app,
            starter = { _, intent ->
                val copy = Intent(intent)
                val token = copy.getLongExtra(EXTRA_KEEPALIVE_ATTEMPT_TOKEN, NO_KEEPALIVE_ATTEMPT_TOKEN)
                if (token == 1L) {
                    aEnteredStarter.countDown()
                    assertTrue(releaseA.await(5, TimeUnit.SECONDS))
                }
                deliveredIntents += copy
            },
            stopper = { _, _ -> },
        )

        // Start pairing A on a background thread and pause it right before its Intent reaches Android.
        val threadA = Thread {
            try {
                controller.sync(keepAliveEnabled = true, paired = true, scope = "scope-a")
            } finally {
                aFinished.countDown()
            }
        }
        threadA.start()
        assertTrue(aEnteredStarter.await(5, TimeUnit.SECONDS))

        // Cancel pairing A and start pairing B so B reaches Android first.
        assertFalse(controller.sync(keepAliveEnabled = true, paired = false, scope = null))
        assertTrue(controller.sync(keepAliveEnabled = true, paired = true, scope = "scope-b"))

        // Now release A's delayed start call so the delivered order is strictly [B, A].
        releaseA.countDown()
        assertTrue(aFinished.await(5, TimeUnit.SECONDS))
        assertEquals(2, deliveredIntents.size)
        val tokenFirst = deliveredIntents[0].getLongExtra(EXTRA_KEEPALIVE_ATTEMPT_TOKEN, NO_KEEPALIVE_ATTEMPT_TOKEN)
        val tokenSecond = deliveredIntents[1].getLongExtra(EXTRA_KEEPALIVE_ATTEMPT_TOKEN, NO_KEEPALIVE_ATTEMPT_TOKEN)
        assertEquals(2L, tokenFirst)
        assertEquals(1L, tokenSecond)

        var failNotification = false
        val binding = ControllerBackedBinding(
            controller = controller,
            notificationProvider = {
                if (failNotification) throw SecurityException("late stale intent must not enter failure path")
                barNotification()
            },
            readyDeferred = CompletableDeferred(Unit),
            keepRunning = true,
        )
        val serviceController = Robolectric.buildService(SyncKeepAliveService::class.java)
        val service = serviceController.get()
        var unexpectedDestroys = 0
        var startFailures = 0
        service.bindingOverride = binding
        service.onUnexpectedDestroy = { unexpectedDestroys++ }
        service.onStartFailed = { startFailures++ }
        serviceController.create()

        // Deliver B first (promotes instance as B), then deliver late A to the SAME service instance.
        assertEquals(Service.START_STICKY, service.onStartCommand(deliveredIntents[0], 0, 1))
        assertTrue(controller.running.value)

        failNotification = true
        assertEquals(Service.START_STICKY, service.onStartCommand(deliveredIntents[1], 0, 2))
        assertFalse("stale intent must not stop the promoted service instance", Shadows.shadowOf(service).isStoppedBySelf)
        assertTrue("promoted B must remain running after stale intent A", controller.running.value)
        assertEquals("stale intent must not trigger start-failure retry", 0, startFailures)

        // When the promoted service instance is later destroyed unexpectedly, B must drop to
        // running=false and schedule exactly one self-heal retry.
        serviceController.destroy()
        assertFalse("unexpected destroy of promoted B must flip running to false", controller.running.value)
        assertEquals("unexpected destroy of promoted B must schedule self-heal", 1, unexpectedDestroys)
    }

    /** Contested sticky null-intent failure while an explicit start is pending must be ignored. */
    @Test
    fun staleNullIntentFailureWhileExplicitStartIsPendingDoesNotInterfere() {
        val controller = KeepAliveController(
            context = app,
            starter = { _, _ -> },
            stopper = { _, _ -> },
        )
        assertTrue(controller.sync(keepAliveEnabled = true, paired = true, scope = "scope-a"))
        val binding = ControllerBackedBinding(
            controller = controller,
            notificationProvider = { throw SecurityException("simulated sticky failure") },
            readyDeferred = CompletableDeferred(Unit),
            keepRunning = true,
        )
        val serviceController = Robolectric.buildService(SyncKeepAliveService::class.java)
        val service = serviceController.get()
        var retrySchedules = 0
        service.bindingOverride = binding
        service.onStartFailed = { retrySchedules++ }
        serviceController.create()

        assertEquals(Service.START_NOT_STICKY, service.onStartCommand(null, 0, 1))
        assertEquals("stale null intent must not schedule duplicate retry while explicit start is pending", 0, retrySchedules)
        assertTrue("explicit start token=1 must remain valid and undisturbed", controller.isCurrentAttempt(1L))
    }

    /**
     * R4 P1-1: Cold sticky command A (0L) passes eligibility while the controller is idle, then
     * explicit start B (1L) is enqueued on a background thread before A's foreground promotion
     * throws. Failure cleanup must stop only A's own startId so Android does not cancel queued B.
     */
    @Test
    fun coldStickyFailureStopsOnlyOwnStartIdWhenExplicitStartQueuesDuringPromotion() {
        val queuedIntents = Collections.synchronizedList(mutableListOf<Intent>())
        val aEnteredPromotion = CountDownLatch(1)
        val bQueued = CountDownLatch(1)
        val bFinished = CountDownLatch(1)

        val controller = KeepAliveController(
            context = app,
            starter = { _, intent ->
                queuedIntents += Intent(intent)
                bQueued.countDown()
            },
            stopper = { _, _ -> },
        )

        val threadB = Thread {
            try {
                assertTrue(aEnteredPromotion.await(5, TimeUnit.SECONDS))
                assertTrue(controller.sync(keepAliveEnabled = true, paired = true, scope = "scope-b"))
            } finally {
                bFinished.countDown()
            }
        }
        threadB.start()

        var failColdSticky = true
        val binding = ControllerBackedBinding(
            controller = controller,
            notificationProvider = {
                if (failColdSticky) {
                    aEnteredPromotion.countDown()
                    assertTrue(bQueued.await(5, TimeUnit.SECONDS))
                    throw SecurityException("simulated cold sticky startForeground rejection after B queued")
                }
                barNotification()
            },
            readyDeferred = CompletableDeferred(Unit),
            keepRunning = true,
        )
        val serviceController = Robolectric.buildService(SyncKeepAliveService::class.java)
        val service = serviceController.get()
        var retrySchedules = 0
        service.bindingOverride = binding
        service.onStartFailed = { retrySchedules++ }
        serviceController.create()

        val mode = service.onStartCommand(null, 0, 41)
        assertTrue(bFinished.await(5, TimeUnit.SECONDS))

        val shadow = Shadows.shadowOf(service)
        assertEquals(Service.START_NOT_STICKY, mode)
        assertTrue(shadow.isStoppedBySelf)
        assertEquals(
            "stale cold sticky failure must stop only its own startId so queued B is not cancelled",
            41,
            shadow.stopSelfId,
        )
        assertEquals("superseded cold sticky failure must not schedule retry", 0, retrySchedules)
        assertEquals(1, queuedIntents.size)
        val tokenB = queuedIntents[0].getLongExtra(EXTRA_KEEPALIVE_ATTEMPT_TOKEN, NO_KEEPALIVE_ATTEMPT_TOKEN)
        assertEquals(1L, tokenB)
        assertTrue("explicit start B must remain current in controller", controller.isCurrentAttempt(tokenB))
        assertFalse(controller.running.value)

        // When Android subsequently delivers queued B (startId=42), promotion succeeds cleanly.
        failColdSticky = false
        assertEquals(Service.START_STICKY, service.onStartCommand(queuedIntents[0], 0, 42))
        assertTrue("queued explicit start B must promote cleanly", controller.running.value)
    }

    /** Stopping after ready-check sees disabled/unpaired must also pass startId, not bare stopSelf(). */
    @Test
    fun readyDisabledStopPassesOwnStartId() {
        val controller = KeepAliveController(
            context = app,
            starter = { _, _ -> },
            stopper = { _, _ -> },
        )
        val binding = ControllerBackedBinding(
            controller = controller,
            notificationProvider = ::barNotification,
            readyDeferred = CompletableDeferred(Unit),
            keepRunning = false,
        )
        val serviceController = Robolectric.buildService(SyncKeepAliveService::class.java)
        val service = serviceController.get()
        service.bindingOverride = binding
        serviceController.create()

        val mode = service.onStartCommand(null, 0, 53)
        val shadow = Shadows.shadowOf(service)
        assertEquals(Service.START_NOT_STICKY, mode)
        assertTrue(shadow.isStoppedBySelf)
        assertEquals("stopSelfAndClear must stop only its own startId", 53, shadow.stopSelfId)
    }
}
