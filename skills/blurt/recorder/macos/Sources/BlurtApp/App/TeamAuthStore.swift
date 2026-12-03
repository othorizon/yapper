import Foundation
import AppKit
import Combine
import Network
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
    var boundPort: UInt16 = 0
    var startError: Error?
    var resolved = false
    var timeoutItem: DispatchWorkItem?
    var finish: (@Sendable (Result<String, Error>) -> Void)?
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
        signingIn = true
        lastError = nil
        defer {
            activeSignInCancel = nil
            signingIn = false
        }

        let verifier = TeamPKCE.generateVerifier()
        let challenge = TeamPKCE.challenge(for: verifier)
        let state = TeamPKCE.generateVerifier()

        let (port, codeFuture, cancel) = try startLoopbackListener(expectedState: state, timeoutSeconds: Self.signInTimeoutSeconds)
        activeSignInCancel = cancel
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
        return creds
    }

    private func startLoopbackListener(expectedState: String,
                                       timeoutSeconds: TimeInterval) throws -> (UInt16, Task<String, Error>, @Sendable () -> Void) {
        let params = NWParameters.tcp
        params.requiredLocalEndpoint = NWEndpoint.hostPort(host: .ipv4(.loopback), port: .any)
        let listener = try NWListener(using: params)
        let queue = DispatchQueue(label: "dev.easyagentteam.yapper.team.oidc")

        let readySem = DispatchSemaphore(value: 0)
        let box = LoopbackStateBox()

        let task = Task<String, Error> {
            try await withCheckedThrowingContinuation { cont in
                let finish: @Sendable (Result<String, Error>) -> Void = { result in
                    box.lock.lock()
                    let already = box.resolved
                    box.resolved = true
                    let timer = box.timeoutItem
                    box.timeoutItem = nil
                    box.lock.unlock()
                    guard !already else { return }
                    timer?.cancel()
                    listener.cancel()
                    cont.resume(with: result)
                }

                let timeoutItem = DispatchWorkItem {
                    finish(.failure(TeamAuthError.signInTimedOut))
                }
                box.lock.lock()
                box.finish = finish
                box.timeoutItem = timeoutItem
                box.lock.unlock()
                queue.asyncAfter(deadline: .now() + timeoutSeconds, execute: timeoutItem)

                listener.stateUpdateHandler = { st in
                    switch st {
                    case .ready:
                        box.lock.lock()
                        box.boundPort = listener.port?.rawValue ?? 0
                        box.lock.unlock()
                        readySem.signal()
                    case .failed(let err):
                        box.lock.lock()
                        box.startError = err
                        box.lock.unlock()
                        readySem.signal()
                        finish(.failure(err))
                    default:
                        break
                    }
                }

                listener.newConnectionHandler = { conn in
                    conn.start(queue: queue)
                    conn.receive(minimumIncompleteLength: 1, maximumLength: 8192) { data, _, _, _ in
                        let reply = "HTTP/1.1 200 OK\r\nContent-Type: text/html; charset=utf-8\r\nConnection: close\r\n\r\n<html><body style=\"font-family:system-ui;padding:40px;text-align:center\"><h2>Signed in</h2><p>You can close this window and return to Yapper.</p></body></html>"
                        conn.send(content: Data(reply.utf8), completion: .contentProcessed { _ in conn.cancel() })
                        guard let data, let text = String(data: data, encoding: .utf8),
                              let firstLine = text.components(separatedBy: "\r\n").first,
                              let parsed = TeamPKCE.parseCallbackQuery(from: firstLine) else {
                            finish(.failure(NSError(domain: "BlurtTeam", code: 10, userInfo: [NSLocalizedDescriptionKey: "Invalid OIDC callback"])))
                            return
                        }
                        if parsed.state != expectedState {
                            finish(.failure(NSError(domain: "BlurtTeam", code: 11, userInfo: [NSLocalizedDescriptionKey: "OIDC state mismatch"])))
                            return
                        }
                        finish(.success(parsed.code))
                    }
                }
                listener.start(queue: queue)
            }
        }

        _ = readySem.wait(timeout: .now() + 5)
        box.lock.lock()
        let startError = box.startError
        let boundPort = box.boundPort
        box.lock.unlock()
        if let err = startError { throw err }
        guard boundPort > 0 else {
            listener.cancel()
            throw NSError(domain: "BlurtTeam", code: 12, userInfo: [NSLocalizedDescriptionKey: "Failed to bind loopback port"])
        }
        let cancel: @Sendable () -> Void = {
            box.lock.lock()
            let f = box.finish
            box.lock.unlock()
            if let f {
                f(.failure(CancellationError()))
            } else {
                listener.cancel()
            }
        }
        return (boundPort, task, cancel)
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
