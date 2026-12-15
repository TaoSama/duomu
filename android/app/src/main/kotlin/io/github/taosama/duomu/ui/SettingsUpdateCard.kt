package io.github.taosama.duomu.ui

import android.content.Intent
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LifecycleEventEffect
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import io.github.taosama.duomu.R
import io.github.taosama.duomu.update.AppUpdateController
import io.github.taosama.duomu.update.AppUpdateState
import io.github.taosama.duomu.update.BuildChannel
import io.github.taosama.duomu.update.InstalledAppVersion
import io.github.taosama.duomu.update.OfficialRelease
import io.github.taosama.duomu.update.UpdateFailureKind
import java.util.Locale

@Composable
internal fun SettingsUpdateSection(
    controller: AppUpdateController,
    openIntent: (Intent) -> Unit,
) {
    LifecycleEventEffect(Lifecycle.Event.ON_RESUME) { controller.onHostResumed() }
    val installed by controller.installed.collectAsStateWithLifecycle()
    val state by controller.state.collectAsStateWithLifecycle()
    SettingsUpdateCard(
        installed = installed,
        state = state,
        onCheck = controller::checkForUpdates,
        onStartDownload = controller::startDownloadAndInstall,
        onCancel = controller::cancelDownload,
        onOpenUnknownSources = { openIntent(controller.unknownSourcesIntent()) },
        onContinueInstall = controller::retrySystemInstall,
    )
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SettingsUpdateCard(
    installed: InstalledAppVersion,
    state: AppUpdateState,
    onCheck: () -> Unit,
    onStartDownload: (OfficialRelease) -> Unit,
    onCancel: () -> Unit,
    onOpenUnknownSources: () -> Unit,
    onContinueInstall: () -> Unit,
) {
    val colors = duomuColors
    val isCustomBuild = installed.channel == BuildChannel.CUSTOM
    val pill = if (isCustomBuild) null else updateStatusPill(state)
    val showTopCheck = !isCustomBuild && (
        state is AppUpdateState.Unchecked ||
            state is AppUpdateState.Checking ||
            state is AppUpdateState.UpToDate ||
            state is AppUpdateState.Installed
        )
    val showExpandedPanel = !isCustomBuild &&
        state !is AppUpdateState.Unchecked &&
        state !is AppUpdateState.UpToDate

    CompanionCard {
        Column {
            Row(
                Modifier.fillMaxWidth().padding(horizontal = 14.dp, vertical = 10.dp),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(6.dp),
                        verticalArrangement = Arrangement.spacedBy(4.dp),
                    ) {
                        Text(
                            stringResource(R.string.update_current_version),
                            Modifier.semantics { heading() },
                            style = MaterialTheme.typography.titleSmall,
                        )
                        if (pill != null) {
                            SettingsPill(pill.first, pill.second)
                        }
                    }
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(6.dp),
                        verticalArrangement = Arrangement.spacedBy(4.dp),
                    ) {
                        Text(
                            stringResource(
                                R.string.update_version_format,
                                installed.versionName,
                                installed.versionCode,
                            ),
                            style = MaterialTheme.typography.labelLarge.copy(
                                fontFamily = FontFamily.Monospace,
                                fontWeight = FontWeight.SemiBold,
                            ),
                        )
                        ChannelChip(installed.channel)
                    }
                    if (!isCustomBuild) {
                        SettingsDetail(stringResource(R.string.update_official_only))
                    }
                }
                if (showTopCheck) {
                    val checking = state is AppUpdateState.Checking
                    CompanionButton(
                        text = stringResource(
                            if (checking) R.string.companion_diagnostics_checking else R.string.update_check,
                        ),
                        onClick = onCheck,
                        enabled = !checking,
                    )
                }
            }
            if (showExpandedPanel) {
                CompanionDivider()
                Column(
                    Modifier.fillMaxWidth()
                        .background(colors.bg2)
                        .padding(horizontal = 14.dp, vertical = 12.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    ExpandedUpdateBody(
                        installed = installed,
                        state = state,
                        onCheck = onCheck,
                        onStartDownload = onStartDownload,
                        onCancel = onCancel,
                        onOpenUnknownSources = onOpenUnknownSources,
                        onContinueInstall = onContinueInstall,
                    )
                }
            }
        }
    }
}

