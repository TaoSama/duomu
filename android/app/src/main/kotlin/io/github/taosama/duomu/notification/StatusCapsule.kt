package io.github.taosama.duomu.notification

import android.content.Context
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.CompanionStatusCounts

/** Visual tone of the compact status capsule. */
internal enum class CapsuleTone { Pending, Reply, Anomaly, Running, Idle }

internal data class StatusCapsule(val tone: CapsuleTone, val count: Int) {
    /** Count field the capsule shows, if any; the island must not keep it once it expires. */
    val field: CountField? get() = when (tone) {
        CapsuleTone.Pending -> CountField.PENDING
        CapsuleTone.Reply -> CountField.REPLY
        CapsuleTone.Running -> CountField.IN_PROGRESS
        CapsuleTone.Anomaly, CapsuleTone.Idle -> null
    }
}

/** Combine only fresh sources. A decision keeps its tone when replies also contribute. */
internal fun selectAttention(
    counts: CompanionStatusCounts,
    available: Set<CountField>,
): StatusCapsule? = when {
    CountField.PENDING in available && counts.pendingConfirm > 0 -> StatusCapsule(
        CapsuleTone.Pending,
        if (CountField.REPLY in available) counts.attentionTotal else counts.pendingConfirm,
    )
    CountField.REPLY in available && counts.awaitingReply > 0 -> StatusCapsule(CapsuleTone.Reply, counts.awaitingReply)
    else -> null
}

/**
 * Single priority order for every compact count surface (Xiaomi island shortCriticalText and
 * vivo SuperX 4101 capsule):
 * pending decision -> active reply -> exclusive anomaly (15m window) -> open tasks -> idle.
 * Counts whose feed sample is not [available] are skipped rather than read as 0.
 */
internal fun selectStatusCapsule(
    counts: CompanionStatusCounts,
    exclusiveAnomalyCount: Int = 0,
    available: Set<CountField> = CountField.entries.toSet(),
): StatusCapsule = selectAttention(counts, available) ?: when {
    exclusiveAnomalyCount > 0 -> StatusCapsule(CapsuleTone.Anomaly, exclusiveAnomalyCount)
    CountField.IN_PROGRESS in available && counts.inProgress > 0 -> StatusCapsule(CapsuleTone.Running, counts.inProgress)
    else -> StatusCapsule(CapsuleTone.Idle, 0)
}

/** Compact count glyph for narrow capsule slots: values over 99 render as `99+`. */
internal fun compactCount(count: Int): String = if (count > 99) "99+" else count.toString()

/**
 * Label-first capsule copy shared across Xiaomi island and vivo SuperX 4101:
 * `待确认 N` / `待回复 N` / `异常 N` / `进行中 N` / `进行中 N（异常 M）` / `运行中`.
 */
internal fun statusCapsuleText(
    context: Context,
    counts: CompanionStatusCounts,
    exclusiveAnomalyCount: Int = 0,
    totalAnomalyCount: Int = exclusiveAnomalyCount,
    available: Set<CountField> = CountField.entries.toSet(),
): String = selectStatusCapsule(counts, exclusiveAnomalyCount, available).text(context, totalAnomalyCount)

/**
 * Anomaly count a capsule of this tone shows: exclusive ones for `异常 N`, all of them for
 * `进行中 N（异常 M）`, otherwise 0.
 */
internal fun CapsuleTone.shownAnomalies(exclusiveAnomalyCount: Int, totalAnomalyCount: Int): Int = when (this) {
    CapsuleTone.Anomaly -> exclusiveAnomalyCount
    CapsuleTone.Running -> totalAnomalyCount
    else -> 0
}

internal fun StatusCapsule.text(context: Context, totalAnomalyCount: Int): String = when (tone) {
    CapsuleTone.Pending -> context.getString(R.string.ka_capsule_pending, compactCount(count))
    CapsuleTone.Reply -> context.getString(R.string.ka_capsule_reply, compactCount(count))
    CapsuleTone.Anomaly -> context.getString(R.string.ka_capsule_anomaly, compactCount(count))
    // Running is only selected with no exclusive anomaly, so any anomaly here is non-exclusive.
    CapsuleTone.Running -> if (totalAnomalyCount > 0) {
        context.getString(R.string.ka_capsule_running_with_anomaly, compactCount(count), compactCount(totalAnomalyCount))
    } else {
        context.getString(R.string.ka_capsule_running, compactCount(count))
    }
    CapsuleTone.Idle -> context.getString(R.string.ka_capsule_idle)
}
