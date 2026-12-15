package io.github.taosama.duomu.data

import java.io.IOException
import java.net.URI
import java.net.URISyntaxException
import java.util.Locale
import java.util.concurrent.TimeUnit
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException
import kotlinx.coroutines.channels.awaitClose
import kotlinx.coroutines.channels.trySendBlocking
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.callbackFlow
import kotlinx.coroutines.suspendCancellableCoroutine
import okhttp3.Call
import okhttp3.Callback
import okhttp3.ConnectionPool
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.Interceptor
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.Response
import okio.BufferedSink
import okio.BufferedSource
import org.json.JSONException
import org.json.JSONObject

data class HubCredentials(val origin: String, val deviceId: String, val token: String) {
    override fun toString() = "HubCredentials"
}

data class HubEvent(val type: String, val data: JSONObject)
class HubHttpException(val status: Int) : IOException("Hub HTTP $status")

fun canonicalHubOrigin(input: String): String {
    val value = input.trim()
    val uri = try {
        URI(value)
    } catch (_: URISyntaxException) {
        throw IllegalArgumentException("Invalid Hub HTTPS origin")
    }
    val url = value.toHttpUrlOrNull()
    require(
        url != null && url.isHttps && !uri.isOpaque &&
            (uri.rawPath.isNullOrEmpty() || uri.rawPath == "/") &&
            uri.rawAuthority?.contains('@') == false && uri.rawQuery == null && uri.rawFragment == null
    ) {
        "The Hub origin must be HTTPS with a host and optional port"
    }
    return url.toString().removeSuffix("/")
}

internal fun parsePairingLink(input: String): Pair<String, String> {
    val value = input.trim()
    val uri = try {
        URI(value)
    } catch (_: URISyntaxException) {
        throw IllegalArgumentException("Invalid pairing link")
    }
    require(uri.rawPath.isNullOrEmpty() || uri.rawPath == "/")
    val origin = canonicalHubOrigin("${uri.scheme}://${uri.rawAuthority.orEmpty()}")
    val codes = value.toHttpUrl().queryParameterValues("pair")
    val code = codes.singleOrNull()?.trim().orEmpty()
    require(code.isNotEmpty())
    return origin to code.uppercase(Locale.ROOT)
}

