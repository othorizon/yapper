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

    func testProjectVisibilityValuesMatchTheServer() {
        XCTAssertEqual(ProjectVisibility.allCases.map(\.rawValue), ["public", "invite_only", "private"])
        XCTAssertEqual(ProjectVisibility(rawValue: "invite_only"), .inviteOnly)
        XCTAssertNil(ProjectVisibility(rawValue: "shared"))
        XCTAssertTrue(ProjectVisibility.inviteOnly.usesInvitations)
        XCTAssertFalse(ProjectVisibility.public.usesInvitations)
        XCTAssertFalse(ProjectVisibility.private.usesInvitations)
    }

    func testVisibilityChangeReadsTheServersAnswer() throws {
        let done = Data(#"{"ok":true,"project":{"id":"p1","visibility":"public"}}"#.utf8)
        XCTAssertEqual(try TeamVisibilityChange.parse(status: 200, body: done), .changed)

        let ask = Data(#"{"ok":false,"code":"confirm_required","error":"confirm required","affected":12}"#.utf8)
        XCTAssertEqual(try TeamVisibilityChange.parse(status: 409, body: ask), .confirmRequired(affected: 12))

        // Any other failure, including another 409, is an error with the server's message.
        let conflict = Data(#"{"ok":false,"code":"version_conflict","error":"conflict"}"#.utf8)
        XCTAssertThrowsError(try TeamVisibilityChange.parse(status: 409, body: conflict)) { err in
            XCTAssertEqual(err as? TeamVisibilityChange.Failure, .init(status: 409, code: "version_conflict", message: "conflict"))
        }
        let denied = Data(#"{"ok":false,"code":"forbidden","error":"permission denied"}"#.utf8)
        XCTAssertThrowsError(try TeamVisibilityChange.parse(status: 403, body: denied)) { err in
            XCTAssertEqual(err as? TeamVisibilityChange.Failure, .init(status: 403, code: "forbidden", message: "permission denied"))
        }
    }

    func testProjectCarriesTheDailyReportSwitch() throws {
        let on = Data(#"{"id":"p1","owner_id":"u1","key":"CHK","name":"Checkout","description":"","visibility":"private","permission":"owner","open_items":0,"daily_report_enabled":true,"overview_enabled":true}"#.utf8)
        let decoded = try JSONDecoder().decode(TeamProject.self, from: on)
        XCTAssertTrue(decoded.dailyReportEnabled)
        XCTAssertTrue(decoded.overviewEnabled)

        // Off when the server leaves it out.
        let old = Data(#"{"id":"p2","owner_id":"u1","key":"MOB","name":"Mobile","description":"","visibility":"public","permission":"read","open_items":3}"#.utf8)
        let p = try JSONDecoder().decode(TeamProject.self, from: old)
        XCTAssertFalse(p.dailyReportEnabled)
        XCTAssertFalse(p.overviewEnabled)
        XCTAssertNil(p.ownerName)
        XCTAssertEqual(p.openItems, 3)
    }

    func testDecodeTeamBootstrap() throws {
        let json = """
        {
          "user": {"id":"u1","email":"a@b.com","display_name":"Alice","avatar_url":"","role":"admin","status":"active"},
          "quota": {"token_limit":50000000,"token_used":100,"token_remaining":49999900,"asr_seconds_limit":360000,"asr_seconds_used":12,"asr_seconds_remaining":359988},
          "models": {
            "provider":"dashscope",
            "proxy_base_url":"https://team.example.com/api/v1/proxy",
            "asr_base_url":"https://team.example.com/api/v1/asr/transcribe",
            "polish_base_url":"https://team.example.com/api/v1/dictation/polish",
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
        XCTAssertEqual(boot.models.polishBaseURL, "https://team.example.com/api/v1/dictation/polish")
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
