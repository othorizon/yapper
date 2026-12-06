// The Mac app's secrets (the team refresh token, cloud keys, the phone remote's and remote viewer's pairing keys) live in
// owner-only files, not the login Keychain: ~/Library/Application Support/dev.easyagentteam.yapper/secrets/, the folder
// 0700, each file 0600. Why (docs/design/desktop-app.md, Secrets): the app is self-signed, so it has no Team ID, and a
// Keychain item then trusts only the exact build (cdhash) that saved it. After every update or reinstall the first
// launch asked for the login password once per item, and Deny lost the session. The trade-off, accepted 2026-12-06:
// other processes running as the same user can read these files, which the Keychain would have stopped.
//
//   • one file per Keychain item it replaces: "<service>.<account>", each part kept to [A-Za-z0-9-] with every other
//     byte written _XX (hex), so two items never share a file;
//   • written atomically (a 0600 temp file in the same folder, fsync, rename), never chmod-ed into shape afterwards;
//   • read only when it is a regular file (never through a symlink), owned by this user; a file with group or other
//     bits is set back to 0600 (it is ours) — a foreign one is ignored, as is the folder when it isn't ours;
//   • the folder is excluded from backups (the Keychain items were ThisDeviceOnly).
//
// Migration: the first read of an item with no file asks the old Keychain item once. Found: it is written to its
// file and removed from the Keychain. Missing, or denied: no secret. Either way a marker ("<name>.keychain-checked")
// records that the Keychain was asked, so it is never asked again — at most one prompt per item, on the first launch
// after the change. Writes and deletes go to files only; a delete (sign-out, a removed key) also removes a Keychain
// item left behind by a Deny.
#if os(macOS)
import CryptoKit
import Foundation
import Security

/// What the old Keychain item gave.
public enum LegacySecret: Equatable {
    case found(Data)
    /// no such item (nothing to migrate)
    case missing
    /// denied, cancelled, or any other error: no secret, and not asked again
    case refused
    /// the Keychain couldn't answer now (locked, no UI allowed): asked again next time
    case unavailable
}

/// The login Keychain as the app used it before SecretFile; a protocol so the tests can fake it.
public protocol LegacySecretSource: AnyObject {
    /// Whether the item exists, from its attributes alone — never shows UI. nil: can't tell.
    func exists(service: String, account: String) -> Bool?
    /// The item's data. May show the Keychain's password prompt.
    func read(service: String, account: String) -> LegacySecret
    /// Removes the item; true when it is gone (or never was).
    @discardableResult func delete(service: String, account: String) -> Bool
}

/// The login Keychain's generic-password items (service + account), as every Keychain user in the app stored them.
public final class KeychainLegacy: LegacySecretSource {
    public init() {}

    private func query(_ service: String, _ account: String) -> [String: Any] {
        [kSecClass as String: kSecClassGenericPassword, kSecAttrService as String: service, kSecAttrAccount as String: account]
    }

    public func exists(service: String, account: String) -> Bool? {
        var q = query(service, account)
        q[kSecReturnAttributes as String] = true
        q[kSecMatchLimit as String] = kSecMatchLimitOne
        q[kSecUseAuthenticationUI as String] = kSecUseAuthenticationUIFail
        switch SecItemCopyMatching(q as CFDictionary, nil) {
        case errSecSuccess: return true
        case errSecItemNotFound: return false
        default: return nil
        }
    }

    public func read(service: String, account: String) -> LegacySecret {
        var q = query(service, account)
        q[kSecReturnData as String] = true
        q[kSecMatchLimit as String] = kSecMatchLimitOne
        var out: AnyObject?
        switch SecItemCopyMatching(q as CFDictionary, &out) {
        case errSecSuccess:
            guard let d = out as? Data, !d.isEmpty else { return .missing }
            return .found(d)
        case errSecItemNotFound: return .missing
        case errSecInteractionNotAllowed, errSecNotAvailable, errSecNoSuchKeychain: return .unavailable
        default: return .refused
        }
    }

    @discardableResult
    public func delete(service: String, account: String) -> Bool {
        let r = SecItemDelete(query(service, account) as CFDictionary)
        return r == errSecSuccess || r == errSecItemNotFound
    }
}

