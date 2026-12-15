package io.github.taosama.duomu.notification.vivo

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.util.Log
import io.github.taosama.duomu.DuomuApplication

/**
 * Debug-only receiver (lives exclusively under `src/debug/`, completely absent from release APKs)
 * for rehearsing the vivo SuperX 4101 8-hour handoff to the native id=2 InboxStyle card via
 * `adb shell am broadcast -a io.github.taosama.collie.DEBUG_FORCE_SUPERX_EXPIRE -p <pkg>`.
 *
 * Protected by `android.permission.DUMP` so shell (uid 2000) can trigger it while ordinary apps
 * cannot.
 */
class SuperXDebugExpireReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != ACTION_FORCE_EXPIRE) return
        Log.i(VivoSuperX.LOG_TAG, "Debug force-expire broadcast received; handing off SuperX 4101 to id=2")
        SuperXThrottle(context).forceExpire()
        (context.applicationContext as? DuomuApplication)?.runtime?.refreshSurfaces()
    }

    companion object {
        const val ACTION_FORCE_EXPIRE = "io.github.taosama.collie.DEBUG_FORCE_SUPERX_EXPIRE"
    }
}
