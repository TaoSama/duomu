import SwiftUI
import UIKit
import DuomuCore

struct DiagnosticsView: View {
    @EnvironmentObject private var appState: AppState
    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.openURL) private var openURL

    @State private var isTestingPush = false
    @State private var lastTestMessage: String?

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        let bgRefresh = UIApplication.shared.backgroundRefreshStatus
        let notifReady = appState.notificationAuthStatus == .authorized || appState.notificationAuthStatus == .provisional
        let liveReady = appState.liveActivityManager.areActivitiesEnabled
        let push = pushPresentation(palette)
        let apns = apnsPresentation(palette)

        ScrollView {
            VStack(alignment: .leading, spacing: 14) {
                DuomuCard {
                    VStack(spacing: 0) {
                        statusRow(
                            title: String(localized: "diag.notifications", defaultValue: "系统通知权限"),
                            detail: notifReady
                                ? String(localized: "diag.notifications.ok", defaultValue: "已允许接收通知横幅与声音")
                                : String(localized: "diag.notifications.off", defaultValue: "未开启，锁屏将无法收到待确认推送"),
                            pill: notifReady ? String(localized: "diag.ready", defaultValue: "已就绪") : String(localized: "diag.action_needed", defaultValue: "需开启"),
                            tone: notifReady ? palette.ok : palette.attn,
                            palette: palette
                        )
                        DuomuDivider()
                        statusRow(
                            title: String(localized: "diag.live_activity", defaultValue: "灵动岛与实时活动"),
                            detail: liveReady
                                ? String(localized: "diag.live_activity.ok", defaultValue: "系统已允许显示 Live Activities")
                                : String(localized: "diag.live_activity.off", defaultValue: "请在系统设置 → Duomu 中开启「实时活动」"),
                            pill: liveReady ? String(localized: "diag.ready", defaultValue: "已就绪") : String(localized: "diag.action_needed", defaultValue: "未开启"),
                            tone: liveReady ? palette.ok : palette.attn,
                            palette: palette
                        )
                        DuomuDivider()
                        statusRow(
                            title: String(localized: "diag.bg_refresh", defaultValue: "后台 App 刷新"),
                            detail: bgRefresh == .available
                                ? String(localized: "diag.bg_refresh.ok", defaultValue: "系统允许后台更新小组件与既有实况")
                                : String(localized: "diag.bg_refresh.off", defaultValue: "当前受限或关闭，建议开启以提升小组件鲜度"),
                            pill: bgRefresh == .available ? String(localized: "diag.ready", defaultValue: "已开启") : String(localized: "diag.limited", defaultValue: "受限"),
                            tone: bgRefresh == .available ? palette.ok : palette.attn,
                            palette: palette
                        )
                        DuomuDivider()
                        statusRow(
                            title: String(localized: "diag.apns", defaultValue: "APNs 远程推送登记"),
                            detail: apns.detail,
                            pill: apns.pill,
                            tone: apns.tone,
                            palette: palette
                        )
                        DuomuDivider()
                        statusRow(
                            title: String(localized: "diag.push_to_start", defaultValue: "远程启岛 Token（iOS 17.2+）"),
                            detail: push.detail,
                            pill: push.pill,
                            tone: push.tone,
                            palette: palette
                        )
                        DuomuDivider()
                        statusRow(
                            title: String(localized: "diag.hub", defaultValue: "Hub 连通性"),
                            detail: appState.currentOrigin ?? "—",
                            pill: appState.syncStatus == .synced ? String(localized: "diag.online", defaultValue: "在线") : String(localized: "home.sync.offline", defaultValue: "离线"),
                            tone: appState.syncStatus == .synced ? palette.ok : palette.attn,
                            palette: palette
                        )
                    }
                }

                if let lastTestMessage {
                    Text(lastTestMessage)
                        .font(.footnote)
                        .foregroundStyle(palette.fg2)
                        .padding(.horizontal, 4)
                }

                VStack(spacing: 10) {
                    if !notifReady {
                        Button {
                            Task {
                                if appState.notificationAuthStatus == .notDetermined {
                                    await appState.requestNotificationPermission()
                                } else if let url = URL(string: UIApplication.openSettingsURLString) {
                                    openURL(url)
                                }
                            }
                        } label: {
                            Text(String(localized: "diag.btn.enable_notif", defaultValue: "开启系统通知权限"))
                                .font(.body.weight(.semibold))
                                .foregroundStyle(palette.onAccent)
                                .frame(maxWidth: .infinity)
                                .frame(height: 44)
                                .background(palette.accent, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                        }
                        .buttonStyle(.plain)
                    }

                    Button {
                        isTestingPush = true
                        lastTestMessage = nil
                        Task {
                            defer { isTestingPush = false }
                            await appState.syncAPNsTokens(force: true)
                            let res = await appState.sendTestPush()
                            lastTestMessage = res.detail
                        }
                    } label: {
                        HStack(spacing: 8) {
                            if isTestingPush { ProgressView() }
                            Text(String(localized: "diag.btn.test_push", defaultValue: "发送 APNs 测试推送"))
                                .font(.subheadline.weight(.semibold))
                        }
                        .foregroundStyle(palette.fg)
                        .frame(maxWidth: .infinity)
                        .frame(height: 42)
                        .background(palette.bg, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                        .overlay(RoundedRectangle(cornerRadius: 10, style: .continuous).stroke(palette.line2, lineWidth: 1))
                    }
                    .buttonStyle(.plain)
                    .disabled(isTestingPush)

                    Button {
                        if let url = URL(string: UIApplication.openSettingsURLString) {
                            openURL(url)
                        }
                    } label: {
                        Text(String(localized: "diag.btn.system_settings", defaultValue: "打开 iOS 系统应用设置"))
                            .font(.subheadline)
                            .foregroundStyle(palette.info)
                            .frame(maxWidth: .infinity)
                            .frame(height: 40)
                    }
                    .buttonStyle(.plain)
                }
            }
            .padding(16)
        }
        .background(palette.bg2.ignoresSafeArea())
        .navigationTitle(String(localized: "diag.title", defaultValue: "运行自检"))
        .navigationBarTitleDisplayMode(.inline)
        .task {
            await appState.refreshNotificationPermissions()
            appState.liveActivityManager.refreshAuthorizationStatus()
        }
    }

    private func pushPresentation(_ palette: DuomuPalette) -> (detail: String, pill: String, tone: Color) {
        guard appState.apnsSyncManager.pushToStartTokenHex != nil else {
            let detail = String(localized: "diag.token.pending", defaultValue: "等待系统签发或仅真机支持")
            return (detail, String(localized: "diag.waiting", defaultValue: "待获取"), palette.fg3)
        }

        switch appState.apnsSyncManager.status {
        case .registered:
            let detail = String(localized: "diag.token.acquired", defaultValue: "已获取并同步至 Hub")
            return (detail, String(localized: "diag.ready", defaultValue: "已同步"), palette.ok)
        case .unsupportedOnHub:
            let detail = String(localized: "diag.token.waiting_hub_apns", defaultValue: "本机已获取，待 Hub 开启 APNs 后自动同步")
            return (detail, String(localized: "diag.token.standby", defaultValue: "待 Hub 开启"), palette.info)
        case .failed:
            let detail = String(localized: "diag.token.retry_pending", defaultValue: "本机已获取，将在网络恢复或回前台时自动重试同步")
            return (detail, String(localized: "diag.token.retrying", defaultValue: "待重试"), palette.attn)
        case .idle, .registering:
            let detail = String(localized: "diag.token.syncing", defaultValue: "本机已获取，正在同步至 Hub")
            return (detail, String(localized: "diag.token.local_ready", defaultValue: "已获取"), palette.info)
        }
    }

    private func apnsPresentation(_ palette: DuomuPalette) -> (detail: String, pill: String, tone: Color) {
        if appState.isDemoMode {
            let detail = String(localized: "diag.apns.demo", defaultValue: "演示模式模拟通过；配对真实 Hub 后自动注册 APNs")
            return (detail, String(localized: "settings.hub.demo", defaultValue: "演示"), palette.info)
        }

        switch appState.apnsSyncManager.status {
        case .idle:
            let detail = String(localized: "diag.apns.idle", defaultValue: "尚未收到 APNs 设备令牌（真机开启推送后自动登记）")
            return (detail, String(localized: "diag.waiting", defaultValue: "待登记"), palette.fg3)
        case .registering:
            let detail = String(localized: "diag.apns.registering", defaultValue: "正在向 Hub 登记设备与灵动岛令牌…")
            return (detail, String(localized: "home.sync.syncing", defaultValue: "同步中"), palette.info)
        case .registered(let date):
            let detail = String(format: String(localized: "diag.apns.registered", defaultValue: "已同步至 Hub（%@）"), RelativeTimeFormatter.format(date))
            return (detail, String(localized: "diag.ready", defaultValue: "已登记"), palette.ok)
        case .unsupportedOnHub:
            let detail = String(localized: "diag.apns.unsupported", defaultValue: "当前 Hub 尚未开启 APNs 接口，已自动使用前台 SSE + 后台刷新")
            return (detail, String(localized: "diag.fallback", defaultValue: "SSE 兜底"), palette.info)
        case .failed(let msg):
            return (msg, String(localized: "diag.failed", defaultValue: "异常"), palette.danger)
        }
    }

    private func statusRow(
        title: String,
        detail: String,
        pill: String,
        tone: Color,
        palette: DuomuPalette
    ) -> some View {
        HStack(spacing: 10) {
            VStack(alignment: .leading, spacing: 3) {
                Text(title)
                    .font(.subheadline.weight(.medium))
                    .foregroundStyle(palette.fg)
                Text(detail)
                    .font(.caption)
                    .foregroundStyle(palette.fg3)
            }
            Spacer()
            StatusPill(label: pill, tone: tone)
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 11)
    }
}
