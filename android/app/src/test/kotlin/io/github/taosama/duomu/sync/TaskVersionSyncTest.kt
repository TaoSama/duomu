package io.github.taosama.duomu.sync

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Test

@OptIn(ExperimentalCoroutinesApi::class)
class TaskVersionSyncTest {
    private val feeds = setOf(Feed.TASKS, Feed.COMPLETED)

    @Test
    fun firstVersionRefreshesAndBurstDuringReadWaitsForCompletion() = runTest {
        val unblock = CompletableDeferred<Unit>()
        val reads = mutableListOf<String>()
        val sync = TaskVersionSync {
            reads += "start"
            unblock.await()
            reads += "finish"
            emptySet()
        }
        backgroundScope.launch { sync.run() }

        sync.onVersion("v1")
        advanceTimeBy(TASKS_VERSION_DEBOUNCE_MILLIS)
        runCurrent()
        assertEquals(listOf("start"), reads)

        sync.onVersion("v2")
        sync.onVersion("v3")
        advanceTimeBy(TASKS_VERSION_DEBOUNCE_MILLIS)
        assertEquals(listOf("start"), reads)

        unblock.complete(Unit)
        runCurrent()
        advanceTimeBy(TASKS_VERSION_DEBOUNCE_MILLIS)
        runCurrent()
        sync.onVersion("v3")
        advanceTimeBy(OVERVIEW_FALLBACK_INTERVAL_MILLIS * 2)
        assertEquals(listOf("start", "finish", "start", "finish"), reads)
    }

    @Test
    fun retriesOnlyFailedFeedThenRecoversSameVersionAtSteadyInterval() = runTest {
        val reads = mutableListOf<Set<Feed>>()
        val sync = TaskVersionSync { requested ->
            reads += requested
            if (reads.size <= 2) setOf(Feed.COMPLETED) else emptySet()
        }
        backgroundScope.launch { sync.run() }

        sync.onVersion("v1")
        advanceTimeBy(2_000)
        assertEquals(listOf(feeds, setOf(Feed.COMPLETED)), reads)
        advanceTimeBy(OVERVIEW_STEADY_INTERVAL_MILLIS)
        assertEquals(listOf(feeds, setOf(Feed.COMPLETED), feeds), reads)

        advanceTimeBy(OVERVIEW_STEADY_INTERVAL_MILLIS * 2)
        assertEquals(3, reads.size)
    }

    @Test
    fun versionlessConnectionPollsRepeatedlyEvenAfterVersionedConnection() = runTest {
        val reads = mutableListOf<Set<Feed>>()
        fun connection() = TaskVersionSync { requested -> reads.add(requested); emptySet() }

        val first = connection()
        val job = backgroundScope.launch { first.run() }
        first.onVersion("v1")
        advanceTimeBy(OVERVIEW_FALLBACK_INTERVAL_MILLIS * 2)
        assertEquals(listOf(feeds), reads)
        job.cancel()

        val legacy = connection()
        backgroundScope.launch { legacy.run() }
        advanceTimeBy(OVERVIEW_FALLBACK_INTERVAL_MILLIS * 2)
        runCurrent()
        assertEquals(listOf(feeds, feeds, feeds), reads)
    }
}
