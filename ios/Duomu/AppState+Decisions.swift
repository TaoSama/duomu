import Foundation
import SwiftUI
import Network
import UIKit
import UserNotifications
import WidgetKit
import DuomuCore

extension AppState {
    // MARK: - 4 Native Decision Actions

    func acknowledgeDecision(id: String) async -> DecisionResult {
        await runDecisionAction(.acknowledge(id: id))
    }

    func chooseDecision(id: String, option: String) async -> DecisionResult {
        await runDecisionAction(.choose(id: id, option: option))
    }

    func replyToDecision(id: String, text: String) async -> DecisionResult {
        await runDecisionAction(.writeReply(id: id, text: text))
    }

    func delegateDecisionToDuomu(id: String) async -> DecisionResult {
        await runDecisionAction(.delegateToDuomu(id: id))
    }

    private func runDecisionAction(_ action: DecisionAction) async -> DecisionResult {
        guard let creds = activeCredentials else { return .sessionChanged }
        guard decisionPhases[action.id] == nil else { return .inFlight }

        let gen = sessionGeneration
        let transport = activeTransport
        decisionPhases[action.id] = .checking
        defer {
            if gen == sessionGeneration { decisionPhases.removeValue(forKey: action.id) }
        }

        let isFresh = dashboard.pendingFetchedAt.map {
            Date().timeIntervalSince($0) <= CheckProtocol.freshnessWindowSeconds
        } ?? false

        let runner = CheckProtocol(
            readDecision: { id in
                try await transport.fetchDecisionDetail(creds, id: id)
            },
            refreshPending: { id in
                let pending = try await transport.fetchPending(creds)
                return pending.first(where: { $0.id == id })
            },
            postDecision: { [weak self] act in
                guard await self?.markDecisionSubmitting(act.id, generation: gen) == true else {
                    return false
                }
                try await transport.submitDecision(creds, id: act.id, choice: act.choice, reply: act.trimmedReply)
                return true
            },
            isCurrent: { [weak self] in
                await self?.isGenerationCurrent(gen) ?? false
            }
        )

        do {
            let result = try await runner.run(action: action, fresh: isFresh)
            guard gen == sessionGeneration else { return .sessionChanged }
            if result.isSettled && result != .sessionChanged {
                pendingMutationAt = Date()
                dashboard.pending.removeAll { $0.id == action.id }
                dashboard.otherPending.removeAll { $0.id == action.id }
                scheduleDecisionRefresh(generation: gen, publish: true)
            }
            showDecisionToast(result)
            return result
        } catch let error as HubClientError where error.isUnauthorized {
            await handlePossibleUnauthorized(credentials: creds, generation: gen)
            return .sessionChanged
        } catch {
            guard gen == sessionGeneration else { return .sessionChanged }
            showToast(String(localized: "decision.unverified", defaultValue: "提交状态未确认，请下拉刷新核对"))
            return .unverified
        }
    }

    private func showDecisionToast(_ result: DecisionResult) {
        let message: String? = switch result {
        case .acknowledged: String(localized: "decision.acknowledged", defaultValue: "已标记为已看")
        case .chosen: String(localized: "decision.chosen", defaultValue: "已提交选择")
        case .replied: String(localized: "decision.replied", defaultValue: "已发送回复")
        case .delegated: String(localized: "decision.delegated", defaultValue: "已交给 Duomu 处理")
        case .alreadyClosed: String(localized: "decision.already_closed", defaultValue: "这条已处理完成")
        case .changed: String(localized: "decision.changed", defaultValue: "选项已更新，请重新查看")
        case .stillOpen: String(localized: "decision.still_open", defaultValue: "尚未提交成功，请重试")
        case .unverified: String(localized: "decision.unverified", defaultValue: "状态暂未确认，请刷新查看")
        case .sessionChanged, .inFlight: nil
        }
        if let message { showToast(message) }
    }

    // MARK: - Auto-pick countdown & receipts