class HubApi internal constructor(
    private val baseClient: OkHttpClient,
    private val streamIdleTimeoutMillis: (String?) -> Long = ::sseIdleTimeoutMillis,
) {
    constructor() : this(OkHttpClient(), ::sseIdleTimeoutMillis)

    private class SyncTransport(
        val pool: ConnectionPool,
        val rest: OkHttpClient,
        val streaming: OkHttpClient,
    )

    // Write requests (pair/revoke/decision submit) stay on a dedicated client so rotating the
    // read-only sync connection pool on network transitions never disrupts in-flight writes.
    private val writes = baseClient.newBuilder()
        .followRedirects(false)
        .followSslRedirects(false)
        .retryOnConnectionFailure(false)
        .callTimeout(REST_TIMEOUT_SECONDS, TimeUnit.SECONDS)
        .apply { interceptors().add(0, Interceptor(::followHubRedirects)) }
        .build()

    @Volatile
    private var syncTransport: SyncTransport = newSyncTransport()

    private fun newSyncTransport(): SyncTransport {
        val pool = ConnectionPool()
        val rest = baseClient.newBuilder()
            .connectionPool(pool)
            .followRedirects(false)
            .followSslRedirects(false)
            .retryOnConnectionFailure(false)
            .callTimeout(REST_TIMEOUT_SECONDS, TimeUnit.SECONDS)
            .apply { interceptors().add(0, Interceptor(::followHubRedirects)) }
            .build()
        val streaming = rest.newBuilder()
            .callTimeout(0, TimeUnit.SECONDS)
            .readTimeout(STREAM_LEGACY_IDLE_TIMEOUT_SECONDS, TimeUnit.SECONDS)
            .build()
        return SyncTransport(pool, rest, streaming)
    }

    internal fun syncConnectionPool(): ConnectionPool = syncTransport.pool

    /**
     * Rotates the read-only sync connection pool to a new network generation so subsequent
     * verify/SSE/overview requests cannot reuse an HTTP/2 connection still occupied by an older
     * in-flight call on a dead interface.
     */
    internal fun rotateSyncTransport() {
        val previous = syncTransport
        syncTransport = newSyncTransport()
        previous.pool.evictAll()
        writes.connectionPool.evictAll()
    }

    suspend fun pair(origin: String, code: String, name: String): HubCredentials {
        val address = canonicalHubOrigin(origin)
        val body = JSONObject()
            .put("code", code.trim())
            .put("kind", "browser")
            .put("name", name.trim().ifEmpty { "Duomu Android" })
            .put("os", "android")
            .put("want_token", true)
        val reply = execute(writes, request(address, "/api/pair", body = body))
        val deviceId = reply.opt("id") as? String
        val token = reply.opt("token") as? String
        if (!reply.optBoolean("ok") || deviceId == null || !DEVICE_ID.matches(deviceId) ||
            token.isNullOrBlank() || token.any { it.code !in 33..126 }
        ) {
            throw IOException("The Hub returned invalid pairing credentials")
        }
        val credentials = HubCredentials(address, deviceId, token)
        verifySession(credentials)
        return credentials
    }

    suspend fun verifySession(credentials: HubCredentials) {
        if (!get(credentials, "/api/session").optBoolean("ok")) {
            throw IOException("The Hub did not verify the paired session")
        }
    }

    suspend fun get(
        credentials: HubCredentials,
        path: String,
        query: Map<String, String> = emptyMap(),
    ): JSONObject = execute(syncTransport.rest, request(credentials.origin, path, credentials.token, query))

    suspend fun post(credentials: HubCredentials, path: String, body: JSONObject): JSONObject =
        execute(writes, request(credentials.origin, path, credentials.token, body = body))

    internal suspend fun decision(credentials: HubCredentials, id: String): JSONObject =
        get(credentials, "/api/super/decision", mapOf("id" to id))

    internal suspend fun submitDecision(
        credentials: HubCredentials,
        id: String,
        choice: String?,
        reply: String? = null,
    ) {
        val body = JSONObject().put("id", id)
        if (reply != null) body.put("reply", reply)
        else if (choice != null) body.put("choice", choice)
        if (!post(credentials, "/api/super/decide", body).optBoolean("ok")) {
            throw IOException("Hub did not confirm the decision")
        }
    }

    /**
     * Cancels a scheduled auto-pick. A 200 confirms cancellation; a 409 means the Hub already
     * settled the decision and the caller must reconcile from the authoritative snapshot.
     */
    internal suspend fun cancelAutoPick(credentials: HubCredentials, id: String) {
        val reply = post(credentials, "/api/super/auto-pick/cancel", JSONObject().put("id", id))
        if (!reply.optBoolean("ok", true)) {
            throw IOException("Hub did not confirm the auto-pick cancellation")
        }
    }

    internal suspend fun autoPickReceipts(
        credentials: HubCredentials,
        after: Long?,
    ): AutoPickReceiptPage {
        val query = if (after == null) emptyMap() else mapOf("after" to after.toString())
        return parseAutoPickReceiptPage(get(credentials, "/api/super/auto-picks", query))
    }

    suspend fun paneAsk(credentials: HubCredentials, paneId: String): JSONObject {
        if (paneId.isBlank() || paneId == "." || paneId == "..") {
            throw IOException("The Hub returned an invalid pane identifier")
        }
        return execute(
            syncTransport.rest,
            request(credentials.origin, listOf("api", "panes", paneId, "ask"), credentials.token),
        )
    }

    suspend fun revoke(credentials: HubCredentials) {
        require(DEVICE_ID.matches(credentials.deviceId)) { "Invalid device identifier" }
        if (!post(credentials, "/api/devices/${credentials.deviceId}/delete", JSONObject()).optBoolean("ok")) {
            throw IOException("The Hub did not confirm unpairing")
        }
    }

    fun events(credentials: HubCredentials): Flow<HubEvent> = callbackFlow {
        val request = request(
            credentials.origin,
            "/api/events",
            credentials.token,
            mapOf("workers" to "summary", "entries" to "0"),
            accept = "text/event-stream",
        )
        val call = syncTransport.streaming.newCall(request)
        call.enqueue(object : Callback {
            override fun onFailure(call: Call, e: IOException) {
                close(e)
            }

            override fun onResponse(call: Call, response: Response) {
                try {
                    response.use {
                        val body = successfulBody(it)
                        val mediaType = body.contentType()
                        if (mediaType?.type != "text" || mediaType.subtype != "event-stream") {
                            throw IOException("The Hub did not respond with an event stream")
                        }
                        val source = body.source()
                        source.timeout().timeout(
                            streamIdleTimeoutMillis(
                                it.header(SSE_HEARTBEAT_HEADER) ?: it.header(LEGACY_SSE_HEARTBEAT_HEADER),
                            ),
                            TimeUnit.MILLISECONDS,
                        )
                        readHubEvents(source) { event -> trySendBlocking(event).isSuccess }
                    }
                    close()
                } catch (error: IOException) {
                    close(error)
                }
            }
        })
        awaitClose { call.cancel() }
    }

    private suspend fun execute(client: OkHttpClient, request: Request): JSONObject = suspendCancellableCoroutine { continuation ->
        val call = client.newCall(request)
        continuation.invokeOnCancellation { call.cancel() }
        call.enqueue(object : Callback {
            override fun onFailure(call: Call, e: IOException) {
                continuation.resumeWithException(e)
            }

            override fun onResponse(call: Call, response: Response) {
                try {
                    val json = response.use { parseObject(successfulBody(it).string()) }
                    continuation.resume(json)
                } catch (error: IOException) {
                    continuation.resumeWithException(error)
                }
            }
        })
    }

    private fun request(
        origin: String,
        path: String,
        token: String? = null,
        query: Map<String, String> = emptyMap(),
        body: JSONObject? = null,
        accept: String = "application/json",
    ): Request {
        val segments = path.removePrefix("/").split('/')
        require(path.startsWith("/api/") && segments.none { it == "." || it == ".." })
        return request(origin, segments, token, query, body, accept)
    }

    private fun request(
        origin: String,
        segments: List<String>,
        token: String?,
        query: Map<String, String> = emptyMap(),
        body: JSONObject? = null,
        accept: String = "application/json",
    ): Request {
        val url = canonicalHubOrigin(origin).toHttpUrl().newBuilder()
            .apply {
                segments.forEach { addPathSegment(it) }
                query.forEach { (name, value) -> addQueryParameter(name, value) }
            }
            .build()
        return Request.Builder().url(url).header("Accept", accept).apply {
            if (token != null) header("Authorization", "Bearer $token")
            if (body != null) post(HubWrite(body))
        }.build()
    }

    private companion object {
        const val REST_TIMEOUT_SECONDS = 20L
        val DEVICE_ID = Regex("[a-z0-9-]+")
    }
}

