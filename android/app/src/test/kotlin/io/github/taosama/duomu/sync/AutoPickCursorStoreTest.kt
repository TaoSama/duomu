package io.github.taosama.duomu.sync

import android.app.Application
import io.github.taosama.duomu.data.AutoPickCursorState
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
class AutoPickCursorStoreTest {

    private val app get() = RuntimeEnvironment.getApplication()

    @Test
    fun persistsCursorAndSeenIdsPerScopeAcrossInstances() {
        val store1 = AutoPickCursorStore(app)
        assertEquals(AutoPickCursorState(), store1.load("hub-a"))

        store1.save(
            "hub-a",
            AutoPickCursorState(initialized = true, cursor = 42L, seen = listOf("e1", "e2")),
        )
        // A different Hub scope is isolated.
        assertEquals(AutoPickCursorState(), store1.load("hub-b"))

        val store2 = AutoPickCursorStore(app)
        val restored = store2.load("hub-a")
        assertTrue(restored.initialized)
        assertEquals(42L, restored.cursor)
        assertEquals(listOf("e1", "e2"), restored.seen)
    }

    @Test
    fun clearRemovesAllScopes() {
        val store = AutoPickCursorStore(app)
        store.save("a", AutoPickCursorState(initialized = true, cursor = 1L))
        store.save("b", AutoPickCursorState(initialized = true, cursor = 2L))
        store.clear()
        assertFalse(store.load("a").initialized)
        assertFalse(store.load("b").initialized)
    }

    @Test
    fun corruptJsonFallsBackToUninitialized() {
        app.getSharedPreferences("collie_auto_pick", android.content.Context.MODE_PRIVATE)
            .edit().putString("cursor:broken", "{not-json").apply()
        val restored = AutoPickCursorStore(app).load("broken")
        assertFalse(restored.initialized)
        assertEquals(null, restored.cursor)
    }
}
