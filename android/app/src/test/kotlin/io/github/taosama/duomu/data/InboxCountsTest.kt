package io.github.taosama.duomu.data

import org.junit.Assert.assertEquals
import org.junit.Test

class InboxCountsTest {

    @Test
    fun homeCountCountsOnlyUnmutedImConversationsAndExcludesGithubItems() {
        val items = listOf(
            InboxItem(id = "chat:main", channel = "larkx", unread = 4),
            InboxItem(id = "wechat:direct", channel = "wechat", unread = 2),
            InboxItem(id = "chat:mention-only", channel = "larkx", unread = 0, atMe = true),
            InboxItem(id = "chat:muted", channel = "larkx", muted = true, unread = 7),
            InboxItem(id = "github:pr_42", channel = "github", unread = 1),
            InboxItem(id = "github:pr_43", channel = "github", unread = 1),
            InboxItem(id = "github:pr_44", channel = "github", unread = 1),
            InboxItem(id = "github:pr_45", channel = "github", unread = 1),
        )

        val counts = items.inboxCounts()

        // Web workbench badge: convs with unread > 0 and !muted — the four GitHub boolean items
        // and the muted 7-message conversation are excluded; the @-only row has no unread count.
        assertEquals(2, counts.unreadConversations)
        // Widget settings summary keeps the historical "unread or @-mention rows" semantics,
        // including muted conversations and synthetic GitHub items.
        assertEquals(8, counts.attentionItems)
    }

    @Test
    fun emptyInboxHasZeroCounts() {
        val counts = emptyList<InboxItem>().inboxCounts()
        assertEquals(0, counts.unreadConversations)
        assertEquals(0, counts.attentionItems)
    }

    @Test
    fun mutedAndMentionOnlyRowsStayOutOfHomeCountButStayAttention() {
        val items = listOf(
            InboxItem(id = "chat:muted", muted = true, unread = 3),
            InboxItem(id = "chat:mention", atMe = true),
        )

        val counts = items.inboxCounts()

        assertEquals(0, counts.unreadConversations)
        assertEquals(2, counts.attentionItems)
    }
}
