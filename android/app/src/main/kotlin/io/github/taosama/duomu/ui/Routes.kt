package io.github.taosama.duomu.ui

import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.net.Uri
import io.github.taosama.duomu.data.TaskItem
import java.net.URLDecoder
import java.net.URLEncoder

object Routes {
    private const val ROUTE = "route"
    private const val SCOPE = "scope"
    private val entryId = Regex("e[0-9]+")
    private val taskFile = Regex("tasks/(?:done/)?[^/\\\\]+\\.md")
    private val componentLimit = 512

    // Every Hub page opens MAIN; pages since the rename also open MAIN_RENAMED and
    // show it in the address bar. See docs/runbook/main-chat-route.md.
    private const val MAIN = "#/collie"
    private const val MAIN_RENAMED = "#/duomu"

    fun home() = MAIN
    fun inbox() = "#/auto/inbox"
    fun devices() = "#/devices/machines"
    fun timers() = "#/auto/timers"
    fun workbench() = "#/wb"
    fun workbenchMessages() = "#/wb/_/messages"
    fun completed() = "#/wb/_/completed/all"

    fun decision(id: String) = id.takeIf(entryId::matches)?.let { "#/d/$it" }
    fun entry(id: String) = id.takeIf(entryId::matches)?.let { "$MAIN?entry=$it" }
    fun pane(id: String) = component(id)?.let { "#/p/$it" }
    fun paneDecision(id: String) = component(id)?.let { "#/d/pane/$it" }
    fun task(path: String) = taskPath(path)?.let { "#/auto/memory?file=$it" }
    fun delivery(path: String) =
        path.takeUnless { it.startsWith("tasks/done/") }?.let(::taskPath)?.let { "$MAIN?delivery=$it" }

    internal fun deliveryFor(task: TaskItem): String? = task.delivery
        ?.takeIf { it.summary.isNotBlank() || it.artifacts.isNotEmpty() }
        ?.let { delivery(task.path) }

    fun inbox(channel: String, convId: String, topic: String? = null): String? {
        val channelPart = channel.takeIf { it.matches(Regex("[a-z][a-z0-9-]{0,31}")) } ?: return null
        val conversation = component(convId)?.replace("!", "%21")?.replace("'", "%27")
            ?.replace("(", "%28")?.replace(")", "%29")?.replace("*", "%2A") ?: return null
        if (topic != null && channel != "larkx") return null
        val topicPart = topic?.let { it.takeIf { value -> value.matches(Regex("[A-Za-z0-9_-]{1,128}")) } ?: return null }
        return "#/inbox/$channelPart/$conversation" + (topicPart?.let { "/$it" } ?: "")
    }

    fun intent(context: Context, route: String, expectedScope: String? = null): Intent =
        Intent(context, RouteActivity::class.java)
            .setData(Uri.Builder().scheme("collie-app").authority("open")
                .appendQueryParameter(ROUTE, route)
                .appendQueryParameter(SCOPE, expectedScope.orEmpty()).build())
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)

    fun pendingIntent(context: Context, route: String, expectedScope: String): PendingIntent =
        PendingIntent.getActivity(context, 0, intent(context, route, expectedScope), PendingIntent.FLAG_IMMUTABLE)

    internal fun route(intent: Intent): String? = intent.data?.getQueryParameter(ROUTE)?.takeIf(::valid)
    internal fun expectedScope(intent: Intent): String? =
        intent.data?.getQueryParameter(SCOPE)?.takeIf(String::isNotEmpty)

    internal fun valid(address: String): Boolean {
        if (address.length > 6200) return false
        val route = if (address == MAIN_RENAMED || address.startsWith("$MAIN_RENAMED?")) {
            MAIN + address.removePrefix(MAIN_RENAMED)
        } else address
        val canonical = when {
            route in setOf(
                home(), inbox(), devices(), timers(), workbench(), workbenchMessages(), completed(),
                "#/devices", "#/auto",
            ) -> route
            route.startsWith("#/p/") -> decode(route.removePrefix("#/p/"))?.let(::pane)
            route.startsWith("#/d/pane/") -> decode(route.removePrefix("#/d/pane/"))?.let(::paneDecision)
            route.startsWith("#/d/") -> decision(route.removePrefix("#/d/"))
            route.startsWith("#/auto/memory?file=") -> decode(route.substringAfter("="))?.let(::task)
            route.startsWith("$MAIN?delivery=") -> decode(route.substringAfter("="))?.let(::delivery)
            route.startsWith("$MAIN?entry=") -> entry(route.substringAfter("="))
            route.startsWith("#/inbox/") -> {
                val parts = route.removePrefix("#/inbox/").split('/').map(::decode)
                if (parts.size !in 2..3 || parts.any { it == null }) return false
                inbox(requireNotNull(parts[0]), requireNotNull(parts[1]), parts.getOrNull(2))
            }
            else -> null
        }
        return route == canonical
    }

    private fun taskPath(path: String): String? = path.takeIf {
        safe(it) && taskFile.matches(it) && it.split('/').none { part -> part == "." || part == ".." }
    }?.let(::encode)

    private fun component(value: String): String? = value.takeIf {
        safe(it) && it != "." && it != ".." && '\\' !in it
    }?.let(::encode)

    private fun safe(value: String): Boolean = value.isNotBlank() && value.length <= componentLimit &&
        value.none { it.isISOControl() || it == '\uFFFD' } &&
        Charsets.UTF_8.newEncoder().canEncode(value)

    // Java form encoding differs from encodeURIComponent on spaces and punctuation.
    private fun encode(value: String): String = URLEncoder.encode(value, Charsets.UTF_8)
        .replace("+", "%20").replace("%21", "!").replace("%27", "'").replace("%28", "(")
        .replace("%29", ")").replace("%7E", "~")

    private fun decode(value: String): String? = try {
        URLDecoder.decode(value, Charsets.UTF_8)
    } catch (_: IllegalArgumentException) {
        null
    }
}
