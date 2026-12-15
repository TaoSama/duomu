package io.github.taosama.duomu.update

import android.content.Context
import android.content.pm.PackageManager
import io.github.taosama.duomu.R

internal const val OFFICIAL_PACKAGE_NAME = "io.github.taosama.collie"
internal const val OFFICIAL_REPO_PATH = "TaoSama/duomu"
internal const val OFFICIAL_ANDROID_TAGS_API_URL =
    "https://api.github.com/repos/$OFFICIAL_REPO_PATH/git/matching-refs/tags/android-v"
internal const val UNIVERSAL_APK_NAME = "duomu-android.apk"
internal const val LEGACY_UNIVERSAL_APK_NAME = "collie-android.apk"
internal const val CHECKSUM_FILE_NAME = "SHA256SUMS"

internal fun officialReleaseByTagUrl(tag: String): String =
    "https://api.github.com/repos/$OFFICIAL_REPO_PATH/releases/tags/$tag"

internal data class SemVer(val major: Int, val minor: Int, val patch: Int) : Comparable<SemVer> {
    override fun compareTo(other: SemVer): Int {
        if (major != other.major) return major.compareTo(other.major)
        if (minor != other.minor) return minor.compareTo(other.minor)
        return patch.compareTo(other.patch)
    }

    override fun toString(): String = "$major.$minor.$patch"
}

internal enum class BuildChannel {
    OFFICIAL,
    CUSTOM,
}

internal fun detectBuildChannel(isCustomBuild: Boolean): BuildChannel =
    if (isCustomBuild) BuildChannel.CUSTOM else BuildChannel.OFFICIAL

internal data class InstalledAppVersion(
    val versionName: String,
    val versionCode: Long,
    val packageName: String,
    val channel: BuildChannel,
) {
    val canCheckOfficialUpdates: Boolean
        get() = channel == BuildChannel.OFFICIAL

    val canInPlaceUpgradeOfficial: Boolean
        get() = channel == BuildChannel.OFFICIAL
}

internal data class ReleaseAsset(
    val name: String,
    val downloadUrl: String,
    val sizeBytes: Long,
)

internal data class OfficialRelease(
    val tag: String,
    val version: SemVer,
    val htmlUrl: String,
    val notes: List<String>,
    val apkAsset: ReleaseAsset?,
    val checksumAsset: ReleaseAsset?,
)

internal enum class UpdateFailureKind {
    CHECK_FAILED,
    DOWNLOAD_FAILED,
    VERIFY_FAILED,
    INSTALL_CANCELLED,
    INSTALL_REJECTED,
}

internal enum class VerifyFailureReason {
    MISSING_APK_ASSET,
    MISSING_CHECKSUM_ASSET,
    MISSING_CHECKSUM_ENTRY,
    SHA256_MISMATCH,
    UNREADABLE_APK,
    PACKAGE_NAME_MISMATCH,
    VERSION_NOT_NEWER,
    SIGNATURE_MISMATCH,
}

internal sealed interface AppUpdateState {
    data object Unchecked : AppUpdateState
    data object Checking : AppUpdateState
    data class UpToDate(val checkedVersion: String) : AppUpdateState
    data class Available(val release: OfficialRelease) : AppUpdateState
    data class Downloading(
        val release: OfficialRelease,
        val downloadedBytes: Long,
        val totalBytes: Long,
    ) : AppUpdateState {
        val percent: Int
            get() = if (totalBytes > 0L) {
                ((downloadedBytes * 100L) / totalBytes).toInt().coerceIn(0, 100)
            } else {
                0
            }
    }

    data class Verifying(val release: OfficialRelease) : AppUpdateState
    data class PermissionNeeded(
        val release: OfficialRelease,
        val verifiedApkPath: String,
        val recheckFailed: Boolean = false,
    ) : AppUpdateState

    data class WaitingSystemConfirm(
        val release: OfficialRelease,
        val verifiedApkPath: String,
        val hasPendingConfirm: Boolean = false,
    ) : AppUpdateState

    data class Installed(
        val versionName: String,
        val versionCode: Long,
    ) : AppUpdateState

    data class Failed(
        val kind: UpdateFailureKind,
        val release: OfficialRelease? = null,
        val verifyReason: VerifyFailureReason? = null,
        val verifiedApkPath: String? = null,
    ) : AppUpdateState
}

internal fun readInstalledAppVersion(context: Context): InstalledAppVersion {
    val packageName = context.packageName
    val info = try {
        context.packageManager.getPackageInfo(packageName, PackageManager.PackageInfoFlags.of(0L))
    } catch (_: PackageManager.NameNotFoundException) {
        null
    }
    val isCustomBuild = runCatching { context.resources.getBoolean(R.bool.collie_custom_build) }.getOrDefault(false)
    return InstalledAppVersion(
        versionName = info?.versionName?.ifBlank { "0.0.0" } ?: "0.0.0",
        versionCode = info?.longVersionCode ?: 0L,
        packageName = packageName,
        channel = detectBuildChannel(isCustomBuild),
    )
}
