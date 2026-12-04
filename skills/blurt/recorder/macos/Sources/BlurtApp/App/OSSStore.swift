// Cloud object storage on macOS (Settings → Storage → Cloud Storage; backed by skills/blurt/scripts/oss_sync.py):
// non-secret settings live in ~/.blurt/config.json under `storage.oss`, while AccessKey ID and AccessKey Secret live
// only in the login Keychain ("Blurt Cloud Storage") and are passed over stdin to oss_sync.py / handoff.py.
import Foundation
import Combine
import Security
import BlurtCore

@MainActor
final class OSSStore: ObservableObject {
    static let shared = OSSStore()
    static let changed = Notification.Name("dev.easyagentteam.yapper.oss.changed")

    @Published private(set) var config: CloudStorageConfig
    @Published private(set) var hasCredentials: Bool
    @Published private(set) var hasArchives = false
    @Published private(set) var syncing = false
    @Published private(set) var syncedFiles = 0
    @Published private(set) var syncedBytes: Int64 = 0
    @Published private(set) var lastSync: String?
    @Published private(set) var lastError: String?

    private(set) var transfers = ScriptCancellation()
    private var cleaning = false
    private var debounceWork: DispatchWorkItem?
    private var periodicTimer: Timer?
    private var cleanupTimer: Timer?
    private var observers: [NSObjectProtocol] = []
    private var started = false

    private init() {
        let raw = Config.shared["storage.oss"] as? [String: Any]
        // Until status has read the ledger, avoid a local-only claim for an existing installation.
        self.hasArchives = FileManager.default.fileExists(atPath: BlurtPaths.home.appendingPathComponent("oss-state.json").path)
        let settings = CloudStorageConfig(json: raw)
        self.config = settings
        self.hasCredentials = settings.isConfigured && Key.hasPair(slot: settings.credentialSlot)
    }

    var isActive: Bool {
        if TeamAuthStore.currentCredentials() != nil { return true }
        return config.enabled && config.isConfigured && hasCredentials
    }

    /// Start background periodic sync and daily cleanup timers (called once at launch).
    func startScheduling() {
        guard !started else { return }
        started = true
        refreshStatus()
        if isActive {
            scheduleSync(delay: 5)
            runCleanup()
        }
        for name in [Notification.Name.blurtCardsChanged, Notification.Name.blurtScreenTextChanged] {
            observers.append(NotificationCenter.default.addObserver(forName: name, object: nil, queue: .main) { [weak self] _ in
                Task { @MainActor in self?.scheduleSync() }
            })
        }
        periodicTimer = Timer.scheduledTimer(withTimeInterval: 5 * 60, repeats: true) { [weak self] _ in
            Task { @MainActor in
                guard let self, self.isActive, !self.syncing else { return }
                self.syncNow(full: false)
            }
        }
        cleanupTimer = Timer.scheduledTimer(withTimeInterval: 24 * 3600, repeats: true) { [weak self] _ in
            Task { @MainActor in
                guard let self, self.isActive else { return }
                self.runCleanup()
            }
        }
    }

    /// Save config (and optional updated credentials). Triggers an incremental sync if enabled.
    func save(config draft: CloudStorageConfig, accessKeyID: String?, accessKeySecret: String?) -> Bool {
        guard draft.commit(replacing: config.credentialSlot, accessKeyID: accessKeyID ?? "",
                           accessKeySecret: accessKeySecret ?? "", read: Key.pair, write: Key.writePair,
                           remove: Key.remove, persist: persist) else { return false }
        hasCredentials = true
        startConfiguredTransfers()
        return true
    }

    private func persist(_ next: CloudStorageConfig) -> Bool {
        guard Config.shared.set("storage.oss", next.json) else {
            lastError = T("main.error.oss_save_failed")
            return false
        }
        if next.revision != config.revision {
            transfers.cancel()
            transfers = ScriptCancellation()
            debounceWork?.cancel()
            syncing = false
            cleaning = false
            syncedFiles = 0
            syncedBytes = 0
            lastSync = nil
            lastError = nil
        }
        config = next
        NotificationCenter.default.post(name: Self.changed, object: nil)
        return true
    }

    private func startConfiguredTransfers() {
        refreshStatus()
        if isActive { syncNow() }
    }

    func setEnabled(_ enabled: Bool) {
        var next = config
        next.enabled = enabled && next.isConfigured && hasCredentials
        next.revision = UUID().uuidString
        if persist(next) { startConfiguredTransfers() }
    }

