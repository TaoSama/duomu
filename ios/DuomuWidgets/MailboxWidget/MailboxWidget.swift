import SwiftUI
import WidgetKit
import AppIntents
import DuomuCore

struct MailboxEntry: TimelineEntry {
    let date: Date
    let configuration: MailboxWidgetConfigIntent
    let snapshot: SharedDashboardSnapshot?
    let privacyLockscreen: Bool
}

struct MailboxTimelineProvider: AppIntentTimelineProvider {
    func placeholder(in context: Context) -> MailboxEntry {
        MailboxEntry(
            date: Date(),
            configuration: MailboxWidgetConfigIntent(),
            snapshot: SharedDashboardSnapshot(
                dashboard: DemoHubClient().snapshot(),
                origin: DemoHubClient.demoOrigin,
                deviceId: DemoHubClient.demoCredentials.deviceId,
                isDemoMode: true,
                privacyLockscreen: true,
                syncStatus: .synced,
                savedAt: Date()
            ),
            privacyLockscreen: true
        )
    }

    func snapshot(for configuration: MailboxWidgetConfigIntent, in context: Context) async -> MailboxEntry {
        let store = SharedSnapshotStore()
        let privacyStore = SharedPrivacyStore()
        return MailboxEntry(
            date: Date(),
            configuration: configuration,
            snapshot: store.load(),
            privacyLockscreen: privacyStore.loadLockscreenPrivacy()
        )
    }

    func timeline(for configuration: MailboxWidgetConfigIntent, in context: Context) async -> Timeline<MailboxEntry> {
        let store = SharedSnapshotStore()
        let privacyStore = SharedPrivacyStore()
        let entry = MailboxEntry(
            date: Date(),
            configuration: configuration,
            snapshot: store.load(),
            privacyLockscreen: privacyStore.loadLockscreenPrivacy()
        )
        let nextUpdate = Calendar.current.date(byAdding: .minute, value: 15, to: Date()) ?? Date().addingTimeInterval(900)
        return Timeline(entries: [entry], policy: .after(nextUpdate))
    }
}

struct MailboxWidget: Widget {
    let kind: String = "DuomuMailboxWidget"

    var body: some WidgetConfiguration {
        AppIntentConfiguration(
            kind: kind,
            intent: MailboxWidgetConfigIntent.self,
            provider: MailboxTimelineProvider()
        ) { entry in
            MailboxWidgetView(entry: entry)
                .containerBackground(.fill.tertiary, for: .widget)
        }
        .configurationDisplayName("Duomu 待答信箱")
        .description("随时掌握待你确认决策、待回复会话与进行中任务，支持原地快捷「已看」。")
        .supportedFamilies([
            .systemSmall,
            .systemMedium,
            .systemLarge,
            .accessoryRectangular,
            .accessoryCircular
        ])
    }
}

private struct MailboxWidgetView: View {
    @Environment(\.widgetFamily) private var family
    @Environment(\.colorScheme) private var colorScheme
    let entry: MailboxEntry

    private struct RowItem: Identifiable {
        let id: String
        let title: String
        let subtitle: String
        let route: String
        let decisionIdForAck: String?
    }

    var body: some View {
        let dashboard = entry.snapshot?.dashboard ?? Dashboard()
        let counts = dashboard.statusCounts

        switch family {
        case .accessoryCircular:
            accessoryCircularView(counts: counts)
        case .accessoryRectangular:
            accessoryRectangularView(dashboard: dashboard, counts: counts)
        case .systemSmall:
            smallWidgetView(dashboard: dashboard, counts: counts)
        default:
            mediumOrLargeView(dashboard: dashboard, counts: counts, maxRows: family == .systemLarge ? 5 : 2)
        }
    }

    private func accessoryCircularView(counts: CompanionStatusCounts) -> some View {
        ZStack {
            AccessoryWidgetBackground()
            VStack(spacing: 1) {
                WidgetPawMark(mainColor: .primary, accentColor: .primary, size: 14)
                Text("\(counts.attentionTotal)")
                    .font(.headline.weight(.bold))
                    .monospacedDigit()
            }
        }
    }

