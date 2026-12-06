// SecretFile: owner-only files for the app's secrets, and the one-time move out of the login Keychain
// (docs/design/desktop-app.md, Secrets). The Keychain is faked; nothing here touches the real one.
#if os(macOS)
import XCTest
@testable import BlurtCore

private final class FakeKeychain: LegacySecretSource {
    var items: [String: Data] = [:]
    /// what read() answers instead of the item (a Deny, a locked Keychain)
    var readAnswer: LegacySecret?
    var reads: [String] = []
    var deletes: [String] = []

    private func key(_ s: String, _ a: String) -> String { s + "/" + a }
    func exists(service: String, account: String) -> Bool? { items[key(service, account)] != nil }
    func read(service: String, account: String) -> LegacySecret {
        reads.append(key(service, account))
        if let a = readAnswer { return a }
        return items[key(service, account)].map { .found($0) } ?? .missing
    }
    func delete(service: String, account: String) -> Bool {
        deletes.append(key(service, account))
        items[key(service, account)] = nil
        return true
    }
}

final class SecretFileTests: XCTestCase {
    private var root: URL!
    private var dir: URL { root.appendingPathComponent("secrets") }

    override func setUp() {
        root = FileManager.default.temporaryDirectory.appendingPathComponent("secretfile-\(UUID().uuidString)")
        try? FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
    }

    override func tearDown() { try? FileManager.default.removeItem(at: root) }

    private func mode(_ path: String) -> mode_t {
        var st = stat()
        XCTAssertEqual(lstat(path, &st), 0, path)
        return st.st_mode & 0o777
    }

    private func path(_ s: String, _ a: String) -> String {
        dir.appendingPathComponent(SecretFile.fileName(service: s, account: a)).path
    }

    func testCreatesOwnerOnlyFolderAndFileEvenUnderALooseUmask() throws {
        let old = umask(0)
        defer { umask(old) }
        let store = SecretFile(dir: dir, legacy: nil)
        XCTAssertTrue(store.writeString("rt-1", service: "Yapper Team Auth", account: "refresh_token"))
        XCTAssertEqual(mode(dir.path), 0o700)
        XCTAssertEqual(mode(path("Yapper Team Auth", "refresh_token")), 0o600)
        var st = stat()
        XCTAssertEqual(lstat(path("Yapper Team Auth", "refresh_token"), &st), 0)
        XCTAssertEqual(st.st_uid, getuid())
        XCTAssertEqual(store.readString(service: "Yapper Team Auth", account: "refresh_token"), "rt-1")
        XCTAssertEqual(try dir.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup, true)
    }

    func testOverwriteIsAtomicAndLeavesNoTempFiles() throws {
        let store = SecretFile(dir: dir, legacy: nil)
        XCTAssertTrue(store.writeString("one", service: "S", account: "a"))
        let before = try FileManager.default.attributesOfItem(atPath: path("S", "a"))[.systemFileNumber] as? Int
        XCTAssertTrue(store.writeString("two", service: "S", account: "a"))
        let after = try FileManager.default.attributesOfItem(atPath: path("S", "a"))[.systemFileNumber] as? Int
        XCTAssertNotEqual(before, after, "a new file renamed over the old one, not written in place")
        XCTAssertEqual(store.readString(service: "S", account: "a"), "two")
        XCTAssertEqual(mode(path("S", "a")), 0o600)
        let names = try FileManager.default.contentsOfDirectory(atPath: dir.path)
        XCTAssertFalse(names.contains { $0.hasSuffix(".tmp") }, "\(names)")
    }

    func testRefusesASymlink() throws {
        let store = SecretFile(dir: dir, legacy: nil)
        XCTAssertTrue(store.writeString("x", service: "S", account: "other"))
        let target = root.appendingPathComponent("elsewhere")
        try Data("stolen".utf8).write(to: target)
        XCTAssertEqual(symlink(target.path, path("S", "a")), 0)
        XCTAssertNil(store.read(service: "S", account: "a"))
        XCTAssertFalse(store.exists(service: "S", account: "a"))
        // a write replaces the link itself, never the file it points to
        XCTAssertTrue(store.writeString("mine", service: "S", account: "a"))
        XCTAssertEqual(try String(contentsOf: target, encoding: .utf8), "stolen")
        XCTAssertEqual(store.readString(service: "S", account: "a"), "mine")
    }