public final class SecretFile {
    /// The app's store: BlurtPaths.appSupport/secrets, migrating from the login Keychain.
    public static let shared = SecretFile(dir: BlurtPaths.appSupport.appendingPathComponent("secrets", isDirectory: true),
                                          legacy: KeychainLegacy())

    public let dir: URL
    let legacy: LegacySecretSource?
    /// the owner every file and the folder must have (getuid(); tests pass another to see a foreign file refused)
    let owner: uid_t
    static let markerSuffix = ".keychain-checked"

    private let locksLock = NSLock()
    private var locks: [String: NSLock] = [:]
    private var backupExcluded = false

    public init(dir: URL, legacy: LegacySecretSource?, owner: uid_t = getuid()) {
        self.dir = dir
        self.legacy = legacy
        self.owner = owner
    }

    // MARK: the item API (what the Keychain call sites use)

    /// The item's data: its file, else (once) the old Keychain item, moved to its file. nil: none, or not readable.
    public func read(service: String, account: String) -> Data? {
        let name = Self.fileName(service: service, account: account)
        return locked(name) {
            if case .data(let d) = readFile(name), !d.isEmpty { return d }
            guard let legacy, !marked(name) else { return nil }
            switch legacy.read(service: service, account: account) {
            case .found(let d):
                // the Keychain item goes only once its file is written; a failed write keeps it for the next launch
                if writeFile(name, d) {
                    legacy.delete(service: service, account: account)
                    mark(name)
                }
                return d
            case .missing, .refused:
                mark(name)
                return nil
            case .unavailable:
                return nil
            }
        }
    }

    /// Whether the item has a value, without reading the old Keychain item's data (never a prompt).
    public func exists(service: String, account: String) -> Bool {
        let name = Self.fileName(service: service, account: account)
        return locked(name) {
            if case .data(let d) = readFile(name), !d.isEmpty { return true }
            guard let legacy, !marked(name) else { return false }
            switch legacy.exists(service: service, account: account) {
            case true?: return true
            case false?: mark(name); return false
            case nil: return false
            }
        }
    }

    /// Saves the item (empty data deletes it). A write never asks the Keychain: an old item it replaces is never read.
    @discardableResult
    public func write(_ data: Data, service: String, account: String) -> Bool {
        guard !data.isEmpty else { return delete(service: service, account: account) }
        let name = Self.fileName(service: service, account: account)
        return locked(name) {
            guard writeFile(name, data) else { return false }
            mark(name)
            return true
        }
    }

    /// Removes the item's file and any Keychain item left behind (a Deny at migration). True when the file is gone.
    @discardableResult
    public func delete(service: String, account: String) -> Bool {
        let name = Self.fileName(service: service, account: account)
        return locked(name) {
            let gone = removeFile(name)
            if let legacy, legacy.exists(service: service, account: account) != false {
                legacy.delete(service: service, account: account)
            }
            mark(name)
            return gone
        }
    }

    public func readString(service: String, account: String) -> String? {
        read(service: service, account: account).flatMap { String(data: $0, encoding: .utf8) }.flatMap { $0.isEmpty ? nil : $0 }
    }

    @discardableResult
    public func writeString(_ value: String, service: String, account: String) -> Bool {
        write(Data(value.utf8), service: service, account: account)
    }

    /// "<service>.<account>": [A-Za-z0-9-] kept, every other byte _XX, so the name is a plain file name and two items
    /// never share one. A name too long for the file system is a hash instead.
    public static func fileName(service: String, account: String) -> String {
        func part(_ s: String) -> String {
            var out = ""
            for b in s.utf8 {
                switch b {
                case UInt8(ascii: "A")...UInt8(ascii: "Z"), UInt8(ascii: "a")...UInt8(ascii: "z"),
                     UInt8(ascii: "0")...UInt8(ascii: "9"), UInt8(ascii: "-"):
                    out.append(Character(Unicode.Scalar(b)))
                default:
                    out += String(format: "_%02X", b)
                }
            }
            return out
        }
        let name = part(service) + "." + part(account)
        guard name.utf8.count > 200 else { return name }
        let digest = SHA256.hash(data: Data((service + "\u{0}" + account).utf8))
        return "h-" + digest.map { String(format: "%02x", $0) }.joined()
    }

    // MARK: files

