package io.github.taosama.duomu.notification

import io.github.taosama.duomu.data.Dashboard
import java.time.Duration
import java.time.Instant

private val renewalInterval = Duration.ofMinutes(2)

internal data class Publication(
    val notice: Notice,
    val live: Boolean,
    val promoted: Boolean = false,
    val focusAllowed: Boolean? = null,
    val stale: Boolean = false,
    val capsule: String = "",
    val runningMeta: String? = null,
    /** Count fields this card shows; an island card may not stay up once one expires. */
    val shownFields: Set<CountField> = emptySet(),
    /** Tone of the capsule shown, and counts it displays; a lower live count ends the card. */
    val capsuleTone: CapsuleTone? = null,
    val shownAnomalies: Int = 0,
    val shownPending: Int = 0,
    val shownReply: Int = 0,
    val shownInProgress: Int = 0,
) {
    val expiry: Instant? get() = notice.freshUntil.takeUnless { live }

    fun matchesRecentlyPublished(previous: Publication): Boolean {
        if (copy(notice = notice.copy(fetchedAt = previous.notice.fetchedAt)) != previous) return false
        val deadline = expiry ?: return true
        val previousDeadline = previous.expiry ?: return false
        val shift = Duration.between(previousDeadline, deadline)
        return !shift.isNegative && shift < renewalInterval
    }

    /**
     * Whether the SuperX card on screen may stay through the 10s window: its notice is fresh, a
     * decision is still open with the same actions, and every shown count is still valid; a lower
     * live anomaly, pending, reply, or in-progress count ends the card at once.
     */
    fun canStayHosted(snapshot: Dashboard, counts: NotificationCounts, plan: NoticePlan, now: Instant): Boolean {
        val shown = notice.pending
        val liveAnomalies = capsuleTone?.shownAnomalies(plan.exclusiveAnomalies.size, plan.totalAnomalyCount) ?: 0
        return !notice.isStale(now) && shownFields.all(counts::has) && liveAnomalies >= shownAnomalies &&
            counts.values.pendingConfirm >= shownPending &&
            counts.values.awaitingReply >= shownReply &&
            counts.values.inProgress >= shownInProgress && (
                shown == null || snapshot.pending.any { it.id == shown.id && it.notificationActions() == shown.notificationActions() }
            )
    }
}
