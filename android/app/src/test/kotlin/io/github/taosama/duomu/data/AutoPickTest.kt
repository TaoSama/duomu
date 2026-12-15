package io.github.taosama.duomu.data

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.Duration
import java.time.Instant

class AutoPickTest {

    @Test
    fun countdownFormatsUnderOneHourAsMmSs() {
        assertEquals("00:00", formatAutoPickRemaining(Duration.ZERO))
        assertEquals("00:00", formatAutoPickRemaining(Duration.ofSeconds(-5)))
        assertEquals("00:01", formatAutoPickRemaining(Duration.ofSeconds(1)))
        assertEquals("00:02", formatAutoPickRemaining(Duration.ofMillis(1_500)))
        assertEquals("00:59", formatAutoPickRemaining(Duration.ofSeconds(59)))
        assertEquals("01:00", formatAutoPickRemaining(Duration.ofSeconds(60)))
        assertEquals("29:42", formatAutoPickRemaining(Duration.ofSeconds(1_782)))
        assertEquals("59:59", formatAutoPickRemaining(Duration.ofSeconds(3_599)))
    }

    @Test
    fun countdownFormatsOneHourAndAboveAsHMMss() {
        assertEquals("1:00:00", formatAutoPickRemaining(Duration.ofSeconds(3_600)))
        assertEquals("1:01:01", formatAutoPickRemaining(Duration.ofSeconds(3_661)))
        assertEquals("12:34:56", formatAutoPickRemaining(Duration.ofSeconds(45_296)))
    }

    @Test
    fun parsesAutoPickObjectWithUtcAndOffsetDeadlines() {
        val utc = JSONObject("""{"auto_pick":{"choice":"补一轮修清再合（推荐）","deadline":"2026-12-11T12:00:00Z"}}""")
        val pick = utc.autoPick()
        assertEquals("补一轮修清再合（推荐）", pick?.choice)
        assertEquals(Instant.parse("2026-12-11T12:00:00Z"), pick?.deadline)

        val offset = JSONObject("""{"auto_pick":{"choice":"B","deadline":"2026-12-11T20:00:00+08:00"}}""")
        assertEquals(Instant.parse("2026-12-11T12:00:00Z"), offset.autoPick()?.deadline)
    }

    @Test
    fun missingOrMalformedAutoPickYieldsNull() {
        assertNull(JSONObject("{}").autoPick())
        assertNull(JSONObject("""{"auto_pick":{}}""").autoPick())
        assertNull(JSONObject("""{"auto_pick":{"choice":"","deadline":"2026-12-11T12:00:00Z"}}""").autoPick())
        assertNull(JSONObject("""{"auto_pick":{"choice":"B","deadline":"not-a-date"}}""").autoPick())
        assertNull(null.autoPick())
    }

    @Test
    fun parsesReceiptPageWithNumericAndStringCursors() {
        val page = parseAutoPickReceiptPage(
            JSONObject(
                """
                {
                  "receipts":[
                    {"id":"e1","choice":"B","settled_at":"2026-12-11T12:30:00Z","cursor":101},
                    {"id":"e2","choice":"A","settled_at":"2026-12-11T12:31:00Z","cursor":"102"}
                  ],
                  "cursor":102,
                  "has_more":false
                }
                """.trimIndent(),
            ),
        )
        assertEquals(2, page.receipts.size)
        assertEquals(101L, page.receipts[0].cursor)
        assertEquals(102L, page.receipts[1].cursor)
        assertEquals("e1", page.receipts[0].id)
        assertEquals(Instant.parse("2026-12-11T12:30:00Z"), page.receipts[0].settledAt)
        assertEquals(102L, page.cursor)
        assertFalse(page.hasMore)
    }

    @Test
    fun receiptPageToleratesMissingFieldsAndBlankIds() {
        val page = parseAutoPickReceiptPage(
            JSONObject("""{"receipts":[{"choice":"B"},{"id":"e9"}],"has_more":true}"""),
        )
        assertEquals(1, page.receipts.size)
        assertEquals("e9", page.receipts[0].id)
        assertNull(page.receipts[0].settledAt)
        assertNull(page.cursor)
        assertTrue(page.hasMore)
    }

    @Test
    fun choicePreviewIsCodePointSafeAndTruncates() {
        assertEquals("短 文本", compactAutoPickChoice("  短  文本\n"))
        val long = "字".repeat(30)
        val preview = compactAutoPickChoice(long, maxCodePoints = 10)
        assertEquals(11, preview.codePointCount(0, preview.length))
        assertTrue(preview.endsWith("…"))
    }

    @Test
    fun trackerInitializesCursorWithoutReplayingHistory() {
        val tracker = AutoPickReceiptTracker()
        val initial = parseAutoPickReceiptPage(
            JSONObject(
                """{"receipts":[{"id":"old1","choice":"A","cursor":1}],"cursor":50,"has_more":true}""",
            ),
        )
        tracker.initialize(initial)
        assertTrue(tracker.initialized)
        assertEquals(50L, tracker.cursor)

        // The init page ids are known but were never returned as fresh receipts.
        val next = tracker.ingest(
            parseAutoPickReceiptPage(JSONObject("""{"receipts":[{"id":"old1","cursor":51}],"cursor":60}""")),
        )
        assertTrue(next.isEmpty())
        assertEquals(60L, tracker.cursor)
    }

    @Test
    fun trackerDeduplicatesByDecisionIdAndAdvancesCursor() {
        val tracker = AutoPickReceiptTracker(initial = AutoPickCursorState(initialized = true, cursor = 10))
        val first = tracker.ingest(
            parseAutoPickReceiptPage(
                JSONObject(
                    """{"receipts":[{"id":"e1","cursor":11},{"id":"e2","cursor":12}],"cursor":12,"has_more":true}""",
                ),
            ),
        )
        assertEquals(listOf("e1", "e2"), first.map { it.id })
        assertEquals(12L, tracker.cursor)

        // Overlapping page (same ids plus one new) must only surface the new decision.
        val second = tracker.ingest(
            parseAutoPickReceiptPage(
                JSONObject(
                    """{"receipts":[{"id":"e2","cursor":12},{"id":"e3","cursor":13}],"cursor":13}""",
                ),
            ),
        )
        assertEquals(listOf("e3"), second.map { it.id })

        val restored = AutoPickReceiptTracker(tracker.state())
        val afterRestart = restored.ingest(
            parseAutoPickReceiptPage(JSONObject("""{"receipts":[{"id":"e3","cursor":13}],"cursor":13}""")),
        )
        assertTrue(afterRestart.isEmpty())
    }
}
