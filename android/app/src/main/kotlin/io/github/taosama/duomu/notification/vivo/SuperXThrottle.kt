package io.github.taosama.duomu.notification.vivo

import android.content.Context
import java.time.Duration
import java.time.Instant

internal val SUPERX_THROTTLE_WINDOW: Duration = Duration.ofSeconds(10)
internal val SUPERX_MAX_SESSION_DURATION: Duration = Duration.ofHours(7).plusMinutes(55)

internal enum class SuperXThrottleDecision {
    POST_NOW,
    THROTTLED,
    HANDOFF_EXPIRED,
}

/**
 * Enforces vivo SuperX 4101's 10-second update throttle window and 8-hour continuous-session
 * ceiling (proactively handing off to id=2 at 7h 55m).
 *
 * The session start timestamp and expired flag are persisted per scope in SharedPreferences so
 * network reconnects, process restarts, or FGS recreations can never reset the 8-hour ceiling.
 * Only a legitimate activity boundary (returning from idle, or a brand-new decision/reply/anomaly)
 * resets an expired session for a fresh CREATE.
 */
internal class SuperXThrottle(
    context: Context,
    private val nowProvider: () -> Instant = Instant::now,
) {
    private val preferences = context.applicationContext
        .getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    private var boundScope: String? = null
    private var sessionStartedAt: Instant? = null
    private var sessionExpired: Boolean = false
    private var lastPostedAt: Instant? = null
    private var hasPendingFlush: Boolean = false

    @Synchronized
    fun evaluate(
        scope: String,
        isNewActivityBoundary: Boolean = false,
        now: Instant = nowProvider(),
    ): SuperXThrottleDecision {
        ensureScope(scope)
        if (sessionExpired) {
            if (!isNewActivityBoundary) return SuperXThrottleDecision.HANDOFF_EXPIRED
            resetSessionLocked(scope, now)
        }
        val started = sessionStartedAt ?: now.also {
            sessionStartedAt = it
            persistLocked(scope)
        }
        if (!now.isBefore(started.plus(SUPERX_MAX_SESSION_DURATION))) {
            sessionExpired = true
            hasPendingFlush = false
            persistLocked(scope)
            return SuperXThrottleDecision.HANDOFF_EXPIRED
        }
        val posted = lastPostedAt
        if (posted != null && now.isBefore(posted.plus(SUPERX_THROTTLE_WINDOW))) {
            hasPendingFlush = true
            return SuperXThrottleDecision.THROTTLED
        }
        return SuperXThrottleDecision.POST_NOW
    }

    @Synchronized
    fun recordPosted(scope: String, now: Instant = nowProvider()) {
        ensureScope(scope)
        if (sessionStartedAt == null) {
            sessionStartedAt = now
            persistLocked(scope)
        }
        lastPostedAt = now
        hasPendingFlush = false
    }

    /**
     * Clears the 8-hour window ONLY on a real idle boundary (zero pending, zero reply, zero
     * anomaly, zero running) or unpair/clear. Never call on disconnect/offline/stale.
     */
    @Synchronized
    fun onIdleBoundary() {
        val scope = boundScope ?: preferences.getString(KEY_SCOPE, null)
        sessionStartedAt = null
        sessionExpired = false
        lastPostedAt = null
        hasPendingFlush = false
        if (scope != null) {
            preferences.edit()
                .putString(KEY_SCOPE, scope)
                .remove(KEY_STARTED_AT)
                .putBoolean(KEY_EXPIRED, false)
                .apply()
        } else {
            preferences.edit().clear().apply()
        }
    }

    /** Offline/stale withdraws the island card without resetting the 8-hour ceiling. */
    @Synchronized
    fun onTransientWithdraw() {
        hasPendingFlush = false
    }

    /** Debug-only helper (called by `src/debug` receiver) to rehearse 8h handoff on device. */
    @Synchronized
    fun forceExpire(scope: String? = null) {
        val effectiveScope = scope ?: boundScope ?: preferences.getString(KEY_SCOPE, null) ?: return
        ensureScope(effectiveScope)
        sessionExpired = true
        hasPendingFlush = false
        persistLocked(effectiveScope)
    }

    @Synchronized
    fun isExpired(scope: String): Boolean {
        ensureScope(scope)
        return sessionExpired
    }

    @Synchronized
    fun isExpiredOrDue(scope: String, now: Instant = nowProvider()): Boolean {
        ensureScope(scope)
        if (sessionExpired) return true
        val started = sessionStartedAt ?: return false
        return !now.isBefore(started.plus(SUPERX_MAX_SESSION_DURATION))
    }

    @Synchronized
    fun nextScheduledAt(scope: String, now: Instant = nowProvider()): Instant? {
        ensureScope(scope)
        if (sessionExpired) return null
        val flushAt = lastPostedAt?.takeIf { hasPendingFlush }
            ?.plus(SUPERX_THROTTLE_WINDOW)
            ?.takeIf { now.isBefore(it) }
        val expiryAt = sessionStartedAt
            ?.plus(SUPERX_MAX_SESSION_DURATION)
            ?.takeIf { now.isBefore(it) }
        return listOfNotNull(flushAt, expiryAt).minOrNull()
    }

    @Synchronized
    fun clearAll() {
        boundScope = null
        sessionStartedAt = null
        sessionExpired = false
        lastPostedAt = null
        hasPendingFlush = false
        preferences.edit().clear().apply()
    }

    private fun ensureScope(scope: String) {
        val storedScope = preferences.getString(KEY_SCOPE, null)
        if (storedScope != scope) {
            boundScope = scope
            sessionStartedAt = null
            sessionExpired = false
            lastPostedAt = null
            hasPendingFlush = false
            preferences.edit()
                .putString(KEY_SCOPE, scope)
                .remove(KEY_STARTED_AT)
                .putBoolean(KEY_EXPIRED, false)
                .apply()
            return
        }
        boundScope = scope
        // Re-read persisted expiry/start so debug receiver or restarted instances stay in sync.
        val startedMs = preferences.getLong(KEY_STARTED_AT, -1L)
        sessionStartedAt = if (startedMs >= 0L) Instant.ofEpochMilli(startedMs) else null
        sessionExpired = preferences.getBoolean(KEY_EXPIRED, false)
    }

    private fun resetSessionLocked(scope: String, now: Instant) {
        sessionStartedAt = now
        sessionExpired = false
        lastPostedAt = null
        hasPendingFlush = false
        persistLocked(scope)
    }

    private fun persistLocked(scope: String) {
        val edit = preferences.edit()
            .putString(KEY_SCOPE, scope)
            .putBoolean(KEY_EXPIRED, sessionExpired)
        val started = sessionStartedAt
        if (started != null) {
            edit.putLong(KEY_STARTED_AT, started.toEpochMilli())
        } else {
            edit.remove(KEY_STARTED_AT)
        }
        edit.apply()
    }

    companion object {
        private const val PREFS_NAME = "collie_superx_throttle"
        private const val KEY_SCOPE = "scope"
        private const val KEY_STARTED_AT = "started_at_ms"
        private const val KEY_EXPIRED = "expired"
    }
}
