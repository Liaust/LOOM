import Foundation
import Security
import CryptoKit

public struct MainPairing: Codable, CustomStringConvertible, CustomDebugStringConvertible {
    public let endpoint: String
    public let token: String
    public let clientID: String
    public let certificateDER: Data?

    public init(endpoint: String, token: String, clientID: String, certificateDER: Data? = nil) {
        self.endpoint = endpoint
        self.token = token
        self.clientID = clientID
        self.certificateDER = certificateDER
    }

    public var description: String { "MainPairing(<redacted>)" }
    public var debugDescription: String { description }
}

public struct MainConnectionFailure: Error, LocalizedError, CustomStringConvertible {
    public let code: String
    public let status: Int?
    public let message: String

    public var errorDescription: String? { message }
    public var description: String { "\(code): \(message)" }

    fileprivate init(_ code: String, _ message: String, status: Int? = nil) {
        self.code = code
        self.status = status
        self.message = message
    }
}

public final class MainConnection: NSObject, URLSessionDelegate {
    private static let prefix = "/v1/workspace-client/"
    private static let metadataLimit: Int64 = 8 * 1024 * 1024
    private static let keychainService = "org.example.loom.workspace-mobile.main-connection"
    private static let keychainAccount = "main-pairing-v1"

    private let lock = NSLock()
    private var pairing: MainPairing?
    private var configurationFailure: MainConnectionFailure?
    private var session: URLSession?
    private var transfers: [ObjectIdentifier: Transfer] = [:]

    public override init() {
        super.init()
        do {
            if let saved = try Self.loadPairing() {
                _ = try Self.origin(saved)
                pairing = saved
            }
        } catch {
            configurationFailure = (error as? MainConnectionFailure)
                ?? MainConnectionFailure("main.keychain_invalid", "The saved Main connection could not be read.")
        }
    }

    deinit {
        session?.invalidateAndCancel()
        for transfer in transfers.values {
            transfer.cleanUp()
            transfer.continuation.resume(throwing: MainConnectionFailure("main.cancelled", "The Main connection was closed."))
        }
    }

    public func configure(_ pairing: MainPairing) throws {
        _ = try Self.origin(pairing)
        let previous: URLSession? = try locked {
            try Self.savePairing(pairing)
            let previous = session
            self.pairing = pairing
            configurationFailure = nil
            session = nil
            return previous
        }
        // Old requests must never inherit new credentials or trust anchors.
        previous?.invalidateAndCancel()
    }

    public func info() -> [String: Any] {
        locked {
            ["connectedConfigured": pairing != nil,
             "client_id": pairing?.clientID ?? "",
             "endpoint": pairing?.endpoint ?? ""]
        }
    }

    public func pair(endpoint: String, code: String, certificateDER: Data?) async throws -> [String: Any] {
        let temporary = MainConnection()
        // Pairing has no bearer credential. This transient origin/trust object
        // is never written to Keychain and cannot authorize another endpoint.
        let origin = MainPairing(endpoint: endpoint, token: "pairing-only", clientID: "unpaired", certificateDER: certificateDER)
        _ = try Self.origin(origin)
        temporary.locked { temporary.pairing = origin; temporary.configurationFailure = nil }
        guard let result = try await temporary.json("pair", method: "POST", body: ["code":code]) as? [String:Any],
              let token = result["token"] as? String, let client = result["client"] as? [String:Any], let id = client["client_id"] as? String else {
            throw MainConnectionFailure("main.invalid_pairing", "Main did not return a valid device pairing.")
        }
        try configure(MainPairing(endpoint:endpoint,token:token,clientID:id,certificateDER:certificateDER))
        return client
    }

    public func watch(root: String, paths: [String], event: @escaping ([String:Any]) -> Void) async throws {
        let body = try JSONSerialization.data(withJSONObject:["root":root,"paths":paths])
        _ = try await execute("watch",method:"POST",query:[:],body:body,mode:.events(event))
    }

