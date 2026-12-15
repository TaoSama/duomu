package io.github.taosama.duomu.update

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File

class ApkVerifierTest {
    @get:Rule
    val tempFolder = TemporaryFolder()

    private val officialSigner = "260047bb935690cba0eb27713f4840acd818c332eec76d3efeff3839e1fee2b1"
    private val rotatedSigner = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
    private val attackerSigner = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

    private val installedOfficial = InstalledAppVersion(
        versionName = "0.1.2",
        versionCode = 3L,
        packageName = OFFICIAL_PACKAGE_NAME,
        channel = BuildChannel.OFFICIAL,
    )

    private fun fakeApk(content: String = "signed-apk-bytes"): Pair<File, String> {
        val file = tempFolder.newFile("collie-android.apk")
        file.writeText(content)
        return file to sha256Hex(file)
    }

    private fun inspectorOf(
        archive: InspectedApk?,
        installedSigners: Set<String> = setOf(officialSigner),
    ) = object : ApkInspector {
        override fun inspectArchive(apkFile: File): InspectedApk? = archive
        override fun installedSigners(packageName: String): Set<String> = installedSigners
    }

    @Test
    fun passesWhenChecksumPackageVersionCodeAndSignatureMatch() {
        val (apk, sha) = fakeApk()
        val archive = InspectedApk(
            packageName = OFFICIAL_PACKAGE_NAME,
            versionName = "0.1.3",
            versionCode = 4L,
            currentSignerSha256 = setOf(officialSigner),
            historySignerSha256 = setOf(officialSigner),
        )
        val result = verifyDownloadedApk(apk, sha, installedOfficial, inspectorOf(archive))
        assertEquals(ApkVerificationResult.Verified("0.1.3", 4L), result)
    }

    @Test
    fun passesWhenCandidateContainsInstalledSignerInRotationHistory() {
        val (apk, sha) = fakeApk()
        val archive = InspectedApk(
            packageName = OFFICIAL_PACKAGE_NAME,
            versionName = "0.1.3",
            versionCode = 4L,
            currentSignerSha256 = setOf(rotatedSigner),
            historySignerSha256 = setOf(officialSigner, rotatedSigner),
        )
        val result = verifyDownloadedApk(apk, sha, installedOfficial, inspectorOf(archive))
        assertTrue(result is ApkVerificationResult.Verified)
    }

    @Test
    fun rejectsSha256Mismatch() {
        val (apk, _) = fakeApk()
        val archive = InspectedApk(OFFICIAL_PACKAGE_NAME, "0.1.3", 4L, setOf(officialSigner), setOf(officialSigner))
        val result = verifyDownloadedApk(apk, "0".repeat(64), installedOfficial, inspectorOf(archive))
        assertEquals(ApkVerificationResult.Rejected(VerifyFailureReason.SHA256_MISMATCH), result)
    }

    @Test
    fun rejectsWrongPackageName() {
        val (apk, sha) = fakeApk()
        val archive = InspectedApk("com.example.other", "0.1.3", 4L, setOf(officialSigner), setOf(officialSigner))
        val result = verifyDownloadedApk(apk, sha, installedOfficial, inspectorOf(archive))
        assertEquals(ApkVerificationResult.Rejected(VerifyFailureReason.PACKAGE_NAME_MISMATCH), result)
    }

    @Test
    fun rejectsNonIncreasingVersionCode() {
        val (apk, sha) = fakeApk()
        val equalCode = InspectedApk(OFFICIAL_PACKAGE_NAME, "0.1.3", 3L, setOf(officialSigner), setOf(officialSigner))
        val lowerCode = InspectedApk(OFFICIAL_PACKAGE_NAME, "0.1.3", 2L, setOf(officialSigner), setOf(officialSigner))
        assertEquals(
            ApkVerificationResult.Rejected(VerifyFailureReason.VERSION_NOT_NEWER),
            verifyDownloadedApk(apk, sha, installedOfficial, inspectorOf(equalCode)),
        )
        assertEquals(
            ApkVerificationResult.Rejected(VerifyFailureReason.VERSION_NOT_NEWER),
            verifyDownloadedApk(apk, sha, installedOfficial, inspectorOf(lowerCode)),
        )
    }

    @Test
    fun rejectsMismatchedSigningCertificate() {
        val (apk, sha) = fakeApk()
        val archive = InspectedApk(OFFICIAL_PACKAGE_NAME, "0.1.3", 4L, setOf(attackerSigner), setOf(attackerSigner))
        val result = verifyDownloadedApk(apk, sha, installedOfficial, inspectorOf(archive))
        assertEquals(ApkVerificationResult.Rejected(VerifyFailureReason.SIGNATURE_MISMATCH), result)
    }

    @Test
    fun mapsInspectorSecurityExceptionToUnreadableApk() {
        val (apk, sha) = fakeApk()
        val throwingInspector = object : ApkInspector {
            override fun inspectArchive(apkFile: File): InspectedApk? = throw SecurityException("denied")
            override fun installedSigners(packageName: String): Set<String> = setOf(officialSigner)
        }
        val result = verifyDownloadedApk(apk, sha, installedOfficial, throwingInspector)
        assertEquals(ApkVerificationResult.Rejected(VerifyFailureReason.UNREADABLE_APK), result)
    }
}
