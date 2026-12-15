package io.github.taosama.duomu.data

import io.github.taosama.duomu.sync.CheckProtocol
import io.github.taosama.duomu.sync.DecisionAction
import io.github.taosama.duomu.sync.DecisionResult
import java.io.IOException
import java.io.InterruptedIOException
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.asResponseBody
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import okio.Pipe
import okio.buffer
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

class HubApiTest {
    private val credentials = HubCredentials("https://hub.example.org", "android-demo", "test-device-bearer")
    private val requests = CopyOnWriteArrayList<Request>()

    @Test
    fun pairingLinkSplitsAndNormalizesOriginAndCode() {
        assertEquals(
            "https://hub.example.org:8443" to "ABCDEFGH",
            parsePairingLink(" https://HUB.example.org:8443/?pair=%61bcdefgh "),
        )
    }

    @Test
    fun pairingLinkRejectsInvalidOriginAndMissingOrAmbiguousCodes() {
        listOf(
            "http://hub.example.org/?pair=ABCDEFGH",
            "https://user@hub.example.org/?pair=ABCDEFGH",
            "https://hub.example.org/workbench?pair=ABCDEFGH",
            "https://hub.example.org/bad/../?pair=ABCDEFGH",
            "https://hub.example.org/",
            "https://hub.example.org/?pair=%20",
            "https://hub.example.org/?pair=ABCDEFGH&pair=234567AB",
            "https://hub.example.org/?pair=%xx",
        ).forEach { input ->
            assertThrows(input, IllegalArgumentException::class.java) { parsePairingLink(input) }
        }
    }

    @Test
    fun pairingRequestsABrowserTokenAndVerifiesIt() = runBlocking {
        val api = fakeHub { request ->
            when (request.url.encodedPath) {
                "/api/pair" -> request.reply(200, """{"ok":true,"id":"android-demo","token":"test-device-bearer"}""")
                "/api/session" -> request.reply(200, """{"ok":true}""")
                else -> error("Unexpected request")
            }
        }
        val paired = api.pair(" https://HUB.example.org:443/ ", " ABCDEFGH ", " Collie Test ")
        assertEquals(credentials, paired)
        assertFalse(paired.toString().contains(credentials.token))
        val (pair, session) = requests
        assertEquals("POST", pair.method)
        assertNull(pair.header("Authorization"))
        val body = JSONObject(pair.bodyText())
        assertEquals("browser", body.getString("kind"))
        assertEquals("android", body.getString("os"))
        assertEquals("Collie Test", body.getString("name"))
        assertEquals("ABCDEFGH", body.getString("code"))
        assertTrue(body.getBoolean("want_token"))
        assertEquals("GET", session.method)
        assertEquals("Bearer ${credentials.token}", session.header("Authorization"))
    }

    @Test
    fun pairingRejectsMissingBearerAndDoesNotOpenASession() {
        val api = fakeHub { it.reply(200, """{"ok":true,"id":"android-demo"}""") }
        assertThrows(IOException::class.java) {
            runBlocking { api.pair(credentials.origin, "ABCDEFGH", "Collie Test") }
        }
        assertEquals(1, requests.size)
    }

    @Test
    fun authenticatedRequestsKeepIdentifiersAsData() = runBlocking {
        val api = fakeHub { it.reply(200, """{"ok":true}""") }
        val pane = "p-demo@machine-demo"
        val task = "tasks/测试 & QA.md"
        api.paneAsk(credentials, pane)
        api.get(credentials, "/api/super/task/delivery", mapOf("path" to task))
        api.submitDecision(credentials, "e123", null)
        api.revoke(credentials)

        assertEquals(listOf("api", "panes", pane, "ask"), requests[0].url.pathSegments)
        assertEquals(task, requests[1].url.queryParameter("path"))
        assertEquals(setOf("path"), requests[1].url.queryParameterNames)
        assertEquals("""{"id":"e123"}""", requests[2].bodyText())
        assertTrue(requests[2].body!!.isOneShot())
        assertEquals("/api/devices/android-demo/delete", requests[3].url.encodedPath)
        assertTrue(requests.all { it.header("Authorization") == "Bearer ${credentials.token}" })
        assertTrue(requests.none { it.url.queryParameterNames.contains("access_token") })
    }

