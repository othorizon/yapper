import AppKit
import XCTest
import BlurtCore
import Security
@testable import BlurtApp

@MainActor
final class DevCoexistenceTests: XCTestCase {
    func testColdLaunchSettingsHomeAndStorage() throws {
        _ = NSApplication.shared
        defer { SecKeychainDelete(FixtureKeychain.store) }
        // Two editions, identical account names, different values; Dev cannot see the release entries.
        let services = ["Cloud Polish", "Cloud Speech", "Cloud Storage", "iPhone Remote", "Remote Viewer"]
        func query(_ edition: String, _ service: String, _ account: String) -> [String: Any] {
            [kSecClass as String: kSecClassGenericPassword,
             kSecAttrService as String: edition + " " + service, kSecAttrAccount as String: account]
        }
        for service in services {
            let official = query("Blurt", service, "same"), dev = query("Blurt Dev", service, "same")
            for (item, value) in [(official, "official"), (dev, "dev")] {
                var add = item; add[kSecValueData as String] = Data(value.utf8)
                XCTAssertEqual(FixtureKeychain.add(add as CFDictionary, nil), errSecSuccess)
            }
            XCTAssertEqual(FixtureKeychain.remove(dev as CFDictionary), errSecSuccess)
            var data: AnyObject?
            var get = official; get[kSecReturnData as String] = true
            XCTAssertEqual(FixtureKeychain.match(get as CFDictionary, &data), errSecSuccess)
            XCTAssertEqual(data as? Data, Data("official".utf8))
            XCTAssertEqual(FixtureKeychain.match(dev as CFDictionary, nil), errSecItemNotFound)
            var add = dev; add[kSecValueData as String] = Data("dev-again".utf8)
            XCTAssertEqual(FixtureKeychain.add(add as CFDictionary, nil), errSecSuccess)
            XCTAssertEqual(FixtureKeychain.remove(official as CFDictionary), errSecSuccess)
            get = dev; get[kSecReturnData as String] = true
            XCTAssertEqual(FixtureKeychain.match(get as CFDictionary, &data), errSecSuccess)
            XCTAssertEqual(data as? Data, Data("dev-again".utf8))
        }
        FixtureKeychain.reset()
        XCTAssertEqual(CloudStore.setup.services.count, 0)
        XCTAssertFalse(OSSStore.shared.hasCredentials)
        XCTAssertTrue(FixtureKeychain.calls.isEmpty, "\(FixtureKeychain.calls)")
        XCTAssertEqual(CloudStore.Key.service, "Blurt Dev Cloud Polish")
        XCTAssertEqual(CloudSpeech.Key.service, "Blurt Dev Cloud Speech")
        XCTAssertEqual(OSSStore.Key.service, "Blurt Dev Cloud Storage")
        let svc = CloudService(id: "deepseek", preset: "deepseek")
        CloudStore.connect(svc, key: "dev-fixture")
        CloudStore.setChoice(.cloud(service: svc.id, model: "deepseek-chat"), for: .translate)
        CloudStore.setChoice(.cloud(service: svc.id, model: "deepseek-chat"), for: .polish)
        CloudStore.invalidateKeys()
        FixtureKeychain.reset()
        CloudSpeech.install()
        CloudStore.refreshStale()
        XCTAssertEqual(CloudStore.connected.map(\.id), [svc.id])
        XCTAssertTrue(DictationCloud.ready)
        XCTAssertTrue(CloudSpeech.addOffered)
        let home = HomeModel()
        for _ in 0..<4 { home.refreshFacts() }
        home.didHide()
        _ = ScriptRunner.extraEnvironment("transcribe.py", ["dictation-models"])
        let before = FixtureKeychain.calls
        XCTAssertEqual(ScriptRunner.extraEnvironment("oss_sync.py", ["status"]), [:])
        XCTAssertEqual(ScriptRunner.extraEnvironment("handoff.py", []), [:])
        XCTAssertEqual(FixtureKeychain.calls, before)
        XCTAssertFalse(before.contains(where: { $0.hasPrefix("secret ") }), "\(before)")
        XCTAssertFalse(before.contains(where: { !$0.contains("Blurt Dev ") }), "\(before)")
        XCTAssertEqual(CloudStore.payload(.translate)?["key"] as? String, "dev-fixture")
        XCTAssertEqual(FixtureKeychain.calls.filter { $0.hasPrefix("secret ") }, ["secret Blurt Dev Cloud Polish"])
    }
}
