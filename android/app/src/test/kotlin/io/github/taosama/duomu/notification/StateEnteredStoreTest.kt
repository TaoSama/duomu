package io.github.taosama.duomu.notification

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
class StateEnteredStoreTest {

    private val app get() = RuntimeEnvironment.getApplication()
    private val scope = "s".repeat(64)
    private val t0 = Instant.parse("2026-12-06T03:50:00Z")

    @Test
    fun persistsEnteredAtAcrossRestartsAndEnforces15MinuteExclusiveWindow() {
        val store1 = StateEnteredStore(app)
        val first = store1.sync(scope, setOf("anomaly:task:tasks/a.md"), t0)
        assertEquals(t0, first["anomaly:task:tasks/a.md"])

        // Simulated process restart 10 minutes later: enteredAt must NOT reset.
        val store2 = StateEnteredStore(app)
        val at10m = t0.plus(Duration.ofMinutes(10))
        val second = store2.sync(scope, setOf("anomaly:task:tasks/a.md"), at10m)
        val entered = requireNotNull(second["anomaly:task:tasks/a.md"])
        assertEquals(t0, entered)
        assertTrue(StateEnteredStore.isExclusive(entered, at10m, latestTaskUpdatedAt = at10m))
        assertEquals(t0.plus(Duration.ofMinutes(15)), StateEnteredStore.nextTransitionAt(entered, at10m))

        // After 15m with NO newer task progress after deadline, anomaly remains exclusive.
        val at16m = t0.plus(Duration.ofMinutes(16))
        assertTrue(StateEnteredStore.isExclusive(entered, at16m, latestTaskUpdatedAt = at10m))
        assertNull(StateEnteredStore.nextTransitionAt(entered, at16m))

        // After 15m WITH newer task progress after deadline, anomaly demotes to subtitle.
        assertFalse(StateEnteredStore.isExclusive(entered, at16m, latestTaskUpdatedAt = at16m))
    }

    @Test
    fun removesResolvedKeysAndIsolatesScopes() {
        val store = StateEnteredStore(app)
        store.sync(scope, setOf("anomaly:task:tasks/a.md"), t0)
        val cleared = store.sync(scope, emptySet(), t0.plusSeconds(60))
        assertTrue(cleared.isEmpty())

        val otherScope = "b".repeat(64)
        val other = store.sync(otherScope, setOf("anomaly:task:tasks/a.md"), t0.plusSeconds(120))
        assertEquals(t0.plusSeconds(120), other["anomaly:task:tasks/a.md"])
    }
}