    @Test
    fun reconcileOpenDecisionBeforeSubmittingTheHubChoiceBody() = runBlocking {
        val api = fakeHub { request ->
            when (request.url.encodedPath) {
                "/api/super/decision" -> request.reply(
                    200, """{"id":"e123","status":"open","kind":"options","options":["按原样执行","先审阅 · A/B"]}""",
                )
                "/api/super/decide" -> request.reply(200, """{"ok":true,"picked":"先审阅 · A/B"}""")
                else -> error("Unexpected request")
            }
        }
        val flow = CheckProtocol(
            readDecision = { api.decision(credentials, it) },
            refreshPending = { error("Unexpected snapshot refresh") },
            postDecision = { api.submitDecision(credentials, it.id, it.choice); true },
            isCurrent = { true },
        )
        assertEquals(DecisionResult.CHOSEN, flow.run(DecisionAction("e123", "先审阅 · A/B"), fresh = true))
        val (read, submit) = requests
        assertEquals("GET", read.method)
        assertEquals("e123", read.url.queryParameter("id"))
        assertEquals("POST", submit.method)
        assertEquals("/api/super/decide", submit.url.encodedPath)
        val body = JSONObject(submit.bodyText())
        assertEquals(setOf("id", "choice"), body.keys().asSequence().toSet())
        assertEquals("e123", body.getString("id"))
        assertEquals("先审阅 · A/B", body.getString("choice"))
        assertTrue(submit.body!!.isOneShot())
        assertTrue(requests.all { it.header("Authorization") == "Bearer ${credentials.token}" })
    }

    @Test
    fun paneAskEscapesTheWholeIdentifierAsOneSegment() = runBlocking {
        val api = fakeHub { it.reply(200, """{"asking":true}""") }
        val pane = "root/../p#1%2F?view@节点"
        assertTrue(api.paneAsk(credentials, pane).getBoolean("asking"))

        val url = requests.single().url
        assertEquals(listOf("api", "panes", pane, "ask"), url.pathSegments)
        assertTrue(url.encodedPath.contains("root%2F..%2Fp%231%252F%3Fview"))
        assertNull(url.query)
        assertNull(url.fragment)
    }

    @Test
    fun paneAskRejectsBlankAndDotSegmentsBeforeRequest() {
        val api = fakeHub { error("No request expected") }
        listOf("", " ", ".", "..").forEach { pane ->
            assertThrows(IOException::class.java) {
                runBlocking { api.paneAsk(credentials, pane) }
            }
        }
        assertTrue(requests.isEmpty())
    }

    @Test
    fun authAndReconciliationErrorsKeepTheirStatusEvenForPlainText() {
        listOf(401, 404, 409).forEach { status ->
            val api = fakeHub { it.reply(status, "not JSON") }
            val error = assertThrows(HubHttpException::class.java) {
                runBlocking { api.post(credentials, "/api/super/decide", JSONObject().put("id", "e123")) }
            }
            assertEquals(status, error.status)
        }
        assertEquals(3, requests.size)
    }

    @Test
    fun originRejectsCredentialsPathsAndNonHttpsSchemes() {
        assertEquals("https://hub.example.org:8443", canonicalHubOrigin("https://HUB.example.org:8443/"))
        listOf(
            "//hub.example.org",
            "http://hub.example.org",
            "https://user@hub.example.org",
            "https://@hub.example.org",
            "https://hub.example.org/nested",
            "https://hub.example.org/a/..",
            "https://hub.example.org/%2F",
            "https://hub.example.org/?",
            "https://hub.example.org/#",
            "https://hub.example.org\\@other.example.org",
        ).forEach { input ->
            assertThrows(IllegalArgumentException::class.java) { canonicalHubOrigin(input) }
        }
    }

    @Test
    fun sameOriginHttpsRedirectRemainsAuthenticated() = runBlocking {
        val api = fakeHub { request ->
            if (request.url.encodedPath == "/api/session") {
                request.reply(302, "", location = "/api/session-verified")
            } else {
                request.reply(200, """{"ok":true}""")
            }
        }
        api.verifySession(credentials)
        assertEquals(listOf("/api/session", "/api/session-verified"), requests.map { it.url.encodedPath })
        assertTrue(requests.all { it.header("Authorization") == "Bearer ${credentials.token}" })
    }

