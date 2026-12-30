import Foundation

/// Canonical Web hash routes & `duomu://` deep link validation (1:1 aligned with Android `Routes.kt`).
public enum DuomuRoutes {
    private static let entryIDRegex = try! NSRegularExpression(pattern: "^e[0-9]+$")
    private static let taskFileRegex = try! NSRegularExpression(pattern: "^tasks/(?:done/)?[^/\\\\]+\\.md$")
    private static let channelRegex = try! NSRegularExpression(pattern: "^[a-z][a-z0-9-]{0,31}$")
    private static let topicRegex = try! NSRegularExpression(pattern: "^[A-Za-z0-9_-]{1,128}$")
    private static let componentLimit = 512

    /// Every Hub page opens `home`; pages since the rename also open `renamedHome` and
    /// show it in the address bar. See docs/runbook/main-chat-route.md.
    public static let home = "#/collie"
    private static let renamedHome = "#/duomu"
    public static let inbox = "#/auto/inbox"
    public static let devices = "#/devices/machines"
    public static let timers = "#/auto/timers"
    public static let workbench = "#/wb"
    public static let workbenchMessages = "#/wb/_/messages"
    public static let completed = "#/wb/_/completed/all"

    public static func decision(_ id: String) -> String? {
        matches(entryIDRegex, id) ? "#/d/\(id)" : nil
    }

    public static func entry(_ id: String) -> String? {
        matches(entryIDRegex, id) ? "\(home)?entry=\(id)" : nil
    }

    public static func pane(_ id: String) -> String? {
        encodeComponent(id).map { "#/p/\($0)" }
    }

    public static func paneDecision(_ id: String) -> String? {
        encodeComponent(id).map { "#/d/pane/\($0)" }
    }

    public static func task(_ path: String) -> String? {
        encodeTaskPath(path).map { "#/auto/memory?file=\($0)" }
    }

    public static func delivery(_ path: String) -> String? {
        guard !path.hasPrefix("tasks/done/") else { return nil }
        return encodeTaskPath(path).map { "\(home)?delivery=\($0)" }
    }

    public static func deliveryFor(_ task: TaskItem) -> String? {
        guard let item = task.delivery, !item.summary.isEmpty || !item.artifacts.isEmpty else {
            return nil
        }
        return delivery(task.path)
    }

    public static func inbox(channel: String, convId: String, topic: String? = nil) -> String? {
        guard matches(channelRegex, channel),
              let conversation = encodeComponent(convId)
        else {
            return nil
        }
        if let topic {
            guard channel == "larkx", matches(topicRegex, topic) else { return nil }
            return "#/inbox/\(channel)/\(conversation)/\(topic)"
        }
        return "#/inbox/\(channel)/\(conversation)"
    }

    /// The main chat under the name this app uses; other routes are unchanged.
    public static func normalized(_ route: String) -> String {
        guard route == renamedHome || route.hasPrefix("\(renamedHome)?") else { return route }
        return home + route.dropFirst(renamedHome.count)
    }

    public static func isValid(_ address: String) -> Bool {
        guard address.count <= 6200 else { return false }
        let route = normalized(address)
        let staticRoutes: Set<String> = [
            home, inbox, devices, timers, workbench, workbenchMessages, completed, "#/devices", "#/auto"
        ]
        if staticRoutes.contains(route) { return true }

        let canonical: String?
        if route.hasPrefix("#/p/") {
            canonical = String(route.dropFirst("#/p/".count)).removingPercentEncoding.flatMap(pane)
        } else if route.hasPrefix("#/d/pane/") {
            canonical = String(route.dropFirst("#/d/pane/".count)).removingPercentEncoding.flatMap(paneDecision)
        } else if route.hasPrefix("#/d/") {
            canonical = decision(String(route.dropFirst("#/d/".count)))
        } else if route.hasPrefix("#/auto/memory?file=") {
            canonical = String(route.dropFirst("#/auto/memory?file=".count)).removingPercentEncoding.flatMap(task)
        } else if route.hasPrefix("\(home)?delivery=") {
            canonical = String(route.dropFirst("\(home)?delivery=".count)).removingPercentEncoding.flatMap(delivery)
        } else if route.hasPrefix("\(home)?entry=") {
            canonical = entry(String(route.dropFirst("\(home)?entry=".count)))
        } else if route.hasPrefix("#/inbox/") {
            let rawParts = String(route.dropFirst("#/inbox/".count)).split(separator: "/", omittingEmptySubsequences: false)
            guard rawParts.count == 2 || rawParts.count == 3 else { return false }
            let decoded = rawParts.compactMap { String($0).removingPercentEncoding }
            guard decoded.count == rawParts.count else { return false }
            canonical = inbox(channel: decoded[0], convId: decoded[1], topic: decoded.count == 3 ? decoded[2] : nil)
        } else {
            canonical = nil
        }
        return canonical == route
    }

    public static func webURL(origin: String, route: String) -> URL? {
        guard let cleanOrigin = try? HubOrigin.canonicalOrigin(origin), isValid(route) else {
            return nil
        }
        return URL(string: "\(cleanOrigin)/\(route)")
    }

    public static func deepLinkURL(route: String) -> URL? {
        guard isValid(route) else { return nil }
        var components = URLComponents()
        components.scheme = "duomu"
        components.host = "open"
        components.queryItems = [URLQueryItem(name: "route", value: route)]
        return components.url
    }

    public static func parseDeepLink(_ url: URL) -> String? {
        guard url.scheme?.lowercased() == "duomu",
              let components = URLComponents(url: url, resolvingAgainstBaseURL: false),
              let route = components.queryItems?.first(where: { $0.name == "route" })?.value,
              isValid(route)
        else {
            return nil
        }
        return route
    }

    private static func encodeTaskPath(_ path: String) -> String? {
        guard isSafe(path),
              matches(taskFileRegex, path),
              !path.split(separator: "/").contains(where: { $0 == "." || $0 == ".." })
        else {
            return nil
        }
        return encodeURIComponent(path)
    }

    private static func encodeComponent(_ value: String) -> String? {
        guard isSafe(value), value != ".", value != "..", !value.contains("\\") else { return nil }
        return encodeURIComponent(value)
    }

    private static func isSafe(_ value: String) -> Bool {
        let trimmed = value.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, value.count <= componentLimit else { return false }
        return !value.unicodeScalars.contains { scalar in
            CharacterSet.controlCharacters.contains(scalar) || scalar.value == 0xFFFD
        }
    }

    private static func encodeURIComponent(_ value: String) -> String {
        var allowed = CharacterSet.alphanumerics
        allowed.insert(charactersIn: "-_.~")
        return value.addingPercentEncoding(withAllowedCharacters: allowed) ?? value
    }
}

func matches(_ regex: NSRegularExpression, _ text: String) -> Bool {
    let range = NSRange(location: 0, length: text.utf16.count)
    return regex.firstMatch(in: text, options: [], range: range) != nil
}
