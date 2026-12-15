package io.github.taosama.duomu.notification

import android.content.Context
import androidx.annotation.StringRes
import io.github.taosama.duomu.R
import java.time.ZoneId
import java.time.format.DateTimeFormatter

private const val MAX_TITLE_LENGTH = 42
private const val MAX_SUMMARY_LENGTH = 120
private const val MAX_SUBTITLE_LENGTH = 48
private val noticeTimeFormat: DateTimeFormatter = DateTimeFormatter.ofPattern("HH:mm")

internal sealed interface NoticeText {
    fun resolve(context: Context): String

    data class Resource(@get:StringRes val id: Int, val args: List<Any> = emptyList()) : NoticeText {
        override fun resolve(context: Context): String = context.getString(id, *args.toTypedArray())
    }

    data class Literal(val text: String) : NoticeText {
        override fun resolve(context: Context) = text
    }
}

internal data class NoticeCopy(val title: NoticeText, val body: NoticeText)

private fun text(@StringRes id: Int, vararg args: Any) = NoticeText.Resource(id, args.toList())

/**
 * Redacted lock-screen copy (`VISIBILITY_PRIVATE` `publicVersion`) using strict label-first format:
 * `待确认 N` / `待回复 N` / `异常 N` / `任务进行中` / `待同步`. Never leaks task titles or bodies.
 */
internal fun Notice.publicCopy(stale: Boolean) = NoticeCopy(
    title = text(R.string.notification_brand),
    body = when {
        stale -> text(R.string.notification_stale_short_description)
        kind == NoticeKind.Decision -> text(R.string.notification_public_attention, count)
        kind == NoticeKind.Session -> text(R.string.notification_public_reply, count)
        kind == NoticeKind.Anomaly -> text(R.string.notification_public_anomaly, count)
        else -> text(R.string.notification_public_running)
    },
)

internal fun Notice.visibleCopy(stale: Boolean): NoticeCopy {
    if (stale) return NoticeCopy(
        title = text(R.string.notification_stale_title),
        body = text(R.string.notification_stale_description),
    )
    if (kind == NoticeKind.Anomaly) {
        val rawTitle = title.replace(inlineWhitespace, " ").trim()
        val displayTitle = if (rawTitle.isEmpty()) {
            text(R.string.live_summary_anomaly)
        } else {
            text(R.string.live_anomaly_title, compactSingleLine(rawTitle, MAX_TITLE_LENGTH - 3))
        }
        val reasonFallback = when (anomalyReason) {
            "offline" -> R.string.live_anomaly_worker_lost
            "stalled" -> R.string.live_anomaly_stalled
            "failed" -> R.string.live_anomaly_failed
            else -> R.string.notification_session_uncertain
        }
        return NoticeCopy(
            title = displayTitle,
            body = progress?.description() ?: summary.oneLine(MAX_SUMMARY_LENGTH, reasonFallback),
        )
    }
    val fallbackTitle = when (kind) {
        NoticeKind.Decision -> R.string.notification_brand
        NoticeKind.Session -> R.string.home_session_source
        NoticeKind.Anomaly -> R.string.live_summary_anomaly
        NoticeKind.Workflow -> R.string.notification_workflow
        NoticeKind.LongTask, NoticeKind.Running -> R.string.notification_running
    }
    val fallbackSummary = when {
        kind.requiresAttention -> R.string.notification_look
        leaderState == "creating" || leaderState == "booting" -> R.string.notification_launching
        leaderState == "ready" -> R.string.notification_session_starting
        leaderState == "activating" -> R.string.notification_session_verifying
        leaderState == "uncertain" -> R.string.notification_session_uncertain
        else -> R.string.notification_running
    }
    return NoticeCopy(
        title = title.oneLine(MAX_TITLE_LENGTH, fallbackTitle),
        body = progress?.description() ?: summary.oneLine(MAX_SUMMARY_LENGTH, fallbackSummary),
    )
}

private fun MeasuredProgress.description(): NoticeText.Resource = when {
    unit == ProgressUnit.ChildSessions -> text(R.string.notification_child_progress, completed, total)
    failed > 0 -> text(R.string.notification_workflow_progress_failed, completed, total, failed)
    else -> text(R.string.notification_workflow_progress, completed, total)
}

private val inlineWhitespace = Regex("[\\p{C}\\p{Z}\\s]+")

private fun String.oneLine(limit: Int, @StringRes fallback: Int): NoticeText {
    val line = replace(inlineWhitespace, " ").trim()
    if (line.isEmpty()) return text(fallback)
    if (line.codePointCount(0, line.length) <= limit) return NoticeText.Literal(line)
    return NoticeText.Literal(line.substring(0, line.offsetByCodePoints(0, limit - 1)) + "…")
}

/**
 * Second line of the expanded island card: for the Direction B group-summary running notice,
 * formats `最新：<title>（HH:mm）` (or `最新：<title>`); for all other notices, collapses the
 * notice's subtitle to one line instead of repeating `进行中 N`.
 */
internal fun Notice.islandSubtitle(zone: ZoneId = ZoneId.systemDefault()): NoticeText {
    val subtitle = compactSingleLine(summary, MAX_SUBTITLE_LENGTH)
    if (key == "running:groups" && subtitle.isNotEmpty()) {
        val time = updatedAt?.atZone(zone)?.format(noticeTimeFormat)
        return if (time != null) {
            text(R.string.live_running_latest_time, subtitle, time)
        } else {
            text(R.string.live_running_latest, subtitle)
        }
    }
    if (subtitle.isNotEmpty()) return NoticeText.Literal(subtitle)
    return visibleCopy(stale = false).body
}

/** Collapse whitespace runs to single spaces, trim, and truncate to at most [limit] code points. */
private fun compactSingleLine(value: String, limit: Int): String {
    val line = value.replace(inlineWhitespace, " ").trim()
    if (line.codePointCount(0, line.length) <= limit) return line
    return line.substring(0, line.offsetByCodePoints(0, limit - 1)) + "…"
}
