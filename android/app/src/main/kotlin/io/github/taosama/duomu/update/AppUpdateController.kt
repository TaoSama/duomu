package io.github.taosama.duomu.update

import android.content.Context
import android.content.Intent
import android.util.Log
import io.github.taosama.duomu.diagnostics.PhoneRom
import io.github.taosama.duomu.diagnostics.deviceRom
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.File
import java.io.IOException

private const val CONTROLLER_TAG = "DuomuUpdate"
private const val MAX_TAG_LOOKUPS = 5

internal class AppUpdateController internal constructor(
    private val readInstalledVersion: () -> InstalledAppVersion,
    private val readRom: () -> PhoneRom,
    private val client: ReleaseDownloadClient,
    private val inspector: ApkInspector,
    private val installer: ApkInstallerBridge,
    private val cacheDirectory: File,
    dispatcher: CoroutineDispatcher = Dispatchers.Main.immediate,
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
    initiallyForeground: Boolean = false,
) {
    private val scope = CoroutineScope(SupervisorJob() + dispatcher)
    private val _installed = MutableStateFlow(readInstalledVersion())
    val installed: StateFlow<InstalledAppVersion> = _installed.asStateFlow()

    private val _state = MutableStateFlow<AppUpdateState>(AppUpdateState.Unchecked)
    val state: StateFlow<AppUpdateState> = _state.asStateFlow()

    private var activeJob: Job? = null
    private var downloadGeneration: Long = 0L
    private var awaitingPermissionReturn: Boolean = false
    private var isForeground: Boolean = initiallyForeground
    private var activeSessionId: Int? = null
    private var committingSession: Boolean = false
    private val abandonedSessionIds = mutableSetOf<Int>()
    private var pendingConfirmIntent: Intent? = null
    private var userActionPrompted: Boolean = false

    fun setForeground(foreground: Boolean) {
        isForeground = foreground
        if (foreground) {
            flushPendingConfirmIfForeground()
        }
    }

    fun refreshInstalledVersion(): InstalledAppVersion {
        val current = readInstalledVersion()
        _installed.value = current
        return current
    }

    fun checkForUpdates() {
        val currentState = _state.value
        if (currentState is AppUpdateState.Checking ||
            currentState is AppUpdateState.Downloading ||
            currentState is AppUpdateState.Verifying ||
            currentState is AppUpdateState.WaitingSystemConfirm
        ) {
            return
        }
        val installedNow = refreshInstalledVersion()
        if (!installedNow.canCheckOfficialUpdates) return
        awaitingPermissionReturn = false
        clearPendingSessionState()
        activeJob?.cancel()
        val attemptId = ++downloadGeneration
        _state.value = AppUpdateState.Checking
        activeJob = scope.launch {
            try {
                val tagsJson = client.fetchOfficialAndroidTagsJson()
                if (downloadGeneration != attemptId) return@launch
                val newerTags = parseOfficialAndroidTags(tagsJson)
                    .filter { isCandidateVersionNewer(installedNow, it.version) }
                val rom = readRom()
                var latest: OfficialRelease? = null
                for (candidate in newerTags.take(MAX_TAG_LOOKUPS)) {
                    val releaseJson = client.fetchReleaseByTagJson(candidate.tag) ?: continue
                    if (downloadGeneration != attemptId) return@launch
                    val parsed = parseOfficialReleaseByTag(releaseJson, candidate.tag, rom)
                    if (parsed != null) {
                        latest = parsed
                        break
                    }
                }
                if (downloadGeneration != attemptId) return@launch
                if (latest == null) {
                    _state.value = AppUpdateState.UpToDate(installedNow.versionName)
                    return@launch
                }
                if (latest.apkAsset == null) {
                    _state.value = verifyFailed(latest, VerifyFailureReason.MISSING_APK_ASSET)
                    return@launch
                }
                if (latest.checksumAsset == null) {
                    _state.value = verifyFailed(latest, VerifyFailureReason.MISSING_CHECKSUM_ASSET)
                    return@launch
                }
                _state.value = AppUpdateState.Available(latest)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: IOException) {
                if (downloadGeneration != attemptId) return@launch
                logInfo("Official release check failed", error)
                _state.value = AppUpdateState.Failed(kind = UpdateFailureKind.CHECK_FAILED)
            } catch (error: IllegalArgumentException) {
                if (downloadGeneration != attemptId) return@launch
                logInfo("Official release check rejected", error)
                _state.value = AppUpdateState.Failed(kind = UpdateFailureKind.CHECK_FAILED)
            }
        }
    }

    fun startDownloadAndInstall(release: OfficialRelease) {
        val installedNow = refreshInstalledVersion()
        if (!installedNow.canInPlaceUpgradeOfficial) return
        val apkAsset = release.apkAsset ?: run {
            _state.value = verifyFailed(release, VerifyFailureReason.MISSING_APK_ASSET)
            return
        }
        val checksumAsset = release.checksumAsset ?: run {
            _state.value = verifyFailed(release, VerifyFailureReason.MISSING_CHECKSUM_ASSET)
            return
        }
        awaitingPermissionReturn = false
        clearPendingSessionState()
        activeJob?.cancel()
        val attemptId = ++downloadGeneration
        val destination = File(cacheDirectory, "${release.tag}-$attemptId-${apkAsset.name}")
        _state.value = AppUpdateState.Downloading(release, 0L, apkAsset.sizeBytes)
        activeJob = scope.launch {
            val expectedSha256 = try {
                val checksumText = client.fetchChecksumText(checksumAsset.downloadUrl)
                parseSha256Sums(checksumText, apkAsset.name)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: IOException) {
                if (downloadGeneration != attemptId) return@launch
                logInfo("Failed to download SHA256SUMS", error)
                _state.value = AppUpdateState.Failed(kind = UpdateFailureKind.DOWNLOAD_FAILED, release = release)
                return@launch
            }
            if (downloadGeneration != attemptId) return@launch
            if (expectedSha256 == null) {
                _state.value = verifyFailed(release, VerifyFailureReason.MISSING_CHECKSUM_ENTRY)
                return@launch
            }
            try {
                client.downloadApk(apkAsset.downloadUrl, destination, apkAsset.sizeBytes) { downloaded, total ->
                    scope.launch {
                        if (downloadGeneration == attemptId && _state.value is AppUpdateState.Downloading) {
                            _state.value = AppUpdateState.Downloading(release, downloaded, total)
                        }
                    }
                }
            } catch (cancelled: CancellationException) {
                destination.delete()
                throw cancelled
            } catch (error: IOException) {
                destination.delete()
                if (downloadGeneration != attemptId) return@launch
                logInfo("APK download failed", error)
                _state.value = AppUpdateState.Failed(kind = UpdateFailureKind.DOWNLOAD_FAILED, release = release)
                return@launch
            }
            if (downloadGeneration != attemptId) {
                destination.delete()
                return@launch
            }

            _state.value = AppUpdateState.Verifying(release)
            val verification = withContext(ioDispatcher) {
                verifyDownloadedApk(destination, expectedSha256, installedNow, inspector)
            }
            if (downloadGeneration != attemptId) {
                destination.delete()
                return@launch
            }
            when (verification) {
                is ApkVerificationResult.Rejected -> {
                    destination.delete()
                    _state.value = verifyFailed(release, verification.reason)
                }
                is ApkVerificationResult.Verified -> {
                    clearCachedApks(except = destination)
                    proceedToInstall(release, destination, attemptId)
                }
            }
        }
    }

    fun cancelDownload() {
        when (val current = _state.value) {
            is AppUpdateState.Downloading -> {
                downloadGeneration++
                activeJob?.cancel()
                activeJob = null
                _state.value = AppUpdateState.Available(current.release)
            }
            is AppUpdateState.PermissionNeeded -> {
                awaitingPermissionReturn = false
                File(current.verifiedApkPath).delete()
                _state.value = AppUpdateState.Available(current.release)
            }
            is AppUpdateState.WaitingSystemConfirm -> {
                downloadGeneration++
                activeJob?.cancel()
                activeJob = null
                abandonActiveSession()
                clearPendingSessionState()
                _state.value = AppUpdateState.Available(current.release)
            }
            else -> Unit
        }
    }

    fun unknownSourcesIntent(): Intent {
        awaitingPermissionReturn = true
        return installer.unknownSourcesSettingsIntent()
    }

    fun retrySystemInstall() {
        when (val current = _state.value) {
            is AppUpdateState.WaitingSystemConfirm -> {
                if (flushPendingConfirmIfForeground()) return
                abandonActiveSession()
                clearPendingSessionState()
                launchInstallIfPresent(current.release, File(current.verifiedApkPath))
            }
            is AppUpdateState.Failed -> {
                if (current.kind != UpdateFailureKind.INSTALL_CANCELLED) return
                val release = current.release ?: return
                val path = current.verifiedApkPath ?: return
                launchInstallIfPresent(release, File(path))
            }
            is AppUpdateState.PermissionNeeded -> {
                launchInstallIfPresent(current.release, File(current.verifiedApkPath))
            }
            else -> Unit
        }
    }

    private fun launchInstallIfPresent(release: OfficialRelease, file: File) {
        if (!file.isFile) {
            _state.value = AppUpdateState.Available(release)
            return
        }
        val attemptId = ++downloadGeneration
        activeJob?.cancel()
        activeJob = scope.launch { proceedToInstall(release, file, attemptId) }
    }

    fun onHostResumed() {
        isForeground = true
        val previous = _installed.value
        val currentInstalled = refreshInstalledVersion()
        if (currentInstalled.versionCode > previous.versionCode &&
            (_state.value is AppUpdateState.WaitingSystemConfirm || _state.value is AppUpdateState.PermissionNeeded)
        ) {
            markInstalled(currentInstalled)
            return
        }
        if (flushPendingConfirmIfForeground()) return

        val currentState = _state.value
        if (awaitingPermissionReturn && currentState is AppUpdateState.PermissionNeeded) {
            awaitingPermissionReturn = false
            val file = File(currentState.verifiedApkPath)
            if (!file.isFile) {
                _state.value = AppUpdateState.Available(currentState.release)
                return
            }
            if (installer.canRequestPackageInstalls()) {
                val attemptId = ++downloadGeneration
                activeJob?.cancel()
                activeJob = scope.launch { proceedToInstall(currentState.release, file, attemptId) }
            } else {
                _state.value = currentState.copy(recheckFailed = true)
            }
        }
    }

    internal fun onPendingUserAction(sessionId: Int, confirmIntent: Intent) {
        if (!matchesActiveSession(sessionId, terminal = false)) return
        val current = _state.value as? AppUpdateState.WaitingSystemConfirm ?: return
        pendingConfirmIntent = confirmIntent
        if (isForeground) {
            flushPendingConfirmIfForeground()
        } else {
            _state.value = current.copy(hasPendingConfirm = true)
        }
    }

    internal fun onInstallSucceeded(sessionId: Int = INVALID_INSTALL_SESSION_ID) {
        if (!matchesActiveSession(sessionId, terminal = true)) return
        markInstalled(refreshInstalledVersion())
    }

    private fun markInstalled(updated: InstalledAppVersion) {
        awaitingPermissionReturn = false
        clearPendingSessionState()
        clearCachedApks()
        _state.value = AppUpdateState.Installed(updated.versionName, updated.versionCode)
    }

    internal fun onInstallAborted(sessionId: Int = INVALID_INSTALL_SESSION_ID, statusMessage: String? = null) {
        if (!matchesActiveSession(sessionId, terminal = true)) return
        awaitingPermissionReturn = false
        val current = _state.value as? AppUpdateState.WaitingSystemConfirm ?: return
        val wasPrompted = userActionPrompted
        val wasAbandoned = statusMessage?.contains("abandon", ignoreCase = true) == true
        clearPendingSessionState()
        if (wasPrompted && !wasAbandoned) {
            _state.value = AppUpdateState.Failed(
                kind = UpdateFailureKind.INSTALL_CANCELLED,
                release = current.release,
                verifiedApkPath = current.verifiedApkPath,
            )
        } else {
            clearCachedApks()
            _state.value = AppUpdateState.Failed(
                kind = UpdateFailureKind.INSTALL_REJECTED,
                release = current.release,
            )
        }
    }

    internal fun onInstallRejected(sessionId: Int = INVALID_INSTALL_SESSION_ID) {
        if (!matchesActiveSession(sessionId, terminal = true)) return
        awaitingPermissionReturn = false
        val release = (_state.value as? AppUpdateState.WaitingSystemConfirm)?.release
        clearPendingSessionState()
        clearCachedApks()
        _state.value = AppUpdateState.Failed(
            kind = UpdateFailureKind.INSTALL_REJECTED,
            release = release,
        )
    }

    private fun flushPendingConfirmIfForeground(): Boolean {
        val current = _state.value as? AppUpdateState.WaitingSystemConfirm ?: return false
        val confirm = pendingConfirmIntent ?: return false
        if (!isForeground) return false
        pendingConfirmIntent = null
        val launched = installer.launchConfirmIntent(confirm)
        if (launched) {
            userActionPrompted = true
            _state.value = current.copy(hasPendingConfirm = false)
            return true
        }
        onInstallRejected(activeSessionId ?: INVALID_INSTALL_SESSION_ID)
        return true
    }

    private fun matchesActiveSession(sessionId: Int, terminal: Boolean): Boolean {
        if (sessionId != INVALID_INSTALL_SESSION_ID && sessionId in abandonedSessionIds) {
            if (terminal) abandonedSessionIds.remove(sessionId)
            return false
        }
        if (_state.value !is AppUpdateState.WaitingSystemConfirm) return false
        val active = activeSessionId
        return when {
            active != null -> sessionId == INVALID_INSTALL_SESSION_ID || sessionId == active
            committingSession -> true
            else -> false
        }
    }

    private fun abandonActiveSession() {
        val id = activeSessionId ?: return
        if (id != INVALID_INSTALL_SESSION_ID) {
            abandonedSessionIds.add(id)
            installer.abandonSession(id)
        }
    }

    private fun clearPendingSessionState() {
        activeSessionId = null
        committingSession = false
        pendingConfirmIntent = null
        userActionPrompted = false
    }

    private suspend fun proceedToInstall(release: OfficialRelease, verifiedApk: File, attemptId: Long) {
        if (downloadGeneration != attemptId) return
        if (!installer.canRequestPackageInstalls()) {
            _state.value = AppUpdateState.PermissionNeeded(
                release = release,
                verifiedApkPath = verifiedApk.absolutePath,
                recheckFailed = false,
            )
            return
        }
        clearPendingSessionState()
        committingSession = true
        _state.value = AppUpdateState.WaitingSystemConfirm(release, verifiedApk.absolutePath)
        try {
            val sessionId = installer.commitInstall(verifiedApk)
            committingSession = false
            if (downloadGeneration != attemptId) {
                if (sessionId != INVALID_INSTALL_SESSION_ID) {
                    abandonedSessionIds.add(sessionId)
                    installer.abandonSession(sessionId)
                }
                return
            }
            if (_state.value is AppUpdateState.WaitingSystemConfirm) {
                activeSessionId = sessionId
            }
        } catch (cancelled: CancellationException) {
            committingSession = false
            throw cancelled
        } catch (error: Throwable) {
            committingSession = false
            if (downloadGeneration != attemptId) return
            logWarn("Failed to commit PackageInstaller session", error)
            verifiedApk.delete()
            clearPendingSessionState()
            _state.value = AppUpdateState.Failed(
                kind = UpdateFailureKind.INSTALL_REJECTED,
                release = release,
            )
        }
    }

    private fun clearCachedApks(except: File? = null) {
        cacheDirectory.listFiles()?.forEach { file ->
            if (file.isFile && (except == null || file.absolutePath != except.absolutePath)) {
                file.delete()
            }
        }
    }

    companion object {
        fun create(context: Context): AppUpdateController = AppUpdateController(
            readInstalledVersion = { readInstalledAppVersion(context) },
            readRom = { deviceRom() },
            client = OfficialReleaseClient(),
            inspector = AndroidApkInspector(context),
            installer = AndroidApkInstallerBridge(context),
            cacheDirectory = File(context.cacheDir, "updates"),
        )
    }
}

private fun verifyFailed(release: OfficialRelease, reason: VerifyFailureReason) =
    AppUpdateState.Failed(UpdateFailureKind.VERIFY_FAILED, release = release, verifyReason = reason)

private fun logInfo(message: String, error: Throwable) {
    runCatching { Log.i(CONTROLLER_TAG, message, error) }
}

private fun logWarn(message: String, error: Throwable) {
    runCatching { Log.w(CONTROLLER_TAG, message, error) }
}
