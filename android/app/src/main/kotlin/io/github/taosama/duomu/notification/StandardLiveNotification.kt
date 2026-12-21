package io.github.taosama.duomu.notification

import android.app.Notification
import android.app.NotificationManager
import android.content.Context
import android.graphics.drawable.Icon
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.provider.Settings
import io.github.taosama.duomu.R
import io.github.taosama.duomu.ui.Routes
import org.json.JSONArray
import org.json.JSONException
import java.time.Duration
import java.time.Instant

/**
 * Builds the Xiaomi HyperOS 3 live island notification (`collie-live/<scope>`, id 1) on
 * [LIVE_CHANNEL] (`IMPORTANCE_LOW`) using native [Notification.BigTextStyle] — completely free of
 * `Notification.ProgressStyle` and custom `RemoteViews`.
 *
 * Obeys `#t23425`: the island carrier uses the paw-less Duomu icons (`ic_collie_notification`
 * monochrome wolf for the status-bar/capsule icon and `ic_collie` paw-less wolf for the island
 * card large icon), while ordinary notifications (`id=2` and `collie_pending`) use the fixed App
 * icon on Xiaomi.
 */
internal object StandardLiveNotification {
    internal const val BRAND_ACCENT_COLOR = 0xFF111111.toInt()

    fun canPromote(manager: NotificationManager): Boolean =
        canPromote(manager, NotificationManager::canPostPromotedNotifications)

    internal fun canPromote(
        manager: NotificationManager,
        promotionAllowed: (NotificationManager) -> Boolean,
    ): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.BAKLAVA) return false
        val channel = manager.getNotificationChannel(LIVE_CHANNEL)
        val groupBlocked = channel?.group?.let { manager.getNotificationChannelGroup(it)?.isBlocked } == true
        if (channel != null && (channel.importance <= NotificationManager.IMPORTANCE_MIN || groupBlocked)) return false
        return promotionAllowed(manager)
    }

    fun build(
        context: Context,
        notice: Notice,
        scope: String,
        capsule: String,
        runningMeta: String? = null,
        stale: Boolean = false,
        promoted: Boolean = canPromote(context.getSystemService(NotificationManager::class.java)),
        silent: Boolean = false,
    ): Notification {
        val smallIcon = Icon.createWithResource(context, R.drawable.ic_collie_notification)
        val islandLargeIcon = Icon.createWithResource(context, R.mipmap.ic_collie)

        val visible = notice.visibleCopy(stale)
        val title = visible.title.resolve(context)
        val subtitle = if (stale) {
            visible.body.resolve(context)
        } else runningMeta ?: run {
            notice.islandSubtitle().resolve(context)
        }
        val expandedBody = buildExpandedBody(context, notice, runningMeta, subtitle, stale)
        val summaryTag = context.getString(
            when {
                stale -> R.string.notification_short_stale
                notice.kind == NoticeKind.Decision -> R.string.live_summary_pending
                notice.kind == NoticeKind.Session -> R.string.live_summary_reply
                notice.kind == NoticeKind.Anomaly -> R.string.live_summary_anomaly
                else -> R.string.live_summary_running
            },
        )
        val publicCopy = notice.publicCopy(stale)
        val publicVersion = Notification.Builder(context, LIVE_CHANNEL)
            .setSmallIcon(smallIcon)
            .setColor(BRAND_ACCENT_COLOR)
            .setContentTitle(publicCopy.title.resolve(context))
            .setContentText(publicCopy.body.resolve(context))
            .setVisibility(Notification.VISIBILITY_PUBLIC)
            .setLocalOnly(true)
            .build()

        val builder = Notification.Builder(context, LIVE_CHANNEL)
            .setSmallIcon(smallIcon)
            .setColor(BRAND_ACCENT_COLOR)
            .setLargeIcon(islandLargeIcon)
            .setContentTitle(title)
            .setContentText(subtitle)
            .setStyle(
                Notification.BigTextStyle()
                    .bigText(expandedBody)
                    .setSummaryText(summaryTag),
            )
            .setContentIntent(Routes.pendingIntent(context, notice.route, scope))
            .setVisibility(Notification.VISIBILITY_PRIVATE)
            .setPublicVersion(publicVersion)
            .setOnlyAlertOnce(true)
            // Keep a stable non-summary group across all live posts so the record's group key
            // never oscillates between custom and system auto-grouping, while toggling alert
            // behavior to enforce explicit silence on promotion/focus recovery re-posts.
            .setGroup("collie-live:$scope")
            .setGroupSummary(false)
            .setGroupAlertBehavior(
                if (silent) Notification.GROUP_ALERT_SUMMARY else Notification.GROUP_ALERT_ALL,
            )
            .setWhen((notice.updatedAt ?: notice.fetchedAt).toEpochMilli())
            .setOngoing(true)
            .setColorized(false)
            .setCategory(Notification.CATEGORY_STATUS)
            .setLocalOnly(true)
            .setAllowSystemGeneratedContextualActions(false)

        if (promoted && Build.VERSION.SDK_INT >= Build.VERSION_CODES.BAKLAVA) {
            builder.addExtras(Bundle().apply { putBoolean("android.requestPromotedOngoing", true) })
            val critical = if (stale) {
                context.getString(R.string.notification_short_stale)
            } else {
                capsule.ifBlank { context.getString(R.string.notification_brand) }
            }
            builder.setShortCriticalText(critical)
        }

        if (!stale && notice.kind == NoticeKind.Decision) {
            builder.addDecisionButtons(context, notice.pending, scope)
        }
        return builder.build()
    }

    private fun buildExpandedBody(
        context: Context,
        notice: Notice,
        runningMeta: String?,
        subtitle: String,
        stale: Boolean,
    ): String {
        if (stale) return subtitle
        if (notice.key == "running:groups") {
            val latest = notice.islandSubtitle().resolve(context)
            return if (runningMeta != null && latest.isNotBlank() && latest != subtitle) {
                "$latest\n$subtitle"
            } else {
                latest.ifBlank { subtitle }
            }
        }
        if (notice.kind == NoticeKind.Decision) {
            return cleanDecisionSummary(notice.summary).ifBlank { subtitle }
        }
        return notice.visibleCopy(stale = false).body.resolve(context).ifBlank { subtitle }
    }
}

