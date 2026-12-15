package io.github.taosama.duomu.ui

import android.appwidget.AppWidgetManager
import android.content.ComponentName
import android.content.Intent
import android.util.Log
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LifecycleEventEffect
import io.github.taosama.duomu.R
import io.github.taosama.collie.widget.MailboxWidgetReceiver as LegacyMailboxWidgetReceiver
import io.github.taosama.duomu.widget.WidgetConfig
import io.github.taosama.duomu.widget.WidgetConfigActivity
import io.github.taosama.duomu.widget.WidgetConfigStore
import io.github.taosama.duomu.widget.WidgetSize
import java.io.IOException

@Composable
internal fun SettingsWidgets(openIntent: (Intent) -> Unit, showMessage: (Int) -> Unit) {
    val context = LocalContext.current
    val manager = remember(context) { AppWidgetManager.getInstance(context) }
    val widgetConfigs = remember(context) { WidgetConfigStore(context) }
    val component = remember(context) { ComponentName(context, LegacyMailboxWidgetReceiver::class.java) }
    var systemRevision by remember { mutableIntStateOf(0) }
    LifecycleEventEffect(Lifecycle.Event.ON_RESUME) { systemRevision++ }
    val instances = remember(manager, component, systemRevision) {
        manager.getAppWidgetIds(component).sorted().map { id -> id to WidgetSize.current(context, id) }
    }
    val addWidget: @Composable () -> Unit = {
        Row(
            Modifier.heightIn(min = 42.dp).clickable(role = Role.Button) {
                val requestSent = try {
                    manager.isRequestPinAppWidgetSupported && manager.requestPinAppWidget(component, null, null)
                } catch (failure: IllegalStateException) {
                    Log.i("Duomu", "Widget pin request unavailable", failure)
                    false
                }
                if (!requestSent) showMessage(R.string.companion_widget_add_failed)
            },
            horizontalArrangement = Arrangement.spacedBy(6.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                stringResource(R.string.companion_widget_add),
                color = duomuColors.fg2,
                style = MaterialTheme.typography.labelMedium,
            )
            DisclosureChevron()
        }
    }
    SettingsSection(
        R.string.companion_widgets,
        headerAction = addWidget,
    ) {
        if (instances.isEmpty()) {
            SettingsDetail(
                stringResource(R.string.companion_widgets_empty),
                Modifier.padding(horizontal = 14.dp, vertical = 12.dp),
            )
        }
        instances.forEachIndexed { index, (id, size) ->
            if (index > 0) CompanionDivider()
            key(id) {
                val configuration by produceState<WidgetConfig?>(null, id, systemRevision) {
                    try {
                        value = widgetConfigs.read(id)
                    } catch (failure: IOException) {
                        Log.w("Duomu", "Could not read the widget configuration", failure)
                    }
                }
                val detail = configuration?.let {
                    stringResource(
                        R.string.companion_widget_detail,
                        size.label,
                        stringResource(it.filter.type.label),
                        stringResource(it.density.label),
                    )
                } ?: size.label
                SettingsActionRow(
                    title = stringResource(R.string.companion_widget_instance, id),
                    detail = detail,
                    trailingText = stringResource(R.string.companion_widget_configure),
                ) { openIntent(WidgetConfigActivity.intent(context, id)) }
            }
        }
    }
}