    @Test
    fun redirectsCannotLeakCredentialsOrRewriteAPostAsAGet() {
        val redirects = listOf(
            "/api/session-verified",
            "http://hub.example.org/api/session",
            "https://other.example.org/api/session",
            "https://hub.example.org:8443/api/session",
            "https://other.example.org@hub.example.org/api/session",
        )
        redirects.forEachIndexed { index, location ->
            val api = fakeHub { it.reply(if (index == 0) 302 else 307, "", location = location) }
            assertThrows(IOException::class.java) {
                runBlocking { api.post(credentials, "/api/super/decide", JSONObject().put("id", "e123")) }
            }
        }
        assertEquals(redirects.size, requests.size)
        assertTrue(requests.all { it.url.host == "hub.example.org" && it.method == "POST" })
    }

    @Test
    fun eventStreamUsesBearerAndParsesSnapshotsVersionAndPings() = runBlocking {
        val api = fakeHub {
            it.reply(
                200,
                ": ping\r\n\r\n" +
                    "event: super\ndata: {\"pending\": []}\n\n" +
                    "event: session-lifecycle\ndata: 42\n\n" +
                    "event: tasks-version\ndata: \"7:deadbeef\"\n\n" +
                    "event: state\ndata: {\ndata: \"ok\":false\ndata: }\n\n",
                contentType = "text/event-stream; charset=utf-8",
            )
        }
        val events = api.events(credentials).toList()
        val request = requests.single()
        assertEquals("/api/events", request.url.encodedPath)
        assertEquals("summary", request.url.queryParameter("workers"))
        assertEquals("0", request.url.queryParameter("entries"))
        assertEquals("text/event-stream", request.header("Accept"))
        assertEquals("Bearer ${credentials.token}", request.header("Authorization"))
        assertEquals(listOf("ping", "super", "session-lifecycle", "tasks-version", "state"), events.map(HubEvent::type))
        assertEquals(0, events[1].data.getJSONArray("pending").length())
        assertEquals(42L, events[2].data.getLong("version"))
        assertEquals("7:deadbeef", events[3].data.getString("version"))
        assertFalse(events[4].data.getBoolean("ok"))
    }

    @Test
    fun eventStreamReturnsUnauthorizedStatus() {
        val api = fakeHub { it.reply(401, """{"error":"unauthorized"}""") }
        val error = assertThrows(HubHttpException::class.java) {
            runBlocking { api.events(credentials).toList() }
        }
        assertEquals(401, error.status)
    }

    @Test
    fun rotateSyncTransportUsesFreshConnectionPoolWhileLeavingWritesUnaffected(): Unit = runBlocking {
        val syncInFlightStarted = CountDownLatch(1)
        val releaseOldSync = CountDownLatch(1)
        val writeInFlightStarted = CountDownLatch(1)
        val releaseWrite = CountDownLatch(1)
        val api = fakeHub { request ->
            when (request.url.encodedPath) {
                "/api/super/memory" -> {
                    syncInFlightStarted.countDown()
                    assertTrue(releaseOldSync.await(5, TimeUnit.SECONDS))
                    request.reply(200, """{"files":[]}""")
                }
                "/api/super/decide" -> {
                    writeInFlightStarted.countDown()
                    assertTrue(releaseWrite.await(5, TimeUnit.SECONDS))
                    request.reply(200, """{"ok":true}""")
                }
                "/api/session" -> request.reply(200, """{"ok":true}""")
                else -> error("Unexpected request: ${request.url.encodedPath}")
            }
        }

        val poolBefore = api.syncConnectionPool()
        val oldSync = async(Dispatchers.IO) { api.get(credentials, "/api/super/memory") }
        val inFlightWrite = async(Dispatchers.IO) { api.submitDecision(credentials, "e123", "同意") }
        assertTrue(syncInFlightStarted.await(5, TimeUnit.SECONDS))
        assertTrue(writeInFlightStarted.await(5, TimeUnit.SECONDS))

        // Rotate sync transport while both an old read-only sync and a decision write are in flight.
        api.rotateSyncTransport()
        val poolAfter = api.syncConnectionPool()
        assertTrue("rotating sync transport must allocate a distinct ConnectionPool", poolBefore !== poolAfter)

        // New reconnect verifySession completes immediately on the fresh transport without waiting
        // on the occupied old sync stream.
        api.verifySession(credentials)

        // Both the in-flight write and the unwinding old sync still finish cleanly without cancellation.
        releaseWrite.countDown()
        inFlightWrite.await()
        releaseOldSync.countDown()
        assertEquals(0, oldSync.await().getJSONArray("files").length())
    }

