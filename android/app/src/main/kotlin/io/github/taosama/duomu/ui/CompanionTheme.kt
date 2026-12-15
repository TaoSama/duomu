package io.github.taosama.duomu.ui

import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Typography
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.sp

private fun colorScheme(dark: Boolean, colors: DuomuColors) =
    (if (dark) darkColorScheme() else lightColorScheme()).copy(
        primary = colors.accent,
        onPrimary = colors.onAccent,
        primaryContainer = colors.bg3,
        onPrimaryContainer = colors.fg,
        secondary = colors.info,
        onSecondary = colors.bg,
        background = colors.bg,
        onBackground = colors.fg,
        surface = colors.bg,
        onSurface = colors.fg,
        onSurfaceVariant = colors.fg3,
        surfaceContainerLowest = colors.bg,
        surfaceContainerLow = colors.bg2,
        surfaceContainer = colors.bg2,
        surfaceContainerHigh = colors.bg3,
        surfaceContainerHighest = colors.bg3,
        outline = colors.line2,
        outlineVariant = colors.line,
        tertiary = colors.ok,
        tertiaryContainer = colors.bg2,
        onTertiaryContainer = colors.ok,
        error = colors.danger,
        onError = colors.onDanger,
        errorContainer = colors.attnSoft,
        onErrorContainer = colors.attn,
        inverseSurface = colors.accent,
        inverseOnSurface = colors.onAccent,
        inversePrimary = colors.onAccent,
    )

private val LightScheme = colorScheme(false, LightDuomuColors)
private val DarkScheme = colorScheme(true, DarkDuomuColors)

private fun type(size: Int, height: Int, weight: FontWeight = FontWeight.Normal) =
    TextStyle(fontSize = size.sp, lineHeight = height.sp, fontWeight = weight)

private val CompanionTypography = Typography(
    headlineMedium = type(20, 27, FontWeight.SemiBold),
    titleLarge = type(16, 23, FontWeight.SemiBold),
    titleMedium = type(14, 20, FontWeight.SemiBold),
    titleSmall = type(13, 19, FontWeight.SemiBold),
    bodyLarge = type(14, 21),
    bodyMedium = type(14, 20),
    bodySmall = type(12, 17),
    labelLarge = type(13, 18, FontWeight.Medium),
    labelMedium = type(12, 17, FontWeight.Medium),
    labelSmall = type(11, 15, FontWeight.Medium),
)

@Composable
internal fun CompanionTheme(content: @Composable () -> Unit) {
    val dark = isSystemInDarkTheme()
    CompositionLocalProvider(LocalDuomuColors provides if (dark) DarkDuomuColors else LightDuomuColors) {
        MaterialTheme(
            colorScheme = if (dark) DarkScheme else LightScheme,
            typography = CompanionTypography,
            content = content,
        )
    }
}
