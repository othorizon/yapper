import XCTest
@testable import BlurtCore

final class TeamModelsTests: XCTestCase {
    func testPKCES256MatchesRFC7636Vector() {
        let verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
        XCTAssertEqual(TeamPKCE.challenge(for: verifier), "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM")
    }

    func testParseCallbackQuery() {
        let parsed = TeamPKCE.parseCallbackQuery(from: "GET /callback?code=blt_dc_123&state=st_abc HTTP/1.1")
        XCTAssertEqual(parsed?.code, "blt_dc_123")
        XCTAssertEqual(parsed?.state, "st_abc")
        XCTAssertNil(TeamPKCE.parseCallbackQuery(from: "GET /callback?error=denied HTTP/1.1"))
    }

    func testPermissionCapabilities() {
        XCTAssertTrue(TeamPermission.owner.canEdit)
        XCTAssertTrue(TeamPermission.owner.canManageShares)
        XCTAssertTrue(TeamPermission.write.canEdit)
        XCTAssertFalse(TeamPermission.write.canManageShares)
        XCTAssertFalse(TeamPermission.read.canEdit)
        XCTAssertFalse(TeamPermission.read.canManageShares)
    }

    func testDecodeTeamBootstrap() throws {
        let json = """
        {
          "user": {"id":"u1","email":"a@b.com","display_name":"Alice","avatar_url":"","role":"admin","status":"active"},
          "quota": {"token_limit":50000000,"token_used":100,"token_remaining":49999900,"asr_seconds_limit":360000,"asr_seconds_used":12,"asr_seconds_remaining":359988},
          "models": {
            "provider":"dashscope",
            "proxy_base_url":"https://team.example.com/api/v1/proxy",
            "asr_base_url":"https://team.example.com/api/v1/proxy/asr",
            "defaults":{"asr":"qwen3-asr-flash","polish":"deepseek-v4.1-flash","translate":"deepseek-v4.1-flash","vision":"qwen3.6-flash"},
            "available":[{"id":"qwen3-asr-flash","name":"Qwen3-ASR Flash","capabilities":["asr"],"default_for":["asr"]}]
          },
          "storage":{"mode":"presigned","mandatory":true,"oss_configured":true,"user_prefix":"users/u1"},
          "mcp":{"endpoint":"https://team.example.com/mcp"}
        }
        """
        let boot = try JSONDecoder().decode(TeamBootstrap.self, from: Data(json.utf8))
        XCTAssertEqual(boot.models.defaults.asr, "qwen3-asr-flash")
        XCTAssertEqual(boot.models.defaults.polish, "deepseek-v4.1-flash")
        XCTAssertEqual(boot.models.defaults.vision, "qwen3.6-flash")
        XCTAssertTrue(boot.storage.mandatory)
        XCTAssertEqual(boot.mcp.endpoint, "https://team.example.com/mcp")
    }

    func testCloudULIDValidationAndDropRules() {
        let validULID = "01JABCDEFGHJKMNPQRSTVWXYZ0"
        let legacyUID = "L1234567890abcdef123456789"
        XCTAssertTrue(TeamSyncRules.isValidCloudULID(validULID))
        XCTAssertTrue(TeamSyncRules.isValidCloudULID(validULID.lowercased()))
        XCTAssertFalse(TeamSyncRules.isValidCloudULID(legacyUID))
        XCTAssertFalse(TeamSyncRules.isValidCloudULID("01JABCDEFGHJKMNPQRSTVWXY")) // too short
        XCTAssertFalse(TeamSyncRules.isValidCloudULID("01IABCDEFGHJKMNPQRSTVWXYZ0")) // contains I

        // Unsynced discarded or legacy items should be dropped instead of failing cloud create
        XCTAssertTrue(TeamSyncRules.shouldDropUnsynced(uid: validULID, state: "discarded", cloudVersion: nil))
        XCTAssertTrue(TeamSyncRules.shouldDropUnsynced(uid: legacyUID, state: "new", cloudVersion: nil))
        XCTAssertTrue(TeamSyncRules.shouldDropUnsynced(uid: legacyUID, state: nil, cloudVersion: nil))
        XCTAssertFalse(TeamSyncRules.shouldDropUnsynced(uid: validULID, state: "new", cloudVersion: nil))
        // Already-synced items must still push discard updates to cloud
        XCTAssertFalse(TeamSyncRules.shouldDropUnsynced(uid: validULID, state: "discarded", cloudVersion: 2))
    }
}