    @Test
    fun submitDecisionReplyPostsReplyWithoutChoice() = runBlocking {
        val api = fakeHub { request ->
            assertEquals("/api/super/decide", request.url.encodedPath)
            val body = JSONObject(request.bodyText())
            assertEquals("e1", body.getString("id"))
            assertEquals("交给 Collie", body.getString("reply"))
            assertFalse(body.has("choice"))
            request.reply(200, """{"ok":true,"replied":"交给 Collie"}""")
        }
        api.submitDecision(credentials, "e1", choice = null, reply = "交给 Collie")
        assertEquals(1, requests.size)
    }

    @Test
    fun incompleteFrameDoesNotReplaceTheLastSnapshot() {
        val source = Buffer().writeUtf8("event: state\ndata: {\"ok\":true}\n")
        val events = mutableListOf<HubEvent>()
        readHubEvents(source) { events.add(it) }
        assertTrue(events.isEmpty())
    }

    @Test
    fun sseIdleTimeoutTightensOnlyWhenHubAdvertisesHeartbeat() = runBlocking {
        assertEquals(25_000L, sseIdleTimeoutMillis(null))
        assertEquals(25_000L, sseIdleTimeoutMillis(""))
        assertEquals(25_000L, sseIdleTimeoutMillis("bad"))
        assertEquals(25_000L, sseIdleTimeoutMillis("0"))
        assertEquals(25_000L, sseIdleTimeoutMillis("30"))
        assertEquals(15_000L, sseIdleTimeoutMillis("10"))
        assertEquals(20_000L, sseIdleTimeoutMillis("15"))

        // Verify the applied BufferedSource timeout for new Hub (X-Duomu-Heartbeat / legacy X-Collie-Heartbeat: 10) vs old Hub (no header).
        fun captureSourceTimeoutNanos(heartbeatHeader: String?, headerName: String = SSE_HEARTBEAT_HEADER): Long {
            val captured = AtomicLong(-1L)
            val pipe = Pipe(1 shl 14)
            pipe.sink.buffer().use { sink ->
                sink.writeUtf8("event: super\ndata: {\"pending\":[]}\n\n")
                sink.flush()
            }
            val api = fakeHub { request ->
                Response.Builder()
                    .request(request)
                    .protocol(Protocol.HTTP_1_1)
                    .code(200)
                    .message("OK")
                    .apply { if (heartbeatHeader != null) header(headerName, heartbeatHeader) }
                    .body(pipe.source.buffer().asResponseBody("text/event-stream".toMediaType()))
                    .build()
            }
            runBlocking {
                val events = api.events(credentials).toList()
                assertEquals(listOf("super"), events.map(HubEvent::type))
            }
            captured.set(pipe.source.timeout().timeoutNanos())
            return captured.get()
        }

        assertEquals(TimeUnit.SECONDS.toNanos(15), captureSourceTimeoutNanos("10", SSE_HEARTBEAT_HEADER))
        assertEquals(TimeUnit.SECONDS.toNanos(15), captureSourceTimeoutNanos("10", LEGACY_SSE_HEARTBEAT_HEADER))
        assertEquals(TimeUnit.SECONDS.toNanos(25), captureSourceTimeoutNanos(null))

        // Real Pipe timeout enforcement: old Hub (no header, wider timeout) survives a jittered
        // delay that trips the tightened new-Hub timeout.
        val scaledPolicy: (String?) -> Long = { header -> if (header == "10") 120L else 800L }

        fun runDelayedStream(heartbeatHeader: String?): List<HubEvent> = runBlocking {
            val pipe = Pipe(1 shl 14)
            val writer = launch(Dispatchers.IO) {
                pipe.sink.buffer().use { sink ->
                    sink.writeUtf8("event: super\ndata: {\"pending\":[]}\n\n")
                    sink.flush()
                    Thread.sleep(250)
                    sink.writeUtf8(": ping\n\nevent: super\ndata: {\"pending\":[]}\n\n")
                    sink.flush()
                }
            }
            val api = HubApi(
                OkHttpClient.Builder().addInterceptor { chain ->
                    Response.Builder()
                        .request(chain.request())
                        .protocol(Protocol.HTTP_1_1)
                        .code(200)
                        .message("OK")
                        .apply { if (heartbeatHeader != null) header(SSE_HEARTBEAT_HEADER, heartbeatHeader) }
                        .body(pipe.source.buffer().asResponseBody("text/event-stream".toMediaType()))
                        .build()
                }.build(),
                streamIdleTimeoutMillis = scaledPolicy,
            )
            try {
                api.events(credentials).toList()
            } finally {
                writer.cancel()
            }
        }

        // Legacy Hub (no header) receives all frames despite 250ms stall.
        assertEquals(listOf("super", "ping", "super"), runDelayedStream(null).map(HubEvent::type))
        // New Hub advertising 10s heartbeat trips the tightened timeout on the same 250ms stall.
        assertThrows(InterruptedIOException::class.java) { runDelayedStream("10") }
        Unit
    }