internal const val SSE_HEARTBEAT_HEADER = "X-Duomu-Heartbeat"
internal const val LEGACY_SSE_HEARTBEAT_HEADER = "X-Collie-Heartbeat"
internal const val STREAM_LEGACY_IDLE_TIMEOUT_SECONDS = 25L
private const val STREAM_HEARTBEAT_MARGIN_SECONDS = 5L
private const val MAX_NEGOTIATED_HEARTBEAT_SECONDS = 20L

/**
 * Tightens the SSE idle read timeout (e.g. 15s for a 10s heartbeat) only when the Hub explicitly
 * advertises its heartbeat interval; older Hubs without the header retain the 25s margin.
 */
internal fun sseIdleTimeoutMillis(heartbeatHeader: String?): Long {
    val seconds = heartbeatHeader?.trim()?.toLongOrNull()
    if (seconds == null || seconds !in 1L..MAX_NEGOTIATED_HEARTBEAT_SECONDS) {
        return TimeUnit.SECONDS.toMillis(STREAM_LEGACY_IDLE_TIMEOUT_SECONDS)
    }
    val timeoutSeconds = (seconds + STREAM_HEARTBEAT_MARGIN_SECONDS)
        .coerceAtMost(STREAM_LEGACY_IDLE_TIMEOUT_SECONDS)
    return TimeUnit.SECONDS.toMillis(timeoutSeconds)
}

