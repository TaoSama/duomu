import Foundation
import DuomuCore
#if canImport(ActivityKit) && os(iOS)
import ActivityKit
#endif

/// Manages the ActivityKit Dynamic Island & Lock Screen Live Activity lifecycle:
/// - Subscribes to iOS 17.2+ `pushToStartTokenUpdates` so Hub APNs can remotely start activities
/// - Continuously observes `Activity.activityUpdates` for the entire app lifecycle so remotely
///   started activities (including background wakeups) immediately register their `pushTokenUpdates`
///   and clear Hub registration when ended or dismissed via `activityStateUpdates`
/// - Adopts remote push-to-start activities even with partial/nil scope attributes, while ending
///   mismatched-scope orphan activities and redundant duplicates immediately
/// - Persists activity start timestamps in `LiveActivityLifetimeStore` so 7.5-hour proactive
///   refreshes before Apple's 8-hour hard cap continue working across app terminations
/// - Explicitly notifies `onConfirmedNoActiveActivity` when zero active/pending activities exist
///   (on launch/restart, after terminal state, after failed recreate, or after `endAll`)
@MainActor
final class LiveActivityManager: ObservableObject {
    @Published private(set) var isActivityActive: Bool = false
    @Published private(set) var areActivitiesEnabled: Bool = false

    private let lifetimeStore = LiveActivityLifetimeStore()
    private var tokenHandoff = LiveActivityTokenHandoff()
    private var pushToStartTask: Task<Void, Never>?
    private var activityUpdatesTask: Task<Void, Never>?
    private var activityObservationTasks: [String: (tokenTask: Task<Void, Never>, stateTask: Task<Void, Never>)] = [:]
    private var endingActivityIDs: Set<String> = []
    private var reconciliationRevision = 0

    var onPushToStartToken: ((String) -> Void)?
    var onActivityUpdateToken: ((String, String) -> Void)?
    var onConfirmedNoActiveActivity: (() -> Void)?

    init() {
        refreshAuthorizationStatus()
    }

    deinit {
        pushToStartTask?.cancel()
        activityUpdatesTask?.cancel()
        for entry in activityObservationTasks.values {
            entry.tokenTask.cancel()
            entry.stateTask.cancel()
        }
    }

    /// Sets the active paired Hub `(origin, deviceId)` scope used to gate Live Activity push
    /// token publication so explicit old-Hub orphans or duplicates can never overwrite Hub's
    /// registered `activity_update_token`. Pass `(nil, nil)` when unpaired or in demo mode.
    func setActiveScope(origin: String?, deviceId: String?) {
        reconciliationRevision += 1
        tokenHandoff.setActiveScope(origin: origin, deviceId: deviceId)
    }

    func refreshAuthorizationStatus() {
        #if canImport(ActivityKit) && os(iOS)
        let enabled = ActivityAuthorizationInfo().areActivitiesEnabled
        if areActivitiesEnabled != enabled { areActivitiesEnabled = enabled }
        let aliveIDs = Set(
            Activity<DuomuActivityAttributes>.activities
                .filter { Self.lifecycleState($0.activityState).isAlive }
                .map(\.id)
        )
        let active = !aliveIDs.isEmpty
        if isActivityActive != active { isActivityActive = active }
        lifetimeStore.prune(keeping: aliveIDs)
        #else
        areActivitiesEnabled = false
        isActivityActive = false
        #endif
    }

    func startObservingTokens() {
        #if canImport(ActivityKit) && os(iOS)
        refreshAuthorizationStatus()

        if #available(iOS 17.2, *) {
            pushToStartTask?.cancel()
            pushToStartTask = Task { [weak self] in
                for await tokenData in Activity<DuomuActivityAttributes>.pushToStartTokenUpdates {
                    if Task.isCancelled { break }
                    let hex = tokenData.hexTokenString
                    await MainActor.run {
                        self?.onPushToStartToken?(hex)
                    }
                }
            }
        }

        // Observe all existing ALIVE activities (skipping already-ended/dismissed ones),
        // while delegating token publication exclusively through `tokenHandoff` so explicit
        // old-Hub orphans or duplicates never overwrite the active Hub's update token.
        let aliveActivities = Activity<DuomuActivityAttributes>.activities.filter {
            Self.lifecycleState($0.activityState).isAlive
        }
        let now = Date()
        lifetimeStore.observeWallClock(now)
        let aliveSnapshots = aliveActivities.map { Self.snapshot($0) }
        for existing in aliveActivities {
            lifetimeStore.recordAdoptedIfMissing(id: existing.id, at: now)
            observeActivity(existing, emitCurrentToken: existing.pushToken == nil)
        }
        applyTokenDirective(tokenHandoff.handleDiscoveredActivities(aliveSnapshots))

