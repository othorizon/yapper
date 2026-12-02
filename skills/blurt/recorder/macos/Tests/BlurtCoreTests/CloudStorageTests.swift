import XCTest
@testable import BlurtCore

final class CloudStorageTests: XCTestCase {
    func testDefaultsAndJSONRoundTrip() {
        let d = CloudStorageConfig(json: nil)
        XCTAssertFalse(d.enabled)
        XCTAssertEqual(d.preset, .aliyun)
        XCTAssertEqual(d.region, "cn-hangzhou")
        XCTAssertEqual(d.endpoint, "https://oss-cn-hangzhou.aliyuncs.com")
        XCTAssertEqual(d.prefix, "blurt")
        XCTAssertEqual(d.linkTTLMinutes, 10)
        XCTAssertEqual(d.cleanupDays, 0)
        XCTAssertFalse(d.pathStyle)

        let custom = CloudStorageConfig(
            enabled: true,
            preset: .s3,
            region: "ap-northeast-1",
            endpoint: "https://minio.example.com/",
            bucket: "team-blurt",
            prefix: "/my/prefix/",
            pathStyle: true,
            linkTTLMinutes: 30,
            cleanupDays: 30
        )
        let round = CloudStorageConfig(json: custom.json)
        XCTAssertEqual(round.enabled, true)
        XCTAssertEqual(round.preset, .s3)
        XCTAssertEqual(round.region, "ap-northeast-1")
        XCTAssertEqual(round.endpoint, "https://minio.example.com")
        XCTAssertEqual(round.bucket, "team-blurt")
        XCTAssertEqual(round.prefix, "my/prefix")
        XCTAssertEqual(round.pathStyle, true)
        XCTAssertEqual(round.linkTTLMinutes, 30)
        XCTAssertEqual(round.cleanupDays, 30)
    }

    func testAliyunEndpointHelperAndValidation() {
        XCTAssertEqual(AliyunOSSRegion.endpoint(for: "cn-beijing"), "https://oss-cn-beijing.aliyuncs.com")
        XCTAssertEqual(AliyunOSSRegion.endpoint(for: "oss-cn-shanghai"), "https://oss-cn-shanghai.aliyuncs.com")

        var cfg = CloudStorageConfig(enabled: true, preset: .aliyun, region: "cn-hangzhou", endpoint: "", bucket: "ok-bucket")
        XCTAssertEqual(cfg.effectiveEndpoint, "https://oss-cn-hangzhou.aliyuncs.com")
        XCTAssertEqual(cfg.problem(accessKeyID: "", accessKeySecret: "", hasSavedCredentials: false), .noCredentials)
        XCTAssertNil(cfg.problem(accessKeyID: "", accessKeySecret: "", hasSavedCredentials: true))
        XCTAssertNil(cfg.problem(accessKeyID: "ak", accessKeySecret: "sk", hasSavedCredentials: false))

        cfg.bucket = "bad/bucket"
        XCTAssertEqual(cfg.problem(accessKeyID: "ak", accessKeySecret: "sk", hasSavedCredentials: false), .bucket)

        cfg.bucket = "ok-bucket"
        cfg.preset = .s3
        cfg.endpoint = "not-a-url"
        XCTAssertEqual(cfg.problem(accessKeyID: "ak", accessKeySecret: "sk", hasSavedCredentials: false), .endpoint)
    }

    func testPausedLegacyConfigAndCredentialMigration() {
        var draft = CloudStorageConfig(json: ["bucket": "archive", "enabled": false])
        draft.prefix = "new"
        XCTAssertFalse(draft.enabledWhenEditing)
        XCTAssertTrue(CloudStorageConfig().enabledWhenEditing)
        let oldPair = ["access_key_id": "old", "access_key_secret": "original"]
        var accounts = ["": oldPair]
        var saved = draft
        func attempt(writeOK: Bool, diskOK: Bool) -> Bool {
            draft.commit(replacing: saved.credentialSlot, accessKeyID: "replacement", accessKeySecret: "",
                         read: { accounts[$0] },
                         write: { slot, pair in
                             if writeOK { accounts[slot] = pair }
                             return writeOK
                         }, remove: { accounts.removeValue(forKey: $0) != nil },
                         persist: { next in
                             if diskOK { saved = CloudStorageConfig(json: next.json) }
                             return diskOK
                         })
        }
        XCTAssertFalse(attempt(writeOK: false, diskOK: true))
        XCTAssertFalse(attempt(writeOK: true, diskOK: false))
        XCTAssertEqual(accounts, ["": oldPair])
        XCTAssertEqual(saved, draft)
        XCTAssertTrue(attempt(writeOK: true, diskOK: true))
        XCTAssertFalse(saved.enabled)
        XCTAssertFalse(saved.revision.isEmpty)
        XCTAssertFalse(saved.credentialSlot.isEmpty)
        XCTAssertEqual(accounts, [saved.credentialSlot: ["access_key_id": "replacement", "access_key_secret": "original"]])
        XCTAssertNil(saved.json["access_key_secret"])
    }

    func testTransferTimeoutFollowsProgressAndCancellationStopsQueuedLaunches() async throws {
        let runner = ScriptRunner()
        guard runner.uvAvailable else { throw XCTSkip("uv is unavailable") }
        let temp = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: temp, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: temp) }
        let script = temp.appendingPathComponent("transfer.py")
        let source = """
        import sys, time
        from pathlib import Path
        if sys.argv[1] == "active":
            for _ in range(12):
                print(".", file=sys.stderr, flush=True)
                time.sleep(0.15)
        elif sys.argv[1] == "cancel":
            Path(sys.argv[2]).touch()
            time.sleep(3)
            Path(sys.argv[3]).touch()
        else:
            time.sleep(5)
        print("finished")
        """
        try source.write(to: script, atomically: true, encoding: .utf8)
        let result = try await runner.run(script.path, ["active"], timeout: 1, idleTimeout: true)
        XCTAssertEqual(String(decoding: result, as: UTF8.self), "finished\n")
        do {
            _ = try await runner.run(script.path, ["idle"], timeout: 1, idleTimeout: true)
            XCTFail("Expected the idle transfer to time out")
        } catch ScriptError.timeout { }

        let cancellation = ScriptCancellation()
        let started = temp.appendingPathComponent("started").path
        let finished = temp.appendingPathComponent("finished").path
        let transfer = Task {
            try await runner.run(script.path, ["cancel", started, finished], cancellation: cancellation)
        }
        for _ in 0..<100 where !FileManager.default.fileExists(atPath: started) {
            try await Task.sleep(nanoseconds: 50_000_000)
        }
        XCTAssertTrue(FileManager.default.fileExists(atPath: started))
        cancellation.cancel()
        if case .success = await transfer.result { XCTFail("Cancelled transfer completed") }
        do {
            _ = try await runner.run(script.path, ["active"], cancellation: cancellation)
            XCTFail("A revoked transfer started")
        } catch is CancellationError { }
        try await Task.sleep(nanoseconds: 3_100_000_000)
        XCTAssertFalse(FileManager.default.fileExists(atPath: finished))
    }

    func testTTLClamping() {
        XCTAssertEqual(CloudStorageConfig.clampTTL(0), 1)
        XCTAssertEqual(CloudStorageConfig.clampTTL(-5), 1)
        XCTAssertEqual(CloudStorageConfig.clampTTL(10), 10)
        XCTAssertEqual(CloudStorageConfig.clampTTL(99999), 10080)
    }
}
