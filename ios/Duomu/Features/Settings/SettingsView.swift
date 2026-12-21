import SwiftUI
import UIKit
import DuomuCore

struct SettingsView: View {
    @EnvironmentObject private var appState: AppState
    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.openURL) private var openURL

    @State private var showUnpairConfirm = false
    @State private var showDiagnostics = false

    private var appVersionText: String {
        let short = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "1.0.0"
        let build = Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String ?? "1"
        return "v\(short) (\(build))"
    }

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        ScrollView {
            VStack(alignment: .leading, spacing: 14) {
                sectionLabel(String(localized: "settings.section.notifications", defaultValue: "通知与灵动岛"), palette: palette)
                DuomuCard {
                    VStack(spacing: 0) {
                        toggleRow(
                            title: String(localized: "settings.apns.title", defaultValue: "APNs 远程提醒推送"),
                            subtitle: String(localized: "settings.apns.desc", defaultValue: "后台与锁屏接收待确认与异常通知提醒（独立于灵动岛开关）"),
                            isOn: Binding(
                                get: { appState.preferences.remotePushEnabled },
                                set: { enabled in
                                    appState.preferences.remotePushEnabled = enabled
                                    Task {
                                        if enabled {
                                            await appState.requestNotificationPermission()
                                        }
                                        await appState.syncAPNsTokens(force: true)
                                    }
                                }
                            ),
                            palette: palette
                        )
                        DuomuDivider()
                        toggleRow(
                            title: String(localized: "settings.live.title", defaultValue: "灵动岛与锁屏实况"),
                            subtitle: String(localized: "settings.live.desc", defaultValue: "控制本机与远程推送灵动岛（7 分钟鲜度保障，关闭后同步通知 Hub 停止启岛）"),
                            isOn: Binding(
                                get: { appState.preferences.liveActivityEnabled },
                                set: { enabled in
                                    appState.preferences.liveActivityEnabled = enabled
                                    Task {
                                        await appState.refreshLiveActivityAndWidgets(allowStartingNew: true)
                                        await appState.syncAPNsTokens(force: true)
                                    }
                                }
                            ),
                            palette: palette
                        )
                        DuomuDivider()
                        toggleRow(
                            title: String(localized: "settings.privacy_lockscreen.title", defaultValue: "锁屏隐藏敏感正文"),
                            subtitle: String(localized: "settings.privacy_lockscreen.desc", defaultValue: "锁屏仅显示四类计数，解锁后可见任务标题与摘要"),
                            isOn: Binding(
                                get: { appState.preferences.lockscreenPrivacyEnabled },
                                set: { enabled in
                                    Task {
                                        await appState.setLockscreenPrivacyEnabled(enabled)
                                    }
                                }
                            ),
                            palette: palette
                        )
                        DuomuDivider()
                        toggleRow(
                            title: String(localized: "settings.live_running.title", defaultValue: "显示进行中任务"),
                            subtitle: String(localized: "settings.live_running.desc", defaultValue: "无待确认事项时在灵动岛展示活跃工作流与任务进度"),
                            isOn: Binding(
                                get: { appState.preferences.liveRunningEnabled },
                                set: { enabled in
                                    appState.preferences.liveRunningEnabled = enabled
                                    Task {
                                        await appState.refreshLiveActivityAndWidgets(allowStartingNew: true)
                                        await appState.syncAPNsTokens(force: true)
                                    }
                                }
                            ),
                            disabled: !appState.preferences.liveActivityEnabled,
                            palette: palette
                        )
                    }
                }

                sectionLabel(String(localized: "settings.section.appearance", defaultValue: "外观与语言"), palette: palette)
                DuomuCard {
                    VStack(spacing: 0) {
                        HStack {
                            Text(String(localized: "settings.theme.title", defaultValue: "主题外观"))
                                .font(.subheadline)
                                .foregroundStyle(palette.fg)
                            Spacer()
                            Picker("", selection: $appState.preferences.themeMode) {
                                Text(String(localized: "settings.theme.system", defaultValue: "系统")).tag(AppThemeMode.system)
                                Text(String(localized: "settings.theme.light", defaultValue: "浅色")).tag(AppThemeMode.light)
                                Text(String(localized: "settings.theme.dark", defaultValue: "深色")).tag(AppThemeMode.dark)
                            }
                            .pickerStyle(.segmented)
                            .frame(width: 170)
                        }
                        .padding(.horizontal, 14)
                        .padding(.vertical, 10)

                        DuomuDivider()

                        Button {
                            if let url = URL(string: UIApplication.openSettingsURLString) {
                                openURL(url)
                            }
                        } label: {
                            HStack {
                                Text(String(localized: "settings.language.title", defaultValue: "界面语言"))
                                    .font(.subheadline)
                                    .foregroundStyle(palette.fg)
                                Spacer()
                                Text(Locale.current.identifier.hasPrefix("zh") ? "简体中文 / EN" : "English / 中文")
                                    .font(.caption)
                                    .foregroundStyle(palette.fg3)
                                Image(systemName: "chevron.right")
                                    .font(.caption2)
                                    .foregroundStyle(palette.fg4)
                            }
                            .padding(.horizontal, 14)
                            .padding(.vertical, 12)
                        }
                        .buttonStyle(.plain)
                    }
                }

                sectionLabel(String(localized: "settings.section.connection", defaultValue: "配对连接与运行自检"), palette: palette)
                DuomuCard {
                    VStack(spacing: 0) {
                        HStack(spacing: 10) {
                            VStack(alignment: .leading, spacing: 3) {
                                Text(String(localized: "settings.hub.current", defaultValue: "当前 Hub"))
                                    .font(.subheadline.weight(.medium))
                                    .foregroundStyle(palette.fg)
                                Text("\(appState.currentOrigin ?? "—") · \(appState.currentDeviceName)")
                                    .font(.system(.caption, design: .monospaced))
                                    .foregroundStyle(palette.fg3)
                                    .lineLimit(1)
                            }
                            Spacer()
                            StatusPill(
                                label: appState.isDemoMode
                                    ? String(localized: "settings.hub.demo", defaultValue: "演示模式")
                                    : (appState.syncStatus == .synced
                                       ? String(localized: "settings.hub.connected", defaultValue: "已连接")
                                       : String(localized: "home.sync.offline", defaultValue: "离线")),
                                tone: appState.isDemoMode ? palette.attn : (appState.syncStatus == .synced ? palette.ok : palette.attn)
                            )
                        }
                        .padding(.horizontal, 14)
                        .padding(.vertical, 12)

                        DuomuDivider()

                        Button {
                            showDiagnostics = true
                        } label: {
                            HStack {
                                VStack(alignment: .leading, spacing: 2) {
                                    Text(String(localized: "settings.diagnostics.title", defaultValue: "iOS 运行自检与测试推送"))
                                        .font(.subheadline)
                                        .foregroundStyle(palette.fg)
                                    Text(String(localized: "settings.diagnostics.desc", defaultValue: "核对通知授权、灵动岛、后台刷新与 APNs Token 状态"))
                                        .font(.caption)
                                        .foregroundStyle(palette.fg3)
                                }
                                Spacer()
                                Image(systemName: "chevron.right")
                                    .font(.caption2)
                                    .foregroundStyle(palette.fg4)
                            }
                            .padding(.horizontal, 14)
                            .padding(.vertical, 11)
                        }
                        .buttonStyle(.plain)

                        DuomuDivider()

                        if appState.isDemoMode {
                            Button {
                                Task { await appState.exitDemoMode() }
                            } label: {
                                HStack {
                                    Text(String(localized: "settings.demo.exit", defaultValue: "退出演示模式并配对真实 Hub"))
                                        .font(.subheadline.weight(.medium))
                                        .foregroundStyle(palette.info)
                                    Spacer()
                                    Image(systemName: "chevron.right")
                                        .font(.caption2)
                                        .foregroundStyle(palette.fg4)
                                }
                                .padding(.horizontal, 14)
                                .padding(.vertical, 12)
                            }
                            .buttonStyle(.plain)
                        } else {
                            Button {
                                showUnpairConfirm = true
                            } label: {
                                HStack {
                                    Text(String(localized: "settings.unpair.action", defaultValue: "解除配对 / 切换 Hub"))
                                        .font(.subheadline.weight(.medium))
                                        .foregroundStyle(palette.danger)
                                    Spacer()
                                    Image(systemName: "chevron.right")
                                        .font(.caption2)
                                        .foregroundStyle(palette.fg4)
                                }
                                .padding(.horizontal, 14)
                                .padding(.vertical, 12)
                            }
                            .buttonStyle(.plain)
                        }
                    }
                }

                sectionLabel(String(localized: "settings.section.widgets", defaultValue: "桌面与锁屏小组件"), palette: palette)
                DuomuCard {
                    VStack(alignment: .leading, spacing: 6) {
                        Text(String(localized: "settings.widgets.title", defaultValue: "待答信箱小组件"))
                            .font(.subheadline.weight(.medium))
                            .foregroundStyle(palette.fg)
                        Text(String(
                            localized: "settings.widgets.guide",
                            defaultValue: "在主屏幕或锁屏长按空白处，点击左上角「+」搜索 Duomu，即可添加小号、中号、大号或锁屏小组件，支持原地点击「已看」与筛选配置。"
                        ))
                        .font(.caption)
                        .foregroundStyle(palette.fg3)
                    }
                    .padding(14)
                }

                sectionLabel(String(localized: "settings.section.about", defaultValue: "关于 Duomu"), palette: palette)
                DuomuCard {
                    VStack(spacing: 0) {
                        HStack {
                            Text(String(localized: "settings.about.version", defaultValue: "版本"))
                                .font(.subheadline)
                                .foregroundStyle(palette.fg)
                            Spacer()
                            Text(appVersionText)
                                .font(.system(.caption, design: .monospaced))
                                .foregroundStyle(palette.fg3)
                        }
                        .padding(.horizontal, 14)
                        .padding(.vertical, 12)

                        DuomuDivider()

                        Button {
                            if let url = URL(string: "itms-apps://apps.apple.com") {
                                openURL(url)
                            }
                        } label: {
                            HStack {
                                Text(String(localized: "settings.about.check_update", defaultValue: "前往 App Store 查看更新"))
                                    .font(.subheadline)
                                    .foregroundStyle(palette.fg)
                                Spacer()
                                Image(systemName: "arrow.up.right")
                                    .font(.caption2)
                                    .foregroundStyle(palette.fg4)
                            }
                            .padding(.horizontal, 14)
                            .padding(.vertical, 12)
                        }
                        .buttonStyle(.plain)

                        DuomuDivider()

                        Button {
                            if let url = URL(string: "https://duomu.taoai.site/privacy/") {
                                appState.activeWebURL = url
                            }
                        } label: {
                            HStack {
                                Text(String(localized: "settings.about.privacy", defaultValue: "隐私政策"))
                                    .font(.subheadline)
                                    .foregroundStyle(palette.fg)
                                Spacer()
                                Image(systemName: "chevron.right")
                                    .font(.caption2)
                                    .foregroundStyle(palette.fg4)
                            }
                            .padding(.horizontal, 14)
                            .padding(.vertical, 12)
                        }
                        .buttonStyle(.plain)

                        DuomuDivider()

                        Button {
                            if let url = URL(string: "https://duomu.taoai.site/support/") {
                                appState.activeWebURL = url
                            }
                        } label: {
                            HStack {
                                Text(String(localized: "settings.about.support", defaultValue: "技术支持与使用指引"))
                                    .font(.subheadline)
                                    .foregroundStyle(palette.fg)
                                Spacer()
                                Image(systemName: "chevron.right")
                                    .font(.caption2)
                                    .foregroundStyle(palette.fg4)
                            }
                            .padding(.horizontal, 14)
                            .padding(.vertical, 12)
                        }
                        .buttonStyle(.plain)
                    }
                }
            }
            .padding(16)
        }
        .background(palette.bg2.ignoresSafeArea())
        .navigationTitle(String(localized: "settings.title", defaultValue: "设置"))
        .navigationBarTitleDisplayMode(.inline)
        .navigationDestination(isPresented: $showDiagnostics) {
            DiagnosticsView()
        }
        .onAppear {
            if appState.openSettingsAtDiagnostics {
                appState.openSettingsAtDiagnostics = false
                showDiagnostics = true
            }
        }
        .alert(
            String(localized: "settings.unpair.confirm.title", defaultValue: "确定解除当前 Hub 配对？"),
            isPresented: $showUnpairConfirm
        ) {
            Button(String(localized: "common.cancel", defaultValue: "取消"), role: .cancel) {}
            Button(String(localized: "settings.unpair.confirm.button", defaultValue: "解除配对"), role: .destructive) {
                Task { await appState.unpair() }
            }
        } message: {
            Text(String(
                localized: "settings.unpair.confirm.message",
                defaultValue: "将注销本机 APNs 登记、通知 Hub 撤销设备令牌、清除 Keychain 凭证并关闭当前灵动岛，随后可重新配对任意 Hub。"
            ))
        }
    }

    private func sectionLabel(_ text: String, palette: DuomuPalette) -> some View {
        Text(text)
            .font(.caption.weight(.semibold))
            .foregroundStyle(palette.fg3)
            .padding(.horizontal, 4)
            .padding(.top, 2)
    }

    private func toggleRow(
        title: String,
        subtitle: String,
        isOn: Binding<Bool>,
        disabled: Bool = false,
        palette: DuomuPalette
    ) -> some View {
        HStack(spacing: 12) {
            VStack(alignment: .leading, spacing: 2) {
                Text(title)
                    .font(.subheadline)
                    .foregroundStyle(palette.fg)
                Text(subtitle)
                    .font(.caption)
                    .foregroundStyle(palette.fg3)
            }
            Spacer()
            Toggle("", isOn: isOn)
                .labelsHidden()
                .disabled(disabled)
        }
        .opacity(disabled ? 0.55 : 1.0)
        .padding(.horizontal, 14)
        .padding(.vertical, 10)
    }
}
