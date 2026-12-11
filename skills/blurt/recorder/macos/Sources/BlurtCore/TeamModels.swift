import Foundation
import CryptoKit

// MARK: - Bootstrap & Quota Models

public struct TeamUser: Codable, Equatable, Sendable {
    public let id: String
    public let email: String
    public let displayName: String
    public let avatarURL: String
    public let role: String
    public let status: String

    enum CodingKeys: String, CodingKey {
        case id, email, role, status
        case displayName = "display_name"
        case avatarURL = "avatar_url"
    }
}

public struct TeamQuota: Codable, Equatable, Sendable {
    public let tokenLimit: Int64
    public let tokenUsed: Int64
    public let tokenRemaining: Int64
    public let asrSecondsLimit: Int64
    public let asrSecondsUsed: Int64
    public let asrSecondsRemaining: Int64

    enum CodingKeys: String, CodingKey {
        case tokenLimit = "token_limit"
        case tokenUsed = "token_used"
        case tokenRemaining = "token_remaining"
        case asrSecondsLimit = "asr_seconds_limit"
        case asrSecondsUsed = "asr_seconds_used"
        case asrSecondsRemaining = "asr_seconds_remaining"
    }
}

public struct TeamModelDefaults: Codable, Equatable, Sendable {
    public let asr: String
    public let polish: String
    public let translate: String
    public let vision: String

    public init(asr: String = "qwen3-asr-flash",
                polish: String = "deepseek-v4.1-flash",
                translate: String = "deepseek-v4.1-flash",
                vision: String = "qwen3.6-flash") {
        self.asr = asr
        self.polish = polish
        self.translate = translate
        self.vision = vision
    }
}

public struct TeamModelOption: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public let name: String
    public let capabilities: [String]
    public let defaultFor: [String]?

    enum CodingKeys: String, CodingKey {
        case id, name, capabilities
        case defaultFor = "default_for"
    }
}

public struct TeamModelsConfig: Codable, Equatable, Sendable {
    public let provider: String
    public let proxyBaseURL: String
    public let asrBaseURL: String
    public let polishBaseURL: String
    public let defaults: TeamModelDefaults
    public let available: [TeamModelOption]

    enum CodingKeys: String, CodingKey {
        case provider, defaults, available
        case proxyBaseURL = "proxy_base_url"
        case asrBaseURL = "asr_base_url"
        case polishBaseURL = "polish_base_url"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        provider = try c.decode(String.self, forKey: .provider)
        proxyBaseURL = try c.decode(String.self, forKey: .proxyBaseURL)
        asrBaseURL = try c.decode(String.self, forKey: .asrBaseURL)
        let fallbackPolish = proxyBaseURL.hasSuffix("/api/v1/proxy")
            ? String(proxyBaseURL.dropLast("/api/v1/proxy".count)) + "/api/v1/dictation/polish"
            : proxyBaseURL + "/api/v1/dictation/polish"
        polishBaseURL = try c.decodeIfPresent(String.self, forKey: .polishBaseURL) ?? fallbackPolish
        defaults = try c.decode(TeamModelDefaults.self, forKey: .defaults)
        available = try c.decode([TeamModelOption].self, forKey: .available)
    }
}

public struct TeamStorageConfig: Codable, Equatable, Sendable {
    public let mode: String
    public let mandatory: Bool
    public let ossConfigured: Bool
    public let userPrefix: String

    enum CodingKeys: String, CodingKey {
        case mode, mandatory
        case ossConfigured = "oss_configured"
        case userPrefix = "user_prefix"
    }
}

public struct TeamMCPConfig: Codable, Equatable, Sendable {
    public let endpoint: String
}

public struct TeamBootstrap: Codable, Equatable, Sendable {
    public let user: TeamUser
    public let quota: TeamQuota
    public let models: TeamModelsConfig
    public let storage: TeamStorageConfig
    public let mcp: TeamMCPConfig
}

// MARK: - Collaboration Models (2-Level ACL)

public enum TeamPermission: String, Codable, Equatable, Sendable {
    case owner
    case write
    case read

    public var canEdit: Bool { self == .owner || self == .write }
    public var canManageShares: Bool { self == .owner }
}

public struct TeamMember: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public let email: String
    public let displayName: String
    public let avatarURL: String
    public let role: String

    enum CodingKeys: String, CodingKey {
        case id, email, role
        case displayName = "display_name"
        case avatarURL = "avatar_url"
    }
}

/// Who can see a cloud project, chosen by its owner. Invitations only count while invite-only.
public enum ProjectVisibility: String, CaseIterable, Codable, Sendable {
    case `public`
    case inviteOnly = "invite_only"
    case `private`

