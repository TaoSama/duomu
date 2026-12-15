package io.github.taosama.duomu.ui

import io.github.taosama.duomu.sync.SyncStatus
import org.junit.Assert.assertEquals
import org.junit.Test
import java.time.Instant

class HomeChromeTest {
    private val now: Instant = Instant.parse("2026-12-07T04:30:00Z")

    @Test
    fun syncPillOnlyUsesOkGreenForSyncedJustNowAndKeepsOtherStatesUnchanged() {
        assertEquals(SyncPillTone.OK, syncPillTone(SyncStatus.SYNCED, now, now, syncing = false))
        assertEquals(SyncPillTone.OK, syncPillTone(SyncStatus.SYNCED, now.minusSeconds(59), now, syncing = false))
        assertEquals(SyncPillTone.MUTED, syncPillTone(SyncStatus.SYNCED, now.minusSeconds(60), now, syncing = false))
        assertEquals(SyncPillTone.MUTED, syncPillTone(SyncStatus.SYNCED, now.minusSeconds(15 * 60), now, syncing = false))
        assertEquals(SyncPillTone.MUTED, syncPillTone(SyncStatus.SYNCED, now.minusSeconds(25 * 60), now, syncing = false))
        assertEquals(SyncPillTone.MUTED, syncPillTone(SyncStatus.SYNCED, null, now, syncing = false))
        assertEquals(SyncPillTone.MUTED, syncPillTone(SyncStatus.CONNECTING, now, now, syncing = false))
        assertEquals(SyncPillTone.INFO, syncPillTone(SyncStatus.CONNECTING, now, now, syncing = true))
        assertEquals(SyncPillTone.INFO, syncPillTone(SyncStatus.SYNCED, now, now, syncing = true))
        assertEquals(SyncPillTone.ATTN, syncPillTone(SyncStatus.OFFLINE, now, now, syncing = false))
    }
}
