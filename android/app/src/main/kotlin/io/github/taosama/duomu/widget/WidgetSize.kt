package io.github.taosama.duomu.widget

import android.appwidget.AppWidgetManager
import android.content.Context
import android.util.SizeF
import androidx.compose.ui.unit.DpSize
import androidx.compose.ui.unit.dp

private const val WIDE_WIDTH = 280

enum class WidgetSize(
    val label: String,
    private val widthDp: Int,
    private val heightDp: Int,
    private val maximumRows: Int,
    internal val showCategories: Boolean,
    internal val canAcknowledge: Boolean,
) {
    WIDE_SHORT("4×1", WIDE_WIDTH, 76, 1, false, false),
    WIDE_MEDIUM("4×2", WIDE_WIDTH, 144, 2, true, true),
    WIDE_TALL("4×4", WIDE_WIDTH, 276, 5, true, true),
    SQUARE("2×2", 148, 144, 2, true, false),
    NARROW_TALL("2×4", 148, 276, 4, true, true),
    STRIP("1×4", 88, 276, 4, false, false),
    ;

    internal val size = DpSize(widthDp.dp, heightDp.dp)
    internal val isWide = widthDp >= WIDE_WIDTH

    internal fun rowLimit(density: WidgetDensity, fontScale: Float): Int {
        val comfortable = if (density == WidgetDensity.COMFORTABLE && maximumRows >= 4) 1 else 0
        val largeText = when {
            fontScale >= 1.5f && maximumRows >= 4 -> 2
            fontScale >= 1.3f && maximumRows >= 2 -> 1
            else -> 0
        }
        return (maximumRows - comfortable - largeText).coerceAtLeast(1)
    }

    companion object {
        fun current(context: Context, appWidgetId: Int): WidgetSize {
            val options = AppWidgetManager.getInstance(context).getAppWidgetOptions(appWidgetId)
            val sizes = options.getParcelableArrayList(AppWidgetManager.OPTION_APPWIDGET_SIZES, SizeF::class.java)
            val portrait = sizes?.minByOrNull { it.width }
            val width = portrait?.width ?: options.getInt(AppWidgetManager.OPTION_APPWIDGET_MIN_WIDTH).toFloat()
            val height = portrait?.height ?: options.getInt(AppWidgetManager.OPTION_APPWIDGET_MAX_HEIGHT).toFloat()
            return if (width > 0 && height > 0) closest(width, height) else WIDE_MEDIUM
        }

        internal fun closest(width: Float, height: Float): WidgetSize = entries.minBy { size ->
            val x = (width - size.widthDp) / WIDE_WIDTH
            val y = (height - size.heightDp) / WIDE_TALL.heightDp
            x * x + y * y
        }
    }
}
