import SwiftUI
import WidgetKit
import ActivityKit
import DuomuCore

struct DuomuLiveActivityWidget: Widget {
    var body: some WidgetConfiguration {
        ActivityConfiguration(for: DuomuActivityAttributes.self) { context in
            LockScreenLiveActivityView(
                state: context.state,
                hubOrigin: context.attributes.hubOrigin,
                deviceId: context.attributes.deviceId,
                isStale: context.isStale
            )
                .widgetURL(DuomuRoutes.deepLinkURL(route: context.isStale ? DuomuRoutes.home : context.state.route))
                .activityBackgroundTint(Color(red: 17.0 / 255.0, green: 19.0 / 255.0, blue: 23.0 / 255.0).opacity(0.92))
                .activitySystemActionForegroundColor(.white)
        } dynamicIsland: { context in
            let state = context.state
            let stale = context.isStale
            let tone = accentTone(for: state.kind, isStale: stale)

            return DynamicIsland {
                DynamicIslandExpandedRegion(.leading) {
                    HStack(spacing: 6) {
                        WidgetPawMark(
                            mainColor: stale ? .gray : .white,
                            accentColor: stale ? .gray : Color(red: 227.0 / 255.0, green: 93.0 / 255.0, blue: 66.0 / 255.0),
                            size: 16
                        )
                        Text("Duomu")
                            .font(.caption.weight(.bold))
                            .foregroundStyle(.white)
                    }
                }
                DynamicIslandExpandedRegion(.trailing) {
                    Text(stale ? "待同步" : kindBadgeText(state))
                        .font(.caption2.weight(.semibold))
                        .monospacedDigit()
                        .foregroundStyle(tone)
                        .padding(.horizontal, 7)
                        .padding(.vertical, 3)
                        .background(tone.opacity(0.18), in: Capsule())
                }
                DynamicIslandExpandedRegion(.bottom) {
                    if stale {
                        VStack(alignment: .leading, spacing: 6) {
                            Text("Duomu 待同步")
                                .font(.subheadline.weight(.semibold))
                                .foregroundStyle(.white)
                            Text("实况已超过 7 分钟鲜度窗，轻点打开 Duomu 刷新最新状态。")
                                .font(.caption)
                                .foregroundStyle(.white.opacity(0.72))
                        }
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(.top, 4)
                    } else {
                        VStack(alignment: .leading, spacing: 8) {
                            Text(state.privacy ? redactedHeadline(state) : state.title)
                                .font(.subheadline.weight(.semibold))
                                .foregroundStyle(.white)
                                .lineLimit(1)

                            if !state.privacy && !state.summary.isEmpty {
                                Text(state.summary)
                                    .font(.caption)
                                    .foregroundStyle(.white.opacity(0.72))
                                    .lineLimit(2)
                            }

                            if let fraction = state.progressFraction,
                               let completed = state.progressCompleted,
                               let total = state.progressTotal {
                                HStack(spacing: 8) {
                                    ProgressView(value: fraction)
                                        .tint(Color(red: 110.0 / 255.0, green: 168.0 / 255.0, blue: 254.0 / 255.0))
                                    Text("\(completed)/\(total)")
                                        .font(.caption2.weight(.semibold))
                                        .monospacedDigit()
                                        .foregroundStyle(.white.opacity(0.8))
                                }
                            }

                            HStack(spacing: 8) {
                                if state.canAcknowledge,
                                   let decisionId = state.decisionId,
                                   !state.privacy,
                                   let origin = context.attributes.hubOrigin, !origin.isEmpty,
                                   let deviceId = context.attributes.deviceId, !deviceId.isEmpty {
                                    Button(intent: AcknowledgeDecisionLiveIntent(
                                        decisionId: decisionId,
                                        expectedOrigin: origin,
                                        expectedDeviceId: deviceId
                                    )) {
                                        Text("已看")
                                            .font(.caption.weight(.semibold))
                                            .foregroundStyle(.white)
                                            .padding(.horizontal, 12)
                                            .padding(.vertical, 6)
                                            .background(Color.white.opacity(0.16), in: Capsule())
                                    }
                                    .buttonStyle(.plain)
                                }
                                Spacer()
                                Text("打开 Duomu 查看")
                                    .font(.caption2.weight(.medium))
                                    .foregroundStyle(tone)
                            }
                        }
                        .padding(.top, 2)
                    }
                }
            } compactLeading: {
                WidgetPawMark(
                    mainColor: stale ? .gray : .white,
                    accentColor: stale ? .gray : Color(red: 227.0 / 255.0, green: 93.0 / 255.0, blue: 66.0 / 255.0),
                    size: 15
                )
            } compactTrailing: {
                Text(stale ? "待同步" : compactTrailingLabel(state))
                    .font(.caption2.weight(.semibold))
                    .monospacedDigit()
                    .foregroundStyle(tone)
                    .lineLimit(1)
            } minimal: {
                ZStack(alignment: .bottomTrailing) {
                    WidgetPawMark(
                        mainColor: stale ? .gray : .white,
                        accentColor: stale ? .gray : Color(red: 227.0 / 255.0, green: 93.0 / 255.0, blue: 66.0 / 255.0),
                        size: 14
                    )
                    if !stale {
                        Circle()
                            .fill(tone)
                            .frame(width: 5, height: 5)
                    }
                }
            }
            .widgetURL(DuomuRoutes.deepLinkURL(route: stale ? DuomuRoutes.home : state.route))
        }
    }

