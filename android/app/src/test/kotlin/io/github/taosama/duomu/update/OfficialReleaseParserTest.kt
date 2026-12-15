package io.github.taosama.duomu.update

import io.github.taosama.duomu.diagnostics.PhoneRom
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class OfficialReleaseParserTest {
    @Test
    fun parsesOfficialAndroidTagsNumericallyAndIgnoresOtherTags() {
        val refsJson = """
            [
              {"ref": "refs/tags/v2026.1207.9"},
              {"ref": "refs/tags/android-v0.12.0-beta"},
              {"ref": "refs/tags/android-v0.2.9"},
              {"ref": "refs/tags/android-v0.10.0"},
              {"ref": "refs/tags/android-v0.10.0"},
              {"ref": "refs/tags/android-v0.1.4"}
            ]
        """.trimIndent()

        val tags = parseOfficialAndroidTags(refsJson)
        assertEquals(
            listOf(
                OfficialAndroidTag("android-v0.10.0", SemVer(0, 10, 0)),
                OfficialAndroidTag("android-v0.2.9", SemVer(0, 2, 9)),
                OfficialAndroidTag("android-v0.1.4", SemVer(0, 1, 4)),
            ),
            tags,
        )
    }

    @Test
    fun parsesPublishedReleaseByTagAndRejectsDraftPrereleaseOrMismatchedTag() {
        val draftJson = """
            {
              "tag_name": "android-v0.11.0",
              "draft": true,
              "prerelease": false,
              "html_url": "https://github.com/TaoSama/duomu/releases/tag/android-v0.11.0",
              "body": "Draft release",
              "assets": []
            }
        """.trimIndent()
        val prereleaseJson = """
            {
              "tag_name": "android-v0.12.0",
              "draft": false,
              "prerelease": true,
              "html_url": "https://github.com/TaoSama/duomu/releases/tag/android-v0.12.0",
              "body": "Prerelease",
              "assets": []
            }
        """.trimIndent()
        val validJson = """
            {
              "tag_name": "android-v0.10.0",
              "draft": false,
              "prerelease": false,
              "html_url": "https://github.com/TaoSama/duomu/releases/tag/android-v0.10.0",
              "body": "# Notes\n- First change\n* Second change",
              "assets": [
                {
                  "name": "collie-android.apk",
                  "size": 29000000,
                  "browser_download_url": "https://github.com/TaoSama/duomu/releases/download/android-v0.10.0/collie-android.apk"
                },
                {
                  "name": "SHA256SUMS",
                  "size": 128,
                  "browser_download_url": "https://github.com/TaoSama/duomu/releases/download/android-v0.10.0/SHA256SUMS"
                }
              ]
            }
        """.trimIndent()

        assertNull(parseOfficialReleaseByTag(draftJson, "android-v0.11.0", PhoneRom.HYPER_OS))
        assertNull(parseOfficialReleaseByTag(prereleaseJson, "android-v0.12.0", PhoneRom.HYPER_OS))
        assertNull(parseOfficialReleaseByTag(validJson, "android-v0.10.1", PhoneRom.HYPER_OS))

        val release = parseOfficialReleaseByTag(validJson, "android-v0.10.0", PhoneRom.HYPER_OS)
        assertNotNull(release)
        assertEquals("android-v0.10.0", release!!.tag)
        assertEquals(SemVer(0, 10, 0), release.version)
        assertEquals("https://github.com/TaoSama/duomu/releases/tag/android-v0.10.0", release.htmlUrl)
        assertEquals("collie-android.apk", release.apkAsset?.name)
        assertEquals("SHA256SUMS", release.checksumAsset?.name)
        assertEquals(listOf("Notes", "First change", "Second change"), release.notes)
    }

    @Test
    fun prefersUniversalApkAndFallsBackToLegacyDeviceAssets() {
        val version = SemVer(0, 1, 2)
        val xiaomiLegacy = ReleaseAsset(
            "collie-xiaomi-release-v0.1.2.apk",
            "https://github.com/TaoSama/duomu/releases/download/android-v0.1.2/collie-xiaomi-release-v0.1.2.apk",
            29_555_600L,
        )
        val vivoLegacy = ReleaseAsset(
            "collie-vivo-release-v0.1.2.apk",
            "https://github.com/TaoSama/duomu/releases/download/android-v0.1.2/collie-vivo-release-v0.1.2.apk",
            29_555_600L,
        )
        val duomuUniversal = ReleaseAsset(
            "duomu-android.apk",
            "https://github.com/TaoSama/duomu/releases/download/android-v0.1.2/duomu-android.apk",
            29_555_600L,
        )
        val universal = ReleaseAsset(
            "collie-android.apk",
            "https://github.com/TaoSama/duomu/releases/download/android-v0.1.2/collie-android.apk",
            29_555_600L,
        )
        val unsigned = ReleaseAsset(
            "duomu-android-unsigned.apk",
            "https://github.com/TaoSama/duomu/releases/download/android-v0.1.2/duomu-android-unsigned.apk",
            29_000_000L,
        )

        assertEquals(
            duomuUniversal,
            selectOfficialApkAsset(listOf(xiaomiLegacy, universal, duomuUniversal), version, PhoneRom.ORIGIN_OS),
        )
        assertEquals(universal, selectOfficialApkAsset(listOf(xiaomiLegacy, vivoLegacy, universal), version, PhoneRom.ORIGIN_OS))
        assertEquals(xiaomiLegacy, selectOfficialApkAsset(listOf(xiaomiLegacy, vivoLegacy), version, PhoneRom.HYPER_OS))
        assertEquals(vivoLegacy, selectOfficialApkAsset(listOf(xiaomiLegacy, vivoLegacy), version, PhoneRom.ORIGIN_OS))
        assertEquals(vivoLegacy, selectOfficialApkAsset(listOf(vivoLegacy), version, PhoneRom.HYPER_OS))
        assertEquals(xiaomiLegacy, selectOfficialApkAsset(listOf(xiaomiLegacy), version, PhoneRom.ORIGIN_OS))
        assertNull(selectOfficialApkAsset(listOf(unsigned), version, PhoneRom.HYPER_OS))
    }

    @Test
    fun rejectsUntrustedAssetUrlsAndParsesSha256Sums() {
        assertEquals("TaoSama/duomu", OFFICIAL_REPO_PATH)
        assertEquals(
            "https://github.com/TaoSama/duomu/releases/tag/android-v0.1.2",
            trustedReleasePageUrl("https://github.com/TaoSama/collie/releases/tag/android-v0.1.2", "android-v0.1.2"),
        )
        assertFalse(isTrustedAssetUrl("http://github.com/TaoSama/duomu/releases/download/android-v0.1.2/collie-android.apk"))
        assertFalse(isTrustedAssetUrl("https://evil.example.com/collie-android.apk"))
        assertTrue(isTrustedAssetUrl("https://github.com/TaoSama/duomu/releases/download/android-v0.1.2/collie-android.apk"))
        assertTrue(isTrustedAssetUrl("https://objects.githubusercontent.com/github-production-release-asset/123"))

        val digest = "bf9910d99d51f9851680d9adc9a221976e86add354962c625bc8a2327b4bf3b1"
        val sums = """
            $digest  collie-xiaomi-release-v0.1.2.apk
            ${digest.uppercase()} *./collie-android.apk
        """.trimIndent()
        assertEquals(digest, parseSha256Sums(sums, "collie-xiaomi-release-v0.1.2.apk"))
        assertEquals(digest, parseSha256Sums(sums, "collie-android.apk"))
        assertNull(parseSha256Sums(sums, "collie-vivo-release-v0.1.2.apk"))
        assertNull(parseSha256Sums("not-a-valid-hash  collie-android.apk", "collie-android.apk"))
    }

    @Test
    fun versionComparisonHandlesDevSuffixAndRejectsEqualOrOlder() {
        val installed = InstalledAppVersion("0.1.2-dev", 3L, OFFICIAL_PACKAGE_NAME, BuildChannel.OFFICIAL)
        assertTrue(isCandidateVersionNewer(installed, SemVer(0, 1, 3)))
        assertFalse(isCandidateVersionNewer(installed, SemVer(0, 1, 2)))
        assertFalse(isCandidateVersionNewer(installed, SemVer(0, 1, 1)))
        assertNull(parseAndroidTag("android-v0.1.2-beta"))
        assertNull(parseAndroidTag("v0.1.2"))
    }
}
