import SwiftUI
import DuomuCore

struct DecisionCardRow: View {
    @Environment(\.colorScheme) private var colorScheme
    let item: PendingDecision
    let phase: DecisionPhase?
    let now: Date
    let isHighlighted: Bool
    let isCancellingAutoPick: Bool
    let onOpenDetail: () -> Void
    let onAcknowledge: () -> Void
    let onChoose: (String) -> Void
    let onWriteReply: () -> Void
    let onDelegate: () -> Void
    let onCancelAutoPick: () -> Void

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        let title = ChoiceLabels.decisionHeadline(summary: item.summary, taskTitle: item.taskTitle, task: item.task)
        let displayTitle = title.isEmpty ? String(localized: "decision.source.confirm", defaultValue: "待你确认") : title
        let summary = ChoiceLabels.cleanDecisionSummary(item.summary)
        let sourceLabel = item.canAcknowledge
            ? String(localized: "decision.source.check", defaultValue: "待你查看")
            : String(localized: "decision.source.confirm", defaultValue: "待你确认")
        let options = item.nativeChoices
        let phaseLabel: String? = switch phase {
        case .checking: String(localized: "decision.phase.checking", defaultValue: "核对中…")
        case .submitting: String(localized: "decision.phase.submitting", defaultValue: "提交中…")
        case nil: nil
        }

        VStack(alignment: .leading, spacing: 8) {
            HStack {
                Text(sourceLabel)
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(palette.attn)
                Spacer()
                if let at = item.at {
                    Text(RelativeTimeFormatter.format(at, relativeTo: now))
                        .font(.caption)
                        .monospacedDigit()
                        .foregroundStyle(palette.fg3)
                }
            }

            HStack(alignment: .center, spacing: 10) {
                Button(action: onOpenDetail) {
                    VStack(alignment: .leading, spacing: 3) {
                        Text(displayTitle)
                            .font(.subheadline.weight(.semibold))
                            .foregroundStyle(palette.fg)
                            .multilineTextAlignment(.leading)
                            .lineLimit(2)
                        if !summary.isEmpty && summary != displayTitle {
                            Text(summary)
                                .font(.footnote)
                                .foregroundStyle(palette.fg3)
                                .multilineTextAlignment(.leading)
                                .lineLimit(3)
                        }
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
                .buttonStyle(.plain)

                if item.canAcknowledge {
                    DuomuActionButton(
                        title: phaseLabel ?? String(localized: "decision.action.ack", defaultValue: "已看"),
                        primary: false,
                        enabled: phase == nil,
                        action: onAcknowledge
                    )
                } else {
                    Image(systemName: "chevron.right")
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(palette.fg4)
                }
            }

            if !options.isEmpty {
                if let phaseLabel {
                    DuomuActionButton(title: phaseLabel, enabled: false, action: {})
                } else {
                    let labels = ChoiceLabels.distinctChoiceLabels(
                        options,
                        ackFallback: String(localized: "decision.action.ack", defaultValue: "已看")
                    ) ?? options

                    FlowLayout(spacing: 8) {
                        ForEach(Array(options.enumerated()), id: \.offset) { idx, option in
                            DuomuActionButton(
                                title: idx < labels.count ? labels[idx] : option,
                                primary: idx == 0,
                                action: { onChoose(option) }
                            )
                        }
                    }

                    if item.canWriteReply || item.canDelegateToDuomu {
                        HStack(spacing: 10) {
                            if item.canWriteReply {
                                Button(action: onWriteReply) {
                                    HStack(spacing: 5) {
                                        Image(systemName: "square.and.pencil")
                                            .font(.caption)
                                        Text(String(localized: "decision.action.write", defaultValue: "自己写"))
                                            .font(.footnote.weight(.medium))
                                    }
                                    .foregroundStyle(palette.fg3)
                                    .padding(.horizontal, 10)
                                    .padding(.vertical, 6)
                                    .overlay(
                                        RoundedRectangle(cornerRadius: 8, style: .continuous)
                                            .strokeBorder(style: StrokeStyle(lineWidth: 1, dash: [4, 3]))
                                            .foregroundStyle(palette.line2)
                                    )
                                }
                                .buttonStyle(.plain)
                            }

                            if item.canDelegateToDuomu {
                                Button(action: onDelegate) {
                                    HStack(spacing: 5) {
                                        DuomuPawMark(
                                            mainColor: palette.fg3.opacity(0.85),
                                            accentColor: palette.brandAccent,
                                            size: 13
                                        )
                                        Text(String(localized: "decision.action.delegate", defaultValue: "交给 Duomu"))
                                            .font(.footnote)
                                            .foregroundStyle(palette.fg3)
                                    }
                                    .padding(.horizontal, 8)
                                    .padding(.vertical, 6)
                                }
                                .buttonStyle(.plain)
                            }
                        }
                    }
                }
            }

            if let autoPick = item.autoPick {
                AutoPickCountdownRow(
                    info: autoPick,
                    cancelling: isCancellingAutoPick,
                    actionInFlight: phase != nil,
                    onCancel: onCancelAutoPick
                )
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 11)
        .background(isHighlighted ? palette.attnSoft : Color.clear)
    }
}

struct AutoPickCountdownRow: View {
    @Environment(\.colorScheme) private var colorScheme
    let info: AutoPickInfo
    let cancelling: Bool
    let actionInFlight: Bool
    let onCancel: () -> Void

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        TimelineView(.periodic(from: Date(), by: 1)) { context in
            let remaining = AutoPickCountdown.remainingSeconds(deadline: info.deadline, now: context.date)
            HStack(spacing: 8) {
                Image(systemName: "clock")
                    .font(.caption2.weight(.semibold))
                    .foregroundStyle(palette.fg3)
                if remaining > 0 {
                    Text(String(
                        format: String(localized: "autopick.countdown.after", defaultValue: "%@ 后按推荐执行"),
                        AutoPickCountdown.format(seconds: remaining)
                    ))
                    .font(.caption.weight(.medium))
                    .monospacedDigit()
                    .foregroundStyle(palette.fg3)
                } else {
                    Text(String(
                        format: String(localized: "autopick.waiting_hub", defaultValue: "%@ · 等待 Hub 结算"),
                        AutoPickCountdown.format(seconds: 0)
                    ))
                    .font(.caption.weight(.medium))
                    .monospacedDigit()
                    .foregroundStyle(palette.attn)
                }
                Spacer(minLength: 4)
                if remaining > 0 {
                    Button(action: onCancel) {
                        HStack(spacing: 4) {
                            if cancelling {
                                ProgressView()
                                    .controlSize(.mini)
                            }
                            Text(cancelling
                                 ? String(localized: "autopick.cancel.in_progress", defaultValue: "取消中…")
                                 : String(localized: "autopick.cancel", defaultValue: "取消代选"))
                                .font(.caption.weight(.medium))
                        }
                        .foregroundStyle(palette.fg3)
                        .padding(.horizontal, 10)
                        .padding(.vertical, 7)
                        .overlay(
                            RoundedRectangle(cornerRadius: 8, style: .continuous)
                                .strokeBorder(style: StrokeStyle(lineWidth: 1, dash: [4, 3]))
                                .foregroundStyle(palette.line2)
                        )
                    }
                    .buttonStyle(.plain)
                    .disabled(cancelling || actionInFlight)
                    .accessibilityLabel(String(localized: "autopick.cancel.a11y", defaultValue: "取消推荐项倒计时代选，卡片继续等待手动选择"))
                }
            }
        }
        .padding(.top, 1)
    }
}
