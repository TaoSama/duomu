package io.github.taosama.duomu.notification.vivo

import android.annotation.SuppressLint
import android.app.Notification
import android.content.Context
import android.content.SharedPreferences
import android.util.Log
import io.github.taosama.duomu.R
import io.github.taosama.duomu.notification.NoticeCopy
import io.github.taosama.duomu.notification.NoticeText
import io.github.taosama.duomu.ui.Routes
import org.json.JSONArray
import org.json.JSONException

internal data class SuperXPersistedCard(
    val scope: String,
    val route: String,
    val spec: SuperXCardSpec,
    val publicTitle: String,
    val publicBody: String,
    val capsuleBgColor: Int,
)

/**
 * Persists the vivo SuperX monotonic `changedRecord` sequence and the minimal skeleton of the
 * currently hosted 4101 card across process death.
 *
 * Preferences are opened lazily so constructing the notifier on Application startup or unsupported
 * builds performs zero disk I/O. Every read tolerates corrupted or mismatched key types without
 * throwing, and every state-advancing write commits synchronously before binder delivery so a
 * `SIGKILL` immediately after `NotificationManager.notify` can never roll `changedRecord` back or
 * lose the skeleton needed for a clean `OPERATION_END (2)`.
 */
internal class SuperXCardStore(context: Context) {
    private val app = context.applicationContext
    private val preferences: SharedPreferences by lazy {
        app.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    }
    @Volatile
    private var dirtyHostedClear: Boolean = false

    fun hasPendingHostedClear(): Boolean = dirtyHostedClear

    @Synchronized
    fun readSequence(): Int {
        val raw = safeAll()[KEY_SEQUENCE] ?: return 0
        return when (raw) {
            is Int -> if (raw >= 0) raw else {
                Log.w(VivoSuperX.LOG_TAG, "Ignoring negative persisted changedRecord=$raw")
                0
            }
            is Long -> if (raw in 0L..Int.MAX_VALUE.toLong()) raw.toInt() else {
                Log.w(VivoSuperX.LOG_TAG, "Ignoring out-of-range persisted changedRecord=$raw")
                0
            }
            else -> {
                Log.w(VivoSuperX.LOG_TAG, "Ignoring corrupted persisted changedRecord type=${raw::class.java.simpleName}")
                0
            }
        }
    }

    @SuppressLint("ApplySharedPref")
    @Synchronized
    fun commitSequence(sequence: Int): Boolean {
        if (sequence < 0) return false
        return try {
            preferences.edit().putInt(KEY_SEQUENCE, sequence).commit()
        } catch (error: RuntimeException) {
            Log.w(VivoSuperX.LOG_TAG, "Could not persist SuperX changedRecord", error)
            false
        }
    }

    /**
     * Atomically persists both the next monotonic `changedRecord` and the hosted card skeleton
     * before `NotificationManager.notify`. Returns false if synchronous commit fails so the caller
     * aborts delivery and degrades instead of sending an unpersisted record.
     */
    @SuppressLint("ApplySharedPref")
    @Synchronized
    fun commitHostedPost(sequence: Int, card: SuperXPersistedCard): Boolean {
        if (sequence < 0) return false
        return try {
            preferences.edit()
                .putInt(KEY_SEQUENCE, sequence)
                .putBoolean(KEY_HOSTED, true)
                .putString(KEY_SCOPE, card.scope)
                .putString(KEY_ROUTE, card.route)
                .putString(KEY_TITLE, card.spec.title)
                .putString(KEY_CONTENT, card.spec.content)
                .putString(KEY_LEFT, card.spec.left)
                .putString(KEY_RIGHT, card.spec.right)
                .putString(KEY_HIGHLIGHT, card.spec.highlight)
                .putString(KEY_NORMAL, card.spec.normal)
                .putString(KEY_SUB, card.spec.sub)
                .putString(KEY_ASSIST, card.spec.assist)
                .putString(KEY_BUTTONS, encodeButtons(card.spec.buttons))
                .putInt(KEY_CAPSULE_BG, card.capsuleBgColor)
                .putString(KEY_PUBLIC_TITLE, card.publicTitle)
                .putString(KEY_PUBLIC_BODY, card.publicBody)
                .commit()
                .also { committed -> if (committed) dirtyHostedClear = false }
        } catch (error: RuntimeException) {
            Log.w(VivoSuperX.LOG_TAG, "Could not commit SuperX hosted card state", error)
            false
        }
    }

