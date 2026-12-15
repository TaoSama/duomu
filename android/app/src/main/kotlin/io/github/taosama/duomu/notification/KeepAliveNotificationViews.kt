package io.github.taosama.duomu.notification

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.graphics.drawable.Icon
import io.github.taosama.duomu.R
import io.github.taosama.duomu.ui.Routes

/** Channel id of the ongoing status notification owned by [SyncKeepAliveService]. */
internal const val KEEPALIVE_CHANNEL = "collie_keepalive"

/**
 * Pure native builder for the id=2 ongoing keep-alive notification on [KEEPALIVE_CHANNEL]
 * (`IMPORTANCE_LOW`), eliminating all custom `RemoteViews` dark cards.
 *
 * - Title is locked to `Collie 正在后台同步` across every state.
 * - When an island surface (Xiaomi `id=1` or vivo SuperX `4101`) is active, renders a compact
 *   single-line native summary.
 * - When no island surface is active (Xiaomi probe failed or vivo 4101 unavailable / 8h handoff),
 *   upgrades to native [Notification.InboxStyle] with 4-counter summary, up to 3 recent tasks,
 *   and the two R4 actions (`打开 Collie` / `看最新任务`).
 * - Each counter follows its own feed: fields without a fresh sample are omitted, idle is only
 *   inferred from a complete sample, and `待同步` remains for when no field is available.
 * - Obeys `#t23425`: omits `setLargeIcon` on Xiaomi so HyperOS renders the fixed App icon
 *   (`ic_collie_badge`); attaches `setLargeIcon(ic_collie)` on vivo / other ROMs.
 */
internal object KeepAliveNotificationViews {
    const val NOTIFICATION_ID = 2

    fun ensureChannel(context: Context) {
        val manager = context.getSystemService(NotificationManager::class.java)
        val channel = manager.getNotificationChannel(KEEPALIVE_CHANNEL)
            ?: NotificationChannel(
                KEEPALIVE_CHANNEL,
                context.getString(R.string.notification_keepalive_channel),
                NotificationManager.IMPORTANCE_LOW,
            ).apply {
                lockscreenVisibility = Notification.VISIBILITY_PRIVATE
                setShowBadge(false)
            }
        channel.name = context.getString(R.string.notification_keepalive_channel)
        channel.description = context.getString(R.string.notification_keepalive_description)
        manager.createNotificationChannel(channel)
    }

    fun build(
        context: Context,
        counts: NotificationCounts,
        offline: Boolean = false,
        expandedFallback: Boolean = false,
        groupSummary: TaskGroupSummary = TaskGroupSummary(emptyList(), counts.values.inProgress, emptyList()),
        anomalyCount: Int = 0,
        exclusiveAnomalyCount: Int = 0,
        scope: String? = null,
        useLargeBrandIcon: Boolean = false,
    ): Notification {
        val title = context.getString(R.string.ka_title_syncing)
        val stale = counts.available.isEmpty()
        val isIdle = !offline && counts.confirmsIdle(anomalyCount)
        val body = formatSummaryLine(
            context,
            counts,
            offline = offline,
            isIdle = isIdle,
            groupSummary = groupSummary,
            anomalyCount = anomalyCount,
            exclusiveAnomalyCount = exclusiveAnomalyCount,
        )
        val publicText = context.getString(
            when {
                offline -> R.string.ka_public_offline
                stale -> R.string.ka_public_stale
                isIdle -> R.string.ka_public_idle
                else -> R.string.ka_public_running
            },
        )
        val smallIcon = Icon.createWithResource(context, R.drawable.ic_collie_notification)
        val publicVersion = Notification.Builder(context, KEEPALIVE_CHANNEL)
            .setSmallIcon(smallIcon)
            .setContentTitle(title)
            .setContentText(publicText)
            .setVisibility(Notification.VISIBILITY_PUBLIC)
            .setLocalOnly(true)
            .build()

        val contentIntent = launchIntent(context)
        val builder = Notification.Builder(context, KEEPALIVE_CHANNEL)
            .setSmallIcon(smallIcon)
            .setContentTitle(title)
            .setContentText(body)
            .setSubText(context.getString(R.string.live_summary_sync))
            .setContentIntent(contentIntent)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setVisibility(Notification.VISIBILITY_PRIVATE)
            .setPublicVersion(publicVersion)
            .setCategory(Notification.CATEGORY_SERVICE)
            .setLocalOnly(true)
            .setAllowSystemGeneratedContextualActions(false)

        if (useLargeBrandIcon) {
            builder.setLargeIcon(Icon.createWithResource(context, R.mipmap.ic_collie))
        }

        if (expandedFallback && !offline && !stale && !isIdle) {
            val inbox = Notification.InboxStyle()
                .setBigContentTitle(title)
                .setSummaryText(context.getString(R.string.live_summary_sync))
            val anomaly = context.getString(R.string.ka_capsule_anomaly, compactCount(anomalyCount))
            val countsLine = listOfNotNull(
                counts.join(context, listOf(CountField.PENDING, CountField.REPLY)),
                anomaly.takeIf { anomalyCount > 0 },
                counts.join(context, listOf(CountField.IN_PROGRESS, CountField.COMPLETED)),
            ).filter(String::isNotEmpty).joinToString(COUNT_SEPARATOR)
            if (countsLine.isNotEmpty()) inbox.addLine(countsLine)
            groupSummary.recent.take(3).forEach { item ->
                inbox.addLine("· ${item.formatLine()}")
            }
            builder.setStyle(inbox)

            builder.addAction(
                Notification.Action.Builder(
                    null,
                    context.getString(R.string.ka_action_open_collie),
                    contentIntent,
                ).build(),
            )
            val latest = groupSummary.latest
            if (scope != null && latest != null) {
                builder.addAction(
                    Notification.Action.Builder(
                        null,
                        context.getString(R.string.ka_action_latest_task),
                        Routes.pendingIntent(context, latest.route, scope),
                    ).build(),
                )
            }
        }
        return builder.build()
    }