    /// Whether the project's member list (invitations) decides who can see it.
    public var usesInvitations: Bool { self == .inviteOnly }
}

/// The server's answer to `PATCH /api/v1/projects/{id}` with a new visibility. Widening it
/// (more people could see existing entries) answers 409 `confirm_required` with the number
/// affected until the owner resends with `confirm: true`.
public enum TeamVisibilityChange: Equatable, Sendable {
    case changed
    case confirmRequired(affected: Int)

    /// Any other non-2xx answer.
    public struct Failure: Error, Equatable, LocalizedError {
        public let status: Int
        public let code: String
        public let message: String
        public init(status: Int, code: String, message: String) {
            self.status = status; self.code = code; self.message = message
        }
        public var errorDescription: String? { message }
    }

    public static func parse(status: Int, body: Data) throws -> TeamVisibilityChange {
        if (200...299).contains(status) { return .changed }
        let obj = (try? JSONSerialization.jsonObject(with: body) as? [String: Any]) ?? [:]
        let code = obj["code"] as? String ?? "server_error"
        if status == 409 && code == "confirm_required" {
            return .confirmRequired(affected: (obj["affected"] as? NSNumber)?.intValue ?? 0)
        }
        throw Failure(status: status, code: code, message: obj["error"] as? String ?? "Request failed (HTTP \(status))")
    }
}

public struct TeamProject: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public let ownerID: String
    public let ownerName: String?
    public let key: String
    public let name: String
    public let description: String
    public let visibility: String // "public" | "invite_only" | "private"
    public let permission: TeamPermission
    public let openItems: Int
    /// The owner's switch for the project daily report; off when the server leaves it out.
    public let dailyReportEnabled: Bool
    /// The owner's switch for the standing project overview; off when the server leaves it out.
    public let overviewEnabled: Bool

    enum CodingKeys: String, CodingKey {
        case id, key, name, description, visibility, permission
        case ownerID = "owner_id"
        case ownerName = "owner_name"
        case openItems = "open_items"
        case dailyReportEnabled = "daily_report_enabled"
        case overviewEnabled = "overview_enabled"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        ownerID = try c.decode(String.self, forKey: .ownerID)
        ownerName = try c.decodeIfPresent(String.self, forKey: .ownerName)
        key = try c.decode(String.self, forKey: .key)
        name = try c.decode(String.self, forKey: .name)
        description = try c.decode(String.self, forKey: .description)
        visibility = try c.decode(String.self, forKey: .visibility)
        permission = try c.decode(TeamPermission.self, forKey: .permission)
        openItems = try c.decode(Int.self, forKey: .openItems)
        dailyReportEnabled = try c.decodeIfPresent(Bool.self, forKey: .dailyReportEnabled) ?? false
        overviewEnabled = try c.decodeIfPresent(Bool.self, forKey: .overviewEnabled) ?? false
    }
}

public struct TeamAttachment: Codable, Equatable, Sendable {
    public let fileID: String
    public let kind: String?
    public let filename: String?
    public let caption: String?
    public let timeSec: Double?
    public let text: String?
    public let note: String?
    public let voiceFileID: String?

    public init(fileID: String, kind: String? = nil, filename: String? = nil, caption: String? = nil,
                timeSec: Double? = nil, text: String? = nil, note: String? = nil, voiceFileID: String? = nil) {
        self.fileID = fileID
        self.kind = kind
        self.filename = filename
        self.caption = caption
        self.timeSec = timeSec
        self.text = text
        self.note = note
        self.voiceFileID = voiceFileID
    }

    enum CodingKeys: String, CodingKey {
        case kind, filename, caption, text, note
        case fileID = "file_id"
        case timeSec = "t"
        case voiceFileID = "voice_file_id"
    }

    public var jsonObject: [String: Any] {
        var o: [String: Any] = ["file_id": fileID]
        if let kind, !kind.isEmpty { o["kind"] = kind }
        if let filename, !filename.isEmpty { o["filename"] = filename }
        if let caption, !caption.isEmpty { o["caption"] = caption }
        if let timeSec, timeSec > 0 { o["t"] = timeSec }
        if let text, !text.isEmpty { o["text"] = text }
        if let note, !note.isEmpty { o["note"] = note }
        if let voiceFileID, !voiceFileID.isEmpty { o["voice_file_id"] = voiceFileID }
        return o
    }
}

public enum AnyCodableValue: Codable, Equatable, Sendable {
    case string(String)
    case int(Int)
    case double(Double)
    case bool(Bool)
    case array([AnyCodableValue])
    case object([String: AnyCodableValue])
    case null