    private func accentTone(for kind: String, isStale: Bool) -> Color {
        if isStale { return .gray }
        switch kind {
        case "decision", "session":
            return Color(red: 240.0 / 255.0, green: 162.0 / 255.0, blue: 74.0 / 255.0)
        case "anomaly":
            return Color(red: 242.0 / 255.0, green: 109.0 / 255.0, blue: 109.0 / 255.0)
        default:
            return Color(red: 110.0 / 255.0, green: 168.0 / 255.0, blue: 254.0 / 255.0)
        }
    }

    private func compactTrailingLabel(_ state: DuomuLiveContentState) -> String {
        switch state.kind {
        case "decision":
            return "待确认 \(max(state.decisions, 1))"
        case "session":
            return "待回复 \(max(state.sessions, 1))"
        case "anomaly":
            return "异常 \(max(state.anomalies, 1))"
        case "idle":
            return "空闲"
        default:
            if let c = state.progressCompleted, let t = state.progressTotal, t > 0 {
                return "\(c)/\(t)"
            }
            return "进行中 \(max(state.running, 1))"
        }
    }

    private func kindBadgeText(_ state: DuomuLiveContentState) -> String {
        switch state.kind {
        case "decision": return "待你确认 · \(max(state.decisions, 1))"
        case "session": return "待你回复 · \(max(state.sessions, 1))"
        case "anomaly": return "任务异常 · \(max(state.anomalies, 1))"
        case "idle": return "空闲"
        default: return "进行中 · \(max(state.running, 1))"
        }
    }

    private func redactedHeadline(_ state: DuomuLiveContentState) -> String {
        "Duomu · 待确认 \(state.decisions) · 进行中 \(state.running)"
    }
}

private struct LockScreenLiveActivityView: View {
    let state: DuomuLiveContentState
    let hubOrigin: String?
    let deviceId: String?
    let isStale: Bool

    var body: some View {
        if isStale {
            HStack(spacing: 10) {
                WidgetPawMark(mainColor: .gray, accentColor: .gray, size: 18)
                VStack(alignment: .leading, spacing: 2) {
                    Text("Duomu 待同步")
                        .font(.subheadline.weight(.semibold))
                        .foregroundStyle(.white)
                    Text("已超出 7 分钟鲜度窗，点击打开 Duomu 刷新最新状态")
                        .font(.caption)
                        .foregroundStyle(.white.opacity(0.68))
                }
                Spacer()
            }
            .padding(14)
        } else {
            VStack(alignment: .leading, spacing: 10) {
                HStack {
                    HStack(spacing: 6) {
                        WidgetPawMark(size: 15)
                        Text("Duomu 运行状态")
                            .font(.caption.weight(.bold))
                            .foregroundStyle(.white)
                    }
                    Spacer()
                    if let c = state.progressCompleted, let t = state.progressTotal, t > 0 {
                        Text("工作流 \(c)/\(t)")
                            .font(.caption2.weight(.semibold))
                            .monospacedDigit()
                            .foregroundStyle(Color(red: 110.0 / 255.0, green: 168.0 / 255.0, blue: 254.0 / 255.0))
                    }
                }

                HStack(spacing: 8) {
                    counterCell(value: state.decisions, label: "待确认", color: Color(red: 240.0 / 255.0, green: 162.0 / 255.0, blue: 74.0 / 255.0))
                    counterCell(value: state.sessions, label: "待回复", color: Color(red: 240.0 / 255.0, green: 162.0 / 255.0, blue: 74.0 / 255.0))
                    counterCell(value: state.running, label: "进行中", color: Color(red: 110.0 / 255.0, green: 168.0 / 255.0, blue: 254.0 / 255.0))
                    counterCell(value: state.completed, label: "已完成", color: Color(red: 74.0 / 255.0, green: 222.0 / 255.0, blue: 128.0 / 255.0))
                }

                if state.privacy {
                    HStack {
                        Text("Duomu · 待确认 \(state.decisions) · 进行中 \(state.running)")
                            .font(.caption)
                            .foregroundStyle(.white.opacity(0.8))
                        Spacer()
                        Text("解锁后查看详情")
                            .font(.caption2)
                            .foregroundStyle(.white.opacity(0.55))
                    }
                } else {
                    HStack(spacing: 8) {
                        Text(state.title)
                            .font(.caption.weight(.medium))
                            .foregroundStyle(.white.opacity(0.9))
                            .lineLimit(1)
                        Spacer()
                        if state.canAcknowledge,
                           let decisionId = state.decisionId,
                           let origin = hubOrigin, !origin.isEmpty,
                           let devId = deviceId, !devId.isEmpty {
                            Button(intent: AcknowledgeDecisionLiveIntent(
                                decisionId: decisionId,
                                expectedOrigin: origin,
                                expectedDeviceId: devId
                            )) {
                                Text("已看")
                                    .font(.caption2.weight(.semibold))
                                    .foregroundStyle(.white)
                                    .padding(.horizontal, 9)
                                    .padding(.vertical, 4)
                                    .background(Color.white.opacity(0.18), in: Capsule())
                            }
                            .buttonStyle(.plain)
                        }
                    }
                }
            }
            .padding(14)
        }
    }

    private func counterCell(value: Int, label: String, color: Color) -> some View {
        VStack(spacing: 2) {
            Text("\(value)")
                .font(.headline.weight(.bold))
                .monospacedDigit()
                .foregroundStyle(color)
            Text(label)
                .font(.system(size: 10, weight: .medium))
                .foregroundStyle(.white.opacity(0.68))
        }
        .frame(maxWidth: .infinity)
        .padding(.vertical, 6)
        .background(Color.white.opacity(0.08), in: RoundedRectangle(cornerRadius: 8, style: .continuous))
    }
}