    private func accessoryRectangularView(dashboard: Dashboard, counts: CompanionStatusCounts) -> some View {
        let privacyLocked = entry.privacyLockscreen
        let bodyText = MailboxPrivacy.accessoryBodyText(dashboard: dashboard, privacyLockscreen: privacyLocked)
        return VStack(alignment: .leading, spacing: 3) {
            HStack(spacing: 4) {
                WidgetPawMark(mainColor: .primary, accentColor: .primary, size: 12)
                Text("Duomu")
                    .font(.caption.weight(.bold))
                Spacer()
                Text("待确认 \(counts.pendingConfirm)")
                    .font(.caption2.weight(.semibold))
                    .monospacedDigit()
            }
            if privacyLocked {
                Text(bodyText)
                    .font(.caption)
                    .monospacedDigit()
                    .foregroundStyle(.secondary)
                    .lineLimit(2)
            } else {
                Text(bodyText)
                    .font(.caption)
                    .lineLimit(2)
                    .privacySensitive()
            }
        }
    }

    private func smallWidgetView(dashboard: Dashboard, counts: CompanionStatusCounts) -> some View {
        let pawMain: Color = colorScheme == .dark ? .white : Color(red: 17.0 / 255.0, green: 19.0 / 255.0, blue: 23.0 / 255.0)
        let attnColor: Color = colorScheme == .dark
            ? Color(red: 240.0 / 255.0, green: 162.0 / 255.0, blue: 74.0 / 255.0)
            : Color(red: 161.0 / 255.0, green: 73.0 / 255.0, blue: 10.0 / 255.0)

        return VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 5) {
                WidgetPawMark(mainColor: pawMain, size: 16)
                Text("Duomu")
                    .font(.caption.weight(.bold))
                Spacer()
            }

            Spacer(minLength: 0)

            VStack(alignment: .leading, spacing: 2) {
                Text("\(counts.attentionTotal)")
                    .font(.system(size: 28, weight: .bold))
                    .monospacedDigit()
                    .foregroundStyle(counts.attentionTotal > 0 ? attnColor : .primary)
                Text(counts.attentionTotal > 0 ? "待处理事项" : "全部已处理")
                    .font(.caption2)
                    .foregroundStyle(.secondary)
            }

