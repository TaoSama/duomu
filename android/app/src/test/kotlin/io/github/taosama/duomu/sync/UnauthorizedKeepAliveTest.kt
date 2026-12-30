package io.github.taosama.duomu.sync

import android.Manifest
import android.app.Application
import androidx.work.Configuration
import androidx.work.WorkManager
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.HubApi
import io.github.taosama.duomu.data.HubCredentials
import io.github.taosama.duomu.data.HubHttpException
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
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.InputStream
import java.io.OutputStream
import java.security.Key
import java.security.KeyStoreSpi
import java.security.Provider
import java.security.Security
import java.security.cert.Certificate
import java.time.Instant
import java.util.Collections
import java.util.Date
import java.util.Enumeration
import java.util.concurrent.Executor
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class UnauthorizedKeepAliveTest {
    private val app get() = RuntimeEnvironment.getApplication()
    private val stream = Pipe(1 shl 16)
    private val streamSink = stream.sink.buffer()
    private val streamOpens = AtomicInteger()
    private val sessionCalls = AtomicInteger()
    private val completedCalls = AtomicInteger()
    private val tasksCalls = AtomicInteger()
    private val superCalls = AtomicInteger()

    @Volatile private var sessionStatus = 200
    @Volatile private var session401Remaining = 0
    @Volatile private var completed401Remaining = 0
    @Volatile private var completedAlways401 = false
    @Volatile private var super401Remaining = 0
    @Volatile private var superAlways401 = false
    @Volatile private var inbox401 = false
    @Volatile private var hubPending: List<String> = listOf("e101")
    private var runtime: CompanionRuntime? = null
    private var installedKeyStoreProvider = false

    @Before
    fun setUp() {
        if (Security.getProvider(ANDROID_KEYSTORE) == null) {
            Security.addProvider(TestAndroidKeyStoreProvider())
            installedKeyStoreProvider = true
        }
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
        if (installedKeyStoreProvider) {
            Security.removeProvider(ANDROID_KEYSTORE)
            installedKeyStoreProvider = false
        }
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

    private fun tasksPayload() = JSONObject().put(
        "files",
        JSONArray().put(
            JSONObject()
                .put("name", "tasks/build.md")
                .put("text", "# Build app\n")
                .put("mod", Instant.now().toString()),
        ),
    )

    private fun completedPayload() = JSONObject().put(
        "tasks",
        JSONArray().put(
            JSONObject()
                .put("path", "tasks/done.md")
                .put("title", "Done task")
                .put("at", Instant.now().toString()),
        ),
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
                    if (session401Remaining > 0) {
                        session401Remaining--
                        json(401, JSONObject().put("error", "unauthorized"))
                    } else if (sessionStatus == 200) {
                        json(200, JSONObject().put("ok", true))
                    } else {
                        json(sessionStatus, JSONObject().put("error", "auth"))
                    }
                }
                "/api/super" -> {
                    superCalls.incrementAndGet()
                    if (superAlways401 || super401Remaining > 0) {
                        if (super401Remaining > 0) super401Remaining--
                        json(401, JSONObject().put("error", "unauthorized"))
                    } else {
                        json(200, superPayload(hubPending))
                    }
                }
                "/api/state" -> json(200, JSONObject().put("ok", true))
                "/api/super/memory" -> {
                    tasksCalls.incrementAndGet()
                    json(200, tasksPayload())
                }
                "/api/super/tasks/completed" -> {
                    completedCalls.incrementAndGet()
                    if (completedAlways401 || completed401Remaining > 0) {
                        if (completed401Remaining > 0) completed401Remaining--
                        json(401, JSONObject().put("error", "unauthorized"))
                    } else {
                        json(200, completedPayload())
                    }
                }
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
    fun transientOptionalFeed401KeepsHealthySseAndStatusSynced() = runBlocking {
        val (rt, session) = pairedRuntime()
        val connection = CoroutineScope(Dispatchers.IO).launch {
            rt.stayConnected(session, resyncCadence = DecisionResyncCadence.fixed(60_000))
        }
        try {
            streamSink.writeUtf8("event: super\ndata: ${superPayload(listOf("e101"))}\n\n").flush()
            withTimeout(10_000) {
                while (rt.state.value.status != SyncStatus.SYNCED || rt.hubStreamScope.value != session.scope) delay(20)
            }
            // Let the initial sync finish so that only the retry can bring the next COMPLETED snapshot.
            withTimeout(10_000) { while (rt.state.value.busy) delay(20) }
            val sessionChecksBefore = sessionCalls.get()
            val completedBefore = completedCalls.get()
            val completedAtBefore = rt.state.value.dashboard.completedFetchedAt

            // Optional completed feed returns a transient 401 while /api/session stays 200 OK.
            completed401Remaining = 1
            streamSink.writeUtf8("event: tasks-version\ndata: \"v1\"\n\n").flush()

            withTimeout(10_000) {
                // The Hub counts a request before the app applies its answer, so wait for the applied feed.
                while (
                    sessionCalls.get() <= sessionChecksBefore ||
                    completedCalls.get() < completedBefore + 2 ||
                    rt.state.value.dashboard.completedFetchedAt == completedAtBefore
                ) {
                    delay(20)
                }
            }

            assertEquals("transient optional 401 must not reconnect healthy SSE", 1, streamOpens.get())
            assertEquals(session.scope, rt.hubStreamScope.value)
            assertEquals("session recheck 200 OK must keep SYNCED status", SyncStatus.SYNCED, rt.state.value.status)
            assertSame(session, rt.paired.value)
            assertTrue("sibling TASKS feed still applied", rt.state.value.dashboard.tasks.isNotEmpty())
            assertTrue("COMPLETED feed recovered on retry", rt.state.value.dashboard.completed.isNotEmpty())
            assertTrue(connection.isActive)
        } finally {
            connection.cancelAndJoin()
        }
    }

    @Test
    fun transientResync401KeepsHealthySseAndStatusSynced() = runBlocking {
        val (rt, session) = pairedRuntime()
        val connection = CoroutineScope(Dispatchers.IO).launch {
            rt.stayConnected(session, resyncCadence = DecisionResyncCadence.fixed(120))
        }
        try {
            streamSink.writeUtf8("event: super\ndata: ${superPayload(listOf("e101"))}\n\n").flush()
            withTimeout(10_000) {
                while (rt.state.value.status != SyncStatus.SYNCED || rt.hubStreamScope.value != session.scope) delay(20)
            }
            withTimeout(10_000) { while (rt.state.value.busy) delay(20) }

            val sessionChecksBefore = sessionCalls.get()
            super401Remaining = 1
            hubPending = listOf("e202")

            withTimeout(10_000) {
                while (
                    sessionCalls.get() <= sessionChecksBefore ||
                    rt.state.value.dashboard.pending.map { it.id } != listOf("e202")
                ) {
                    delay(20)
                }
            }

            assertEquals("transient resync 401 must not reconnect healthy SSE", 1, streamOpens.get())
            assertEquals(session.scope, rt.hubStreamScope.value)
            assertEquals(SyncStatus.SYNCED, rt.state.value.status)
            assertSame(session, rt.paired.value)
            assertTrue(connection.isActive)
        } finally {
            connection.cancelAndJoin()
        }
    }

    @Test
    fun handleConnectionErrorDistinguishesValidRecheckFromUnreachableAndRevoked() = runBlocking {
        val (rt, session) = pairedRuntime()
        rt.applyDecisions(session, rt.nextVersion(session), superPayload(listOf("e101")), DecisionSource.STREAM)
        assertEquals(SyncStatus.SYNCED, rt.state.value.status)

        // 1. Verify returns 200 OK -> keep pairing and do not flip status to OFFLINE.
        sessionStatus = 200
        assertFalse(rt.handleConnectionError(session, HubHttpException(401)))
        assertSame(session, rt.paired.value)
        assertEquals(SyncStatus.SYNCED, rt.state.value.status)

        // 2. Verify returns 502 -> keep pairing, mark OFFLINE.
        sessionStatus = 502
        assertFalse(rt.handleConnectionError(session, HubHttpException(401)))
        assertSame(session, rt.paired.value)
        assertEquals(SyncStatus.OFFLINE, rt.state.value.status)

        // 3. Verify returns 401 -> confirm revocation, unpair and show expired message.
        sessionStatus = 401
        assertTrue(rt.handleConnectionError(session, HubHttpException(401)))
        assertNull(rt.paired.value)
        assertEquals(SyncStatus.UNPAIRED, rt.state.value.status)
        assertEquals(app.getString(R.string.runtime_pair_expired), rt.state.value.message)
    }

    @Test
    fun refreshIsolatesOptionalFeed401AndKeepsCoreSync() = runBlocking {
        val (rt, session) = pairedRuntime()
        inbox401 = true
        sessionStatus = 200

        val synced = rt.refresh(session.scope)
        withTimeout(5_000) { while (sessionCalls.get() < 1) delay(20) }

        assertTrue("refresh succeeds when only an optional feed returns transient 401", synced)
        assertSame(session, rt.paired.value)
        assertEquals(SyncStatus.SYNCED, rt.state.value.status)
        assertTrue(rt.state.value.dashboard.stateAvailable)
        assertTrue(rt.state.value.dashboard.tasks.isNotEmpty())
    }

    @Test
    fun transientInitialVerify401RecoversWithoutUnpairingOrMarkingOffline() = runBlocking {
        val (rt, session) = pairedRuntime()
        rt.applyDecisions(session, rt.nextVersion(session), superPayload(listOf("e101")), DecisionSource.STREAM)
        assertEquals(SyncStatus.SYNCED, rt.state.value.status)

        session401Remaining = 1
        sessionStatus = 200
        val connection = CoroutineScope(Dispatchers.IO).launch {
            rt.stayConnected(session, resyncCadence = DecisionResyncCadence.fixed(60_000))
        }
        try {
            streamSink.writeUtf8("event: super\ndata: ${superPayload(listOf("e101"))}\n\n").flush()
            withTimeout(10_000) {
                while (streamOpens.get() < 1 || rt.hubStreamScope.value != session.scope) delay(20)
            }
            assertSame(session, rt.paired.value)
            assertEquals(SyncStatus.SYNCED, rt.state.value.status)
            assertEquals(1, streamOpens.get())
            assertTrue("initial 401 + recheck 200 + reconnect verify", sessionCalls.get() >= 3)
        } finally {
            connection.cancelAndJoin()
        }
    }

    @Test
    fun confirmedRevocationFromOptionalFeed401UnpairsAndStopsSseStream() = runBlocking {
        val (rt, session) = pairedRuntime()
        val connection = CoroutineScope(Dispatchers.IO).launch {
            rt.stayConnected(session, resyncCadence = DecisionResyncCadence.fixed(60_000))
        }
        try {
            streamSink.writeUtf8("event: super\ndata: ${superPayload(listOf("e101"))}\n\n").flush()
            withTimeout(10_000) {
                while (rt.state.value.status != SyncStatus.SYNCED || rt.hubStreamScope.value != session.scope) delay(20)
            }

            // Server revokes token: both optional feed and /api/session return 401.
            completedAlways401 = true
            sessionStatus = 401
            streamSink.writeUtf8("event: tasks-version\ndata: \"v-revoked\"\n\n").flush()

            withTimeout(10_000) {
                connection.join()
                while (rt.state.value.status != SyncStatus.UNPAIRED) delay(10)
            }

            assertNull(rt.paired.value)
            assertNull(rt.hubStreamScope.value)
            assertEquals(SyncStatus.UNPAIRED, rt.state.value.status)
            assertEquals(app.getString(R.string.runtime_pair_expired), rt.state.value.message)
        } finally {
            connection.cancelAndJoin()
        }
    }

    @Test
    fun confirmedRevocationFromResync401UnpairsAndStopsSseStream() = runBlocking {
        val (rt, session) = pairedRuntime()
        val connection = CoroutineScope(Dispatchers.IO).launch {
            rt.stayConnected(session, resyncCadence = DecisionResyncCadence.fixed(100))
        }
        try {
            streamSink.writeUtf8("event: super\ndata: ${superPayload(listOf("e101"))}\n\n").flush()
            withTimeout(10_000) {
                while (rt.state.value.status != SyncStatus.SYNCED || rt.hubStreamScope.value != session.scope) delay(20)
            }
            withTimeout(10_000) { while (rt.state.value.busy) delay(20) }

            // Server revokes token: both /api/super resync and /api/session return 401.
            superAlways401 = true
            sessionStatus = 401

            withTimeout(10_000) {
                connection.join()
                while (rt.state.value.status != SyncStatus.UNPAIRED) delay(10)
            }

            assertNull(rt.paired.value)
            assertNull(rt.hubStreamScope.value)
            assertEquals(SyncStatus.UNPAIRED, rt.state.value.status)
            assertEquals(app.getString(R.string.runtime_pair_expired), rt.state.value.message)
        } finally {
            connection.cancelAndJoin()
        }
    }

    private companion object {
        const val ANDROID_KEYSTORE = "AndroidKeyStore"
    }

    private class TestAndroidKeyStoreProvider : Provider(ANDROID_KEYSTORE, 1.0, "In-memory test KeyStore") {
        init {
            put("KeyStore.$ANDROID_KEYSTORE", NoOpKeyStoreSpi::class.java.name)
        }
    }

    class NoOpKeyStoreSpi : KeyStoreSpi() {
        override fun engineGetKey(alias: String?, password: CharArray?): Key? = null
        override fun engineGetCertificateChain(alias: String?): Array<Certificate>? = null
        override fun engineGetCertificate(alias: String?): Certificate? = null
        override fun engineGetCreationDate(alias: String?): Date? = null
        override fun engineSetKeyEntry(alias: String?, key: Key?, password: CharArray?, chain: Array<out Certificate>?) = Unit
        override fun engineSetKeyEntry(alias: String?, key: ByteArray?, chain: Array<out Certificate>?) = Unit
        override fun engineSetCertificateEntry(alias: String?, cert: Certificate?) = Unit
        override fun engineDeleteEntry(alias: String?) = Unit
        override fun engineAliases(): Enumeration<String> = Collections.emptyEnumeration()
        override fun engineContainsAlias(alias: String?): Boolean = false
        override fun engineSize(): Int = 0
        override fun engineIsKeyEntry(alias: String?): Boolean = false
        override fun engineIsCertificateEntry(alias: String?): Boolean = false
        override fun engineGetCertificateAlias(cert: Certificate?): String? = null
        override fun engineStore(stream: OutputStream?, password: CharArray?) = Unit
        override fun engineLoad(stream: InputStream?, password: CharArray?) = Unit
    }
}
