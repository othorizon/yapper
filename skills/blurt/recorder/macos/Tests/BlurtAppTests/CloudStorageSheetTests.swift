import XCTest
import BlurtCore
@testable import BlurtApp

@MainActor
final class CloudStorageSheetTests: XCTestCase {
    private final class Store: CloudStorageFormStore {
        var config = CloudStorageConfig()
        var hasCredentials = false
        var saves = 0
        var probes = 0
        let started = XCTestExpectation(description: "connection probe started")
        var reply: ((Result<(ms: Int, removed: Bool), Scripts.Failure>) -> Void)?

        func testConnection(config: CloudStorageConfig, accessKeyID: String, accessKeySecret: String,
                            done: @escaping (Result<(ms: Int, removed: Bool), Scripts.Failure>) -> Void) {
            probes += 1
            reply = done
            started.fulfill()
        }

        func save(config: CloudStorageConfig, accessKeyID: String?, accessKeySecret: String?) -> Bool {
            saves += 1
            return true
        }
    }

    private func form(_ store: Store) -> CloudStorageSheetModel {
        let model = CloudStorageSheetModel(store: store)
        model.bucket = "test-bucket"
        model.accessKeyID = "test-id"
        model.accessKeySecret = "test-secret"
        return model
    }

    func testCancelledSaveIgnoresLateSuccessfulProbe() async {
        let store = Store()
        let model = form(store)
        model.save { XCTFail("Cancelled form closed again") }
        let pending = model.saveTask
        await fulfillment(of: [store.started], timeout: 3)
        XCTAssertNotNil(store.reply)
        model.cancel()
        store.reply?(.success((12, true)))
        await pending?.value
        XCTAssertEqual(store.saves, 0)
    }

    func testProbeForEditedBucketCannotSave() async {
        let store = Store()
        let model = form(store)
        model.save { XCTFail("Saved an untested bucket") }
        await fulfillment(of: [store.started], timeout: 3)
        model.bucket = "other-bucket"
        store.reply?(.success((12, true)))
        await model.saveTask?.value
        XCTAssertEqual(store.saves, 0)
        XCTAssertEqual(model.check, .idle)
    }

    func testSaveKeepsProbeWarningUntilAccepted() async {
        let store = Store()
        let model = form(store)
        var closes = 0
        model.save { closes += 1 }
        await fulfillment(of: [store.started], timeout: 3)
        XCTAssertNotNil(store.reply)
        store.reply?(.success((12, false)))
        await model.saveTask?.value
        XCTAssertEqual(model.check, .ok(12, false))
        XCTAssertEqual(store.saves, 0)
        XCTAssertEqual(closes, 0)
        model.save { closes += 1 }
        await model.saveTask?.value
        XCTAssertEqual(store.saves, 1)
        XCTAssertEqual(store.probes, 1)
        XCTAssertEqual(closes, 1)
    }
}

@MainActor
final class HandoffDeliveryTests: XCTestCase {
    func testClipboardExpiry() {
        let expiry = "2026-12-02T12:00:00+00:00"
        let end = ISO8601DateFormatter().date(from: expiry)!
        XCTAssertTrue(MainWindowController.handoffExpired(["expires_at": expiry], now: end))
        XCTAssertFalse(MainWindowController.handoffExpired(["expires_at": expiry], now: end.addingTimeInterval(-1)))
    }

}

@MainActor
final class RecordingArchiveTests: XCTestCase {
    func testDiscardRemovesPendingTakeWithMedia() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        try App.beginPendingRecording(in: dir)
        try Data("partial".utf8).write(to: dir.appendingPathComponent("recording.mp4"))
        XCTAssertTrue(FileManager.default.fileExists(atPath: dir.appendingPathComponent(".recording-pending").path))
        let app = App()
        app.lastSession = dir
        app.takeEnded(2, ["event": "cancelled"])
        let deadline = Date().addingTimeInterval(5)
        while FileManager.default.fileExists(atPath: dir.path), Date() < deadline {
            try await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: dir.path))
    }
}
