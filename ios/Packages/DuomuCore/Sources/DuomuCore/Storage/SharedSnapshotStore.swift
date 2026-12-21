import Foundation
#if canImport(Darwin)
import Darwin
#elseif canImport(Glibc)
import Glibc
#endif

public struct SharedDashboardSnapshot: Codable, Equatable, Sendable {
    public let dashboard: Dashboard
    public let origin: String?
    public let deviceId: String?
    public let isDemoMode: Bool
    public let privacyLockscreen: Bool
    public let liveActivityEnabled: Bool
    public let liveRunningEnabled: Bool
    public let syncStatus: SyncStatus
    public let savedAt: Date

    public init(
        dashboard: Dashboard,
        origin: String?,
        deviceId: String? = nil,
        isDemoMode: Bool,
        privacyLockscreen: Bool = true,
        liveActivityEnabled: Bool = true,
        liveRunningEnabled: Bool = true,
        syncStatus: SyncStatus,
        savedAt: Date = Date()
    ) {
        self.dashboard = dashboard
        self.origin = origin
        self.deviceId = deviceId
        self.isDemoMode = isDemoMode
        self.privacyLockscreen = privacyLockscreen
        self.liveActivityEnabled = liveActivityEnabled
        self.liveRunningEnabled = liveRunningEnabled
        self.syncStatus = syncStatus
        self.savedAt = savedAt
    }

    enum CodingKeys: String, CodingKey {
        case dashboard
        case origin
        case deviceId
        case isDemoMode
        case privacyLockscreen
        case liveActivityEnabled
        case liveRunningEnabled
        case syncStatus
        case savedAt
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.dashboard = try c.decode(Dashboard.self, forKey: .dashboard)
        self.origin = try c.decodeIfPresent(String.self, forKey: .origin)
        self.deviceId = try c.decodeIfPresent(String.self, forKey: .deviceId)
        self.isDemoMode = try c.decodeIfPresent(Bool.self, forKey: .isDemoMode) ?? false
        // Fail closed for lock-screen privacy if an older snapshot lacks the field.
        self.privacyLockscreen = try c.decodeIfPresent(Bool.self, forKey: .privacyLockscreen) ?? true
        self.liveActivityEnabled = try c.decodeIfPresent(Bool.self, forKey: .liveActivityEnabled) ?? true
        self.liveRunningEnabled = try c.decodeIfPresent(Bool.self, forKey: .liveRunningEnabled) ?? true
        self.syncStatus = try c.decodeIfPresent(SyncStatus.self, forKey: .syncStatus) ?? .unpaired
        self.savedAt = try c.decodeIfPresent(Date.self, forKey: .savedAt) ?? Date()
    }
}

/// Secondary App Group `UserDefaults` backing for fail-closed lock-screen privacy.
/// Declared under Required Reason `1C8F.1` in both `Duomu` and `DuomuWidgets`
/// `PrivacyInfo.xcprivacy` manifests.
public protocol SharedPrivacyDefaultsBacking: Sendable {
    func readLockscreenPrivacy() -> Bool?
    @discardableResult
    func writeLockscreenPrivacy(_ enabled: Bool) -> Bool
}

public struct AppGroupPrivacyDefaultsBacking: SharedPrivacyDefaultsBacking, Sendable {
    public let suiteName: String
    public let key: String

    public init(suiteName: String, key: String = "duomu.lockscreen_privacy_enabled.v1") {
        self.suiteName = suiteName
        self.key = key
    }

    public func readLockscreenPrivacy() -> Bool? {
        guard let defaults = UserDefaults(suiteName: suiteName) else { return nil }
        return defaults.object(forKey: key) as? Bool
    }

    @discardableResult
    public func writeLockscreenPrivacy(_ enabled: Bool) -> Bool {
        guard let defaults = UserDefaults(suiteName: suiteName) else { return false }
        defaults.set(enabled, forKey: key)
        return (defaults.object(forKey: key) as? Bool) == enabled
    }
}