            HStack(spacing: 8) {
                Text("进行 \(counts.inProgress)")
                Text("完成 \(counts.completedToday)")
            }
            .font(.caption2)
            .monospacedDigit()
            .foregroundStyle(.secondary)
        }
        .widgetURL(DuomuRoutes.deepLinkURL(route: DuomuRoutes.home))
    }

    private func mediumOrLargeView(dashboard: Dashboard, counts: CompanionStatusCounts, maxRows: Int) -> some View {
        let pawMain: Color = colorScheme == .dark ? .white : Color(red: 17.0 / 255.0, green: 19.0 / 255.0, blue: 23.0 / 255.0)
        let attnColor: Color = colorScheme == .dark
            ? Color(red: 240.0 / 255.0, green: 162.0 / 255.0, blue: 74.0 / 255.0)
            : Color(red: 161.0 / 255.0, green: 73.0 / 255.0, blue: 10.0 / 255.0)
        let rows = buildRows(dashboard: dashboard, filter: entry.configuration.filter, limit: maxRows)
        let isCompact = entry.configuration.density == .compact

        return VStack(alignment: .leading, spacing: isCompact ? 5 : 8) {
            HStack {
                HStack(spacing: 6) {
                    WidgetPawMark(mainColor: pawMain, size: 15)
                    Text("待答信箱")
                        .font(.caption.weight(.bold))
                }
                Spacer()
                Text("待确认 \(counts.pendingConfirm) · 进行中 \(counts.inProgress)")
                    .font(.caption2.weight(.semibold))
                    .monospacedDigit()
                    .foregroundStyle(counts.pendingConfirm > 0 ? attnColor : .secondary)
                    .padding(.horizontal, 7)
                    .padding(.vertical, 2)
                    .background((counts.pendingConfirm > 0 ? attnColor : Color.secondary).opacity(0.14), in: Capsule())
            }

            if rows.isEmpty {
                Spacer()
                Text(entry.snapshot == nil ? "打开 Duomu 配对或体验演示模式" : "暂无待处理事项")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, alignment: .center)
                Spacer()
            } else {
                ForEach(rows) { row in
                    HStack(spacing: 8) {
                        Link(destination: DuomuRoutes.deepLinkURL(route: row.route) ?? URL(string: "duomu://open")!) {
                            VStack(alignment: .leading, spacing: 1) {
                                Text(row.title)
                                    .font(.caption.weight(.semibold))
                                    .foregroundStyle(.primary)
                                    .lineLimit(1)
                                    .privacySensitive()
                                if !isCompact && !row.subtitle.isEmpty {
                                    Text(row.subtitle)
                                        .font(.caption2)
                                        .foregroundStyle(.secondary)
                                        .lineLimit(1)
                                        .privacySensitive()
                                }
                            }
                            .frame(maxWidth: .infinity, alignment: .leading)
                        }

                        if entry.configuration.showQuickAck,
                           let ackId = row.decisionIdForAck,
                           let snapOrigin = entry.snapshot?.origin, !snapOrigin.isEmpty,
                           let snapDeviceId = entry.snapshot?.deviceId, !snapDeviceId.isEmpty {
                            Button(intent: WidgetAcknowledgeIntent(
                                decisionId: ackId,
                                expectedOrigin: snapOrigin,
                                expectedDeviceId: snapDeviceId
                            )) {
                                Text("已看")
                                    .font(.caption2.weight(.semibold))
                                    .foregroundStyle(.primary)
                                    .padding(.horizontal, 8)
                                    .padding(.vertical, 4)
                                    .background(Color.secondary.opacity(0.16), in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                            }
                            .buttonStyle(.plain)
                        }
                    }
                    .padding(.horizontal, 8)
                    .padding(.vertical, isCompact ? 4 : 6)
                    .background(Color.primary.opacity(0.05), in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                }
                Spacer(minLength: 0)
            }
        }
    }

    private func buildRows(dashboard: Dashboard, filter: MailboxFilterOption, limit: Int) -> [RowItem] {
        var out: [RowItem] = []

        if filter == .all || filter == .pendingOnly {
            for item in dashboard.pending {
                let headline = ChoiceLabels.decisionHeadline(summary: item.summary, taskTitle: item.taskTitle, task: item.task)
                let sub = item.canAcknowledge
                    ? "待你查看"
                    : "\(item.nativeChoices.count) 个选项 · 可交给 Duomu"
                out.append(RowItem(
                    id: "d:\(item.id)",
                    title: headline.isEmpty ? "待你确认" : headline,
                    subtitle: sub,
                    route: DuomuRoutes.decision(item.id) ?? DuomuRoutes.home,
                    decisionIdForAck: item.canAcknowledge ? item.id : nil
                ))
            }
        }

        if filter == .all || filter == .sessionsOnly {
            for pane in dashboard.activeBlocked {
                out.append(RowItem(
                    id: "p:\(pane.id)",
                    title: pane.displayTitle.isEmpty ? pane.id : pane.displayTitle,
                    subtitle: pane.summary.isEmpty ? "会话等待确认" : pane.summary,
                    route: DuomuRoutes.paneDecision(pane.id) ?? DuomuRoutes.home,
                    decisionIdForAck: nil
                ))
            }
        }

        if filter == .all || filter == .runningOnly {
            for task in dashboard.activeTasks {
                out.append(RowItem(
                    id: "t:\(task.path)",
                    title: task.title,
                    subtitle: task.summary.isEmpty ? "进行中" : task.summary,
                    route: DuomuRoutes.task(task.path) ?? DuomuRoutes.home,
                    decisionIdForAck: nil
                ))
            }
        }

        return Array(out.prefix(limit))
    }
}
