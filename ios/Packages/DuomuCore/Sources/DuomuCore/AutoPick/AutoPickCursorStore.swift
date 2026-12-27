import Foundation

/// Per-Hub (`origin|deviceId` scope) sync state for the bounded auto-pick receipt log.
public protocol AutoPickCursorStorage: Sendable {
    /// High-water mark persisted after bootstrap / paging. `nil` means this Hub has never
    /// completed the cursor initialization call.
    func cursor(forScope scope: String) -> Int?
    func saveCursor(_ cursor: Int, scope: String)
    /// Decision IDs already surfaced as toasts (or seen in a fetched page), for dedupe.
    func seenDecisionIDs(scope: String) -> Set<String>
    func markDecisionIDsSeen(_ ids: [String], scope: String)
    /// Drops all scopes (unpair / reset).
    func reset()
}

/// UserDefaults-backed cursor store. The blob is tiny and app-process only (the widget never
/// reads auto-pick cursors), so `.standard` is sufficient and avoids App Group privacy APIs.
public final class UserDefaultsAutoPickCursorStore: AutoPickCursorStorage, @unchecked Sendable {
    private struct ScopeState: Codable, Sendable {
        var cursor: Int?
        var seen: [String]
    }

    private static let storageKey = "duomu.auto_pick.receipt_sync.v1"
    private static let maxSeenIDs = 300

    private let defaults: UserDefaults
    private let lock = NSLock()
    private var states: [String: ScopeState] = [:]

    public init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        if let data = defaults.data(forKey: Self.storageKey),
           let decoded = try? JSONDecoder().decode([String: ScopeState].self, from: data) {
            states = decoded
        }
    }

    public func cursor(forScope scope: String) -> Int? {
        lock.withLock { states[scope]?.cursor }
    }

    public func saveCursor(_ cursor: Int, scope: String) {
        lock.lock()
        defer { lock.unlock() }
        var state = states[scope] ?? ScopeState(cursor: nil, seen: [])
        state.cursor = max(state.cursor ?? 0, cursor)
        states[scope] = state
        persistLocked()
    }

    public func seenDecisionIDs(scope: String) -> Set<String> {
        lock.withLock { Set(states[scope]?.seen ?? []) }
    }

    public func markDecisionIDsSeen(_ ids: [String], scope: String) {
        guard !ids.isEmpty else { return }
        lock.lock()
        defer { lock.unlock() }
        var state = states[scope] ?? ScopeState(cursor: nil, seen: [])
        var seen = state.seen
        let existing = Set(seen)
        for id in ids where !existing.contains(id) {
            seen.append(id)
        }
        if seen.count > Self.maxSeenIDs {
            seen = Array(seen.suffix(Self.maxSeenIDs))
        }
        state.seen = seen
        states[scope] = state
        persistLocked()
    }

    public func reset() {
        lock.lock()
        defer { lock.unlock() }
        states.removeAll()
        defaults.removeObject(forKey: Self.storageKey)
    }

    private func persistLocked() {
        guard let data = try? JSONEncoder().encode(states) else { return }
        defaults.set(data, forKey: Self.storageKey)
    }
}

/// In-memory store for unit tests and previews.
public final class InMemoryAutoPickCursorStore: AutoPickCursorStorage, @unchecked Sendable {
    private let lock = NSLock()
    private var cursors: [String: Int] = [:]
    private var seen: [String: Set<String>] = [:]

    public init() {}

    public func cursor(forScope scope: String) -> Int? {
        lock.withLock { cursors[scope] }
    }

    public func saveCursor(_ cursor: Int, scope: String) {
        lock.lock()
        defer { lock.unlock() }
        cursors[scope] = max(cursors[scope] ?? 0, cursor)
    }

    public func seenDecisionIDs(scope: String) -> Set<String> {
        lock.withLock { seen[scope] ?? [] }
    }

    public func markDecisionIDsSeen(_ ids: [String], scope: String) {
        lock.lock()
        defer { lock.unlock() }
        seen[scope, default: []].formUnion(ids)
    }

    public func reset() {
        lock.lock()
        defer { lock.unlock() }
        cursors.removeAll()
        seen.removeAll()
    }
}
