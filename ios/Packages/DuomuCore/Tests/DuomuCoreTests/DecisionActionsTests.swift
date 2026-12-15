import XCTest
@testable import DuomuCore

final class DecisionActionsTests: XCTestCase {
    func testCheckAndOptionsCapabilities() {
        let ackItem = PendingDecision(id: "e1", summary: "检查完成", check: true, options: [])
        XCTAssertTrue(ackItem.canAcknowledge)
        XCTAssertFalse(ackItem.canWriteReply)
        XCTAssertFalse(ackItem.canDelegateToCollie)

        let optItem = PendingDecision(id: "e2", summary: "选择方案", check: false, options: ["方案 A", "方案 B", "方案 C"])
        XCTAssertFalse(optItem.canAcknowledge)
        XCTAssertEqual(optItem.nativeChoices.count, 3)
        XCTAssertTrue(optItem.canWriteReply)
        XCTAssertTrue(optItem.canDelegateToCollie)

        let dupDelegate = PendingDecision(id: "e3", summary: "选择", options: ["立即发布", "交给 Collie 决定"])
        XCTAssertTrue(dupDelegate.canWriteReply)
        XCTAssertFalse(dupDelegate.canDelegateToCollie)

        let reqChoice = PendingDecision(id: "e4", summary: "必选", options: ["同意", "拒绝"], requireChoice: true)
        XCTAssertFalse(reqChoice.canWriteReply)
        XCTAssertFalse(reqChoice.canDelegateToCollie)
    }

    func testChoiceLabelShapingAndDistinctFallback() {
        XCTAssertEqual(ChoiceLabels.shortChoiceLabel("B 一期：任务面板加目标（推荐）"), "任务面板加目标")
        let distinct = ChoiceLabels.distinctChoiceLabels(["A：保留（推荐）", "B：保留"], ackFallback: "已看")
        XCTAssertEqual(distinct, ["A：保留", "B：保留"])
        XCTAssertEqual(
            ChoiceLabels.decisionHeadline(summary: "迁移策略三选一，推荐先升主库 | 选项 | 风险", taskTitle: "t", task: "w"),
            "迁移策略三选一"
        )
    }

    func testCheckProtocolFreshAndReconcile() async throws {
        actor ChoiceBox {
            var value: String?
            func set(_ v: String?) { value = v }
        }
        let submitted = ChoiceBox()
        let protocolRunner = CheckProtocol(
            readDecision: { id in
                ["id": id, "status": "open", "kind": "options", "options": ["先升主库", "仅做预演"]]
            },
            refreshPending: { _ in nil },
            postDecision: { action in
                await submitted.set(action.choice)
                return true
            },
            isCurrent: { true }
        )

        let result = try await protocolRunner.run(action: .choose(id: "e10", option: "先升主库"), fresh: true)
        XCTAssertEqual(result, .chosen)
        let capturedChoice = await submitted.value
        XCTAssertEqual(capturedChoice, "先升主库")

        let closedRunner = CheckProtocol(
            readDecision: { id in ["id": id, "status": "closed"] },
            refreshPending: { _ in nil },
            postDecision: { _ in true },
            isCurrent: { true }
        )
        let closedResult = try await closedRunner.run(action: .acknowledge(id: "e10"), fresh: true)
        XCTAssertEqual(closedResult, .alreadyClosed)
    }

    func testCheckProtocolAllFourActionsFromOffMainActorWithMainActorAssertion() async throws {
        @MainActor
        final class MainActorTracker {
            var generation: Int = 1
            var posted: [DecisionAction] = []

            func isCurrent(_ expected: Int) -> Bool {
                MainActor.assertIsolated()
                return generation == expected
            }

            func record(_ action: DecisionAction) {
                MainActor.assertIsolated()
                posted.append(action)
            }
        }

        let tracker = await MainActor.run { MainActorTracker() }
        let runner = CheckProtocol(
            readDecision: { id in
                switch id {
                case "e-ack":
                    return ["id": id, "status": "open", "kind": "check", "options": []]
                default:
                    return ["id": id, "status": "open", "kind": "options", "options": ["先升主库", "仅做预演"]]
                }
            },
            refreshPending: { _ in nil },
            postDecision: { action in
                await tracker.record(action)
                return true
            },
            isCurrent: {
                await tracker.isCurrent(1)
            }
        )

        // Execute CheckProtocol.run from a detached non-MainActor task to guarantee
        // Swift's generic cooperative executor invokes async isCurrent/postDecision safely.
        let results: [DecisionResult] = try await Task.detached {
            let r1 = try await runner.run(action: .acknowledge(id: "e-ack"), fresh: true)
            let r2 = try await runner.run(action: .choose(id: "e-opt", option: "先升主库"), fresh: true)
            let r3 = try await runner.run(action: .writeReply(id: "e-rep", text: "延迟到明天窗口"), fresh: true)
            let r4 = try await runner.run(action: .delegateToCollie(id: "e-del"), fresh: true)
            return [r1, r2, r3, r4]
        }.value

        XCTAssertEqual(results, [.acknowledged, .chosen, .replied, .delegated])
        let postedCount = await MainActor.run { tracker.posted.count }
        XCTAssertEqual(postedCount, 4)
    }

    @MainActor
    func testDraftOpensOnlyAfterAutoPickCancelFinishes() async {
        var events: [String] = []
        let item = PendingDecision(
            id: "e9",
            summary: "选择",
            options: ["A", "B"],
            autoPick: AutoPickInfo(choice: "A", deadline: Date(timeIntervalSince1970: 1_791_973_800))
        )
        await openDecisionDraft(item, cancelAutoPick: { id in
            await Task.yield()
            events.append("cancel:\(id)")
            return true
        }, open: { events.append("open") })
        XCTAssertEqual(events, ["cancel:e9", "open"])

        events = []
        await openDecisionDraft(PendingDecision(id: "e10", summary: "选择", options: ["A"]), cancelAutoPick: { _ in
            events.append("cancel")
            return true
        }, open: { events.append("open") })
        XCTAssertEqual(events, ["open"])

        // A failed cancel, or a card the Hub already picked, keeps the sheet shut.
        events = []
        await openDecisionDraft(item, cancelAutoPick: { id in
            events.append("cancel:\(id)")
            return false
        }, open: { events.append("open") })
        XCTAssertEqual(events, ["cancel:e9"])
    }
}