    /// Cancels only the Hub-side automatic execution; the decision stays open for manual choice.
    /// The Hub transaction is authoritative: 200 confirms cancellation, 409 means it already settled
    /// (we refresh and let the receipt toast report the outcome). Returns true only when the
    /// countdown was cancelled or the Hub has none to cancel, so a draft may take the card over.
    @discardableResult
    func cancelAutoPick(id: String, silentSuccess: Bool = false) async -> Bool {
        guard let creds = activeCredentials else { return false }
        guard !autoPickCancelInFlight.contains(id) else { return false }
        let gen = sessionGeneration
        autoPickCancelInFlight.insert(id)
        defer {
            if gen == sessionGeneration { autoPickCancelInFlight.remove(id) }
        }

        do {
            try await activeTransport.cancelAutoPick(creds, id: id)
            guard gen == sessionGeneration else { return false }
            pendingMutationAt = Date()
            if let index = dashboard.pending.firstIndex(where: { $0.id == id }) {
                dashboard.pending[index].autoPick = nil
            }
            if let index = dashboard.otherPending.firstIndex(where: { $0.id == id }) {
                dashboard.otherPending[index].autoPick = nil
            }
            scheduleDecisionRefresh(generation: gen, publish: true)
            if !silentSuccess {
                showToast(String(localized: "autopick.cancel.done", defaultValue: "已取消代选，仍会等你手动选择"))
            }
            return true
        } catch let error as HubClientError where error.isConflict {
            // The timer settled first: refresh the authoritative snapshot; receipt polling toasts it.
            scheduleDecisionRefresh(generation: gen, publish: false)
            return false
        } catch let error as HubClientError where error.isNotFoundOrUnsupported {
            // Old Hub without the cancel route cannot schedule auto-pick either; just resync.
            scheduleDecisionRefresh(generation: gen, publish: false)
            return gen == sessionGeneration
        } catch let error as HubClientError where error.isUnauthorized {
            await handlePossibleUnauthorized(credentials: creds, generation: gen)
            return false
        } catch {
            guard gen == sessionGeneration else { return false }
            showToast(String(localized: "autopick.cancel.failed", defaultValue: "取消代选失败，请检查网络后重试"))
            return false
        }
    }

    private func scheduleDecisionRefresh(generation: Int, publish: Bool) {
        Task { @MainActor [weak self] in
            guard let self, generation == self.sessionGeneration else { return }
            if publish {
                await self.persistAndPublishSurfaces(allowStartingLiveActivity: self.isInForeground)
            }
            guard generation == self.sessionGeneration else { return }
            await self.syncNow(allowStartingLiveActivity: self.isInForeground, followUpIfInFlight: true)
        }
    }

    func pollAutoPickReceipts(credentials creds: HubCredentials, generation gen: Int) async {
        guard !autoPickPollInFlight else { return }
        autoPickPollInFlight = true
        defer { autoPickPollInFlight = false }

        do {
            let receipts = try await autoPickPoller.poll(
                scope: creds.scope,
                credentials: creds,
                source: activeTransport
            )
            guard gen == sessionGeneration else { return }
            presentAutoPickReceipts(receipts)
        } catch let error as HubClientError where error.isUnauthorized {
            await handlePossibleUnauthorized(credentials: creds, generation: gen)
        } catch is CancellationError {
            return
        } catch {
            if HubClient.isCancellationError(error) || Task.isCancelled { return }
            // Cursor is only advanced after a successful page, so the next sync retries.
            // Throttle the user-visible error so a flaky endpoint cannot spam the toast.
            let now = Date()
            if now.timeIntervalSince(lastAutoPickPollErrorToastAt) > 30 {
                lastAutoPickPollErrorToastAt = now
                showToast(String(localized: "autopick.receipts.failed", defaultValue: "代选结果同步失败，将稍后重试"))
            }
        }
    }

    private func presentAutoPickReceipts(_ receipts: [AutoPickReceipt]) {
        guard !receipts.isEmpty else { return }
        if receipts.count == 1, let receipt = receipts.first {
            let choice = AutoPickToastChoice.label(receipt.choice)
            showToast(String(
                format: String(localized: "autopick.receipt.toast", defaultValue: "Duomu 已按推荐选择：%@"),
                choice
            ))
        } else {
            showToast(String(
                format: String(localized: "autopick.receipt.batch_toast", defaultValue: "Duomu 已按推荐完成 %d 项选择"),
                receipts.count
            ))
        }
    }

    private func markDecisionSubmitting(_ id: String, generation: Int) -> Bool {
        guard generation == sessionGeneration else { return false }
        decisionPhases[id] = .submitting
        return true
    }

    private func isGenerationCurrent(_ generation: Int) -> Bool {
        sessionGeneration == generation
    }

    func currentSessionGeneration() -> Int {
        sessionGeneration
    }
}
