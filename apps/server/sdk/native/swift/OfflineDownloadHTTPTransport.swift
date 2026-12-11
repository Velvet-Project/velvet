import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif
#if canImport(CryptoKit)

/// Bounded URLSession ranges using generated routing and the account's existing
/// request authorization. Each request owns an ephemeral delegate so error
/// headers, cancellation and an ignored Range are handled before buffering media.
public final class OfflineDownloadHTTPTransport: @unchecked Sendable {
    private let scope: OfflineScope
    private let apiConfiguration: VelvetServerSDKAPIConfiguration
    private let configuration: URLSessionConfiguration
    private let authorize: @Sendable (URLRequest) async throws -> URLRequest
    private let answerCheck: @Sendable (HTTPURLResponse) -> Bool
    /// `answerCheck` sees each answer's status and headers before any of its body is read. Returning
    /// false refuses the answer as `.accountMismatch` (an app names an answer made for another
    /// account than the one it signed in as; Core's `Velvet-Account`), and none of its bytes are kept.
    public init(scope: OfflineScope, apiConfiguration: VelvetServerSDKAPIConfiguration,
        configuration: URLSessionConfiguration = .ephemeral,
        authorize: @escaping @Sendable (URLRequest) async throws -> URLRequest = { $0 },
        answerCheck: @escaping @Sendable (HTTPURLResponse) -> Bool = { _ in true }) {
        self.scope = scope; self.apiConfiguration = apiConfiguration
        let copy = configuration.copy() as! URLSessionConfiguration
        copy.urlCache = nil; copy.requestCachePolicy = .reloadIgnoringLocalCacheData
        self.configuration = copy; self.authorize = authorize; self.answerCheck = answerCheck
    }
    public func fetch(_ input: OfflineDownloadRequest) async throws -> OfflineDownloadResponse {
        guard let scene = UUID(uuidString: input.media.sceneId), let rendition = UUID(uuidString: input.media.renditionId),
              canonicalServer(apiConfiguration.basePath) == canonicalServer(scope.server),
              canonicalServer(scope.server) != nil, (1...4 * 1024 * 1024).contains(input.length), input.offset >= 0 else { throw OfflineDownloadError.identity }
        let builder = DefaultAPI.downloadRenditionOriginalWithRequestBuilder(sceneId: scene, renditionId: rendition, velvetAPIVersion: .v1, apiConfiguration: apiConfiguration)
        guard var parts = URLComponents(string: builder.URLString) else { throw OfflineDownloadError.invalid }
        // This bounded transport bypasses the generated request interceptor. Keep UUID path
        // components canonical, as Core's case-sensitive identifiers require.
        parts.percentEncodedPath = parts.percentEncodedPath.split(separator: "/", omittingEmptySubsequences: false).map { part in
            guard let value = part.removingPercentEncoding, UUID(uuidString: value) != nil else { return String(part) }
            return value.lowercased()
        }.joined(separator: "/")
        guard let url = parts.url else { throw OfflineDownloadError.invalid }
        var request = URLRequest(url: url); request.httpMethod = builder.method
        builder.headers.forEach { request.setValue($0.value, forHTTPHeaderField: $0.key) }
        request = try await authorize(request)
        guard request.url == url, request.httpMethod == "GET", request.httpBody == nil else { throw OfflineDownloadError.identity }
        request.setValue("bytes=\(input.offset)-\(input.offset + Int64(input.length) - 1)", forHTTPHeaderField: "Range")
        if let etag = input.etag { request.setValue(etag, forHTTPHeaderField: "If-Range") }
        let transfer = OfflineRangeTask(input: input, configuration: configuration, answerCheck: answerCheck)
        return try await transfer.start(request)
    }
    private func canonicalServer(_ value: String) -> String? {
        guard var parts = URLComponents(string: value), let scheme = parts.scheme?.lowercased(), ["http", "https"].contains(scheme),
              let host = parts.host, !host.isEmpty, parts.user == nil, parts.password == nil, parts.query == nil, parts.fragment == nil else { return nil }
        parts.scheme = scheme; parts.host = host.lowercased()
        if scheme == "https" && parts.port == 443 || scheme == "http" && parts.port == 80 { parts.port = nil }
        while parts.path.hasSuffix("/") { parts.path.removeLast() }; return parts.string
    }
}

