import Foundation

/// URLSession redirect guard ensuring Authorization tokens never leak across origins or non-`/api/` paths.
private final class SameOriginRedirectDelegate: NSObject, URLSessionTaskDelegate, @unchecked Sendable {
    func urlSession(
        _ session: URLSession,
        task: URLSessionTask,
        willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest,
        completionHandler: @escaping (URLRequest?) -> Void
    ) {
        guard let originalURL = task.originalRequest?.url,
              let nextURL = request.url,
              originalURL.scheme?.lowercased() == "https",
              nextURL.scheme?.lowercased() == "https",
              originalURL.host?.lowercased() == nextURL.host?.lowercased(),
              (originalURL.port ?? 443) == (nextURL.port ?? 443),
              nextURL.user == nil,
              nextURL.password == nil,
              nextURL.path.hasPrefix("/api/")
        else {
            completionHandler(nil)
            return
        }
        if task.originalRequest?.httpMethod != "GET" && response.statusCode != 307 && response.statusCode != 308 {
            completionHandler(nil)
            return
        }
        completionHandler(request)
    }
}

public final class HubClient: HubTransportProtocol, @unchecked Sendable {
    private let redirectDelegate = SameOriginRedirectDelegate()
    private let baseConfiguration: URLSessionConfiguration?
    private let sessionLock = NSLock()
    private var _restSession: URLSession
    private var _streamSession: URLSession
    let feedTimeoutSeconds: TimeInterval
    let detailTimeoutSeconds: TimeInterval
    let sseIdleTimeoutOverride: TimeInterval?

    public static func isCancellationError(_ error: Error) -> Bool {
        if error is CancellationError {
            return true
        }
        if let urlError = error as? URLError, urlError.code == .cancelled {
            return true
        }
        let nsError = error as NSError
        return nsError.domain == NSURLErrorDomain && nsError.code == NSURLErrorCancelled
    }

    public init(
        configuration: URLSessionConfiguration? = nil,
        feedTimeoutSeconds: TimeInterval = 15,
        detailTimeoutSeconds: TimeInterval = 6,
        sseIdleTimeoutOverride: TimeInterval? = nil
    ) {
        self.baseConfiguration = configuration?.copy() as? URLSessionConfiguration
        self.feedTimeoutSeconds = max(feedTimeoutSeconds, 0.05)
        self.detailTimeoutSeconds = max(detailTimeoutSeconds, 0.05)
        self.sseIdleTimeoutOverride = sseIdleTimeoutOverride
        let sessions = Self.makeSessions(
            baseConfiguration: self.baseConfiguration,
            delegate: redirectDelegate
        )
        self._restSession = sessions.rest
        self._streamSession = sessions.stream
    }

    deinit {
        sessionLock.lock()
        let rest = _restSession
        let stream = _streamSession
        sessionLock.unlock()
        rest.finishTasksAndInvalidate()
        stream.finishTasksAndInvalidate()
    }

    /// Evicts pooled HTTP/2 / TCP connections left half-open across background sleep,
    /// NAT timeouts, or interface handoffs by rotating to fresh ephemeral URLSessions.
    public func rotateTransports() {
        let next = Self.makeSessions(
            baseConfiguration: baseConfiguration,
            delegate: redirectDelegate
        )
        sessionLock.lock()
        let oldRest = _restSession
        let oldStream = _streamSession
        _restSession = next.rest
        _streamSession = next.stream
        sessionLock.unlock()
        oldRest.finishTasksAndInvalidate()
        oldStream.finishTasksAndInvalidate()
    }

    var restSession: URLSession {
        sessionLock.withLock { _restSession }
    }

    var streamSession: URLSession {
        sessionLock.withLock { _streamSession }
    }

    private static func makeSessions(
        baseConfiguration: URLSessionConfiguration?,
        delegate: URLSessionDelegate
    ) -> (rest: URLSession, stream: URLSession) {
        let restConfig = (baseConfiguration?.copy() as? URLSessionConfiguration) ?? URLSessionConfiguration.ephemeral
        restConfig.timeoutIntervalForRequest = 20
        restConfig.timeoutIntervalForResource = 30
        restConfig.waitsForConnectivity = false
        let rest = URLSession(configuration: restConfig, delegate: delegate, delegateQueue: nil)

        let streamConfig = (baseConfiguration?.copy() as? URLSessionConfiguration) ?? URLSessionConfiguration.ephemeral
        streamConfig.timeoutIntervalForRequest = SSEParser.legacyIdleTimeoutSeconds
        streamConfig.timeoutIntervalForResource = 0
        streamConfig.waitsForConnectivity = false
        let stream = URLSession(configuration: streamConfig, delegate: delegate, delegateQueue: nil)
        return (rest, stream)
    }

