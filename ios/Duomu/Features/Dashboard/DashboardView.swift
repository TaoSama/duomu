import SwiftUI
import DuomuCore

struct DashboardView: View {
    @EnvironmentObject private var appState: AppState
    @Environment(\.colorScheme) private var colorScheme

    private struct ChoiceConfirmation: Identifiable {
        let id = UUID()
        let decisionId: String
        let headline: String
        let option: String
        let delegated: Bool
    }

    @State private var now = Date()
    @State private var tasksExpanded = false
    @State private var completedExpanded = false
    @State private var pendingConfirmation: ChoiceConfirmation?
    @State private var replyTarget: PendingDecision?
    /// Set on tap, before the cancel task runs, so a quick second tap cannot open the sheet early.
    @State private var draftOpening: Set<String> = []
    @State private var selectedPane: BlockedPane?
    @State private var selectedTask: TaskItem?
    @State private var showInboxOverview = false
    @State private var showMachinesOverview = false
    @State private var showTimersOverview = false

    private let clockTimer = Timer.publish(every: 15, on: .main, in: .common).autoconnect()

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        let data = appState.dashboard
        let counts = data.statusCounts
        let runningLeaders = data.activeLeaders
        let runningTasks = data.activeTasks
        let otherTasks = data.otherTasks
        let offline = appState.syncStatus == .offline
        let needsDiagnosticsBanner = !appState.isDemoMode &&
            (appState.notificationAuthStatus == .denied || !appState.liveActivityManager.areActivitiesEnabled) &&
            (offline || counts.attentionTotal > 0)