    func setLinkTTL(_ minutes: Int) {
        var next = config
        next.linkTTLMinutes = CloudStorageConfig.clampTTL(minutes)
        _ = persist(next)
    }

    func setCleanupDays(_ days: Int) {
        var next = config
        next.cleanupDays = max(0, days)
        next.revision = UUID().uuidString
        if persist(next) {
            startConfiguredTransfers()
            if isActive && next.cleanupDays > 0 { runCleanup() }
        }
    }

    func setArchiveOriginalVideo(_ enabled: Bool) {
        var next = config
        next.archiveOriginalVideo = enabled
        next.revision = UUID().uuidString
        if persist(next) { startConfiguredTransfers() }
    }

    func removeConfiguration() -> Bool {
        let slot = config.credentialSlot
        // Keep the slot available for a retry if Keychain is locked.
        var paused = config
        paused.enabled = false
        paused.revision = UUID().uuidString
        guard persist(paused), Key.remove(slot: slot) else { return false }
        hasCredentials = false
        var empty = CloudStorageConfig()
        empty.revision = UUID().uuidString
        return persist(empty)
    }

    /// Debounced trigger when local files change (stores, dictation, screen text, cards).
    func scheduleSync(delay: TimeInterval = 8) {
        guard isActive else { return }
        debounceWork?.cancel()
        let item = DispatchWorkItem { [weak self] in
            Task { @MainActor in self?.syncNow(full: false) }
        }
        debounceWork = item
        DispatchQueue.main.asyncAfter(deadline: .now() + delay, execute: item)
    }

    /// Run `oss_sync.py status` to refresh counts and last sync timestamp.
    func refreshStatus() {
        guard Scripts.has("oss_sync.py") else { return }
        let current = transfers
        Scripts.call("oss_sync.py", ["status"], timeout: 15) { [weak self] r in
            guard let self, self.transfers === current, case .success(let o) = r else { return }
            self.hasArchives = o["has_archives"] as? Bool ?? false
            guard self.isActive || self.config.isConfigured else { return }
            self.syncedFiles = o["synced_files"] as? Int ?? 0
            if let n = o["synced_bytes"] as? NSNumber { self.syncedBytes = n.int64Value }
            self.lastSync = o["last_sync"] as? String
            self.lastError = (o["last_error"] as? String).map { Scripts.Failure(code: $0, message: "").localized }
        }
    }

    /// Run `oss_sync.py sync` with credentials piped over stdin.
    func syncNow(full: Bool = false, done: ((Result<[String: Any], Scripts.Failure>) -> Void)? = nil) {
        guard isActive, Scripts.has("oss_sync.py") else {
            done?(.failure(.init(code: "oss_no_credentials", message: "Cloud storage is not configured")))
            return
        }
        guard !syncing else { return }
        if let team = TeamAuthStore.currentCredentials() {
            guard let stdin = try? JSONSerialization.data(withJSONObject: [
                "server_url": team.serverURL,
                "access_token": team.accessToken,
                "user_prefix": team.userPrefix,
            ]) else { return }
            syncing = true
            lastError = nil
            var args = ["sync", "--team-stdin"]
            if full { args.append("--full") }
            let current = transfers
            Scripts.call("oss_sync.py", args, stdin: stdin, timeout: 120, cancellation: current, idleTimeout: true) { [weak self] r in
                guard let self, self.transfers === current else { return }
                self.syncing = false
                switch r {
                case .success(let o):
                    self.hasArchives = self.hasArchives || (o["synced_files"] as? Int ?? 0) > 0
                    self.syncedFiles = o["synced_files"] as? Int ?? self.syncedFiles
                    self.lastSync = o["synced_at"] as? String ?? self.lastSync
                    self.lastError = nil
                    self.refreshStatus()
                    if (o["uploaded"] as? Int ?? 0) > 0 {
                        TeamSyncStore.shared.backfillArchivedVideoMetadata()
                    }
                case .failure(let f):
                    NSLog("blurt team cloud sync: %@", f.message)
                    AppLogFile.error("oss-sync", "team sync [\(f.code)]: \(f.message)")
                    self.lastError = f.localized
                }
                done?(r)
            }
            return
        }
        guard let stdin = Self.credentialsStdinData() else {
            lastError = T("main.error.oss_no_credentials")
            done?(.failure(.init(code: "oss_no_credentials", message: "Missing credentials")))
            return
        }
        syncing = true
        lastError = nil
        var args = ["sync", "--stdin"]
        if full { args.append("--full") }
        let current = transfers
        Scripts.call("oss_sync.py", args, stdin: stdin, timeout: 120, cancellation: current, idleTimeout: true) { [weak self] r in
            guard let self, self.transfers === current else { return }
            self.syncing = false
            switch r {
            case .success(let o):
                self.hasArchives = self.hasArchives || (o["synced_files"] as? Int ?? 0) > 0
                self.syncedFiles = o["synced_files"] as? Int ?? self.syncedFiles
                self.lastSync = o["synced_at"] as? String ?? self.lastSync
                self.lastError = nil
                self.refreshStatus()
            case .failure(let f):
                NSLog("blurt cloud sync: %@", f.message)
                AppLogFile.error("oss-sync", "sync [\(f.code)]: \(f.message)")
                self.lastError = f.localized
            }
            done?(r)
        }
    }

