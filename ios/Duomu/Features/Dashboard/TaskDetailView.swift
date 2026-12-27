import SwiftUI
import DuomuCore

struct TaskDetailView: View {
    @EnvironmentObject private var appState: AppState
    @Environment(\.colorScheme) private var colorScheme
    let task: TaskItem

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        ScrollView {
            VStack(alignment: .leading, spacing: 14) {
                DuomuCard {
                    VStack(alignment: .leading, spacing: 10) {
                        HStack {
                            Text(task.title)
                                .font(.headline)
                                .foregroundStyle(palette.fg)
                            Spacer()
                            StatusPill(label: task.status.uppercased(), tone: toneForStatus(task.status, palette: palette))
                        }

                        if !task.goal.isEmpty {
                            VStack(alignment: .leading, spacing: 3) {
                                Text(String(localized: "task.detail.goal", defaultValue: "目标"))
                                    .font(.caption.weight(.semibold))
                                    .foregroundStyle(palette.fg3)
                                Text(task.goal)
                                    .font(.subheadline)
                                    .foregroundStyle(palette.fg2)
                            }
                        }

                        if !task.next.isEmpty || !task.summary.isEmpty {
                            VStack(alignment: .leading, spacing: 3) {
                                Text(String(localized: "task.detail.next", defaultValue: "当前进展 / 下一步"))
                                    .font(.caption.weight(.semibold))
                                    .foregroundStyle(palette.fg3)
                                Text(task.next.isEmpty ? task.summary : task.next)
                                    .font(.subheadline)
                                    .foregroundStyle(palette.fg2)
                            }
                        }

                        DuomuDivider()

                        VStack(spacing: 6) {
                            if !task.worker.isEmpty {
                                detailRow(label: String(localized: "task.detail.worker", defaultValue: "执行 Worker"), value: task.worker, mono: true, palette: palette)
                            }
                            detailRow(label: String(localized: "task.detail.path", defaultValue: "任务文件"), value: task.path, mono: true, palette: palette)
                            if let updatedAt = task.updatedAt {
                                detailRow(label: String(localized: "task.detail.updated", defaultValue: "最近更新"), value: RelativeTimeFormatter.format(updatedAt), palette: palette)
                            }
                        }
                    }
                    .padding(16)
                }

                if let delivery = task.delivery, !delivery.summary.isEmpty || !delivery.artifacts.isEmpty {
                    DuomuCard {
                        VStack(alignment: .leading, spacing: 10) {
                            HStack {
                                Label(String(localized: "task.detail.delivery", defaultValue: "交付产物"), systemImage: "shippingbox")
                                    .font(.subheadline.weight(.semibold))
                                    .foregroundStyle(palette.fg)
                                Spacer()
                                if !delivery.status.isEmpty {
                                    StatusPill(label: delivery.status, tone: palette.info)
                                }
                            }

                            if let pull = delivery.pull {
                                VStack(alignment: .leading, spacing: 4) {
                                    Text("PR #\(pull.number) · \(pull.title)")
                                        .font(.subheadline.weight(.medium))
                                        .foregroundStyle(palette.fg)
                                    if !pull.headRef.isEmpty {
                                        Text("\(pull.headRef) → \(pull.base) · +\(pull.additions) -\(pull.deletions)")
                                            .font(.system(.caption, design: .monospaced))
                                            .foregroundStyle(palette.fg3)
                                    }
                                }
                            } else if let branch = delivery.branch, !branch.name.isEmpty {
                                Text("\(branch.name) (\(branch.sha.prefix(7)))")
                                    .font(.system(.caption, design: .monospaced))
                                    .foregroundStyle(palette.fg2)
                            }

                            if !delivery.artifacts.isEmpty {
                                DuomuDivider()
                                ForEach(delivery.artifacts) { artifact in
                                    HStack {
                                        Image(systemName: "doc.text")
                                            .font(.caption)
                                            .foregroundStyle(palette.fg3)
                                        Text(artifact.name.isEmpty ? artifact.path : artifact.name)
                                            .font(.footnote)
                                            .foregroundStyle(palette.fg)
                                            .lineLimit(1)
                                        Spacer()
                                        if !artifact.version.isEmpty {
                                            Text(artifact.version)
                                                .font(.caption2)
                                                .foregroundStyle(palette.fg3)
                                        }
                                    }
                                }
                            }
                        }
                        .padding(16)
                    }
                }

                VStack(spacing: 10) {
                    if let deliveryRoute = DuomuRoutes.deliveryFor(task) {
                        Button {
                            appState.openWebRoute(deliveryRoute)
                        } label: {
                            HStack(spacing: 8) {
                                Image(systemName: "shippingbox")
                                Text(String(localized: "task.detail.open_delivery", defaultValue: "在网页端查看交付详情"))
                                    .font(.body.weight(.semibold))
                            }
                            .foregroundStyle(palette.onAccent)
                            .frame(maxWidth: .infinity)
                            .frame(height: 44)
                            .background(palette.accent, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                        }
                        .buttonStyle(.plain)
                    }

                    if let taskRoute = DuomuRoutes.task(task.path) {
                        Button {
                            appState.openWebRoute(taskRoute)
                        } label: {
                            HStack(spacing: 8) {
                                Image(systemName: "safari")
                                Text(String(localized: "task.detail.open_web", defaultValue: "在网页端打开任务记录"))
                                    .font(.subheadline.weight(.semibold))
                            }
                            .foregroundStyle(palette.fg)
                            .frame(maxWidth: .infinity)
                            .frame(height: 42)
                            .background(palette.bg, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                            .overlay(RoundedRectangle(cornerRadius: 10, style: .continuous).stroke(palette.line2, lineWidth: 1))
                        }
                        .buttonStyle(.plain)
                    }
                }
            }
            .padding(16)
        }
        .background(palette.bg2.ignoresSafeArea())
        .navigationTitle(String(localized: "task.detail.title", defaultValue: "任务详情"))
        .navigationBarTitleDisplayMode(.inline)
    }

    private func toneForStatus(_ status: String, palette: DuomuPalette) -> Color {
        switch status {
        case "work": return palette.info
        case "wait", "stalled": return palette.attn
        case "offline": return palette.danger
        case "ship": return palette.ok
        default: return palette.fg3
        }
    }
}
