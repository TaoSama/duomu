package io.github.taosama.duomu.update

import android.content.Intent
import io.github.taosama.duomu.diagnostics.PhoneRom
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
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
import java.io.IOException

internal const val TEST_OFFICIAL_SIGNER = "260047bb935690cba0eb27713f4840acd818c332eec76d3efeff3839e1fee2b1"
internal const val TEST_APK_PAYLOAD = "official-v0.1.3-apk-content"
internal val TEST_APK_SHA256: String = sha256Hex(TEST_APK_PAYLOAD.encodeToByteArray())

internal fun testTagsJson(vararg tags: String): String =
    tags.joinToString(prefix = "[", postfix = "]") { """{"ref":"refs/tags/$it"}""" }

internal fun testReleaseObjectJson(
    tag: String = "android-v0.1.3",
    draft: Boolean = false,
    prerelease: Boolean = false,
    includeApk: Boolean = true,
    includeSums: Boolean = true,
): String {
    val assets = buildList {
        if (includeApk) {
            add(
                """{"name":"collie-android.apk","size":${TEST_APK_PAYLOAD.length},"browser_download_url":"https://github.com/TaoSama/duomu/releases/download/$tag/collie-android.apk"}""",
            )
        }
        if (includeSums) {
            add(
                """{"name":"SHA256SUMS","size":128,"browser_download_url":"https://github.com/TaoSama/duomu/releases/download/$tag/SHA256SUMS"}""",
            )
        }
    }.joinToString(",")
    return """{"tag_name":"$tag","draft":$draft,"prerelease":$prerelease,"html_url":"https://github.com/TaoSama/duomu/releases/tag/$tag","body":"- Update notes","assets":[$assets]}"""
}

internal class FakeReleaseClient(
    var tagsJson: () -> String,
    var releaseByTag: (String) -> String?,
    var checksumText: () -> String = { "" },
    var downloadAction: suspend (File, (Long, Long) -> Unit) -> Unit = { _, _ -> },
) : ReleaseDownloadClient {
    var tagFetchCalls = 0
    val releaseFetchTags = mutableListOf<String>()
    var downloadCalls = 0

    override suspend fun fetchOfficialAndroidTagsJson(): String {
        tagFetchCalls++
        return tagsJson()
    }

    override suspend fun fetchReleaseByTagJson(tag: String): String? {
        releaseFetchTags.add(tag)
        return releaseByTag(tag)
    }

    override suspend fun fetchChecksumText(url: String): String = checksumText()

    override suspend fun downloadApk(
        url: String,
        destination: File,
        expectedSizeBytes: Long,
        onProgress: (Long, Long) -> Unit,
    ) {
        downloadCalls++
        destination.parentFile?.mkdirs()
        downloadAction(destination, onProgress)
    }
}

internal class FakeInstallerBridge(
    var granted: Boolean = false,
    var onCommit: (suspend (Int) -> Unit)? = null,
) : ApkInstallerBridge {
    var commitCount = 0
    var launchCount = 0
    val abandonedSessions = mutableListOf<Int>()

    override fun canRequestPackageInstalls(): Boolean = granted
    override fun unknownSourcesSettingsIntent(): Intent = Intent("test.UNKNOWN_SOURCES")
    override suspend fun commitInstall(apkFile: File): Int {
        val id = ++commitCount
        onCommit?.invoke(id)
        return id
    }

    override fun launchConfirmIntent(confirmIntent: Intent): Boolean {
        launchCount++
        return true
    }

    override fun abandonSession(sessionId: Int) {
        abandonedSessions.add(sessionId)
    }
}

internal fun testInspectorOf(
    packageName: String = OFFICIAL_PACKAGE_NAME,
    versionName: String = "0.1.3",
    versionCode: Long = 4L,
    signer: String = TEST_OFFICIAL_SIGNER,
) = object : ApkInspector {
    override fun inspectArchive(apkFile: File): InspectedApk =
        InspectedApk(packageName, versionName, versionCode, setOf(signer), setOf(signer))

    override fun installedSigners(packageName: String): Set<String> = setOf(TEST_OFFICIAL_SIGNER)
}

@OptIn(ExperimentalCoroutinesApi::class)
class AppUpdateControllerTest {
    @get:Rule
    val tempFolder = TemporaryFolder()

    @Test
    fun startsUncheckedAndSkipsReleaseFetchWhenAlreadyUpToDate() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val installed = InstalledAppVersion("0.1.2", 3L, OFFICIAL_PACKAGE_NAME, BuildChannel.OFFICIAL)
        val client = FakeReleaseClient(
            tagsJson = { testTagsJson("android-v0.1.1", "android-v0.1.2") },
            releaseByTag = { testReleaseObjectJson(tag = it) },
        )
        val controller = AppUpdateController(
            readInstalledVersion = { installed },
            readRom = { PhoneRom.HYPER_OS },
            client = client,
            inspector = testInspectorOf(),
            installer = FakeInstallerBridge(true),
            cacheDirectory = tempFolder.newFolder("cache1"),
            dispatcher = dispatcher,
            ioDispatcher = dispatcher,
            initiallyForeground = true,
        )

