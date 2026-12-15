package io.github.taosama.duomu.widget

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CheckboxDefaults
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.listSaver
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.colorResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.activeBlocked
import io.github.taosama.duomu.data.activeLeaders
import io.github.taosama.duomu.data.enabledTimerCount
import io.github.taosama.duomu.data.inboxCounts
import io.github.taosama.duomu.data.onlineComputerCount

private val previewSizes = listOf(
    WidgetSize.WIDE_TALL, WidgetSize.WIDE_MEDIUM, WidgetSize.WIDE_SHORT,
    WidgetSize.SQUARE, WidgetSize.NARROW_TALL, WidgetSize.STRIP,
)

private val choiceShape = RoundedCornerShape(8.dp)

@Composable
internal fun WidgetSettings(
    initial: WidgetConfig,
    dashboard: Dashboard,
    scope: String?,
    currentSize: WidgetSize,
    onClose: () -> Unit,
    onSave: (WidgetConfig, (String) -> Unit) -> Unit,
) {
    var config by rememberSaveable(stateSaver = widgetConfigSaver) { mutableStateOf(initial) }
    var preview by rememberSaveable(currentSize) { mutableStateOf(currentSize) }
    var error by rememberSaveable { mutableStateOf<String?>(null) }
    var submitting by remember { mutableStateOf(false) }
    val bound = config.filter.type == WidgetFilterType.TASK || config.filter.type == WidgetFilterType.MACHINE
    val canSave = config.modules.isNotEmpty() && (!bound || config.filter.value.isNotEmpty())

    PaperTheme {
        Scaffold(
            containerColor = MaterialTheme.colorScheme.background,
            bottomBar = {
                Surface(color = MaterialTheme.colorScheme.background) {
                    Column {
                        PaperDivider()
                        Row(
                            modifier = Modifier.fillMaxWidth().navigationBarsPadding()
                                .padding(horizontal = 20.dp, vertical = 6.dp),
                            horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.End),
                        ) {
                            TextButton(
                                onClick = onClose,
                                enabled = !submitting,
                                colors = ButtonDefaults.textButtonColors(contentColor = colorResource(R.color.mailbox_stamp)),
                            ) { Text(stringResource(R.string.mailbox_settings_cancel)) }
                            Button(
                                enabled = canSave && !submitting,
                                shape = choiceShape,
                                onClick = {
                                    submitting = true
                                    error = null
                                    onSave(config) {
                                        error = it
                                        submitting = false
                                    }
                                },
                            ) { Text(stringResource(R.string.mailbox_settings_save)) }
                        }
                    }
                }
            },
        ) { padding ->
            Column(
                Modifier.fillMaxSize().padding(padding).verticalScroll(rememberScrollState())
                    .padding(start = 20.dp, end = 20.dp, top = 20.dp, bottom = 16.dp),
            ) {
                Text(
                    stringResource(R.string.mailbox_settings_title),
                    style = MaterialTheme.typography.headlineSmall,
                    fontFamily = FontFamily.Serif,
                    fontWeight = FontWeight.SemiBold,
                )
                Text(
                    stringResource(R.string.mailbox_settings_current_size, currentSize.label),
                    modifier = Modifier.padding(top = 4.dp),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                ChoiceRow(Modifier.padding(top = 4.dp)) {
                    previewSizes.forEach { size ->
                        PaperChoice(size.label, preview == size) { preview = size }
                    }
                }
                if (preview != currentSize) {
                    SizeDetails(preview, config.density)
                }
                Spacer(Modifier.height(4.dp))

                WidgetModule.entries.forEach { module ->
                    val selected = module in config.modules
                    val enabled = !selected || (
                        config.modules.size > 1 &&
                            (config.filter.type != WidgetFilterType.PENDING || module != WidgetModule.PENDING)
                        )
                    val description = if (scope == null) stringResource(module.description) else dashboard.settingsSummary(module)
                    SettingCheck(stringResource(module.label), description, selected, enabled) { checked ->
                        config = config.copy(
                            modules = if (checked) config.modules + module else config.modules - module,
                        )
                    }
                }
                SettingCheck(
                    stringResource(R.string.mailbox_settings_quick_action),
                    stringResource(R.string.mailbox_settings_quick_action_explanation),
                    config.quickAcknowledge,
                ) {
                    config = config.copy(quickAcknowledge = it)
                }
                PaperDivider()

                SectionLabel(stringResource(R.string.mailbox_settings_filter))
                ChoiceRow {
                    WidgetFilterType.entries.forEach { type ->
                        PaperChoice(stringResource(type.label), config.filter.type == type) {
                            if (config.filter.type != type) {
                                val modules = if (type == WidgetFilterType.PENDING) {
                                    config.modules + WidgetModule.PENDING
                                } else config.modules
                                config = config.copy(filter = WidgetFilter(type), modules = modules)
                            }
                        }
                    }
                }
                if (bound) {
                    FilterTargets(config.filter, dashboard, scope) { config = config.copy(filter = it) }
                }

                SectionLabel(stringResource(R.string.mailbox_settings_density))
                ChoiceRow {
                    WidgetDensity.entries.forEach { density ->
                        PaperChoice(stringResource(density.label), config.density == density) {
                            config = config.copy(density = density)
                        }
                    }
                }
                error?.let { Text(it, color = MaterialTheme.colorScheme.error) }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ChoiceRow(modifier: Modifier = Modifier, content: @Composable () -> Unit) {
    FlowRow(
        modifier = modifier.fillMaxWidth().selectableGroup(),
        horizontalArrangement = Arrangement.spacedBy(5.dp),
    ) {
        content()
    }
}

@Composable
private fun PaperChoice(label: String, selected: Boolean, onClick: () -> Unit) {
    val colors = MaterialTheme.colorScheme
    Box(
        modifier = Modifier.widthIn(min = 48.dp).heightIn(min = 48.dp)
            .selectable(selected = selected, role = Role.RadioButton, onClick = onClick),
        contentAlignment = Alignment.Center,
    ) {
        Surface(
            shape = choiceShape,
            color = if (selected) colors.primary else colors.surfaceContainer,
            contentColor = if (selected) colors.onPrimary else colors.onSurfaceVariant,
            border = if (selected) null else BorderStroke(1.dp, colors.outline),
        ) {
            Box(
                modifier = Modifier.widthIn(min = 46.dp).heightIn(min = 30.dp).padding(horizontal = 8.dp),
                contentAlignment = Alignment.Center,
            ) {
                Text(label, style = MaterialTheme.typography.labelMedium, fontWeight = FontWeight.Medium)
            }
        }
    }
}

@Composable
private fun SizeDetails(size: WidgetSize, density: WidgetDensity) {
    val rows = size.rowLimit(density, LocalDensity.current.fontScale)
    val detail = if (size.showCategories) R.string.mailbox_settings_size_details_with_tabs
    else R.string.mailbox_settings_size_details
    Text(
        stringResource(detail, size.label, rows),
        modifier = Modifier.padding(bottom = 4.dp),
        style = MaterialTheme.typography.bodySmall,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
}

@Composable
private fun Dashboard.settingsSummary(module: WidgetModule): String = when (module) {
    WidgetModule.PENDING -> pendingFetchedAt?.let {
        val checks = pending.count { it.canAcknowledge }
        stringResource(R.string.mailbox_settings_pending_summary, pending.size, checks)
    }
    WidgetModule.BLOCKED -> stateFetchedAt?.takeIf { stateAvailable || activeBlocked.isNotEmpty() }
        ?.let { stringResource(R.string.mailbox_settings_blocked_summary, activeBlocked.size) }
    WidgetModule.TASKS -> tasksFetchedAt?.let {
        val deliveries = tasks.count { task ->
            task.delivery?.let { it.summary.isNotBlank() || it.currentArtifactCount > 0 } == true
        }
        stringResource(R.string.mailbox_settings_tasks_summary, tasks.size, deliveries)
    }
    WidgetModule.LEADER -> pendingFetchedAt?.let {
        val topLevel = leaders.count { it.parent.isBlank() }
        stringResource(R.string.mailbox_settings_workflows_summary, activeLeaders.size, topLevel)
    }
    WidgetModule.INBOX -> inboxFetchedAt?.let {
        stringResource(R.string.mailbox_settings_inbox_summary, inbox.inboxCounts().attentionItems)
    }
    WidgetModule.COMPLETED -> completedFetchedAt?.let { stringResource(R.string.mailbox_settings_completed_summary, completed.size) }
    WidgetModule.NODES -> stateFetchedAt?.takeIf { nodes.isNotEmpty() || stateAvailable }
        ?.let { stringResource(R.string.mailbox_online_total, onlineComputerCount, nodes.size) }
    WidgetModule.TIMERS -> timersFetchedAt?.let {
        val next = timers.filter { it.enabled }.mapNotNull { it.nextRun }.minOrNull()
        if (next == null) stringResource(R.string.mailbox_settings_timers_summary, enabledTimerCount)
        else stringResource(R.string.mailbox_settings_timers_summary_next, enabledTimerCount, shortClock(next))
    }
} ?: stringResource(module.description)

@Composable
private fun FilterTargets(filter: WidgetFilter, dashboard: Dashboard, scope: String?, select: (WidgetFilter) -> Unit) {
    var expanded by rememberSaveable { mutableStateOf(false) }
    val candidates = if (filter.type == WidgetFilterType.TASK) {
        dashboard.tasks.map { it.path to it.title.ifBlank { it.path.substringAfterLast('/') } }
    } else {
        dashboard.nodes.map { it.id to it.name }
    }
    val choices = scope?.let { pairing ->
        candidates.map { (target, name) -> WidgetFilter.bound(filter.type, pairing, target) to name }
    }.orEmpty()
    val selected = choices.firstOrNull { it.first == filter }?.second ?: stringResource(
        when {
            filter.value.isNotEmpty() -> R.string.mailbox_no_match
            scope == null -> R.string.mailbox_settings_pair_first
            choices.isEmpty() -> R.string.mailbox_settings_no_filter_targets
            filter.type == WidgetFilterType.TASK -> R.string.mailbox_settings_choose_task
            else -> R.string.mailbox_settings_choose_computer
        },
    )
    Column {
        OutlinedButton(
            onClick = { expanded = true },
            enabled = choices.isNotEmpty(),
            shape = choiceShape,
            border = BorderStroke(1.dp, MaterialTheme.colorScheme.outline),
            colors = ButtonDefaults.outlinedButtonColors(contentColor = colorResource(R.color.mailbox_stamp)),
        ) {
            Text(selected, maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
        DropdownMenu(expanded = expanded && choices.isNotEmpty(), onDismissRequest = { expanded = false }) {
            choices.forEach { (option, label) ->
                DropdownMenuItem(
                    text = { Text(label, maxLines = 2, overflow = TextOverflow.Ellipsis) },
                    onClick = {
                        select(option)
                        expanded = false
                    },
                )
            }
        }
    }
}

@Composable
private fun SettingCheck(
    label: String,
    description: String,
    selected: Boolean,
    enabled: Boolean = true,
    change: (Boolean) -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    PaperDivider()
    Row(
        Modifier.fillMaxWidth().heightIn(min = 48.dp)
            .toggleable(value = selected, enabled = enabled, role = Role.Checkbox, onValueChange = change)
            .padding(vertical = 6.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(1.dp)) {
            Text(label, style = MaterialTheme.typography.bodyMedium, fontWeight = FontWeight.SemiBold)
            Text(description, style = MaterialTheme.typography.bodySmall, color = colors.onSurfaceVariant)
        }
        Checkbox(
            checked = selected,
            onCheckedChange = null,
            enabled = enabled,
            colors = CheckboxDefaults.colors(
                checkedColor = colors.primary,
                checkmarkColor = colors.onPrimary,
                uncheckedColor = colors.onSurfaceVariant,
            ),
        )
    }
}

@Composable
private fun SectionLabel(title: String) {
    Text(
        title, modifier = Modifier.padding(top = 14.dp),
        style = MaterialTheme.typography.titleSmall,
        fontWeight = FontWeight.SemiBold,
    )
}

@Composable
private fun PaperDivider() {
    HorizontalDivider(thickness = 0.5.dp, color = MaterialTheme.colorScheme.outline)
}

@Composable
private fun PaperTheme(content: @Composable () -> Unit) {
    val palette = if (isSystemInDarkTheme()) darkColorScheme() else lightColorScheme()
    MaterialTheme(
        colorScheme = palette.copy(
            background = colorResource(R.color.mailbox_paper),
            onBackground = colorResource(R.color.mailbox_ink),
            surface = colorResource(R.color.mailbox_paper),
            onSurface = colorResource(R.color.mailbox_ink),
            surfaceContainer = colorResource(R.color.mailbox_paper_highlight),
            onSurfaceVariant = colorResource(R.color.mailbox_meta),
            outline = colorResource(R.color.mailbox_rule),
            primary = colorResource(R.color.mailbox_stamp_fill),
            onPrimary = colorResource(R.color.mailbox_on_stamp_fill),
        ),
        content = content,
    )
}

@Composable
internal fun WidgetSettingsError(onClose: () -> Unit) {
    PaperTheme {
        Column(
            Modifier.fillMaxSize().background(colorResource(R.color.mailbox_paper)).padding(20.dp),
            verticalArrangement = Arrangement.Center,
        ) {
            Text(stringResource(R.string.mailbox_settings_load_error), style = MaterialTheme.typography.titleMedium)
            Spacer(Modifier.size(8.dp))
            Button(onClick = onClose) { Text(stringResource(R.string.mailbox_settings_close)) }
        }
    }
}

private val widgetConfigSaver = listSaver<WidgetConfig, String>(
    save = { config ->
        listOf(
            config.modules.joinToString(",") { it.name }, config.filter.type.name, config.filter.value,
            config.density.name, config.quickAcknowledge.toString(), config.categoryName,
        )
    },
    restore = { values ->
        WidgetConfig(
            values[0].split(",").mapTo(mutableSetOf(), WidgetModule::valueOf),
            WidgetFilter(WidgetFilterType.valueOf(values[1]), values[2]),
            WidgetDensity.valueOf(values[3]), values[4].toBoolean(), values[5],
        )
    },
)
