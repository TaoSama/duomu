package io.github.taosama.duomu.sync

import android.app.Application
import android.content.Context
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.asCoroutineDispatcher
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowNetwork
import org.robolectric.shadows.ShadowNetworkCapabilities

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class ForegroundSyncTest {

    @Test
    fun sequentialReducerPreventsInitialOfflineFromOverwritingAvailableAndIgnoresStaleNetworks() {
        val net1 = ShadowNetwork.newInstance(101)
        val net2 = ShadowNetwork.newInstance(102)

        // InitialOffline arriving before Available keeps offline until Available fires.
        var state = reduceNetworkState(null, NetworkEvent.InitialOffline)
        assertNull(state)
        state = reduceNetworkState(state, NetworkEvent.Available(net1))
        assertEquals(ActiveNetwork(net1, validated = false, blocked = false), state)

        // InitialOffline arriving AFTER Available must never overwrite the active network.
        state = reduceNetworkState(state, NetworkEvent.InitialOffline)
        assertEquals(ActiveNetwork(net1, validated = false, blocked = false), state)

        // Validation and unblock transitions update the active network.
        state = reduceNetworkState(state, NetworkEvent.CapabilitiesChanged(net1, validated = true))
        assertEquals(ActiveNetwork(net1, validated = true, blocked = false), state)
        state = reduceNetworkState(state, NetworkEvent.BlockedChanged(net1, blocked = true))
        assertEquals(ActiveNetwork(net1, validated = true, blocked = true), state)
        state = reduceNetworkState(state, NetworkEvent.BlockedChanged(net1, blocked = false))
        assertEquals(ActiveNetwork(net1, validated = true, blocked = false), state)

        // Switching to net2 ignores late Lost / Capabilities / Blocked events from stale net1.
        state = reduceNetworkState(state, NetworkEvent.Available(net2))
        assertEquals(ActiveNetwork(net2, validated = false, blocked = false), state)
        state = reduceNetworkState(state, NetworkEvent.Lost(net1))
        state = reduceNetworkState(state, NetworkEvent.CapabilitiesChanged(net1, validated = true))
        state = reduceNetworkState(state, NetworkEvent.BlockedChanged(net1, blocked = true))
        assertEquals(ActiveNetwork(net2, validated = false, blocked = false), state)

        // Losing net2 clears state and ignores subsequent net2 capability events.
        state = reduceNetworkState(state, NetworkEvent.Lost(net2))
        assertNull(state)
        state = reduceNetworkState(state, NetworkEvent.CapabilitiesChanged(net2, validated = true))
        assertNull(state)
    }

    @Test
    fun defaultNetworkStreamsCallbacksSequentiallyAndUnregistersOnCancel() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        val cm = app.getSystemService(Context.CONNECTIVITY_SERVICE) as ConnectivityManager
        val shadowCm = Shadows.shadowOf(cm)
        shadowCm.clearAllNetworks()
        val net1 = ShadowNetwork.newInstance(201)
        val validatedCaps = ShadowNetworkCapabilities.newInstance().also { caps ->
            Shadows.shadowOf(caps).addCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)
        }

        val collected = mutableListOf<ActiveNetwork?>()
        val job = launch(Dispatchers.Unconfined) {
            defaultNetwork(app).toList(collected)
        }

        assertEquals(1, shadowCm.networkCallbacks.size)
        val callback = shadowCm.networkCallbacks.single()
        callback.onAvailable(net1)
        callback.onCapabilitiesChanged(net1, validatedCaps)
        callback.onLost(net1)

        job.cancel()
        job.join()

        assertTrue("callback must unregister on flow cancel", shadowCm.networkCallbacks.isEmpty())
        assertEquals(
            listOf(
                null,
                ActiveNetwork(net1, validated = false, blocked = false),
                ActiveNetwork(net1, validated = true, blocked = false),
                null,
            ),
            collected,
        )
    }

    @Test
    fun defaultNetworkStartsWithActiveNetworkWithoutNullFlash() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        val cm = app.getSystemService(Context.CONNECTIVITY_SERVICE) as ConnectivityManager
        val shadowCm = Shadows.shadowOf(cm)
        val initial = requireNotNull(cm.activeNetwork)
        val validatedCaps = ShadowNetworkCapabilities.newInstance().also { caps ->
            Shadows.shadowOf(caps).addCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)
        }

        val collected = mutableListOf<ActiveNetwork?>()
        val job = launch(Dispatchers.Unconfined) {
            defaultNetwork(app).toList(collected)
        }

        val callback = shadowCm.networkCallbacks.single()
        callback.onAvailable(initial)
        callback.onCapabilitiesChanged(initial, validatedCaps)
        callback.onLost(initial)

        job.cancel()
        job.join()

        assertEquals(
            listOf(
                ActiveNetwork(initial, validated = false, blocked = false),
                ActiveNetwork(initial, validated = true, blocked = false),
                null,
            ),
            collected,
        )
    }

    @Test
    fun readSyncQueueRecoversAfterCancelBeforeStartAndTracksSuccessorJob() {
        // Part 1: exact cancel-before-dispatch race (ccx r4 P1-1).
        val executor = Executors.newSingleThreadExecutor()
        val dispatcher = executor.asCoroutineDispatcher()
        val scope = CoroutineScope(SupervisorJob() + dispatcher)
        try {
            val dispatcherBusy = CountDownLatch(1)
            val releaseDispatcher = CountDownLatch(1)
            val secondRunDone = CountDownLatch(1)
            val runs = AtomicInteger(0)

            executor.execute {
                dispatcherBusy.countDown()
                releaseDispatcher.await(5, TimeUnit.SECONDS)
            }
            assertTrue(dispatcherBusy.await(5, TimeUnit.SECONDS))

            val queue = ReadSyncQueue(scope) {
                runs.incrementAndGet()
                secondRunDone.countDown()
            }
            // Queue a sync while the dispatcher thread is blocked, then cancel before it starts.
            queue.request()
            queue.cancel()
            releaseDispatcher.countDown()

            // A subsequent request must NOT be deadlocked.
            queue.request()
            assertTrue("subsequent requestSync must execute after cancel-before-start", secondRunDone.await(5, TimeUnit.SECONDS))
            assertEquals(1, runs.get())
        } finally {
            scope.cancel()
            executor.shutdownNow()
        }

        // Part 2: eager completion re-requesting a successor job must remain cancellable.
        val unconfinedScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        try {
            val secondCancelled = CompletableDeferred<Unit>()
            val secondStarted = CompletableDeferred<Unit>()
            var call = 0
            lateinit var queue: ReadSyncQueue
            queue = ReadSyncQueue(unconfinedScope) {
                if (++call == 1) {
                    queue.request()
                } else {
                    secondStarted.complete(Unit)
                    try {
                        CompletableDeferred<Unit>().await()
                    } finally {
                        secondCancelled.complete(Unit)
                    }
                }
            }
            queue.request()
            assertTrue(secondStarted.isCompleted)
            queue.cancel()
            assertTrue("cancel must reach the successor job", secondCancelled.isCompleted)
        } finally {
            unconfinedScope.cancel()
        }
    }
}
