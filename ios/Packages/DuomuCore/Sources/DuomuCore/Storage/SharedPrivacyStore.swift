import Foundation
#if canImport(Darwin)
import Darwin
#elseif canImport(Glibc)
import Glibc
#endif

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
