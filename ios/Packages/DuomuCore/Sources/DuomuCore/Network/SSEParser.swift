import Foundation

public struct HubSSEEvent: Equatable, Sendable {
    public let type: String
    public let rawData: String

    public init(type: String, rawData: String) {
        self.type = type
        self.rawData = rawData
    }

    public func jsonObject() -> [String: Any]? {
        guard let data = rawData.data(using: .utf8) else { return nil }
        return (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
    }
}

public enum SSEParserError: Error, Equatable, Sendable {
    case eventTooLarge
    case invalidSessionVersion
}

/// Incremental line-based Server-Sent Events parser matching Hub `/api/events`.
public struct SSEParser: Sendable {
    public static let maxEventLength = 4 * 1024 * 1024
    private static let maxLineBufferLength = maxEventLength + 64
    public static let heartbeatHeader = "X-Duomu-Heartbeat"
    public static let legacyHeartbeatHeader = "X-Collie-Heartbeat"
    public static let legacyIdleTimeoutSeconds: TimeInterval = 25
    private static let heartbeatMarginSeconds: TimeInterval = 5
    private static let maxNegotiatedHeartbeatSeconds: TimeInterval = 20

    private var currentType: String = ""
    private var currentData: String = ""
    private var lineBuffer: [UInt8] = []
    private var pendingCR: Bool = false
    private var seenFirstLine: Bool = false

    public init() {}

    public static func idleTimeoutSeconds(headers: [AnyHashable: Any]) -> TimeInterval {
        func headerValue(_ name: String) -> String? {
            let lower = name.lowercased()
            for (k, v) in headers {
                if let ks = k as? String, ks.lowercased() == lower {
                    return v as? String
                }
            }
            return nil
        }
        return idleTimeoutSeconds(
            heartbeatHeader: headerValue(heartbeatHeader) ?? headerValue(legacyHeartbeatHeader)
        )
    }

    public static func idleTimeoutSeconds(heartbeatHeader: String?) -> TimeInterval {
        guard let raw = heartbeatHeader?.trimmingCharacters(in: .whitespacesAndNewlines),
              let seconds = Double(raw),
              seconds >= 1,
              seconds <= maxNegotiatedHeartbeatSeconds
        else {
            return legacyIdleTimeoutSeconds
        }
        return min(seconds + heartbeatMarginSeconds, legacyIdleTimeoutSeconds)
    }

    /// Feeds one raw UTF-8 byte from an SSE stream, preserving empty-line frame delimiters across
    /// `\n`, `\r\n`, and `\r`. Returns an event whenever a comment heartbeat or blank line completes one.
    public mutating func feedByte(_ byte: UInt8) throws -> HubSSEEvent? {
        if byte == 0x0D { // '\r'
            pendingCR = true
            return try flushLineBuffer()
        }
        if byte == 0x0A { // '\n'
            if pendingCR {
                pendingCR = false
                return nil
            }
            return try flushLineBuffer()
        }
        pendingCR = false
        if lineBuffer.count >= Self.maxLineBufferLength {
            lineBuffer.removeAll(keepingCapacity: false)
            currentType = ""
            currentData = ""
            throw SSEParserError.eventTooLarge
        }
        lineBuffer.append(byte)
        return nil
    }

    /// Feeds a chunk of raw UTF-8 bytes from an SSE stream, returning all completed events in order.
    public mutating func feedBytes<S: Sequence>(_ bytes: S) throws -> [HubSSEEvent] where S.Element == UInt8 {
        var events: [HubSSEEvent] = []
        for byte in bytes {
            if let event = try feedByte(byte) {
                events.append(event)
            }
        }
        return events
    }

    private mutating func flushLineBuffer() throws -> HubSSEEvent? {
        defer { lineBuffer.removeAll(keepingCapacity: true) }
        var line = String(decoding: lineBuffer, as: UTF8.self)
        if !seenFirstLine {
            seenFirstLine = true
            if line.hasPrefix("\u{FEFF}") {
                line.removeFirst()
            }
        }
        return try feedLine(line)
    }

    /// Feeds one UTF-8 line (without trailing `\r` or `\n`). Returns an event when a frame completes.
    public mutating func feedLine(_ rawLine: String) throws -> HubSSEEvent? {
        let line = rawLine.hasSuffix("\r") ? String(rawLine.dropLast()) : rawLine

        if line.isEmpty {
            defer {
                currentType = ""
                currentData = ""
            }
            if currentType == "ping" {
                return HubSSEEvent(type: "ping", rawData: currentData.isEmpty ? "{}" : currentData)
            }
            guard !currentData.isEmpty else { return nil }
            switch currentType {
            case "super", "state":
                return HubSSEEvent(type: currentType, rawData: currentData)
            case "session-lifecycle":
                let trimmed = currentData.trimmingCharacters(in: .whitespacesAndNewlines)
                guard Int64(trimmed) != nil else {
                    throw SSEParserError.invalidSessionVersion
                }
                return HubSSEEvent(type: "session-lifecycle", rawData: "{\"version\":\(trimmed)}")
            case "tasks-version", "timers-version":
                var trimmed = currentData.trimmingCharacters(in: .whitespacesAndNewlines)
                if trimmed.count >= 2, trimmed.hasPrefix("\""), trimmed.hasSuffix("\"") {
                    trimmed = String(trimmed.dropFirst().dropLast())
                }
                guard !trimmed.isEmpty else { return nil }
                return HubSSEEvent(type: currentType, rawData: trimmed)
            default:
                return nil
            }
        }

        if line.hasPrefix(":") {
            return HubSSEEvent(type: "ping", rawData: "{}")
        }

        if line.hasPrefix("event:") {
            var value = String(line.dropFirst("event:".count))
            if value.hasPrefix(" ") { value.removeFirst() }
            currentType = value
            return nil
        }

        if line.hasPrefix("data:") {
            var value = String(line.dropFirst("data:".count))
            if value.hasPrefix(" ") { value.removeFirst() }
            if currentData.utf8.count + value.utf8.count + 1 > Self.maxEventLength {
                throw SSEParserError.eventTooLarge
            }
            if !currentData.isEmpty {
                currentData.append("\n")
            }
            currentData.append(value)
            return nil
        }

        return nil
    }
}