    public init(from decoder: Decoder) throws {
        let c = try decoder.singleValueContainer()
        if c.decodeNil() { self = .null }
        else if let b = try? c.decode(Bool.self) { self = .bool(b) }
        else if let i = try? c.decode(Int.self) { self = .int(i) }
        else if let d = try? c.decode(Double.self) { self = .double(d) }
        else if let s = try? c.decode(String.self) { self = .string(s) }
        else if let a = try? c.decode([AnyCodableValue].self) { self = .array(a) }
        else if let o = try? c.decode([String: AnyCodableValue].self) { self = .object(o) }
        else { self = .null }
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        switch self {
        case .string(let s): try c.encode(s)
        case .int(let i): try c.encode(i)
        case .double(let d): try c.encode(d)
        case .bool(let b): try c.encode(b)
        case .array(let a): try c.encode(a)
        case .object(let o): try c.encode(o)
        case .null: try c.encodeNil()
        }
    }

    public var anyValue: Any {
        switch self {
        case .string(let s): return s
        case .int(let i): return i
        case .double(let d): return d
        case .bool(let b): return b
        case .array(let a): return a.map(\.anyValue)
        case .object(let o): return o.mapValues(\.anyValue)
        case .null: return NSNull()
        }
    }
}

public struct TeamItem: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public let projectID: String?
    public let projectName: String?
    public let projectKey: String?
    public let ownerID: String
    public let ownerName: String?
    public let itemCode: String
    public let visibility: String
    public let projectShared: Bool?
    public let permission: TeamPermission

    public var isProjectShared: Bool { projectShared ?? false }
    public let kind: String
    public let state: String
    public let title: String
    public let bodyMD: String
    public let quote: String
    public let severity: String
    public let attachments: [TeamAttachment]?
    public let workMeta: [String: AnyCodableValue]?
    public let sourceMeta: [String: AnyCodableValue]?
    public let version: Int
    public let createdAt: String?
    public let updatedAt: String?

    enum CodingKeys: String, CodingKey {
        case id, visibility, permission, kind, state, title, quote, severity, attachments, version
        case projectID = "project_id"
        case projectName = "project_name"
        case projectKey = "project_key"
        case ownerID = "owner_id"
        case ownerName = "owner_name"
        case itemCode = "item_code"
        case projectShared = "project_shared"
        case bodyMD = "body_md"
        case workMeta = "work_meta"
        case sourceMeta = "source_meta"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }
}

public struct TeamHandoffResult: Codable, Equatable, Sendable {
    public let ok: Bool
    public let id: String
    public let url: String
    public let instruction: String
    public let full: String
    public let items: [String]
    public let ttlMinutes: Int
    public let expiresAt: String

    enum CodingKeys: String, CodingKey {
        case ok, id, url, instruction, full, items
        case ttlMinutes = "ttl_minutes"
        case expiresAt = "expires_at"
    }
}

public enum TeamSyncState: Equatable, Sendable {
    case syncing
    case synced
    case failed(String)

    public var isSynced: Bool {
        if case .synced = self { return true }
        return false
    }

    public var isSyncing: Bool {
        if case .syncing = self { return true }
        return false
    }

    public var failureMessage: String? {
        if case .failed(let msg) = self { return msg }
        return nil
    }
}

public struct TeamShare: Codable, Equatable, Identifiable, Sendable {
    public var id: String { targetUserID }
    public let targetUserID: String
    public let email: String
    public let displayName: String
    public let permission: TeamPermission

    enum CodingKeys: String, CodingKey {
        case email, permission
        case targetUserID = "target_user_id"
        case displayName = "display_name"
    }
}

public struct TeamMCPToken: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public let name: String
    public let tokenPrefix: String
    public let lastUsedAt: String?
    public let createdAt: String

    enum CodingKeys: String, CodingKey {
        case id, name
        case tokenPrefix = "token_prefix"
        case lastUsedAt = "last_used_at"
        case createdAt = "created_at"
    }
}

// MARK: - PKCE S256 & Loopback Callback Helpers

public enum TeamPKCE {
    public static func generateVerifier() -> String {
        var bytes = [UInt8](repeating: 0, count: 32)
        for i in 0..<bytes.count {
            bytes[i] = UInt8.random(in: 0...255)
        }
        return base64URLEncode(Data(bytes))
    }

    public static func challenge(for verifier: String) -> String {
        let digest = SHA256.hash(data: Data(verifier.utf8))
        return base64URLEncode(Data(digest))
    }

