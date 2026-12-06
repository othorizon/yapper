// Cloud object storage settings model (Settings → Storage → Cloud Storage; shared with skills/blurt/scripts/oss_sync.py
// via ~/.blurt/config.json under `storage.oss`). Credentials (AccessKey ID and AccessKey Secret) live only in the
// owner-only secret files (BlurtApp OSSStore, SecretFile), never in config.json.
import Foundation

public enum CloudStoragePreset: String, CaseIterable, Equatable, Sendable {
    case aliyun
    case s3
}

public struct AliyunOSSRegion: Identifiable, Equatable, Sendable {
    public let id: String
    public let endpoint: String
    public let nameKey: String

    public init(id: String, endpoint: String, nameKey: String) {
        self.id = id
        self.endpoint = endpoint
        self.nameKey = nameKey
    }

    public static let all: [AliyunOSSRegion] = [
        .init(id: "cn-hangzhou", endpoint: "https://oss-cn-hangzhou.aliyuncs.com", nameKey: "settings.storage.cloud.region.cn_hangzhou"),
        .init(id: "cn-shanghai", endpoint: "https://oss-cn-shanghai.aliyuncs.com", nameKey: "settings.storage.cloud.region.cn_shanghai"),
        .init(id: "cn-beijing", endpoint: "https://oss-cn-beijing.aliyuncs.com", nameKey: "settings.storage.cloud.region.cn_beijing"),
        .init(id: "cn-shenzhen", endpoint: "https://oss-cn-shenzhen.aliyuncs.com", nameKey: "settings.storage.cloud.region.cn_shenzhen"),
        .init(id: "cn-guangzhou", endpoint: "https://oss-cn-guangzhou.aliyuncs.com", nameKey: "settings.storage.cloud.region.cn_guangzhou"),
        .init(id: "cn-chengdu", endpoint: "https://oss-cn-chengdu.aliyuncs.com", nameKey: "settings.storage.cloud.region.cn_chengdu"),
        .init(id: "cn-hongkong", endpoint: "https://oss-cn-hongkong.aliyuncs.com", nameKey: "settings.storage.cloud.region.cn_hongkong"),
        .init(id: "ap-southeast-1", endpoint: "https://oss-ap-southeast-1.aliyuncs.com", nameKey: "settings.storage.cloud.region.ap_southeast_1"),
        .init(id: "us-west-1", endpoint: "https://oss-us-west-1.aliyuncs.com", nameKey: "settings.storage.cloud.region.us_west_1"),
        .init(id: "eu-central-1", endpoint: "https://oss-eu-central-1.aliyuncs.com", nameKey: "settings.storage.cloud.region.eu_central_1"),
    ]

    public static func endpoint(for region: String) -> String {
        let r = region.trimmingCharacters(in: .whitespacesAndNewlines)
        let clean = r.hasPrefix("oss-") ? String(r.dropFirst(4)) : r
        if let found = all.first(where: { $0.id == clean }) { return found.endpoint }
        return clean.isEmpty ? "" : "https://oss-\(clean).aliyuncs.com"
    }
}

public struct CloudStorageConfig: Equatable, Sendable {
    public static let defaultLinkTTLMinutes = 10
    public static let minLinkTTLMinutes = 1
    public static let maxLinkTTLMinutes = 7 * 24 * 60 // 10080 (7 days, SigV4 / OSS V4 limit)
    public static let linkTTLChoices = [10, 30, 60, 1440]
    public static let cleanupChoices = [0, 7, 30, 90]

    public var enabled: Bool
    public var preset: CloudStoragePreset
    public var region: String
    public var endpoint: String
    public var bucket: String
    public var prefix: String
    public var pathStyle: Bool
    public var linkTTLMinutes: Int
    public var revision = ""
    public var credentialSlot = ""
    public var cleanupDays: Int
    public var archiveOriginalVideo: Bool

    public init(
        enabled: Bool = false,
        preset: CloudStoragePreset = .aliyun,
        region: String = "cn-hangzhou",
        endpoint: String = "https://oss-cn-hangzhou.aliyuncs.com",
        bucket: String = "",
        prefix: String = "blurt",
        pathStyle: Bool = false,
        linkTTLMinutes: Int = defaultLinkTTLMinutes,
        cleanupDays: Int = 0,
        archiveOriginalVideo: Bool = true
    ) {
        self.enabled = enabled
        self.preset = preset
        self.region = region
        self.endpoint = endpoint
        self.bucket = bucket
        self.prefix = prefix
        self.pathStyle = pathStyle
        self.linkTTLMinutes = Self.clampTTL(linkTTLMinutes)
        self.cleanupDays = max(0, cleanupDays)
        self.archiveOriginalVideo = archiveOriginalVideo
    }

