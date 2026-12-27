import SwiftUI
import DuomuCore

struct SessionDetailView: View {
    @EnvironmentObject private var appState: AppState
    @Environment(\.colorScheme) private var colorScheme
    let pane: BlockedPane

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        ScrollView {
            VStack(alignment: .leading, spacing: 14) {
                DuomuCard {
                    VStack(alignment: .leading, spacing: 10) {
                        HStack {
                            StatusPill(
                                label: String(localized: "session.status.waiting", defaultValue: "待你回复"),
                                tone: palette.attn
                            )
                            Spacer()
                            if let at = pane.at {
                                Text(RelativeTimeFormatter.format(at))
                                    .font(.caption)
                                    .foregroundStyle(palette.fg3)
                            }
                        }

                        Text(pane.displayTitle.isEmpty ? pane.id : pane.displayTitle)
                            .font(.headline)
                            .foregroundStyle(palette.fg)

                        if !pane.summary.isEmpty {
                            Text(pane.summary)
                                .font(.body)
                                .foregroundStyle(palette.fg2)
                        } else {
                            Text(String(localized: "session.summary.empty", defaultValue: "终端会话正在等待你的确认输入。"))
                                .font(.body)
                                .foregroundStyle(palette.fg3)
                        }

                        DuomuDivider()

                        VStack(alignment: .leading, spacing: 6) {
                            if !pane.machineName.isEmpty {
                                detailRow(
                                    label: String(localized: "session.field.machine", defaultValue: "所在电脑"),
                                    value: pane.machineName,
                                    palette: palette
                                )
                            }
                            detailRow(
                                label: String(localized: "session.field.pane_id", defaultValue: "会话标识"),
                                value: pane.id,
                                mono: true,
                                palette: palette
                            )
                            if !pane.taskTitle.isEmpty {
                                detailRow(
                                    label: String(localized: "session.field.task", defaultValue: "关联任务"),
                                    value: pane.taskTitle,
                                    palette: palette
                                )
                            }
                        }
                    }
                    .padding(16)
                }

                Button {
                    if let route = DuomuRoutes.paneDecision(pane.id) {
                        appState.openWebRoute(route)
                    }
                } label: {
                    HStack(spacing: 8) {
                        Image(systemName: "safari")
                        Text(String(localized: "session.open_terminal", defaultValue: "在网页终端中回复"))
                            .font(.body.weight(.semibold))
                    }
                    .foregroundStyle(palette.onAccent)
                    .frame(maxWidth: .infinity)
                    .frame(height: 46)
                    .background(palette.accent, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                }
                .buttonStyle(.plain)
            }
            .padding(16)
        }
        .background(palette.bg2.ignoresSafeArea())
        .navigationTitle(String(localized: "session.detail.title", defaultValue: "会话确认"))
        .navigationBarTitleDisplayMode(.inline)
    }

}

@MainActor
func detailRow(label: String, value: String, mono: Bool = false, palette: DuomuPalette) -> some View {
    HStack {
        Text(label)
            .font(.caption)
            .foregroundStyle(palette.fg3)
        Spacer()
        Text(value)
            .font(mono ? .system(.caption, design: .monospaced) : .caption.weight(.medium))
            .foregroundStyle(palette.fg)
            .lineLimit(1)
    }
}