    func testFixesALooseModeOnItsOwnFile() {
        let store = SecretFile(dir: dir, legacy: nil)
        XCTAssertTrue(store.writeString("v", service: "S", account: "a"))
        XCTAssertEqual(chmod(path("S", "a"), 0o644), 0)
        XCTAssertEqual(chmod(dir.path, 0o755), 0)
        XCTAssertEqual(store.readString(service: "S", account: "a"), "v")
        XCTAssertEqual(mode(path("S", "a")), 0o600)
        XCTAssertEqual(mode(dir.path), 0o700)
    }

    func testIgnoresAFileOrFolderOwnedBySomeoneElse() {
        XCTAssertTrue(SecretFile(dir: dir, legacy: nil).writeString("v", service: "S", account: "a"))
        XCTAssertEqual(chmod(path("S", "a"), 0o644), 0)
        // the same files, seen by a store that expects another owner
        let foreign = SecretFile(dir: dir, legacy: nil, owner: getuid() + 1)
        XCTAssertNil(foreign.read(service: "S", account: "a"))
        XCTAssertFalse(foreign.exists(service: "S", account: "a"))
        XCTAssertFalse(foreign.writeString("w", service: "S", account: "a"))
        XCTAssertEqual(mode(path("S", "a")), 0o644, "a foreign file is left as it is")
    }

    func testRefusesAFolderThatIsASymlink() throws {
        let real = root.appendingPathComponent("real")
        try FileManager.default.createDirectory(at: real, withIntermediateDirectories: true)
        XCTAssertEqual(symlink(real.path, dir.path), 0)
        let store = SecretFile(dir: dir, legacy: nil)
        XCTAssertFalse(store.writeString("v", service: "S", account: "a"))
        XCTAssertTrue(try FileManager.default.contentsOfDirectory(atPath: real.path).isEmpty)
        let victim = real.appendingPathComponent(SecretFile.fileName(service: "S", account: "a"))
        try Data("keep".utf8).write(to: victim)
        XCTAssertFalse(store.delete(service: "S", account: "a"))
        XCTAssertTrue(FileManager.default.fileExists(atPath: victim.path))
    }

    func testDelete() {
        let store = SecretFile(dir: dir, legacy: nil)
        XCTAssertTrue(store.writeString("v", service: "S", account: "a"))
        XCTAssertTrue(store.delete(service: "S", account: "a"))
        XCTAssertFalse(FileManager.default.fileExists(atPath: path("S", "a")))
        XCTAssertNil(store.read(service: "S", account: "a"))
        XCTAssertTrue(store.delete(service: "S", account: "a"), "deleting nothing is fine")
        XCTAssertTrue(store.writeString("v", service: "S", account: "a"))
        XCTAssertTrue(store.write(Data(), service: "S", account: "a"), "an empty value deletes")
        XCTAssertFalse(store.exists(service: "S", account: "a"))
    }

    func testFileNamesAreSafeAndDistinct() {
        XCTAssertEqual(SecretFile.fileName(service: "Yapper Team Auth", account: "refresh_token"), "Yapper_20Team_20Auth.refresh_5Ftoken")
        XCTAssertNotEqual(SecretFile.fileName(service: "a b", account: "c"), SecretFile.fileName(service: "a_b", account: "c"))
        XCTAssertNotEqual(SecretFile.fileName(service: "a.b", account: "c"), SecretFile.fileName(service: "a", account: "b.c"))
        for name in [SecretFile.fileName(service: "../..", account: "/etc/x"), SecretFile.fileName(service: "云", account: "钥")] {
            XCTAssertFalse(name.contains("/"))
            XCTAssertFalse(name.hasPrefix("."))
        }
        let long = SecretFile.fileName(service: "S", account: String(repeating: "x", count: 400))
        XCTAssertTrue(long.hasPrefix("h-") && long.count == 66)
    }

    // MARK: migration from the Keychain

