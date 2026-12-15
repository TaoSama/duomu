package io.github.taosama.duomu.notification

import android.content.Context
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.CompanionStatusCounts
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.statusCounts
import java.time.Instant

/** Joins count fields on one line; native templates wrap it, never a hard line break. */
internal const val COUNT_SEPARATOR = " · "

internal enum class CountField { PENDING, REPLY, IN_PROGRESS, COMPLETED, ONLINE }

/** Fields shown in the `running:groups` expanded card, in display order. */
internal val RUNNING_META_FIELDS = listOf(CountField.IN_PROGRESS, CountField.COMPLETED, CountField.ONLINE)

/**
 * The web-aligned counters as notification surfaces may show them. A field is [available] only
 * while its own feed sample is fresh, so a missing or expired sample is omitted rather than shown
 * as 0. Online needs the current STATE frame to be ok; replies may use the last good sample.
 */
internal data class NotificationCounts(
    val values: CompanionStatusCounts = CompanionStatusCounts(0, 0, 0, 0, 0, 0),
    val available: Set<CountField> = emptySet(),
    /** When the earliest available field expires; the next render drops it. */
    val expiresAt: Instant? = null,
) {
    fun has(field: CountField): Boolean = field in available

    /** Idle is only inferred when every activity field (online included) is sampled and zero. */
    fun confirmsIdle(anomalyCount: Int): Boolean =
        available.containsAll(listOf(CountField.PENDING, CountField.REPLY, CountField.IN_PROGRESS, CountField.ONLINE)) &&
            values.attentionTotal == 0 && values.inProgress == 0 && anomalyCount == 0

    fun text(context: Context, field: CountField): String = when (field) {
        CountField.PENDING -> context.getString(R.string.ka_capsule_pending, compactCount(values.pendingConfirm))
        CountField.REPLY -> context.getString(R.string.ka_capsule_reply, compactCount(values.awaitingReply))
        CountField.IN_PROGRESS -> context.getString(R.string.ka_capsule_running, compactCount(values.inProgress))
        CountField.COMPLETED -> context.getString(R.string.ka_count_completed, values.completedToday)
        CountField.ONLINE -> context.getString(R.string.ka_count_online, values.onlineComputers, values.totalComputers)
    }

    /** Available [fields] in order, joined by [COUNT_SEPARATOR]; empty when none is available. */
    fun join(context: Context, fields: List<CountField>): String =
        fields.filter(::has).joinToString(COUNT_SEPARATOR) { text(context, it) }
}

internal fun Dashboard.notificationCounts(now: Instant, offline: Boolean): NotificationCounts {
    val deadlines = mapOf(
        CountField.PENDING to pendingFetchedAt,
        CountField.REPLY to stateFetchedAt,
        CountField.IN_PROGRESS to tasksFetchedAt,
        CountField.COMPLETED to completedFetchedAt,
        CountField.ONLINE to stateFetchedAt?.takeIf { stateAvailable },
    ).mapNotNull { (field, fetchedAt) ->
        fetchedAt?.plus(noticeFreshness)?.takeIf { !offline && now.isBefore(it) }?.let { field to it }
    }.toMap()
    return NotificationCounts(statusCounts(), deadlines.keys, deadlines.values.minOrNull())
}