    private fun formatSummaryLine(
        context: Context,
        counts: NotificationCounts,
        offline: Boolean,
        isIdle: Boolean,
        groupSummary: TaskGroupSummary,
        anomalyCount: Int,
        exclusiveAnomalyCount: Int,
    ): String {
        val values = counts.values
        val tail = listOf(CountField.IN_PROGRESS, CountField.COMPLETED)
        fun lead(text: String) = listOf(text, counts.join(context, tail)).filter(String::isNotEmpty)
            .joinToString(COUNT_SEPARATOR)
        val headline = groupSummary.formatHeadline(
            restLabel = { context.getString(R.string.ka_group_rest, it) },
        )
        val line = when {
            offline -> context.getString(R.string.ka_body_offline)
            isIdle -> listOf(
                context.getString(R.string.ka_public_idle),
                counts.join(context, listOf(CountField.ONLINE, CountField.COMPLETED)),
            ).joinToString(COUNT_SEPARATOR)
            counts.has(CountField.PENDING) && values.pendingConfirm > 0 -> lead(counts.text(context, CountField.PENDING))
            counts.has(CountField.REPLY) && values.awaitingReply > 0 -> lead(counts.text(context, CountField.REPLY))
            exclusiveAnomalyCount > 0 -> lead(
                context.getString(R.string.ka_capsule_anomaly, compactCount(exclusiveAnomalyCount)),
            )
            !counts.has(CountField.IN_PROGRESS) || (values.inProgress == 0 && anomalyCount == 0) ->
                // Idle cannot be confirmed: keep the idle line's fields that are still known.
                counts.join(context, listOf(CountField.ONLINE, CountField.COMPLETED))
            headline.isNotEmpty() -> if (counts.has(CountField.COMPLETED)) {
                context.getString(
                    R.string.ka_body_running_grouped,
                    compactCount(values.inProgress),
                    headline,
                    values.completedToday,
                )
            } else {
                context.getString(R.string.ka_count_running_grouped, compactCount(values.inProgress), headline)
            }
            else -> counts.join(context, tail)
        }
        // A sampled 0 is still a value: show whatever is left before falling back to 待同步.
        return line.ifEmpty { counts.join(context, CountField.entries) }
            .ifEmpty { context.getString(R.string.ka_body_stale, noticeFreshness.toMinutes()) }
    }

    private fun launchIntent(context: Context): PendingIntent {
        val launch = requireNotNull(context.packageManager.getLaunchIntentForPackage(context.packageName))
        return PendingIntent.getActivity(
            context,
            NOTIFICATION_ID,
            launch,
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
    }
}

internal data class BarSignature(
    val counts: List<Int>,
    val available: Set<CountField>,
    val online: Int,
    val totalNodes: Int,
    val offline: Boolean,
    val expandedFallback: Boolean,
    val groupHeadline: String,
    val recentTitles: List<String>,
    val anomalyCount: Int,
    val exclusiveAnomalyCount: Int,
)

internal data class KeepAliveBarState(
    val counts: NotificationCounts = NotificationCounts(),
    val offline: Boolean = false,
    val expandedFallback: Boolean = false,
    val groupSummary: TaskGroupSummary = TaskGroupSummary(emptyList(), 0, emptyList()),
    val anomalyCount: Int = 0,
    val exclusiveAnomalyCount: Int = 0,
    val scope: String? = null,
) {
    fun signature(context: Context): BarSignature = BarSignature(
        counts = counts.values.run { listOf(pendingConfirm, awaitingReply, inProgress, completedToday) },
        available = counts.available,
        online = counts.values.onlineComputers,
        totalNodes = counts.values.totalComputers,
        offline = offline,
        expandedFallback = expandedFallback,
        groupHeadline = groupSummary.formatHeadline(restLabel = { context.getString(R.string.ka_group_rest, it) }),
        recentTitles = groupSummary.recent.map { it.title },
        anomalyCount = anomalyCount,
        exclusiveAnomalyCount = exclusiveAnomalyCount,
    )

    fun build(context: Context, useLargeBrandIcon: Boolean): Notification =
        KeepAliveNotificationViews.build(
            context = context,
            counts = counts,
            offline = offline,
            expandedFallback = expandedFallback,
            groupSummary = groupSummary,
            anomalyCount = anomalyCount,
            exclusiveAnomalyCount = exclusiveAnomalyCount,
            scope = scope,
            useLargeBrandIcon = useLargeBrandIcon,
        )
}