    /// Run `oss_sync.py cleanup --trash` (only removes confirmed-synced local files older than cleanupDays).
    func runCleanup() {
        guard isActive, config.cleanupDays > 0, Scripts.has("oss_sync.py") else { return }
        guard !cleaning else { return }
        if let team = TeamAuthStore.currentCredentials() {
            guard let stdin = try? JSONSerialization.data(withJSONObject: [
                "server_url": team.serverURL,
                "access_token": team.accessToken,
                "user_prefix": team.userPrefix,
            ]) else { return }
            cleaning = true
            let current = transfers
            Scripts.call("oss_sync.py", ["cleanup", "--trash", "--team-stdin"], stdin: stdin, timeout: 120,
                         cancellation: current, idleTimeout: true) { [weak self] result in
                guard let self, self.transfers === current else { return }
                self.cleaning = false
                switch result {
                case .success: self.refreshStatus()
                case .failure(let error):
                    NSLog("blurt team cloud cleanup: %@", error.message)
                    AppLogFile.error("oss-sync", "team cleanup [\(error.code)]: \(error.message)")
                    self.lastError = error.localized
                }
            }
            return
        }
        guard let stdin = Self.credentialsStdinData() else { return }
        cleaning = true
        let current = transfers
        Scripts.call("oss_sync.py", ["cleanup", "--trash", "--stdin"], stdin: stdin, timeout: 120,
                     cancellation: current, idleTimeout: true) { [weak self] result in
            guard let self, self.transfers === current else { return }
            self.cleaning = false
            switch result {
            case .success: self.refreshStatus()
            case .failure(let error):
                NSLog("blurt cloud cleanup: %@", error.message)
                AppLogFile.error("oss-sync", "cleanup [\(error.code)]: \(error.message)")
                self.lastError = error.localized
            }
        }
    }

    /// Test connection with unsaved form values (or saved credentials when blank).
    func testConnection(
        config draft: CloudStorageConfig,
        accessKeyID: String,
        accessKeySecret: String,
        done: @escaping (Result<(ms: Int, removed: Bool), Scripts.Failure>) -> Void
    ) {
        let ak = accessKeyID.trimmingCharacters(in: .whitespacesAndNewlines)
        let sk = accessKeySecret.trimmingCharacters(in: .whitespacesAndNewlines)
        let saved = Key.pair(slot: config.credentialSlot) ?? [:]
        let effectiveAK = ak.isEmpty ? saved["access_key_id"] ?? "" : ak
        let effectiveSK = sk.isEmpty ? saved["access_key_secret"] ?? "" : sk
        guard !effectiveAK.isEmpty, !effectiveSK.isEmpty else {
            done(.failure(.init(code: "oss_no_credentials", message: "Missing credentials")))
            return
        }
        var payload = draft.json
        payload["access_key_id"] = effectiveAK
        payload["access_key_secret"] = effectiveSK
        guard let body = try? JSONSerialization.data(withJSONObject: ["oss": payload]) else {
            done(.failure(.init(code: "bad_args", message: "Invalid JSON")))
            return
        }
        Scripts.call("oss_sync.py", ["test", "--stdin"], stdin: body, timeout: 30) { r in
            switch r {
            case .success(let o): done(.success((o["ms"] as? Int ?? 0, o["probe_removed"] as? Bool ?? true)))
            case .failure(let f): done(.failure(f))
            }
        }
    }

