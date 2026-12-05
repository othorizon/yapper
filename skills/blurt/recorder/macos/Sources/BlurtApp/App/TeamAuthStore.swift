import Foundation
import AppKit
import Combine
import Darwin
import Security
import BlurtCore

private final class TeamCredBox: @unchecked Sendable {
    private let lock = NSLock()
    private var value: TeamAuthStore.Credentials?

    func get() -> TeamAuthStore.Credentials? {
        lock.lock(); defer { lock.unlock() }
        return value
    }

    func set(_ next: TeamAuthStore.Credentials?) {
        lock.lock(); defer { lock.unlock() }
        value = next
    }
}

private final class LoopbackStateBox: @unchecked Sendable {
    let lock = NSLock()
    var resolved = false
    var earlyResult: Result<String, Error>?
    var continuation: CheckedContinuation<String, Error>?
    var timeoutItem: DispatchWorkItem?
    var source: DispatchSourceRead?
}

private enum TeamAuthError: LocalizedError {
    case httpStatus(Int, String)
    case signInTimedOut
    case notSignedIn

    var isAuthRejected: Bool {
        if case .httpStatus(let code, _) = self { return code == 401 || code == 403 }
        return false
    }

    var errorDescription: String? {
        switch self {
        case .httpStatus(_, let msg): return msg
        case .signInTimedOut: return T("team.login.timeout")
        case .notSignedIn: return T("team.login.sign_in_required")
        }
    }
}

/// Manages Blurt Cloud Team Edition authentication (EAT Portal OIDC PKCE loopback relay + Keychain refresh tokens).
@MainActor
public final class TeamAuthStore: ObservableObject {
    public static let shared = TeamAuthStore()
    public nonisolated static let changed = Notification.Name("dev.easyagentteam.yapper.team.auth.changed")

    public struct Credentials: Sendable {
        public let serverURL: String
        public let accessToken: String
        public let expiresAt: Date
        public let defaults: TeamModelDefaults
        public let availableModels: [TeamModelOption]
        public let userPrefix: String
    }

    @Published public private(set) var signedIn = false
    @Published public private(set) var restoring = false
    @Published public private(set) var serverURL: String
    @Published public private(set) var bootstrap: TeamBootstrap?
    @Published public private(set) var lastError: String?
    @Published public private(set) var signingIn = false

    private nonisolated static let credBox = TeamCredBox()
    private static let refreshLeadSeconds: TimeInterval = 180
    private static let minRefreshSeconds: TimeInterval = 30
    private static let maxRefreshSeconds: TimeInterval = 12 * 60
    private static let signInTimeoutSeconds: TimeInterval = 180

    private var refreshTimer: Timer?
    private var refreshTask: Task<Credentials, Error>?
    private var wakeObserver: NSObjectProtocol?
    private var activeSignInID: UUID?
    private var activeSignInCancel: (() -> Void)?

