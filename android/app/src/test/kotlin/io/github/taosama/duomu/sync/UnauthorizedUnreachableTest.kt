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
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class UnauthorizedUnreachableTest {
    private val app get() = RuntimeEnvironment.getApplication()
    private val stream = Pipe(1 shl 16)
    private val streamSink = stream.sink.buffer()
    private val streamOpens = AtomicInteger()
    private val sessionCalls = AtomicInteger()

    @Volatile private var sessionStatus = 200
    @Volatile private var sessionThrowIo = false
    @Volatile private var sessionHook: (() -> Unit)? = null
    @Volatile private var inbox401 = false
    @Volatile private var superAlways401 = false
    @Volatile private var hubPending: List<String> = listOf("e101")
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
        runtime?.shutDown()
    }

    private fun superPayload(ids: List<String>) = JSONObject().put(
        "pending",
        JSONArray(ids.map { id ->
            JSONObject().put("id", id)
                .put("summary", "Decision $id")
                .put("options", JSONArray(listOf("OK", "Cancel")))
                .put("at", Instant.now().minusSeconds(30).toString())
        }),
    )

    private fun fakeHub() = HubApi(
        OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            val ok = Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(200).message("OK")
            fun json(code: Int, body: JSONObject) = ok.code(code)
                .message(if (code == 200) "OK" else "Error")
                .body(body.toString().toResponseBody("application/json".toMediaType()))
                .build()

            when (request.url.encodedPath) {
                "/api/events" -> {
                    streamOpens.incrementAndGet()
                    ok.body(stream.source.buffer().asResponseBody("text/event-stream".toMediaType())).build()
                }
                "/api/session" -> {
                    sessionCalls.incrementAndGet()
                    sessionHook?.invoke()
                    if (sessionThrowIo) throw IOException("connection reset")
                    if (sessionStatus == 200) json(200, JSONObject().put("ok", true))
                    else json(sessionStatus, JSONObject().put("error", "unavailable"))
                }
                "/api/super" -> {
                    if (superAlways401) {
                        json(401, JSONObject().put("error", "unauthorized"))
                    } else {
                        json(200, superPayload(hubPending))
                    }
                }
                "/api/state" -> json(200, JSONObject().put("ok", true))
                "/api/super/memory" -> json(200, JSONObject().put("files", JSONArray()))
                "/api/super/tasks/completed" -> json(200, JSONObject().put("tasks", JSONArray()))
                "/api/inbox" -> {
                    if (inbox401) json(401, JSONObject().put("error", "unauthorized"))
                    else json(200, JSONObject().put("convs", JSONArray()).put("channels", JSONArray()))
                }
                "/api/super/timers" -> json(200, JSONObject().put("timers", JSONArray()))
                else -> json(200, JSONObject())
            }
        }.build(),
    )

    private suspend fun pairedRuntime(): Pair<CompanionRuntime, PairedSession> {
        val rt = CompanionRuntime(app, fakeHub()).also {
            it.unauthorizedRecheckDelayMillis = 20L
            runtime = it
        }
        withTimeout(10_000) { rt.awaitReady() }
        val session = PairedSession(HubCredentials("https://hub.example", "device", "token"))
        rt.paired.value = session
        return rt to session
    }

    @Test
    fun optionalInbox401WithSession502MarksOfflineWithoutUnpairing() = runBlocking {
        val (rt, session) = pairedRuntime()
        rt.applyDecisions(session, rt.nextVersion(session), superPayload(listOf("e101")), DecisionSource.STREAM)
        assertEquals(SyncStatus.SYNCED, rt.state.value.status)

        inbox401 = true
        sessionStatus = 502
        rt.fetch.readOptionalFeeds(session.credentials, setOf(Feed.INBOX)) {
            rt.scheduleAuthRecheck(session)
        }

        withTimeout(5_000) {
            while (rt.state.value.status != SyncStatus.OFFLINE) delay(20)
        }
        assertTrue(sessionCalls.get() >= 1)
        assertSame(session, rt.paired.value)
        assertEquals(SyncStatus.OFFLINE, rt.state.value.status)
    }

    @Test
    fun optionalInbox401WithSessionIoFailureMarksOfflineWithoutUnpairing() = runBlocking {
        val (rt, session) = pairedRuntime()
        rt.applyDecisions(session, rt.nextVersion(session), superPayload(listOf("e101")), DecisionSource.STREAM)
        assertEquals(SyncStatus.SYNCED, rt.state.value.status)

        inbox401 = true
        sessionThrowIo = true
        rt.fetch.readOptionalFeeds(session.credentials, setOf(Feed.INBOX)) {
            rt.scheduleAuthRecheck(session)
        }

        withTimeout(5_000) {
            while (rt.state.value.status != SyncStatus.OFFLINE) delay(20)
        }
        assertTrue(sessionCalls.get() >= 1)
        assertSame(session, rt.paired.value)
        assertEquals(SyncStatus.OFFLINE, rt.state.value.status)
    }

    @Test
    fun resync401WithSession502MarksOfflineThenRecoversWithoutReconnectingSse() = runBlocking {
        val (rt, session) = pairedRuntime()
        val connection = CoroutineScope(Dispatchers.IO).launch {
            rt.stayConnected(session, resyncCadence = DecisionResyncCadence.fixed(180))
        }
        try {
            streamSink.writeUtf8("event: super\ndata: ${superPayload(listOf("e101"))}\n\n").flush()
            withTimeout(10_000) {
                while (rt.state.value.status != SyncStatus.SYNCED || rt.hubStreamScope.value != session.scope) delay(20)
            }
            withTimeout(10_000) { while (rt.state.value.busy) delay(20) }

            val checksBefore = sessionCalls.get()
            superAlways401 = true
            sessionStatus = 502

            withTimeout(5_000) {
                while (sessionCalls.get() <= checksBefore || rt.state.value.status != SyncStatus.OFFLINE) delay(20)
            }
            assertEquals("502 on recheck must not tear down SSE", 1, streamOpens.get())
            assertSame(session, rt.paired.value)
            assertEquals(SyncStatus.OFFLINE, rt.state.value.status)

            // Subsequent resync 200 restores SYNCED on the same SSE connection.
            hubPending = listOf("e202")
            superAlways401 = false
            withTimeout(5_000) {
                while (
                    rt.state.value.status != SyncStatus.SYNCED ||
                    rt.state.value.dashboard.pending.map { it.id } != listOf("e202")
                ) {
                    delay(20)
                }
            }
            assertEquals(1, streamOpens.get())
            assertTrue(connection.isActive)
        } finally {
            connection.cancelAndJoin()
        }
    }

    @Test
    fun resync401WithSessionIoFailureMarksOfflineWithoutUnpairing() = runBlocking {
        val (rt, session) = pairedRuntime()
        val connection = CoroutineScope(Dispatchers.IO).launch {
            rt.stayConnected(session, resyncCadence = DecisionResyncCadence.fixed(5_000))
        }
        try {
            streamSink.writeUtf8("event: super\ndata: ${superPayload(listOf("e101"))}\n\n").flush()
            withTimeout(10_000) {
                while (rt.state.value.status != SyncStatus.SYNCED || rt.hubStreamScope.value != session.scope) delay(20)
            }
            withTimeout(10_000) { while (rt.state.value.busy) delay(20) }

            val checksBefore = sessionCalls.get()
            superAlways401 = true
            sessionThrowIo = true
            val resyncJob = launch(Dispatchers.IO) {
                rt.resyncDecisions(session, cadence = DecisionResyncCadence.fixed(60))
            }
            try {
                withTimeout(5_000) {
                    while (sessionCalls.get() <= checksBefore || rt.state.value.status != SyncStatus.OFFLINE) delay(20)
                }
            } finally {
                resyncJob.cancel()
            }
            assertEquals(1, streamOpens.get())
            assertSame(session, rt.paired.value)
            assertEquals(SyncStatus.OFFLINE, rt.state.value.status)
        } finally {
            connection.cancelAndJoin()
        }
    }

    @Test
    fun staleSessionUnreachableRecheckCannotMarkNewlyPairedSessionOffline() = runBlocking {
        val (rt, oldSession) = pairedRuntime()
        rt.applyDecisions(oldSession, rt.nextVersion(oldSession), superPayload(listOf("e101")), DecisionSource.STREAM)

        val entered = CountDownLatch(1)
        val release = CountDownLatch(1)
        sessionStatus = 502
        sessionHook = {
            entered.countDown()
            release.await(5, TimeUnit.SECONDS)
        }

        // Start async recheck for oldSession and hold /api/session in flight.
        rt.scheduleAuthRecheck(oldSession)
        assertTrue(entered.await(5, TimeUnit.SECONDS))

        // Replace with a newly paired healthy session before oldSession's 502 response returns.
        val newSession = PairedSession(HubCredentials("https://hub.example", "device-new", "token-new"))
        rt.paired.value = newSession
        rt.applyDecisions(newSession, rt.nextVersion(newSession), superPayload(listOf("e303")), DecisionSource.STREAM)
        assertEquals(SyncStatus.SYNCED, rt.state.value.status)

        // Release the old 502 response: markOffline(oldSession) must not touch newSession.
        release.countDown()
        delay(120)
        assertSame(newSession, rt.paired.value)
        assertEquals(SyncStatus.SYNCED, rt.state.value.status)
        assertEquals(listOf("e303"), rt.state.value.dashboard.pending.map { it.id })
    }
}