/// Explicit persistence result for lock-screen privacy updates so callers (such as `AppState`)
/// never optimistically show "hidden" when a stale readable `false` file survives total I/O failure.
public enum LockscreenPrivacySaveOutcome: Equatable, Sendable {
    /// Primary JSON store (and App Group defaults barrier when configured) persisted cleanly.
    case persisted(effective: Bool)
    /// Primary JSON write failed while enabling privacy, BUT fail-closed enforcement succeeded
    /// (old `false` file was removed/truncated and/or App Group defaults locked `true`), so
    /// Widgets are guaranteed to read `true` (hidden).
    case enforcedFailClosed
    /// Persistence failed and the requested state could not be guaranteed; `effective` reflects
    /// the exact value Widgets will actually read.
    case failed(effective: Bool)

    public var isFullyPersisted: Bool {
        if case .persisted = self { return true }
        return false
    }

    public var effectivePrivacyEnabled: Bool {
        switch self {
        case .persisted(let effective):
            return effective
        case .enforcedFailClosed:
            return true
        case .failed(let effective):
            return effective
        }
    }
}

/// Pure UI/preference reconciliation decision for toggling lock-screen privacy.
public struct LockscreenPrivacyToggleDecision: Equatable, Sendable {
    public enum Feedback: Equatable, Sendable {
        case none
        case enforcedFailClosedWarning
        case enableFailedRolledBack
        case disableFailedKeptHidden
    }

    public let appliedPreference: Bool
    public let didRollback: Bool
    public let feedback: Feedback

    public init(appliedPreference: Bool, didRollback: Bool, feedback: Feedback) {
        self.appliedPreference = appliedPreference
        self.didRollback = didRollback
        self.feedback = feedback
    }

    public static func resolve(
        requested: Bool,
        outcome: LockscreenPrivacySaveOutcome
    ) -> LockscreenPrivacyToggleDecision {
        let effective = outcome.effectivePrivacyEnabled
        if effective != requested {
            return LockscreenPrivacyToggleDecision(
                appliedPreference: effective,
                didRollback: true,
                feedback: requested ? .enableFailedRolledBack : .disableFailedKeptHidden
            )
        }
        if case .enforcedFailClosed = outcome {
            return LockscreenPrivacyToggleDecision(
                appliedPreference: true,
                didRollback: false,
                feedback: .enforcedFailClosedWarning
            )
        }
        return LockscreenPrivacyToggleDecision(
            appliedPreference: effective,
            didRollback: false,
            feedback: .none
        )
    }
}

/// Dedicated App Group lock-screen privacy store with fail-closed dual insurance:
/// - Primary JSON file (`shared-privacy.json`) written EXCLUSIVELY by the main app's
///   Settings / `AppState` so background Widget or Live Activity quick-ack intents can
///   NEVER overwrite a user's lock-screen privacy preference with a stale value.
/// - Secondary App Group `UserDefaults` barrier (`1C8F.1`) so even if `remove`, `truncate`,
///   and atomic JSON write all fail (e.g. `EACCES`), Widgets still read `true` (hidden).
/// - If every persistence path fails and a stale `false` remains readable, reports
///   `.failed(effective: false)` so `AppState` rolls back the UI toggle and alerts the user.
public final class SharedPrivacyStore: @unchecked Sendable {
    private struct Payload: Codable {
        let lockscreenPrivacyEnabled: Bool
        let updatedAt: Date
    }

    public typealias AtomicWriter = @Sendable (Data, URL) throws -> Void
    public typealias FileRemover = @Sendable (URL) throws -> Void
    public typealias FileTruncator = @Sendable (URL) -> Bool

    private let fileURL: URL
    private let lockURL: URL
    private let inProcessLock = NSLock()
    private let writer: AtomicWriter
    private let remover: FileRemover
    private let truncator: FileTruncator
    private let defaultsBacking: SharedPrivacyDefaultsBacking?

    public init(
        appGroupID: String = DuomuRuntimeConfig.appGroupID,
        filename: String = "shared-privacy.json",
        writer: @escaping AtomicWriter = SharedPrivacyStore.defaultAtomicWriter,
        remover: @escaping FileRemover = SharedPrivacyStore.defaultFileRemover,
        truncator: @escaping FileTruncator = SharedPrivacyStore.defaultFileTruncator,
        defaultsBacking: SharedPrivacyDefaultsBacking? = nil
    ) {
        let baseURL = SharedSnapshotStore.resolveContainerURL(appGroupID: appGroupID)
        self.fileURL = baseURL.appendingPathComponent(filename)
        self.lockURL = baseURL.appendingPathComponent("\(filename).lock")
        self.writer = writer
        self.remover = remover
        self.truncator = truncator
        self.defaultsBacking = defaultsBacking ?? AppGroupPrivacyDefaultsBacking(suiteName: appGroupID)
    }

