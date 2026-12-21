import Foundation

/// Persists Live Activity creation/adoption timestamps across app terminations so the 7.5-hour
/// proactive refresh before Apple's 8-hour ActivityKit cap works reliably after process restarts,
/// while flagging activities for proactive foreground renewal after wall-clock rollbacks or
/// corrupt storage recovery.
public final class LiveActivityLifetimeStore: @unchecked Sendable {
    private struct PersistedPayload: Codable {
        var startedAtEpochs: [String: TimeInterval]
        var untrustedAgeIDs: Set<String>
        var lastObservedWallClock: TimeInterval?
    }

    private let defaults: UserDefaults
    private let storageKey: String
    private let lock = NSLock()
    private var startedAtEpochs: [String: TimeInterval]
    private var untrustedAgeIDs: Set<String>
    private var lastObservedWallClock: TimeInterval?
    private var recoveredFromCorruption: Bool

    public static let defaultStorageKey = "duomu.live_activity.started_at.v1"

    public init(
        defaults: UserDefaults = .standard,
        storageKey: String = LiveActivityLifetimeStore.defaultStorageKey
    ) {
        self.defaults = defaults
        self.storageKey = storageKey
        if let data = defaults.data(forKey: storageKey) {
            if let decodedV2 = try? JSONDecoder().decode(PersistedPayload.self, from: data) {
                self.startedAtEpochs = decodedV2.startedAtEpochs
                self.untrustedAgeIDs = decodedV2.untrustedAgeIDs
                self.lastObservedWallClock = decodedV2.lastObservedWallClock
                self.recoveredFromCorruption = false
            } else if let decodedV1 = try? JSONDecoder().decode([String: TimeInterval].self, from: data) {
                self.startedAtEpochs = decodedV1
                self.untrustedAgeIDs = []
                self.lastObservedWallClock = nil
                self.recoveredFromCorruption = false
            } else {
                // Corrupt storage: do not pretend surviving activities have age 0 on adoption.
                self.startedAtEpochs = [:]
                self.untrustedAgeIDs = []
                self.lastObservedWallClock = nil
                self.recoveredFromCorruption = true
            }
        } else {
            self.startedAtEpochs = [:]
            self.untrustedAgeIDs = []
            self.lastObservedWallClock = nil
            self.recoveredFromCorruption = false
        }
    }

    public func recordStarted(id: String, at date: Date = Date()) {
        guard !id.isEmpty else { return }
        lock.withLock {
            observeWallClockLocked(date)
            startedAtEpochs[id] = date.timeIntervalSince1970
            untrustedAgeIDs.remove(id)
            if untrustedAgeIDs.isEmpty {
                recoveredFromCorruption = false
            }
            persistLocked()
        }
    }

    public func recordAdoptedIfMissing(id: String, at date: Date = Date()) {
        guard !id.isEmpty else { return }
        lock.withLock {
            observeWallClockLocked(date)
            guard startedAtEpochs[id] == nil else { return }
            if recoveredFromCorruption {
                untrustedAgeIDs.insert(id)
            } else {
                startedAtEpochs[id] = date.timeIntervalSince1970
            }
            persistLocked()
        }
    }

    public func startedAt(for id: String) -> Date? {
        lock.withLock {
            startedAtEpochs[id].map { Date(timeIntervalSince1970: $0) }
        }
    }

    public func allStartedAt() -> [String: Date] {
        lock.withLock {
            startedAtEpochs.mapValues { Date(timeIntervalSince1970: $0) }
        }
    }

    public func observeWallClock(_ now: Date = Date()) {
        lock.withLock {
            let changed = observeWallClockLocked(now)
            if changed {
                persistLocked()
            }
        }
    }

    public func allUntrustedAgeIDs() -> Set<String> {
        lock.withLock {
            untrustedAgeIDs
        }
    }

    public func remove(id: String) {
        lock.withLock {
            let removedStart = startedAtEpochs.removeValue(forKey: id) != nil
            let removedUntrusted = untrustedAgeIDs.remove(id) != nil
            guard removedStart || removedUntrusted else { return }
            if untrustedAgeIDs.isEmpty {
                recoveredFromCorruption = false
            }
            persistLocked()
        }
    }

    public func prune(keeping activeIDs: Set<String>) {
        lock.withLock {
            let beforeStart = startedAtEpochs.count
            let beforeUntrusted = untrustedAgeIDs.count
            startedAtEpochs = startedAtEpochs.filter { activeIDs.contains($0.key) }
            untrustedAgeIDs = untrustedAgeIDs.filter { activeIDs.contains($0) }
            if untrustedAgeIDs.isEmpty && activeIDs.isEmpty {
                recoveredFromCorruption = false
            }
            if startedAtEpochs.count != beforeStart || untrustedAgeIDs.count != beforeUntrusted {
                persistLocked()
            }
        }
    }

    public func clear() {
        lock.withLock {
            startedAtEpochs.removeAll()
            untrustedAgeIDs.removeAll()
            lastObservedWallClock = nil
            recoveredFromCorruption = false
            defaults.removeObject(forKey: storageKey)
        }
    }

    @discardableResult
    private func observeWallClockLocked(_ now: Date) -> Bool {
        let epoch = now.timeIntervalSince1970
        guard epoch.isFinite && epoch > 0 else { return false }
        if let last = lastObservedWallClock,
           epoch < last - LiveActivityReconciliation.clockRollbackToleranceSeconds {
            // System clock moved backwards: elapsed wall-clock age for all previously recorded
            // activities is no longer trustworthy, so schedule proactive foreground renewal.
            untrustedAgeIDs.formUnion(startedAtEpochs.keys)
            lastObservedWallClock = epoch
            return true
        }
        if lastObservedWallClock == nil || epoch > lastObservedWallClock! {
            lastObservedWallClock = epoch
            return !startedAtEpochs.isEmpty || !untrustedAgeIDs.isEmpty
        }
        return false
    }

    private func persistLocked() {
        if startedAtEpochs.isEmpty && untrustedAgeIDs.isEmpty {
            defaults.removeObject(forKey: storageKey)
        } else {
            let payload = PersistedPayload(
                startedAtEpochs: startedAtEpochs,
                untrustedAgeIDs: untrustedAgeIDs,
                lastObservedWallClock: lastObservedWallClock
            )
            if let data = try? JSONEncoder().encode(payload) {
                defaults.set(data, forKey: storageKey)
            }
        }
    }
}
