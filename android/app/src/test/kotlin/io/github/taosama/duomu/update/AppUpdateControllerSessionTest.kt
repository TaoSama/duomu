package io.github.taosama.duomu.update

import android.content.Intent
import io.github.taosama.duomu.diagnostics.PhoneRom
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.withContext
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File

@OptIn(ExperimentalCoroutinesApi::class)
class AppUpdateControllerSessionTest {
    @get:Rule
    val tempFolder = TemporaryFolder()

    @Test
    fun handlesPermissionRecheckBackgroundPendingConfirmAndPostInstallRecheck() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        var liveInstalled = InstalledAppVersion("0.1.2", 3L, OFFICIAL_PACKAGE_NAME, BuildChannel.OFFICIAL)
        val client = FakeReleaseClient(
            tagsJson = { testTagsJson("android-v0.1.3") },
            releaseByTag = { testReleaseObjectJson(tag = it) },
            checksumText = { "$TEST_APK_SHA256  collie-android.apk" },
            downloadAction = { dest, onProgress ->
                dest.writeText(TEST_APK_PAYLOAD)
                onProgress(TEST_APK_PAYLOAD.length.toLong(), TEST_APK_PAYLOAD.length.toLong())
            },
        )
        val installer = FakeInstallerBridge(granted = false)
        val controller = AppUpdateController(
            readInstalledVersion = { liveInstalled },
            readRom = { PhoneRom.HYPER_OS },
            client = client,
            inspector = testInspectorOf(versionCode = 4L),
            installer = installer,
            cacheDirectory = tempFolder.newFolder("cache-flow"),
            dispatcher = dispatcher,
            ioDispatcher = dispatcher,
            initiallyForeground = true,
        )

        controller.checkForUpdates()
        advanceUntilIdle()
        val available = controller.state.value as AppUpdateState.Available
        controller.startDownloadAndInstall(available.release)
        advanceUntilIdle()
        assertFalse((controller.state.value as AppUpdateState.PermissionNeeded).recheckFailed)

        controller.unknownSourcesIntent()
        controller.onHostResumed()
        advanceUntilIdle()
        assertTrue((controller.state.value as AppUpdateState.PermissionNeeded).recheckFailed)
        assertEquals(0, installer.commitCount)

        controller.unknownSourcesIntent()
        installer.granted = true
        controller.onHostResumed()
        advanceUntilIdle()
        assertTrue(controller.state.value is AppUpdateState.WaitingSystemConfirm)
        assertEquals(1, installer.commitCount)

        controller.setForeground(false)
        controller.onPendingUserAction(1, Intent("android.content.pm.action.CONFIRM_INSTALL"))
        assertEquals(0, installer.launchCount)
        assertTrue((controller.state.value as AppUpdateState.WaitingSystemConfirm).hasPendingConfirm)

        controller.setForeground(true)
        assertEquals(1, installer.launchCount)
        assertFalse((controller.state.value as AppUpdateState.WaitingSystemConfirm).hasPendingConfirm)

        controller.onInstallAborted(1, "User rejected")
        val cancelled = controller.state.value as AppUpdateState.Failed
        assertEquals(UpdateFailureKind.INSTALL_CANCELLED, cancelled.kind)
        assertTrue(cancelled.verifiedApkPath != null)

        controller.retrySystemInstall()
        advanceUntilIdle()
        assertEquals(2, installer.commitCount)

        controller.onInstallRejected(1)
        assertTrue(controller.state.value is AppUpdateState.WaitingSystemConfirm)

