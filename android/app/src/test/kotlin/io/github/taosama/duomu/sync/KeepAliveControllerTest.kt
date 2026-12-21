package io.github.taosama.duomu.sync

import android.app.Application
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class KeepAliveControllerTest {

    private val context get() = RuntimeEnvironment.getApplication()

    @Test
    fun backgroundStartRejectionKeepsRunningFalseUntilForegroundRetrySucceeds() {
        var rejectStarts = true
        var startAttempts = 0
        val controller = KeepAliveController(
            context = context,
            starter = { _, _ ->
                startAttempts++
                if (rejectStarts) throw IllegalStateException("ForegroundServiceStartNotAllowed")
            },
            stopper = { _, _ -> },
        )

        // Background WorkManager cold start rejected by OS.
        assertFalse(controller.sync(keepAliveEnabled = true, paired = true))
        assertFalse(controller.running.value)
        assertEquals(1, startAttempts)

        // App returns to foreground and retries; service reports entering foreground.
        rejectStarts = false
        assertTrue(controller.sync(keepAliveEnabled = true, paired = true))
        assertEquals(2, startAttempts)
        assertFalse("running flips true only after startForeground succeeds", controller.running.value)

        controller.onForegroundEntered()
        assertTrue(controller.running.value)

        // Subsequent idempotent sync while already running does not spam startForegroundService.
        assertTrue(controller.sync(keepAliveEnabled = true, paired = true))
        assertEquals(2, startAttempts)
    }

    @Test
    fun disablingKeepAliveOrUnpairingStopsServiceAndResetsRunningState() {
        var starts = 0
        var stops = 0
        val controller = KeepAliveController(
            context = context,
            starter = { _, _ -> starts++ },
            stopper = { _, _ -> stops++ },
        )

        controller.sync(keepAliveEnabled = true, paired = true)
        controller.onForegroundEntered()
        assertTrue(controller.running.value)
        assertEquals(1, starts)

        // Toggle off stops service and resets running; re-enabling restarts cleanly.
        assertFalse(controller.sync(keepAliveEnabled = false, paired = true))
        assertFalse(controller.running.value)
        assertEquals(1, stops)

        assertTrue(controller.sync(keepAliveEnabled = true, paired = true))
        controller.onForegroundEntered()
        assertTrue(controller.running.value)
        assertEquals(2, starts)

        // Unpair stops service and resets running.
        assertFalse(controller.sync(keepAliveEnabled = true, paired = false))
        assertFalse(controller.running.value)
        assertEquals(2, stops)
    }

    @Test
    fun backgroundStartRejectionSchedulesSelfHealUnlessSuppressedForRetryWorker() {
        var rejectedCallbacks = 0
        val controller = KeepAliveController(
            context = context,
            starter = { _, _ -> throw IllegalStateException("ForegroundServiceStartNotAllowed") },
            stopper = { _, _ -> },
            onStartRejected = { rejectedCallbacks++ },
        )

        assertFalse(controller.sync(keepAliveEnabled = true, paired = true, scheduleOnFailure = true))
        assertEquals(1, rejectedCallbacks)

        // Retry worker suppresses re-scheduling because WorkManager owns its own retry backoff.
        assertFalse(controller.sync(keepAliveEnabled = true, paired = true, scheduleOnFailure = false))
        assertEquals(1, rejectedCallbacks)
    }

    @Test
    fun concurrentStartRequestsAreSingleFlightedUntilPromotionOrStop() {
        var startAttempts = 0
        val controller = KeepAliveController(
            context = context,
            starter = { _, _ -> startAttempts++ },
            stopper = { _, _ -> },
        )

        // First call requests service start; second concurrent call before onForegroundEntered
        // must join the in-flight start instead of firing a duplicate startForegroundService.
        assertTrue(controller.sync(keepAliveEnabled = true, paired = true))
        assertTrue(controller.sync(keepAliveEnabled = true, paired = true))
        assertEquals(1, startAttempts)

        // Once foreground promotion is reported, state becomes running.
        controller.onForegroundEntered()
        assertTrue(controller.running.value)
        assertTrue(controller.sync(keepAliveEnabled = true, paired = true))
        assertEquals(1, startAttempts)
    }
}