    public init(
        fileURL: URL,
        writer: @escaping AtomicWriter = SharedPrivacyStore.defaultAtomicWriter
    ) {
        self.fileURL = fileURL
        self.lockURL = fileURL.appendingPathExtension("lock")
        self.writer = writer
        self.remover = SharedPrivacyStore.defaultFileRemover
        self.truncator = SharedPrivacyStore.defaultFileTruncator
        self.defaultsBacking = nil
    }

    public init(
        fileURL: URL,
        defaultsBacking: SharedPrivacyDefaultsBacking?,
        writer: @escaping AtomicWriter = SharedPrivacyStore.defaultAtomicWriter,
        remover: @escaping FileRemover = SharedPrivacyStore.defaultFileRemover,
        truncator: @escaping FileTruncator = SharedPrivacyStore.defaultFileTruncator
    ) {
        self.fileURL = fileURL
        self.lockURL = fileURL.appendingPathExtension("lock")
        self.writer = writer
        self.remover = remover
        self.truncator = truncator
        self.defaultsBacking = defaultsBacking
    }

    public static let defaultAtomicWriter: AtomicWriter = { data, url in
        try data.write(to: url, options: .atomic)
    }

    public static let defaultFileRemover: FileRemover = { url in
        try FileManager.default.removeItem(at: url)
    }

    public static let defaultFileTruncator: FileTruncator = { url in
        guard truncate(url.path, 0) == 0 else { return false }
        let attrs = try? FileManager.default.attributesOfItem(atPath: url.path)
        if let size = attrs?[.size] as? NSNumber {
            return size.int64Value == 0
        }
        return true
    }

    /// Reads the authoritative lock-screen privacy preference.
    /// Fails closed (`true`, hide sensitive text) if the App Group defaults barrier is `true`,
    /// or if the JSON file is absent, empty, unreadable, or corrupt.
    public func loadLockscreenPrivacy() -> Bool {
        withFileLock {
            loadLockscreenPrivacyUnlocked()
        }
    }

    /// Exclusively called by the main app when initializing or changing Settings.
    /// Returns `true` only if cleanly persisted; see `saveLockscreenPrivacyWithOutcome(_:)` for
    /// full fail-closed vs total-failure discrimination.
    @discardableResult
    public func saveLockscreenPrivacy(_ enabled: Bool) -> Bool {
        saveLockscreenPrivacyWithOutcome(enabled).isFullyPersisted
    }

    /// Persists lock-screen privacy and returns the explicit outcome plus the verified
    /// effective value that Widgets will read.
    public func saveLockscreenPrivacyWithOutcome(_ enabled: Bool) -> LockscreenPrivacySaveOutcome {
        withFileLock {
            if enabled {
                let defaultsEnforced: Bool
                if let defaultsBacking {
                    defaultsEnforced = defaultsBacking.writeLockscreenPrivacy(true)
                        && (defaultsBacking.readLockscreenPrivacy() == true)
                } else {
                    defaultsEnforced = false
                }

                let fileInvalidated = invalidateExistingFileUnlocked()

                let encoder = JSONEncoder()
                encoder.dateEncodingStrategy = .iso8601
                let fileWritten: Bool
                if let data = try? encoder.encode(Payload(lockscreenPrivacyEnabled: true, updatedAt: Date())) {
                    let dir = fileURL.deletingLastPathComponent()
                    do {
                        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
                        try writer(data, fileURL)
                        fileWritten = true
                    } catch {
                        fileWritten = false
                    }
                } else {
                    fileWritten = false
                }

                let effective = loadLockscreenPrivacyUnlocked()
                if fileWritten && effective {
                    return .persisted(effective: true)
                }
                if (defaultsEnforced || fileInvalidated) && effective {
                    return .enforcedFailClosed
                }
                return .failed(effective: effective)
            } else {
                let encoder = JSONEncoder()
                encoder.dateEncodingStrategy = .iso8601
                guard let data = try? encoder.encode(Payload(lockscreenPrivacyEnabled: false, updatedAt: Date())) else {
                    return .failed(effective: loadLockscreenPrivacyUnlocked())
                }
                let dir = fileURL.deletingLastPathComponent()
                let fileWritten: Bool
                do {
                    try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
                    try writer(data, fileURL)
                    fileWritten = true
                } catch {
                    fileWritten = false
                }

                guard fileWritten else {
                    return .failed(effective: loadLockscreenPrivacyUnlocked())
                }

                if let defaultsBacking {
                    let defaultsCleared = defaultsBacking.writeLockscreenPrivacy(false)
                        && (defaultsBacking.readLockscreenPrivacy() == false)
                    guard defaultsCleared else {
                        return .failed(effective: loadLockscreenPrivacyUnlocked())
                    }
                }

                let effective = loadLockscreenPrivacyUnlocked()
                return effective == false ? .persisted(effective: false) : .failed(effective: effective)
            }
        }
    }

