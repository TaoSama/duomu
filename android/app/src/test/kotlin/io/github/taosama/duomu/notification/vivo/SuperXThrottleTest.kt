package io.github.taosama.duomu.notification.vivo

import android.app.Application
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import java.time.Duration
import java.time.Instant

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class SuperXThrottleTest {

    private val app get() = RuntimeEnvironment.getApplication()
    private val scope = "v".repeat(64)
    private var now = Instant.parse("2026-12-06T04:00:00Z")

    @Test
    fun enforces10SecondThrottleWindowAndSchedulesFlushAtWindowEnd() {
        val throttle = SuperXThrottle(app) { now }
        assertEquals(SuperXThrottleDecision.POST_NOW, throttle.evaluate(scope, now = now))
        throttle.recordPosted(scope, now)

        // 4 seconds later: inside 10s window -> throttled, next flush scheduled at t0 + 10s.
        val t4 = now.plusSeconds(4)
        assertEquals(SuperXThrottleDecision.THROTTLED, throttle.evaluate(scope, now = t4))
        assertEquals(now.plusSeconds(10), throttle.nextScheduledAt(scope, t4))

        // At t0 + 10s: allowed to post again.
        val t10 = now.plusSeconds(10)
        assertEquals(SuperXThrottleDecision.POST_NOW, throttle.evaluate(scope, now = t10))
        throttle.recordPosted(scope, t10)
    }

    @Test
    fun handsOffAt7h55mAndSurvivesReconnectAndProcessRestartUntilRealBoundary() {
        val throttle1 = SuperXThrottle(app) { now }
        assertEquals(SuperXThrottleDecision.POST_NOW, throttle1.evaluate(scope, now = now))
        throttle1.recordPosted(scope, now)

        // Offline / reconnect transient withdraw MUST NOT reset the 8h ceiling.
        now = now.plus(Duration.ofHours(4))
        throttle1.onTransientWithdraw()

        // Simulated process restart with a fresh SuperXThrottle instance.
        val throttle2 = SuperXThrottle(app) { now }
        assertFalse(throttle2.isExpired(scope))
        assertEquals(SuperXThrottleDecision.POST_NOW, throttle2.evaluate(scope, now = now))

        // Advance to 7h 55m from original start -> proactive handoff to id=2.
        now = Instant.parse("2026-12-06T04:00:00Z").plus(SUPERX_MAX_SESSION_DURATION)
        assertEquals(SuperXThrottleDecision.HANDOFF_EXPIRED, throttle2.evaluate(scope, now = now))
        assertTrue(throttle2.isExpired(scope))
        assertNull(throttle2.nextScheduledAt(scope, now))

        // Another restart + transient reconnect still cannot bypass the expired ceiling.
        throttle2.onTransientWithdraw()
        val throttle3 = SuperXThrottle(app) { now.plusSeconds(30) }
        assertEquals(
            SuperXThrottleDecision.HANDOFF_EXPIRED,
            throttle3.evaluate(scope, isNewActivityBoundary = false, now = now.plusSeconds(30)),
        )

        // Legitimate new activity boundary (e.g. new decision / anomaly or idle boundary) resets.
        assertEquals(
            SuperXThrottleDecision.POST_NOW,
            throttle3.evaluate(scope, isNewActivityBoundary = true, now = now.plusSeconds(60)),
        )
        assertFalse(throttle3.isExpired(scope))

        // Idle boundary also clears the session cleanly.
        throttle3.onIdleBoundary()
        assertFalse(throttle3.isExpired(scope))
    }

    @Test
    fun debugForceExpirePersistsAndHandsOffImmediately() {
        val throttle = SuperXThrottle(app) { now }
        assertEquals(SuperXThrottleDecision.POST_NOW, throttle.evaluate(scope, now = now))
        throttle.recordPosted(scope, now)

        SuperXThrottle(app) { now }.forceExpire()
        assertEquals(
            SuperXThrottleDecision.HANDOFF_EXPIRED,
            throttle.evaluate(scope, isNewActivityBoundary = false, now = now.plusSeconds(20)),
        )
    }
}
