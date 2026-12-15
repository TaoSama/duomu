package io.github.taosama.duomu.ui

import androidx.annotation.StringRes
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp

@Composable
internal fun SettingsSection(
    @StringRes title: Int,
    headerAction: (@Composable () -> Unit)? = null,
    content: @Composable () -> Unit,
) {
    CompanionCard {
        Column {
            Row(
                Modifier.fillMaxWidth().heightIn(min = 36.dp).padding(horizontal = 14.dp, vertical = 5.dp),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    stringResource(title),
                    Modifier.semantics { heading() },
                    style = MaterialTheme.typography.titleSmall,
                )
                headerAction?.invoke()
            }
            CompanionDivider()
            content()
        }
    }
}

@Composable
internal fun SettingsActionRow(
    title: String,
    detail: String = "",
    trailingText: String? = null,
    status: String? = null,
    statusTone: Color = duomuColors.ok,
    onClick: (() -> Unit)? = null,
) {
    val action = if (onClick != null) Modifier.clickable(role = Role.Button, onClick = onClick) else Modifier
    Row(
        Modifier.fillMaxWidth().heightIn(min = 48.dp).then(action)
            .padding(horizontal = 14.dp, vertical = 6.dp),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        SettingsText(title, detail, Modifier.weight(1f))
        if (trailingText != null) {
            Text(trailingText, color = duomuColors.fg2, style = MaterialTheme.typography.labelMedium)
        }
        if (status != null) {
            SettingsPill(status, statusTone)
        }
        if (onClick != null) DisclosureChevron()
    }
}

@Composable
internal fun SettingsText(title: String, detail: String, modifier: Modifier = Modifier) {
    Column(modifier, verticalArrangement = Arrangement.spacedBy(2.dp)) {
        Text(title, style = MaterialTheme.typography.bodyMedium)
        if (detail.isNotBlank()) SettingsDetail(detail)
    }
}

@Composable
internal fun SettingsDetail(text: String, modifier: Modifier = Modifier) {
    Text(text, modifier, color = duomuColors.fg3, style = MaterialTheme.typography.bodySmall)
}
