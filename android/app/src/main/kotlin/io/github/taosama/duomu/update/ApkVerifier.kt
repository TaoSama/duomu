package io.github.taosama.duomu.update

import android.content.Context
import android.content.pm.PackageManager
import android.content.pm.SigningInfo
import java.io.File
import java.io.FileInputStream
import java.io.IOException
import java.security.MessageDigest

internal data class InspectedApk(
    val packageName: String,
    val versionName: String,
    val versionCode: Long,
    val currentSignerSha256: Set<String>,
    val historySignerSha256: Set<String>,
)

internal interface ApkInspector {
    fun inspectArchive(apkFile: File): InspectedApk?
    fun installedSigners(packageName: String): Set<String>
}

internal sealed interface ApkVerificationResult {
    data class Verified(val versionName: String, val versionCode: Long) : ApkVerificationResult
    data class Rejected(val reason: VerifyFailureReason) : ApkVerificationResult
}

internal fun sha256Hex(file: File): String {
    val digest = MessageDigest.getInstance("SHA-256")
    FileInputStream(file).use { input ->
        val buffer = ByteArray(16 * 1024)
        while (true) {
            val read = input.read(buffer)
            if (read <= 0) break
            digest.update(buffer, 0, read)
        }
    }
    return bytesToHex(digest.digest())
}

internal fun sha256Hex(bytes: ByteArray): String =
    bytesToHex(MessageDigest.getInstance("SHA-256").digest(bytes))

private fun bytesToHex(bytes: ByteArray): String =
    bytes.joinToString("") { byte -> "%02x".format(byte.toInt() and 0xFF) }

internal fun constantTimeHexEquals(left: String, right: String): Boolean {
    if (left.length != right.length) return false
    var diff = 0
    for (index in left.indices) {
        diff = diff or (left[index].lowercaseChar().code xor right[index].lowercaseChar().code)
    }
    return diff == 0
}

internal fun verifyDownloadedApk(
    apkFile: File,
    expectedSha256: String,
    installed: InstalledAppVersion,
    inspector: ApkInspector,
): ApkVerificationResult {
    if (!apkFile.isFile || apkFile.length() <= 0L) {
        return ApkVerificationResult.Rejected(VerifyFailureReason.UNREADABLE_APK)
    }
    val actualSha256 = try {
        sha256Hex(apkFile)
    } catch (_: IOException) {
        return ApkVerificationResult.Rejected(VerifyFailureReason.UNREADABLE_APK)
    } catch (_: SecurityException) {
        return ApkVerificationResult.Rejected(VerifyFailureReason.UNREADABLE_APK)
    }
    if (!constantTimeHexEquals(actualSha256, expectedSha256)) {
        return ApkVerificationResult.Rejected(VerifyFailureReason.SHA256_MISMATCH)
    }
    val candidate = try {
        inspector.inspectArchive(apkFile)
    } catch (_: IOException) {
        null
    } catch (_: SecurityException) {
        null
    } ?: return ApkVerificationResult.Rejected(VerifyFailureReason.UNREADABLE_APK)
    if (candidate.packageName != OFFICIAL_PACKAGE_NAME || candidate.packageName != installed.packageName) {
        return ApkVerificationResult.Rejected(VerifyFailureReason.PACKAGE_NAME_MISMATCH)
    }
    if (candidate.versionCode <= installed.versionCode) {
        return ApkVerificationResult.Rejected(VerifyFailureReason.VERSION_NOT_NEWER)
    }
    val installedSigners = inspector.installedSigners(installed.packageName)
    if (installedSigners.isEmpty() || !isCompatibleSigningSet(installedSigners, candidate)) {
        return ApkVerificationResult.Rejected(VerifyFailureReason.SIGNATURE_MISMATCH)
    }
    return ApkVerificationResult.Verified(candidate.versionName, candidate.versionCode)
}

internal fun isCompatibleSigningSet(installedSigners: Set<String>, candidate: InspectedApk): Boolean {
    if (candidate.currentSignerSha256.isEmpty()) return false
    if (candidate.currentSignerSha256 == installedSigners) return true
    // Support Android signing certificate rotation lineage when a single installed signer
    // appears in the candidate's verified certificate history.
    return installedSigners.size == 1 && installedSigners.single() in candidate.historySignerSha256
}

internal class AndroidApkInspector(private val context: Context) : ApkInspector {
    private val pm: PackageManager get() = context.packageManager

    override fun inspectArchive(apkFile: File): InspectedApk? {
        val flags = PackageManager.PackageInfoFlags.of(PackageManager.GET_SIGNING_CERTIFICATES.toLong())
        val info = pm.getPackageArchiveInfo(apkFile.absolutePath, flags) ?: return null
        val signing = info.signingInfo ?: return null
        return InspectedApk(
            packageName = info.packageName,
            versionName = info.versionName.orEmpty(),
            versionCode = info.longVersionCode,
            currentSignerSha256 = signerDigests(signing.apkContentsSigners),
            historySignerSha256 = signerDigests(signing.signingCertificateHistory),
        )
    }

    override fun installedSigners(packageName: String): Set<String> {
        val flags = PackageManager.PackageInfoFlags.of(PackageManager.GET_SIGNING_CERTIFICATES.toLong())
        val info = try {
            pm.getPackageInfo(packageName, flags)
        } catch (_: PackageManager.NameNotFoundException) {
            return emptySet()
        }
        val signing: SigningInfo = info.signingInfo ?: return emptySet()
        return signerDigests(signing.apkContentsSigners)
    }

    private fun signerDigests(signatures: Array<android.content.pm.Signature>?): Set<String> =
        signatures?.map { sha256Hex(it.toByteArray()) }?.toSet().orEmpty()
}
