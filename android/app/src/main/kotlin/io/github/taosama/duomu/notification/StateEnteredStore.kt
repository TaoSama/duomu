package io.github.taosama.duomu.notification

import android.content.Context
import org.json.JSONException
import org.json.JSONObject
import java.time.Duration
import java.time.Instant

internal val anomalyExclusiveWindow: Duration = Duration.ofMinutes(15)

/**
 * Persists the first-seen timestamp (`enteredAt`) of each active anomaly per paired Hub scope so
 * the 15-minute exclusive anomaly island window survives reconnects and process restarts without
 * resetting.
 */
internal class StateEnteredStore(context: Context) {
    private val preferences = context.applicationContext
        .getSharedPreferences("collie_state_entered", Context.MODE_PRIVATE)

    private var boundScope: String? = null
    private var entries: MutableMap<String, Long> = linkedMapOf()

    @Synchronized
    fun sync(scope: String, activeKeys: Set<String>, now: Instant): Map<String, Instant> {
        ensureScope(scope)
        var changed = false
        val iterator = entries.entries.iterator()
        while (iterator.hasNext()) {
            if (iterator.next().key !in activeKeys) {
                iterator.remove()
                changed = true
            }
        }
        val nowMs = now.toEpochMilli()
        activeKeys.forEach { key ->
            if (key !in entries) {
                entries[key] = nowMs
                changed = true
            }
        }
        if (changed) persist(scope)
        return entries.mapValues { (_, epochMs) -> Instant.ofEpochMilli(epochMs) }
    }

    @Synchronized
    fun clear() {
        boundScope = null
        entries.clear()
        preferences.edit().clear().apply()
    }

    private fun ensureScope(scope: String) {
        if (boundScope == scope) return
        boundScope = scope
        entries = linkedMapOf()
        val storedScope = preferences.getString(KEY_SCOPE, null)
        if (storedScope != scope) {
            preferences.edit().putString(KEY_SCOPE, scope).remove(KEY_ENTRIES).apply()
            return
        }
        val raw = preferences.getString(KEY_ENTRIES, null) ?: return
        try {
            val obj = JSONObject(raw)
            obj.keys().forEach { key ->
                val value = obj.optLong(key, -1L)
                if (value >= 0L) entries[key] = value
            }
        } catch (_: JSONException) {
            entries.clear()
        }
    }

    private fun persist(scope: String) {
        val obj = JSONObject()
        entries.forEach { (key, value) -> obj.put(key, value) }
        preferences.edit()
            .putString(KEY_SCOPE, scope)
            .putString(KEY_ENTRIES, obj.toString())
            .apply()
    }

    companion object {
        private const val KEY_SCOPE = "scope"
        private const val KEY_ENTRIES = "entries"

        /**
         * An anomaly retains exclusive red-capsule priority while inside the 15-minute window, or
         * past 15 minutes if no task has newer progress after `enteredAt + 15m`.
         */
        fun isExclusive(
            enteredAt: Instant,
            now: Instant,
            latestTaskUpdatedAt: Instant?,
        ): Boolean {
            val deadline = enteredAt.plus(anomalyExclusiveWindow)
            if (now.isBefore(deadline)) return true
            return latestTaskUpdatedAt == null || !latestTaskUpdatedAt.isAfter(deadline)
        }

        /** Next scheduled transition timestamp when [enteredAt] exits the 15-minute window. */
        fun nextTransitionAt(enteredAt: Instant, now: Instant): Instant? {
            val deadline = enteredAt.plus(anomalyExclusiveWindow)
            return deadline.takeIf { now.isBefore(it) }
        }
    }
}