        NavigationStack {
            VStack(spacing: 0) {
                headerBar(palette: palette)
                DuomuDivider()

                ScrollView {
                    LazyVStack(spacing: 12) {
                        if appState.isDemoMode {
                            demoBanner(palette: palette)
                        }

                        if offline {
                            noticeBanner(
                                text: appState.lastSyncAt == nil
                                    ? String(localized: "home.offline.initial", defaultValue: "当前无法连接 Hub，请检查网络后下拉重试。")
                                    : String(localized: "home.offline.cached", defaultValue: "连接中断，当前显示最近一次缓存快照。"),
                                palette: palette,
                                action: nil
                            )
                        }

                        pendingSection(data: data, counts: counts, palette: palette)
                        blockedSessionsSection(data: data, counts: counts, palette: palette)

                        if needsDiagnosticsBanner {
                            noticeBanner(
                                text: String(localized: "home.diagnostics.hint", defaultValue: "通知或灵动岛权限尚未全部开启，点此查看运行自检。"),
                                palette: palette
                            ) {
                                appState.openSettingsAtDiagnostics = true
                                appState.showSettings = true
                            }
                        }

                        runningSection(
                            runningLeaders: runningLeaders,
                            runningTasks: runningTasks,
                            otherTasks: otherTasks,
                            counts: counts,
                            palette: palette
                        )
                        completedSection(data: data, counts: counts, palette: palette)
                        summaryGridSection(data: data, palette: palette)
                    }
                    .padding(.horizontal, 16)
                    .padding(.vertical, 14)
                }
                .refreshable {
                    await appState.syncNow(allowStartingLiveActivity: true, showSyncingIndicator: true)
                }
            }
            .background(palette.bg2.ignoresSafeArea())
            .navigationBarHidden(true)
            .navigationDestination(item: $selectedPane) { pane in
                SessionDetailView(pane: pane)
            }
            .navigationDestination(item: $selectedTask) { task in
                TaskDetailView(task: task)
            }
            .navigationDestination(isPresented: $showInboxOverview) {
                InboxPreviewView()
            }
            .navigationDestination(isPresented: $showMachinesOverview) {
                MachinesView()
            }
            .navigationDestination(isPresented: $showTimersOverview) {
                TimersView()
            }
            .navigationDestination(isPresented: $appState.showSettings) {
                SettingsView()
            }
        }
        .onAppear {
            consumePendingPaneRoute()
        }
        .onReceive(clockTimer) { tick in
            now = tick
        }
        .onChange(of: appState.highlightedPaneId) { _, _ in
            consumePendingPaneRoute()
        }
        .onChange(of: appState.dashboard.blocked) { _, _ in
            consumePendingPaneRoute()
        }
        .sheet(item: $replyTarget) { decision in
            ReplySheetView(
                decision: decision,
                phase: appState.decisionPhases[decision.id],
                onCancel: { replyTarget = nil },
                onSend: { text in
                    await appState.replyToDecision(id: decision.id, text: text)
                }
            )
        }
        .confirmationDialog(
            String(localized: "decision.confirm.title", defaultValue: "确认提交这项操作？"),
            isPresented: Binding(
                get: { pendingConfirmation != nil },
                set: { if !$0 { pendingConfirmation = nil } }
            ),
            titleVisibility: .visible
        ) {
            if let selection = pendingConfirmation {
                Button(String(localized: "decision.confirm.submit", defaultValue: "确认提交")) {
                    let chosen = selection
                    pendingConfirmation = nil
                    Task {
                        if chosen.delegated {
                            _ = await appState.delegateDecisionToDuomu(id: chosen.decisionId)
                        } else {
                            _ = await appState.chooseDecision(id: chosen.decisionId, option: chosen.option)
                        }
                    }
                }
                Button(String(localized: "common.cancel", defaultValue: "取消"), role: .cancel) {
                    pendingConfirmation = nil
                }
            }
        } message: {
            if let selection = pendingConfirmation {
                if selection.delegated {
                    Text(String(format: String(localized: "decision.confirm.delegate_msg", defaultValue: "将「%@」交给 Duomu 处理。"), selection.headline))
                } else {
                    Text(String(format: String(localized: "decision.confirm.choice_msg", defaultValue: "为「%@」提交方案：%@"), selection.headline, selection.option))
                }
            }
        }
    }

    // MARK: - Pending Route Consumption

    private func consumePendingPaneRoute() {
        guard let paneId = appState.highlightedPaneId,
              let match = appState.dashboard.blocked.first(where: { $0.id == paneId }) else { return }
        selectedPane = match
        appState.highlightedPaneId = nil
    }

    // MARK: - Header

    private func headerBar(palette: DuomuPalette) -> some View {
        let syncing = appState.isSyncing || appState.syncStatus == .connecting
        let (pillLabel, pillTone): (String, Color) = {
            if syncing {
                return (String(localized: "home.sync.syncing", defaultValue: "同步中"), palette.info)
            }
            if appState.syncStatus == .offline {
                return (String(localized: "home.sync.offline", defaultValue: "离线"), palette.attn)
            }
            if let last = appState.lastSyncAt {
                let fresh = now.timeIntervalSince(last) < 60
                return (
                    fresh ? String(localized: "home.sync.just_now", defaultValue: "刚刚同步") : RelativeTimeFormatter.format(last, relativeTo: now),
                    fresh ? palette.ok : palette.fg2
                )
            }
            return (String(localized: "home.sync.none", defaultValue: "未同步"), palette.fg3)
        }()

        return HStack(spacing: 8) {
            HStack(spacing: 8) {
                DuomuPawMark(mainColor: palette.pawMain, accentColor: palette.brandAccent, size: 24)
                Text("Duomu")
                    .font(.headline.weight(.bold))
                    .foregroundStyle(palette.fg)
                Button {
                    Task { await appState.syncNow(allowStartingLiveActivity: true, showSyncingIndicator: true) }
                } label: {
                    StatusPill(label: pillLabel, tone: pillTone, pulsing: syncing)
                }
                .buttonStyle(.plain)
                .disabled(syncing)
            }

            Spacer(minLength: 4)

            Button {
                appState.openWebRoute(DuomuRoutes.home)
            } label: {
                HStack(spacing: 4) {
                    Image(systemName: "globe")
                        .font(.caption.weight(.semibold))
                    Text(String(localized: "home.open_web", defaultValue: "网页"))
                        .font(.caption.weight(.semibold))
                }
                .foregroundStyle(palette.info)
                .padding(.horizontal, 9)
                .padding(.vertical, 6)
                .background(palette.info.opacity(0.11), in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            }
            .buttonStyle(.plain)
            .accessibilityLabel(String(localized: "home.open_web.a11y", defaultValue: "打开 Duomu 网页"))

            Button {
                appState.openSettingsAtDiagnostics = false
                appState.showSettings = true
            } label: {
                Image(systemName: "gearshape")
                    .font(.body.weight(.medium))
                    .foregroundStyle(palette.fg2)
                    .frame(width: 34, height: 34)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(String(localized: "settings.title", defaultValue: "设置"))
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 10)
        .background(palette.bg)
    }

    // MARK: - Banners

    private func demoBanner(palette: DuomuPalette) -> some View {
        HStack(spacing: 8) {
            Image(systemName: "sparkles")
                .font(.caption.weight(.semibold))
                .foregroundStyle(palette.attn)
            Text(String(localized: "home.demo.banner", defaultValue: "演示模式（模拟数据）· 已开启本机灵动岛与小组件同步"))
                .font(.caption.weight(.medium))
                .foregroundStyle(palette.attn)
                .frame(maxWidth: .infinity, alignment: .leading)
            Button(String(localized: "home.demo.reset", defaultValue: "重置")) {
                Task { await appState.resetDemoData() }
            }
            .font(.caption.weight(.semibold))
            .foregroundStyle(palette.attn)
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 9)
        .background(palette.attnSoft, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .stroke(palette.attn.opacity(0.24), lineWidth: 1)
        )
    }

    private func noticeBanner(text: String, palette: DuomuPalette, action: (() -> Void)?) -> some View {
        let content = HStack(spacing: 8) {
            Image(systemName: "exclamationmark.circle")
                .font(.footnote)
                .foregroundStyle(palette.attn)
            Text(text)
                .font(.footnote)
                .foregroundStyle(palette.attn)
                .frame(maxWidth: .infinity, alignment: .leading)
            if action != nil {
                Image(systemName: "chevron.right")
                    .font(.caption2.weight(.semibold))
                    .foregroundStyle(palette.attn)
            }
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 10)
        .background(palette.attnSoft, in: RoundedRectangle(cornerRadius: 10, style: .continuous))

        return Group {
            if let action {
                Button(action: action) { content }
                    .buttonStyle(.plain)
            } else {
                content
            }
        }
    }

    // MARK: - Sections

    private func cardHeading(
        title: String,
        count: Int,
        tone: Color,
        actionLabel: String? = nil,
        expanded: Bool? = nil,
        onAction: (() -> Void)? = nil,
        palette: DuomuPalette
    ) -> some View {
        VStack(spacing: 0) {
            HStack(spacing: 8) {
                Text(title)
                    .font(.subheadline.weight(.semibold))
                    .foregroundStyle(tone)
                Text("\(count)")
                    .font(.caption.weight(.semibold))
                    .monospacedDigit()
                    .foregroundStyle(tone == palette.fg ? palette.fg2 : tone)
                    .padding(.horizontal, 7)
                    .padding(.vertical, 2)
                    .background(
                        (tone == palette.fg ? palette.bg3 : tone.opacity(0.12)),
                        in: Capsule()
                    )
                Spacer()
                if let actionLabel, let onAction {
                    Button(action: onAction) {
                        HStack(spacing: 3) {
                            Text(actionLabel)
                                .font(.caption.weight(.medium))
                                .foregroundStyle(palette.fg3)
                            if let expanded {
                                Image(systemName: expanded ? "chevron.up" : "chevron.down")
                                    .font(.caption2.weight(.semibold))
                                    .foregroundStyle(palette.fg3)
                            }
                        }
                    }
                    .buttonStyle(.plain)
                }
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 11)
            DuomuDivider()
        }
    }

    private func pendingSection(data: Dashboard, counts: CompanionStatusCounts, palette: DuomuPalette) -> some View {
        DuomuCard {
            VStack(spacing: 0) {
                cardHeading(
                    title: String(localized: "home.section.pending", defaultValue: "待你确认"),
                    count: counts.pendingConfirm,
                    tone: counts.pendingConfirm > 0 ? palette.attn : palette.fg,
                    palette: palette
                )

                if data.pending.isEmpty {
                    Text(
                        data.pendingFetchedAt != nil
                            ? String(localized: "home.pending.empty", defaultValue: "暂无待你确认的事项")
                            : String(localized: "home.sync.none", defaultValue: "尚未同步")
                    )
                    .font(.footnote)
                    .foregroundStyle(palette.fg3)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, 14)
                    .padding(.vertical, 13)
                } else {
                    ForEach(Array(data.pending.enumerated()), id: \.element.id) { index, item in
                        if index > 0 { DuomuDivider() }
                        let headline = ChoiceLabels.decisionHeadline(summary: item.summary, taskTitle: item.taskTitle, task: item.task)
                        DecisionCardRow(
                            item: item,
                            phase: appState.decisionPhases[item.id],
                            now: now,
                            isHighlighted: appState.highlightedDecisionId == item.id,
                            isCancellingAutoPick: appState.autoPickCancelInFlight.contains(item.id),
                            onOpenDetail: {
                                if let route = DuomuRoutes.decision(item.id) {
                                    appState.openWebRoute(route)
                                }
                            },
                            onAcknowledge: {
                                Task { _ = await appState.acknowledgeDecision(id: item.id) }
                            },
                            onChoose: { option in
                                pendingConfirmation = ChoiceConfirmation(
                                    decisionId: item.id,
                                    headline: headline,
                                    option: option,
                                    delegated: false
                                )
                            },
                            onWriteReply: {
                                // Opening the composer means the human is taking over: the Hub timer
                                // is cancelled before the sheet opens; a 409 refresh reveals the settled outcome.
                                guard !draftOpening.contains(item.id),
                                      !appState.autoPickCancelInFlight.contains(item.id) else { return }
                                draftOpening.insert(item.id)
                                Task {
                                    defer { draftOpening.remove(item.id) }
                                    await openDecisionDraft(item, cancelAutoPick: { id in
                                        await appState.cancelAutoPick(id: id, silentSuccess: true)
                                    }, open: { replyTarget = item })
                                }
                            },
                            onDelegate: {
                                pendingConfirmation = ChoiceConfirmation(
                                    decisionId: item.id,
                                    headline: headline,
                                    option: delegateReplyText,
                                    delegated: true
                                )
                            },
                            onCancelAutoPick: {
                                Task { await appState.cancelAutoPick(id: item.id) }
                            }
                        )
                    }
                }
            }
        }
    }

    private func blockedSessionsSection(data: Dashboard, counts: CompanionStatusCounts, palette: DuomuPalette) -> some View {
        DuomuCard {
            VStack(spacing: 0) {
                cardHeading(
                    title: String(localized: "home.section.reply", defaultValue: "待你回复"),
                    count: counts.awaitingReply,
                    tone: counts.awaitingReply > 0 ? palette.info : palette.fg,
                    palette: palette
                )

                if data.activeBlocked.isEmpty {
                    Text(
                        data.stateFetchedAt != nil
                            ? String(localized: "home.reply.empty", defaultValue: "暂无待回复的会话")
                            : String(localized: "home.sync.none", defaultValue: "尚未同步")
                    )
                    .font(.footnote)
                    .foregroundStyle(palette.fg3)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, 14)
                    .padding(.vertical, 13)
                } else {
                    ForEach(Array(data.activeBlocked.enumerated()), id: \.element.id) { index, pane in
                        if index > 0 { DuomuDivider() }
                        Button {
                            selectedPane = pane
                        } label: {
                            HStack(spacing: 10) {
                                VStack(alignment: .leading, spacing: 4) {
                                    HStack {
                                        let source = pane.machineName.isEmpty
                                            ? String(localized: "home.session.source", defaultValue: "会话确认")
                                            : String(format: String(localized: "home.session.machine", defaultValue: "会话确认 · %@"), pane.machineName)
                                        Text(source)
                                            .font(.caption)
                                            .foregroundStyle(palette.fg3)
                                        Spacer()
                                        if let at = pane.at {
                                            Text(RelativeTimeFormatter.format(at, relativeTo: now))
                                                .font(.caption)
                                                .monospacedDigit()
                                                .foregroundStyle(palette.fg3)
                                        }
                                    }
                                    Text(pane.displayTitle.isEmpty ? pane.id : pane.displayTitle)
                                        .font(.subheadline.weight(.semibold))
                                        .foregroundStyle(palette.fg)
                                        .lineLimit(1)
                                    if !pane.summary.isEmpty {
                                        Text(pane.summary)
                                            .font(.footnote)
                                            .foregroundStyle(palette.fg3)
                                            .lineLimit(2)
                                    }
                                }
                                Image(systemName: "chevron.right")
                                    .font(.caption.weight(.semibold))
                                    .foregroundStyle(palette.fg4)
                            }
                            .padding(.horizontal, 14)
                            .padding(.vertical, 11)
                        }
                        .buttonStyle(.plain)
                    }
                }
            }
        }
    }

    private func runningSection(
        runningLeaders: [LeaderItem],
        runningTasks: [TaskItem],
        otherTasks: [TaskItem],
        counts: CompanionStatusCounts,
        palette: DuomuPalette
    ) -> some View {
        let activeCount = runningLeaders.count + runningTasks.count
        return DuomuCard {
            VStack(spacing: 0) {
                cardHeading(
                    title: String(localized: "home.section.running", defaultValue: "正在进行中"),
                    count: counts.inProgress,
                    tone: palette.fg,
                    actionLabel: otherTasks.isEmpty ? nil : (
                        tasksExpanded
                            ? String(localized: "home.collapse", defaultValue: "收起")
                            : String(localized: "home.all_tasks", defaultValue: "全部任务")
                    ),
                    expanded: otherTasks.isEmpty ? nil : tasksExpanded,
                    onAction: otherTasks.isEmpty ? nil : { tasksExpanded.toggle() },
                    palette: palette
                )

                if activeCount == 0 && otherTasks.isEmpty {
                    Text(String(localized: "home.running.empty", defaultValue: "当前没有进行中的任务"))
                        .font(.footnote)
                        .foregroundStyle(palette.fg3)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(.horizontal, 14)
                        .padding(.vertical, 13)
                }

                ForEach(Array(runningLeaders.enumerated()), id: \.element.id) { index, leader in
                    if index > 0 { DuomuDivider() }
                    leaderRow(leader, palette: palette)
                }

                ForEach(Array(runningTasks.enumerated()), id: \.element.id) { index, task in
                    if !runningLeaders.isEmpty || index > 0 { DuomuDivider() }
                    taskRow(task, palette: palette)
                }

                if tasksExpanded {
                    ForEach(Array(otherTasks.enumerated()), id: \.element.id) { index, task in
                        if activeCount > 0 || index > 0 { DuomuDivider() }
                        taskRow(task, palette: palette)
                    }
                }
            }
        }
    }

    private func leaderRow(_ leader: LeaderItem, palette: DuomuPalette) -> some View {
        let progress = LiveNoticePolicy.measuredProgress(for: leader)
        return Button {
            if let task = appState.dashboard.tasks.first(where: { $0.path == leader.taskPath }) {
                selectedTask = task
            } else {
                let route = DuomuRoutes.entry(leader.card) ?? DuomuRoutes.pane(leader.pane) ?? DuomuRoutes.home
                appState.openWebRoute(route)
            }
        } label: {
            HStack(spacing: 10) {
                VStack(alignment: .leading, spacing: 6) {
                    HStack {
                        Text(leader.title.isEmpty ? String(localized: "home.workflow", defaultValue: "工作流") : leader.title)
                            .font(.subheadline.weight(.medium))
                            .foregroundStyle(palette.fg)
                            .lineLimit(1)
                        Spacer()
                        if let progress {
                            Text("\(progress.completed)/\(progress.total)")
                                .font(.caption.weight(.semibold))
                                .monospacedDigit()
                                .foregroundStyle(palette.info)
                                .padding(.horizontal, 7)
                                .padding(.vertical, 2)
                                .background(palette.info.opacity(0.11), in: Capsule())
                        }
                    }

                    if let progress, progress.total > 0 {
                        GeometryReader { geo in
                            ZStack(alignment: .leading) {
                                Capsule().fill(palette.line2)
                                Capsule()
                                    .fill(palette.info)
                                    .frame(width: geo.size.width * CGFloat(progress.completed) / CGFloat(progress.total))
                            }
                        }
                        .frame(height: 4)
                    }

                    if !leader.note.isEmpty {
                        Text(leader.note)
                            .font(.caption)
                            .foregroundStyle(palette.fg3)
                            .lineLimit(1)
                    }
                }
                Image(systemName: "chevron.right")
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(palette.fg4)
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 11)
        }
        .buttonStyle(.plain)
    }

    private func taskRow(_ task: TaskItem, palette: DuomuPalette) -> some View {
        let (statusText, statusTone): (String, Color) = switch task.status {
        case "work": (String(localized: "task.status.work", defaultValue: "在做"), palette.info)
        case "wait": (String(localized: "task.status.wait", defaultValue: "待你"), palette.attn)
        case "ship": (String(localized: "task.status.ship", defaultValue: "待上线"), palette.ok)
        case "review": (String(localized: "task.status.review", defaultValue: "待评审"), palette.fg2)
        case "offline": (String(localized: "task.status.offline", defaultValue: "失联"), palette.danger)
        case "stalled": (String(localized: "task.status.stalled", defaultValue: "停滞"), palette.attn)
        default: (String(localized: "task.status.idle", defaultValue: "空闲"), palette.fg3)
        }

        return Button {
            selectedTask = task
        } label: {
            HStack(spacing: 10) {
                VStack(alignment: .leading, spacing: 3) {
                    HStack(spacing: 6) {
                        Text(task.title)
                            .font(.subheadline.weight(.medium))
                            .foregroundStyle(palette.fg)
                            .lineLimit(1)
                        Spacer()
                        Text(statusText)
                            .font(.caption.weight(.semibold))
                            .foregroundStyle(statusTone)
                            .padding(.horizontal, 7)
                            .padding(.vertical, 2)
                            .background(statusTone.opacity(0.11), in: Capsule())
                    }
                    if !task.summary.isEmpty {
                        Text(task.summary)
                            .font(.caption)
                            .foregroundStyle(palette.fg3)
                            .lineLimit(2)
                    }
                    if let delivery = task.delivery, !delivery.summary.isEmpty {
                        Label(delivery.summary, systemImage: "shippingbox")
                            .font(.caption2.weight(.medium))
                            .foregroundStyle(palette.info)
                            .lineLimit(1)
                    }
                }
                Image(systemName: "chevron.right")
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(palette.fg4)
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 10)
        }
        .buttonStyle(.plain)
    }

    private func completedSection(data: Dashboard, counts: CompanionStatusCounts, palette: DuomuPalette) -> some View {
        let canExpand = data.completed.count > 2
        let rows = completedExpanded ? data.completed : Array(data.completed.prefix(2))

        return DuomuCard {
            VStack(spacing: 0) {
                cardHeading(
                    title: String(localized: "home.section.completed", defaultValue: "已完成"),
                    count: counts.completedToday,
                    tone: palette.fg,
                    actionLabel: canExpand ? (
                        completedExpanded
                            ? String(localized: "home.collapse", defaultValue: "收起")
                            : String(localized: "home.expand", defaultValue: "展开")
                    ) : nil,
                    expanded: canExpand ? completedExpanded : nil,
                    onAction: canExpand ? { completedExpanded.toggle() } : nil,
                    palette: palette
                )

                if rows.isEmpty {
                    Text(String(localized: "home.completed.empty", defaultValue: "今日暂无已完成任务"))
                        .font(.footnote)
                        .foregroundStyle(palette.fg3)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(.horizontal, 14)
                        .padding(.vertical, 13)
                } else {
                    ForEach(Array(rows.enumerated()), id: \.element.id) { index, item in
                        if index > 0 { DuomuDivider() }
                        Button {
                            if let route = DuomuRoutes.task(item.path) {
                                appState.openWebRoute(route)
                            }
                        } label: {
                            HStack(spacing: 8) {
                                Text(item.title)
                                    .font(.subheadline)
                                    .foregroundStyle(palette.fg)
                                    .lineLimit(1)
                                Spacer()
                                if let at = item.at {
                                    Text(at, style: .time)
                                        .font(.caption)
                                        .monospacedDigit()
                                        .foregroundStyle(palette.fg3)
                                }
                                Image(systemName: "chevron.right")
                                    .font(.caption2.weight(.semibold))
                                    .foregroundStyle(palette.fg4)
                            }
                            .padding(.horizontal, 14)
                            .padding(.vertical, 11)
                        }
                        .buttonStyle(.plain)
                    }
                }
            }
        }
    }

    private func summaryGridSection(data: Dashboard, palette: DuomuPalette) -> some View {
        let unknown = "—"
        return DuomuCard {
            HStack(spacing: 0) {
                summaryCell(
                    icon: "tray.full",
                    title: String(localized: "home.summary.inbox", defaultValue: "收件箱"),
                    detail: data.inboxFetchedAt != nil
                        ? String(format: String(localized: "home.summary.unread", defaultValue: "未读 %d"), data.unreadCount)
                        : unknown,
                    detailColor: data.unreadCount > 0 ? palette.info : palette.fg3,
                    palette: palette
                ) { showInboxOverview = true }

                Rectangle().fill(palette.line).frame(width: 1)

                summaryCell(
                    icon: "desktopcomputer",
                    title: String(localized: "home.summary.computers", defaultValue: "电脑"),
                    detail: data.stateFetchedAt != nil
                        ? String(format: String(localized: "home.summary.online", defaultValue: "在线 %d/%d"), data.onlineComputerCount, data.nodes.count)
                        : unknown,
                    detailColor: palette.fg3,
                    palette: palette
                ) { showMachinesOverview = true }

                Rectangle().fill(palette.line).frame(width: 1)

                summaryCell(
                    icon: "clock",
                    title: String(localized: "home.summary.timers", defaultValue: "定时"),
                    detail: data.timersFetchedAt != nil ? "\(data.enabledTimerCount)" : unknown,
                    detailColor: palette.fg3,
                    palette: palette
                ) { showTimersOverview = true }
            }
            .frame(minHeight: 62)
        }
    }

    private func summaryCell(
        icon: String,
        title: String,
        detail: String,
        detailColor: Color,
        palette: DuomuPalette,
        action: @escaping () -> Void
    ) -> some View {
        Button(action: action) {
            VStack(alignment: .leading, spacing: 4) {
                HStack(spacing: 5) {
                    Image(systemName: icon)
                        .font(.caption)
                        .foregroundStyle(palette.fg3)
                    Text(title)
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(palette.fg)
                        .lineLimit(1)
                }
                Text(detail)
                    .font(.caption)
                    .monospacedDigit()
                    .foregroundStyle(detailColor)
                    .lineLimit(1)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, 12)
            .padding(.vertical, 10)
        }
        .buttonStyle(.plain)
    }
}
