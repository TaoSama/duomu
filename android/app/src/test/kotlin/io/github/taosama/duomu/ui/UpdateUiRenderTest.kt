package io.github.taosama.duomu.ui

import android.app.Application
import android.graphics.Bitmap
import android.graphics.Canvas
import android.view.View
import android.view.ViewGroup
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.ComposeView
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import io.github.taosama.duomu.sync.CompanionState
import io.github.taosama.duomu.sync.SyncStatus
import io.github.taosama.duomu.update.AppUpdateState
import io.github.taosama.duomu.update.BuildChannel
import io.github.taosama.duomu.update.InstalledAppVersion
import io.github.taosama.duomu.update.OFFICIAL_PACKAGE_NAME
import io.github.taosama.duomu.update.OfficialRelease
import io.github.taosama.duomu.update.ReleaseAsset
import io.github.taosama.duomu.update.SemVer
import io.github.taosama.duomu.update.UpdateFailureKind
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import java.io.File
import java.io.FileOutputStream
import java.time.Instant

@RunWith(RobolectricTestRunner::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(application = Application::class, qualifiers = "w393dp-h851dp-xxhdpi")
class UpdateUiRenderTest {
    private val now: Instant = Instant.parse("2026-12-07T04:30:00Z")
    private val sampleRelease = OfficialRelease(
        tag = "android-v0.1.3",
        version = SemVer(0, 1, 3),
        htmlUrl = "https://github.com/TaoSama/duomu/releases/tag/android-v0.1.3",
        notes = listOf(
            "首页顶栏「刚刚」改用在线绿色，新增「打开 Collie」高亮按钮",
            "设置页底部支持官方版本提示与检查更新",
        ),
        apkAsset = ReleaseAsset(
            "collie-android.apk",
            "https://github.com/TaoSama/duomu/releases/download/android-v0.1.3/collie-android.apk",
            29_555_600L,
        ),
        checksumAsset = ReleaseAsset(
            "SHA256SUMS",
            "https://github.com/TaoSama/duomu/releases/download/android-v0.1.3/SHA256SUMS",
            128L,
        ),
    )

    @Test
    fun rendersHomeHeaderAndSettingsUpdateCardStates() {
        val official = InstalledAppVersion("0.1.2", 3L, OFFICIAL_PACKAGE_NAME, BuildChannel.OFFICIAL)
        val custom = InstalledAppVersion("0.1.2", 3L, "com.example.custom", BuildChannel.CUSTOM)

        renderAndMaybeSave("impl-header-justnow.png") {
            Column(Modifier.fillMaxWidth().background(duomuColors.bg)) {
                HomeHeader(
                    state = CompanionState(status = SyncStatus.SYNCED, lastSyncAt = now),
                    now = now,
                    syncing = false,
                    onSync = {},
                    onOpenWeb = {},
                    onSettings = {},
                )
            }
        }
        renderAndMaybeSave("impl-header-15m.png") {
            Column(Modifier.fillMaxWidth().background(duomuColors.bg)) {
                HomeHeader(
                    state = CompanionState(status = SyncStatus.SYNCED, lastSyncAt = now.minusSeconds(15 * 60)),
                    now = now,
                    syncing = false,
                    onSync = {},
                    onOpenWeb = {},
                    onSettings = {},
                )
            }
        }
        renderAndMaybeSave("impl-header-393-f13.png", widthDp = 393, fontScale = 1.3f) {
            Column(Modifier.fillMaxWidth().background(duomuColors.bg)) {
                HomeHeader(
                    state = CompanionState(status = SyncStatus.OFFLINE, lastSyncAt = now),
                    now = now,
                    syncing = false,
                    onSync = {},
                    onOpenWeb = {},
                    onSettings = {},
                )
            }
        }
        renderAndMaybeSave("impl-header-360-f13.png", widthDp = 360, fontScale = 1.3f) {
            Column(Modifier.fillMaxWidth().background(duomuColors.bg)) {
                HomeHeader(
                    state = CompanionState(status = SyncStatus.OFFLINE, lastSyncAt = now),
                    now = now,
                    syncing = false,
                    onSync = {},
                    onOpenWeb = {},
                    onSettings = {},
                )
            }
        }
        renderAndMaybeSave("impl-settings-unchecked.png") {
            Box(Modifier.fillMaxWidth().background(duomuColors.bg).padding(16.dp)) {
                SettingsUpdateCard(official, AppUpdateState.Unchecked, {}, {}, {}, {}, {})
            }
        }
        renderAndMaybeSave("impl-settings-available.png") {
            Box(Modifier.fillMaxWidth().background(duomuColors.bg).padding(16.dp)) {
                SettingsUpdateCard(official, AppUpdateState.Available(sampleRelease), {}, {}, {}, {}, {})
            }
        }
        renderAndMaybeSave("impl-settings-downloading.png") {
            Box(Modifier.fillMaxWidth().background(duomuColors.bg).padding(16.dp)) {
                SettingsUpdateCard(
                    official,
                    AppUpdateState.Downloading(sampleRelease, 18_350_080L, 29_555_600L),
                    {}, {}, {}, {}, {},
                )
            }
        }
        renderAndMaybeSave("impl-settings-perm.png") {
            Box(Modifier.fillMaxWidth().background(duomuColors.bg).padding(16.dp)) {
                SettingsUpdateCard(
                    official,
                    AppUpdateState.PermissionNeeded(sampleRelease, "/tmp/demo.apk", recheckFailed = true),
                    {}, {}, {}, {}, {},
                )
            }
        }
        renderAndMaybeSave("impl-settings-installed.png") {
            Box(Modifier.fillMaxWidth().background(duomuColors.bg).padding(16.dp)) {
                SettingsUpdateCard(official, AppUpdateState.Installed("0.1.3", 4L), {}, {}, {}, {}, {})
            }
        }
        renderAndMaybeSave("impl-settings-failed.png") {
            Box(Modifier.fillMaxWidth().background(duomuColors.bg).padding(16.dp)) {
                SettingsUpdateCard(
                    official,
                    AppUpdateState.Failed(UpdateFailureKind.CHECK_FAILED),
                    {}, {}, {}, {}, {},
                )
            }
        }
        renderAndMaybeSave("impl-settings-custom.png") {
            Box(Modifier.fillMaxWidth().background(duomuColors.bg).padding(16.dp)) {
                SettingsUpdateCard(custom, AppUpdateState.Unchecked, {}, {}, {}, {}, {})
            }
        }
    }

    private fun renderAndMaybeSave(
        fileName: String,
        widthDp: Int = 393,
        fontScale: Float = 1f,
        content: @androidx.compose.runtime.Composable () -> Unit,
    ) {
        val controller = Robolectric.buildActivity(ComponentActivity::class.java).setup()
        val activity = controller.get()
        val composeView = ComposeView(activity).apply {
            setContent {
                val base = LocalDensity.current
                CompositionLocalProvider(LocalDensity provides Density(base.density, fontScale = fontScale)) {
                    CompanionTheme(content)
                }
            }
        }
        activity.setContentView(
            composeView,
            ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT),
        )
        shadowOf(activity.mainLooper).idle()
        val widthPx = (widthDp * activity.resources.displayMetrics.density).toInt()
        composeView.measure(
            View.MeasureSpec.makeMeasureSpec(widthPx, View.MeasureSpec.EXACTLY),
            View.MeasureSpec.makeMeasureSpec(0, View.MeasureSpec.UNSPECIFIED),
        )
        composeView.layout(0, 0, composeView.measuredWidth, composeView.measuredHeight)
        shadowOf(activity.mainLooper).idle()
        assertTrue("Expected positive width for $fileName", composeView.measuredWidth > 0)
        assertTrue("Expected positive height for $fileName", composeView.measuredHeight > 0)

        val captureDir = System.getenv("COLLIE_CAPTURE_DIR") ?: System.getProperty("collie.captureDir")
        if (!captureDir.isNullOrBlank()) {
            val bitmap = Bitmap.createBitmap(
                composeView.measuredWidth,
                composeView.measuredHeight,
                Bitmap.Config.ARGB_8888,
            )
            composeView.draw(Canvas(bitmap))
            val outDir = File(captureDir).apply { mkdirs() }
            FileOutputStream(File(outDir, fileName)).use { out ->
                bitmap.compress(Bitmap.CompressFormat.PNG, 100, out)
            }
            bitmap.recycle()
        }
        controller.pause().stop().destroy()
    }
}