private final class OfflineRangeTask: NSObject, URLSessionDataDelegate, @unchecked Sendable {
    private let lock = NSLock()
    private let input: OfflineDownloadRequest
    private let configuration: URLSessionConfiguration
    private var continuation: CheckedContinuation<OfflineDownloadResponse, Error>?
    private var session: URLSession?
    private var task: URLSessionDataTask?
    private var headers: HTTPURLResponse?
    private var bytes = Data()
    private var cancelled = false
    private let answerCheck: @Sendable (HTTPURLResponse) -> Bool
    init(input: OfflineDownloadRequest, configuration: URLSessionConfiguration, answerCheck: @escaping @Sendable (HTTPURLResponse) -> Bool) {
        self.input = input; self.configuration = configuration; self.answerCheck = answerCheck
    }
    func start(_ request: URLRequest) async throws -> OfflineDownloadResponse {
        try await withTaskCancellationHandler(operation: {
            try await withCheckedThrowingContinuation { continuation in
                lock.lock()
                if cancelled { lock.unlock(); continuation.resume(throwing: CancellationError()); return }
                self.continuation = continuation
                let session = URLSession(configuration: configuration, delegate: self, delegateQueue: nil)
                let task = session.dataTask(with: request); self.session = session; self.task = task
                lock.unlock(); task.resume()
            }
        }, onCancel: { self.cancel() })
    }
    private func cancel() { lock.lock(); cancelled = true; lock.unlock(); finish(.failure(CancellationError())) }
    private func finish(_ result: Result<OfflineDownloadResponse, Error>) {
        lock.lock()
        guard let continuation else { lock.unlock(); return }
        self.continuation = nil; let session = session; self.session = nil; task = nil
        lock.unlock()
        session?.invalidateAndCancel(); continuation.resume(with: result)
    }
    func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive response: URLResponse,
        completionHandler: @escaping @Sendable (URLSession.ResponseDisposition) -> Void) {
        guard let response = response as? HTTPURLResponse else { completionHandler(.cancel); finish(.failure(OfflineDownloadError.range)); return }
        // An answer the app refuses (made for another account) is refused before any of its bytes.
        guard answerCheck(response) else { completionHandler(.cancel); finish(.failure(OfflineDownloadError.accountMismatch)); return }
        if !(200...299).contains(response.statusCode) {
            completionHandler(.cancel)
            finish(.success(OfflineDownloadResponse(status: response.statusCode, contentRange: nil, contentLength: nil, etag: nil, data: Data()))); return
        }
        let length = response.value(forHTTPHeaderField: "Content-Length").flatMap(Int64.init)
        guard response.statusCode == 206 || response.statusCode == 200 && input.offset == 0 && Int64(input.length) == input.media.sizeBytes,
              response.statusCode != 206 || response.value(forHTTPHeaderField: "Content-Range") == "bytes \(input.offset)-\(input.offset + Int64(input.length) - 1)/\(input.media.sizeBytes)",
              length == nil || length == Int64(input.length) else { completionHandler(.cancel); finish(.failure(OfflineDownloadError.range)); return }
        lock.lock(); headers = response; lock.unlock(); completionHandler(.allow)
    }
    func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive data: Data) {
        lock.lock()
        guard continuation != nil else { lock.unlock(); return }
        guard data.count <= input.length - bytes.count else { lock.unlock(); finish(.failure(OfflineDownloadError.range)); return }
        bytes.append(data); lock.unlock()
    }
    func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: Error?) {
        lock.lock(); let headers = headers, bytes = bytes; lock.unlock()
        if let error { finish(.failure(error)); return }
        guard let headers else { finish(.failure(OfflineDownloadError.network)); return }
        finish(.success(OfflineDownloadResponse(status: headers.statusCode, contentRange: headers.value(forHTTPHeaderField: "Content-Range"),
            contentLength: headers.value(forHTTPHeaderField: "Content-Length").flatMap(Int64.init), etag: headers.value(forHTTPHeaderField: "ETag"), data: bytes)))
    }
    func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse, newRequest request: URLRequest,
        completionHandler: @escaping @Sendable (URLRequest?) -> Void) { completionHandler(nil) }
}
#endif