    public init(json o: [String: Any]?) {
        let d = o ?? [:]
        let preset = (d["preset"] as? String).flatMap(CloudStoragePreset.init(rawValue:)) ?? .aliyun
        let region = (d["region"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines)
        let effRegion = (region?.isEmpty == false ? region! : (preset == .aliyun ? "cn-hangzhou" : "us-east-1"))
        let rawEndpoint = (d["endpoint"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let effEndpoint = !rawEndpoint.isEmpty ? rawEndpoint : (preset == .aliyun ? AliyunOSSRegion.endpoint(for: effRegion) : "")
        let rawPrefix = d["prefix"] as? String
        let effPrefix = (rawPrefix ?? "blurt").trimmingCharacters(in: CharacterSet(charactersIn: "/ "))
        self.init(
            enabled: d["enabled"] as? Bool ?? false,
            preset: preset,
            region: effRegion,
            endpoint: effEndpoint,
            bucket: (d["bucket"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? "",
            prefix: effPrefix,
            pathStyle: preset == .aliyun ? false : (d["path_style"] as? Bool ?? false),
            linkTTLMinutes: Self.intValue(d["link_ttl_minutes"]) ?? Self.defaultLinkTTLMinutes,
            cleanupDays: Self.intValue(d["cleanup_days"]) ?? 0,
            archiveOriginalVideo: d["archive_original_video"] as? Bool ?? true
        )
        revision = d["revision"] as? String ?? ""
        credentialSlot = d["credential_slot"] as? String ?? ""
    }

    public var json: [String: Any] {
        [
            "revision": revision,
            "credential_slot": credentialSlot,
            "enabled": enabled,
            "preset": preset.rawValue,
            "region": region.trimmingCharacters(in: .whitespacesAndNewlines),
            "endpoint": effectiveEndpoint,
            "bucket": bucket.trimmingCharacters(in: .whitespacesAndNewlines),
            "prefix": normalizedPrefix,
            "path_style": preset == .aliyun ? false : pathStyle,
            "link_ttl_minutes": Self.clampTTL(linkTTLMinutes),
            "cleanup_days": max(0, cleanupDays),
            "archive_original_video": archiveOriginalVideo,
        ]
    }

    public var normalizedPrefix: String {
        prefix.trimmingCharacters(in: CharacterSet(charactersIn: "/ "))
    }

    public var effectiveEndpoint: String {
        let trimmed = endpoint.trimmingCharacters(in: .whitespacesAndNewlines)
        let noSlash = trimmed.hasSuffix("/") ? String(trimmed.dropLast()) : trimmed
        if !noSlash.isEmpty { return noSlash }
        return preset == .aliyun ? AliyunOSSRegion.endpoint(for: region) : ""
    }

    public var isConfigured: Bool {
        !effectiveEndpoint.isEmpty && !bucket.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    public enum Problem: Equatable, Sendable {
        case endpoint
        case bucket
        case region
        case noCredentials
        case linkTTL
    }

    public func problem(accessKeyID: String, accessKeySecret: String, hasSavedCredentials: Bool) -> Problem? {
        let ep = effectiveEndpoint
        guard let url = URL(string: ep), let scheme = url.scheme?.lowercased(),
              scheme == "https" || scheme == "http",
              let host = url.host, !host.isEmpty else {
            return .endpoint
        }
        let b = bucket.trimmingCharacters(in: .whitespacesAndNewlines)
        if b.isEmpty || b.contains("/") || b.rangeOfCharacter(from: .whitespacesAndNewlines) != nil {
            return .bucket
        }
        if region.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            return .region
        }
        if linkTTLMinutes < Self.minLinkTTLMinutes || linkTTLMinutes > Self.maxLinkTTLMinutes {
            return .linkTTL
        }
        let ak = accessKeyID.trimmingCharacters(in: .whitespacesAndNewlines)
        let sk = accessKeySecret.trimmingCharacters(in: .whitespacesAndNewlines)
        if !hasSavedCredentials && (ak.isEmpty || sk.isEmpty) {
            return .noCredentials
        }
        if !ak.isEmpty && sk.isEmpty && !hasSavedCredentials {
            return .noCredentials
        }
        return nil
    }

    /// A first setup starts syncing. A previously configured destination keeps its saved switch.
    public var enabledWhenEditing: Bool { isConfigured ? enabled : true }

    /// Stage one complete credential pair. The config's atomic replacement selects the new account.
    public func commit(replacing oldSlot: String, accessKeyID: String, accessKeySecret: String,
                       read: (String) -> [String: String]?, write: (String, [String: String]) -> Bool,
                       remove: (String) -> Bool, persist: (CloudStorageConfig) -> Bool) -> Bool {
        let saved = read(oldSlot) ?? [:]
        let id = accessKeyID.trimmingCharacters(in: .whitespacesAndNewlines)
        let secret = accessKeySecret.trimmingCharacters(in: .whitespacesAndNewlines)
        let pair = ["access_key_id": id.isEmpty ? saved["access_key_id"] ?? "" : id,
                    "access_key_secret": secret.isEmpty ? saved["access_key_secret"] ?? "" : secret]
        guard isConfigured, !pair.values.contains("") else { return false }
        var next = self
        next.credentialSlot = oldSlot
        next.revision = UUID().uuidString
        let stage = oldSlot.isEmpty || saved != pair
        if stage {
            next.credentialSlot = UUID().uuidString
            guard write(next.credentialSlot, pair), read(next.credentialSlot) == pair else {
                _ = remove(next.credentialSlot)
                return false
            }
        }
        guard persist(next) else {
            if stage { _ = remove(next.credentialSlot) }
            return false
        }
        if stage { _ = remove(oldSlot) }
        return true
    }

    public static func clampTTL(_ minutes: Int) -> Int {
        max(minLinkTTLMinutes, min(maxLinkTTLMinutes, minutes))
    }

    private static func intValue(_ v: Any?) -> Int? {
        if let i = v as? Int { return i }
        if let n = v as? NSNumber { return n.intValue }
        if let s = v as? String { return Int(s.trimmingCharacters(in: .whitespacesAndNewlines)) }
        return nil
    }
}