    enum FileRead: Equatable {
        case data(Data)
        case none
        /// a symlink, not a regular file, not ours, or the folder isn't ours: ignored
        case refused
    }

    private func locked<T>(_ name: String, _ body: () -> T) -> T {
        locksLock.lock()
        let l = locks[name] ?? NSLock()
        locks[name] = l
        locksLock.unlock()
        l.lock(); defer { l.unlock() }
        return body()
    }

    private func path(_ name: String) -> String { dir.appendingPathComponent(name).path }

    /// The folder, 0700 and ours (made so when `create`). False: missing, or not one we may use.
    func secureDir(create: Bool) -> Bool {
        var dfd = open(dir.path, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
        if dfd < 0 {
            guard errno == ENOENT, create else { return false }
            try? FileManager.default.createDirectory(at: dir.deletingLastPathComponent(), withIntermediateDirectories: true)
            guard mkdir(dir.path, 0o700) == 0 || errno == EEXIST else { return false }
            dfd = open(dir.path, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
            guard dfd >= 0 else { return false }
        }
        defer { close(dfd) }
        var st = stat()
        guard fstat(dfd, &st) == 0, st.st_mode & S_IFMT == S_IFDIR, st.st_uid == owner else { return false }
        if st.st_mode & 0o077 != 0, fchmod(dfd, 0o700) != 0 { return false }
        locksLock.lock()
        let needExclude = !backupExcluded
        locksLock.unlock()
        if needExclude {
            var values = URLResourceValues()
            values.isExcludedFromBackup = true
            var u = dir
            if (try? u.setResourceValues(values)) != nil {
                locksLock.lock()
                backupExcluded = true
                locksLock.unlock()
            }
        }
        return true
    }

    func readFile(_ name: String) -> FileRead {
        var dst = stat()
        if lstat(dir.path, &dst) != 0 { return .none }
        guard secureDir(create: false) else { return .refused }
        let fd = open(path(name), O_RDONLY | O_NOFOLLOW | O_CLOEXEC | O_NONBLOCK)
        guard fd >= 0 else { return errno == ENOENT ? .none : .refused }
        defer { close(fd) }
        var st = stat()
        guard fstat(fd, &st) == 0, st.st_mode & S_IFMT == S_IFREG, st.st_uid == owner else { return .refused }
        if st.st_mode & 0o077 != 0, fchmod(fd, 0o600) != 0 { return .refused }
        var data = Data()
        var buf = [UInt8](repeating: 0, count: 4096)
        while true {
            let n = buf.withUnsafeMutableBytes { Darwin.read(fd, $0.baseAddress, $0.count) }
            if n > 0 { data.append(contentsOf: buf[0..<n]); continue }
            if n < 0 && errno == EINTR { continue }
            if n < 0 { return .refused }
            break
        }
        return .data(data)
    }

    /// A 0600 temp file beside it, written, fsync-ed, renamed over it.
    func writeFile(_ name: String, _ data: Data) -> Bool {
        guard secureDir(create: true) else { return false }
        let tmp = path(".\(name).\(getpid()).\(UInt32.random(in: 0...UInt32.max)).tmp")
        let fd = open(tmp, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, 0o600)
        guard fd >= 0 else { return false }
        let wrote = data.withUnsafeBytes { raw -> Bool in
            var off = 0
            while off < raw.count {
                let n = Darwin.write(fd, raw.baseAddress! + off, raw.count - off)
                if n > 0 { off += n } else if n < 0 && errno == EINTR { continue } else { return false }
            }
            return true
        }
        let synced = wrote && fsync(fd) == 0
        close(fd)
        guard synced, rename(tmp, path(name)) == 0 else { unlink(tmp); return false }
        let dfd = open(dir.path, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
        if dfd >= 0 { fsync(dfd); close(dfd) }
        return true
    }

    func removeFile(_ name: String) -> Bool {
        var dst = stat()
        if lstat(dir.path, &dst) != 0 { return errno == ENOENT }
        guard secureDir(create: false) else { return false }
        return unlink(path(name)) == 0 || errno == ENOENT
    }

    private func marked(_ name: String) -> Bool {
        if case .data = readFile(name + Self.markerSuffix) { return true }
        return false
    }

    private func mark(_ name: String) {
        guard !marked(name) else { return }
        _ = writeFile(name + Self.markerSuffix, Data())
    }
}
#endif
