package io.github.taosama.duomu.sync

import android.content.Context
import android.content.Intent
import android.util.Log
import androidx.core.content.ContextCompat
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/**
 * Starts or stops [SyncKeepAliveService] for the current pairing and keep-alive preference, and
 * tracks whether the service has actually entered the foreground.
 *
 * A background start rejection (e.g. `ForegroundServiceStartNotAllowedException` on a WorkManager
 * cold start) is logged and leaves [running] false so background SSE and the id-2 ongoing bar fall
 * back cleanly to WorkManager until the app returns to the foreground and retries.
 */
internal class KeepAliveController(
    private val context: Context,
    private val starter: (Context, Intent) -> Unit = { ctx, intent ->
        ContextCompat.startForegroundService(ctx, intent)
    },
    private val stopper: (Context, Intent) -> Unit = { ctx, intent ->
        ctx.stopService(intent)
    },
    private val onStartRejected: () -> Unit = {},
) {
    private val mutableRunning = MutableStateFlow(false)
    val running: StateFlow<Boolean> = mutableRunning.asStateFlow()

    fun sync(keepAliveEnabled: Boolean, paired: Boolean, scheduleOnFailure: Boolean = true): Boolean {
        val intent = Intent(context, SyncKeepAliveService::class.java)
        return try {
            if (keepAliveEnabled && paired) {
                if (!mutableRunning.value) {
                    starter(context, intent)
                }
                true
            } else {
                mutableRunning.value = false
                stopper(context, intent)
                false
            }
        } catch (error: RuntimeException) {
            mutableRunning.value = false
            Log.w(TAG, "Could not update the keep-alive service", error)
            if (keepAliveEnabled && paired && scheduleOnFailure) {
                runCatching { onStartRejected() }
                    .onFailure { Log.w(TAG, "Could not schedule keep-alive recovery after rejection", it) }
            }
            false
        }
    }

    fun onForegroundEntered() {
        mutableRunning.value = true
    }

    fun onForegroundStopped() {
        mutableRunning.value = false
    }

    private companion object {
        const val TAG = "DuomuSync"
    }
}