    public static func base64URLEncode(_ data: Data) -> String {
        data.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }

    public static func parseCallbackQuery(from requestLine: String) -> (code: String, state: String)? {
        let parts = requestLine.split(separator: " ")
        guard parts.count >= 2 else { return nil }
        guard let comps = URLComponents(string: "http://127.0.0.1" + String(parts[1])) else { return nil }
        var code = ""
        var state = ""
        for item in comps.queryItems ?? [] {
            if item.name == "code" { code = item.value ?? "" }
            if item.name == "state" { state = item.value ?? "" }
        }
        guard !code.isEmpty else { return nil }
        return (code, state)
    }
}

// MARK: - Sync Identity & Pruning Rules

public enum TeamSyncRules {
    /// Matches server `ulidRe` (`^[0-9A-HJKMNP-TV-Z]{26}$` after uppercasing):
    /// 26-char Crockford Base32 ULIDs (excludes I, L, O, U — notably legacy `"L..."` UIDs).
    public static func isValidCloudULID(_ raw: String) -> Bool {
        let s = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard s.utf8.count == 26 else { return false }
        for byte in s.utf8 {
            let up: UInt8 = (byte >= 97 && byte <= 122) ? (byte - 32) : byte
            let isDigit = up >= 48 && up <= 57
            let isCrockfordAlpha = (up >= 65 && up <= 72)
                || (up >= 74 && up <= 75)
                || (up >= 77 && up <= 78)
                || (up >= 80 && up <= 84)
                || (up >= 86 && up <= 90)
            if !(isDigit || isCrockfordAlpha) { return false }
        }
        return true
    }

    /// An item that has never been created on the cloud server (`cloudVersion == nil`)
    /// does not need to be uploaded once discarded locally, nor if its UID is not a valid cloud ULID.
    public static func shouldDropUnsynced(uid: String, state: String?, cloudVersion: Int?) -> Bool {
        guard cloudVersion == nil else { return false }
        if !isValidCloudULID(uid) { return true }
        return state == "discarded"
    }
}

// MARK: - Cloud Voice Assets & Two-Tier Vocabulary

public struct TeamVoiceAsset: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public let takeID: String
    public let timestamp: String
    public let sourceType: String
    public let audioPath: String
    public let audioFileID: String?
    public var rawText: String
    public var polishedText: String
    public var correctedText: String?
    public let durationMS: Int
    public var asrModel: String
    public var polishModel: String
    public let appName: String
    public let appBundle: String
    /// nil: Unassigned
    public let projectID: String?
    /// its name ("" when Unassigned or the project is gone)
    public let projectName: String
    public let projectMemoryStatus: String
    public let projectSummary: String?
    public let deletedAt: String?
    public let updatedAt: String?

    enum CodingKeys: String, CodingKey {
        case id, timestamp
        case takeID = "take_id"
        case sourceType = "source_type"
        case audioPath = "audio_path"
        case audioFileID = "audio_file_id"
        case rawText = "raw_text"
        case polishedText = "polished_text"
        case correctedText = "corrected_text"
        case durationMS = "duration_ms"
        case asrModel = "asr_model"
        case polishModel = "polish_model"
        case appName = "app_name"
        case appBundle = "app_bundle"
        case projectID = "project_id"
        case projectName = "project_name"
        case projectMemoryStatus = "project_memory_status"
        case projectSummary = "project_summary"
        case deletedAt = "deleted_at"
        case updatedAt = "updated_at"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decodeIfPresent(String.self, forKey: .id) ?? ""
        takeID = try c.decodeIfPresent(String.self, forKey: .takeID) ?? ""
        timestamp = try c.decodeIfPresent(String.self, forKey: .timestamp) ?? ""
        sourceType = try c.decodeIfPresent(String.self, forKey: .sourceType) ?? "dictation"
        audioPath = try c.decodeIfPresent(String.self, forKey: .audioPath) ?? ""
        audioFileID = try c.decodeIfPresent(String.self, forKey: .audioFileID)
        rawText = try c.decodeIfPresent(String.self, forKey: .rawText) ?? ""
        polishedText = try c.decodeIfPresent(String.self, forKey: .polishedText) ?? ""
        correctedText = try c.decodeIfPresent(String.self, forKey: .correctedText)
        durationMS = try c.decodeIfPresent(Int.self, forKey: .durationMS) ?? 0
        asrModel = try c.decodeIfPresent(String.self, forKey: .asrModel) ?? ""
        polishModel = try c.decodeIfPresent(String.self, forKey: .polishModel) ?? ""
        appName = try c.decodeIfPresent(String.self, forKey: .appName) ?? ""
        appBundle = try c.decodeIfPresent(String.self, forKey: .appBundle) ?? ""
        projectID = try c.decodeIfPresent(String.self, forKey: .projectID)
        projectName = try c.decodeIfPresent(String.self, forKey: .projectName) ?? ""
        projectMemoryStatus = try c.decodeIfPresent(String.self, forKey: .projectMemoryStatus) ?? "unassigned"
        projectSummary = try c.decodeIfPresent(String.self, forKey: .projectSummary)
        deletedAt = try c.decodeIfPresent(String.self, forKey: .deletedAt)
        updatedAt = try c.decodeIfPresent(String.self, forKey: .updatedAt)
    }

    public var hasCloudAudio: Bool {
        !audioPath.isEmpty || !(audioFileID ?? "").isEmpty
    }

    public var isDeleted: Bool {
        if let d = deletedAt, !d.isEmpty { return true }
        return false
    }
}

