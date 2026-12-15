package io.github.taosama.duomu.data

import org.json.JSONObject
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter

data class LocalDayWindow(val from: String, val to: String) {
    private val start = Instant.parse(from)
    private val end = Instant.parse(to)

    fun contains(instant: Instant): Boolean = instant >= start && instant < end
}

fun localDayWindow(now: Instant, zone: ZoneId = ZoneId.systemDefault()): LocalDayWindow {
    val today = now.atZone(zone).toLocalDate()
    val format = DateTimeFormatter.ofPattern("uuuu-MM-dd'T'HH:mm:ssXXX")
    return LocalDayWindow(
        today.atStartOfDay(zone).format(format),
        today.plusDays(1).atStartOfDay(zone).format(format),
    )
}

internal fun completedItems(payload: JSONObject?, now: Instant, zone: ZoneId): List<CompletedItem> {
    val window = localDayWindow(now, zone)
    return payload.objects("tasks").mapNotNull { entry ->
        val path = entry.string("path")
        val at = entry.instant("at") ?: return@mapNotNull null
        val validPath = isTaskPath(path, archived = true) || isTaskPath(path, archived = false)
        if (!validPath || !window.contains(at)) return@mapNotNull null
        CompletedItem(
            path, entry.string("title").ifBlank { path.substringAfterLast('/').removeSuffix(".md") },
            at, projects(entry),
        )
    }.distinctBy { it.path }.sortedWith(compareByDescending<CompletedItem> { it.at }.thenBy { it.path })
}

internal fun inboxItems(payload: JSONObject?): List<InboxItem> {
    val conversations = payload.objects("convs").filter { !it.optBoolean("hidden") && !it.optBoolean("folded") }
        .mapNotNull { entry ->
            val id = entry.string("id")
            val channel = entry.string("ext")
            val chat = entry.string("chat").ifBlank { id.removePrefix("$channel:") }
            if (id.isBlank() || channel.isBlank() || chat.isBlank()) return@mapNotNull null
            InboxItem(
                id = id,
                channel = channel,
                chat = chat,
                name = entry.string("name").ifBlank { chat },
                preview = entry.string("preview"),
                unread = entry.optInt("unread").coerceAtLeast(0),
                atMe = entry.optBoolean("at_me"),
                muted = entry.optBoolean("muted"),
                pinned = entry.optBoolean("pinned"),
                at = entry.instant("last_at"),
            )
        }
    return (conversations + githubItems(payload)).distinctBy { it.id }.sortedWith(
        compareByDescending<InboxItem> { it.atMe && !it.muted }
            .thenByDescending { it.pinned }
            .thenByDescending { it.unread > 0 && !it.muted }
            .thenByDescending { it.at },
    )
}

private fun githubItems(payload: JSONObject?): List<InboxItem> {
    val github = payload?.optJSONObject("channels")?.optJSONObject("github")
        ?.takeIf { it.optBoolean("on") }
    return github?.optJSONObject("view").objects("items").mapNotNull { entry ->
        val item = entry.string("id")
        if (item.isBlank() || entry.instant("done_at") != null) return@mapNotNull null
        InboxItem(
            id = "$GITHUB_INBOX_ID_PREFIX$item",
            channel = "github",
            chat = item,
            name = entry.string("title").ifBlank { item },
            preview = entry.string("repo"),
            unread = if (entry.optBoolean("unread")) 1 else 0,
            at = entry.instant("at"),
        )
    }
}

internal fun inboxChannels(payload: JSONObject?): List<InboxChannel> {
    val channels = payload?.optJSONObject("channels") ?: return emptyList()
    return channels.keys().asSequence().mapNotNull { id ->
        val channel = channels.optJSONObject(id) ?: return@mapNotNull null
        InboxChannel(
            id, channel.string("label").ifBlank { id }, channel.optBoolean("on"),
            channel.optJSONObject("view") != null,
        )
    }.sortedBy { it.id }.toList()
}

internal fun timers(payload: JSONObject?): List<TimerItem> =
    payload.objects("timers").mapNotNull { entry ->
        val id = entry.string("id")
        if (id.isBlank()) return@mapNotNull null
        TimerItem(
            id, entry.string("spec"), entry.string("text"), entry.instant("next_run"),
            entry.optBoolean("enabled"), entry.instant("last_run"),
        )
    }.distinctBy { it.id }.sortedWith(
        compareByDescending<TimerItem> { it.enabled }.thenBy { it.nextRun ?: Instant.MAX },
    )
