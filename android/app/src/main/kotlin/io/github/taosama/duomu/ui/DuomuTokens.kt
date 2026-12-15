package io.github.taosama.duomu.ui

import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.graphics.Color

@Immutable
internal data class DuomuColors(
    val bg: Color,
    val bg2: Color,
    val bg3: Color,
    val line: Color,
    val line2: Color,
    val fg: Color,
    val fg2: Color,
    val fg3: Color,
    val fg4: Color,
    val accent: Color,
    val onAccent: Color,
    val attn: Color,
    val attnSoft: Color,
    val ok: Color,
    val info: Color,
    val danger: Color,
    val onDanger: Color,
)

internal val LightDuomuColors = DuomuColors(
    bg = Color.White,
    bg2 = Color(0xFFF7F7F6),
    bg3 = Color(0xFFEFEFED),
    line = Color(0xFFE9E9E6),
    line2 = Color(0xFFDCDCD8),
    fg = Color(0xFF111111),
    fg2 = Color(0xFF474A52),
    fg3 = Color(0xFF5C6069),
    fg4 = Color(0xFF80848C),
    accent = Color(0xFF111111),
    onAccent = Color.White,
    attn = Color(0xFFA1490A),
    attnSoft = Color(0xFFFBF3E8),
    ok = Color(0xFF13773A),
    info = Color(0xFF1D4ED8),
    danger = Color(0xFFB42318),
    onDanger = Color.White,
)

internal val DarkDuomuColors = DuomuColors(
    bg = Color(0xFF0B0B0C),
    bg2 = Color(0xFF131315),
    bg3 = Color(0xFF1C1C1F),
    line = Color(0xFF232326),
    line2 = Color(0xFF313135),
    fg = Color(0xFFECECEE),
    fg2 = Color(0xFFB8BAC0),
    fg3 = Color(0xFF8E9299),
    fg4 = Color(0xFF64676E),
    accent = Color(0xFFF2F2F0),
    onAccent = Color(0xFF0B0B0C),
    attn = Color(0xFFF0A24A),
    attnSoft = Color(0xFF21190F),
    ok = Color(0xFF4ADE80),
    info = Color(0xFF6EA8FE),
    danger = Color(0xFFF26D6D),
    onDanger = Color(0xFF0B0B0C),
)

internal val LocalDuomuColors = staticCompositionLocalOf { LightDuomuColors }

internal val duomuColors: DuomuColors
    @Composable get() = LocalDuomuColors.current