    private func loadLockscreenPrivacyUnlocked() -> Bool {
        if let defaultsBacking, defaultsBacking.readLockscreenPrivacy() == true {
            return true
        }
        guard let data = try? Data(contentsOf: fileURL), !data.isEmpty else { return true }
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        return (try? decoder.decode(Payload.self, from: data).lockscreenPrivacyEnabled) ?? true
    }

    private func invalidateExistingFileUnlocked() -> Bool {
        guard FileManager.default.fileExists(atPath: fileURL.path) else { return true }
        do {
            try remover(fileURL)
            return true
        } catch {
            if !FileManager.default.fileExists(atPath: fileURL.path) {
                return true
            }
            // Fallback if unlink fails: truncate in place to 0 bytes and verify success.
            return truncator(fileURL)
        }
    }

    private func withFileLock<T>(_ body: () -> T) -> T {
        SharedFileLock.withLock(inProcessLock: inProcessLock, lockURL: lockURL, body)
    }
}

/// Lock-screen redaction and cross-Hub scope validation helpers shared by widgets,
/// Live Activities, and main-app intents.
public enum MailboxPrivacy {
    /// Returns the secondary text for the lock-screen rectangular widget.
    /// When `privacyLockscreen` is enabled (the default), strictly returns counts only
    /// and never exposes decision summaries, task titles, or worker names.
    public static func accessoryBodyText(dashboard: Dashboard, privacyLockscreen: Bool) -> String {
        let counts = dashboard.statusCounts
        if privacyLockscreen {
            return "待回复 \(counts.awaitingReply) · 进行中 \(counts.inProgress) · 完成 \(counts.completedToday)"
        }
        if let first = dashboard.pending.first {
            let headline = ChoiceLabels.decisionHeadline(
                summary: first.summary,
                taskTitle: first.taskTitle,
                task: first.task
            )
            if !headline.isEmpty {
                return headline
            }
        }
        return "进行中 \(counts.inProgress) · 今日完成 \(counts.completedToday)"
    }
}

public enum QuickAckScopeTarget: Equatable, Sendable {
    case hub(HubCredentials)
    case demo(SharedDashboardSnapshot)
    case rejected
}

public enum QuickAckScopeGuard {
    /// Validates that a widget or Live Activity quick-ack intent still belongs to the
    /// currently active Hub and paired device before submitting any network request
    /// or committing any refreshed snapshot. Fails closed when scope metadata is absent
    /// or mismatched.
    public static func resolve(
        expectedOrigin: String,
        expectedDeviceId: String,
        activeCredentials: HubCredentials?,
        cachedSnapshot: SharedDashboardSnapshot?
    ) -> QuickAckScopeTarget {
        let normalizedOrigin = expectedOrigin.trimmingCharacters(in: .whitespacesAndNewlines)
        let normalizedDeviceId = expectedDeviceId.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !normalizedOrigin.isEmpty else { return .rejected }

        if let creds = activeCredentials {
            guard !normalizedDeviceId.isEmpty else { return .rejected }
            guard creds.origin == normalizedOrigin, creds.deviceId == normalizedDeviceId else {
                return .rejected
            }
            return .hub(creds)
        }

        if normalizedOrigin == DemoHubClient.demoOrigin,
           let cached = cachedSnapshot,
           cached.isDemoMode,
           cached.origin == DemoHubClient.demoOrigin {
            return .demo(cached)
        }

        return .rejected
    }
}

