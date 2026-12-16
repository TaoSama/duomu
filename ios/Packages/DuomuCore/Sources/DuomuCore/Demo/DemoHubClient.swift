import Foundation

/// Deterministic, 100% offline synthetic demo client for first-time evaluation without a Hub.
/// Uses purely synthetic identifiers (`hub.example.org`, `build-mac-01`, `runner-mac-02`, `linux-node-01`)
/// with zero real user or internal infrastructure data.
public final class DemoHubClient: HubTransportProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private var resolvedIDs: Set<String> = []
    private var customNotes: [String: String] = [:]
    private var cancelledAutoPickIDs: Set<String> = []
    private var autoPickDeadline: Date?

    public static let demoOrigin = "https://hub.example.org"
    public static let demoCredentials = HubCredentials(
        origin: demoOrigin,
        deviceId: "demo-ios-device",
        token: "demo-token",
        deviceName: "Demo iPhone"
    )

    public init() {}

    public func reset() {
        lock.lock()
        defer { lock.unlock() }
        resolvedIDs.removeAll()
        customNotes.removeAll()
        cancelledAutoPickIDs.removeAll()
        autoPickDeadline = nil
    }

    public func pair(origin: String, code: String, deviceName: String) async throws -> HubCredentials {
        Self.demoCredentials
    }

    public func verifySession(_ credentials: HubCredentials) async throws {}

    public func fetchDashboard(_ credentials: HubCredentials) async throws -> Dashboard {
        snapshot(now: Date())
    }

    public func fetchDecisionDetail(_ credentials: HubCredentials, id: String) async throws -> [String: Any] {
        let current = snapshot(now: Date())
        guard let item = current.pending.first(where: { $0.id == id }) else {
            return ["id": id, "status": "closed"]
        }
        if item.canAcknowledge {
            return [
                "id": item.id,
                "status": "open",
                "kind": "check",
                "options": []
            ]
        }
        return [
            "id": item.id,
            "status": "open",
            "kind": "options",
            "require_choice": item.requireChoice,
            "options": item.options
        ]
    }

    public func fetchPending(_ credentials: HubCredentials) async throws -> [PendingDecision] {
        snapshot(now: Date()).pending
    }

    public func submitDecision(_ credentials: HubCredentials, id: String, choice: String?, reply: String?) async throws {
        lock.withLock {
            resolvedIDs.insert(id)
            if let reply {
                customNotes[id] = reply
            } else if let choice {
                customNotes[id] = choice
            }
        }
    }

    public func cancelAutoPick(_ credentials: HubCredentials, id: String) async throws {
        lock.withLock {
            cancelledAutoPickIDs.insert(id)
        }
    }

    public func fetchAutoPickReceipts(
        _ credentials: HubCredentials,
        after cursor: Int?
    ) async throws -> AutoPickReceiptPage? {
        // Demo mode has no Hub-side receipt log; initialize the cursor without replaying.
        AutoPickReceiptPage(receipts: [], cursor: 0, hasMore: false)
    }

    public func revokeDevice(_ credentials: HubCredentials) async throws {
        reset()
    }

    public func registerAPNs(_ credentials: HubCredentials, payload: APNsRegistrationPayload) async throws {}

    public func unregisterAPNs(_ credentials: HubCredentials, deviceToken: String?) async throws {}

    public func sendAPNsTest(_ credentials: HubCredentials, deviceToken: String?) async throws -> APNsTestResult {
        APNsTestResult(ok: true, detail: "Demo mode: simulated local notification test succeeded.")
    }

    public func snapshot(now: Date = Date()) -> Dashboard {
        lock.lock()
        let resolved = resolvedIDs
        let cancelledAutoPicks = cancelledAutoPickIDs
        if autoPickDeadline == nil {
            autoPickDeadline = now.addingTimeInterval(28 * 60 + 42)
        }
        let deadline = autoPickDeadline ?? now.addingTimeInterval(28 * 60 + 42)
        lock.unlock()

        let demoAutoPick = AutoPickInfo(choice: "先升主库", deadline: deadline)
        let allPending: [PendingDecision] = [
            PendingDecision(
                id: "e1001",
                summary: "只读副本延迟 120ms，请选择本次升级窗口的执行方案",
                task: "release-migration",
                check: false,
                at: now.addingTimeInterval(-120),
                options: ["先升主库", "等待延迟回落", "仅做预演"],
                requireChoice: false,
                explicit: true,
                taskPath: "tasks/release-migration.md",
                machineId: "node-mac-01",
                taskTitle: "发布 v1.0.0 前的迁移策略确认",
                autoPick: cancelledAutoPicks.contains("e1001") ? nil : demoAutoPick
            ),
            PendingDecision(
                id: "e1002",
                summary: "已对齐隐私清单、推送通道与打包签名校验规范。",
                task: "ios-release-check",
                check: true,
                at: now.addingTimeInterval(-540),
                options: [],
                requireChoice: false,
                explicit: true,
                taskPath: "tasks/ios-release-check.md",
                machineId: "node-mac-02",
                taskTitle: "发布前自检与隐私清单复核完成"
            )
        ]

        let pending = allPending.filter { !resolved.contains($0.id) }

        let blocked: [BlockedPane] = [
            BlockedPane(
                id: "pane-ios-build-01",
                title: "ios-build-verify",
                summary: "允许运行 xcodebuild test 并在 iPhone 模拟器中执行界面冒烟测试？",
                machineId: "node-mac-01",
                machineName: "build-mac-01",
                sig: "sig-demo-01",
                at: now.addingTimeInterval(-300),
                taskPath: "tasks/ios-release-check.md",
                taskTitle: "ios-build-verify",
                archived: false,
                statusFetchedAt: now
            )
        ]

        let leaders: [LeaderItem] = [
            LeaderItem(
                id: "leader-demo-01",
                title: "iOS 伴侣客户端与推送联调",
                state: "running",
                note: "runner-mac-02 · 已完成 4/6 项子任务",
                parent: "",
                card: "e1010",
                decision: "",
                pane: "pane-leader-01",
                machineName: "runner-mac-02",
                progress: LeaderProgress(
                    observedAt: now.addingTimeInterval(-60),
                    runs: [
                        WorkflowRun(
                            id: "run-demo-01",
                            state: "running",
                            started: 5,
                            completed: 4,
                            failed: 0,
                            total: 6,
                            partial: false
                        )
                    ],
                    state: "observed"
                ),
                children: ChildCounts(completed: 4, total: 6),
                machineId: "node-mac-02",
                taskPath: "tasks/ios-release-check.md",
                updatedAt: now.addingTimeInterval(-60)
            )
        ]

        let tasks: [TaskItem] = [
            TaskItem(
                path: "tasks/ios-release-check.md",
                title: "iOS 伴侣客户端与推送联调",
                summary: "验证灵动岛失鲜保护与 APNs 远程更新载荷",
                status: "work",
                worker: "ios-builder",
                decision: "",
                machineId: "node-mac-02",
                long: false,
                createdAt: now.addingTimeInterval(-3600),
                updatedAt: now.addingTimeInterval(-60),
                delivery: DeliveryItem(
                    status: "ready",
                    pull: DeliveryPull(
                        url: "https://github.com/example/duomu/pull/42",
                        title: "feat(ios): add SwiftUI companion with Live Activities",
                        number: 42,
                        repository: "example/duomu",
                        status: "open",
                        base: "main",
                        headRef: "feat/ios-duomu-app",
                        head: "a1b2c3d",
                        files: 28,
                        additions: 1420,
                        deletions: 0
                    ),
                    artifacts: [
                        DeliveryArtifact(
                            path: "artifacts/ios-test-report.md",
                            name: "ios-test-report.md",
                            kind: "report",
                            version: "v1.0.0",
                            old: false,
                            capturedAt: now.addingTimeInterval(-120)
                        )
                    ]
                ),
                projects: [ProjectItem(id: "duomu", name: "duomu", context: "runner-mac-02")],
                followupStatus: "active",
                pane: "pane-leader-01",
                goal: "完成原生 SwiftUI 伴侣、桌面小组件与远程灵动岛联调",
                next: "上传 TestFlight 并在真机复测锁屏实况",
                workerNames: ["ios-builder"],
                machineIds: ["node-mac-02"],
                workerPanes: ["pane-leader-01"],
                statusFetchedAt: now
            ),
            TaskItem(
                path: "tasks/release-migration.md",
                title: "整理上架截图与双语文案",
                summary: "linux-node-01 · 阶段 1/2 待评审",
                status: "review",
                worker: "docs-reviewer",
                decision: resolved.contains("e1001") ? "" : "e1001",
                machineId: "node-linux-01",
                long: false,
                createdAt: now.addingTimeInterval(-7200),
                updatedAt: now.addingTimeInterval(-840),
                projects: [ProjectItem(id: "duomu", name: "duomu", context: "linux-node-01")],
                followupStatus: "review",
                pane: "pane-docs-01",
                goal: "准备中英双语应用商店元数据与脱敏截图",
                next: "核对 6.9 英寸与 6.7 英寸截图分辨率",
                workerNames: ["docs-reviewer"],
                machineIds: ["node-linux-01"],
                workerPanes: ["pane-docs-01"],
                statusFetchedAt: now
            )
        ]

        let completed: [CompletedItem] = [
            CompletedItem(
                path: "tasks/done/icon-export.md",
                title: "应用图标无透明 PNG 导出",
                at: now.addingTimeInterval(-3600),
                projects: [ProjectItem(id: "duomu", name: "duomu")]
            ),
            CompletedItem(
                path: "tasks/done/diagnostics-align.md",
                title: "对齐运行自检状态胶囊文案",
                at: now.addingTimeInterval(-7800),
                projects: [ProjectItem(id: "duomu", name: "duomu")]
            ),
            CompletedItem(
                path: "tasks/done/apns-schema.md",
                title: "完成 APNs 设备与灵动岛 Token 登记协议联调",
                at: now.addingTimeInterval(-10800),
                projects: [ProjectItem(id: "duomu", name: "duomu")]
            )
        ]

        let inbox: [InboxItem] = [
            InboxItem(
                id: "chat:demo-release",
                channel: "chat",
                chat: "demo-release",
                name: "发布协同频道",
                preview: "TestFlight 外部测试组已准备就绪，等待上传首个构建。",
                unread: 2,
                atMe: true,
                muted: false,
                pinned: true,
                at: now.addingTimeInterval(-180)
            ),
            InboxItem(
                id: "chat:demo-alerts",
                channel: "chat",
                chat: "demo-alerts",
                name: "构建与监控告警",
                preview: "build-mac-01 磁盘空间充裕（剩余 68%）。",
                unread: 1,
                atMe: false,
                muted: false,
                pinned: false,
                at: now.addingTimeInterval(-900)
            ),
            InboxItem(
                id: "chat:demo-daily",
                channel: "chat",
                chat: "demo-daily",
                name: "每日巡检汇总",
                preview: "今日 3 项定时任务全部执行成功。",
                unread: 0,
                atMe: false,
                muted: false,
                pinned: false,
                at: now.addingTimeInterval(-5400)
            )
        ]

        let nodes: [NodeItem] = [
            NodeItem(id: localNodeID, name: "hub-primary", os: "linux/arm64", version: "1.0.0", local: true, online: true, sessions: 2),
            NodeItem(id: "node-mac-01", name: "build-mac-01", os: "darwin/arm64", version: "1.0.0", local: false, online: true, sessions: 3),
            NodeItem(id: "node-linux-01", name: "linux-node-01", os: "linux/amd64", version: "1.0.0", local: false, online: false, sessions: 0)
        ]

        let timers: [TimerItem] = [
            TimerItem(id: "tm-01", spec: "0 9 * * 1-5", text: "工作日早间巡检与依赖安全扫描", nextRun: now.addingTimeInterval(43200), enabled: true, lastRun: now.addingTimeInterval(-32400)),
            TimerItem(id: "tm-02", spec: "*/30 * * * *", text: "检查构建节点在线状态与磁盘余量", nextRun: now.addingTimeInterval(1200), enabled: true, lastRun: now.addingTimeInterval(-600)),
            TimerItem(id: "tm-03", spec: "0 22 * * *", text: "归档当日完成任务并整理摘要", nextRun: now.addingTimeInterval(14400), enabled: true, lastRun: now.addingTimeInterval(-72000)),
            TimerItem(id: "tm-04", spec: "0 12 * * 0", text: "每周备份配置快照", nextRun: now.addingTimeInterval(172800), enabled: false, lastRun: now.addingTimeInterval(-432000))
        ]

        return Dashboard(
            pending: pending,
            blocked: blocked,
            tasks: tasks,
            openTaskCount: tasks.count,
            leaders: leaders,
            inbox: inbox,
            completed: completed,
            nodes: nodes,
            timers: timers,
            inboxChannels: [InboxChannel(id: "chat", label: "消息", on: true, hasView: false)],
            workbenchEnabled: true,
            stateAvailable: true,
            pendingFetchedAt: now,
            stateFetchedAt: now,
            tasksFetchedAt: now,
            inboxFetchedAt: now,
            completedFetchedAt: now,
            timersFetchedAt: now
        )
    }
}