    private init() {
        let raw = (Config.shared["team"] as? [String: Any])?["server_url"] as? String
        let env = ProcessInfo.processInfo.environment["YAPPER_TEAM_SERVER_URL"]
            ?? ProcessInfo.processInfo.environment["BLURT_TEAM_SERVER_URL"]
        let bundled = Bundle.main.object(forInfoDictionaryKey: "YapperDefaultServerURL") as? String
        self.serverURL = [raw, env, bundled]
            .compactMap { $0?.trimmingCharacters(in: .whitespacesAndNewlines).trimmingCharacters(in: CharacterSet(charactersIn: "/")) }
            .first(where: { !$0.isEmpty }) ?? ""

        wakeObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.didWakeNotification, object: nil, queue: .main
        ) { [weak self] _ in
            Task { @MainActor in await self?.refreshInBackgroundIfNeeded() }
        }
        NetworkWatch.shared.onBackOnline { [weak self] in
            Task { @MainActor in await self?.refreshInBackgroundIfNeeded() }
        }
    }

    /// Only the UI test harness can run the desktop without a team account.
    public nonisolated static var requiresTeam: Bool {
        currentCredentials() != nil || ProcessInfo.processInfo.environment["BLURT_TEST_COMMANDS"] != "1"
    }

    /// Non-isolated snapshot read by CloudStore, CloudSpeech, and OSSStore.
    public nonisolated static func currentCredentials() -> Credentials? {
        credBox.get()
    }

    private func setCredentials(_ creds: Credentials?, boot: TeamBootstrap?) {
        Self.credBox.set(creds)
        self.bootstrap = boot
        self.signedIn = creds != nil && boot != nil
        if let creds {
            scheduleProactiveRefresh(expiresAt: creds.expiresAt)
        } else {
            refreshTimer?.invalidate()
            refreshTimer = nil
        }
        CloudSpeech.invalidate()
        NotificationCenter.default.post(name: Self.changed, object: nil)
    }

    private func scheduleProactiveRefresh(expiresAt: Date) {
        refreshTimer?.invalidate()
        let remaining = expiresAt.timeIntervalSinceNow - Self.refreshLeadSeconds
        let delay = max(Self.minRefreshSeconds, min(Self.maxRefreshSeconds, remaining))
        let timer = Timer(timeInterval: delay, repeats: false) { [weak self] _ in
            Task { @MainActor in
                _ = try? await self?.ensureFreshCredentials(force: true)
            }
        }
        timer.tolerance = 15
        RunLoop.main.add(timer, forMode: .common)
        refreshTimer = timer
    }

    private func refreshInBackgroundIfNeeded() async {
        if let current = Self.currentCredentials() {
            if current.expiresAt.timeIntervalSinceNow <= Self.refreshLeadSeconds {
                _ = try? await ensureFreshCredentials(force: true)
            }
        } else if !restoring, !signingIn, !serverURL.isEmpty, Key.readRefreshToken() != nil {
            await restoreSessionIfPossible()
        }
    }

    public func saveServerURL(_ raw: String) -> String {
        let clean = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            .trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        self.serverURL = clean
        var team = Config.shared["team"] as? [String: Any] ?? [:]
        team["server_url"] = clean
        _ = Config.shared.set("team", team)
        return clean
    }

    /// Restores an existing session from Keychain refresh token on launch.
    public func restoreSessionIfPossible() async {
        guard !serverURL.isEmpty, let rt = Key.readRefreshToken() else { return }
        restoring = true
        defer { restoring = false }
        do {
            try await refresh(refreshToken: rt)
        } catch let err as TeamAuthError where err.isAuthRejected {
            Key.deleteRefreshToken()
            setCredentials(nil, boot: nil)
        } catch {
            // Keep the refresh token on transient offline/server errors so network recovery can restore the session.
            if Self.currentCredentials() == nil {
                setCredentials(nil, boot: nil)
            }
        }
    }

    /// Returns a fresh access token, coalescing concurrent refresh calls (mirrors Tauri team_auth.rs).
    public func ensureFreshCredentials(force: Bool = false) async throws -> Credentials {
        if !force, let current = Self.currentCredentials(), current.expiresAt.timeIntervalSinceNow > 60 {
            return current
        }
        if let existing = refreshTask {
            return try await existing.value
        }
        guard !serverURL.isEmpty, let rt = Key.readRefreshToken() else {
            setCredentials(nil, boot: nil)
            throw TeamAuthError.notSignedIn
        }
        let task = Task<Credentials, Error> { @MainActor in
            try await self.performRefresh(refreshToken: rt)
        }
        refreshTask = task
        defer { refreshTask = nil }
        do {
            return try await task.value
        } catch let err as TeamAuthError where err.isAuthRejected {
            Key.deleteRefreshToken()
            setCredentials(nil, boot: nil)
            throw err
        }
    }

    public func refreshBootstrap() async {
        guard Self.currentCredentials() != nil else { return }
        if let boot = try? await TeamAPI.bootstrap() {
            self.bootstrap = boot
        }
    }

    public func refresh(refreshToken: String) async throws {
        _ = try await performRefresh(refreshToken: refreshToken)
    }

    private func performRefresh(refreshToken: String) async throws -> Credentials {
        guard let url = URL(string: "\(serverURL)/api/v1/auth/refresh") else {
            throw NSError(domain: "BlurtTeam", code: 1, userInfo: [NSLocalizedDescriptionKey: "Invalid server URL"])
        }
        var req = URLRequest(url: url)
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try JSONSerialization.data(withJSONObject: [
            "refresh_token": refreshToken,
            "device_name": Host.current().localizedName ?? "Mac",
        ])
        let (data, resp) = try await URLSession.shared.data(for: req)
        let status = (resp as? HTTPURLResponse)?.statusCode ?? 0
        guard (200...299).contains(status),
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let tokens = obj["tokens"] as? [String: Any] else {
            let msg = (try? JSONSerialization.jsonObject(with: data) as? [String: Any])?["error"] as? String ?? "Session refresh failed"
            throw TeamAuthError.httpStatus(status, msg)
        }
        return try await applyTokensAndBootstrap(serverURL: serverURL, tokens: tokens)
    }

    /// Cancels an in-progress browser OIDC sign-in so closing the browser never locks the login UI.
    public func cancelSignIn() {
        activeSignInID = nil
        activeSignInCancel?()
        activeSignInCancel = nil
        signingIn = false
    }

    /// Runs EAT Portal confidential OIDC flow via system browser + localhost loopback PKCE handoff.
    public func signInWithOIDC(serverURL rawURL: String) async throws {
        let clean = saveServerURL(rawURL)
        guard !clean.isEmpty else {
            throw NSError(domain: "BlurtTeam", code: 1, userInfo: [NSLocalizedDescriptionKey: "Missing server URL"])
        }
        cancelSignIn()
        let signInID = UUID()
        activeSignInID = signInID
        signingIn = true
        lastError = nil
        defer {
            if activeSignInID == signInID {
                activeSignInID = nil
                activeSignInCancel = nil
                signingIn = false
            }
        }

        let verifier = TeamPKCE.generateVerifier()
        let challenge = TeamPKCE.challenge(for: verifier)
        let state = TeamPKCE.generateVerifier()

        let (port, codeFuture, cancel) = try Self.startLoopbackListener(expectedState: state, timeoutSeconds: Self.signInTimeoutSeconds)
        activeSignInCancel = cancel
        defer { cancel() }
        var comps = URLComponents(string: "\(clean)/auth/login")
        comps?.queryItems = [
            URLQueryItem(name: "desktop_callback", value: "http://127.0.0.1:\(port)/callback"),
            URLQueryItem(name: "desktop_challenge", value: challenge),
            URLQueryItem(name: "desktop_state", value: state),
        ]
        guard let loginURL = comps?.url else {
            cancel()
            throw NSError(domain: "BlurtTeam", code: 3, userInfo: [NSLocalizedDescriptionKey: "Invalid login URL"])
        }
        NSWorkspace.shared.open(loginURL)

        let code: String
        do {
            code = try await codeFuture.value
        } catch is CancellationError {
            return
        } catch {
            lastError = error.localizedDescription
            throw error
        }
        guard let exURL = URL(string: "\(clean)/api/v1/auth/desktop/exchange") else {
            throw NSError(domain: "BlurtTeam", code: 4, userInfo: [NSLocalizedDescriptionKey: "Invalid exchange URL"])
        }
        var req = URLRequest(url: exURL)
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try JSONSerialization.data(withJSONObject: [
            "code": code,
            "code_verifier": verifier,
            "device_name": Host.current().localizedName ?? "Mac",
        ])
        let (data, resp) = try await URLSession.shared.data(for: req)
        let status = (resp as? HTTPURLResponse)?.statusCode ?? 0
        guard (200...299).contains(status),
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let tokens = obj["tokens"] as? [String: Any] else {
            let msg = (try? JSONSerialization.jsonObject(with: data) as? [String: Any])?["error"] as? String ?? "Sign in failed"
            lastError = msg
            throw TeamAuthError.httpStatus(status, msg)
        }
        _ = try await applyTokensAndBootstrap(serverURL: clean, tokens: tokens)
    }

    public func signInDev(serverURL rawURL: String, email: String, displayName: String = "") async throws {
        let clean = saveServerURL(rawURL)
        guard let url = URL(string: "\(clean)/api/v1/auth/dev-login") else {
            throw NSError(domain: "BlurtTeam", code: 1, userInfo: [NSLocalizedDescriptionKey: "Invalid server URL"])
        }
        signingIn = true
        lastError = nil
        defer { signingIn = false }

        var req = URLRequest(url: url)
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try JSONSerialization.data(withJSONObject: [
            "email": email,
            "display_name": displayName,
            "device_name": Host.current().localizedName ?? "Mac",
        ])
        let (data, resp) = try await URLSession.shared.data(for: req)
        let status = (resp as? HTTPURLResponse)?.statusCode ?? 0
        guard (200...299).contains(status),
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let tokens = obj["tokens"] as? [String: Any] else {
            let msg = (try? JSONSerialization.jsonObject(with: data) as? [String: Any])?["error"] as? String ?? "Sign in failed"
            lastError = msg
            throw TeamAuthError.httpStatus(status, msg)
        }
        _ = try await applyTokensAndBootstrap(serverURL: clean, tokens: tokens)
    }

    public func signOut() async {
        cancelSignIn()
        refreshTimer?.invalidate()
        refreshTimer = nil
        if let rt = Key.readRefreshToken(), let url = URL(string: "\(serverURL)/api/v1/auth/logout") {
            var req = URLRequest(url: url)
            req.httpMethod = "POST"
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
            req.httpBody = try? JSONSerialization.data(withJSONObject: ["refresh_token": rt])
            _ = try? await URLSession.shared.data(for: req)
        }
        Key.deleteRefreshToken()
        setCredentials(nil, boot: nil)
    }

    private static func parseExpiresAt(_ tokens: [String: Any]) -> Date {
        if let raw = tokens["expires_at"] as? String, !raw.isEmpty {
            let frac = ISO8601DateFormatter()
            frac.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
            if let d = frac.date(from: raw) { return d }
            let plain = ISO8601DateFormatter()
            plain.formatOptions = [.withInternetDateTime]
            if let d = plain.date(from: raw) { return d }
        }
        if let seconds = tokens["expires_in"] as? Double, seconds > 0 {
            return Date().addingTimeInterval(seconds)
        }
        if let seconds = tokens["expires_in"] as? Int, seconds > 0 {
            return Date().addingTimeInterval(TimeInterval(seconds))
        }
        return Date().addingTimeInterval(15 * 60)
    }

    private func applyTokensAndBootstrap(serverURL: String, tokens: [String: Any]) async throws -> Credentials {
        guard let access = tokens["access_token"] as? String, !access.isEmpty else {
            throw NSError(domain: "BlurtTeam", code: 7, userInfo: [NSLocalizedDescriptionKey: "Missing access token"])
        }
        if let rt = tokens["refresh_token"] as? String, !rt.isEmpty {
            Key.writeRefreshToken(rt)
        }
        guard let url = URL(string: "\(serverURL)/api/v1/bootstrap") else {
            throw NSError(domain: "BlurtTeam", code: 8, userInfo: [NSLocalizedDescriptionKey: "Invalid bootstrap URL"])
        }
        var req = URLRequest(url: url)
        req.setValue("Bearer \(access)", forHTTPHeaderField: "Authorization")
        let (data, resp) = try await URLSession.shared.data(for: req)
        let status = (resp as? HTTPURLResponse)?.statusCode ?? 0
        guard (200...299).contains(status) else {
            let msg = (try? JSONSerialization.jsonObject(with: data) as? [String: Any])?["error"] as? String ?? "Bootstrap failed"
            throw TeamAuthError.httpStatus(status, msg)
        }
        let boot = try JSONDecoder().decode(TeamBootstrap.self, from: data)
        let creds = Credentials(
            serverURL: serverURL,
            accessToken: access,
            expiresAt: Self.parseExpiresAt(tokens),
            defaults: boot.models.defaults,
            availableModels: boot.models.available,
            userPrefix: boot.storage.userPrefix
        )
        setCredentials(creds, boot: boot)
        OSSStore.shared.scheduleSync(delay: 2)
        Task { @MainActor in
            await TeamMemoryStore.shared.refreshPrefs()
            await TeamMemoryStore.shared.syncVocab()
        }
        return creds
    }

    internal static func startLoopbackListener(expectedState: String,
                                               timeoutSeconds: TimeInterval) throws -> (UInt16, Task<String, Error>, @Sendable () -> Void) {
        let fd = Darwin.socket(AF_INET, SOCK_STREAM, 0)
        guard fd >= 0 else {
            let reason = String(cString: strerror(errno))
            throw NSError(domain: "BlurtTeam", code: 12, userInfo: [NSLocalizedDescriptionKey: "Failed to bind loopback port (\(reason))"])
        }

        var one: Int32 = 1
        _ = Darwin.setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &one, socklen_t(MemoryLayout<Int32>.size))
        _ = Darwin.setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &one, socklen_t(MemoryLayout<Int32>.size))

        var addr = sockaddr_in()
        addr.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
        addr.sin_family = sa_family_t(AF_INET)
        addr.sin_port = 0
        addr.sin_addr.s_addr = inet_addr("127.0.0.1")

        let bindOK = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                Darwin.bind(fd, $0, socklen_t(MemoryLayout<sockaddr_in>.size))
            }
        }
        guard bindOK == 0 else {
            let reason = String(cString: strerror(errno))
            Darwin.close(fd)
            throw NSError(domain: "BlurtTeam", code: 12, userInfo: [NSLocalizedDescriptionKey: "Failed to bind loopback port (\(reason))"])
        }

        var boundAddr = sockaddr_in()
        var addrLen = socklen_t(MemoryLayout<sockaddr_in>.size)
        let nameOK = withUnsafeMutablePointer(to: &boundAddr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                Darwin.getsockname(fd, $0, &addrLen)
            }
        }
        let boundPort = UInt16(bigEndian: boundAddr.sin_port)
        guard nameOK == 0, boundPort > 0 else {
            let reason = String(cString: strerror(errno))
            Darwin.close(fd)
            throw NSError(domain: "BlurtTeam", code: 12, userInfo: [NSLocalizedDescriptionKey: "Failed to bind loopback port (\(reason))"])
        }

        guard Darwin.listen(fd, 8) == 0 else {
            let reason = String(cString: strerror(errno))
            Darwin.close(fd)
            throw NSError(domain: "BlurtTeam", code: 12, userInfo: [NSLocalizedDescriptionKey: "Failed to bind loopback port (\(reason))"])
        }

        let listenFlags = Darwin.fcntl(fd, F_GETFL, 0)
        if listenFlags >= 0 {
            _ = Darwin.fcntl(fd, F_SETFL, listenFlags | O_NONBLOCK)
        }

        let queue = DispatchQueue(label: "dev.easyagentteam.yapper.team.oidc")
        let source = DispatchSource.makeReadSource(fileDescriptor: fd, queue: queue)
        let box = LoopbackStateBox()
        box.source = source

        let finish: @Sendable (Result<String, Error>) -> Void = { result in
            box.lock.lock()
            let already = box.resolved
            if !already {
                box.resolved = true
            }
            let cont = box.continuation
            box.continuation = nil
            if !already && cont == nil {
                box.earlyResult = result
            }
            let timer = box.timeoutItem
            box.timeoutItem = nil
            let src = box.source
            box.source = nil
            box.lock.unlock()

            guard !already else { return }
            timer?.cancel()
            src?.cancel()
            cont?.resume(with: result)
        }

        let timeoutItem = DispatchWorkItem {
            finish(.failure(TeamAuthError.signInTimedOut))
        }
        box.lock.lock()
        box.timeoutItem = timeoutItem
        box.lock.unlock()
        queue.asyncAfter(deadline: .now() + timeoutSeconds, execute: timeoutItem)

        source.setEventHandler {
            while true {
                let clientFD = Darwin.accept(fd, nil, nil)
                if clientFD < 0 {
                    if errno == EINTR { continue }
                    break
                }
                DispatchQueue.global(qos: .userInitiated).async {
                    Self.handleLoopbackClient(
                        clientFD: clientFD,
                        expectedState: expectedState,
                        finish: finish
                    )
                }
            }
        }
        source.setCancelHandler {
            Darwin.close(fd)
        }
        source.resume()

        let task = Task<String, Error> {
            try await withCheckedThrowingContinuation { cont in
                box.lock.lock()
                if let early = box.earlyResult {
                    box.earlyResult = nil
                    box.lock.unlock()
                    cont.resume(with: early)
                } else {
                    box.continuation = cont
                    box.lock.unlock()
                }
            }
        }

        let cancel: @Sendable () -> Void = {
            finish(.failure(CancellationError()))
        }
        return (boundPort, task, cancel)
    }

    private nonisolated static func handleLoopbackClient(clientFD: Int32,
                                                         expectedState: String,
                                                         finish: @escaping @Sendable (Result<String, Error>) -> Void) {
        defer { Darwin.close(clientFD) }
        let flags = Darwin.fcntl(clientFD, F_GETFL, 0)
        if flags >= 0, (flags & O_NONBLOCK) != 0 {
            _ = Darwin.fcntl(clientFD, F_SETFL, flags & ~O_NONBLOCK)
        }
        var one: Int32 = 1
        _ = Darwin.setsockopt(clientFD, SOL_SOCKET, SO_NOSIGPIPE, &one, socklen_t(MemoryLayout<Int32>.size))
        var tv = timeval(tv_sec: 5, tv_usec: 0)
        _ = Darwin.setsockopt(clientFD, SOL_SOCKET, SO_RCVTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))
        _ = Darwin.setsockopt(clientFD, SOL_SOCKET, SO_SNDTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))

        var buf = Data()
        var chunk = [UInt8](repeating: 0, count: 4096)
        let crlf = Data([0x0D, 0x0A])
        while buf.count < 8192 {
            let n = Darwin.recv(clientFD, &chunk, chunk.count, 0)
            if n > 0 {
                buf.append(contentsOf: chunk[0..<n])
                if buf.range(of: crlf) != nil { break }
            } else if n < 0 && errno == EINTR {
                continue
            } else {
                break
            }
        }

        guard !buf.isEmpty,
              let text = String(data: buf, encoding: .utf8),
              let firstLine = text.components(separatedBy: "\r\n").first else {
            return
        }
        let parts = firstLine.split(separator: " ")
        guard parts.count >= 2 else { return }
        let target = String(parts[1])
        let path = target.split(separator: "?", maxSplits: 1).first.map(String.init) ?? target
        guard path == "/callback" else {
            sendAll(fd: clientFD, text: "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
            return
        }

        guard let parsed = TeamPKCE.parseCallbackQuery(from: firstLine) else {
            sendAll(fd: clientFD, text: "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
            finish(.failure(NSError(domain: "BlurtTeam", code: 10, userInfo: [NSLocalizedDescriptionKey: "Invalid OIDC callback"])))
            return
        }
        if parsed.state != expectedState {
            sendAll(fd: clientFD, text: "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
            finish(.failure(NSError(domain: "BlurtTeam", code: 11, userInfo: [NSLocalizedDescriptionKey: "OIDC state mismatch"])))
            return
        }

        let body = "<html><body style=\"font-family:system-ui;padding:40px;text-align:center\"><h2>Signed in</h2><p>You can close this window and return to Yapper.</p></body></html>"
        let reply = "HTTP/1.1 200 OK\r\nContent-Type: text/html; charset=utf-8\r\nContent-Length: \(body.utf8.count)\r\nConnection: close\r\n\r\n\(body)"
        sendAll(fd: clientFD, text: reply)
        finish(.success(parsed.code))
    }

    private nonisolated static func sendAll(fd: Int32, text: String) {
        let bytes = Array(text.utf8)
        var offset = 0
        while offset < bytes.count {
            let n = bytes.withUnsafeBytes { raw -> Int in
                guard let base = raw.baseAddress else { return -1 }
                return Darwin.send(fd, base.advanced(by: offset), bytes.count - offset, 0)
            }
            if n > 0 {
                offset += n
            } else if n < 0 && errno == EINTR {
                continue
            } else {
                break
            }
        }
    }

    // MARK: Keychain

    enum Key {
        private static let service = "Yapper Team Auth"
        private static let account = "refresh_token"
        private static var testBuild: Bool { ProcessInfo.processInfo.environment["BLURT_TEST_COMMANDS"] == "1" }
        private static var testToken: String?

        private static var query: [String: Any] {
            [kSecClass as String: kSecClassGenericPassword,
             kSecAttrService as String: service,
             kSecAttrAccount as String: account]
        }

        static func readRefreshToken() -> String? {
            if testBuild { return testToken }
            var q = query
            q[kSecReturnData as String] = true
            q[kSecMatchLimit as String] = kSecMatchLimitOne
            var out: AnyObject?
            guard SecItemCopyMatching(q as CFDictionary, &out) == errSecSuccess,
                  let data = out as? Data,
                  let s = String(data: data, encoding: .utf8), !s.isEmpty else { return nil }
            return s
        }

        @discardableResult
        static func writeRefreshToken(_ token: String) -> Bool {
            if testBuild { testToken = token; return true }
            let update = SecItemUpdate(query as CFDictionary, [kSecValueData as String: Data(token.utf8)] as CFDictionary)
            if update == errSecSuccess { return true }
            var q = query
            q[kSecValueData as String] = Data(token.utf8)
            q[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
            return SecItemAdd(q as CFDictionary, nil) == errSecSuccess
        }

        static func deleteRefreshToken() {
            if testBuild { testToken = nil; return }
            _ = SecItemDelete(query as CFDictionary)
        }
    }
}