    public func uploadChunk(id: String, offset: Int64, bytes: Data) async throws -> [String:Any] {
        guard bytes.count <= 1024 * 1024, offset >= 0 else { throw MainConnectionFailure("main.invalid_chunk","Use a bounded native upload chunk.") }
        let value = try await execute("uploads",method:"PUT",query:["action":"chunk","id":id,"offset":String(offset)],body:bytes,mode:.json)
        guard case let .json(data,_) = value, let envelope = try JSONSerialization.jsonObject(with:data) as? [String:Any], envelope["ok"] as? Bool == true,let result = envelope["data"] as? [String:Any] else { throw MainConnectionFailure("main.invalid_response","Main returned an invalid upload receipt.") }
        return result
    }

    public func json(_ route: String, method: String = "GET", query: [String: String] = [:],
                     body: [String: Any]? = nil, enhancedRevision: Bool = false) async throws -> Any {
        let encoded: Data?
        if let body {
            guard JSONSerialization.isValidJSONObject(body),
                  let value = try? JSONSerialization.data(withJSONObject: body),
                  value.count <= Self.metadataLimit else {
                throw MainConnectionFailure("main.invalid_body", "The request requires bounded JSON data.")
            }
            encoded = value
        } else {
            encoded = nil
        }
        let output = try await execute(route, method: method, query: query, body: encoded, mode: .json, enhancedRevision:enhancedRevision)
        guard case let .json(data, status) = output else {
            throw MainConnectionFailure("main.invalid_response", "Main did not return JSON metadata.")
        }
        guard let envelope = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any],
              let ok = envelope["ok"] as? NSNumber, CFGetTypeID(ok) == CFBooleanGetTypeID() else {
            throw MainConnectionFailure("main.invalid_response", "Main returned an invalid JSON envelope.", status: status)
        }
        guard ok.boolValue else {
            // Server summaries, error payloads and underlying URL errors may contain secrets or paths.
            throw MainConnectionFailure("main.rejected", "Main did not accept the request.", status: status)
        }
        guard let data = envelope["data"] else {
            throw MainConnectionFailure("main.invalid_response", "Main returned an incomplete JSON envelope.", status: status)
        }
        return data
    }

    /// Publishes only to a new destination; existing files are never replaced.
    public func download(root: String, path: String, revision: String, destination: URL,
                         maxBytes: Int64, enhancedRevision: Bool = false) async throws -> URL {
        guard !root.isEmpty, Self.validETag(revision), destination.isFileURL,
              !destination.hasDirectoryPath, maxBytes >= 0 else {
            throw MainConnectionFailure("main.invalid_download", "A download needs a root, revision, file destination and byte limit.")
        }
        guard !FileManager.default.fileExists(atPath: destination.path) else {
            throw MainConnectionFailure("main.destination_exists", "The download destination already exists; it was not changed.")
        }
        let output = try await execute("content", method: "GET", query: ["root": root, "path": path],
                                       body: nil, mode: .file(destination, revision, maxBytes), enhancedRevision:enhancedRevision)
        guard case let .file(url) = output else {
            throw MainConnectionFailure("main.invalid_response", "Main did not return a file.")
        }
        return url
    }

    private enum Mode {
        case json
        case file(URL, String, Int64)
        case events(([String:Any]) -> Void)

        var limit: Int64 {
            switch self {
            case .json: return MainConnection.metadataLimit
            case .events: return 256 * 1024
            case let .file(_, _, limit): return limit
            }
        }
    }

    private enum Output {
        case json(Data, Int)
        case file(URL)
    }

    private final class Transfer {
        let mode: Mode
        let host: String
        let port: Int
        let certificate: SecCertificate?
        let cancellation: Cancellation
        let continuation: CheckedContinuation<Output, Error>
        var status: Int?
        var expected: Int64?
        var received: Int64 = 0
        var data = Data()
        var temporaryDirectory: URL?
        var temporaryFile: URL?
        var handle: FileHandle?
        var failure: MainConnectionFailure?

        init(mode: Mode, origin: URLComponents, pairing: MainPairing, cancellation: Cancellation,
             continuation: CheckedContinuation<Output, Error>) {
            self.mode = mode
            self.host = MainConnection.hostname(origin)
            self.port = origin.port ?? 443
            self.certificate = pairing.certificateDER.flatMap { SecCertificateCreateWithData(nil, $0 as CFData) }
            self.cancellation = cancellation
            self.continuation = continuation
        }

        func cleanUp() {
            try? handle?.close()
            handle = nil
            if let temporaryDirectory { try? FileManager.default.removeItem(at: temporaryDirectory) }
        }
    }

    private final class Cancellation {
        private let lock = NSLock()
        private var cancelled = false
        private var task: URLSessionTask?

        func start(_ task: URLSessionTask) {
            lock.lock()
            self.task = task
            if cancelled { task.cancel() } else { task.resume() }
            lock.unlock()
        }

        func cancel() {
            lock.lock()
            cancelled = true
            task?.cancel()
            lock.unlock()
        }

        func finish<T>(_ body: () throws -> T) throws -> T {
            lock.lock()
            defer { task = nil; lock.unlock() }
            guard !cancelled else {
                throw MainConnectionFailure("main.cancelled", "The Main request was cancelled.")
            }
            return try body()
        }
    }

    private func locked<T>(_ body: () throws -> T) rethrows -> T {
        lock.lock()
        defer { lock.unlock() }
        return try body()
    }

    private func execute(_ route: String, method: String, query: [String: String], body: Data?,
                         mode: Mode, enhancedRevision: Bool = false) async throws -> Output {
        let cancellation = Cancellation()
        return try await withTaskCancellationHandler(operation: {
            try await withCheckedThrowingContinuation { continuation in
                do {
                    try locked {
                        guard let pairing else {
                            throw configurationFailure ?? MainConnectionFailure("main.not_configured", "Main is not configured.")
                        }
                        let origin = try Self.origin(pairing)
                        let request = try Self.request(origin, pairing: pairing, route: route,
                                                       method: method, query: query, body: body, mode: mode, enhancedRevision:enhancedRevision)
                        if session == nil {
                            let configuration = URLSessionConfiguration.ephemeral
                            configuration.urlCache = nil
                            configuration.httpCookieStorage = nil
                            configuration.httpShouldSetCookies = false
                            configuration.urlCredentialStorage = nil
                            configuration.requestCachePolicy = .reloadIgnoringLocalCacheData
                            configuration.timeoutIntervalForRequest = 12
                            configuration.timeoutIntervalForResource = 30 * 60
                            let delegate = SessionDelegate(owner: self)
                            let queue = OperationQueue()
                            queue.maxConcurrentOperationCount = 1
                            session = URLSession(configuration: configuration, delegate: delegate, delegateQueue: queue)
                        }
                        guard let session else {
                            throw MainConnectionFailure("main.transport_error", "The native Main session is unavailable.")
                        }
                        let task = session.dataTask(with: request)
                        transfers[ObjectIdentifier(task)] = Transfer(mode: mode, origin: origin, pairing: pairing,
                                                                    cancellation: cancellation, continuation: continuation)
                        cancellation.start(task)
                    }
                } catch {
                    continuation.resume(throwing: (error as? MainConnectionFailure)
                        ?? MainConnectionFailure("main.request_failed", "The Main request could not be prepared."))
                }
            }
        }, onCancel: { cancellation.cancel() })
    }

    private static func request(_ origin: URLComponents, pairing: MainPairing, route: String,
                                method: String, query: [String: String], body: Data?, mode: Mode, enhancedRevision: Bool = false) throws -> URLRequest {
        var relative = route
        if relative.hasPrefix(prefix) { relative.removeFirst(prefix.count) }
        else if relative.hasPrefix("/") { relative.removeFirst() }
        let allowed = CharacterSet(charactersIn: "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_")
        let segments = relative.split(separator: "/", omittingEmptySubsequences: false)
        guard !segments.isEmpty, segments.allSatisfy({ !$0.isEmpty && $0.unicodeScalars.allSatisfy(allowed.contains) }),
              ["GET", "POST", "PUT", "PATCH", "DELETE"].contains(method),
              method != "GET" || body == nil else {
            throw MainConnectionFailure("main.invalid_route", "Use a supported workspace-client route and method.")
        }
        var components = origin
        components.path = prefix + relative
        components.queryItems = query.isEmpty ? nil : query.keys.sorted().map { URLQueryItem(name: $0, value: query[$0]) }
        guard let url = components.url else {
            throw MainConnectionFailure("main.invalid_route", "The workspace-client request is invalid.")
        }
        var request = URLRequest(url: url)
        request.httpMethod = method
        request.httpShouldHandleCookies = false
        request.httpBody = body
        if relative != "pair" { request.setValue("Bearer " + pairing.token, forHTTPHeaderField: "Authorization") }
        request.setValue("identity", forHTTPHeaderField: "Accept-Encoding")
        if enhancedRevision { request.setValue("stat-v2",forHTTPHeaderField:"X-Loom-File-Revision") }
        if body != nil { request.setValue(relative == "uploads" && method == "PUT" ? "application/octet-stream" : "application/json", forHTTPHeaderField: "Content-Type") }
        if relative == "uploads",method == "PUT",let body {
            request.setValue("sha256:"+SHA256.hash(data:body).map { String(format:"%02x",$0) }.joined(),forHTTPHeaderField:"X-LOOM-SHA256")
        }
        switch mode {
        case .json: request.setValue("application/json", forHTTPHeaderField: "Accept")
        case .events:
            request.setValue("text/event-stream",forHTTPHeaderField:"Accept")
            request.setValue("shallow-v1",forHTTPHeaderField:"X-Loom-Watch-Observation")
            request.timeoutInterval = 60
        case let .file(_, revision, _):
            request.setValue("application/octet-stream", forHTTPHeaderField: "Accept")
            // Main currently emits weak validators; If-Match requires a strong validator.
            if !revision.hasPrefix("W/") { request.setValue(revision, forHTTPHeaderField: "If-Match") }
        }
        return request
    }

    private static func origin(_ pairing: MainPairing) throws -> URLComponents {
        guard var origin = URLComponents(string: pairing.endpoint), origin.scheme?.lowercased() == "https",
              origin.user == nil, origin.password == nil, origin.query == nil, origin.fragment == nil,
              origin.percentEncodedPath.isEmpty || origin.percentEncodedPath == "/", origin.percentEncodedHost == origin.host,
              origin.port == nil || (1...65535).contains(origin.port!), origin.url != nil,
              privateHost(hostname(origin)),
              !pairing.token.isEmpty, pairing.token.utf8.count <= 8192,
              pairing.token.utf8.allSatisfy({ (33...126).contains($0) }),
              !pairing.clientID.isEmpty, pairing.clientID.utf8.count <= 256,
              pairing.clientID.utf8.allSatisfy({ (33...126).contains($0) }) else {
            throw MainConnectionFailure("main.invalid_pairing", "Use a private HTTPS origin and valid native client credentials.")
        }
        if let der = pairing.certificateDER {
            guard der.count <= 128 * 1024, SecCertificateCreateWithData(nil, der as CFData) != nil else {
                throw MainConnectionFailure("main.invalid_certificate", "The Main trust anchor must be a DER certificate.")
            }
        }
        origin.scheme = "https"
        return origin
    }

    private static func hostname(_ origin: URLComponents) -> String {
        let host = origin.host?.lowercased() ?? ""
        return host.hasPrefix("[") && host.hasSuffix("]") ? String(host.dropFirst().dropLast()) : host
    }

    private static func privateHost(_ host: String) -> Bool {
        if host.contains(":") {
            // ULA or link-local IPv6 only; no zone IDs, mapped IPv4 or public addresses.
            var address = in6_addr()
            guard !host.contains("%"), !host.contains("."),
                  host.withCString({ inet_pton(AF_INET6, $0, &address) }) == 1,
                  let first = host.split(separator: ":", omittingEmptySubsequences: false).first,
                  first.count == 4, let word = UInt16(first, radix: 16) else { return false }
            return word & 0xfe00 == 0xfc00 || word & 0xffc0 == 0xfe80
        }
        let pieces = host.split(separator: ".", omittingEmptySubsequences: false)
        if pieces.count == 4, pieces.allSatisfy({ !$0.isEmpty && $0.utf8.allSatisfy({ (48...57).contains($0) }) }) {
            let numbers = pieces.compactMap { UInt8($0) }
            guard numbers.count == 4, zip(pieces, numbers).allSatisfy({ String($0.0) == String($0.1) }) else { return false }
            return numbers[0] == 10 || (numbers[0] == 172 && (16...31).contains(numbers[1]))
                || (numbers[0] == 192 && numbers[1] == 168)
                || (numbers[0] == 100 && (64...127).contains(numbers[1]))
                || (numbers[0] == 169 && numbers[1] == 254)
        }
        let allowed = CharacterSet(charactersIn: "abcdefghijklmnopqrstuvwxyz0123456789-")
        guard pieces.allSatisfy({ !$0.isEmpty && $0.count <= 63 && $0.first != "-" && $0.last != "-"
            && $0.unicodeScalars.allSatisfy(allowed.contains) }),
              host.count <= 253, host.utf8.contains(where: { (97...122).contains($0) }) else { return false }
        // Private DNS names are syntax-checked, not resolved here. Reject numeric host aliases.
        if pieces.count == 1 { return host.utf8.first.map { (97...122).contains($0) } ?? false }
        return [".local", ".internal", ".lan", ".home.arpa"].contains(where: host.hasSuffix)
    }

    private static func validETag(_ value: String) -> Bool {
        let tag = value.hasPrefix("W/") ? String(value.dropFirst(2)) : value
        return tag.count >= 2 && tag.utf8.count <= 1024 && tag.first == "\"" && tag.last == "\""
            && tag.dropFirst().dropLast().utf8.allSatisfy { $0 == 33 || (35...126).contains($0) }
    }

    private static var keychainQuery: [String: Any] {
        [kSecClass as String: kSecClassGenericPassword,
         kSecAttrService as String: keychainService, kSecAttrAccount as String: keychainAccount,
         kSecAttrSynchronizable as String: false]
    }

    private static func loadPairing() throws -> MainPairing? {
        var query = keychainQuery
        query[kSecReturnData as String] = true
        query[kSecMatchLimit as String] = kSecMatchLimitOne
        var result: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &result)
        if status == errSecItemNotFound { return nil }
        guard status == errSecSuccess, let data = result as? Data else {
            throw MainConnectionFailure("main.keychain_unavailable", "The native Main connection is unavailable in Keychain.")
        }
        guard let pairing = try? JSONDecoder().decode(MainPairing.self, from: data) else {
            throw MainConnectionFailure("main.keychain_invalid", "The saved Main connection is invalid; it was not removed.")
        }
        return pairing
    }

    private static func savePairing(_ pairing: MainPairing) throws {
        guard let data = try? JSONEncoder().encode(pairing) else {
            throw MainConnectionFailure("main.invalid_pairing", "The native Main connection could not be encoded.")
        }
        let attributes: [String: Any] = [kSecValueData as String: data,
                                        kSecAttrAccessible as String: kSecAttrAccessibleWhenUnlockedThisDeviceOnly]
        var status = SecItemUpdate(keychainQuery as CFDictionary, attributes as CFDictionary)
        if status == errSecItemNotFound {
            var item = keychainQuery
            attributes.forEach { item[$0.key] = $0.value }
            status = SecItemAdd(item as CFDictionary, nil)
        }
        guard status == errSecSuccess else {
            throw MainConnectionFailure("main.keychain_unavailable", "The native Main connection could not be saved in Keychain (OSStatus \(status)).")
        }
    }

    private static func httpFailure(_ status: Int) -> MainConnectionFailure {
        switch status {
        case 400, 422: return MainConnectionFailure("main.invalid_request", "Main couldn't use this file request. Refresh the folder and check the path.", status: status)
        case 401: return MainConnectionFailure("main.unauthorized", "Main authentication failed; local files were preserved.", status: status)
        case 403: return MainConnectionFailure("main.forbidden", "Main denied this client access; local files were preserved.", status: status)
        case 404: return MainConnectionFailure("main.not_found", "This file or operation was not found on Main. Refresh the folder.", status: status)
        case 409: return MainConnectionFailure("main.conflict", "Main reported a conflict; local files were preserved.", status: status)
        case 412: return MainConnectionFailure("main.revision_changed", "The requested Main revision has changed.", status: status)
        case 429: return MainConnectionFailure("main.busy", "Main is busy. Wait a moment, then try again.", status: status)
        case 500...599: return MainConnectionFailure("main.unavailable", "Main is temporarily unavailable (HTTP \(status)). Local files are preserved.", status: status)
        default: return MainConnectionFailure("main.http_error", "Main could not complete the request (HTTP \(status)).", status: status)
        }
    }

    private func receive(_ task: URLSessionDataTask, response: URLResponse) -> URLSession.ResponseDisposition {
        locked {
            guard let transfer = transfers[ObjectIdentifier(task)], transfer.failure == nil else { return .cancel }
            do {
                guard let http = response as? HTTPURLResponse else {
                    throw MainConnectionFailure("main.invalid_response", "Main did not return an HTTP response.")
                }
                transfer.status = http.statusCode
                guard let url = http.url, let origin = URLComponents(url: url, resolvingAgainstBaseURL: false),
                      origin.scheme == "https", Self.hostname(origin) == transfer.host,
                      (origin.port ?? 443) == transfer.port, origin.path.hasPrefix(Self.prefix) else {
                    throw MainConnectionFailure("main.origin_changed", "The response did not come from the configured Main origin.")
                }
                guard (200...299).contains(http.statusCode) else { throw Self.httpFailure(http.statusCode) }
                if let encoding = http.value(forHTTPHeaderField: "Content-Encoding"), encoding.lowercased() != "identity" {
                    throw MainConnectionFailure("main.invalid_response", "Encoded transfer bodies are not supported.", status: http.statusCode)
                }
                if let value = http.value(forHTTPHeaderField: "Content-Length") {
                    guard !value.isEmpty, value.utf8.allSatisfy({ (48...57).contains($0) }), let size = Int64(value) else {
                        throw MainConnectionFailure("main.invalid_response", "Main returned an invalid content length.", status: http.statusCode)
                    }
                    guard size <= transfer.mode.limit else {
                        throw MainConnectionFailure("main.response_too_large", "The Main response exceeds the configured byte limit.", status: http.statusCode)
                    }
                    transfer.expected = size
                }
                switch transfer.mode {
                case .json:
                    guard http.mimeType?.lowercased() == "application/json" else {
                        throw MainConnectionFailure("main.invalid_response", "Main did not return JSON metadata.", status: http.statusCode)
                    }
                case .events:
                    guard http.mimeType?.lowercased() == "text/event-stream" else { throw MainConnectionFailure("main.invalid_response","Main did not return a file notification stream.") }
                case let .file(destination, revision, _):
                    guard http.statusCode == 200, http.value(forHTTPHeaderField: "Content-Range") == nil,
                          transfer.expected != nil else {
                        throw MainConnectionFailure("main.invalid_response", "A complete file with a declared byte length is required.", status: http.statusCode)
                    }
                    guard http.value(forHTTPHeaderField: "ETag") == revision else {
                        throw MainConnectionFailure("main.revision_changed", "The downloaded revision does not match the requested revision.", status: http.statusCode)
                    }
                    let directory = destination.deletingLastPathComponent()
                        .appendingPathComponent(".loom-main-" + UUID().uuidString, isDirectory: true)
                    try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false,
                                                            attributes: [.posixPermissions: 0o700])
                    transfer.temporaryDirectory = directory
                    let file = directory.appendingPathComponent("content")
                    guard FileManager.default.createFile(atPath: file.path, contents: nil, attributes: [.posixPermissions: 0o600]) else {
                        throw MainConnectionFailure("main.file_io", "The native download staging file could not be created.")
                    }
                    transfer.temporaryFile = file
                    transfer.handle = try FileHandle(forWritingTo: file)
                }
                return .allow
            } catch {
                transfer.failure = (error as? MainConnectionFailure)
                    ?? MainConnectionFailure("main.file_io", "The native download could not be prepared.", status: transfer.status)
                return .cancel
            }
        }
    }

    private func receive(_ task: URLSessionDataTask, data: Data) {
        locked {
            guard let transfer = transfers[ObjectIdentifier(task)], transfer.failure == nil else { return }
            let size = Int64(data.count)
            guard size <= transfer.mode.limit - transfer.received,
                  transfer.expected.map({ size <= $0 - transfer.received }) ?? true else {
                transfer.failure = MainConnectionFailure("main.response_too_large", "Main sent more bytes than permitted or declared.", status: transfer.status)
                task.cancel()
                return
            }
            do {
                switch transfer.mode {
                case .json: transfer.data.append(data)
                case let .events(event):
                    transfer.data.append(data)
                    while let delimiter = transfer.data.range(of:Data("\n\n".utf8)) {
                        let frame = transfer.data.subdata(in:0..<delimiter.lowerBound)
                        transfer.data.removeSubrange(0..<delimiter.upperBound)
                        if let line = String(data:frame,encoding:.utf8),line.hasPrefix("data: "),let value = try? JSONSerialization.jsonObject(with:Data(line.dropFirst(6).utf8)) as? [String:Any] { event(value) }
                    }
                case .file:
                    guard let handle = transfer.handle else {
                        throw MainConnectionFailure("main.file_io", "The native staging file is unavailable.")
                    }
                    try handle.write(contentsOf: data)
                }
                transfer.received += size
            } catch {
                transfer.failure = MainConnectionFailure("main.file_io", "The native download could not be written; existing files were preserved.", status: transfer.status)
                task.cancel()
            }
        }
    }

    private func complete(_ task: URLSessionTask, error: Error?) {
        guard let transfer = locked({ transfers.removeValue(forKey: ObjectIdentifier(task)) }) else { return }
        defer { transfer.cleanUp() }
        do {
            let output = try transfer.cancellation.finish {
                if let failure = transfer.failure { throw failure }
                if let error {
                    let cancelled = (error as? URLError)?.code == .cancelled
                    throw MainConnectionFailure(cancelled ? "main.cancelled" : "main.transport_error",
                                                cancelled ? "The Main request was cancelled." : "The secure Main request failed; local files were preserved.",
                                                status: transfer.status)
                }
                guard let status = transfer.status,
                      transfer.expected.map({ $0 == transfer.received }) ?? true else {
                    throw MainConnectionFailure("main.truncated", "Main did not deliver the complete declared response.", status: transfer.status)
                }
                switch transfer.mode {
                case .json: return Output.json(transfer.data, status)
                case .events: return Output.json(Data(),status)
                case let .file(destination, _, _):
                    guard let handle = transfer.handle, let file = transfer.temporaryFile else {
                        throw MainConnectionFailure("main.file_io", "The native download staging file is unavailable.")
                    }
                    try handle.synchronize()
                    try handle.close()
                    transfer.handle = nil
                    let attributes = try FileManager.default.attributesOfItem(atPath: file.path)
                    guard (attributes[.size] as? NSNumber)?.int64Value == transfer.received else {
                        throw MainConnectionFailure("main.truncated", "The native staging file is incomplete.", status: status)
                    }
                    // A same-volume move publishes exact bytes only after every check passes.
                    try FileManager.default.moveItem(at: file, to: destination)
                    return Output.file(destination)
                }
            }
            transfer.continuation.resume(returning: output)
        } catch {
            transfer.continuation.resume(throwing: (error as? MainConnectionFailure)
                ?? MainConnectionFailure("main.file_io", "The native download could not be published; existing files were preserved.", status: transfer.status))
        }
    }

    private func challenge(_ task: URLSessionTask, challenge: URLAuthenticationChallenge,
                           completion: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        let transfer = locked { transfers[ObjectIdentifier(task)] }
        guard let transfer else {
            completion(.cancelAuthenticationChallenge, nil)
            return
        }
        guard challenge.protectionSpace.authenticationMethod == NSURLAuthenticationMethodServerTrust else {
            locked {
                transfer.failure = MainConnectionFailure("main.unauthorized", "Main authentication failed; local files were preserved.",
                    status: (challenge.failureResponse as? HTTPURLResponse)?.statusCode)
            }
            completion(.cancelAuthenticationChallenge, nil)
            return
        }
        let host = challenge.protectionSpace.host.lowercased()
        guard host == transfer.host || (transfer.host.contains(":") && host == "[" + transfer.host + "]"),
              challenge.protectionSpace.port == transfer.port,
              let trust = challenge.protectionSpace.serverTrust else {
            locked {
                transfer.failure = MainConnectionFailure("main.tls_untrusted", "The TLS challenge did not match the configured Main origin.")
            }
            completion(.cancelAuthenticationChallenge, nil)
            return
        }
        guard let certificate = transfer.certificate else {
            completion(.performDefaultHandling, nil)
            return
        }
        let policy = SecPolicyCreateSSL(true, transfer.host as CFString)
        guard SecTrustSetPolicies(trust, policy) == errSecSuccess,
              SecTrustSetAnchorCertificates(trust, [certificate] as CFArray) == errSecSuccess,
              SecTrustSetAnchorCertificatesOnly(trust, true) == errSecSuccess,
              SecTrustSetNetworkFetchAllowed(trust, false) == errSecSuccess,
              SecTrustEvaluateWithError(trust, nil) else {
            locked {
                transfer.failure = MainConnectionFailure("main.tls_untrusted", "Main's certificate could not be verified for the configured host.")
            }
            completion(.cancelAuthenticationChallenge, nil)
            return
        }
        completion(.useCredential, URLCredential(trust: trust))
    }

    // URLSession retains its delegate. A weak proxy avoids retaining the owner indefinitely.
    private final class SessionDelegate: NSObject, URLSessionDataDelegate {
        weak var owner: MainConnection?
        init(owner: MainConnection) { self.owner = owner }

        func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive response: URLResponse,
                        completionHandler: @escaping (URLSession.ResponseDisposition) -> Void) {
            completionHandler(owner?.receive(dataTask, response: response) ?? .cancel)
        }

        func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive data: Data) {
            owner?.receive(dataTask, data: data)
        }

        func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: Error?) {
            owner?.complete(task, error: error)
        }

        func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                        newRequest request: URLRequest, completionHandler: @escaping (URLRequest?) -> Void) {
            if let owner {
                owner.locked {
                    owner.transfers[ObjectIdentifier(task)]?.failure = MainConnectionFailure(
                        "main.redirect_denied", "Main redirects are not permitted.", status: response.statusCode)
                }
            }
            completionHandler(nil)
            task.cancel()
        }

        func urlSession(_ session: URLSession, task: URLSessionTask, didReceive challenge: URLAuthenticationChallenge,
                        completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
            guard let owner else { completionHandler(.cancelAuthenticationChallenge, nil); return }
            owner.challenge(task, challenge: challenge, completion: completionHandler)
        }
    }
}
