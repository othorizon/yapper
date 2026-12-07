// StoreFolders (BlurtCore Projects/StoreFolders.swift): cloud project local directories are pure caches recreated on
// demand when cleaned up.
import Foundation
import XCTest
@testable import BlurtCore

final class StoreFoldersTests: XCTestCase {
    var root: URL!

    override func setUp() {
        root = FileManager.default.temporaryDirectory.appendingPathComponent("storefolders-\(UUID().uuidString)")
        try? FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
    }
    override func tearDown() { try? FileManager.default.removeItem(at: root) }

    func testDeletedCloudCacheFolderIsRecreatedOnDemand() throws {
        let fm = FileManager.default
        let cacheProject = root.appendingPathComponent("cloud/projects/01CLOUD")
        let store = cacheProject.appendingPathComponent(".blurt")
        let batch = store.appendingPathComponent("sessions/20261025-221820-shots")
        // Initial creation succeeds even before the parent cache directory exists
        XCTAssertTrue(StoreFolders.make(batch.appendingPathComponent("shots")))
        XCTAssertTrue(StoreFolders.stillUsable(batch, store: store))
        // After local cache cleanup removes the folder, the old batch is not usable, and a new batch recreates it
        try fm.removeItem(at: cacheProject)
        XCTAssertFalse(StoreFolders.stillUsable(batch, store: store))
        let fresh = store.appendingPathComponent("sessions/20261025-222000-shots")
        XCTAssertTrue(StoreFolders.make(fresh.appendingPathComponent("shots")))
        XCTAssertTrue(StoreFolders.stillUsable(fresh, store: store))
    }

    func testUnassignedStoreIsAlwaysMadeEvenOnAFreshWorkspace() {
        let inbox = root.appendingPathComponent("Blurt/inbox")
        let d = inbox.appendingPathComponent("sessions/20261025-222000-shots/shots")
        XCTAssertTrue(StoreFolders.make(d))
        XCTAssertTrue(FileManager.default.fileExists(atPath: d.path))
    }

    func testStoreOfASessionFolder() {
        let s = root.appendingPathComponent("p/.blurt")
        XCTAssertEqual(StoreFolders.store(of: s.appendingPathComponent("sessions/x-shots/shots"))?.path, s.standardizedFileURL.path)
        XCTAssertNil(StoreFolders.store(of: root.appendingPathComponent("tmp/voice")))
        XCTAssertTrue(StoreFolders.make(root.appendingPathComponent("tmp/voice")))
    }
}