public struct TeamVocabTerm: Codable, Equatable, Sendable {
    public let id: String
    public let scope: String
    public let term: String
    public let restoreRevision: Int
    public let termKey: String
    public let soundsLike: [String]
    public let source: String
    public let state: String
    public let hits: Int
    public let seen: Int
    public let added: String?

    enum CodingKeys: String, CodingKey {
        case id, scope, term, source, state, hits, seen, added
        case updatedAt = "updated_at"
        case restoreRevision = "restore_revision"
        case termKey = "term_key"
        case soundsLike = "sounds_like"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decodeIfPresent(String.self, forKey: .id) ?? ""
        scope = try c.decodeIfPresent(String.self, forKey: .scope) ?? "user"
        term = try c.decodeIfPresent(String.self, forKey: .term) ?? ""
        restoreRevision = try c.decodeIfPresent(Int.self, forKey: .restoreRevision) ?? 0
        termKey = try c.decodeIfPresent(String.self, forKey: .termKey) ?? ""
        soundsLike = try c.decodeIfPresent([String].self, forKey: .soundsLike) ?? []
        source = try c.decodeIfPresent(String.self, forKey: .source) ?? "auto"
        state = try c.decodeIfPresent(String.self, forKey: .state) ?? "active"
        hits = try c.decodeIfPresent(Int.self, forKey: .hits) ?? 0
        seen = try c.decodeIfPresent(Int.self, forKey: .seen) ?? 0
        added = try c.decodeIfPresent(String.self, forKey: .added)
            ?? (try c.decodeIfPresent(String.self, forKey: .updatedAt))
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(id, forKey: .id)
        try c.encode(scope, forKey: .scope)
        try c.encode(term, forKey: .term)
        try c.encode(restoreRevision, forKey: .restoreRevision)
        try c.encode(termKey, forKey: .termKey)
        try c.encode(soundsLike, forKey: .soundsLike)
        try c.encode(source, forKey: .source)
        try c.encode(state, forKey: .state)
        try c.encode(hits, forKey: .hits)
        try c.encode(seen, forKey: .seen)
        try c.encodeIfPresent(added, forKey: .added)
    }
}

public struct TeamVocabOverride: Codable, Equatable, Sendable {
    public let termKey: String
    public let term: String
    public let state: String
    public let extraSoundsLike: [String]
    public let hits: Int

    enum CodingKeys: String, CodingKey {
        case term, state, hits
        case termKey = "term_key"
        case extraSoundsLike = "extra_sounds_like"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        termKey = try c.decodeIfPresent(String.self, forKey: .termKey) ?? ""
        term = try c.decodeIfPresent(String.self, forKey: .term) ?? ""
        state = try c.decodeIfPresent(String.self, forKey: .state) ?? "removed"
        extraSoundsLike = try c.decodeIfPresent([String].self, forKey: .extraSoundsLike) ?? []
        hits = try c.decodeIfPresent(Int.self, forKey: .hits) ?? 0
    }
}

public struct TeamVocabSyncResponse: Codable, Equatable, Sendable {
    public let terms: [TeamVocabTerm]
    public let overrides: [TeamVocabOverride]
    public let serverTime: String?

    enum CodingKeys: String, CodingKey {
        case terms, overrides
        case serverTime = "server_time"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        terms = try c.decodeIfPresent([TeamVocabTerm].self, forKey: .terms) ?? []
        overrides = try c.decodeIfPresent([TeamVocabOverride].self, forKey: .overrides) ?? []
        serverTime = try c.decodeIfPresent(String.self, forKey: .serverTime)
    }
}
