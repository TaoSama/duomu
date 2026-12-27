import Foundation
import AppIntents
import WidgetKit
import DuomuCore

enum MailboxFilterOption: String, AppEnum {
    case all
    case pendingOnly
    case sessionsOnly
    case runningOnly

    static var typeDisplayRepresentation: TypeDisplayRepresentation = "显示范围"
    static var caseDisplayRepresentations: [MailboxFilterOption: DisplayRepresentation] = [
        .all: "全部待办",
        .pendingOnly: "仅待确认",
        .sessionsOnly: "仅待回复会话",
        .runningOnly: "进行中任务"
    ]
}

enum MailboxDensityOption: String, AppEnum {
    case comfortable
    case compact

    static var typeDisplayRepresentation: TypeDisplayRepresentation = "显示密度"
    static var caseDisplayRepresentations: [MailboxDensityOption: DisplayRepresentation] = [
        .comfortable: "舒适",
        .compact: "紧凑"
    ]
}

struct MailboxWidgetConfigIntent: WidgetConfigurationIntent {
    static var title: LocalizedStringResource = "待答信箱配置"
    static var description = IntentDescription("自定义小组件筛选范围、排版密度与快捷操作。")

    @Parameter(title: "筛选范围", default: .all)
    var filter: MailboxFilterOption

    @Parameter(title: "排版密度", default: .comfortable)
    var density: MailboxDensityOption

    @Parameter(title: "显示快捷「已看」按钮", default: true)
    var showQuickAck: Bool
}

struct WidgetAcknowledgeIntent: AppIntent {
    static var title: LocalizedStringResource = "标记已看"
    static var description = IntentDescription("从主屏幕小组件快捷确认待查看事项。")

    @Parameter(title: "Decision ID")
    var decisionId: String

    @Parameter(title: "Hub Origin")
    var expectedOrigin: String

    @Parameter(title: "Device ID")
    var expectedDeviceId: String

    init() {
        self.init(decisionId: "", expectedOrigin: "", expectedDeviceId: "")
    }

    init(decisionId: String, expectedOrigin: String, expectedDeviceId: String) {
        self.decisionId = decisionId
        self.expectedOrigin = expectedOrigin
        self.expectedDeviceId = expectedDeviceId
    }

    func perform() async throws -> some IntentResult {
        guard !decisionId.isEmpty else { return .result() }
        let liveIntent = AcknowledgeDecisionLiveIntent(
            decisionId: decisionId,
            expectedOrigin: expectedOrigin,
            expectedDeviceId: expectedDeviceId
        )
        _ = try await liveIntent.perform()
        return .result()
    }
}