private class HubWrite(body: JSONObject) : RequestBody() {
    private val bytes = body.toString().encodeToByteArray()

    // A response may be lost after the Hub applies a write. Reconcile before trying again.
    override fun isOneShot() = true
    override fun contentType() = "application/json; charset=utf-8".toMediaType()
    override fun contentLength() = bytes.size.toLong()
    override fun writeTo(sink: BufferedSink) {
        sink.write(bytes)
    }
}

private fun successfulBody(response: Response): okhttp3.ResponseBody {
    if (!response.isSuccessful) throw HubHttpException(response.code)
    return response.body ?: throw IOException("The Hub response was empty")
}

private fun parseObject(value: String): JSONObject = try {
    JSONObject(value)
} catch (_: JSONException) {
    throw IOException("The Hub returned invalid JSON")
}

private const val MAX_HUB_REDIRECTS = 3
private val HUB_REDIRECT_CODES = setOf(301, 302, 303, 307, 308)

private fun followHubRedirects(chain: Interceptor.Chain): Response {
    var request = chain.request()
    repeat(MAX_HUB_REDIRECTS) {
        val response = chain.proceed(request)
        val location = response.header("Location")
        if (response.code !in HUB_REDIRECT_CODES || location == null) return response
        response.close()
        val next = request.url.resolve(location)
        if (next == null || !sameHttpsOrigin(request.url, next) || !next.encodedPath.startsWith("/api/") ||
            request.method != "GET" && response.code !in setOf(307, 308)
        ) {
            throw IOException("The Hub redirected to an unauthorized URL")
        }
        request = request.newBuilder().url(next).build()
    }
    val response = chain.proceed(request)
    if (response.code !in HUB_REDIRECT_CODES) return response
    response.close()
    throw IOException("Too many Hub redirects")
}

private fun sameHttpsOrigin(from: HttpUrl, to: HttpUrl): Boolean =
    from.isHttps && to.isHttps && from.host == to.host && from.port == to.port &&
        to.encodedUsername.isEmpty() && to.encodedPassword.isEmpty()

private const val MAX_EVENT_LENGTH = 4 * 1024 * 1024

internal fun readHubEvents(source: BufferedSource, emit: (HubEvent) -> Boolean) {
    var type = ""
    val data = StringBuilder()
    while (!source.exhausted()) {
        val line = source.readUtf8LineStrict(MAX_EVENT_LENGTH.toLong())
        when {
            line.isEmpty() -> {
                val event = when {
                    data.isEmpty() -> null
                    type == "super" || type == "state" -> HubEvent(type, parseObject(data.toString()))
                    type == "session-lifecycle" -> {
                        val version = data.toString().trim().toLongOrNull()
                            ?: throw IOException("The Hub returned an invalid session version")
                        HubEvent(type, JSONObject().put("version", version))
                    }
                    type == "tasks-version" -> {
                        val raw = data.toString().trim()
                        val version = if (raw.length >= 2 && raw.startsWith("\"") && raw.endsWith("\"")) {
                            raw.substring(1, raw.length - 1)
                        } else {
                            raw
                        }
                        if (version.isEmpty()) null else HubEvent(type, JSONObject().put("version", version))
                    }
                    else -> null
                }
                if (event != null && !emit(event)) return
                type = ""
                data.clear()
            }
            line.startsWith(":") -> if (!emit(HubEvent("ping", JSONObject()))) return
            line.startsWith("event:") -> type = line.removePrefix("event:").removePrefix(" ")
            line.startsWith("data:") -> {
                if (data.length + line.length > MAX_EVENT_LENGTH) throw IOException("The Hub event was too large")
                data.appendLine(line.removePrefix("data:").removePrefix(" "))
            }
        }
    }
}
