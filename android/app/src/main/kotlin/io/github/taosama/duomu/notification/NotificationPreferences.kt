package io.github.taosama.duomu.notification

import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.core.content.edit
import java.security.MessageDigest
import java.time.Instant
import java.util.HexFormat
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow

private const val PREFS = "notification_preferences"
private const val LIVE = "live"
private const val LIVE_RUNNING = "live_running"
private const val REMINDERS = "reminders"
private const val KEEP_ALIVE = "keep_alive"
private const val LEGACY_FOLLOWED = "followed"
private const val SCOPE = "scope"
private const val DISMISSED = "dismissed"
private const val DISMISS_ACTION = "io.github.taosama.collie.action.DISMISS_NOTIFICATION"
private const val DISMISS_SCHEME = "collie-notification"
private const val EXPIRES_AT = "expiresAt"
private val dismissRef = Regex("[a-f0-9]{64}")
private val preferencesLock = Any()

internal class NotificationPreferences(context: Context) {
    private val prefs = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
    private val mutableSettings = MutableStateFlow(loadSettings())

    init {
        if (prefs.contains(LEGACY_FOLLOWED)) prefs.edit { remove(LEGACY_FOLLOWED) }
    }
    val settings = mutableSettings.asStateFlow()

    private fun loadSettings() = NotificationSettings(
        liveEnabled = prefs.getBoolean(LIVE, true),
        liveRunningEnabled = prefs.getBoolean(LIVE_RUNNING, true),
        remindersEnabled = prefs.getBoolean(REMINDERS, true),
        keepAliveEnabled = prefs.getBoolean(KEEP_ALIVE, true),
    )

    fun setLiveEnabled(enabled: Boolean) = synchronized(preferencesLock) {
        prefs.edit { putBoolean(LIVE, enabled) }
        mutableSettings.value = loadSettings()
    }

    fun setLiveRunningEnabled(enabled: Boolean) = synchronized(preferencesLock) {
        prefs.edit { putBoolean(LIVE_RUNNING, enabled) }
        mutableSettings.value = loadSettings()
    }

    fun setRemindersEnabled(enabled: Boolean) = synchronized(preferencesLock) {
        prefs.edit { putBoolean(REMINDERS, enabled) }
        mutableSettings.value = loadSettings()
    }

    fun setKeepAliveEnabled(enabled: Boolean) = synchronized(preferencesLock) {
        prefs.edit { putBoolean(KEEP_ALIVE, enabled) }
        mutableSettings.value = loadSettings()
    }

    fun bind(scope: String): Set<String> = synchronized(preferencesLock) {
        val previous = prefs.getString(SCOPE, null)
        if (previous != scope) {
            prefs.edit {
                putString(SCOPE, scope)
                remove(DISMISSED)
            }
            mutableSettings.value = loadSettings()
        }
        prefs.getStringSet(DISMISSED, null).orEmpty().toSet()
    }

    fun forgetSession() = synchronized(preferencesLock) {
        prefs.edit { remove(SCOPE).remove(DISMISSED) }
        mutableSettings.value = loadSettings()
    }
}

internal fun noticeDigest(value: String): String =
    HexFormat.of().formatHex(MessageDigest.getInstance("SHA-256").digest(value.toByteArray(Charsets.UTF_8)))

internal fun deleteIntent(
    context: Context,
    scope: String,
    ref: String,
    expiresAt: Instant? = null,
): PendingIntent {
    val uri = Uri.Builder().scheme(DISMISS_SCHEME).authority("dismiss")
        .appendPath(scope).appendPath(ref)
        .apply { expiresAt?.let { appendQueryParameter(EXPIRES_AT, it.toEpochMilli().toString()) } }
        .build()
    val intent = Intent(context, DismissedNotificationReceiver::class.java)
        .setAction(DISMISS_ACTION)
        .setData(uri)
    return PendingIntent.getBroadcast(context, 0, intent, PendingIntent.FLAG_IMMUTABLE)
}

internal fun handleDismissIntent(context: Context, intent: Intent, now: Instant = Instant.now()) {
    if (intent.action != DISMISS_ACTION) return
    val uri = intent.data ?: return
    if (uri.scheme != DISMISS_SCHEME || uri.authority != "dismiss") return
    val path = uri.pathSegments
    if (path.size != 2 || !dismissRef.matches(path[1])) return
    val rawExpiresAt = uri.getQueryParameter(EXPIRES_AT)
    if (rawExpiresAt != null) {
        val expiresAt = rawExpiresAt.toLongOrNull() ?: return
        // NotificationManagerService also fires deleteIntent on REASON_TIMEOUT; only record
        // dismissals that occurred before the notification's scheduled timeout deadline.
        if (now.toEpochMilli() >= expiresAt) return
    }
    synchronized(preferencesLock) {
        val prefs = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        if (prefs.getString(SCOPE, null) != path[0]) return
        val dismissed = prefs.getStringSet(DISMISSED, null).orEmpty()
        prefs.edit { putStringSet(DISMISSED, dismissed + path[1]) }
    }
}

class DismissedNotificationReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        handleDismissIntent(context, intent)
    }
}
