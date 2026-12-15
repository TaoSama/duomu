package io.github.taosama.duomu.sync

import io.github.taosama.duomu.data.AutoPickCursorState
import io.github.taosama.duomu.data.AutoPickReceipt
import io.github.taosama.duomu.data.AutoPickReceiptPage
import io.github.taosama.duomu.data.HubApi
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class AutoPickReceiptSyncTest {

    private class MemoryStorage : AutoPickCursorStorage {
        val states = mutableMapOf<String, AutoPickCursorState>()
        override fun load(scope: String) = states[scope] ?: AutoPickCursorState()
        override fun save(scope: String, state: AutoPickCursorState) {
            states[scope] = state
        }
    }

    private fun receipt(id: String, cursor: Long) = AutoPickReceipt(id = id, choice = "c-$id", cursor = cursor)

    @Test
    fun firstPollInitializesCursorAndNeverToastsHistory() = runBlocking {
        val storage = MemoryStorage()
        val syncer = AutoPickReceiptSyncer(api = HubApi(), storage = storage)
        var calls = 0
        val fresh = syncer.pollWith("scope-a") { after ->
            calls++
            assertEquals(null, after)
            AutoPickReceiptPage(listOf(receipt("old", 1)), cursor = 100L, hasMore = true)
        }
        assertEquals(emptyList<AutoPickReceipt>(), fresh)
        assertEquals(1, calls)
        val saved = storage.load("scope-a")
        assertTrue(saved.initialized)
        assertEquals(100L, saved.cursor)
        assertTrue(saved.seen.contains("old"))
    }

    @Test
    fun subsequentPollsPageByCursorAndDedupeAcrossRestart() = runBlocking {
        val storage = MemoryStorage()
        storage.save(
            "s",
            AutoPickCursorState(initialized = true, cursor = 10, seen = listOf("e1")),
        )
        val syncer = AutoPickReceiptSyncer(api = HubApi(), storage = storage)
        val seenAfters = mutableListOf<Long?>()
        val fresh = syncer.pollWith("s") { after ->
            seenAfters += after
            when (after) {
                10L -> AutoPickReceiptPage(
                    listOf(receipt("e1", 10), receipt("e2", 11)),
                    cursor = 11L,
                    hasMore = true,
                )
                11L -> AutoPickReceiptPage(
                    listOf(receipt("e3", 12)),
                    cursor = 12L,
                    hasMore = false,
                )
                else -> error("unexpected after=$after")
            }
        }
        assertEquals(listOf(10L, 11L), seenAfters)
        assertEquals(listOf("e2", "e3"), fresh.map { it.id })
        assertEquals(12L, storage.load("s").cursor)

        // A new syncer (process restart) reads the persisted cursor and dedupes ids.
        val restarted = AutoPickReceiptSyncer(api = HubApi(), storage = storage)
        val again = restarted.pollWith("s") {
            AutoPickReceiptPage(listOf(receipt("e3", 12), receipt("e4", 13)), cursor = 13L, hasMore = false)
        }
        assertEquals(listOf("e4"), again.map { it.id })
    }

    @Test
    fun failedLaterPageDoesNotLoseEarlierUntoastedReceipts() = runBlocking {
        val storage = MemoryStorage()
        storage.save("s", AutoPickCursorState(initialized = true, cursor = 10))
        val syncer = AutoPickReceiptSyncer(api = HubApi(), storage = storage)
        val failure = runCatching {
            syncer.pollWith("s") { after ->
                when (after) {
                    10L -> AutoPickReceiptPage(listOf(receipt("e2", 11)), cursor = 11L, hasMore = true)
                    else -> throw java.io.IOException("offline before the next page")
                }
            }
        }.exceptionOrNull()
        assertTrue(failure is java.io.IOException)
        assertEquals(10L, storage.load("s").cursor)
        assertTrue(storage.load("s").seen.isEmpty())

        val retried = syncer.pollWith("s") { after ->
            when (after) {
                10L -> AutoPickReceiptPage(listOf(receipt("e2", 11)), cursor = 11L, hasMore = true)
                11L -> AutoPickReceiptPage(listOf(receipt("e3", 12)), cursor = 12L, hasMore = false)
                else -> error("unexpected after=$after")
            }
        }
        assertEquals(listOf("e2", "e3"), retried.map { it.id })
    }

    @Test
    fun stopsWhenCursorDoesNotAdvanceToAvoidLoop() = runBlocking {
        val storage = MemoryStorage()
        storage.save("s", AutoPickCursorState(initialized = true, cursor = 5))
        val syncer = AutoPickReceiptSyncer(api = HubApi(), storage = storage)
        var calls = 0
        val fresh = syncer.pollWith("s") {
            calls++
            AutoPickReceiptPage(listOf(receipt("e1", 6)), cursor = 5L, hasMore = true)
        }
        assertEquals(1, calls)
        assertEquals(listOf("e1"), fresh.map { it.id })
    }

    @Test
    fun capsNumberOfPagesPerPoll() = runBlocking {
        val storage = MemoryStorage()
        storage.save("s", AutoPickCursorState(initialized = true, cursor = 0))
        val syncer = AutoPickReceiptSyncer(api = HubApi(), storage = storage, maxPages = 3)
        var calls = 0
        syncer.pollWith("s") { after ->
            calls++
            AutoPickReceiptPage(emptyList(), cursor = (after ?: 0L) + 1, hasMore = true)
        }
        assertEquals(3, calls)
    }
}
