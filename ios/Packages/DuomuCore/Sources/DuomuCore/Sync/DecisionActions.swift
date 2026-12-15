import Foundation

public let maxNativeChoices = 3
public let delegateReplyText = "交给 Duomu"

/// Opening a draft is a takeover: the auto-pick cancel finishes before the reply sheet opens, and
/// the sheet stays shut unless `cancelAutoPick` reports the countdown cancelled or nothing to cancel.
@MainActor
public func openDecisionDraft(
    _ item: PendingDecision,
    cancelAutoPick: (String) async -> Bool,
    open: () -> Void
) async {
    if item.autoPick != nil, !(await cancelAutoPick(item.id)) { return }
    open()
}

public enum DecisionPhase: String, Equatable, Sendable {
    case checking
    case submitting
}

public enum DecisionResult: String, Equatable, Sendable {
    case acknowledged
    case chosen
    case replied
    case delegated
    case alreadyClosed
    case changed
    case stillOpen
    case unverified
    case sessionChanged
    case inFlight

    public var isSettled: Bool {
        switch self {
        case .acknowledged, .chosen, .replied, .delegated, .alreadyClosed, .sessionChanged:
            return true
        case .changed, .stillOpen, .unverified, .inFlight:
            return false
        }
    }
}

public enum ChoiceLabels {
    private static let parenthesized = try! NSRegularExpression(pattern: "[（(][^（）()]*[）)]")
    private static let whitespace = try! NSRegularExpression(pattern: "\\s+")
    private static let clauseBreak = CharacterSet(charactersIn: "，,。；;（(")
    private static let maxChoiceCharacters = 8
    private static let safePrefixThreeButtons = 3
    private static let safePrefixTwoButtons = 5

    public static func shortChoiceLabel(_ choice: String?) -> String? {
        guard let raw = choice?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty else {
            return nil
        }
        let withoutNotes = collapseWhitespace(replacing(parenthesized, in: raw, with: ""))
        guard !withoutNotes.isEmpty else { return nil }
        let afterColon: String
        if let idx = withoutNotes.lastIndex(where: { $0 == "：" || $0 == ":" }) {
            let candidate = collapseWhitespace(String(withoutNotes[withoutNotes.index(after: idx)...]))
            afterColon = candidate.isEmpty ? withoutNotes : candidate
        } else {
            afterColon = withoutNotes
        }
        return truncate(afterColon, limit: maxChoiceCharacters)
    }

    public static func distinctChoiceLabels(_ choices: [String], ackFallback: String) -> [String]? {
        if choices.isEmpty { return [] }
        if choices.count == 1 { return [shortChoiceLabel(choices[0]) ?? ackFallback] }

        let budget = choices.count >= 3 ? safePrefixThreeButtons : safePrefixTwoButtons

        let short = choices.map { shortChoiceLabel($0) ?? ackFallback }
        if areSafelyDistinct(short, prefixBudget: budget) { return short }

        let withPrefix = choices.map { keepPrefixLabel($0) ?? ackFallback }
        if areSafelyDistinct(withPrefix, prefixBudget: budget) { return withPrefix }

        let withNotes = choices.map { rawCompactLabel($0) ?? ackFallback }
        if areSafelyDistinct(withNotes, prefixBudget: budget) { return withNotes }

        return nil
    }

    public static func cleanDecisionSummary(_ summary: String?) -> String {
        let raw = summary ?? ""
        let segments = raw.split(whereSeparator: { $0 == "|" || $0 == "｜" })
        let lead = segments.first(where: { !$0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }).map(String.init) ?? raw
        let collapsed = collapseWhitespace(lead)
        return collapsed.isEmpty ? collapseWhitespace(raw) : collapsed
    }

    public static func decisionHeadline(summary: String?, taskTitle: String?, task: String?) -> String {
        let lead = cleanDecisionSummary(summary)
        let clause = lead.components(separatedBy: clauseBreak)
            .first(where: { !$0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty })?
            .trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !clause.isEmpty { return clause }
        if let t = taskTitle?.trimmingCharacters(in: .whitespacesAndNewlines), !t.isEmpty { return t }
        if let t = task?.trimmingCharacters(in: .whitespacesAndNewlines), !t.isEmpty { return t }
        return lead
    }

    private static func keepPrefixLabel(_ choice: String) -> String? {
        let raw = choice.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !raw.isEmpty else { return nil }
        let withoutNotes = collapseWhitespace(replacing(parenthesized, in: raw, with: ""))
        guard !withoutNotes.isEmpty else { return nil }
        return truncate(withoutNotes, limit: maxChoiceCharacters)
    }

    private static func rawCompactLabel(_ choice: String) -> String? {
        let collapsed = collapseWhitespace(choice)
        guard !collapsed.isEmpty else { return nil }
        return truncate(collapsed, limit: maxChoiceCharacters)
    }

    private static func truncate(_ value: String, limit: Int) -> String {
        let scalars = Array(value.unicodeScalars)
        if scalars.count > limit {
            return String(String.UnicodeScalarView(scalars.prefix(limit))) + "…"
        }
        return value
    }

    private static func areSafelyDistinct(_ labels: [String], prefixBudget: Int) -> Bool {
        let prefixes = labels.map { label -> String in
            let plain = label.hasSuffix("…") ? String(label.dropLast()) : label
            let scalars = Array(plain.unicodeScalars)
            return String(String.UnicodeScalarView(scalars.prefix(prefixBudget))).lowercased()
        }
        return Set(prefixes).count == prefixes.count
    }

