package io.github.taosama.duomu.sync

import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.HubApi
import io.github.taosama.duomu.data.HubCredentials
import io.github.taosama.duomu.data.HubHttpException
import io.github.taosama.duomu.data.SnapshotParts
import io.github.taosama.duomu.data.activeBlocked
import io.github.taosama.duomu.data.localDayWindow
import io.github.taosama.duomu.data.projectSuperActivity
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
import org.json.JSONObject
import java.io.IOException
import java.time.Instant

internal class HubSnapshotSync(private val api: HubApi) {
    suspend fun readCore(credentials: HubCredentials) = coroutineScope {
        val superView = async { read(credentials, Feed.SUPER) }
        val state = async { read(credentials, Feed.STATE) }
        mapOf(Feed.SUPER to superView.await(), Feed.STATE to state.await())
    }

    suspend fun readOverview(credentials: HubCredentials, onUnauthorized: () -> Unit = {}) =
        readOptionalFeeds(credentials, setOf(Feed.TASKS, Feed.COMPLETED, Feed.INBOX, Feed.TIMERS), onUnauthorized)

    suspend fun readOptionalFeed(
        credentials: HubCredentials,
        feed: Feed,
        onUnauthorized: () -> Unit = {},
    ): JSONObject? = readOptional(onUnauthorized) { read(credentials, feed) }

    suspend fun readOptionalFeeds(
        credentials: HubCredentials,
        feeds: Set<Feed>,
        onUnauthorized: () -> Unit = {},
    ) = coroutineScope {
        feeds.map { feed ->
            async { readOptional(onUnauthorized) { read(credentials, feed) }?.let { feed to it } }
        }.awaitAll().filterNotNull().toMap()
    }

    suspend fun readDetails(
        credentials: HubCredentials,
        dashboard: Dashboard,
        onUnauthorized: () -> Unit = {},
    ) = coroutineScope {
        val asks = async {
            details(dashboard.activeBlocked.take(4).map { it.id }, onUnauthorized) { id ->
                val ask = api.paneAsk(credentials, id)
                JSONObject().apply {
                    ask.opt("asking")?.let { put("asking", it) }
                    ask.opt("sig")?.let { put("sig", it) }
                    ask.optJSONObject("approval")?.let { approval ->
                        put("approval", JSONObject().put("title", approval.optString("title"))
                            .put("question", approval.optString("question")))
                    }
                }
            }
        }
        val deliveries = async {
            val active = dashboard.tasks.sortedByDescending { it.updatedAt }.take(6)
            details(active.map { it.path }, onUnauthorized) { path ->
                api.get(credentials, "/api/super/task/delivery", mapOf("path" to path))
            }
        }
        mapOf(Feed.ASKS to asks.await(), Feed.DELIVERIES to deliveries.await())
    }

    suspend fun read(credentials: HubCredentials, feed: Feed): JSONObject = when (feed) {
        Feed.SUPER -> api.get(credentials, "/api/super", mapOf("workers" to "summary", "entries" to "0"))
        Feed.STATE -> api.get(credentials, "/api/state")
        Feed.TASKS -> api.get(credentials, "/api/super/memory", mapOf("area" to "tasks"))
        Feed.COMPLETED -> localDayWindow(Instant.now()).let {
            api.get(credentials, "/api/super/tasks/completed", mapOf("from" to it.from, "to" to it.to))
        }
        Feed.INBOX -> api.get(credentials, "/api/inbox")
        Feed.TIMERS -> api.get(credentials, "/api/super/timers")
        Feed.ASKS, Feed.DELIVERIES -> error("Read by id")
    }.let { projectPayload(feed, it) }

    private suspend fun details(
        keys: List<String>,
        onUnauthorized: () -> Unit,
        get: suspend (String) -> JSONObject,
    ): JSONObject =
        coroutineScope {
            val pairs = keys.map { key -> async { readOptional(onUnauthorized) { get(key) }?.let { key to it } } }.awaitAll()
            JSONObject(pairs.filterNotNull().toMap())
        }

    private suspend fun <T> readOptional(onUnauthorized: () -> Unit, block: suspend () -> T): T? = try {
        block()
    } catch (e: HubHttpException) {
        if (e.status == 401) onUnauthorized()
        null
    } catch (_: IOException) {
        null // A partial Hub response leaves its previous feed intact.
    }
}

internal fun projectPayload(feed: Feed, payload: JSONObject): JSONObject {
    val keys = when (feed) {
        Feed.SUPER -> {
            if (!payload.has("pending") && !payload.has("entries") && !payload.has("workers") &&
                !payload.has("unread")) throw IOException("Invalid Hub decision snapshot")
            listOf("pending", "workers", "leaders", "workbench")
        }
        Feed.STATE -> listOf("ok", "agents", "machines")
        Feed.TASKS -> listOf("files", "followup", "timezone")
        Feed.COMPLETED -> listOf("tasks")
        Feed.INBOX -> listOf("convs", "channels")
        Feed.TIMERS -> listOf("timers")
        Feed.ASKS, Feed.DELIVERIES -> return payload
    }
    if (feed == Feed.STATE && payload.opt("ok") !is Boolean) throw IOException("Invalid Hub device snapshot")
    if (feed != Feed.SUPER && feed != Feed.STATE && keys.none(payload::has)) {
        throw IOException("Invalid Hub feed snapshot")
    }
    return JSONObject().apply {
        keys.filter(payload::has).forEach { put(it, payload.get(it)) }
        if (feed == Feed.SUPER) put("activity", projectSuperActivity(payload))
    }
}

internal fun CachedSnapshot.project(now: Instant = Instant.now()): Dashboard {
    fun data(feed: Feed) = feeds[feed]?.payload
    fun at(feed: Feed) = feeds[feed]?.receivedAt
    fun objects(feed: Feed): Map<String, JSONObject> {
        val payload = data(feed) ?: return emptyMap()
        return payload.keys().asSequence().mapNotNull { key -> payload.optJSONObject(key)?.let { key to it } }.toMap()
    }
    return SnapshotParts(
        superView = data(Feed.SUPER),
        state = data(Feed.STATE),
        lastGoodState = goodState,
        memory = data(Feed.TASKS),
        completed = data(Feed.COMPLETED),
        inbox = data(Feed.INBOX),
        timers = data(Feed.TIMERS),
        asks = objects(Feed.ASKS),
        deliveries = objects(Feed.DELIVERIES),
        pendingFetchedAt = at(Feed.SUPER),
        stateFetchedAt = goodStateAt,
        tasksFetchedAt = at(Feed.TASKS),
        inboxFetchedAt = at(Feed.INBOX),
        completedFetchedAt = at(Feed.COMPLETED),
        timersFetchedAt = at(Feed.TIMERS),
        asksFetchedAt = at(Feed.ASKS),
    ).project(now)
}
