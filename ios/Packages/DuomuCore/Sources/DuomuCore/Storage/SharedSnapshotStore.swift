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

    fileprivate func hasSameSurfaceContent(as other: Self) -> Bool {
        origin == other.origin && deviceId == other.deviceId &&
            isDemoMode == other.isDemoMode && privacyLockscreen == other.privacyLockscreen &&
            liveActivityEnabled == other.liveActivityEnabled && liveRunningEnabled == other.liveRunningEnabled &&
            syncStatus == other.syncStatus && dashboard.surfaceContent == other.dashboard.surfaceContent
    }

    public func matchesScope(_ scope: DashboardSnapshotScope) -> Bool {
        guard isDemoMode == scope.isDemoMode else { return false }
        let cleanOrigin = origin?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let cleanDevice = deviceId?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        guard !cleanOrigin.isEmpty, cleanOrigin == scope.origin else { return false }
        if scope.isDemoMode {
            return cleanDevice.isEmpty || cleanDevice == scope.deviceId
        }
        return !cleanDevice.isEmpty && cleanDevice == scope.deviceId
    }
}

private extension Dashboard {
    var surfaceContent: Self {
        var copy = self
        copy.pendingFetchedAt = nil
        copy.stateFetchedAt = nil
        copy.tasksFetchedAt = nil
        copy.inboxFetchedAt = nil
        copy.completedFetchedAt = nil
        copy.timersFetchedAt = nil
        for index in copy.blocked.indices { copy.blocked[index].statusFetchedAt = nil }
        for index in copy.tasks.indices { copy.tasks[index].statusFetchedAt = nil }
        return copy
    }
}

/// Secondary App Group `UserDefaults` backing for fail-closed lock-screen privacy.
/// Declared under Required Reason `1C8F.1` in both `Duomu` and `DuomuWidgets`
/// `PrivacyInfo.xcprivacy` manifests.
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
    private let appIO = DispatchQueue(label: "duomu.shared-snapshot", qos: .utility)
    private static let freshnessWriteInterval: TimeInterval = 60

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
        _ = withFileLock {
            saveUnlocked(snapshot)
        }
    }

    public enum Publication: Equatable, Sendable {
        case unchanged
        case saved(reloadWidgets: Bool)
        case failed
    }

    /// The app submits reads, publications, and clears in MainActor order. Disk I/O and
    /// the cross-process lock stay on the serial queue, including during session changes.
    @MainActor
    public func loadForApp() async -> SharedDashboardSnapshot? {
        await withCheckedContinuation { continuation in
            appIO.async { continuation.resume(returning: self.load()) }
        }
    }

    @MainActor
    public func publishForApp(_ snapshot: SharedDashboardSnapshot) async -> Publication {
        await withCheckedContinuation { continuation in
            appIO.async {
                continuation.resume(returning: self.withFileLock {
                    let existing = self.loadUnlocked()
                    let changed = existing.map { !$0.hasSameSurfaceContent(as: snapshot) } ?? true
                    if let existing, !changed {
                        let elapsed = snapshot.savedAt.timeIntervalSince(existing.savedAt)
                        if existing.dashboard == snapshot.dashboard || (elapsed >= 0 && elapsed < Self.freshnessWriteInterval) {
                            return .unchanged
                        }
                    }
                    return self.saveUnlocked(snapshot) ? .saved(reloadWidgets: changed) : .failed
                })
            }
        }
    }

    @MainActor
    public func clearForApp() async {
        await withCheckedContinuation { continuation in
            appIO.async {
                self.clear()
                continuation.resume()
            }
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
                return saveUnlocked(snapshot)
            case .demo:
                guard snapshot.isDemoMode, snapshot.origin == DemoHubClient.demoOrigin else {
                    return false
                }
                return saveUnlocked(snapshot)
            case .rejected:
                return false
            }
        }
    }

    /// Atomically reads the latest persisted snapshot, validates active scope, applies `transform`
    /// against the latest same-scope snapshot, and saves the result under one exclusive file lock.
    @discardableResult
    public func updateIfScopeMatches(
        expectedOrigin: String,
        expectedDeviceId: String,
        currentCredentials: () -> HubCredentials?,
        transform: (SharedDashboardSnapshot?) -> SharedDashboardSnapshot?
    ) -> SharedDashboardSnapshot? {
        withFileLock {
            let latest = loadUnlocked()
            let target = QuickAckScopeGuard.resolve(
                expectedOrigin: expectedOrigin,
                expectedDeviceId: expectedDeviceId,
                activeCredentials: currentCredentials(),
                cachedSnapshot: latest
            )
            switch target {
            case .hub(let creds):
                let scope = DashboardSnapshotScope.live(creds)
                let scopedLatest = (latest?.matchesScope(scope) == true) ? latest : nil
                guard let next = transform(scopedLatest),
                      !next.isDemoMode,
                      next.origin == creds.origin,
                      next.deviceId == creds.deviceId else {
                    return nil
                }
                return saveUnlocked(next) ? next : nil
            case .demo(let demoSnap):
                let scopedLatest = (latest?.matchesScope(.demo) == true) ? latest : demoSnap
                guard let next = transform(scopedLatest),
                      next.isDemoMode,
                      next.origin == DemoHubClient.demoOrigin else {
                    return nil
                }
                return saveUnlocked(next) ? next : nil
            case .rejected:
                return nil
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

    private func saveUnlocked(_ snapshot: SharedDashboardSnapshot) -> Bool {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        do {
            let data = try encoder.encode(snapshot)
            let dir = fileURL.deletingLastPathComponent()
            try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
            try data.write(to: fileURL, options: .atomic)
            return true
        } catch {
            return false
        }
    }

    private func withFileLock<T>(_ body: () -> T) -> T {
        SharedFileLock.withLock(inProcessLock: inProcessLock, lockURL: lockURL, body)
    }
}

enum SharedFileLock {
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
