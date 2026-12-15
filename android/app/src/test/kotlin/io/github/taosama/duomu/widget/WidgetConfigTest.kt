package io.github.taosama.duomu.widget

import androidx.datastore.preferences.core.PreferenceDataStoreFactory
import java.io.File
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class WidgetConfigTest {
    @get:Rule val directory = TemporaryFolder()

    @Test fun settingsAndCategoryRemainLocalToTheirWidget() = runTest {
        val preferences = PreferenceDataStoreFactory.create(
            scope = backgroundScope,
            produceFile = { File(directory.root, "mailbox.preferences_pb") },
        )
        val store = WidgetConfigStore(preferences)
        val inboxWidget = WidgetConfig(modules = setOf(WidgetModule.INBOX), quickAcknowledge = false)
        val decisionsWidget = WidgetConfig(
            modules = setOf(WidgetModule.PENDING, WidgetModule.NODES),
            filter = WidgetFilter.bound(WidgetFilterType.MACHINE, "pairing", "node-b"),
            density = WidgetDensity.COMFORTABLE,
        )

        store.save(12, inboxWidget)
        store.save(21, decisionsWidget)
        store.select(21, WidgetCategory.NODES)
        assertEquals(inboxWidget, store.read(12))
        assertEquals(decisionsWidget.copy(categoryName = WidgetCategory.NODES.name), store.read(21))
        assertEquals(WidgetConfig(), store.read(11))

        store.restore(mapOf(12 to 42))
        assertEquals(inboxWidget, store.read(42))
        assertEquals(WidgetConfig(), store.read(12))

        store.remove(21)
        assertEquals(WidgetConfig(), store.read(21))
        assertEquals(inboxWidget, store.read(42))
    }

    @Test fun boundFilterUsesCurrentPairingAndExactObject() {
        val filter = WidgetFilter.bound(WidgetFilterType.TASK, "first-pairing", "tasks/ship.md")

        assertTrue(filter.accepts(WidgetModule.PENDING, "first-pairing", taskPath = "tasks/ship.md"))
        assertFalse(filter.accepts(WidgetModule.PENDING, "other-pairing", taskPath = "tasks/ship.md"))
        assertFalse(filter.accepts(WidgetModule.PENDING, "first-pairing", taskPath = "tasks/ship-extra.md"))
        assertFalse(filter.value.contains("ship.md"))
    }

    @Test fun sixLayoutSizesAndDensityCaps() {
        val sizes = mapOf(
            (280f to 76f) to WidgetSize.WIDE_SHORT,
            (280f to 144f) to WidgetSize.WIDE_MEDIUM,
            (280f to 276f) to WidgetSize.WIDE_TALL,
            (148f to 144f) to WidgetSize.SQUARE,
            (148f to 276f) to WidgetSize.NARROW_TALL,
            (88f to 276f) to WidgetSize.STRIP,
        )
        for ((dimensions, size) in sizes) {
            assertEquals(size, WidgetSize.closest(dimensions.first, dimensions.second))
        }
        assertEquals(5, WidgetSize.WIDE_TALL.rowLimit(WidgetDensity.COMPACT, 1f))
        assertEquals(4, WidgetSize.WIDE_TALL.rowLimit(WidgetDensity.COMFORTABLE, 1f))
        assertEquals(2, WidgetSize.WIDE_TALL.rowLimit(WidgetDensity.COMFORTABLE, 1.5f))
        assertEquals(1, WidgetSize.WIDE_SHORT.rowLimit(WidgetDensity.COMFORTABLE, 2f))
    }
}