@Composable
private fun ExpandedUpdateBody(
    installed: InstalledAppVersion,
    state: AppUpdateState,
    onCheck: () -> Unit,
    onStartDownload: (OfficialRelease) -> Unit,
    onCancel: () -> Unit,
    onOpenUnknownSources: () -> Unit,
    onContinueInstall: () -> Unit,
) {
    val colors = duomuColors
    when (state) {
        is AppUpdateState.Checking -> {
            SettingsDetail(stringResource(R.string.update_checking_detail))
        }
        is AppUpdateState.Available -> {
            val release = state.release
            Text(
                "v${release.version}",
                style = MaterialTheme.typography.labelLarge.copy(
                    fontFamily = FontFamily.Monospace,
                    fontWeight = FontWeight.SemiBold,
                ),
            )
            release.notes.forEach { line ->
                Text(
                    "• $line",
                    style = MaterialTheme.typography.bodySmall,
                    color = colors.fg2,
                )
            }
            SettingsDetail(stringResource(R.string.update_official_verify_hint))
            UpdateActionRow {
                CompanionButton(
                    text = stringResource(R.string.update_action_update_to, release.version.toString()),
                    onClick = { onStartDownload(release) },
                    primary = true,
                )
            }
        }
        is AppUpdateState.Downloading -> {
            Text(
                stringResource(R.string.update_downloading_title, state.release.version.toString()),
                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.SemiBold),
            )
            val fraction = (state.percent / 100f).coerceIn(0f, 1f)
            Box(
                Modifier.fillMaxWidth().height(6.dp).clip(CircleShape).background(colors.bg3),
            ) {
                Box(
                    Modifier.fillMaxHeight().fillMaxWidth(fraction).clip(CircleShape).background(colors.info),
                )
            }
            Row(
                Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    stringResource(
                        R.string.update_downloading_bytes,
                        formatMegabytes(state.downloadedBytes),
                        formatMegabytes(state.totalBytes),
                    ),
                    style = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum"),
                    color = colors.fg2,
                )
                SettingsDetail(stringResource(R.string.update_downloading_hint))
            }
            UpdateActionRow {
                CompanionButton(stringResource(R.string.companion_cancel), onCancel)
            }
        }
        is AppUpdateState.Verifying -> {
            Text(
                stringResource(R.string.update_verifying_title, state.release.version.toString()),
                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.SemiBold),
            )
            SettingsDetail("✓ ${stringResource(R.string.update_verifying_step_checksum)}")
            SettingsDetail("✓ ${stringResource(R.string.update_verifying_step_identity, installed.packageName)}")
        }
        is AppUpdateState.PermissionNeeded -> {
            UpdateNoticeStrip(
                stringResource(R.string.update_perm_needed_notice),
                colors.attn,
                colors.attnSoft,
            )
            if (state.recheckFailed) {
                UpdateNoticeStrip(
                    stringResource(R.string.update_perm_recheck_failed),
                    colors.danger,
                    colors.danger.copy(alpha = 0.11f),
                )
            }
            UpdateActionRow {
                CompanionButton(stringResource(R.string.companion_cancel), onCancel)
                CompanionButton(
                    text = stringResource(R.string.companion_settings),
                    onClick = onOpenUnknownSources,
                    primary = true,
                )
            }
        }
        is AppUpdateState.WaitingSystemConfirm -> {
            SettingsDetail(stringResource(R.string.update_waiting_confirm_detail))
            UpdateActionRow {
                CompanionButton(stringResource(R.string.companion_cancel), onCancel)
                if (state.hasPendingConfirm) {
                    CompanionButton(
                        text = stringResource(R.string.update_continue_install),
                        onClick = onContinueInstall,
                        primary = true,
                    )
                }
            }
        }
        is AppUpdateState.Installed -> {
            Row(
                Modifier.fillMaxWidth().clip(CompanionControlShape)
                    .background(colors.ok.copy(alpha = 0.11f))
                    .padding(horizontal = 10.dp, vertical = 8.dp),
                horizontalArrangement = Arrangement.spacedBy(7.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text("✓", style = MaterialTheme.typography.labelLarge, color = colors.ok)
                Text(
                    stringResource(R.string.update_installed_notice, state.versionName, state.versionCode),
                    Modifier.weight(1f),
                    style = MaterialTheme.typography.bodySmall,
                    color = colors.ok,
                )
            }
        }
        is AppUpdateState.Failed -> {
            FailedUpdateBody(
                state = state,
                onCheck = onCheck,
                onRetryDownload = onStartDownload,
                onContinueInstall = onContinueInstall,
            )
        }
        is AppUpdateState.Unchecked, is AppUpdateState.UpToDate -> Unit
    }
}

