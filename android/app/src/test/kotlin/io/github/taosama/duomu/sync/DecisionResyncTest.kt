package io.github.taosama.duomu.sync

import android.Manifest
import android.app.Application
import android.app.Notification
import android.app.NotificationManager
import androidx.work.Configuration
import androidx.work.WorkManager
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.HubApi
import io.github.taosama.duomu.data.HubCredentials
import io.github.taosama.duomu.diagnostics.PhoneRom
import io.github.taosama.duomu.notification.KeepAliveNotificationViews
import io.github.taosama.duomu.notification.LiveNotifications
import io.github.taosama.duomu.notification.StateEnteredStore
import io.github.taosama.duomu.notification.vivo.SUPERX_THROTTLE_WINDOW
import io.github.taosama.duomu.notification.vivo.SuperXThrottle
import io.github.taosama.duomu.notification.vivo.VivoSuperX
import io.github.taosama.duomu.notification.vivo.VivoSuperXNotifier
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.withTimeout
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.asResponseBody
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Pipe
import okio.buffer
import org.json.JSONArray
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.time.Instant
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger

/**
 * A decision closed on another device must leave this phone even when the event stream stays
 * connected but stops delivering frames: the periodic decision re-read withdraws it.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class DecisionResyncTest {
    private val app get() = RuntimeEnvironment.getApplication()
    private val manager get() = requireNotNull(app.getSystemService(NotificationManager::class.java))

    /** What the fake Hub's REST decision snapshot currently returns. */
    @Volatile private var hubPending: List<String> = listOf("e101")
    private val superReads = AtomicInteger()
    private val streamOpens = AtomicInteger()
    private val failingSuperReads = AtomicInteger()
    @Volatile private var lastSuperEntriesParam: String? = null
    @Volatile private var lastStreamEntriesParam: String? = null
    @Volatile private var superReadHook: ((okhttp3.Call) -> Unit)? = null
    private val decisionsCreatedAt = Instant.now().minusSeconds(60)
    private val stream = Pipe(1 shl 16)
    private val streamSink = stream.sink.buffer()
    private var runtime: CompanionRuntime? = null

    @Before
    fun setUp() {
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val idle = Executor { }
        if (!WorkManager.isInitialized()) {
            WorkManager.initialize(app, Configuration.Builder().setExecutor(idle).setTaskExecutor(idle).build())
        }
    }

    @After
    fun tearDown() {
        streamSink.close()
        runtime?.appScope?.cancel()
    }

    private fun superPayload(ids: List<String>) = JSONObject().put(
        "pending",
        JSONArray(ids.mapIndexed { index, id ->
            JSONObject().put("id", id).put("summary", "决策 $id").put("options", JSONArray(listOf("继续", "取消")))
                .put("at", decisionsCreatedAt.plusSeconds(index.toLong()).toString())
        }),
    )

    private fun fakeHub() = HubApi(
        OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            val ok = Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(200).message("OK")
            when (request.url.encodedPath) {
                "/api/events" -> {
                    lastStreamEntriesParam = request.url.queryParameter("entries")
                    ok.also { streamOpens.incrementAndGet() }
                        .body(stream.source.buffer().asResponseBody("text/event-stream".toMediaType())).build()
                }
                "/api/super" -> {
                    lastSuperEntriesParam = request.url.queryParameter("entries")
                    superReadHook?.invoke(chain.call())
                    if (failingSuperReads.getAndUpdate { maxOf(0, it - 1) } > 0) {
                        ok.code(500).message("Unavailable").body("{}".toResponseBody("application/json".toMediaType())).build()
                    } else {
                        ok.body(superPayload(hubPending).also { superReads.incrementAndGet() }.toString()
                            .toResponseBody("application/json".toMediaType())).build()
                    }
                }
                else -> {
                    val body = when (request.url.encodedPath) {
                        "/api/session" -> JSONObject().put("ok", true)
                        "/api/state" -> JSONObject().put("ok", true)
                        else -> JSONObject()
                    }
                    ok.body(body.toString().toResponseBody("application/json".toMediaType())).build()
                }
            }
        }.build(),
    )

    private fun shownIds(runtime: CompanionRuntime) = runtime.state.value.dashboard.pending.map { it.id }

    private suspend fun awaitShown(runtime: CompanionRuntime, ids: List<String>) {
        withTimeout(10_000) { while (shownIds(runtime) != ids) delay(20) }
    }

    private suspend fun pairedRuntime(): Pair<CompanionRuntime, PairedSession> {
        val runtime = CompanionRuntime(app, fakeHub()).also { this.runtime = it }
        withTimeout(10_000) { runtime.awaitReady() }
        val session = PairedSession(HubCredentials("https://hub.example", "device", "token"))
        runtime.paired.value = session
        return runtime to session
    }

    @Test
    fun silentStreamStillWithdrawsADecisionClosedElsewhere() = runBlocking {
        val (runtime, session) = pairedRuntime()
        val connection = CoroutineScope(Dispatchers.IO).launch {
            runtime.stayConnected(session, resyncCadence = DecisionResyncCadence.fixed(200))
        }
        try {
            // The stream delivers A once, then stays open with no further frames.
            streamSink.writeUtf8("event: super\ndata: ${superPayload(listOf("e101"))}\n\n").flush()
            awaitShown(runtime, listOf("e101"))

            // Another device answers A; the Hub now has B and C, but the stream never says so. The
            // first re-read fails, which must not reconnect the stream.
            val readsBefore = superReads.get()
            failingSuperReads.set(1)
            hubPending = listOf("e102", "e103")
            awaitShown(runtime, listOf("e102", "e103"))
            assertTrue("the re-read, not the stream, brought the change", superReads.get() > readsBefore)
            assertEquals("0", lastStreamEntriesParam)
            assertEquals("0", lastSuperEntriesParam)
            assertEquals(0, failingSuperReads.get())
            assertEquals("a failed re-read keeps the stream", 1, streamOpens.get())
            assertTrue(connection.isActive)
        } finally {
            connection.cancel()
        }
    }

    @Test
    fun resyncedSnapshotEndsTheStaleCardInsideTheUpdateWindowAndUpdatesTheCount() = runBlocking {
        val (runtime, session) = pairedRuntime()
        runtime.applyDecisions(session, runtime.nextVersion(session), superPayload(listOf("e101")), DecisionSource.STREAM)
        val before = runtime.state.value.dashboard

        hubPending = listOf("e102", "e103")
        val resync = launch(Dispatchers.IO) { runtime.resyncDecisions(session, cadence = DecisionResyncCadence.fixed(50)) }
        awaitShown(runtime, listOf("e102", "e103"))
        resync.cancel()
        val after = runtime.state.value.dashboard

        val surface = IslandSurface(before.pendingFetchedAt!!)
        surface.render(before)
        assertEquals("决策 e101", surface.lastTitle())
        assertEquals(VivoSuperX.TEMPLATE_BUTTONS, surface.lastTemplate())

        // Still inside the 10s window: A's buttons leave at once, the replacement waits.
        surface.now = maxOf(after.pendingFetchedAt!!, surface.now.plusSeconds(1))
        val flushAt = surface.start.plus(SUPERX_THROTTLE_WINDOW)
        assertTrue(surface.now.isBefore(flushAt))
        assertEquals(flushAt, surface.render(after))
        assertEquals(VivoSuperX.OPERATION_END, surface.lastOperation())
        assertFalse(surface.superXActive())
        assertEquals(2, surface.posts.size)
        assertTrue(surface.inboxLines().orEmpty().first().startsWith("待确认 2"))

        surface.now = flushAt
        surface.render(after)
        assertTrue(surface.superXActive())
        assertEquals(VivoSuperX.OPERATION_CREATE, surface.lastOperation())
        assertEquals("决策 e103", surface.lastTitle())
        assertEquals("待确认 2", surface.lastCapsule())
    }

    private suspend fun awaitKeepAliveConnected(runtime: CompanionRuntime, session: PairedSession) {
        runtime.onKeepAliveForegroundChanged(true)
        withTimeout(10_000) {
            while (streamOpens.get() < 1 || superReads.get() < 1 || runtime.state.value.busy) delay(20)
        }
        runtime.applyDecisions(session, runtime.nextVersion(session), superPayload(hubPending), DecisionSource.STREAM)
    }

    @Test
    fun setForegroundTransitionRefreshesDecisionsWithoutInterruptingStream() = runBlocking {
        hubPending = listOf("e101")
        val (runtime, session) = pairedRuntime()
        awaitKeepAliveConnected(runtime, session)
        assertEquals(listOf("e101"), shownIds(runtime))
        val opensBefore = streamOpens.get()

        // Web dismisses e101 while the app is in background with keep-alive FGS running.
        hubPending = emptyList()
        val readsBefore = superReads.get()
        runtime.setForeground(true)
        awaitShown(runtime, emptyList())
        assertEquals(readsBefore + 1, superReads.get())
        assertEquals("0", lastSuperEntriesParam)
        assertEquals("resume refresh must not reconnect the active SSE stream", opensBefore, streamOpens.get())
        assertEquals(SyncStatus.SYNCED, runtime.state.value.status)

        // Staying visible must not trigger duplicate resume refreshes.
        val readsAfterResume = superReads.get()
        runtime.setForeground(true)
        delay(120)
        assertEquals(readsAfterResume, superReads.get())
    }

    @Test
    fun setForegroundFailureLogsSilentlyWithoutMarkingOffline() = runBlocking {
        hubPending = listOf("e101")
        val (runtime, session) = pairedRuntime()
        awaitKeepAliveConnected(runtime, session)
        assertEquals(SyncStatus.SYNCED, runtime.state.value.status)
        val opensBefore = streamOpens.get()

        failingSuperReads.set(1)
        runtime.setForeground(true)
        withTimeout(5_000) { while (failingSuperReads.get() > 0) delay(20) }
        delay(100)
        assertEquals("resume check failure must not flip status to OFFLINE", SyncStatus.SYNCED, runtime.state.value.status)
        assertEquals("resume check failure must not reconnect SSE", opensBefore, streamOpens.get())
        assertEquals(listOf("e101"), shownIds(runtime))
    }

    @Test
    fun tieredResyncCadenceReschedulesImmediatelyOnPendingAndVisibilityChanges() = runBlocking {
        val defaults = DecisionResyncCadence()
        assertEquals(3_000L, defaults.intervalMillis(visible = true, hasPending = true))
        assertEquals(8_000L, defaults.intervalMillis(visible = false, hasPending = true))
        assertEquals(25_000L, defaults.intervalMillis(visible = true, hasPending = false))
        assertEquals(25_000L, defaults.intervalMillis(visible = false, hasPending = false))

        hubPending = emptyList()
        val (runtime, session) = pairedRuntime()
        awaitKeepAliveConnected(runtime, session)
        runtime.visible.value = true
        val baselineReads = superReads.get()

        // Start in idle state (60s cadence): would never fire during this test unless rescheduled.
        val cadence = DecisionResyncCadence(
            foregroundPendingMillis = 80L,
            backgroundPendingMillis = 500L,
            idleMillis = 60_000L,
        )
        val resync = launch(Dispatchers.IO) { runtime.resyncDecisions(session, cadence) }
        try {
            delay(150)
            assertEquals("idle cadence should not poll immediately", baselineReads, superReads.get())

            // Pending appears while foreground -> must reschedule immediately to 80ms and pick up dismissal.
            hubPending = emptyList()
            runtime.applyDecisions(session, runtime.nextVersion(session), superPayload(listOf("e201")), DecisionSource.STREAM)
            assertEquals(listOf("e201"), shownIds(runtime))
            awaitShown(runtime, emptyList())
            assertTrue("rescheduled foreground cadence pulled the dismissal", superReads.get() > baselineReads)
        } finally {
            resync.cancel()
        }
    }

    @Test
    fun rapidForegroundReentryIsSingleFlightCoalescedAndCancelledOnUnpair() = runBlocking {
        hubPending = listOf("e101")
        val (runtime, session) = pairedRuntime()
        awaitKeepAliveConnected(runtime, session)

        // Hold the first foreground /api/super request in flight while rapidly toggling background/foreground.
        val firstEntered = CountDownLatch(1)
        val releaseFirst = CountDownLatch(1)
        val inFlight = AtomicInteger()
        val enteredCount = AtomicInteger()
        superReadHook = { _ ->
            val n = enteredCount.incrementAndGet()
            inFlight.incrementAndGet()
            try {
                if (n == 1) {
                    firstEntered.countDown()
                    releaseFirst.await(5, TimeUnit.SECONDS)
                }
            } finally {
                inFlight.decrementAndGet()
            }
        }

        runtime.setForeground(true)
        assertTrue(firstEntered.await(5, TimeUnit.SECONDS))
        assertEquals("first foreground request should be the only one in flight", 1, enteredCount.get())

        // Rapidly leave and re-enter foreground twice while the first read is still blocked.
        runtime.setForeground(false)
        delay(60)
        runtime.setForeground(true)
        runtime.setForeground(false)
        delay(60)
        runtime.setForeground(true)
        delay(120)
        assertEquals("concurrent foreground refreshes must not overlap", 1, enteredCount.get())

        // Releasing the first request runs at most one coalesced follow-up read and clears e101.
        hubPending = emptyList()
        releaseFirst.countDown()
        awaitShown(runtime, emptyList())
        delay(120)
        assertEquals("repeated foreground edges coalesce into at most one follow-up", 2, enteredCount.get())

        // Unpairing immediately cancels an in-flight foreground refresh instead of waiting for timeout.
        val unpairEntered = CountDownLatch(1)
        val unpairCancelled = CountDownLatch(1)
        superReadHook = { call ->
            unpairEntered.countDown()
            val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5)
            while (System.nanoTime() < deadline) {
                if (call.isCanceled()) {
                    unpairCancelled.countDown()
                    break
                }
                Thread.sleep(10)
            }
        }
        runtime.setForeground(false)
        runtime.setForeground(true)
        assertTrue(unpairEntered.await(5, TimeUnit.SECONDS))
        runtime.unpair(localOnly = true)
        assertTrue("unpairing must cancel the in-flight foreground refresh", unpairCancelled.await(3, TimeUnit.SECONDS))
        superReadHook = null
    }

    @Test
    fun foregroundResumeWithoutKeepAliveSharesInFlightSuperRead() = runBlocking {
        hubPending = listOf("e101")
        val (runtime, session) = pairedRuntime()
        runtime.applyDecisions(session, runtime.nextVersion(session), superPayload(listOf("e101")), DecisionSource.STREAM)
        hubPending = emptyList()
        // Keep-alive is OFF: setForeground(true) starts BOTH foreground refresh and cold SSE -> requestSync().
        val firstEntered = CountDownLatch(1)
        val releaseFirst = CountDownLatch(1)
        val enteredCount = AtomicInteger()
        superReadHook = { _ ->
            if (enteredCount.incrementAndGet() == 1) {
                firstEntered.countDown()
                releaseFirst.await(5, TimeUnit.SECONDS)
            }
        }
        runtime.setForeground(true)
        assertTrue(firstEntered.await(5, TimeUnit.SECONDS))
        withTimeout(5_000) { while (streamOpens.get() < 1) delay(20) }
        delay(120)
        assertEquals("foreground check and cold requestSync must share one /api/super read", 1, enteredCount.get())
        releaseFirst.countDown()
        awaitShown(runtime, emptyList())
        delay(100)
        assertEquals(1, enteredCount.get())
        superReadHook = null
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test
    fun tieredResyncVirtualClockCoversAllTransitionsAndCancelsInFlightRead() {
        hubPending = emptyList()
        val (runtime, session) = runBlocking { pairedRuntime() }
        runtime.appScope.cancel() // Isolate virtual-clock resync from background observeForeground I/O.
        runBlocking {
            runtime.applyDecisions(session, runtime.nextVersion(session), superPayload(emptyList()), DecisionSource.STREAM)
        }
        runtime.visible.value = true
        runTest {
            val ticks = AtomicInteger()
            var blockNextTick: CompletableDeferred<Unit>? = null
            val tickStarted = AtomicBoolean(false)
            val tickCancelled = AtomicBoolean(false)
            val job = launch {
                runtime.resyncDecisions(session) {
                    ticks.incrementAndGet()
                    val gate = blockNextTick
                    if (gate != null) {
                        blockNextTick = null
                        tickStarted.set(true)
                        try {
                            gate.await()
                        } finally {
                            tickCancelled.set(true)
                        }
                    }
                }
            }
            try {
                runCurrent()
                // 1. Foreground + idle -> 25s cadence.
                advanceTimeBy(24_999); runCurrent(); assertEquals(0, ticks.get())
                advanceTimeBy(1); runCurrent(); assertEquals(1, ticks.get())
                // 2. Pending arrives while foreground -> immediately reschedules to 3s.
                runtime.applyDecisions(session, runtime.nextVersion(session), superPayload(listOf("e301")), DecisionSource.STREAM)
                runCurrent()
                advanceTimeBy(2_999); runCurrent(); assertEquals(1, ticks.get())
                advanceTimeBy(1); runCurrent(); assertEquals(2, ticks.get())
                // 3. Switch foreground -> background with pending open -> reschedules to 8s.
                runtime.visible.value = false; runCurrent()
                advanceTimeBy(7_999); runCurrent(); assertEquals(2, ticks.get())
                advanceTimeBy(1); runCurrent(); assertEquals(3, ticks.get())
                // 4. Switch background -> foreground with pending open -> reschedules back to 3s.
                runtime.visible.value = true; runCurrent()
                advanceTimeBy(2_999); runCurrent(); assertEquals(3, ticks.get())
                advanceTimeBy(1); runCurrent(); assertEquals(4, ticks.get())
                // 5. Interval switch cancels an in-flight read immediately (3s -> 25s on last pending cleared).
                blockNextTick = CompletableDeferred()
                advanceTimeBy(3_000); runCurrent()
                assertTrue("expected in-flight resync tick to start", tickStarted.get())
                assertFalse("in-flight tick should still be active before switch", tickCancelled.get())
                runtime.applyDecisions(session, runtime.nextVersion(session), superPayload(emptyList()), DecisionSource.STREAM)
                runCurrent()
                assertTrue("switching back to idle must cancel the in-flight read", tickCancelled.get())
                // 6. Back in idle -> 25s cadence restored.
                val ticksAtIdle = ticks.get()
                advanceTimeBy(24_999); runCurrent(); assertEquals(ticksAtIdle, ticks.get())
                advanceTimeBy(1); runCurrent(); assertEquals(ticksAtIdle + 1, ticks.get())
            } finally {
                job.cancel()
            }
        }
    }

    /** The vivo island and keep-alive bar rendered from a runtime dashboard, on a test clock. */
    private inner class IslandSurface(val start: Instant) {
        var now: Instant = start
        val posts = mutableListOf<Notification>()
        private val p = VivoSuperX.PREFIX
        private val scope = "r".repeat(64)
        private val notifications = LiveNotifications(
            context = app,
            nowProvider = { now },
            superxIsland = VivoSuperXNotifier(
                context = app,
                supportProbe = { true },
                sceneRegistrar = { _, _ -> true },
                cardPoster = { manager, notification ->
                    posts += notification
                    manager.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
                },
                throttle = SuperXThrottle(app) { now },
                nowProvider = { now },
            ),
            canPromoteProvider = { true },
            romProvider = { PhoneRom.ORIGIN_OS },
            stateEntered = StateEnteredStore(app),
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        ).also { it.setRemindersEnabled(false) }

        fun render(snapshot: Dashboard) = notifications.render(snapshot, scope, keepAliveRunning = true)
        fun superXActive() = manager.activeNotifications.any { it.tag == VivoSuperX.TAG && it.id == VivoSuperX.NOTIFICATION_ID }
        fun lastOperation() = posts.last().extras.getInt(p + "operation")
        fun lastTemplate() = posts.last().extras.getInt(p + "template")
        fun lastTitle() = posts.last().extras.getBundle(p + "baseInfos")?.getCharSequence(p + "baseInfos.title")?.toString()
        fun lastCapsule() = posts.last().extras.getBundle(p + "shortInfos")?.getString(p + "shortInfos.coreInfoShort")
        fun inboxLines() = manager.activeNotifications.single {
            it.tag == null && it.id == KeepAliveNotificationViews.NOTIFICATION_ID
        }.notification.extras.getCharSequenceArray(Notification.EXTRA_TEXT_LINES)?.map(CharSequence::toString)
    }
}