    @Synchronized
    fun readHosted(): SuperXPersistedCard? {
        val all = safeAll()
        if (safeBoolean(all, KEY_HOSTED) != true) return null
        val title = safeString(all, KEY_TITLE) ?: return null
        val content = safeString(all, KEY_CONTENT) ?: title
        val left = safeString(all, KEY_LEFT) ?: title
        val right = safeString(all, KEY_RIGHT) ?: left
        val highlight = safeString(all, KEY_HIGHLIGHT) ?: title
        val normal = safeString(all, KEY_NORMAL) ?: "\n$content"
        val sub = safeString(all, KEY_SUB) ?: right
        val assist = safeString(all, KEY_ASSIST) ?: content
        val buttons = decodeButtons(safeString(all, KEY_BUTTONS))
        val route = safeString(all, KEY_ROUTE)?.takeIf(Routes::valid) ?: Routes.home()
        val scope = safeString(all, KEY_SCOPE).orEmpty()
        val publicTitle = safeString(all, KEY_PUBLIC_TITLE) ?: left
        val publicBody = safeString(all, KEY_PUBLIC_BODY) ?: right
        val capsuleBgColor = safeInt(all, KEY_CAPSULE_BG) ?: VivoSuperX.CAPSULE_BACKGROUND
        return SuperXPersistedCard(
            scope = scope,
            route = route,
            spec = SuperXCardSpec(
                title = title,
                content = content,
                left = left,
                right = right,
                highlight = highlight,
                normal = normal,
                sub = sub,
                assist = assist,
                buttons = buttons,
            ),
            publicTitle = publicTitle,
            publicBody = publicBody,
            capsuleBgColor = capsuleBgColor,
        )
    }

    /** Clears only the hosted-card skeleton; `changed_record` stays strictly monotonic. */
    @SuppressLint("ApplySharedPref")
    @Synchronized
    fun clearHosted(): Boolean {
        val all = safeAll()
        if (!dirtyHostedClear && KEY_HOSTED !in all && KEY_TITLE !in all) return true
        return try {
            val committed = preferences.edit()
                .putBoolean(KEY_HOSTED, false)
                .remove(KEY_SCOPE)
                .remove(KEY_ROUTE)
                .remove(KEY_TITLE)
                .remove(KEY_CONTENT)
                .remove(KEY_LEFT)
                .remove(KEY_RIGHT)
                .remove(KEY_HIGHLIGHT)
                .remove(KEY_NORMAL)
                .remove(KEY_SUB)
                .remove(KEY_ASSIST)
                .remove(KEY_BUTTONS)
                .remove(KEY_CAPSULE_BG)
                .remove(KEY_PUBLIC_TITLE)
                .remove(KEY_PUBLIC_BODY)
                .commit()
            dirtyHostedClear = !committed
            if (!committed) {
                Log.w(VivoSuperX.LOG_TAG, "SuperX hosted-card clear commit returned false; marked dirty for retry")
            }
            committed
        } catch (error: RuntimeException) {
            dirtyHostedClear = true
            Log.w(VivoSuperX.LOG_TAG, "Could not clear SuperX hosted card state", error)
            false
        }
    }

    private fun safeAll(): Map<String, *> = try {
        preferences.all
    } catch (error: RuntimeException) {
        Log.w(VivoSuperX.LOG_TAG, "Could not read SuperX card store", error)
        emptyMap<String, Any>()
    }

    private fun safeBoolean(all: Map<String, *>, key: String): Boolean? {
        val value = all[key] ?: return null
        return value as? Boolean ?: run {
            Log.w(VivoSuperX.LOG_TAG, "Ignoring corrupted SuperX boolean key=$key type=${value::class.java.simpleName}")
            null
        }
    }

    private fun safeString(all: Map<String, *>, key: String): String? {
        val value = all[key] ?: return null
        return value as? String ?: run {
            Log.w(VivoSuperX.LOG_TAG, "Ignoring corrupted SuperX string key=$key type=${value::class.java.simpleName}")
            null
        }
    }

    private fun safeInt(all: Map<String, *>, key: String): Int? {
        val value = all[key] ?: return null
        return value as? Int ?: run {
            Log.w(VivoSuperX.LOG_TAG, "Ignoring corrupted SuperX int key=$key type=${value::class.java.simpleName}")
            null
        }
    }

