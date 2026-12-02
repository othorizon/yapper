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
    public let defaults: TeamModelDefaults
    public let available: [TeamModelOption]

    enum CodingKeys: String, CodingKey {
        case provider, defaults, available
        case proxyBaseURL = "proxy_base_url"
        case asrBaseURL = "asr_base_url"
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

public struct TeamProject: Codable, Equatable, Identifiable, Sendable {
    public let id: String
    public let ownerID: String
    public let ownerName: String?
    public let key: String
    public let name: String
    public let description: String
    public let visibility: String
    public let permission: TeamPermission
    public let openItems: Int

    enum CodingKeys: String, CodingKey {
        case id, key, name, description, visibility, permission
        case ownerID = "owner_id"
        case ownerName = "owner_name"
        case openItems = "open_items"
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
    public let permission: TeamPermission
    public let kind: String
    public let state: String
    public let title: String
    public let bodyMD: String
    public let quote: String
    public let severity: String
    public let version: Int

    enum CodingKeys: String, CodingKey {
        case id, visibility, permission, kind, state, title, quote, severity, version
        case projectID = "project_id"
        case projectName = "project_name"
        case projectKey = "project_key"
        case ownerID = "owner_id"
        case ownerName = "owner_name"
        case itemCode = "item_code"
        case bodyMD = "body_md"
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