internal fun queryXiaomiFocusAllowed(context: Context): Boolean? = try {
    val resolver = context.contentResolver
    if (Settings.System.getInt(resolver, "notification_focus_protocol", 0) <= 0) {
        null
    } else {
        val args = Bundle().apply { putString("package", context.packageName) }
        parseXiaomiFocusAllowed(resolver.call(
            Uri.parse("content://miui.statusbar.notification.public"),
            "canShowFocus",
            null,
            args,
        ))
    }
} catch (_: RuntimeException) {
    null
}

internal fun parseXiaomiFocusAllowed(result: Bundle?): Boolean? =
    result?.takeIf { it.containsKey("canShowFocus") }?.getBoolean("canShowFocus")

internal fun queryXiaomiFocusKeys(context: Context): Set<String>? = try {
    val resolver = context.contentResolver
    if (Settings.System.getInt(resolver, "notification_focus_protocol", 0) <= 0) {
        null
    } else {
        val raw = Settings.Secure.getString(resolver, "focus_notifs") ?: return null
        val array = JSONArray(raw)
        buildSet(array.length()) {
            for (i in 0 until array.length()) {
                array.optString(i).takeIf { it.isNotEmpty() }?.let(::add)
            }
        }
    }
} catch (_: JSONException) {
    null
} catch (_: RuntimeException) {
    null
}

internal val FOCUS_RECOVERY_INITIAL_BACKOFF: Duration = Duration.ofMinutes(2)
internal val FOCUS_RECOVERY_MAX_BACKOFF: Duration = Duration.ofMinutes(15)

/**
 * Gates cancel-and-repost recovery when Xiaomi HyperOS drops an eligible live notification from
 * `focus_notifs`. The first recovery runs immediately; repeated misses back off exponentially
 * (2m -> 4m -> 8m -> 15m cap) instead of locking out permanently, and reset as soon as the card
 * re-enters `focus_notifs`, focus is turned off, or the card is withdrawn.
 */
internal class FocusRecoveryGate(
    private val initialBackoff: Duration = FOCUS_RECOVERY_INITIAL_BACKOFF,
    private val maxBackoff: Duration = FOCUS_RECOVERY_MAX_BACKOFF,
) {
    private var lastAttemptAt: Instant? = null
    private var attempts: Int = 0

    fun canAttempt(now: Instant): Boolean {
        val next = nextAllowedAt() ?: return true
        return !now.isBefore(next)
    }

    fun nextAllowedAt(): Instant? {
        val last = lastAttemptAt ?: return null
        if (attempts <= 0) return null
        val shift = (attempts - 1).coerceAtMost(10)
        val backoffMillis = (initialBackoff.toMillis() shl shift).coerceAtMost(maxBackoff.toMillis())
        return last.plusMillis(backoffMillis)
    }

    fun recordAttempt(now: Instant) {
        lastAttemptAt = now
        attempts = (attempts + 1).coerceAtMost(10)
    }

    fun reset() {
        lastAttemptAt = null
        attempts = 0
    }
}
