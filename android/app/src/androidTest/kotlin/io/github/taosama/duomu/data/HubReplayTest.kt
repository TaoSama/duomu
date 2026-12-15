package io.github.taosama.duomu.data

import android.util.Base64
import androidx.test.platform.app.InstrumentationRegistry
import kotlinx.coroutines.flow.take
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class HubReplayTest {
    @Test
    fun recordedHubEventsReachAndroidClient() = runBlocking {
        val encoded = requireNotNull(InstrumentationRegistry.getArguments().getString("hubRecording"))
        val frames = Base64.decode(encoded, Base64.DEFAULT).decodeToString()
            .lineSequence().filter { it.isNotBlank() }.map { JSONObject(it) }
            .filter { it.has("event") }.toList()
        val cert = HeldCertificate.Builder().addSubjectAlternativeName("localhost").build()
        val tls = HandshakeCertificates.Builder().heldCertificate(cert).build()
        val clientTls = HandshakeCertificates.Builder().addTrustedCertificate(cert.certificate).build()
        val client = OkHttpClient.Builder()
            .sslSocketFactory(clientTls.sslSocketFactory(), clientTls.trustManager).build()

        MockWebServer().use { hub ->
            hub.protocols = listOf(Protocol.HTTP_1_1)
            hub.useHttps(tls.sslSocketFactory(), false)
            hub.start()
            hub.enqueue(
                MockResponse()
                    .setHeader("Content-Type", "text/event-stream")
                    .setChunkedBody(frames.joinToString("") { frame ->
                        "event: ${frame.getString("event")}\ndata: ${frame.getJSONObject("payload")}\n\n"
                    }, 127),
            )
            val api = HubApi(client)
            val origin = hub.url("/").newBuilder().host("localhost").build().toString().trimEnd('/')
            val credentials = HubCredentials(origin, "fixture-android", "fixture-token")
            val events = withTimeout(10_000) { api.events(credentials).take(frames.size).toList() }
            assertEquals(listOf("super", "state", "super"), events.map { it.type })
            assertTrue(events.first().data.toString().contains("Fixture: snapshot is ready"))
            assertTrue(events.last().data.toString().contains("Fixture: update arrived over SSE"))
            val request = hub.takeRequest()
            assertEquals("/api/events?workers=summary&entries=0", request.path)
            assertEquals("Bearer fixture-token", request.getHeader("Authorization"))
        }
    }
}