    @Test
    fun cancelAutoPickPostsIdAndExposes409AsHttpError() = runBlocking {
        val api = fakeHub { request ->
            when (request.url.encodedPath) {
                "/api/super/auto-pick/cancel" ->
                    request.reply(409, """{"ok":false,"error":"already settled"}""")
                else -> error("Unexpected request: ${request.url.encodedPath}")
            }
        }
        val error = runBlocking {
            try {
                api.cancelAutoPick(credentials, "e7")
                null
            } catch (error: HubHttpException) {
                error
            }
        }
        requireNotNull(error)
        assertEquals(409, error.status)
        val recorded = requests.single()
        assertEquals("POST", recorded.method)
        assertEquals("/api/super/auto-pick/cancel", recorded.url.encodedPath)
        assertEquals("e7", JSONObject(recorded.bodyText()).getString("id"))
    }

    @Test
    fun autoPickReceiptsOmitAfterOnFirstCallAndPaginate() = runBlocking {
        val api = fakeHub { request ->
            when (request.url.encodedPath) {
                "/api/super/auto-picks" -> when (request.url.queryParameter("after")) {
                    null -> request.reply(
                        200,
                        """{"receipts":[{"id":"e1","choice":"B","cursor":1}],"cursor":1,"has_more":true}""",
                    )
                    "1" -> request.reply(
                        200,
                        """{"receipts":[{"id":"e2","choice":"A","cursor":2}],"cursor":2,"has_more":false}""",
                    )
                    else -> error("Unexpected after=${request.url.queryParameter("after")}")
                }
                else -> error("Unexpected request: ${request.url.encodedPath}")
            }
        }
        val first = api.autoPickReceipts(credentials, null)
        assertEquals(1L, requireNotNull(first.cursor))
        val second = api.autoPickReceipts(credentials, 1L)
        assertEquals(listOf("e2"), second.receipts.map { it.id })
        assertNull(requests[0].url.queryParameter("after"))
        assertEquals("1", requests[1].url.queryParameter("after"))
        assertTrue(requests.all { it.header("Authorization") == "Bearer ${credentials.token}" })
    }

    private fun fakeHub(respond: (Request) -> Response): HubApi = HubApi(
        OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            requests.add(request)
            respond(request)
        }.build(),
    )

    private fun Request.bodyText(): String = Buffer().also { body!!.writeTo(it) }.readUtf8()

    private fun Request.reply(
        status: Int,
        body: String,
        location: String? = null,
        contentType: String = "application/json",
    ): Response = Response.Builder()
        .request(this)
        .protocol(Protocol.HTTP_1_1)
        .code(status)
        .message("Test hub response")
        .body(body.toResponseBody(contentType.toMediaType()))
        .apply { if (location != null) header("Location", location) }
        .build()
}
