package io.github.taosama.duomu.update

import android.app.PendingIntent
import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.content.pm.PackageInstaller
import android.net.Uri
import android.provider.Settings
import android.util.Log
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.isActive
import kotlinx.coroutines.withContext
import java.io.File
import java.io.FileInputStream
import java.io.IOException

internal const val ACTION_UPDATE_INSTALL_RESULT = "io.github.taosama.collie.action.UPDATE_INSTALL_RESULT"
internal const val INVALID_INSTALL_SESSION_ID = -1
private const val INSTALLER_TAG = "DuomuUpdate"

internal interface ApkInstallerBridge {
    fun canRequestPackageInstalls(): Boolean
    fun unknownSourcesSettingsIntent(): Intent
    suspend fun commitInstall(apkFile: File): Int
    fun launchConfirmIntent(confirmIntent: Intent): Boolean
    fun abandonSession(sessionId: Int)
}

internal class AndroidApkInstallerBridge(private val context: Context) : ApkInstallerBridge {
    override fun canRequestPackageInstalls(): Boolean = context.packageManager.canRequestPackageInstalls()

    override fun unknownSourcesSettingsIntent(): Intent =
        Intent(
            Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
            Uri.fromParts("package", context.packageName, null),
        )

    override suspend fun commitInstall(apkFile: File): Int = withContext(Dispatchers.IO) {
        if (!apkFile.isFile || apkFile.length() <= 0L) {
            throw IOException("Verified APK file is missing")
        }
        val installer = context.packageManager.packageInstaller
        val params = PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL).apply {
            setAppPackageName(context.packageName)
            setSize(apkFile.length())
            setRequireUserAction(PackageInstaller.SessionParams.USER_ACTION_REQUIRED)
        }
        val sessionId = installer.createSession(params)
        var committed = false
        try {
            installer.openSession(sessionId).use { session ->
                FileInputStream(apkFile).use { input ->
                    session.openWrite("collie-update.apk", 0L, apkFile.length()).use { output ->
                        input.copyTo(output, bufferSize = 32 * 1024)
                        session.fsync(output)
                    }
                }
                val callbackIntent = Intent(context, UpdateInstallResultReceiver::class.java)
                    .setAction(ACTION_UPDATE_INSTALL_RESULT)
                val pendingIntent = PendingIntent.getBroadcast(
                    context,
                    sessionId,
                    callbackIntent,
                    PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_MUTABLE,
                )
                currentCoroutineContext().ensureActive()
                session.commit(pendingIntent.intentSender)
                committed = true
            }
            if (!currentCoroutineContext().isActive) {
                runCatching { installer.abandonSession(sessionId) }
                currentCoroutineContext().ensureActive()
            }
            sessionId
        } catch (error: Throwable) {
            if (!committed) {
                runCatching { installer.abandonSession(sessionId) }
            }
            throw error
        }
    }

    override fun launchConfirmIntent(confirmIntent: Intent): Boolean = try {
        val launchable = Intent(confirmIntent).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        context.startActivity(launchable)
        true
    } catch (error: ActivityNotFoundException) {
        Log.w(INSTALLER_TAG, "System install confirmation unavailable", error)
        false
    } catch (error: SecurityException) {
        Log.w(INSTALLER_TAG, "System install confirmation inaccessible", error)
        false
    }

    override fun abandonSession(sessionId: Int) {
        if (sessionId == INVALID_INSTALL_SESSION_ID) return
        runCatching { context.packageManager.packageInstaller.abandonSession(sessionId) }
    }
}