    private fun encodeButtons(buttons: List<String>): String = JSONArray(buttons).toString()

    private fun decodeButtons(raw: String?): List<String> {
        if (raw.isNullOrBlank()) return emptyList()
        return try {
            val array = JSONArray(raw)
            buildList(array.length()) {
                for (index in 0 until array.length()) {
                    array.optString(index).trim().takeIf { it.isNotEmpty() }?.let(::add)
                }
            }.take(VivoSuperX.MAX_BUTTONS)
        } catch (_: JSONException) {
            emptyList()
        }
    }

    companion object {
        private const val PREFS_NAME = "collie_superx_card_state"
        private const val KEY_SEQUENCE = "changed_record"
        private const val KEY_HOSTED = "hosted"
        private const val KEY_SCOPE = "scope"
        private const val KEY_ROUTE = "route"
        private const val KEY_TITLE = "title"
        private const val KEY_CONTENT = "content"
        private const val KEY_LEFT = "left"
        private const val KEY_RIGHT = "right"
        private const val KEY_HIGHLIGHT = "highlight"
        private const val KEY_NORMAL = "normal"
        private const val KEY_SUB = "sub"
        private const val KEY_ASSIST = "assist"
        private const val KEY_BUTTONS = "buttons"
        private const val KEY_CAPSULE_BG = "capsule_bg"
        private const val KEY_PUBLIC_TITLE = "public_title"
        private const val KEY_PUBLIC_BODY = "public_body"
    }
}

/**
 * Extracts a positive `notification.superx.changedRecord` from an active 4101 carrier notification
 * (such as one left over by an older build before `SuperXCardStore` existed) without throwing on
 * malformed or unexpected extra types.
 */
internal fun readOrphanChangedRecord(orphan: Notification): Int? = try {
    @Suppress("DEPRECATION")
    when (val raw = orphan.extras?.get(VivoSuperX.PREFIX + "changedRecord")) {
        is Int -> raw.takeIf { it > 0 }
        is Long -> raw.takeIf { it in 1L..Int.MAX_VALUE.toLong() }?.toInt()
        else -> null
    }
} catch (error: RuntimeException) {
    Log.w(VivoSuperX.LOG_TAG, "Could not inspect orphan carrier changedRecord", error)
    null
}

/**
 * Fallback skeleton when an orphan 4101 carrier exists in NotificationManager without persisted
 * metadata (for example right after an in-place upgrade from a build that did not persist cards).
 */
internal fun fallbackOrphanCard(app: Context, orphan: Notification): SuperXPersistedCard {
    val brand = app.getString(R.string.notification_brand)
    val p = VivoSuperX.PREFIX
    val extras = runCatching { orphan.extras }.getOrNull()
    val baseInfos = runCatching { extras?.getBundle(p + "baseInfos") }.getOrNull()
    val infos = runCatching { extras?.getBundle(p + "infos") }.getOrNull()
    val shortInfos = runCatching { extras?.getBundle(p + "shortInfos") }.getOrNull()
    val title = runCatching { baseInfos?.getCharSequence(p + "baseInfos.title")?.toString() }.getOrNull()
        ?: runCatching { extras?.getCharSequence(Notification.EXTRA_TITLE)?.toString() }.getOrNull()
        ?: brand
    val content = runCatching { baseInfos?.getCharSequence(p + "baseInfos.content")?.toString() }.getOrNull()
        ?: runCatching { extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString() }.getOrNull()
        ?: brand
    val status = runCatching { shortInfos?.getString(p + "shortInfos.coreInfoShort") }.getOrNull() ?: brand
    val buttons = runCatching { infos?.getStringArrayList(p + "infos.btnTextList") }.getOrNull().orEmpty()
    val spec = buildSuperXCardSpec(
        title = title,
        body = content,
        brand = brand,
        status = status,
        hint = brand,
        buttons = buttons,
    )
    return SuperXPersistedCard(
        scope = "",
        route = Routes.home(),
        spec = spec,
        publicTitle = brand,
        publicBody = brand,
        capsuleBgColor = VivoSuperX.CAPSULE_BACKGROUND,
    )
}

internal fun SuperXPersistedCard.toNoticeCopy(): NoticeCopy =
    NoticeCopy(NoticeText.Literal(publicTitle), NoticeText.Literal(publicBody))
