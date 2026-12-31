package io.github.taosama.duomu.sync

import android.Manifest
import android.app.Application
import androidx.work.Configuration
import androidx.work.WorkManager
import io.github.taosama.duomu.data.HubApi
import io.github.taosama.duomu.data.HubCredentials
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.ConnectionPool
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
import org.junit.Assert.assertNotSame
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.IOException
import java.time.Instant
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class BackgroundKeepAliveRecoveryTest {
    private val app get() = RuntimeEnvironment.getApplication()
    private val streamOpens = AtomicInteger()
    private val sessionCalls = AtomicInteger()
    private val tasksCalls = AtomicInteger()
    private val stateCalls = AtomicInteger()
    private val completedCalls = AtomicInteger()
    @Volatile private var failNextSessionCount = 0
    /** Every /api/session request fails while this is set. */
    @Volatile private var failSessions = false
    @Volatile private var failSuperRequests = false
    /** While set, INBOX requests stay unanswered until the latch opens. */
    @Volatile private var inboxGate: CountDownLatch? = null
    private val inboxHeld = CountDownLatch(1)
    @Volatile private var onSessionFailureHook: (() -> Unit)? = null
    /** The sync pool in use when each /api/session request started. */
    private val sessionPools = CopyOnWriteArrayList<ConnectionPool>()
    private var stream = Pipe(1 shl 16)
    private var streamSink = stream.sink.buffer()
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
        runCatching { streamSink.close() }
        runtime?.shutDown()
    }

    private fun fakeHub() = HubApi(
        OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            val ok = Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(200).message("OK")
            fun json(body: JSONObject) = ok.body(body.toString().toResponseBody("application/json".toMediaType())).build()
            when (request.url.encodedPath) {
                "/api/session" -> {
                    runtime?.let { sessionPools.add(it.api.syncConnectionPool()) }
                    sessionCalls.incrementAndGet()
                    if (failSessions) throw IOException("simulated outage")
                    if (failNextSessionCount > 0) {
                        failNextSessionCount--
                        onSessionFailureHook?.invoke()
                        throw IOException("simulated frozen socket")
                    }
                    json(JSONObject().put("ok", true))
                }
                "/api/events" -> {
                    streamOpens.incrementAndGet()
                    ok.body(stream.source.buffer().asResponseBody("text/event-stream".toMediaType())).build()
                }
                "/api/super" -> {
                    if (failSuperRequests) throw IOException("simulated /api/super outage")
                    json(JSONObject().put("pending", JSONArray()))
                }
                "/api/state" -> {
                    stateCalls.incrementAndGet()
                    json(JSONObject().put("ok", true))
                }
                "/api/super/memory" -> {
                    tasksCalls.incrementAndGet()
                    json(
                        JSONObject().put(
                            "files",
                            JSONArray().put(
                                JSONObject().put("name", "tasks/t1.md").put("text", "# Task\n").put("mod", Instant.now().toString()),
                            ),
                        ),
                    )
                }
                "/api/super/tasks/completed" -> {
                    completedCalls.incrementAndGet()
                    json(JSONObject().put("tasks", JSONArray()))
                }
                "/api/inbox" -> {
                    inboxGate?.let { gate ->
                        inboxHeld.countDown()
                        gate.await()
                    }
                    json(JSONObject().put("convs", JSONArray()).put("channels", JSONArray()))
                }
                "/api/super/timers" -> json(JSONObject().put("timers", JSONArray()))
                else -> json(JSONObject())
            }
        }.build(),
    )

    private suspend fun pairedRuntime(): Pair<CompanionRuntime, PairedSession> {
        val rt = CompanionRuntime(app, fakeHub()).also { runtime = it }
        withTimeout(10_000) { rt.awaitReady() }
        val session = PairedSession(HubCredentials("https://hub.example", "device", "token"))
        rt.paired.value = session
        return rt to session
    }

    @Test
    fun streamIoExceptionRotatesTransportAndForegroundWakesBackoffImmediately() = runBlocking {
        failSessions = true
        val (rt, session) = pairedRuntime()
        val initialPool = rt.api.syncConnectionPool()

        val connection = CoroutineScope(Dispatchers.IO).launch {
            rt.stayConnected(session, resyncCadence = DecisionResyncCadence.fixed(60_000))
        }
        try {
            // Nothing else rotates the transport before a request succeeds, so what the first retry
            // started with is what the first failure left behind.
            withTimeout(10_000) { while (sessionCalls.get() < 2) delay(20) }
            assertSame("the first request uses the initial pool", initialPool, sessionPools[0])
            assertNotSame("IOException must rotate sync transport pool before the first retry", initialPool, sessionPools[1])

            // From the third failure on, every wait lasts for more than three seconds.
            withTimeout(20_000) { while (sessionCalls.get() < 3 || rt.backoffWakeup.get() == null) delay(20) }
            assertEquals("a dropped connection must show as offline", SyncStatus.OFFLINE, rt.state.value.status)
            assertEquals("no stream before the foreground transition", 0, streamOpens.get())
            failSessions = false

            // Bring app to foreground while stayConnected is sleeping in backoff -> must wake immediately.
            val startedAt = System.nanoTime()
            rt.setForeground(true)
            withTimeout(2_000) { while (streamOpens.get() < 1) delay(20) }
            val elapsedMs = (System.nanoTime() - startedAt) / 1_000_000L
            assertTrue("foreground transition should wake reconnect backoff promptly (took ${elapsedMs}ms)", elapsedMs < 1_500L)
        } finally {
            connection.cancelAndJoin()
        }
    }

    @Test
    fun resyncDecisionsTriggersFullSyncWhenOfflineOrFeedsAreStale() = runBlocking {
        val (rt, session) = pairedRuntime()
        val staleAt = Instant.now().minusSeconds(240)
        session.snapshot = CachedSnapshot(
            feeds = mapOf(
                Feed.SUPER to Sample(JSONObject().put("pending", JSONArray()), staleAt),
                Feed.STATE to Sample(JSONObject().put("ok", true), staleAt),
                Feed.TASKS to Sample(JSONObject().put("files", JSONArray()), staleAt),
            ),
            goodState = JSONObject().put("ok", true),
            goodStateAt = staleAt,
        )
        rt.markOffline(session)
        assertEquals(SyncStatus.OFFLINE, rt.state.value.status)

        val stateBefore = stateCalls.get()
        val tasksBefore = tasksCalls.get()
        val resync = launch(Dispatchers.IO) {
            rt.resyncDecisions(session, cadence = DecisionResyncCadence.fixed(50))
        }
        try {
            withTimeout(5_000) {
                while (stateCalls.get() <= stateBefore || tasksCalls.get() <= tasksBefore) delay(20)
            }
            assertEquals(SyncStatus.SYNCED, rt.state.value.status)
        } finally {
            resync.cancel()
        }
    }

    @Test
    fun needsOverviewRecoveryDetectsStaleCoreFeedsEvenWhileSynced() = runBlocking {
        val (rt, session) = pairedRuntime()
        val now = Instant.now()
        val freshAt = now.minusSeconds(30)
        val staleAt = now.minusSeconds(200)

        // Fresh feeds (all three overview feeds present) while SYNCED -> no overview recovery needed.
        session.snapshot = CachedSnapshot(
            feeds = mapOf(
                Feed.SUPER to Sample(JSONObject().put("pending", JSONArray()), freshAt),
                Feed.STATE to Sample(JSONObject().put("ok", true), freshAt),
                Feed.TASKS to Sample(JSONObject().put("files", JSONArray()), freshAt),
                Feed.COMPLETED to Sample(JSONObject().put("tasks", JSONArray()), freshAt),
            ),
            goodState = JSONObject().put("ok", true),
            goodStateAt = freshAt,
        )
        rt.applyDecisions(session, rt.nextVersion(session), JSONObject().put("pending", JSONArray()), DecisionSource.STREAM)
        assertEquals(SyncStatus.SYNCED, rt.state.value.status)
        assertEquals(false, rt.needsOverviewRecovery(session, now))

        // P1-4: Missing COMPLETED feed while SYNCED and other feeds fresh -> triggers overview recovery.
        session.snapshot = session.snapshot.copy(feeds = session.snapshot.feeds - Feed.COMPLETED)
        rt.applyDecisions(session, rt.nextVersion(session), JSONObject().put("pending", JSONArray()), DecisionSource.STREAM)
        assertEquals(true, rt.needsOverviewRecovery(session, now))

        // Core TASKS feed aged past 3 minutes while SYNCED -> triggers overview recovery.
        session.snapshot = session.snapshot.copy(
            feeds = session.snapshot.feeds +
                (Feed.COMPLETED to Sample(JSONObject().put("tasks", JSONArray()), freshAt)) +
                (Feed.TASKS to Sample(JSONObject().put("files", JSONArray()), staleAt)),
        )
        rt.applyDecisions(session, rt.nextVersion(session), JSONObject().put("pending", JSONArray()), DecisionSource.STREAM)
        assertEquals(true, rt.needsOverviewRecovery(session, now))
    }

    /** P1-4: Failing /api/super during resync must not short-circuit best-effort overview recovery. */
    @Test
    fun resyncDecisionsStillRecoversOverviewWhenSuperEndpointFails() = runBlocking {
        val (rt, session) = pairedRuntime()
        val freshAt = Instant.now().minusSeconds(10)
        // Missing TASKS and COMPLETED while SYNCED.
        session.snapshot = CachedSnapshot(
            feeds = mapOf(
                Feed.SUPER to Sample(JSONObject().put("pending", JSONArray()), freshAt),
                Feed.STATE to Sample(JSONObject().put("ok", true), freshAt),
            ),
            goodState = JSONObject().put("ok", true),
            goodStateAt = freshAt,
        )
        rt.applyDecisions(session, rt.nextVersion(session), JSONObject().put("pending", JSONArray()), DecisionSource.STREAM)
        assertEquals(SyncStatus.SYNCED, rt.state.value.status)

        failSuperRequests = true
        val tasksBefore = tasksCalls.get()
        val completedBefore = completedCalls.get()
        val resync = launch(Dispatchers.IO) {
            rt.resyncDecisions(session, cadence = DecisionResyncCadence.fixed(50))
        }
        try {
            withTimeout(5_000) {
                while (
                    rt.state.value.dashboard.tasksFetchedAt == null ||
                    rt.state.value.dashboard.completedFetchedAt == null
                ) {
                    delay(20)
                }
            }
            assertTrue("TASKS endpoint should be called despite /api/super outage", tasksCalls.get() > tasksBefore)
            assertTrue("COMPLETED endpoint should be called despite /api/super outage", completedCalls.get() > completedBefore)
            assertTrue("TASKS timestamp should be populated despite /api/super outage", rt.state.value.dashboard.tasksFetchedAt != null)
            assertTrue("COMPLETED timestamp should be populated despite /api/super outage", rt.state.value.dashboard.completedFetchedAt != null)
        } finally {
            resync.cancelAndJoin()
        }
    }

    /** R2 P1-1: A slow/hanging INBOX request must not discard healthy STATE/TASKS/COMPLETED responses. */
    @Test
    fun healthyOverviewFeedsSurviveSlowInboxDuringSuperFailure() = runBlocking {
        val (rt, session) = pairedRuntime()
        val freshAt = Instant.now().minusSeconds(10)
        session.snapshot = CachedSnapshot(
            feeds = mapOf(
                Feed.SUPER to Sample(JSONObject().put("pending", JSONArray()), freshAt),
                Feed.STATE to Sample(JSONObject().put("ok", true), freshAt),
            ),
            goodState = JSONObject().put("ok", true),
            goodStateAt = freshAt,
        )
        rt.applyDecisions(session, rt.nextVersion(session), JSONObject().put("pending", JSONArray()), DecisionSource.STREAM)
        assertEquals(SyncStatus.SYNCED, rt.state.value.status)

        failSuperRequests = true
        // Keep the default feed limit here: it applies to every feed, so a short one can also drop a
        // healthy answer on a busy machine, and the next recovery is only allowed 30 seconds later.
        val gate = CountDownLatch(1).also { inboxGate = it }
        val stateBefore = stateCalls.get()
        val resync = launch(Dispatchers.IO) {
            rt.resyncDecisions(session, cadence = DecisionResyncCadence.fixed(50))
        }
        try {
            withTimeout(5_000) {
                while (
                    rt.state.value.dashboard.stateFetchedAt == freshAt ||
                    rt.state.value.dashboard.tasksFetchedAt == null ||
                    rt.state.value.dashboard.completedFetchedAt == null
                ) {
                    delay(20)
                }
            }
            assertTrue(
                "healthy STATE response should also be fetched and applied despite slow INBOX",
                stateCalls.get() > stateBefore,
            )
            assertTrue(
                "healthy TASKS response must survive the unrelated INBOX timeout",
                rt.state.value.dashboard.tasksFetchedAt != null,
            )
            assertTrue(
                "healthy COMPLETED response must survive the unrelated INBOX timeout",
                rt.state.value.dashboard.completedFetchedAt != null,
            )
            assertTrue("INBOX must still be unanswered while the healthy feeds are shown", inboxHeld.await(5, TimeUnit.SECONDS))

            // Once INBOX runs out of time, recovery ends and the healthy feeds stay.
            rt.overviewRecoveryFeedTimeoutMillis = 250L
            withTimeout(5_000) { rt.recoverOverviewFeeds(session) }
            assertEquals("INBOX was never answered", null, rt.state.value.dashboard.inboxFetchedAt)
            assertTrue("TASKS must stay after the INBOX timeout", rt.state.value.dashboard.tasksFetchedAt != null)
            assertTrue("COMPLETED must stay after the INBOX timeout", rt.state.value.dashboard.completedFetchedAt != null)
        } finally {
            gate.countDown()
            resync.cancelAndJoin()
        }
    }

    /** P2-1: Foreground transition firing BEFORE or AFTER waiter registration both skip backoff promptly. */
    @Test
    fun foregroundEventBeforeAndAfterBackoffWaiterRegistrationBothSkipBackoff() = runBlocking {
        val (rt, session) = pairedRuntime()

        // Ordering A: foreground event fires BEFORE awaitReconnectBackoff registers its waiter.
        val beforeGen = rt.reconnectWakeGeneration.get()
        rt.setForeground(true)
        val startedBefore = System.nanoTime()
        assertTrue(
            "pre-waiter foreground event must skip backoff immediately",
            rt.awaitReconnectBackoff(delayMillis = 10_000L, sinceGeneration = beforeGen),
        )
        val elapsedBeforeMs = (System.nanoTime() - startedBefore) / 1_000_000L
        assertTrue("pre-waiter wakeup took ${elapsedBeforeMs}ms", elapsedBeforeMs < 500L)

        // Ordering B: foreground event fires AFTER awaitReconnectBackoff registers its waiter.
        rt.setForeground(false)
        val afterGen = rt.reconnectWakeGeneration.get()
        val waiter = launch(Dispatchers.IO) {
            assertTrue(
                "post-waiter foreground event must wake backoff promptly",
                rt.awaitReconnectBackoff(delayMillis = 10_000L, sinceGeneration = afterGen),
            )
        }
        withTimeout(2_000) { while (rt.backoffWakeup.get() == null) delay(10) }
        val startedAfter = System.nanoTime()
        rt.setForeground(true)
        withTimeout(1_000) { waiter.join() }
        val elapsedAfterMs = (System.nanoTime() - startedAfter) / 1_000_000L
        assertTrue("post-waiter wakeup took ${elapsedAfterMs}ms", elapsedAfterMs < 500L)

        // End-to-end stayConnected: foreground transition during failure handling skips backoff.
        rt.setForeground(false)
        failNextSessionCount = 3
        var triggeredForegroundDuringFailure = false
        onSessionFailureHook = {
            if (!triggeredForegroundDuringFailure) {
                triggeredForegroundDuringFailure = true
                failNextSessionCount = 0
                rt.setForeground(true)
            }
        }
        val startedAt = System.nanoTime()
        val connection = CoroutineScope(Dispatchers.IO).launch {
            rt.stayConnected(session, resyncCadence = DecisionResyncCadence.fixed(60_000))
        }
        try {
            withTimeout(2_000) { while (streamOpens.get() < 1) delay(20) }
            val elapsedMs = (System.nanoTime() - startedAt) / 1_000_000L
            assertTrue("foreground event during failure handling must skip backoff (took ${elapsedMs}ms)", elapsedMs < 1_500L)
        } finally {
            onSessionFailureHook = null
            connection.cancelAndJoin()
        }
    }
}
