import Foundation
#if canImport(Security)
import Security
#endif

public enum KeychainError: Error, LocalizedError, Equatable, Sendable {
    case unexpectedStatus(Int32)
    case encodingFailed
    case decodingFailed

    public var errorDescription: String? {
        switch self {
        case .unexpectedStatus(let code): return "Keychain error (OSStatus \(code))."
        case .encodingFailed: return "Failed to encode credentials."
        case .decodingFailed: return "Failed to decode credentials."
        }
    }
}

#if canImport(Security)
protocol KeychainBackend: Sendable {
    func copyMatching(_ query: [String: Any]) -> (status: OSStatus, item: AnyObject?)
    func add(_ query: [String: Any]) -> OSStatus
    @discardableResult
    func delete(_ query: [String: Any]) -> OSStatus
}

struct SystemKeychainBackend: KeychainBackend {
    func copyMatching(_ query: [String: Any]) -> (status: OSStatus, item: AnyObject?) {
        var result: AnyObject?
        let status = SecItemCopyMatching(query as CFDictionary, &result)
        return (status, result)
    }

    func add(_ query: [String: Any]) -> OSStatus {
        SecItemAdd(query as CFDictionary, nil)
    }

    @discardableResult
    func delete(_ query: [String: Any]) -> OSStatus {
        SecItemDelete(query as CFDictionary)
    }
}
#endif

/// Hardware-backed iOS Keychain credential store (`kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly`).
/// Never enters iCloud / iTunes backups; optionally shares access with Widget/Live Activity extension via Access Group.
public final class KeychainCredentialStore: @unchecked Sendable {
    private let service: String
    private let account: String
    private let accessGroup: String?
    #if canImport(Security)
    private let backend: KeychainBackend
    #endif

    public init(
        service: String = "site.taoai.duomu.hub-credentials",
        account: String = "paired-hub",
        accessGroup: String? = DuomuRuntimeConfig.keychainAccessGroup
    ) {
        self.service = service
        self.account = account
        self.accessGroup = accessGroup.flatMap { $0.isEmpty ? nil : $0 }
        #if canImport(Security)
        self.backend = SystemKeychainBackend()
        #endif
    }

    #if canImport(Security)
    init(
        service: String = "site.taoai.duomu.hub-credentials",
        account: String = "paired-hub",
        accessGroup: String?,
        backend: KeychainBackend
    ) {
        self.service = service
        self.account = account
        self.accessGroup = accessGroup.flatMap { $0.isEmpty ? nil : $0 }
        self.backend = backend
    }
    #endif

    public func load() -> HubCredentials? {
        #if canImport(Security)
        var query = baseQuery(includeAccessGroup: true)
        query[kSecReturnData as String] = kCFBooleanTrue
        query[kSecMatchLimit as String] = kSecMatchLimitOne

        var response = backend.copyMatching(query)
        if accessGroup != nil,
           response.status == errSecMissingEntitlement || response.status == errSecItemNotFound {
            // Fallback when running without the requested Keychain Sharing entitlement (e.g. unsigned
            // simulator builds) or when migrating credentials saved without an explicit access group.
            query.removeValue(forKey: kSecAttrAccessGroup as String)
            response = backend.copyMatching(query)
        }
        guard response.status == errSecSuccess, let data = response.item as? Data else {
            return nil
        }
        return try? JSONDecoder().decode(HubCredentials.self, from: data)
        #else
        return nil
        #endif
    }

    public func save(_ credentials: HubCredentials) throws {
        #if canImport(Security)
        guard let data = try? JSONEncoder().encode(credentials) else {
            throw KeychainError.encodingFailed
        }
        backend.delete(baseQuery(includeAccessGroup: true))

        var status = backend.add(addQuery(data: data, includeAccessGroup: true))
        if status == errSecMissingEntitlement, accessGroup != nil {
            // Fallback when running in unsigned simulator builds without Keychain Sharing entitlement.
            backend.delete(baseQuery(includeAccessGroup: false))
            status = backend.add(addQuery(data: data, includeAccessGroup: false))
        }
        guard status == errSecSuccess else {
            throw KeychainError.unexpectedStatus(status)
        }
        #endif
    }

    public func clear() {
        #if canImport(Security)
        backend.delete(baseQuery(includeAccessGroup: true))
        if accessGroup != nil {
            backend.delete(baseQuery(includeAccessGroup: false))
        }
        #endif
    }

    #if canImport(Security)
    private func baseQuery(includeAccessGroup: Bool) -> [String: Any] {
        var query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account
        ]
        if includeAccessGroup, let accessGroup, !accessGroup.isEmpty {
            query[kSecAttrAccessGroup as String] = accessGroup
        }
        return query
    }

    private func addQuery(data: Data, includeAccessGroup: Bool) -> [String: Any] {
        var query = baseQuery(includeAccessGroup: includeAccessGroup)
        query[kSecValueData as String] = data
        query[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
        return query
    }
    #endif
}
