package io.github.taosama.duomu.data

/**
 * Single reduction of [Dashboard.inbox] for the home inbox cell and the widget settings summary.
 *
 * The home cell mirrors the web workbench badge (`web/workbench-readouts.js`): only IM
 * conversations carried by `inbox.convs` with a positive unread count and not muted are counted.
 * Hidden/folded conversations are already removed by [inboxItems]. The GitHub market channel is
 * merged into [Dashboard.inbox] as synthetic `github:<item>` rows whose unread flag is a per-item
 * boolean from `channels.github.view.items` (the extension's own `view.count` may disagree with
 * those items); those rows stay visible in the inbox list and widget rows but are not IM
 * conversations and never inflate the conversation badge.
 */
internal data class InboxCounts(
    /** Unread, non-muted IM conversations — the web shell badge口径. */
    val unreadConversations: Int,
    /** Every row needing attention: unread or @-mention, including muted and GitHub items. */
    val attentionItems: Int,
)

/** Prefix of the synthetic rows produced from the GitHub channel's view items. */
internal const val GITHUB_INBOX_ID_PREFIX = "github:"

/** The row needs the user's attention: an unread message or an @-mention (muted/GitHub rows included). */
internal val InboxItem.needsAttention: Boolean
    get() = unread > 0 || atMe

/** An IM conversation that drives the web-aligned unread badge: not a synthetic GitHub row, unread, not muted. */
internal val InboxItem.isUnreadConversation: Boolean
    get() = !id.startsWith(GITHUB_INBOX_ID_PREFIX) && unread > 0 && !muted

internal fun List<InboxItem>.inboxCounts(): InboxCounts {
    var unreadConversations = 0
    var attentionItems = 0
    for (item in this) {
        if (item.needsAttention) attentionItems++
        if (item.isUnreadConversation) unreadConversations++
    }
    return InboxCounts(
        unreadConversations = unreadConversations,
        attentionItems = attentionItems,
    )
}