    public func pair(origin: String, code: String, deviceName: String) async throws -> HubCredentials {
        let cleanOrigin = try HubOrigin.canonicalOrigin(origin)
        let trimmedName = deviceName.trimmingCharacters(in: .whitespacesAndNewlines)
        let body: [String: Any] = [
            "code": code.trimmingCharacters(in: .whitespacesAndNewlines),
            "kind": "browser",
            "name": trimmedName.isEmpty ? "Duomu iOS" : trimmedName,
            "os": "ios",
            "want_token": true
        ]
        let reply = try await postJSON(origin: cleanOrigin, path: "/api/pair", token: nil, body: body)
        guard (reply["ok"] as? Bool) == true,
              let deviceId = reply["id"] as? String,
              let token = reply["token"] as? String,
              HubOrigin.isValidDeviceID(deviceId),
              HubOrigin.isValidBearerToken(token)
        else {
            throw HubClientError.invalidCredentials
        }
        let credentials = HubCredentials(
            origin: cleanOrigin,
            deviceId: deviceId,
            token: token,
            deviceName: trimmedName.isEmpty ? "Duomu iOS" : trimmedName
        )
        try await verifySession(credentials)
        return credentials
    }

    public func verifySession(_ credentials: HubCredentials) async throws {
        let reply = try await getJSON(credentials: credentials, path: "/api/session")
        guard (reply["ok"] as? Bool) == true else {
            throw HubClientError.invalidResponse("Hub did not verify the paired session.")
        }
    }

    public func fetchDecisionDetail(_ credentials: HubCredentials, id: String) async throws -> [String: Any] {
        try await getJSON(credentials: credentials, path: "/api/super/decision", query: ["id": id])
    }

    public func fetchPending(_ credentials: HubCredentials) async throws -> [PendingDecision] {
        let superView = try await getJSON(
            credentials: credentials,
            path: "/api/super",
            query: ["workers": "summary", "entries": "0"]
        )
        let dashboard = SnapshotProjection.project(superView: superView, pendingFetchedAt: Date())
        return dashboard.allPending
    }

    public func submitDecision(_ credentials: HubCredentials, id: String, choice: String?, reply: String?) async throws {
        var body: [String: Any] = ["id": id]
        if let reply {
            body["reply"] = reply
        } else if let choice {
            body["choice"] = choice
        }
        let result = try await postJSON(
            origin: credentials.origin,
            path: "/api/super/decide",
            token: credentials.token,
            body: body
        )
        guard (result["ok"] as? Bool) == true else {
            throw HubClientError.invalidResponse("Hub did not confirm the decision.")
        }
    }

    public func cancelAutoPick(_ credentials: HubCredentials, id: String) async throws {
        let result = try await postJSON(
            origin: credentials.origin,
            path: "/api/super/auto-pick/cancel",
            token: credentials.token,
            body: ["id": id]
        )
        // HTTP 200 is success per contract; a 200 with explicit ok:false is still a rejection.
        if let ok = result["ok"] as? Bool, !ok {
            throw HubClientError.invalidResponse("Hub did not confirm the auto-pick cancellation.")
        }
    }

    public func fetchAutoPickReceipts(
        _ credentials: HubCredentials,
        after cursor: Int?
    ) async throws -> AutoPickReceiptPage? {
        var query: [String: String] = [:]
        if let cursor {
            query["after"] = String(cursor)
        }
        do {
            let json = try await getJSON(
                credentials: credentials,
                path: "/api/super/auto-picks",
                query: query
            )
            return AutoPickReceiptPage.parse(json)
        } catch let error as HubClientError where error.isNotFoundOrUnsupported {
            // Old Hub without the receipt log: feature absent, callers degrade silently.
            return nil
        }
    }

    public func revokeDevice(_ credentials: HubCredentials) async throws {
        guard HubOrigin.isValidDeviceID(credentials.deviceId) else {
            throw HubClientError.invalidCredentials
        }
        let result = try await postJSON(
            origin: credentials.origin,
            path: "/api/devices/\(credentials.deviceId)/delete",
            token: credentials.token,
            body: [:]
        )
        guard (result["ok"] as? Bool) == true else {
            throw HubClientError.invalidResponse("Hub did not confirm unpairing.")
        }
    }

    // MARK: - APNs Remote Push & Live Activity Token Registration

    public func registerAPNs(_ credentials: HubCredentials, payload: APNsRegistrationPayload) async throws {
        let encoder = JSONEncoder()
        let encoded = try encoder.encode(payload)
        let result = try await postRawJSON(
            origin: credentials.origin,
            path: "/api/push/apns/register",
            token: credentials.token,
            bodyData: encoded
        )
        if let ok = result["ok"] as? Bool, !ok {
            let msg = (result["error"] as? String) ?? "Hub rejected APNs registration."
            throw HubClientError.invalidResponse(msg)
        }
    }

    public func unregisterAPNs(_ credentials: HubCredentials, deviceToken: String?) async throws {
        var body: [String: Any] = [:]
        if let deviceToken, !deviceToken.isEmpty {
            body["device_token"] = deviceToken
        }
        _ = try await postJSON(
            origin: credentials.origin,
            path: "/api/push/apns/unregister",
            token: credentials.token,
            body: body
        )
    }

