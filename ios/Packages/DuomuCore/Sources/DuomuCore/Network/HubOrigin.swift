import Foundation

public enum HubOriginError: Error, LocalizedError, Equatable, Sendable {
    case invalidOrigin
    case invalidPairingLink
    case missingPairingCode

    public var errorDescription: String? {
        switch self {
        case .invalidOrigin:
            return "Hub address must be an HTTPS URL with host and optional port."
        case .invalidPairingLink:
            return "Invalid pairing link format."
        case .missingPairingCode:
            return "Pairing code is required."
        }
    }
}

public struct ParsedPairingInput: Equatable, Sendable {
    public let origin: String
    public let code: String

    public init(origin: String, code: String) {
        self.origin = origin
        self.code = code
    }
}

public enum HubOrigin {
    private static let deviceIDRegex = try! NSRegularExpression(pattern: "^[a-z0-9-]+$")

    public static func canonicalOrigin(_ raw: String) throws -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let components = URLComponents(string: trimmed),
              components.scheme?.lowercased() == "https",
              let host = components.host, !host.isEmpty,
              components.user == nil,
              components.password == nil,
              components.query == nil,
              components.fragment == nil,
              components.path.isEmpty || components.path == "/"
        else {
            throw HubOriginError.invalidOrigin
        }

        let normalizedHost = host.lowercased()
        let portPart: String
        if let port = components.port {
            guard (1...65535).contains(port) else { throw HubOriginError.invalidOrigin }
            portPart = (port == 443) ? "" : ":\(port)"
        } else {
            portPart = ""
        }
        return "https://\(normalizedHost)\(portPart)"
    }

    public static func parsePairingLink(_ raw: String) throws -> ParsedPairingInput {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let components = URLComponents(string: trimmed),
              components.scheme?.lowercased() == "https",
              let host = components.host, !host.isEmpty,
              components.user == nil,
              components.password == nil,
              components.path.isEmpty || components.path == "/"
        else {
            throw HubOriginError.invalidPairingLink
        }

        let pairItems = (components.queryItems ?? []).filter { $0.name == "pair" }
        guard pairItems.count == 1,
              let rawCode = pairItems[0].value?.trimmingCharacters(in: .whitespacesAndNewlines),
              !rawCode.isEmpty
        else {
            throw HubOriginError.missingPairingCode
        }

        var originComponents = URLComponents()
        originComponents.scheme = "https"
        originComponents.host = host
        originComponents.port = components.port
        guard let originStr = originComponents.string else {
            throw HubOriginError.invalidOrigin
        }
        let origin = try canonicalOrigin(originStr)
        return ParsedPairingInput(origin: origin, code: rawCode.uppercased())
    }

    public static func parseManual(origin rawOrigin: String, code rawCode: String) throws -> ParsedPairingInput {
        let trimmedOrigin = rawOrigin.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmedOrigin.contains("?pair=") || trimmedOrigin.contains("&pair=") {
            return try parsePairingLink(trimmedOrigin)
        }
        let origin = try canonicalOrigin(trimmedOrigin)
        let code = rawCode.trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
        guard !code.isEmpty else {
            throw HubOriginError.missingPairingCode
        }
        return ParsedPairingInput(origin: origin, code: code)
    }

    public static func isValidDeviceID(_ id: String) -> Bool {
        matches(deviceIDRegex, id)
    }

    public static func isValidBearerToken(_ token: String) -> Bool {
        guard !token.isEmpty else { return false }
        return token.unicodeScalars.allSatisfy { $0.value >= 33 && $0.value <= 126 }
    }
}
