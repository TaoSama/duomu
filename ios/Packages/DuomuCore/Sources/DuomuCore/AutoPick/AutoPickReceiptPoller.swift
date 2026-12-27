import Foundation

/// Narrow transport surface for the receipt log; `HubClient` and `DemoHubClient` satisfy it.
public protocol AutoPickReceiptSource: Sendable {
    /// Returns nil when the Hub is too old to expose the endpoint (404/405/501).
    func fetchAutoPickReceipts(
        _ credentials: HubCredentials,
        after cursor: Int?
    ) async throws -> AutoPickReceiptPage?
}

/// Coordinates per-Hub cursor initialization, keyset pagination, and decision-ID dedupe.
///
/// First contact for a scope calls the endpoint without `after` and only records the latest
/// cursor: historical receipts are never replayed as toasts. Later calls page with `after`
/// until `has_more` is false. Every returned decision id is recorded as seen so the same
/// decision can never toast twice across pages, launches, or overlapping responses.
public final class AutoPickReceiptPoller: @unchecked Sendable {
    public static let pageLimit = 50
    public static let maxPagesPerPoll = 20
    public static let unsupportedRetryInterval: TimeInterval = 300

    private let storage: AutoPickCursorStorage
    private let lock = NSLock()
    private var unsupportedUntil: [String: Date] = [:]

    public init(storage: AutoPickCursorStorage) {
        self.storage = storage
    }

    public func reset() {
        lock.withLock { unsupportedUntil.removeAll() }
    }

    /// Polls one scope and returns receipts that have never been surfaced before, in cursor order.
    public func poll(
        scope: String,
        credentials: HubCredentials,
        source: AutoPickReceiptSource,
        now: Date = Date()
    ) async throws -> [AutoPickReceipt] {
        if let retryAt = lock.withLock({ unsupportedUntil[scope] }), retryAt > now {
            return []
        }

        guard let storedCursor = storage.cursor(forScope: scope) else {
            return try await bootstrap(scope: scope, credentials: credentials, source: source)
        }
        return try await pageFromCursor(
            scope: scope,
            credentials: credentials,
            source: source,
            after: storedCursor
        )
    }

    // MARK: - Bootstrap

    private func bootstrap(
        scope: String,
        credentials: HubCredentials,
        source: AutoPickReceiptSource
    ) async throws -> [AutoPickReceipt] {
        guard let page = try await source.fetchAutoPickReceipts(credentials, after: nil) else {
            markUnsupported(scope: scope)
            return []
        }
        clearUnsupported(scope: scope)

        // Initialize the high-water mark without replaying the page's receipts.
        if let cursor = page.cursor {
            storage.saveCursor(cursor, scope: scope)
        }
        if !page.receipts.isEmpty {
            storage.markDecisionIDsSeen(page.receipts.map(\.id), scope: scope)
        }
        return []
    }

    // MARK: - Paged catch-up

    private func pageFromCursor(
        scope: String,
        credentials: HubCredentials,
        source: AutoPickReceiptSource,
        after initialCursor: Int
    ) async throws -> [AutoPickReceipt] {
        var after = initialCursor
        var fresh: [AutoPickReceipt] = []
        var known = storage.seenDecisionIDs(scope: scope)
        var fetchedIDs: [String] = []

        for _ in 0..<Self.maxPagesPerPoll {
            let page = try await source.fetchAutoPickReceipts(credentials, after: after)
            guard let page else {
                // The endpoint disappeared mid-catch-up (Hub downgrade): commit the pages we
                // already have so their toasts are not replayed, then cool down.
                storage.markDecisionIDsSeen(fetchedIDs, scope: scope)
                storage.saveCursor(after, scope: scope)
                markUnsupported(scope: scope)
                return fresh
            }
            clearUnsupported(scope: scope)

            let ordered = page.receipts.sorted {
                ($0.cursor ?? Int.max) < ($1.cursor ?? Int.max)
            }

            for receipt in ordered {
                fetchedIDs.append(receipt.id)
                if known.insert(receipt.id).inserted {
                    fresh.append(receipt)
                }
            }

            if page.hasMore {
                guard let lastCursor = ordered.last?.cursor, lastCursor > after else {
                    // Hub claims more but gives no forward cursor: stop to avoid a busy loop.
                    break
                }
                after = lastCursor
                continue
            }

            after = max(after, page.cursor ?? after, ordered.last?.cursor ?? after)
            break
        }

        // Commit cursor + dedupe set only after every page succeeded, so a mid-pagination
        // transport failure retries the whole catch-up instead of losing toasts.
        storage.markDecisionIDsSeen(fetchedIDs, scope: scope)
        storage.saveCursor(after, scope: scope)
        return fresh
    }

    // MARK: - Unsupported (old Hub) cooldown

    private func markUnsupported(scope: String) {
        lock.withLock {
            unsupportedUntil[scope] = Date().addingTimeInterval(Self.unsupportedRetryInterval)
        }
    }

    private func clearUnsupported(scope: String) {
        lock.withLock {
            _ = unsupportedUntil.removeValue(forKey: scope)
        }
    }
}