    /// Non-isolated helper used by `Scripts.handoff` to check whether OSS handoff is active and grab stdin JSON.
    nonisolated static func handoffCredentialsStdin() -> Data? {
        let cfg = CloudStorageConfig(json: Config.shared["storage.oss"] as? [String: Any])
        guard cfg.enabled, cfg.isConfigured else { return nil }
        return credentialsStdinData()
    }

    nonisolated static func isEnabledInConfig() -> Bool {
        let cfg = CloudStorageConfig(json: Config.shared["storage.oss"] as? [String: Any])
        return cfg.enabled && cfg.isConfigured
    }

    nonisolated static func credentialsStdinData() -> Data? {
        let cfg = CloudStorageConfig(json: Config.shared["storage.oss"] as? [String: Any])
        guard var pair = Key.pair(slot: cfg.credentialSlot) else { return nil }
        pair["expected_revision"] = cfg.revision
        return try? JSONSerialization.data(withJSONObject: pair)
    }

    // MARK: Keychain

    enum Key {
        static let service = "Yapper Cloud Storage"
        static var testBuild: Bool { ProcessInfo.processInfo.environment["BLURT_TEST_COMMANDS"] == "1" }
        private static var testKeys: [String: String] = [:]
        private static let testLock = NSLock()

        private static func query(_ account: String) -> [String: Any] {
            [kSecClass as String: kSecClassGenericPassword,
             kSecAttrService as String: service,
             kSecAttrAccount as String: account]
        }

        static func writePair(slot: String, pair: [String: String]) -> Bool {
            guard let data = try? JSONEncoder().encode(pair) else { return false }
            return write(slot, String(decoding: data, as: UTF8.self))
        }

        static func hasPair(slot: String) -> Bool {
            if testBuild { return pair(slot: slot) != nil }
            if slot.isEmpty { return credentialExists(query("access_key_id")) && credentialExists(query("access_key_secret")) }
            return credentialExists(query(slot))
        }

        static func pair(slot: String) -> [String: String]? {
            if slot.isEmpty {
                guard let id = read("access_key_id"), let secret = read("access_key_secret") else { return nil }
                return ["access_key_id": id, "access_key_secret": secret]
            }
            guard let value = read(slot), let pair = try? JSONDecoder().decode([String: String].self, from: Data(value.utf8)),
                  pair["access_key_id"]?.isEmpty == false, pair["access_key_secret"]?.isEmpty == false else { return nil }
            return pair
        }

        static func read(_ account: String) -> String? {
            if testBuild {
                testLock.lock(); defer { testLock.unlock() }
                if let v = testKeys[account] { return v.isEmpty ? nil : v }
                guard ["access_key_id", "access_key_secret"].contains(account) else { return nil }
                let envKey = account == "access_key_id" ? "BLURT_OSS_ACCESS_KEY_ID" : "BLURT_OSS_ACCESS_KEY_SECRET"
                return ProcessInfo.processInfo.environment[envKey].flatMap { $0.isEmpty ? nil : $0 }
            }
            var q = query(account)
            q[kSecReturnData as String] = true
            q[kSecMatchLimit as String] = kSecMatchLimitOne
            var out: AnyObject?
            guard SecItemCopyMatching(q as CFDictionary, &out) == errSecSuccess,
                  let d = out as? Data,
                  let s = String(data: d, encoding: .utf8),
                  !s.isEmpty else { return nil }
            return s
        }

        @discardableResult
        static func write(_ account: String, _ value: String) -> Bool {
            let v = value.trimmingCharacters(in: .whitespacesAndNewlines)
            if testBuild {
                testLock.lock(); testKeys[account] = v; testLock.unlock()
                return true
            }
            guard !v.isEmpty else {
                let r = SecItemDelete(query(account) as CFDictionary)
                return r == errSecSuccess || r == errSecItemNotFound
            }
            let update = SecItemUpdate(query(account) as CFDictionary, [kSecValueData as String: Data(v.utf8)] as CFDictionary)
            guard update == errSecItemNotFound else { return update == errSecSuccess }
            var q = query(account)
            q[kSecValueData as String] = Data(v.utf8)
            q[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
            q[kSecAttrLabel as String] = "Yapper Cloud Storage (\(account))"
            return SecItemAdd(q as CFDictionary, nil) == errSecSuccess
        }

        static func remove(slot: String) -> Bool {
            if !slot.isEmpty { return write(slot, "") }
            return write("access_key_id", "") && write("access_key_secret", "")
        }
    }
}
