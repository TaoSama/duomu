package io.github.taosama.duomu.widget

import android.appwidget.AppWidgetManager
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.util.Log
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.runtime.getValue
import androidx.glance.appwidget.GlanceAppWidgetManager
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.lifecycleScope
import io.github.taosama.duomu.DuomuApplication
import io.github.taosama.duomu.R
import java.io.IOException
import kotlinx.coroutines.launch

open class WidgetConfigActivity : ComponentActivity() {
    private var saving = false

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val id = intent.getIntExtra(AppWidgetManager.EXTRA_APPWIDGET_ID, AppWidgetManager.INVALID_APPWIDGET_ID)
        val result = Intent().putExtra(AppWidgetManager.EXTRA_APPWIDGET_ID, id)
        setResult(RESULT_CANCELED, result)
        if (!ownsMailboxWidget(this, id)) {
            finish()
            return
        }

        enableEdgeToEdge()
        val store = WidgetConfigStore(this)
        val runtime = (application as DuomuApplication).runtime
        lifecycleScope.launch {
            val initial = try {
                store.read(id)
            } catch (error: IOException) {
                Log.w(TAG, "Could not read Widget configuration", error)
                showLoadError()
                return@launch
            }
            val currentSize = WidgetSize.current(this@WidgetConfigActivity, id)
            setContent {
                val state by runtime.state.collectAsStateWithLifecycle()
                WidgetSettings(
                    initial = initial,
                    dashboard = state.dashboard,
                    scope = state.scopeKey,
                    currentSize = currentSize,
                    onClose = { finish() },
                    onSave = { config, callback ->
                        if (!saving) {
                            saving = true
                            lifecycleScope.launch save@{
                                try {
                                    if (!ownsMailboxWidget(this@WidgetConfigActivity, id)) {
                                        finish()
                                        return@save
                                    }
                                    store.save(id, config)
                                    val glanceId = GlanceAppWidgetManager(this@WidgetConfigActivity)
                                        .getGlanceIdBy(id)
                                    MailboxWidget().update(this@WidgetConfigActivity, glanceId)
                                    setResult(RESULT_OK, result)
                                    finish()
                                } catch (error: IOException) {
                                    Log.w(TAG, "Could not save Widget configuration", error)
                                    callback(getString(R.string.mailbox_settings_save_failed))
                                } finally {
                                    saving = false
                                }
                            }
                        }
                    },
                )
            }
        }
    }

    private fun showLoadError() {
        setContent { WidgetSettingsError(onClose = { finish() }) }
    }

    companion object {
        private const val TAG = "MailboxSettings"

        fun intent(context: Context, appWidgetId: Int): Intent =
            Intent(context, io.github.taosama.collie.widget.WidgetConfigActivity::class.java)
                .setAction(AppWidgetManager.ACTION_APPWIDGET_CONFIGURE)
                .setData(Uri.Builder().scheme("collie-widget").authority(context.packageName)
                    .appendPath(appWidgetId.toString()).build())
                .putExtra(AppWidgetManager.EXTRA_APPWIDGET_ID, appWidgetId)
    }
}
