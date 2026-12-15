package io.github.taosama.duomu.widget

import android.appwidget.AppWidgetManager
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.util.Log
import android.widget.Toast
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.glance.GlanceId
import androidx.glance.LocalSize
import androidx.glance.action.ActionParameters
import androidx.glance.appwidget.GlanceAppWidget
import androidx.glance.appwidget.GlanceAppWidgetManager
import androidx.glance.appwidget.GlanceAppWidgetReceiver
import androidx.glance.appwidget.SizeMode
import androidx.glance.appwidget.action.ActionCallback
import androidx.glance.appwidget.provideContent
import androidx.glance.appwidget.updateAll
import io.github.taosama.duomu.DuomuApplication
import io.github.taosama.duomu.sync.CompanionRuntime
import java.io.IOException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.catch
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

private const val LOG_TAG = "DuomuMailbox"
private const val ACTION_ACKNOWLEDGE = "io.github.taosama.collie.widget.action.ACKNOWLEDGE"
internal val CategoryParameter = ActionParameters.Key<String>("category")

class MailboxWidget : GlanceAppWidget() {
    override val sizeMode = SizeMode.Responsive(WidgetSize.entries.map { it.size }.toSet())

    override suspend fun provideGlance(context: Context, id: GlanceId) {
        val appWidgetId = GlanceAppWidgetManager(context).getAppWidgetId(id)
        val runtime = (context.applicationContext as DuomuApplication).runtime
        runtime.awaitReady()
        val configFlow = WidgetConfigStore(context).observe(appWidgetId).catch { error ->
            if (error !is IOException) throw error
            Log.w(LOG_TAG, "Could not load Widget preferences", error)
            emit(WidgetConfig())
        }
        val initialConfig = configFlow.first()
        provideContent {
            val config by configFlow.collectAsState(initial = initialConfig)
            val state by runtime.state.collectAsState()
            val available = LocalSize.current
            val size = remember(available) {
                WidgetSize.closest(available.width.value, available.height.value)
            }
            MailboxCard(appWidgetId, state, config, size)
        }
    }

    override suspend fun onDelete(context: Context, glanceId: GlanceId) {
        val appWidgetId = GlanceAppWidgetManager(context).getAppWidgetId(glanceId)
        WidgetConfigStore(context).remove(appWidgetId)
    }
}

open class MailboxWidgetReceiver : GlanceAppWidgetReceiver() {
    override val glanceAppWidget = MailboxWidget()

    override fun onReceive(context: Context, intent: Intent) {
        when (intent.action) {
            ACTION_ACKNOWLEDGE -> acknowledge(context, intent)
            AppWidgetManager.ACTION_APPWIDGET_RESTORED -> restore(context, intent)
            else -> super.onReceive(context, intent)
        }
    }

    private fun restore(context: Context, intent: Intent) {
        val oldIds = intent.getIntArrayExtra(AppWidgetManager.EXTRA_APPWIDGET_OLD_IDS)
        val newIds = intent.getIntArrayExtra(AppWidgetManager.EXTRA_APPWIDGET_IDS)
        if (oldIds == null || newIds == null || oldIds.size != newIds.size) {
            super.onReceive(context, intent)
            return
        }
        val mapped = oldIds.zip(newIds.toTypedArray()).filter { (_, id) ->
            ownsMailboxWidget(context, id)
        }.toMap()
        inBackground(context, "Could not restore Widget preferences") {
            WidgetConfigStore(context).restore(mapped)
            val manager = AppWidgetManager.getInstance(context)
            val glanceManager = GlanceAppWidgetManager(context)
            for (id in mapped.values) {
                val glanceId = try {
                    glanceManager.getGlanceIdBy(id)
                } catch (error: IllegalArgumentException) {
                    Log.w(LOG_TAG, "Widget was removed during restore", error)
                    continue
                }
                manager.updateAppWidgetOptions(id, Bundle().apply {
                    putBoolean(AppWidgetManager.OPTION_APPWIDGET_RESTORE_COMPLETED, true)
                })
                glanceAppWidget.update(context, glanceId)
            }
        }
    }

    private fun acknowledge(context: Context, intent: Intent) {
        val target = intent.data?.pathSegments ?: return
        if (target.size != 3) return
        val id = target[0].toIntOrNull() ?: return
        val scope = target[1]
        val decisionId = target[2]
        if (!ownsMailboxWidget(context, id)) return
        inBackground(context, "Could not acknowledge Widget decision") { runtime ->
            val config = WidgetConfigStore(context).read(id)
            if (!config.quickAcknowledge || WidgetModule.PENDING !in config.modules) return@inBackground
            runtime.awaitReady()
            val state = runtime.state.value
            if (state.scopeKey != scope) return@inBackground
            val entry = state.dashboard.pending.firstOrNull { it.id == decisionId && it.canAcknowledge }
                ?: return@inBackground
            if (!config.filter.accepts(WidgetModule.PENDING, scope, entry.taskPath, entry.machineId)) return@inBackground
            val message = runtime.acknowledge(decisionId, scope).message ?: return@inBackground
            withContext(Dispatchers.Main) {
                if (runtime.state.value.scopeKey == scope) Toast.makeText(context, message, Toast.LENGTH_SHORT).show()
            }
        }
    }

    private fun inBackground(context: Context, errorMessage: String, block: suspend (CompanionRuntime) -> Unit) {
        val runtime = (context.applicationContext as DuomuApplication).runtime
        val result = goAsync()
        runtime.appScope.launch {
            try {
                block(runtime)
            } catch (error: IOException) {
                Log.w(LOG_TAG, errorMessage, error)
            } finally {
                result.finish()
            }
        }
    }

    internal companion object {
        fun acknowledgeIntent(context: Context, id: Int, scope: String, decision: String): Intent =
            Intent(context, io.github.taosama.collie.widget.MailboxWidgetReceiver::class.java)
                .setAction(ACTION_ACKNOWLEDGE)
                .setData(
                    Uri.Builder().scheme("collie-widget").authority("acknowledge")
                        .appendPath(id.toString()).appendPath(scope).appendPath(decision).build(),
                )
    }
}

suspend fun updateMailboxWidgets(context: Context) {
    MailboxWidget().updateAll(context)
}

internal fun ownsMailboxWidget(context: Context, id: Int): Boolean {
    val provider = AppWidgetManager.getInstance(context).getAppWidgetInfo(id)?.provider
    return provider == ComponentName(context, io.github.taosama.collie.widget.MailboxWidgetReceiver::class.java)
}

class SelectMailboxCategory : ActionCallback {
    override suspend fun onAction(context: Context, glanceId: GlanceId, parameters: ActionParameters) {
        val id = GlanceAppWidgetManager(context).getAppWidgetId(glanceId)
        val category = WidgetCategory.entries.firstOrNull { it.name == parameters[CategoryParameter] } ?: return
        if (!ownsMailboxWidget(context, id)) return
        WidgetConfigStore(context).select(id, category)
        MailboxWidget().update(context, glanceId)
    }
}

class RefreshMailbox : ActionCallback {
    override suspend fun onAction(context: Context, glanceId: GlanceId, parameters: ActionParameters) {
        val id = GlanceAppWidgetManager(context).getAppWidgetId(glanceId)
        if (!ownsMailboxWidget(context, id)) return
        (context.applicationContext as DuomuApplication).runtime.requestSync()
    }
}
