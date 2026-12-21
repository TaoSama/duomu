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
}