    func testMovesAKeychainItemOnceAndRemovesIt() {
        let kc = FakeKeychain()
        kc.items["Yapper Team Auth/refresh_token"] = Data("rt-old".utf8)
        let store = SecretFile(dir: dir, legacy: kc)
        XCTAssertTrue(store.exists(service: "Yapper Team Auth", account: "refresh_token"), "presence from attributes, no read")
        XCTAssertTrue(kc.reads.isEmpty)
        XCTAssertEqual(store.readString(service: "Yapper Team Auth", account: "refresh_token"), "rt-old")
        XCTAssertEqual(kc.reads, ["Yapper Team Auth/refresh_token"])
        XCTAssertEqual(kc.deletes, ["Yapper Team Auth/refresh_token"])
        XCTAssertTrue(kc.items.isEmpty)
        XCTAssertEqual(mode(path("Yapper Team Auth", "refresh_token")), 0o600)
        // later reads, and a new store (the next launch), never ask the Keychain again
        XCTAssertEqual(store.readString(service: "Yapper Team Auth", account: "refresh_token"), "rt-old")
        XCTAssertEqual(SecretFile(dir: dir, legacy: kc).readString(service: "Yapper Team Auth", account: "refresh_token"), "rt-old")
        XCTAssertEqual(kc.reads.count, 1)
    }

    func testADeniedReadIsNoSecretAndIsNotAskedAgain() {
        let kc = FakeKeychain()
        kc.items["S/a"] = Data("v".utf8)
        kc.readAnswer = .refused
        XCTAssertNil(SecretFile(dir: dir, legacy: kc).read(service: "S", account: "a"))
        XCTAssertNil(SecretFile(dir: dir, legacy: kc).read(service: "S", account: "a"))
        XCTAssertFalse(SecretFile(dir: dir, legacy: kc).exists(service: "S", account: "a"))
        XCTAssertEqual(kc.reads.count, 1, "one prompt at most")
        XCTAssertTrue(kc.deletes.isEmpty, "a denied item isn't touched until a delete")
        // sign-out removes the item the Deny left behind
        XCTAssertTrue(SecretFile(dir: dir, legacy: kc).delete(service: "S", account: "a"))
        XCTAssertEqual(kc.deletes, ["S/a"])
        XCTAssertTrue(kc.items.isEmpty)
    }

    func testAMissingItemIsCheckedOnce() {
        let kc = FakeKeychain()
        let store = SecretFile(dir: dir, legacy: kc)
        XCTAssertNil(store.read(service: "S", account: "a"))
        XCTAssertNil(store.read(service: "S", account: "a"))
        XCTAssertEqual(kc.reads.count, 1)
        kc.items["S/b"] = nil
        XCTAssertFalse(store.exists(service: "S", account: "b"))
        XCTAssertNil(store.read(service: "S", account: "b"))
        XCTAssertTrue(kc.reads.allSatisfy { $0 == "S/a" }, "an item known missing by its attributes is never read")
    }

    func testAnUnavailableKeychainIsAskedAgainNextTime() {
        let kc = FakeKeychain()
        kc.items["S/a"] = Data("v".utf8)
        kc.readAnswer = .unavailable
        XCTAssertNil(SecretFile(dir: dir, legacy: kc).read(service: "S", account: "a"))
        kc.readAnswer = nil
        XCTAssertEqual(SecretFile(dir: dir, legacy: kc).readString(service: "S", account: "a"), "v")
        XCTAssertEqual(kc.reads.count, 2)
        XCTAssertTrue(kc.items.isEmpty)
    }

    func testAFailedFileWriteKeepsTheKeychainItem() throws {
        let kc = FakeKeychain()
        kc.items["S/a"] = Data("v".utf8)
        // the folder can't be made: a file stands where it should be
        try Data().write(to: dir)
        XCTAssertEqual(SecretFile(dir: dir, legacy: kc).readString(service: "S", account: "a"), "v")
        XCTAssertEqual(kc.items["S/a"], Data("v".utf8), "kept for the next launch")
        XCTAssertTrue(kc.deletes.isEmpty)
    }

    func testAWriteNeverReadsTheKeychainAndWins() {
        let kc = FakeKeychain()
        kc.items["S/a"] = Data("old".utf8)
        let store = SecretFile(dir: dir, legacy: kc)
        XCTAssertTrue(store.writeString("new", service: "S", account: "a"))
        XCTAssertEqual(store.readString(service: "S", account: "a"), "new")
        XCTAssertTrue(store.delete(service: "S", account: "a"))
        XCTAssertNil(store.read(service: "S", account: "a"), "the old Keychain value never comes back")
        XCTAssertTrue(kc.reads.isEmpty)
        XCTAssertTrue(kc.items.isEmpty, "the delete took the stale item too")
    }
}
#endif
