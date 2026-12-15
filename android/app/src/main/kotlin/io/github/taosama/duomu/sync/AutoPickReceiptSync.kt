package io.github.taosama.duomu.sync

import android.content.Context
import android.util.Log
import androidx.core.content.edit
import io.github.taosama.duomu.data.AutoPickReceipt
import io.github.taosama.duomu.data.AutoPickReceiptPage
import io.github.taosama.duomu.data.AutoPickCursorState
import io.github.taosama.duomu.data.AutoPickReceiptTracker
import io.github.taosama.duomu.data.HubApi
import io.github.taosama.duomu.data.HubCredentials
import io.github.taosama.duomu.data.HubHttpException
import io.github.taosama.duomu.data.cursorLong
import org.json.JSONArray
import org.json.JSONObject

/** Persists the per-Hub receipt cursor and notified decision ids. */
internal interface AutoPickCursorStorage {
    fun load(scope: String): AutoPickCursorState
    fun save(scope: String, state: AutoPickCursorState)
}

internal class AutoPickCursorStore(context: Context) : AutoPickCursorStorage {
    private val preferences = context.applicationContext
        .getSharedPreferences(PREFERENCES, Context.MODE_PRIVATE)

    override fun load(scope: String): AutoPickCursorState {
        val raw = preferences.getString(key(scope), null) ?: return AutoPickCursorState()
        return try {
            val json = JSONObject(raw)
            val seen = json.optJSONArray(KEY_SEEN)?.let { array ->
                (0 until array.length()).mapNotNull { array.optString(it).takeIf(String::isNotBlank) }
            }.orEmpty()
            AutoPickCursorState(
                initialized = json.optBoolean(KEY_INITIALIZED, false),
                cursor = json.cursorLong(KEY_CURSOR),
                seen = seen,
            )
        } catch (error: Exception) {
            Log.w(TAG, "Could not read the auto-pick cursor; re-initializing", error)
            AutoPickCursorState()
        }
    }

    override fun save(scope: String, state: AutoPickCursorState) {
        val json = JSONObject()
            .put(KEY_INITIALIZED, state.initialized)
            .put(KEY_SEEN, JSONArray(state.seen))
        state.cursor?.let { json.put(KEY_CURSOR, it) }
        preferences.edit { putString(key(scope), json.toString()) }
    }

    fun clear() {
        preferences.edit { clear() }
    }

    private fun key(scope: String) = "cursor:$scope"

    private companion object {
        const val PREFERENCES = "collie_auto_pick"
        const val KEY_INITIALIZED = "initialized"
        const val KEY_CURSOR = "cursor"
        const val KEY_SEEN = "seen"
        const val TAG = "DuomuSync"
    }
}

/**
 * Pages the bounded receipt feed. The first contact only adopts the latest cursor and never
 * replays history; afterwards it follows `after` cursors and dedupes by decision id.
 * A 404 marks the Hub as lacking the feed for this process; other HTTP/IO errors propagate.
 */
internal class AutoPickReceiptSyncer(
    private val api: HubApi,
    private val storage: AutoPickCursorStorage,
    private val maxPages: Int = MAX_PAGES_PER_POLL,
) {
    private val unavailableScopes = mutableSetOf<String>()

    suspend fun poll(credentials: HubCredentials, scope: String): List<AutoPickReceipt> {
        if (scope in unavailableScopes) return emptyList()
        return try {
            pollWith(scope) { after -> api.autoPickReceipts(credentials, after) }
        } catch (error: HubHttpException) {
            if (error.status == 404) {
                unavailableScopes += scope
                Log.i(TAG, "Hub has no auto-pick receipt feed; skipping until process restart")
                emptyList()
            } else {
                throw error
            }
        }
    }

    /** Core paging loop; [fetchPage] is injectable for tests. */
    internal suspend fun pollWith(
        scope: String,
        fetchPage: suspend (after: Long?) -> AutoPickReceiptPage,
    ): List<AutoPickReceipt> {
        val tracker = AutoPickReceiptTracker(storage.load(scope))
        if (!tracker.initialized) {
            val page = fetchPage(null)
            tracker.initialize(page)
            storage.save(scope, tracker.state())
            return emptyList()
        }
        val fresh = mutableListOf<AutoPickReceipt>()
        var pages = 0
        while (pages++ < maxPages) {
            val after = tracker.cursor
            val page = fetchPage(after)
            fresh += tracker.ingest(page)
            if (!page.hasMore) break
            if (tracker.cursor == null || tracker.cursor == after) break
        }
        // Commit only after the whole catch-up succeeds. If a later page fails,
        // retrying must be able to return earlier receipts that were never toasted.
        storage.save(scope, tracker.state())
        return fresh
    }

    private companion object {
        const val TAG = "DuomuSync"
        const val MAX_PAGES_PER_POLL = 20
    }
}
