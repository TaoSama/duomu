import Foundation

/// Persists first-seen timestamps of active anomalies per paired Hub scope so the 15-minute
/// exclusive anomaly priority window survives reconnects and app launches.
public final class StateEnteredStore: @unchecked Sendable {
    private let defaults: UserDefaults
    private let lock = NSLock()
    private var boundScope: String?
    private var entries: [String: TimeInterval] = [:]

    private static let scopeKey = "duomu.state_entered.scope"
    private static let entriesKey = "duomu.state_entered.entries"

    public init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
    }

    public func sync(scope: String, activeKeys: Set<String>, now: Date = Date()) -> [String: Date] {
        lock.lock()
        defer { lock.unlock() }

        ensureScopeLocked(scope)
        if Set(entries.keys) != activeKeys {
            let nowEpoch = now.timeIntervalSince1970
            entries = entries.filter { activeKeys.contains($0.key) }
            for key in activeKeys where entries[key] == nil {
                entries[key] = nowEpoch
            }
            persistLocked(scope: scope)
        }
        return entries.mapValues { Date(timeIntervalSince1970: $0) }
    }

    public func clear() {
        lock.lock()
        defer { lock.unlock() }
        boundScope = nil
        entries.removeAll()
        defaults.removeObject(forKey: Self.scopeKey)
        defaults.removeObject(forKey: Self.entriesKey)
    }

    private func ensureScopeLocked(_ scope: String) {
        if boundScope == scope { return }
        boundScope = scope
        entries.removeAll()
        guard defaults.string(forKey: Self.scopeKey) == scope,
              let data = defaults.data(forKey: Self.entriesKey),
              let decoded = try? JSONDecoder().decode([String: TimeInterval].self, from: data)
        else {
            defaults.set(scope, forKey: Self.scopeKey)
            defaults.removeObject(forKey: Self.entriesKey)
            return
        }
        entries = decoded
    }

    private func persistLocked(scope: String) {
        defaults.set(scope, forKey: Self.scopeKey)
        if let data = try? JSONEncoder().encode(entries) {
            defaults.set(data, forKey: Self.entriesKey)
        }
    }
}
