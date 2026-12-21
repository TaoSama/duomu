import Foundation

private final class SSEActivityTracker: @unchecked Sendable {
    private let lock = NSLock()
    private var lastActivityNanos: UInt64 = DispatchTime.now().uptimeNanoseconds
    private var timedOut: Bool = false
    private var cancelHandler: (() -> Void)?

    func markActive() {
        lock.withLock {
            lastActivityNanos = DispatchTime.now().uptimeNanoseconds
        }
    }

    func elapsedSeconds() -> TimeInterval {
        lock.withLock {
            let now = DispatchTime.now().uptimeNanoseconds
            let delta = now >= lastActivityNanos ? (now - lastActivityNanos) : 0
            return TimeInterval(delta) / 1_000_000_000
        }
    }

    func attachCancel(_ handler: @escaping () -> Void) {
        let shouldCancelImmediately = lock.withLock { () -> Bool in
            if timedOut { return true }
            cancelHandler = handler
            return false
        }
        if shouldCancelImmediately {
            handler()
        }
    }

    func markTimedOutAndCancel() {
        let handler = lock.withLock { () -> (() -> Void)? in
            timedOut = true
            let h = cancelHandler
            cancelHandler = nil
            return h
        }
        handler?()
    }

    func clearCancel() {
        lock.withLock {
            cancelHandler = nil
        }
    }

    var didTimeOut: Bool {
        lock.withLock { timedOut }
    }
}

extension HubClient {
    // MARK: - Foreground SSE Event Stream

    public func eventStream(_ credentials: HubCredentials) -> AsyncThrowingStream<HubSSEEvent, Error> {
        AsyncThrowingStream(bufferingPolicy: .bufferingNewest(32)) { continuation in
            let tracker = SSEActivityTracker()
            let readTask = Task {
                var watchdogTask: Task<Void, Never>?
                defer {
                    watchdogTask?.cancel()
                    tracker.clearCancel()
                }
                do {
                    let req = try buildRequest(
                        origin: credentials.origin,
                        path: "/api/events",
                        token: credentials.token,
                        query: ["workers": "summary", "entries": "0"],
                        accept: "text/event-stream"
                    )
                    let (bytes, response) = try await streamSession.bytes(for: req)
                    guard let http = response as? HTTPURLResponse else {
                        throw HubClientError.invalidResponse("Non-HTTP response from Hub.")
                    }
                    guard (200...299).contains(http.statusCode) else {
                        throw HubClientError.httpStatus(http.statusCode)
                    }
                    let contentType = http.value(forHTTPHeaderField: "Content-Type")?.lowercased() ?? ""
                    guard contentType.contains("text/event-stream") else {
                        throw HubClientError.invalidResponse("Hub did not respond with an event stream.")
                    }

                    let idleTimeout = sseIdleTimeoutOverride ?? SSEParser.idleTimeoutSeconds(headers: http.allHeaderFields)
                    tracker.markActive()

                    let pollInterval = min(max(idleTimeout / 4, 0.05), 1.0)
                    watchdogTask = Task {
                        while !Task.isCancelled {
                            try? await Task.sleep(nanoseconds: UInt64(pollInterval * 1_000_000_000))
                            if Task.isCancelled { break }
                            if tracker.elapsedSeconds() >= idleTimeout {
                                tracker.markTimedOutAndCancel()
                                break
                            }
                        }
                    }

                    var parser = SSEParser()
                    // Read raw bytes instead of `bytes.lines`: Foundation's AsyncLineSequence skips empty lines,
                    // which are the SSE frame delimiters required to dispatch events.
                    for try await byte in bytes {
                        if Task.isCancelled { break }
                        tracker.markActive()
                        if let event = try parser.feedByte(byte) {
                            continuation.yield(event)
                        }
                    }
                    watchdogTask?.cancel()

                    if tracker.didTimeOut {
                        continuation.finish(throwing: HubClientError.network("SSE heartbeat timeout"))
                    } else {
                        continuation.finish()
                    }
                } catch {
                    watchdogTask?.cancel()
                    if tracker.didTimeOut {
                        continuation.finish(throwing: HubClientError.network("SSE heartbeat timeout"))
                    } else if !Task.isCancelled && !Self.isCancellationError(error) {
                        continuation.finish(throwing: error)
                    } else {
                        continuation.finish()
                    }
                }
            }
            tracker.attachCancel {
                readTask.cancel()
            }
            continuation.onTermination = { _ in
                tracker.clearCancel()
                readTask.cancel()
            }
        }
    }
}
