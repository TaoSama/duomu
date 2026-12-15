package io.github.taosama.duomu.update

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageInstaller
import android.util.Log
import io.github.taosama.duomu.DuomuApplication

private const val UPDATE_TAG = "DuomuUpdate"

class UpdateInstallResultReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != ACTION_UPDATE_INSTALL_RESULT) return
        val app = context.applicationContext as? DuomuApplication ?: return
        val controller = app.updates
        val sessionId = intent.getIntExtra(PackageInstaller.EXTRA_SESSION_ID, INVALID_INSTALL_SESSION_ID)
        val status = intent.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE)
        val message = intent.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE)
        when (status) {
            PackageInstaller.STATUS_PENDING_USER_ACTION -> {
                val confirm = intent.getParcelableExtra(Intent.EXTRA_INTENT, Intent::class.java)
                if (confirm == null) {
                    Log.w(UPDATE_TAG, "System install confirmation intent was missing")
                    controller.onInstallRejected(sessionId)
                    return
                }
                controller.onPendingUserAction(sessionId, confirm)
            }
            PackageInstaller.STATUS_SUCCESS -> controller.onInstallSucceeded(sessionId)
            PackageInstaller.STATUS_FAILURE_ABORTED -> controller.onInstallAborted(sessionId, message)
            else -> {
                Log.w(UPDATE_TAG, "PackageInstaller failed with status=$status message=$message")
                controller.onInstallRejected(sessionId)
            }
        }
    }
}
