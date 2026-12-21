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
    private var pushToStartTask: Task<Void, Never>?
    private var activityUpdatesTask: Task<Void, Never>?
    private var activityObservationTasks: [String: (tokenTask: Task<Void, Never>, stateTask: Task<Void, Never>)] = [:]
    private var endingActivityIDs: Set<String> = []

    var onPushToStartToken: ((String) -> Void)?
    var onActivityUpdateToken: ((String?, String?) -> Void)?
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

    func refreshAuthorizationStatus() {
        #if canImport(ActivityKit) && os(iOS)
        areActivitiesEnabled = ActivityAuthorizationInfo().areActivitiesEnabled
        let aliveIDs = Set(
            Activity<DuomuActivityAttributes>.activities
                .filter { Self.lifecycleState($0.activityState).isAlive }
                .map(\.id)
        )
        isActivityActive = !aliveIDs.isEmpty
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

        // Observe all existing ALIVE activities immediately (skipping already-ended/dismissed ones),
        // or confirm none exist so Hub clears any stale update token from a previous process.
        let aliveActivities = Activity<DuomuActivityAttributes>.activities.filter {
            Self.lifecycleState($0.activityState).isAlive
        }
        let now = Date()
        for existing in aliveActivities {
            lifetimeStore.recordAdoptedIfMissing(id: existing.id, at: now)
            observeActivity(existing)
        }
        if aliveActivities.isEmpty {
            onConfirmedNoActiveActivity?()
        }

        // Continuously observe newly created activities, including remote APNs push-to-start wakeups.
        activityUpdatesTask?.cancel()
        activityUpdatesTask = Task { [weak self] in
            for await activity in Activity<DuomuActivityAttributes>.activityUpdates {
                if Task.isCancelled { break }
                await MainActor.run {
                    guard let self else { return }
                    if Self.lifecycleState(activity.activityState).isAlive {
                        self.lifetimeStore.recordAdoptedIfMissing(id: activity.id, at: Date())
                        self.observeActivity(activity)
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
        refreshAuthorizationStatus()
        guard areActivitiesEnabled, liveEnabled else {
            await endAll(immediate: true, notifyIfAlreadyEmpty: false)
            return
        }

        let now = Date()
        let plan = LiveNoticePolicy.plan(
            dashboard: dashboard,
            liveEnabled: liveEnabled,
            liveRunningEnabled: liveRunningEnabled,
            now: now,
            anomalyEnteredAt: anomalyEnteredAt
        )
        let contentState = LiveNoticePolicy.makeContentState(
            dashboard: dashboard,
            plan: plan,
            privacyLockscreen: privacyLockscreen
        )

        let allActivities = Activity<DuomuActivityAttributes>.activities
        let byId = Dictionary(uniqueKeysWithValues: allActivities.map { ($0.id, $0) })
        let snapshots = allActivities.map { activity in
            LiveActivitySnapshot(
                id: activity.id,
                hubOrigin: activity.attributes.hubOrigin,
                deviceId: activity.attributes.deviceId,
                state: Self.lifecycleState(activity.activityState),
                hasPushToken: activity.pushToken != nil
            )
        }

        let reconcilePlan = LiveActivityReconciliation.plan(
            activities: snapshots,
            endingIDs: endingActivityIDs,
            expectedOrigin: origin,
            expectedDeviceId: deviceId,
            hasDesiredContent: contentState != nil,
            canWithdrawPrimary: plan.canWithdrawPrimary,
            allowStartingNew: allowStartingNew,
            startedAtByID: lifetimeStore.allStartedAt(),
            now: now
        )

        for terminalId in reconcilePlan.terminalIDsToStopObserving {
            stopObservingActivity(id: terminalId)
            lifetimeStore.remove(id: terminalId)
        }

        let idsToEndNow = reconcilePlan.orphanIDsToEnd + reconcilePlan.duplicateIDsToEnd
        if !idsToEndNow.isEmpty {
            let endSet = Set(idsToEndNow)
            endingActivityIDs.formUnion(endSet)
            defer { endingActivityIDs.subtract(endSet) }
            for id in idsToEndNow {
                stopObservingActivity(id: id)
                lifetimeStore.remove(id: id)
                if let activity = byId[id] {
                    await activity.end(nil, dismissalPolicy: .immediate)
                }
            }
        }

        let content = contentState.map { ActivityContent(state: $0, staleDate: $0.staleDate) }
        switch reconcilePlan.primaryAction {
        case .none:
            refreshAuthorizationStatus()
            if reconcilePlan.shouldConfirmNoActiveActivity && !isActivityActive {
                onConfirmedNoActiveActivity?()
            }

        case .update(let id):
            guard let content, let current = byId[id] else {
                refreshAuthorizationStatus()
                return
            }
            lifetimeStore.recordAdoptedIfMissing(id: current.id, at: now)
            await current.update(content)
            observeActivity(current)
            refreshAuthorizationStatus()

        case .recreate(let endingId):
            guard let content else {
                refreshAuthorizationStatus()
                return
            }
            endingActivityIDs.insert(endingId)
            stopObservingActivity(id: endingId)
            lifetimeStore.remove(id: endingId)
            if let current = byId[endingId] {
                await current.end(content, dismissalPolicy: .immediate)
            }
            endingActivityIDs.remove(endingId)
            let started = await startNewActivity(origin: origin, deviceId: deviceId, content: content, now: now)
            if !started {
                refreshAuthorizationStatus()
                if !isActivityActive {
                    onConfirmedNoActiveActivity?()
                }
            }

        case .startNew:
            guard let content else {
                refreshAuthorizationStatus()
                return
            }
            _ = await startNewActivity(origin: origin, deviceId: deviceId, content: content, now: now)
        }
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
        if !isActivityActive && notifyIfEmpty {
            onConfirmedNoActiveActivity?()
        }
        #endif
    }

    func endAll(immediate: Bool = true, notifyIfAlreadyEmpty: Bool = false) async {
        #if canImport(ActivityKit) && os(iOS)
        let allActivities = Activity<DuomuActivityAttributes>.activities
        let hadActivities = !allActivities.isEmpty || !activityObservationTasks.isEmpty
        let allIDs = Set(allActivities.map(\.id))
        endingActivityIDs.formUnion(allIDs)
        defer { endingActivityIDs.subtract(allIDs) }
        for id in Array(activityObservationTasks.keys) {
            stopObservingActivity(id: id)
        }
        for activity in allActivities {
            await activity.end(nil, dismissalPolicy: immediate ? .immediate : .default)
        }
        lifetimeStore.clear()
        isActivityActive = false
        if hadActivities || notifyIfAlreadyEmpty {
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

    @discardableResult
    private func startNewActivity(
        origin: String,
        deviceId: String,
        content: ActivityContent<DuomuLiveContentState>,
        now: Date
    ) async -> Bool {
        let attributes = DuomuActivityAttributes(source: "duomu", hubOrigin: origin, deviceId: deviceId)
        do {
            let activity = try Activity.request(
                attributes: attributes,
                content: content,
                pushType: .token
            )
            lifetimeStore.recordStarted(id: activity.id, at: now)
            isActivityActive = true
            observeActivity(activity)
            return true
        } catch {
            // Fall back to local-only Live Activity when APNs push entitlement is unavailable
            // (for example on iOS Simulator or unsigned local builds).
            do {
                let activity = try Activity.request(
                    attributes: attributes,
                    content: content,
                    pushType: nil
                )
                lifetimeStore.recordStarted(id: activity.id, at: now)
                isActivityActive = true
                observeActivity(activity)
                return true
            } catch {
                refreshAuthorizationStatus()
                return false
            }
        }
    }

    private func observeActivity(_ activity: Activity<DuomuActivityAttributes>) {
        let actId = activity.id
        guard activityObservationTasks[actId] == nil else { return }

        let tokenTask = Task { [weak self] in
            if let existing = activity.pushToken {
                await MainActor.run {
                    self?.onActivityUpdateToken?(existing.hexTokenString, actId)
                }
            }
            for await tokenData in activity.pushTokenUpdates {
                if Task.isCancelled { break }
                let hex = tokenData.hexTokenString
                await MainActor.run {
                    self?.onActivityUpdateToken?(hex, actId)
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

    private func handleActivityStateChange(activityId: String, state: ActivityState) {
        switch state {
        case .active, .stale, .pending:
            refreshAuthorizationStatus()
        case .ended, .dismissed:
            stopObservingActivity(id: activityId)
            lifetimeStore.remove(id: activityId)
            refreshAuthorizationStatus()
            if let remaining = Activity<DuomuActivityAttributes>.activities.first(where: { Self.lifecycleState($0.activityState).isAlive }) {
                observeActivity(remaining)
                if let token = remaining.pushToken {
                    onActivityUpdateToken?(token.hexTokenString, remaining.id)
                }
            } else if !endingActivityIDs.contains(activityId) {
                onConfirmedNoActiveActivity?()
            }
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