        // Continuously observe newly created activities, including remote APNs push-to-start wakeups.
        activityUpdatesTask?.cancel()
        activityUpdatesTask = Task { [weak self] in
            for await activity in Activity<DuomuActivityAttributes>.activityUpdates {
                if Task.isCancelled { break }
                await MainActor.run {
                    guard let self else { return }
                    if Self.lifecycleState(activity.activityState).isAlive {
                        self.lifetimeStore.recordAdoptedIfMissing(id: activity.id, at: Date())
                        self.observeActivity(activity, emitCurrentToken: true)
                    }
                }
            }
        }
        #endif
    }

    func reconcile(
        dashboard: Dashboard,
        origin: String,
        deviceId: String,
        liveEnabled: Bool,
        liveRunningEnabled: Bool,
        privacyLockscreen: Bool,
        anomalyEnteredAt: [String: Date],
        allowStartingNew: Bool
    ) async {
        #if canImport(ActivityKit) && os(iOS)
        guard !Task.isCancelled else { return }
        reconciliationRevision += 1
        let revision = reconciliationRevision
        defer { refreshAuthorizationStatus() }
        refreshAuthorizationStatus()
        guard areActivitiesEnabled, liveEnabled else {
            await endAll(immediate: true, notifyIfAlreadyEmpty: false)
            return
        }

        let now = Date()
        lifetimeStore.observeWallClock(now)
        let (plan, contentState) = await Task.detached(priority: .utility) {
            let plan = LiveNoticePolicy.plan(
                dashboard: dashboard,
                liveEnabled: liveEnabled,
                liveRunningEnabled: liveRunningEnabled,
                now: now,
                anomalyEnteredAt: anomalyEnteredAt
            )
            return (plan, LiveNoticePolicy.makeContentState(
                dashboard: dashboard,
                plan: plan,
                privacyLockscreen: privacyLockscreen
            ))
        }.value
        guard revision == reconciliationRevision, !Task.isCancelled else { return }

        let allActivities = Activity<DuomuActivityAttributes>.activities
        let byId = Dictionary(uniqueKeysWithValues: allActivities.map { ($0.id, $0) })
        let snapshots = allActivities.map { Self.snapshot($0) }

        let reconcilePlan = LiveActivityReconciliation.plan(
            activities: snapshots,
            endingIDs: endingActivityIDs,
            expectedOrigin: origin,
            expectedDeviceId: deviceId,
            hasDesiredContent: contentState != nil,
            canWithdrawPrimary: plan.canWithdrawPrimary,
            allowStartingNew: allowStartingNew,
            startedAtByID: lifetimeStore.allStartedAt(),
            untrustedAgeIDs: lifetimeStore.allUntrustedAgeIDs(),
            now: now
        )

        for terminalId in reconcilePlan.terminalIDsToStopObserving {
            stopObservingActivity(id: terminalId)
            lifetimeStore.remove(id: terminalId)
        }

        let idsToEnd = Set(reconcilePlan.orphanIDsToEnd + reconcilePlan.duplicateIDsToEnd)
        await endActivities(ids: idsToEnd)
        guard revision == reconciliationRevision, !Task.isCancelled else { return }

        let content = contentState.map { ActivityContent(state: $0, staleDate: $0.staleDate) }
        var keptPrimarySnapshot: LiveActivitySnapshot?
        var startOutcome: LiveActivityStartOutcome?

        switch reconcilePlan.primaryAction {
        case .none:
            let remainingMatching = currentAliveActivities().map { Self.snapshot($0) }.filter {
                LiveActivityReconciliation.matchesScope(
                    hubOrigin: $0.hubOrigin,
                    deviceId: $0.deviceId,
                    expectedOrigin: origin,
                    expectedDeviceId: deviceId
                )
            }
            keptPrimarySnapshot = LiveActivityReconciliation.rankAliveActivities(
                remainingMatching,
                expectedOrigin: origin,
                expectedDeviceId: deviceId
            ).first

        case .update(let id):
            if let content, let current = byId[id], Self.lifecycleState(current.activityState).isAlive {
                lifetimeStore.recordAdoptedIfMissing(id: id, at: now)
                let existing = current.content
                if content.state.needsUpdate(from: existing.state, now: now) ||
                    (existing.staleDate != existing.state.staleDate && existing.staleDate != content.staleDate) {
                    await current.update(content)
                    guard revision == reconciliationRevision, !Task.isCancelled else { return }
                }
                observeActivity(current, emitCurrentToken: current.pushToken == nil)
                keptPrimarySnapshot = Self.snapshot(current)
            }

        case .recreate(let endingId):
            if let content {
                await endActivities(ids: [endingId])
                guard revision == reconciliationRevision, !Task.isCancelled else { return }
                startOutcome = startNewActivity(origin: origin, deviceId: deviceId, content: content, now: now)
            }

        case .startNew:
            if let content {
                startOutcome = startNewActivity(origin: origin, deviceId: deviceId, content: content, now: now)
            }
        }

        let tokenDirective = tokenHandoff.applyReconcileOutcome(
            origin: origin,
            deviceId: deviceId,
            plan: reconcilePlan,
            keptPrimary: keptPrimarySnapshot,
            startOutcome: startOutcome
        )
        applyTokenDirective(tokenDirective)
        #endif
    }

    /// Returns the IDs of all Live Activities currently tracked by ActivityKit.
    /// Captured synchronously before an unpair/switch `await` so teardown only ends
    /// the outgoing session's activities and never touches a newly paired Hub's activity.
    func currentActivityIDs() -> Set<String> {
        #if canImport(ActivityKit) && os(iOS)
        return Set(Activity<DuomuActivityAttributes>.activities.map(\.id))
        #else
        return []
        #endif
    }

    /// Ends only the Live Activities matching `ids`, leaving any newer session's activities
    /// and observers untouched.
    func endActivities(ids: Set<String>, immediate: Bool = true, notifyIfEmpty: Bool = false) async {
        #if canImport(ActivityKit) && os(iOS)
        let ids = ids.subtracting(endingActivityIDs)
        guard !ids.isEmpty else { return }
        endingActivityIDs.formUnion(ids)
        defer { endingActivityIDs.subtract(ids) }
        for id in ids {
            stopObservingActivity(id: id)
            lifetimeStore.remove(id: id)
        }
        for activity in Activity<DuomuActivityAttributes>.activities where ids.contains(activity.id) {
            await activity.end(nil, dismissalPolicy: immediate ? .immediate : .default)
        }
        refreshAuthorizationStatus()
        if !isActivityActive {
            tokenHandoff.resetAfterEndAll()
            if notifyIfEmpty {
                onConfirmedNoActiveActivity?()
            }
        }
        #endif
    }

    func endAll(immediate: Bool = true, notifyIfAlreadyEmpty: Bool = false) async {
        #if canImport(ActivityKit) && os(iOS)
        reconciliationRevision += 1
        let revision = reconciliationRevision
        let ids = currentActivityIDs().union(activityObservationTasks.keys)
        await endActivities(ids: ids, immediate: immediate)
        guard revision == reconciliationRevision, !isActivityActive else { return }
        lifetimeStore.clear()
        tokenHandoff.resetAfterEndAll()
        if !ids.isEmpty || notifyIfAlreadyEmpty {
            onConfirmedNoActiveActivity?()
        }
        #endif
    }

    #if canImport(ActivityKit) && os(iOS)
    private static func lifecycleState(_ state: ActivityState) -> LiveActivityLifecycleState {
        switch state {
        case .active:
            return .active
        case .stale:
            return .stale
        case .pending:
            return .pending
        case .ended:
            return .ended
        case .dismissed:
            return .dismissed
        @unknown default:
            return .ended
        }
    }

    private func currentAliveActivities() -> [Activity<DuomuActivityAttributes>] {
        Activity<DuomuActivityAttributes>.activities.filter {
            !endingActivityIDs.contains($0.id) && Self.lifecycleState($0.activityState).isAlive
        }
    }

    private static func snapshot(_ activity: Activity<DuomuActivityAttributes>) -> LiveActivitySnapshot {
        LiveActivitySnapshot(
            id: activity.id,
            hubOrigin: activity.attributes.hubOrigin,
            deviceId: activity.attributes.deviceId,
            state: lifecycleState(activity.activityState),
            hasPushToken: activity.pushToken != nil,
            pushTokenHex: activity.pushToken?.hexTokenString
        )
    }

    private func applyTokenDirective(_ directive: LiveActivityTokenDirective) {
        switch directive {
        case .register(let activityId, let tokenHex):
            onActivityUpdateToken?(tokenHex, activityId)
        case .clearOnHub:
            onConfirmedNoActiveActivity?()
        case .noChange:
            break
        }
    }

    private func startNewActivity(
        origin: String,
        deviceId: String,
        content: ActivityContent<DuomuLiveContentState>,
        now: Date
    ) -> LiveActivityStartOutcome {
        let attributes = DuomuActivityAttributes(source: "duomu", hubOrigin: origin, deviceId: deviceId)
        do {
            let activity = try Activity.request(
                attributes: attributes,
                content: content,
                pushType: .token
            )
            lifetimeStore.recordStarted(id: activity.id, at: now)
            isActivityActive = true
            let initialTokenHex = activity.pushToken?.hexTokenString
            observeActivity(activity, emitCurrentToken: initialTokenHex == nil)
            return .startedWithPushToken(
                activityId: activity.id,
                initialTokenHex: initialTokenHex
            )
        } catch {
            // Fall back to local-only Live Activity when APNs push entitlement is unavailable
            // (for example on iOS Simulator or unsigned local builds). The caller explicitly
            // clears any stale Hub `activity_update_token` because `pushType: nil` never emits one.
            do {
                let activity = try Activity.request(
                    attributes: attributes,
                    content: content,
                    pushType: nil
                )
                lifetimeStore.recordStarted(id: activity.id, at: now)
                isActivityActive = true
                observeActivity(activity, emitCurrentToken: false)
                return .startedLocalOnly(activityId: activity.id)
            } catch {
                refreshAuthorizationStatus()
                return .failed
            }
        }
    }

    private func observeActivity(_ activity: Activity<DuomuActivityAttributes>, emitCurrentToken: Bool) {
        let actId = activity.id
        guard activityObservationTasks[actId] == nil, !endingActivityIDs.contains(actId),
              Self.lifecycleState(activity.activityState).isAlive else { return }

        let tokenTask = Task { [weak self] in
            if emitCurrentToken, let existing = activity.pushToken {
                let hex = existing.hexTokenString
                await MainActor.run {
                    self?.handleActivityTokenUpdate(activityId: actId, tokenHex: hex)
                }
            }
            for await tokenData in activity.pushTokenUpdates {
                if Task.isCancelled { break }
                let hex = tokenData.hexTokenString
                await MainActor.run {
                    self?.handleActivityTokenUpdate(activityId: actId, tokenHex: hex)
                }
            }
        }

        let stateTask = Task { [weak self] in
            for await state in activity.activityStateUpdates {
                if Task.isCancelled { break }
                await MainActor.run {
                    self?.handleActivityStateChange(activityId: actId, state: state)
                }
            }
        }

        activityObservationTasks[actId] = (tokenTask: tokenTask, stateTask: stateTask)
        refreshAuthorizationStatus()
    }

    private func handleActivityTokenUpdate(activityId: String, tokenHex: String) {
        let allAlive = currentAliveActivities()
        guard let target = allAlive.first(where: { $0.id == activityId }) else { return }
        let snapshots = allAlive.map { Self.snapshot($0) }
        let targetSnapshot = Self.snapshot(target)
        let directive = tokenHandoff.handleTokenUpdate(
            activity: targetSnapshot,
            tokenHex: tokenHex,
            allAliveActivities: snapshots
        )
        applyTokenDirective(directive)
    }

    private func handleActivityStateChange(activityId: String, state: ActivityState) {
        switch state {
        case .active, .stale, .pending:
            refreshAuthorizationStatus()
        case .ended, .dismissed:
            stopObservingActivity(id: activityId)
            lifetimeStore.remove(id: activityId)
            refreshAuthorizationStatus()
            let remainingAlive = currentAliveActivities()
            let remainingSnapshots = remainingAlive.map { Self.snapshot($0) }
            let directive = tokenHandoff.handleActivityEnded(
                activityId: activityId,
                remainingAlive: remainingSnapshots,
                isExplicitlyEnding: endingActivityIDs.contains(activityId)
            )
            if case .register(let nextId, _) = directive,
               let nextActivity = remainingAlive.first(where: { $0.id == nextId }) {
                observeActivity(nextActivity, emitCurrentToken: false)
            }
            applyTokenDirective(directive)
        @unknown default:
            refreshAuthorizationStatus()
        }
    }

    private func stopObservingActivity(id: String) {
        guard let tasks = activityObservationTasks.removeValue(forKey: id) else { return }
        tasks.tokenTask.cancel()
        tasks.stateTask.cancel()
    }
    #endif
}