    public func sendAPNsTest(_ credentials: HubCredentials, deviceToken: String?) async throws -> APNsTestResult {
        var body: [String: Any] = [:]
        if let deviceToken, !deviceToken.isEmpty {
            body["device_token"] = deviceToken
        }
        let data = try JSONSerialization.data(withJSONObject: body)
        var req = try buildRequest(origin: credentials.origin, path: "/api/push/apns/test", token: credentials.token)
        req.httpMethod = "POST"
        req.setValue("application/json; charset=utf-8", forHTTPHeaderField: "Content-Type")
        req.httpBody = data

        let (respData, response): (Data, URLResponse)
        do {
            (respData, response) = try await restSession.data(for: req)
        } catch {
            if Self.isCancellationError(error) || Task.isCancelled {
                throw CancellationError()
            }
            throw HubClientError.network(error.localizedDescription)
        }
        guard let http = response as? HTTPURLResponse else {
            throw HubClientError.invalidResponse("Non-HTTP response from Hub.")
        }
        if http.statusCode == 401 {
            throw HubClientError.httpStatus(401)
        }
        let json = (try? JSONSerialization.jsonObject(with: respData)) as? [String: Any]
        if !(200...299).contains(http.statusCode) {
            if let message = (json?["error"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines),
               !message.isEmpty {
                return APNsTestResult(ok: false, detail: message)
            }
            throw HubClientError.httpStatus(http.statusCode)
        }
        guard let result = json else {
            throw HubClientError.invalidJSON
        }
        let ok = (result["ok"] as? Bool) == true
        let detail = (result["error"] as? String) ?? (ok ? "Test notification dispatched." : "APNs test failed.")
        return APNsTestResult(ok: ok, detail: detail)
    }

    // MARK: - Low-level HTTP helpers

    func getJSON(
        credentials: HubCredentials,
        path: String,
        query: [String: String] = [:]
    ) async throws -> [String: Any] {
        let req = try buildRequest(
            origin: credentials.origin,
            path: path,
            token: credentials.token,
            query: query
        )
        return try await executeJSON(req)
    }

    private func postJSON(
        origin: String,
        path: String,
        token: String?,
        body: [String: Any]
    ) async throws -> [String: Any] {
        let data = try JSONSerialization.data(withJSONObject: body)
        return try await postRawJSON(origin: origin, path: path, token: token, bodyData: data)
    }

    private func postRawJSON(
        origin: String,
        path: String,
        token: String?,
        bodyData: Data
    ) async throws -> [String: Any] {
        var req = try buildRequest(origin: origin, path: path, token: token)
        req.httpMethod = "POST"
        req.setValue("application/json; charset=utf-8", forHTTPHeaderField: "Content-Type")
        req.httpBody = bodyData
        return try await executeJSON(req)
    }

    internal func buildRequest(
        origin: String,
        path: String,
        token: String?,
        query: [String: String] = [:],
        accept: String = "application/json"
    ) throws -> URLRequest {
        let cleanOrigin = try HubOrigin.canonicalOrigin(origin)
        guard path.hasPrefix("/api/"), !path.contains("..") else {
            throw HubClientError.unauthorizedRedirect
        }
        guard var components = URLComponents(string: "\(cleanOrigin)\(path)") else {
            throw HubOriginError.invalidOrigin
        }
        if !query.isEmpty {
            components.queryItems = query.keys.sorted().map { URLQueryItem(name: $0, value: query[$0]) }
            // Foundation's URLComponents leaves '+' unescaped in query items, which
            // application/x-www-form-urlencoded servers decode as space (breaking RFC3339 +08:00).
            if let encoded = components.percentEncodedQuery {
                components.percentEncodedQuery = encoded.replacingOccurrences(of: "+", with: "%2B")
            }
        }
        guard let url = components.url else {
            throw HubOriginError.invalidOrigin
        }
        var request = URLRequest(url: url)
        request.setValue(accept, forHTTPHeaderField: "Accept")
        if let token, !token.isEmpty {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        return request
    }

    private func executeJSON(_ request: URLRequest) async throws -> [String: Any] {
        let (data, response): (Data, URLResponse)
        do {
            (data, response) = try await restSession.data(for: request)
        } catch {
            if Self.isCancellationError(error) || Task.isCancelled {
                throw CancellationError()
            }
            throw HubClientError.network(error.localizedDescription)
        }
        guard let http = response as? HTTPURLResponse else {
            throw HubClientError.invalidResponse("Non-HTTP response from Hub.")
        }
        guard (200...299).contains(http.statusCode) else {
            throw HubClientError.httpStatus(http.statusCode)
        }
        guard let object = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] else {
            throw HubClientError.invalidJSON
        }
        return object
    }
}