        liveInstalled = InstalledAppVersion("0.1.3", 4L, OFFICIAL_PACKAGE_NAME, BuildChannel.OFFICIAL)
        controller.onInstallSucceeded(2)
        assertEquals(AppUpdateState.Installed("0.1.3", 4L), controller.state.value)
        controller.checkForUpdates()
        advanceUntilIdle()
        assertEquals(AppUpdateState.UpToDate("0.1.3"), controller.state.value)
        assertEquals("0.1.3", controller.installed.value.versionName)
        assertEquals(4L, controller.installed.value.versionCode)
    }

    @Test
    fun inAppCancelAndRetryIgnoreAsyncAbandonCallbacksAndPreserveApk() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val installed = InstalledAppVersion("0.1.2", 3L, OFFICIAL_PACKAGE_NAME, BuildChannel.OFFICIAL)
        val installer = FakeInstallerBridge(granted = true)
        val controller = AppUpdateController(
            readInstalledVersion = { installed },
            readRom = { PhoneRom.HYPER_OS },
            client = FakeReleaseClient(
                tagsJson = { testTagsJson("android-v0.1.3") },
                releaseByTag = { testReleaseObjectJson(tag = it) },
                checksumText = { "$TEST_APK_SHA256  collie-android.apk" },
                downloadAction = { dest, _ -> dest.writeText(TEST_APK_PAYLOAD) },
            ),
            inspector = testInspectorOf(versionCode = 4L),
            installer = installer,
            cacheDirectory = tempFolder.newFolder("cache-abandon"),
            dispatcher = dispatcher,
            ioDispatcher = dispatcher,
            initiallyForeground = true,
        )

        controller.checkForUpdates()
        advanceUntilIdle()
        val release = (controller.state.value as AppUpdateState.Available).release

        // 1. In-app cancel from WaitingSystemConfirm -> async abandon callback ignored and APK preserved.
        controller.startDownloadAndInstall(release)
        advanceUntilIdle()
        val waiting1 = controller.state.value as AppUpdateState.WaitingSystemConfirm
        val verifiedApk = File(waiting1.verifiedApkPath)
        assertTrue(verifiedApk.isFile)
        controller.cancelDownload()
        assertEquals(AppUpdateState.Available(release), controller.state.value)
        assertTrue(1 in installer.abandonedSessions)
        controller.onInstallAborted(1, "Session was abandoned")
        assertEquals(AppUpdateState.Available(release), controller.state.value)
        assertTrue(verifiedApk.isFile)

        // 2. Retry from WaitingSystemConfirm abandons session 2 and starts session 3 -> both pending-action and abort ignored.
        controller.startDownloadAndInstall(release)
        advanceUntilIdle()
        controller.retrySystemInstall()
        advanceUntilIdle()
        assertEquals(3, installer.commitCount)
        assertTrue(2 in installer.abandonedSessions)
        controller.onPendingUserAction(2, Intent("android.content.pm.action.CONFIRM_INSTALL"))
        assertEquals(0, installer.launchCount)
        controller.onInstallAborted(2, "Session was abandoned")
        assertTrue(controller.state.value is AppUpdateState.WaitingSystemConfirm)

        // 3. Unexpected system abandon on active session 3 before prompt -> INSTALL_REJECTED.
        controller.onInstallAborted(3, "Session was abandoned")
        assertEquals(UpdateFailureKind.INSTALL_REJECTED, (controller.state.value as AppUpdateState.Failed).kind)
    }

    @Test
    fun cancelDuringInFlightCommitHandlesCancellationAndLateSessionReturn() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val installed = InstalledAppVersion("0.1.2", 3L, OFFICIAL_PACKAGE_NAME, BuildChannel.OFFICIAL)
        val cancellableGate = CompletableDeferred<Unit>()
        val nonCancellableGate = CompletableDeferred<Unit>()
        var attempt = 0
        val installer = FakeInstallerBridge(
            granted = true,
            onCommit = {
                if (++attempt == 1) {
                    cancellableGate.await()
                } else {
                    withContext(NonCancellable) { nonCancellableGate.await() }
                }
            },
        )
        val controller = AppUpdateController(
            readInstalledVersion = { installed },
            readRom = { PhoneRom.HYPER_OS },
            client = FakeReleaseClient(
                tagsJson = { testTagsJson("android-v0.1.3") },
                releaseByTag = { testReleaseObjectJson(tag = it) },
                checksumText = { "$TEST_APK_SHA256  collie-android.apk" },
                downloadAction = { dest, _ -> dest.writeText(TEST_APK_PAYLOAD) },
            ),
            inspector = testInspectorOf(versionCode = 4L),
            installer = installer,
            cacheDirectory = tempFolder.newFolder("cache-commit-cancel"),
            dispatcher = dispatcher,
            ioDispatcher = dispatcher,
            initiallyForeground = true,
        )

        controller.checkForUpdates()
        advanceUntilIdle()
        val release = (controller.state.value as AppUpdateState.Available).release

        // 1. Standard coroutine cancellation path (mirrors withContext(IO) throwing CancellationException).
        controller.startDownloadAndInstall(release)
        advanceUntilIdle()
        assertTrue(controller.state.value is AppUpdateState.WaitingSystemConfirm)
        controller.cancelDownload()
        advanceUntilIdle()
        assertEquals(AppUpdateState.Available(release), controller.state.value)
        controller.onInstallAborted(1, "Session was abandoned")
        assertEquals(AppUpdateState.Available(release), controller.state.value)

        // 2. Defensive safeguard when a bridge completes committing after cancellation and returns a sessionId.
        controller.startDownloadAndInstall(release)
        advanceUntilIdle()
        assertTrue(controller.state.value is AppUpdateState.WaitingSystemConfirm)
        controller.cancelDownload()
        assertEquals(AppUpdateState.Available(release), controller.state.value)
        nonCancellableGate.complete(Unit)
        advanceUntilIdle()
        assertTrue(2 in installer.abandonedSessions)
        controller.onInstallAborted(2, "Session was abandoned")
        assertEquals(AppUpdateState.Available(release), controller.state.value)
    }
}
