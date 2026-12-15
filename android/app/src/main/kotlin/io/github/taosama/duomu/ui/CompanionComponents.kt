package io.github.taosama.duomu.ui

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.Text
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import io.github.taosama.duomu.R

internal val PagePadding = 16.dp
internal val CompanionControlShape = RoundedCornerShape(8.dp)

@Composable
internal fun CompanionCard(content: @Composable () -> Unit) {
    val colors = duomuColors
    Surface(
        modifier = Modifier.fillMaxWidth(),
        shape = RoundedCornerShape(14.dp),
        color = colors.bg,
        contentColor = colors.fg,
        border = BorderStroke(1.dp, colors.line),
        content = content,
    )
}

@Composable
internal fun CompanionDivider(modifier: Modifier = Modifier) {
    HorizontalDivider(modifier, thickness = 1.dp, color = duomuColors.line)
}

@Composable
internal fun DisclosureChevron() {
    val color = duomuColors.fg3
    val rtl = LocalLayoutDirection.current == LayoutDirection.Rtl
    Canvas(Modifier.size(12.dp)) {
        val fromX = size.width * if (rtl) 0.65f else 0.35f
        val toX = size.width - fromX
        val middle = Offset(toX, center.y)
        val stroke = 1.25.dp.toPx()
        drawLine(color, Offset(fromX, size.height * 0.2f), middle, stroke, StrokeCap.Round)
        drawLine(color, middle, Offset(fromX, size.height * 0.8f), stroke, StrokeCap.Round)
    }
}

@Composable
internal fun CollieMark(modifier: Modifier = Modifier) {
    Icon(painterResource(R.drawable.ic_collie_mark), null, modifier.size(25.dp), tint = duomuColors.fg)
}

@Composable
internal fun CompanionButton(
    text: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    primary: Boolean = false,
    enabled: Boolean = true,
    destructive: Boolean = false,
) {
    val colors = duomuColors
    val emphasis = if (destructive) colors.danger else colors.accent
    val onEmphasis = if (destructive) colors.onDanger else colors.onAccent
    val background = if (primary && enabled) emphasis else colors.bg
    val border = when {
        primary && enabled -> emphasis
        destructive -> colors.danger.copy(alpha = 0.55f)
        else -> colors.line2
    }
    val foreground = when {
        !enabled -> colors.fg4
        primary -> onEmphasis
        destructive -> colors.danger
        else -> colors.fg
    }
    Box(
        modifier.defaultMinSize(minWidth = 48.dp, minHeight = 48.dp)
            .clip(CompanionControlShape)
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(vertical = 5.dp),
        contentAlignment = Alignment.Center,
    ) {
        Box(
            Modifier.clip(CompanionControlShape)
                .background(background)
                .border(1.dp, border, CompanionControlShape)
                .padding(horizontal = 12.dp, vertical = 7.dp),
            contentAlignment = Alignment.Center,
        ) {
            Text(text, style = MaterialTheme.typography.labelLarge, color = foreground)
        }
    }
}

@Composable
internal fun CompanionSwitch(
    checked: Boolean,
    onCheckedChange: (Boolean) -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
) {
    val colors = duomuColors
    Box(
        modifier.size(48.dp)
            .toggleable(
                value = checked,
                enabled = enabled,
                role = Role.Switch,
                onValueChange = onCheckedChange,
            )
            .alpha(if (enabled) 1f else 0.38f),
        contentAlignment = Alignment.Center,
    ) {
        Box(
            Modifier.size(width = 38.dp, height = 22.dp)
                .background(if (checked) colors.accent else colors.line2, CircleShape)
                .padding(3.dp),
        ) {
            Box(
                Modifier.align(if (checked) Alignment.CenterEnd else Alignment.CenterStart)
                    .size(16.dp)
                    .background(if (checked) colors.onAccent else colors.bg, CircleShape),
            )
        }
    }
}