    private static func collapseWhitespace(_ value: String) -> String {
        replacing(whitespace, in: value, with: " ").trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private static func replacing(_ regex: NSRegularExpression, in text: String, with template: String) -> String {
        let range = NSRange(location: 0, length: text.utf16.count)
        return regex.stringByReplacingMatches(in: text, options: [], range: range, withTemplate: template)
    }
}

public enum DecisionOptionRules {
    private static let delegateDupRegex = try! NSRegularExpression(
        pattern: "(?:交给\\s*(?:duomu|collie)|就决定交给你了|决定交给你|全权交给你|交给你(?:了|吧|办|来定|决定|来决定|判断|来判断|处理|安排|拿主意|看着办|定)|^(?:那|好|行|直接|还是)?交给你$|你来定|由你(?:来定|定|决定|来决定|判断|拿主意|做主|来做主)|你看着办|你看着定|看着办|你来判断|你判断|你来决定|你决定|你拿主意|你拍板|你来做主|你做主|都?听你的|听你安排|随你(?:定|决定|便)?|\\b(?:you\\s+(?:decide|choose|pick|handle\\s+it|make\\s+the\\s+call)|your\\s+(?:call|choice|judgment|discretion)|up\\s+to\\s+you|leave\\s+it\\s+to\\s+you|dealer'?s\\s+choice|whatever\\s+you\\s+(?:think|prefer|recommend))\\b)",
        options: [.caseInsensitive]
    )
    private static let markdownChars = try! NSRegularExpression(pattern: "[*_`~]")
    private static let edgePunct = try! NSRegularExpression(pattern: "^[「『\"'\\[\\(（【]+|[」』\"'\\]\\)）】.。!！?？:：;；…~～]+$")
    private static let whitespace = try! NSRegularExpression(pattern: "\\s+")

    public static func normalizeOptionText(_ raw: String) -> String {
        let noMd = replacing(markdownChars, in: raw, with: "").trimmingCharacters(in: .whitespacesAndNewlines)
        let noEdge = replacing(edgePunct, in: noMd, with: "")
        return replacing(whitespace, in: noEdge, with: " ").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
    }

    public static func hasDelegateDuplicate(_ options: [String]) -> Bool {
        options.contains { opt in
            let normalized = normalizeOptionText(opt)
            let range = NSRange(location: 0, length: normalized.utf16.count)
            return delegateDupRegex.firstMatch(in: normalized, options: [], range: range) != nil
        }
    }

    public static func isNativeChoiceList(_ options: [String]) -> Bool {
        guard (1...maxNativeChoices).contains(options.count) else { return false }
        guard options.allSatisfy({ !$0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }) else { return false }
        return Set(options).count == options.count
    }

    private static func replacing(_ regex: NSRegularExpression, in text: String, with template: String) -> String {
        let range = NSRange(location: 0, length: text.utf16.count)
        return regex.stringByReplacingMatches(in: text, options: [], range: range, withTemplate: template)
    }
}

public extension PendingDecision {
    var nativeChoices: [String] {
        DecisionOptionRules.isNativeChoiceList(options) ? options : []
    }

    var canWriteReply: Bool {
        !requireChoice && !nativeChoices.isEmpty
    }

    var canDelegateToDuomu: Bool {
        canWriteReply && nativeChoices.count >= 2 && !DecisionOptionRules.hasDelegateDuplicate(nativeChoices)
    }
}

public struct DecisionAction: Equatable, Sendable {
    public let id: String
    public let choice: String?
    public let reply: String?
    public let delegated: Bool

    public init(id: String, choice: String? = nil, reply: String? = nil, delegated: Bool = false) {
        self.id = id
        self.choice = choice
        self.reply = reply
        self.delegated = delegated
    }

    public static func acknowledge(id: String) -> DecisionAction {
        DecisionAction(id: id)
    }

    public static func choose(id: String, option: String) -> DecisionAction {
        DecisionAction(id: id, choice: option)
    }

    public static func writeReply(id: String, text: String) -> DecisionAction {
        DecisionAction(id: id, reply: text)
    }

    public static func delegateToDuomu(id: String) -> DecisionAction {
        DecisionAction(id: id, reply: delegateReplyText, delegated: true)
    }

    public var trimmedReply: String? {
        guard let trimmed = reply?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            return nil
        }
        return trimmed
    }

    public func matches(_ pending: PendingDecision) -> Bool {
        guard pending.id == id else { return false }
        if trimmedReply != nil {
            return delegated ? pending.canDelegateToDuomu : pending.canWriteReply
        }
        if let choice {
            return pending.nativeChoices.contains(choice)
        }
        return pending.canAcknowledge
    }

    public func matchesOpen(detail: [String: Any]) -> Bool {
        guard (detail["id"] as? String) == id,
              (detail["status"] as? String) == "open"
        else { return false }

        let kind = detail["kind"] as? String
        let rawOptions = detail["options"] as? [Any]

        if trimmedReply != nil {
            let options = rawOptions?.compactMap { $0 as? String } ?? []
            if let rawOptions, options.count != rawOptions.count { return false }
            let requireChoice = (detail["require_choice"] as? Bool) ?? false
            return kind == "options" && !requireChoice && DecisionOptionRules.isNativeChoiceList(options) &&
                (!delegated || (options.count >= 2 && !DecisionOptionRules.hasDelegateDuplicate(options)))
        }
        if let choice {
            let options = rawOptions?.compactMap { $0 as? String } ?? []
            if let rawOptions, options.count != rawOptions.count { return false }
            return kind == "options" && DecisionOptionRules.isNativeChoiceList(options) && options.contains(choice)
        }
        return kind == "check" && (rawOptions == nil || rawOptions?.isEmpty == true)
    }
}
