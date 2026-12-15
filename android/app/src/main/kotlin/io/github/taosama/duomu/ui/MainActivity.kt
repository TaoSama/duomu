package io.github.taosama.duomu.ui

import android.content.ActivityNotFoundException
import android.content.Intent
import android.os.Bundle
import android.util.Log
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.widthIn
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Snackbar
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.saveable.rememberSaveableStateHolder
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LifecycleEventEffect
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import io.github.taosama.duomu.DuomuApplication
import io.github.taosama.duomu.R
import io.github.taosama.duomu.sync.CompanionRuntime
import io.github.taosama.duomu.sync.DELEGATE_REPLY_TEXT
import io.github.taosama.duomu.sync.cancelAutoPick
import io.github.taosama.duomu.update.AppUpdateController
import kotlinx.coroutines.launch

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        val app = application as DuomuApplication
        setContent { CompanionTheme { CompanionScreen(app.runtime, app.updates) } }
    }

    @Composable
    private fun CompanionScreen(runtime: CompanionRuntime, updates: AppUpdateController) {
        val state by runtime.state.collectAsStateWithLifecycle()
        val notificationSettings by runtime.notifications.settings.collectAsStateWithLifecycle()
        var ready by remember { mutableStateOf(false) }
        LaunchedEffect(runtime) {
            runtime.awaitReady()
            ready = true
        }
        var permissionRevision by remember { mutableIntStateOf(0) }
        LifecycleEventEffect(Lifecycle.Event.ON_RESUME) { permissionRevision++ }
        val permissions = remember(state.origin, state.scopeKey, permissionRevision) {
            state.origin?.let { runtime.notifications.permissionStatus() }
        }
        val readiness = rememberPhoneReadiness(permissions)
        val scopeKey = state.scopeKey
        val snackbar = remember(scopeKey) { SnackbarHostState() }
        val screenScope = rememberCoroutineScope()
        var settingsOpen by rememberSaveable(scopeKey) { mutableStateOf(false) }
        var diagnosticsOpen by rememberSaveable(scopeKey) { mutableStateOf(false) }
        val pages = rememberSaveableStateHolder()
        LaunchedEffect(scopeKey) {
            if (scopeKey == null) pages.removeState("home")
        }
        val closeSettings = {
            settingsOpen = false
            diagnosticsOpen = false
        }
        val showMessage: (Int) -> Unit = { message ->
            screenScope.launch { snackbar.showSnackbar(getString(message)) }
        }
        val openIntent: (Intent) -> Unit = { intent ->
            try {
                startActivity(intent)
            } catch (error: ActivityNotFoundException) {
                Log.i("Duomu", "Activity unavailable", error)
                showMessage(R.string.companion_no_activity)
            } catch (error: SecurityException) {
                Log.i("Duomu", "Activity inaccessible", error)
                showMessage(R.string.companion_no_activity)
            }
        }
        val openRoute: (String) -> Unit = { route ->
            if (scopeKey != null) openIntent(Routes.intent(this, route, scopeKey))
        }

        BackHandler(enabled = settingsOpen && state.origin != null, onBack = closeSettings)
        val colors = duomuColors
        Scaffold(
            snackbarHost = {
                SnackbarHost(snackbar, Modifier.widthIn(max = 640.dp)) { data ->
                    Snackbar(
                        snackbarData = data,
                        modifier = Modifier.padding(horizontal = 16.dp, vertical = 10.dp),
                        shape = CompanionControlShape,
                        containerColor = colors.accent,
                        contentColor = colors.onAccent,
                    )
                }
            },
            containerColor = colors.bg,
        ) { padding ->
            Box(Modifier.fillMaxSize().padding(padding), contentAlignment = Alignment.TopCenter) {
                val page = Modifier.widthIn(max = 640.dp).fillMaxWidth()
                when {
                    !ready -> CircularProgressIndicator(Modifier.align(Alignment.Center))
                    scopeKey != null && state.origin != null && permissions != null -> Box(page) {
                        if (settingsOpen) {
                            CompanionSettings(
                                runtime = runtime,
                                updates = updates,
                                state = state,
                                permissions = permissions,
                                readiness = readiness,
                                notificationSettings = notificationSettings,
                                openIntent = openIntent,
                                showMessage = showMessage,
                                onPermissionChange = { permissionRevision++ },
                                onBack = closeSettings,
                                showDiagnostics = diagnosticsOpen,
                            )
                        } else {
                            pages.SaveableStateProvider("home") {
                                key(scopeKey) {
                                    DashboardScreen(
                                        state,
                                        runtime::requestSync,
                                        openRoute,
                                        onSettings = { settingsOpen = true },
                                        showDiagnostics = readiness?.hasIssues(
                                            notificationSettings.remindersEnabled,
                                            notificationSettings.keepAliveEnabled,
                                            notificationSettings.liveEnabled,
                                        ) == true,
                                        onDiagnostics = {
                                            diagnosticsOpen = true
                                            settingsOpen = true
                                        },
                                        onAcknowledge = { id ->
                                            screenScope.launch {
                                                runtime.acknowledge(id, scopeKey).message?.let(showMessage)
                                            }
                                        },
                                        onDecide = { id, choice ->
                                            screenScope.launch {
                                                runtime.decide(id, choice, scopeKey).message?.let(showMessage)
                                            }
                                        },
                                        onReply = { id, text -> runtime.reply(id, text, scopeKey) },
                                        onDelegate = { id ->
                                            screenScope.launch {
                                                runtime.reply(id, DELEGATE_REPLY_TEXT, scopeKey, delegated = true)
                                                    .message?.let(showMessage)
                                            }
                                        },
                                        onCancelAutoPick = { id -> runtime.cancelAutoPick(id, scopeKey) },
                                        onMessage = showMessage,
                                    )
                                }
                            }
                        }
                    }
                    else -> PairingScreen(
                        message = state.message,
                        defaultName = stringResource(R.string.app_name),
                        onPair = runtime::pair,
                        modifier = Modifier.widthIn(max = 448.dp).fillMaxWidth(),
                    )
                }
            }
        }
    }
}