/// Persists dashboard snapshots as an atomic JSON file inside the App Group container directory,
/// coordinated across App and Widget processes with an exclusive lock file.
/// Avoids shared `UserDefaults(suiteName:)` in the Widget Extension so `DuomuWidgets` stays
/// strictly compliant with Apple Privacy Manifest Required Reason APIs.
public final class SharedSnapshotStore: @unchecked Sendable {
    private let fileURL: URL
    private let lockURL: URL
    private let inProcessLock = NSLock()

    static func resolveContainerURL(appGroupID: String) -> URL {
        if let containerURL = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: appGroupID) {
            return containerURL
        }
        return FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
            ?? FileManager.default.temporaryDirectory
    }

    public init(appGroupID: String = DuomuRuntimeConfig.appGroupID, filename: String = "shared-dashboard.json") {
        let baseURL = Self.resolveContainerURL(appGroupID: appGroupID)
        self.fileURL = baseURL.appendingPathComponent(filename)
        self.lockURL = baseURL.appendingPathComponent("\(filename).lock")
    }

    public init(fileURL: URL) {
        self.fileURL = fileURL
        self.lockURL = fileURL.appendingPathExtension("lock")
    }

    public func load() -> SharedDashboardSnapshot? {
        withFileLock {
            loadUnlocked()
        }
    }

    public func save(_ snapshot: SharedDashboardSnapshot) {
        withFileLock {
            saveUnlocked(snapshot)
        }
    }

    /// Re-validates the active session scope inside the same exclusive lock boundary as the
    /// snapshot write so a delayed background response from an old Hub or pre-unpair session
    /// can never overwrite a new Hub's snapshot or resurrect a cleared snapshot.
    @discardableResult
    public func saveIfScopeMatches(
        _ snapshot: SharedDashboardSnapshot,
        expectedOrigin: String,
        expectedDeviceId: String,
        currentCredentials: () -> HubCredentials?
    ) -> Bool {
        withFileLock {
            let target = QuickAckScopeGuard.resolve(
                expectedOrigin: expectedOrigin,
                expectedDeviceId: expectedDeviceId,
                activeCredentials: currentCredentials(),
                cachedSnapshot: loadUnlocked()
            )
            switch target {
            case .hub(let creds):
                guard !snapshot.isDemoMode,
                      snapshot.origin == creds.origin,
                      snapshot.deviceId == creds.deviceId else {
                    return false
                }
                saveUnlocked(snapshot)
                return true
            case .demo:
                guard snapshot.isDemoMode, snapshot.origin == DemoHubClient.demoOrigin else {
                    return false
                }
                saveUnlocked(snapshot)
                return true
            case .rejected:
                return false
            }
        }
    }

    public func clear() {
        withFileLock {
            try? FileManager.default.removeItem(at: fileURL)
        }
    }

    private func loadUnlocked() -> SharedDashboardSnapshot? {
        guard let data = try? Data(contentsOf: fileURL) else { return nil }
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        return try? decoder.decode(SharedDashboardSnapshot.self, from: data)
    }

    private func saveUnlocked(_ snapshot: SharedDashboardSnapshot) {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        guard let data = try? encoder.encode(snapshot) else { return }
        let dir = fileURL.deletingLastPathComponent()
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        try? data.write(to: fileURL, options: .atomic)
    }

    private func withFileLock<T>(_ body: () -> T) -> T {
        SharedFileLock.withLock(inProcessLock: inProcessLock, lockURL: lockURL, body)
    }
}

private enum SharedFileLock {
    static func withLock<T>(inProcessLock: NSLock, lockURL: URL, _ body: () -> T) -> T {
        inProcessLock.lock()
        defer { inProcessLock.unlock() }

        let dir = lockURL.deletingLastPathComponent()
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)

        let fd = open(lockURL.path, O_CREAT | O_RDWR, 0o600)
        if fd >= 0 {
            _ = flock(fd, LOCK_EX)
            defer {
                _ = flock(fd, LOCK_UN)
                close(fd)
            }
            return body()
        }
        return body()
    }
}
