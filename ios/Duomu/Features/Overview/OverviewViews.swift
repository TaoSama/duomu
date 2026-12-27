import SwiftUI
import DuomuCore

struct InboxPreviewView: View {
    @EnvironmentObject private var appState: AppState
    @Environment(\.colorScheme) private var colorScheme

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        let items = appState.dashboard.inbox

        overviewPanel(
            items: items,
            emptyText: String(localized: "overview.inbox.empty", defaultValue: "收件箱暂无会话"),
            title: String(localized: "home.summary.inbox", defaultValue: "收件箱"),
            footerText: String(localized: "overview.inbox.open_web", defaultValue: "在网页端打开完整收件箱"),
            palette: palette,
            openFooter: { appState.openWebRoute(DuomuRoutes.inbox) }
        ) { item in
            Button {
                let route = DuomuRoutes.inbox(channel: item.channel, convId: item.chat) ?? DuomuRoutes.inbox
                appState.openWebRoute(route)
            } label: {
                HStack(spacing: 10) {
                    VStack(alignment: .leading, spacing: 3) {
                        HStack(spacing: 6) {
                            if item.pinned {
                                Image(systemName: "pin.fill")
                                    .font(.caption2)
                                    .foregroundStyle(palette.info)
                            }
                            Text(item.name)
                                .font(.subheadline.weight(item.unread > 0 ? .semibold : .regular))
                                .foregroundStyle(palette.fg)
                                .lineLimit(1)
                            Spacer()
                            if let at = item.at {
                                Text(RelativeTimeFormatter.format(at))
                                    .font(.caption2)
                                    .foregroundStyle(palette.fg3)
                            }
                        }
                        HStack(spacing: 6) {
                            if item.atMe && item.unread > 0 {
                                Text(String(localized: "overview.inbox.at_me", defaultValue: "[有人@我]"))
                                    .font(.caption.weight(.semibold))
                                    .foregroundStyle(palette.attn)
                            }
                            Text(item.preview)
                                .font(.caption)
                                .foregroundStyle(item.unread > 0 ? palette.fg2 : palette.fg3)
                                .lineLimit(1)
                            Spacer()
                            if item.unread > 0 {
                                Text(item.unread > 99 ? "99+" : "\(item.unread)")
                                    .font(.caption2.weight(.bold))
                                    .monospacedDigit()
                                    .foregroundStyle(.white)
                                    .padding(.horizontal, 6)
                                    .padding(.vertical, 2)
                                    .background(item.muted ? palette.fg4 : palette.info, in: Capsule())
                            }
                        }
                    }
                    disclosureIndicator(palette, font: .caption2)
                }
                .padding(.horizontal, 14)
                .padding(.vertical, 11)
            }
            .buttonStyle(.plain)
        }
    }
}

@MainActor
private func overviewPanel<Item: Identifiable, Row: View>(
    items: [Item],
    emptyText: String,
    title: String,
    footerText: String,
    palette: DuomuPalette,
    openFooter: @escaping () -> Void,
    @ViewBuilder row: @escaping (Item) -> Row
) -> some View {
    ScrollView {
        VStack(spacing: 12) {
            DuomuCard {
                VStack(spacing: 0) {
                    if items.isEmpty {
                        Text(emptyText)
                            .font(.footnote)
                            .foregroundStyle(palette.fg3)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(14)
                    } else {
                        ForEach(Array(items.enumerated()), id: \.element.id) { index, item in
                            if index > 0 { DuomuDivider() }
                            row(item)
                        }
                    }
                }
            }

            Button(action: openFooter) {
                Label(footerText, systemImage: "safari")
                    .font(.subheadline.weight(.semibold))
                    .foregroundStyle(palette.info)
                    .frame(maxWidth: .infinity)
                    .frame(height: 42)
                    .background(palette.info.opacity(0.10), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
            }
            .buttonStyle(.plain)
        }
        .padding(16)
    }
    .background(palette.bg2.ignoresSafeArea())
    .navigationTitle(title)
    .navigationBarTitleDisplayMode(.inline)
}

struct MachinesView: View {
    @EnvironmentObject private var appState: AppState
    @Environment(\.colorScheme) private var colorScheme

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        let nodes = appState.dashboard.nodes

        overviewPanel(
            items: nodes,
            emptyText: String(localized: "overview.machines.empty", defaultValue: "暂未发现已接入的电脑节点"),
            title: String(localized: "home.summary.computers", defaultValue: "电脑"),
            footerText: String(localized: "overview.machines.open_web", defaultValue: "在网页端管理电脑与设备"),
            palette: palette,
            openFooter: { appState.openWebRoute(DuomuRoutes.devices) }
        ) { node in
            HStack(spacing: 10) {
                Circle()
                    .fill(node.online ? palette.ok : palette.fg4)
                    .frame(width: 8, height: 8)
                VStack(alignment: .leading, spacing: 2) {
                    HStack(spacing: 6) {
                        Text(node.name)
                            .font(.subheadline.weight(.medium))
                            .foregroundStyle(palette.fg)
                        if node.local {
                            Text("Hub")
                                .font(.caption2.weight(.semibold))
                                .foregroundStyle(palette.fg3)
                                .padding(.horizontal, 5)
                                .padding(.vertical, 1)
                                .background(palette.bg3, in: Capsule())
                        }
                    }
                    let meta = [node.os, node.version.isEmpty ? nil : "v\(node.version)"]
                        .compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ")
                    if !meta.isEmpty {
                        Text(meta)
                            .font(.caption)
                            .foregroundStyle(palette.fg3)
                    }
                }
                Spacer()
                StatusPill(
                    label: node.online
                        ? String(format: String(localized: "overview.machines.sessions", defaultValue: "%d 会话"), node.sessions)
                        : String(localized: "home.sync.offline", defaultValue: "离线"),
                    tone: node.online ? palette.ok : palette.fg3
                )
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 11)
        }
    }
}

struct TimersView: View {
    @EnvironmentObject private var appState: AppState
    @Environment(\.colorScheme) private var colorScheme

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        let timers = appState.dashboard.timers

        overviewPanel(
            items: timers,
            emptyText: String(localized: "overview.timers.empty", defaultValue: "暂无定时任务"),
            title: String(localized: "home.summary.timers", defaultValue: "定时"),
            footerText: String(localized: "overview.timers.open_web", defaultValue: "在网页端编辑定时任务"),
            palette: palette,
            openFooter: { appState.openWebRoute(DuomuRoutes.timers) }
        ) { timer in
            HStack(spacing: 10) {
                VStack(alignment: .leading, spacing: 3) {
                    Text(timer.text.isEmpty ? timer.id : timer.text)
                        .font(.subheadline.weight(.medium))
                        .foregroundStyle(timer.enabled ? palette.fg : palette.fg3)
                        .lineLimit(2)
                    HStack(spacing: 8) {
                        if !timer.spec.isEmpty {
                            Text(timer.spec)
                                .font(.system(.caption2, design: .monospaced))
                                .foregroundStyle(palette.fg3)
                        }
                        if let nextRun = timer.nextRun, timer.enabled {
                            Text(nextRun, style: .relative)
                                .font(.caption2)
                                .foregroundStyle(palette.info)
                        }
                    }
                }
                Spacer()
                StatusPill(
                    label: timer.enabled
                        ? String(localized: "common.enabled", defaultValue: "开启")
                        : String(localized: "common.paused", defaultValue: "暂停"),
                    tone: timer.enabled ? palette.ok : palette.fg3
                )
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 11)
        }
    }
}