@Composable
private fun FailedUpdateBody(
    state: AppUpdateState.Failed,
    onCheck: () -> Unit,
    onRetryDownload: (OfficialRelease) -> Unit,
    onContinueInstall: () -> Unit,
) {
    val colors = duomuColors
    when (state.kind) {
        UpdateFailureKind.CHECK_FAILED -> {
            UpdateNoticeStrip(stringResource(R.string.update_fail_check_detail), colors.attn, colors.attnSoft)
            UpdateActionRow { CompanionButton(stringResource(R.string.update_retry), onCheck) }
        }
        UpdateFailureKind.DOWNLOAD_FAILED -> {
            UpdateNoticeStrip(stringResource(R.string.update_fail_download_detail), colors.attn, colors.attnSoft)
            UpdateActionRow {
                CompanionButton(
                    stringResource(R.string.update_retry),
                    onClick = { state.release?.let(onRetryDownload) ?: onCheck() },
                )
            }
        }
        UpdateFailureKind.VERIFY_FAILED -> {
            UpdateNoticeStrip(
                stringResource(R.string.update_fail_verify_mismatch),
                colors.danger,
                colors.danger.copy(alpha = 0.11f),
            )
            UpdateActionRow { CompanionButton(stringResource(R.string.update_retry), onCheck) }
        }
        UpdateFailureKind.INSTALL_CANCELLED -> {
            val release = state.release
            if (release != null && state.verifiedApkPath != null) {
                UpdateNoticeStrip(
                    stringResource(R.string.update_fail_cancel_detail, release.version.toString()),
                    colors.attn,
                    colors.attnSoft,
                )
                UpdateActionRow {
                    CompanionButton(stringResource(R.string.update_continue_install), onContinueInstall, primary = true)
                }
            } else {
                UpdateNoticeStrip(
                    stringResource(R.string.update_fail_rejected_detail),
                    colors.attn,
                    colors.attnSoft,
                )
                UpdateActionRow { CompanionButton(stringResource(R.string.update_retry), onCheck) }
            }
        }
        UpdateFailureKind.INSTALL_REJECTED -> {
            UpdateNoticeStrip(
                stringResource(R.string.update_fail_rejected_detail),
                colors.danger,
                colors.danger.copy(alpha = 0.11f),
            )
            UpdateActionRow { CompanionButton(stringResource(R.string.update_retry), onCheck) }
        }
    }
}

@Composable
private fun ChannelChip(channel: BuildChannel) {
    val colors = duomuColors
    val label = when (channel) {
        BuildChannel.OFFICIAL -> R.string.update_channel_official
        BuildChannel.CUSTOM -> R.string.update_channel_custom
    }
    val shape = RoundedCornerShape(5.dp)
    Text(
        stringResource(label),
        modifier = Modifier.clip(shape).background(colors.bg2).border(1.dp, colors.line, shape)
            .padding(horizontal = 6.dp, vertical = 1.dp),
        style = MaterialTheme.typography.labelSmall,
        color = colors.fg2,
    )
}

@Composable
private fun UpdateNoticeStrip(text: String, foreground: Color, background: Color) {
    Row(
        Modifier.fillMaxWidth().clip(CompanionControlShape).background(background)
            .padding(horizontal = 10.dp, vertical = 8.dp),
        horizontalArrangement = Arrangement.spacedBy(7.dp),
        verticalAlignment = Alignment.Top,
    ) {
        HomeIcon(R.drawable.ic_home_notice, null, 14, color = foreground)
        Text(text, Modifier.weight(1f), style = MaterialTheme.typography.bodySmall, color = foreground)
    }
}

@Composable
private fun UpdateActionRow(content: @Composable () -> Unit) {
    Row(
        Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.End),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        content()
    }
}

@Composable
private fun updateStatusPill(state: AppUpdateState): Pair<String, Color>? {
    val colors = duomuColors
    return when (state) {
        is AppUpdateState.Unchecked -> null
        is AppUpdateState.Checking -> stringResource(R.string.companion_diagnostics_checking) to colors.info
        is AppUpdateState.UpToDate -> stringResource(R.string.update_up_to_date) to colors.ok
        is AppUpdateState.Available -> stringResource(R.string.update_available) to colors.info
        is AppUpdateState.Downloading -> stringResource(R.string.update_downloading_pill, state.percent) to colors.info
        is AppUpdateState.Verifying -> stringResource(R.string.update_verifying_pill) to colors.info
        is AppUpdateState.PermissionNeeded -> stringResource(R.string.update_perm_needed_pill) to colors.attn
        is AppUpdateState.WaitingSystemConfirm -> stringResource(R.string.update_waiting_confirm_pill) to colors.info
        is AppUpdateState.Installed -> stringResource(R.string.update_up_to_date) to colors.ok
        is AppUpdateState.Failed -> when (state.kind) {
            UpdateFailureKind.CHECK_FAILED -> stringResource(R.string.update_fail_check_pill) to colors.attn
            UpdateFailureKind.DOWNLOAD_FAILED -> stringResource(R.string.update_fail_download_pill) to colors.attn
            UpdateFailureKind.VERIFY_FAILED -> stringResource(R.string.update_fail_verify_pill) to colors.danger
            UpdateFailureKind.INSTALL_CANCELLED -> stringResource(R.string.update_fail_cancel_pill) to colors.attn
            UpdateFailureKind.INSTALL_REJECTED -> stringResource(R.string.update_fail_rejected_pill) to colors.danger
        }
    }
}

internal fun formatMegabytes(bytes: Long): String {
    if (bytes <= 0L) return "0.0 MB"
    val mb = bytes / (1024.0 * 1024.0)
    return String.format(Locale.US, "%.1f MB", mb)
}
