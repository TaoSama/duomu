package io.github.taosama.duomu.notification.vivo

import android.annotation.SuppressLint
import android.app.Notification
import android.content.Context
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
 * OriginOS keeps hosting `(VIVO_SUPERX_TAG, 4101)` across process kills (`dismissWhenKill=false`)
 * and silently drops updates whose `changedRecord` is not strictly greater than the last accepted
 * value. Persisting the sequence monotonically (never reset on `clearHosted` or unpair) prevents
 * restarted processes from regressing back to 1, and persisting the hosted card skeleton lets a
 * restarted process emit a protocol-matching `OPERATION_END (2)` before withdrawal or re-CREATE.
 */
internal class SuperXCardStore(context: Context) {
    private val preferences = context.applicationContext
        .getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    @Synchronized
    fun readSequence(): Int = preferences.getInt(KEY_SEQUENCE, 0).coerceAtLeast(0)

    @SuppressLint("ApplySharedPref")
    @Synchronized
    fun writeSequence(sequence: Int) {
        // Synchronous commit (always called on background render/worker dispatchers) guarantees a
        // SIGKILL immediately after NotificationManager.notify cannot roll changedRecord back
        // below what OriginOS already accepted.
        preferences.edit().putInt(KEY_SEQUENCE, sequence.coerceAtLeast(0)).commit()
    }

    @Synchronized
    fun readHosted(): SuperXPersistedCard? {
        if (!preferences.getBoolean(KEY_HOSTED, false)) return null
        val title = preferences.getString(KEY_TITLE, null) ?: return null
        val content = preferences.getString(KEY_CONTENT, null) ?: title
        val left = preferences.getString(KEY_LEFT, null) ?: title
        val right = preferences.getString(KEY_RIGHT, null) ?: left
        val highlight = preferences.getString(KEY_HIGHLIGHT, null) ?: title
        val normal = preferences.getString(KEY_NORMAL, null) ?: "\n$content"
        val sub = preferences.getString(KEY_SUB, null) ?: right
        val assist = preferences.getString(KEY_ASSIST, null) ?: content
        val buttons = decodeButtons(preferences.getString(KEY_BUTTONS, null))
        val route = preferences.getString(KEY_ROUTE, null)?.takeIf(Routes::valid) ?: Routes.home()
        val scope = preferences.getString(KEY_SCOPE, null).orEmpty()
        val publicTitle = preferences.getString(KEY_PUBLIC_TITLE, null) ?: left
        val publicBody = preferences.getString(KEY_PUBLIC_BODY, null) ?: right
        val capsuleBgColor = preferences.getInt(KEY_CAPSULE_BG, VivoSuperX.CAPSULE_BACKGROUND)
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

    @Synchronized
    fun writeHosted(card: SuperXPersistedCard) {
        preferences.edit()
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
            .apply()
    }

    /** Clears only the hosted-card skeleton; `changed_record` stays strictly monotonic. */
    @Synchronized
    fun clearHosted() {
        if (!preferences.getBoolean(KEY_HOSTED, false)) return
        preferences.edit()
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
            .apply()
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
 * Fallback skeleton when an orphan 4101 carrier exists in NotificationManager without persisted
 * metadata (for example right after an in-place upgrade from a build that did not persist cards).
 */
internal fun fallbackOrphanCard(app: Context, orphan: Notification): SuperXPersistedCard {
    val brand = app.getString(R.string.notification_brand)
    val extras = orphan.extras
    val p = VivoSuperX.PREFIX
    val baseInfos = extras?.getBundle(p + "baseInfos")
    val infos = extras?.getBundle(p + "infos")
    val shortInfos = extras?.getBundle(p + "shortInfos")
    val title = baseInfos?.getCharSequence(p + "baseInfos.title")?.toString()
        ?: extras?.getCharSequence(Notification.EXTRA_TITLE)?.toString()
        ?: brand
    val content = baseInfos?.getCharSequence(p + "baseInfos.content")?.toString()
        ?: extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString()
        ?: brand
    val status = shortInfos?.getString(p + "shortInfos.coreInfoShort") ?: brand
    val buttons = infos?.getStringArrayList(p + "infos.btnTextList").orEmpty()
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