        assertEquals(AppUpdateState.Unchecked, controller.state.value)
        controller.checkForUpdates()
        assertEquals(AppUpdateState.Checking, controller.state.value)
        advanceUntilIdle()
        assertEquals(AppUpdateState.UpToDate("0.1.2"), controller.state.value)
        assertEquals(1, client.tagFetchCalls)
        assertTrue(client.releaseFetchTags.isEmpty())
    }

    @Test
    fun fallsBackPastUnpublishedOrPrereleaseTagsToLatestPublishedRelease() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val installed = InstalledAppVersion("0.1.2", 3L, OFFICIAL_PACKAGE_NAME, BuildChannel.OFFICIAL)
        val client = FakeReleaseClient(
            tagsJson = { testTagsJson("android-v0.1.3", "android-v0.1.5", "android-v0.1.4") },
            releaseByTag = { tag ->
                when (tag) {
                    "android-v0.1.5" -> null
                    "android-v0.1.4" -> testReleaseObjectJson(tag = tag, prerelease = true)
                    "android-v0.1.3" -> testReleaseObjectJson(tag = tag)
                    else -> null
                }
            },
        )
        val controller = AppUpdateController(
            readInstalledVersion = { installed },
            readRom = { PhoneRom.HYPER_OS },
            client = client,
            inspector = testInspectorOf(),
            installer = FakeInstallerBridge(true),
            cacheDirectory = tempFolder.newFolder("cache-fallback"),
            dispatcher = dispatcher,
            ioDispatcher = dispatcher,
            initiallyForeground = true,
        )

        controller.checkForUpdates()
        advanceUntilIdle()
        val available = controller.state.value as AppUpdateState.Available
        assertEquals("android-v0.1.3", available.release.tag)
        assertEquals(listOf("android-v0.1.5", "android-v0.1.4", "android-v0.1.3"), client.releaseFetchTags)
    }

    @Test
    fun customBuildSkipsOfficialUpdateChecksAndDownloads() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val customInstalled = InstalledAppVersion(
            versionName = "0.1.2",
            versionCode = 3L,
            packageName = "com.example.custom",
            channel = detectBuildChannel(isCustomBuild = true),
        )
        assertEquals(BuildChannel.CUSTOM, customInstalled.channel)
        assertFalse(customInstalled.canCheckOfficialUpdates)
        assertFalse(customInstalled.canInPlaceUpgradeOfficial)

        val client = FakeReleaseClient(
            tagsJson = { testTagsJson("android-v0.1.3") },
            releaseByTag = { testReleaseObjectJson(tag = it) },
            checksumText = { "$TEST_APK_SHA256  collie-android.apk" },
        )
        val installer = FakeInstallerBridge(granted = true)
        val controller = AppUpdateController(
            readInstalledVersion = { customInstalled },
            readRom = { PhoneRom.ORIGIN_OS },
            client = client,
            inspector = testInspectorOf(),
            installer = installer,
            cacheDirectory = tempFolder.newFolder("cache-custom"),
            dispatcher = dispatcher,
            ioDispatcher = dispatcher,
            initiallyForeground = true,
        )

        controller.checkForUpdates()
        advanceUntilIdle()
        assertEquals(AppUpdateState.Unchecked, controller.state.value)
        assertEquals(0, client.tagFetchCalls)

        val release = parseOfficialReleaseByTag(testReleaseObjectJson("android-v0.1.3"), "android-v0.1.3", PhoneRom.ORIGIN_OS)!!
        controller.startDownloadAndInstall(release)
        advanceUntilIdle()
        assertEquals(0, client.downloadCalls)
        assertEquals(0, installer.commitCount)
        assertEquals(AppUpdateState.Unchecked, controller.state.value)
    }

    @Test
    fun cancelAndImmediateRetryIsolatesFilesAndSerializesProgress() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val installed = InstalledAppVersion("0.1.2", 3L, OFFICIAL_PACKAGE_NAME, BuildChannel.OFFICIAL)
        val releaseFirst = CompletableDeferred<Unit>()
        val seenPaths = mutableListOf<String>()
        var attempt = 0
        val client = FakeReleaseClient(
            tagsJson = { testTagsJson("android-v0.1.3") },
            releaseByTag = { testReleaseObjectJson(tag = it) },
            checksumText = { "$TEST_APK_SHA256  collie-android.apk" },
            downloadAction = { dest, onProgress ->
                val current = ++attempt
                seenPaths.add(dest.absolutePath)
                if (current == 1) {
                    onProgress(10L, 100L)
                    releaseFirst.await()
                    onProgress(99L, 100L)
                    throw IOException("late failure after cancel")
                } else {
                    dest.writeText(TEST_APK_PAYLOAD)
                    onProgress(TEST_APK_PAYLOAD.length.toLong(), TEST_APK_PAYLOAD.length.toLong())
                }
            },
        )
        val installer = FakeInstallerBridge(granted = true)
        val controller = AppUpdateController(
            readInstalledVersion = { installed },
            readRom = { PhoneRom.HYPER_OS },
            client = client,
            inspector = testInspectorOf(versionCode = 4L),
            installer = installer,
            cacheDirectory = tempFolder.newFolder("cache-race"),
            dispatcher = dispatcher,
            ioDispatcher = dispatcher,
            initiallyForeground = true,
        )

        controller.checkForUpdates()
        advanceUntilIdle()
        val release = (controller.state.value as AppUpdateState.Available).release

        controller.startDownloadAndInstall(release)
        advanceUntilIdle()
        assertTrue(controller.state.value is AppUpdateState.Downloading)

        controller.cancelDownload()
        assertTrue(controller.state.value is AppUpdateState.Available)
        controller.startDownloadAndInstall(release)
        releaseFirst.complete(Unit)
        advanceUntilIdle()

        assertEquals(2, seenPaths.toSet().size)
        assertTrue(controller.state.value is AppUpdateState.WaitingSystemConfirm)
        assertEquals(1, installer.commitCount)
    }

    @Test
    fun separatesCheckDownloadVerifyAndSystemRejectedFailures() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val installed = InstalledAppVersion("0.1.2", 3L, OFFICIAL_PACKAGE_NAME, BuildChannel.OFFICIAL)

        fun controllerFor(
            client: FakeReleaseClient,
            inspector: ApkInspector = testInspectorOf(),
            folder: String,
        ) = AppUpdateController(
            readInstalledVersion = { installed },
            readRom = { PhoneRom.HYPER_OS },
            client = client,
            inspector = inspector,
            installer = FakeInstallerBridge(true),
            cacheDirectory = tempFolder.newFolder(folder),
            dispatcher = dispatcher,
            ioDispatcher = dispatcher,
            initiallyForeground = true,
        )

        val checkFail = controllerFor(
            FakeReleaseClient(tagsJson = { throw IOException("network timeout") }, releaseByTag = { null }),
            folder = "cache-f1",
        )
        checkFail.checkForUpdates()
        advanceUntilIdle()
        assertEquals(UpdateFailureKind.CHECK_FAILED, (checkFail.state.value as AppUpdateState.Failed).kind)

        val missingApk = controllerFor(
            FakeReleaseClient(tagsJson = { testTagsJson("android-v0.1.3") }, releaseByTag = { testReleaseObjectJson(includeApk = false) }),
            folder = "cache-f2",
        )
        missingApk.checkForUpdates()
        advanceUntilIdle()
        val missingState = missingApk.state.value as AppUpdateState.Failed
        assertEquals(UpdateFailureKind.VERIFY_FAILED, missingState.kind)
        assertEquals(VerifyFailureReason.MISSING_APK_ASSET, missingState.verifyReason)

        val dlFail = controllerFor(
            FakeReleaseClient(
                tagsJson = { testTagsJson("android-v0.1.3") },
                releaseByTag = { testReleaseObjectJson() },
                checksumText = { "$TEST_APK_SHA256  collie-android.apk" },
                downloadAction = { _, _ -> throw IOException("connection reset") },
            ),
            folder = "cache-f3",
        )
        dlFail.checkForUpdates()
        advanceUntilIdle()
        dlFail.startDownloadAndInstall((dlFail.state.value as AppUpdateState.Available).release)
        advanceUntilIdle()
        assertEquals(UpdateFailureKind.DOWNLOAD_FAILED, (dlFail.state.value as AppUpdateState.Failed).kind)

        val versionFail = controllerFor(
            FakeReleaseClient(
                tagsJson = { testTagsJson("android-v0.1.3") },
                releaseByTag = { testReleaseObjectJson() },
                checksumText = { "$TEST_APK_SHA256  collie-android.apk" },
                downloadAction = { dest, _ -> dest.writeText(TEST_APK_PAYLOAD) },
            ),
            inspector = testInspectorOf(versionCode = 3L),
            folder = "cache-f4",
        )
        versionFail.checkForUpdates()
        advanceUntilIdle()
        versionFail.startDownloadAndInstall((versionFail.state.value as AppUpdateState.Available).release)
        advanceUntilIdle()
        val verFailed = versionFail.state.value as AppUpdateState.Failed
        assertEquals(UpdateFailureKind.VERIFY_FAILED, verFailed.kind)
        assertEquals(VerifyFailureReason.VERSION_NOT_NEWER, verFailed.verifyReason)

        val reject = controllerFor(
            FakeReleaseClient(
                tagsJson = { testTagsJson("android-v0.1.3") },
                releaseByTag = { testReleaseObjectJson() },
                checksumText = { "$TEST_APK_SHA256  collie-android.apk" },
                downloadAction = { dest, _ -> dest.writeText(TEST_APK_PAYLOAD) },
            ),
            inspector = testInspectorOf(versionCode = 4L),
            folder = "cache-f5",
        )
        reject.checkForUpdates()
        advanceUntilIdle()
        reject.startDownloadAndInstall((reject.state.value as AppUpdateState.Available).release)
        advanceUntilIdle()
        reject.onInstallRejected(1)
        assertEquals(UpdateFailureKind.INSTALL_REJECTED, (reject.state.value as AppUpdateState.Failed).kind)
    }
}
