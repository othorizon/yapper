import Foundation
import CryptoKit
import UniformTypeIdentifiers
import BlurtCore

public enum TeamAPIError: Error, LocalizedError {
    case http(status: Int, code: String, message: String)
    case invalidURL

    public var errorDescription: String? {
        switch self {
        case .http(_, _, let msg): return msg
        case .invalidURL: return "Invalid server URL"
        }
    }

    public var status: Int {
        switch self {
        case .http(let s, _, _): return s
        case .invalidURL: return 400
        }
    }

    public var code: String {
        switch self {
        case .http(_, let c, _): return c
        case .invalidURL: return "bad_url"
        }
    }
}

/// Typed async HTTP client for Yapper Team Cloud Server (Projects, Items, 2-level ACL Shares, OSS Presign, Handoff, Cloud Organize, MCP Tokens).
public enum TeamAPI {
    private static func request(method: String, path: String, body: [String: Any]? = nil, timeout: TimeInterval = 60) async throws -> Data {
        let (status, data) = try await requestRaw(method: method, path: path, body: body, timeout: timeout)
        guard (200...299).contains(status) else {
            let obj = (try? JSONSerialization.jsonObject(with: data) as? [String: Any]) ?? [:]
            let msg = obj["error"] as? String ?? "Request failed (HTTP \(status))"
            let code = obj["code"] as? String ?? "server_error"
            throw TeamAPIError.http(status: status, code: code, message: msg)
        }
        return data
    }

    /// The HTTP status and body of an authenticated request, whether or not it succeeded.
    private static func requestRaw(method: String, path: String, body: [String: Any]? = nil, timeout: TimeInterval = 60) async throws -> (Int, Data) {
        let bodyData = try body.map { try JSONSerialization.data(withJSONObject: $0) }
        var creds = try await TeamAuthStore.shared.ensureFreshCredentials()
        for attempt in 0..<2 {
            guard let url = URL(string: creds.serverURL + path) else {
                throw TeamAPIError.invalidURL
            }
            var req = URLRequest(url: url)
            req.httpMethod = method
            req.timeoutInterval = timeout
            req.setValue("Bearer \(creds.accessToken)", forHTTPHeaderField: "Authorization")
            if let bodyData {
                req.setValue("application/json", forHTTPHeaderField: "Content-Type")
                req.httpBody = bodyData
            }
            let (data, resp) = try await URLSession.shared.data(for: req)
            let status = (resp as? HTTPURLResponse)?.statusCode ?? 500
            if status == 401 && attempt == 0 {
                creds = try await TeamAuthStore.shared.ensureFreshCredentials(force: true)
                continue
            }
            return (status, data)
        }
        throw TeamAPIError.http(status: 401, code: "unauthorized", message: "Unauthorized")
    }

    private struct MembersResp: Decodable { let members: [TeamMember] }
    private struct ProjectsResp: Decodable { let projects: [TeamProject] }
    private struct ProjectResp: Decodable { let project: TeamProject }
    private struct ItemsResp: Decodable { let items: [TeamItem] }
    private struct ItemResp: Decodable { let item: TeamItem }
    private struct SharesResp: Decodable { let shares: [TeamShare] }
    private struct MCPTokensResp: Decodable { let mcp_endpoint: String; let tokens: [TeamMCPToken] }
    private struct CreateMCPTokenResp: Decodable { let token: String; let token_info: TeamMCPToken }
    private struct VoiceAssetsResp: Decodable { let assets: [TeamVoiceAsset]?; let total: Int?; let server_time: String? }
    private struct AudioURLResp: Decodable { let download_url: String }

    public struct PresignedDownloadInfo: Sendable {
        public let fileID: String
        public let filename: String
        public let contentType: String
        public let downloadURL: String
    }

    public struct UploadedFileInfo: Sendable {
        public let fileID: String
        public let objectKey: String
        public let sha256: String
        public let sizeBytes: Int64
        public let deduplicated: Bool
    }

    // MARK: Bootstrap, Members & Projects

    public static func bootstrap() async throws -> TeamBootstrap {
        let data = try await request(method: "GET", path: "/api/v1/bootstrap")
        return try JSONDecoder().decode(TeamBootstrap.self, from: data)
    }

    public static func listMembers() async throws -> [TeamMember] {
        let data = try await request(method: "GET", path: "/api/v1/team/members")
        return try JSONDecoder().decode(MembersResp.self, from: data).members
    }

    public static func listProjects() async throws -> [TeamProject] {
        let data = try await request(method: "GET", path: "/api/v1/projects")
        return try JSONDecoder().decode(ProjectsResp.self, from: data).projects
    }

    public static func createProject(name: String, key: String = "", description: String = "",
                                     visibility: ProjectVisibility = .private) async throws -> TeamProject {
        let data = try await request(method: "POST", path: "/api/v1/projects", body: [
            "name": name, "key": key, "description": description, "visibility": visibility.rawValue,
        ])
        return try JSONDecoder().decode(ProjectResp.self, from: data).project
    }

    public static func updateProject(projectID: String, name: String? = nil, description: String? = nil) async throws -> TeamProject {
        var body: [String: Any] = [:]
        if let name { body["name"] = name }
        if let description { body["description"] = description }
        let data = try await request(method: "PATCH", path: "/api/v1/projects/\(projectID)", body: body)
        return try JSONDecoder().decode(ProjectResp.self, from: data).project
    }

    /// Owner only. Widening the visibility answers `.confirmRequired` until resent with `confirm`.
    public static func setProjectVisibility(projectID: String, visibility: ProjectVisibility, confirm: Bool = false) async throws -> TeamVisibilityChange {
        var body: [String: Any] = ["visibility": visibility.rawValue]
        if confirm { body["confirm"] = true }
        let (status, data) = try await requestRaw(method: "PATCH", path: "/api/v1/projects/\(projectID)", body: body)
        return try TeamVisibilityChange.parse(status: status, body: data)
    }

    /// Owner only. Turns the project daily report on or off.
    public static func setProjectDailyReport(projectID: String, enabled: Bool) async throws -> TeamProject {
        let data = try await request(method: "PATCH", path: "/api/v1/projects/\(projectID)", body: ["daily_report_enabled": enabled])
        return try JSONDecoder().decode(ProjectResp.self, from: data).project
    }

    /// Owner only. Turns the standing project overview on or off.
    public static func setProjectOverview(projectID: String, enabled: Bool) async throws -> TeamProject {
        let data = try await request(method: "PATCH", path: "/api/v1/projects/\(projectID)", body: ["overview_enabled": enabled])
        return try JSONDecoder().decode(ProjectResp.self, from: data).project
    }

    public static func deleteProject(projectID: String) async throws {
        _ = try await request(method: "DELETE", path: "/api/v1/projects/\(projectID)")
    }

    public static func listProjectShares(projectID: String) async throws -> [TeamShare] {
        let data = try await request(method: "GET", path: "/api/v1/projects/\(projectID)/shares")
        return try JSONDecoder().decode(SharesResp.self, from: data).shares
    }

    public static func setProjectShare(projectID: String, targetUserID: String, permission: TeamPermission) async throws -> [TeamShare] {
        let data = try await request(method: "PUT", path: "/api/v1/projects/\(projectID)/shares", body: [
            "target_user_id": targetUserID, "permission": permission.rawValue,
        ])
        return try JSONDecoder().decode(SharesResp.self, from: data).shares
    }

    public static func removeProjectShare(projectID: String, targetUserID: String) async throws {
        _ = try await request(method: "DELETE", path: "/api/v1/projects/\(projectID)/shares/\(targetUserID)")
    }

    // MARK: Items

    public static func listItems(scope: String = "all", projectID: String? = nil, includeDiscarded: Bool = false, limit: Int = 500) async throws -> [TeamItem] {
        var qs = ["scope=\(scope)", "limit=\(limit)"]
        if let pid = projectID, !pid.isEmpty { qs.append("project_id=\(pid)") }
        if includeDiscarded { qs.append("include_discarded=true") }
        let data = try await request(method: "GET", path: "/api/v1/items?" + qs.joined(separator: "&"))
        return try JSONDecoder().decode(ItemsResp.self, from: data).items
    }

    public static func getItem(itemID: String) async throws -> TeamItem {
        let data = try await request(method: "GET", path: "/api/v1/items/\(itemID)")
        return try JSONDecoder().decode(ItemResp.self, from: data).item
    }

    public static func createItem(
        id: String? = nil,
        projectID: String?,
        title: String,
        kind: String = "note",
        state: String = "new",
        bodyMD: String = "",
        quote: String = "",
        severity: String = "",
        attachments: [TeamAttachment] = [],
        sourceMeta: [String: Any]? = nil
    ) async throws -> TeamItem {
        var body: [String: Any] = [
            "title": title,
            "kind": kind,
            "state": state,
            "body_md": bodyMD,
            "quote": quote,
            "severity": severity,
            "attachments": attachments.map(\.jsonObject),
        ]
        if let id, !id.isEmpty { body["id"] = id }
        if let pid = projectID, !pid.isEmpty, pid != "inbox" { body["project_id"] = pid }
        if let sourceMeta, !sourceMeta.isEmpty { body["source_meta"] = sourceMeta }
        let data = try await request(method: "POST", path: "/api/v1/items", body: body)
        return try JSONDecoder().decode(ItemResp.self, from: data).item
    }

    public static func updateItem(
        itemID: String,
        expectedVersion: Int? = nil,
        projectID: String? = nil,
        kind: String? = nil,
        state: String? = nil,
        title: String? = nil,
        bodyMD: String? = nil,
        quote: String? = nil,
        severity: String? = nil,
        attachments: [TeamAttachment]? = nil,
        workMeta: [String: Any]? = nil,
        sourceMeta: [String: Any]? = nil
    ) async throws -> TeamItem {
        var body: [String: Any] = [:]
        if let expectedVersion { body["expected_version"] = expectedVersion }
        if let projectID { body["project_id"] = projectID }
        if let kind { body["kind"] = kind }
        if let state { body["state"] = state }
        if let title { body["title"] = title }
        if let bodyMD { body["body_md"] = bodyMD }
        if let quote { body["quote"] = quote }
        if let severity { body["severity"] = severity }
        if let attachments { body["attachments"] = attachments.map(\.jsonObject) }
        if let workMeta { body["work_meta"] = workMeta }
        if let sourceMeta { body["source_meta"] = sourceMeta }
        let data = try await request(method: "PATCH", path: "/api/v1/items/\(itemID)", body: body)
        return try JSONDecoder().decode(ItemResp.self, from: data).item
    }

    public static func updateItemState(itemID: String, state: String, expectedVersion: Int) async throws -> TeamItem {
        try await updateItem(itemID: itemID, expectedVersion: expectedVersion, state: state)
    }

    public static func deleteItem(itemID: String) async throws {
        _ = try await request(method: "DELETE", path: "/api/v1/items/\(itemID)")
    }

    public static func setItemsProjectShared(itemIDs: [String], projectShared: Bool) async throws -> [TeamItem] {
        let data = try await request(method: "POST", path: "/api/v1/items/project-share", body: [
            "item_ids": itemIDs,
            "project_shared": projectShared,
        ])
        return try JSONDecoder().decode(ItemsResp.self, from: data).items
    }

    public static func listItemShares(itemID: String) async throws -> [TeamShare] {
        let data = try await request(method: "GET", path: "/api/v1/items/\(itemID)/shares")
        return try JSONDecoder().decode(SharesResp.self, from: data).shares
    }

    public static func setItemShare(itemID: String, targetUserID: String, permission: TeamPermission) async throws -> [TeamShare] {
        let data = try await request(method: "PUT", path: "/api/v1/items/\(itemID)/shares", body: [
            "target_user_id": targetUserID, "permission": permission.rawValue,
        ])
        return try JSONDecoder().decode(SharesResp.self, from: data).shares
    }

    public static func removeItemShare(itemID: String, targetUserID: String) async throws {
        _ = try await request(method: "DELETE", path: "/api/v1/items/\(itemID)/shares/\(targetUserID)")
    }

    // MARK: Cloud Handoff (Presigned OSS URLs only)

    public static func createHandoff(itemIDs: [String], lang: String, mark: Bool = true, ttlMinutes: Int? = nil) async throws -> TeamHandoffResult {
        var body: [String: Any] = ["item_ids": itemIDs, "lang": lang, "mark": mark]
        if let ttlMinutes, ttlMinutes > 0 { body["ttl_minutes"] = ttlMinutes }
        let data = try await request(method: "POST", path: "/api/v1/handoff", body: body, timeout: 60)
        return try JSONDecoder().decode(TeamHandoffResult.self, from: data)
    }

    // MARK: OSS Presigned Direct Upload & Download

    public static func uploadFileDirect(url fileURL: URL, category: String, localMeta: [String: Any] = [:]) async throws -> UploadedFileInfo {
        let attrs = try FileManager.default.attributesOfItem(atPath: fileURL.path)
        let sizeBytes = (attrs[.size] as? NSNumber)?.int64Value ?? 0
        let sha = try sha256Hex(of: fileURL)
        let contentType = mimeType(for: fileURL)

        let preData = try await request(method: "POST", path: "/api/v1/storage/presign-upload", body: [
            "category": category,
            "filename": fileURL.lastPathComponent,
            "content_type": contentType,
            "size_bytes": sizeBytes,
            "sha256": sha,
            "local_meta": localMeta,
        ])
        guard let pre = try JSONSerialization.jsonObject(with: preData) as? [String: Any],
              let fileID = pre["file_id"] as? String,
              let objectKey = pre["object_key"] as? String else {
            throw TeamAPIError.http(status: 500, code: "presign_failed", message: "Invalid presign-upload response")
        }
        if pre["deduplicated"] as? Bool == true {
            return UploadedFileInfo(fileID: fileID, objectKey: objectKey, sha256: sha, sizeBytes: sizeBytes, deduplicated: true)
        }

        let mode = pre["mode"] as? String ?? "single"
        if mode == "multipart" {
            let parts = pre["parts"] as? [[String: Any]] ?? []
            let fh = try FileHandle(forReadingFrom: fileURL)
            defer { try? fh.close() }
            var completed: [[String: Any]] = []
            for p in parts {
                guard let partNum = p["part_number"] as? Int,
                      let offset = (p["offset"] as? NSNumber)?.uint64Value,
                      let partSize = (p["size"] as? NSNumber)?.intValue,
                      let putStr = p["upload_url"] as? String,
                      let putURL = URL(string: putStr) else { continue }
                try fh.seek(toOffset: offset)
                let chunk = fh.readData(ofLength: partSize)
                let etag = try await putPresigned(url: putURL, data: chunk, headers: [:])
                completed.append(["part_number": partNum, "etag": etag])
            }
            _ = try await request(method: "POST", path: "/api/v1/storage/commit", body: [
                "file_id": fileID,
                "size_bytes": sizeBytes,
                "parts": completed,
            ])
        } else {
            guard let putStr = pre["upload_url"] as? String, let putURL = URL(string: putStr) else {
                throw TeamAPIError.http(status: 500, code: "presign_failed", message: "Missing upload_url")
            }
            let raw = try Data(contentsOf: fileURL)
            let headers = pre["headers"] as? [String: String] ?? ["Content-Type": contentType]
            let etag = try await putPresigned(url: putURL, data: raw, headers: headers)
            _ = try await request(method: "POST", path: "/api/v1/storage/commit", body: [
                "file_id": fileID,
                "etag": etag,
                "size_bytes": sizeBytes,
            ])
        }
        return UploadedFileInfo(fileID: fileID, objectKey: objectKey, sha256: sha, sizeBytes: sizeBytes, deduplicated: false)
    }

    public static func presignDownload(fileID: String) async throws -> PresignedDownloadInfo {
        let q = fileID.addingPercentEncoding(withAllowedCharacters: .urlQueryAllowed) ?? fileID
        let data = try await request(method: "GET", path: "/api/v1/storage/presign-download?file_id=\(q)")
        guard let obj = try JSONSerialization.jsonObject(with: data) as? [String: Any],
              let dlURL = obj["download_url"] as? String else {
            throw TeamAPIError.http(status: 500, code: "presign_download_failed", message: "Missing download_url")
        }
        return PresignedDownloadInfo(
            fileID: fileID,
            filename: obj["filename"] as? String ?? fileID,
            contentType: obj["content_type"] as? String ?? "application/octet-stream",
            downloadURL: dlURL
        )
    }

    public static func downloadFile(fileID: String, to destination: URL) async throws -> URL {
        let info = try await presignDownload(fileID: fileID)
        guard let url = URL(string: info.downloadURL) else { throw TeamAPIError.invalidURL }
        let (data, resp) = try await URLSession.shared.data(from: url)
        let status = (resp as? HTTPURLResponse)?.statusCode ?? 500
        guard (200...299).contains(status) else {
            throw TeamAPIError.http(status: status, code: "download_failed", message: "Download failed (HTTP \(status))")
        }
        try FileManager.default.createDirectory(at: destination.deletingLastPathComponent(), withIntermediateDirectories: true)
        let tmp = destination.appendingPathExtension("tmp.\(UUID().uuidString.prefix(6))")
        try data.write(to: tmp, options: .atomic)
        _ = try? FileManager.default.removeItem(at: destination)
        try FileManager.default.moveItem(at: tmp, to: destination)
        return destination
    }

    private static func putPresigned(url: URL, data: Data, headers: [String: String]) async throws -> String {
        var req = URLRequest(url: url)
        req.httpMethod = "PUT"
        req.timeoutInterval = 180
        req.httpBody = data
        for (k, v) in headers { req.setValue(v, forHTTPHeaderField: k) }
        let (_, resp) = try await URLSession.shared.data(for: req)
        let http = resp as? HTTPURLResponse
        let status = http?.statusCode ?? 500
        guard (200...299).contains(status) else {
            throw TeamAPIError.http(status: status, code: "oss_upload_failed", message: "OSS upload HTTP \(status)")
        }
        let rawETag = http?.value(forHTTPHeaderField: "ETag") ?? ""
        return rawETag.trimmingCharacters(in: CharacterSet(charactersIn: "\" "))
    }

    public static func sha256Hex(of fileURL: URL) throws -> String {
        let fh = try FileHandle(forReadingFrom: fileURL)
        defer { try? fh.close() }
        var hasher = SHA256()
        while true {
            let chunk = fh.readData(ofLength: 1 << 20)
            if chunk.isEmpty { break }
            hasher.update(data: chunk)
        }
        return hasher.finalize().map { String(format: "%02x", $0) }.joined()
    }

    private static func mimeType(for url: URL) -> String {
        let ext = url.pathExtension.lowercased()
        if let ut = UTType(filenameExtension: ext), let mime = ut.preferredMIMEType {
            return mime
        }
        switch ext {
        case "png": return "image/png"
        case "jpg", "jpeg": return "image/jpeg"
        case "webp": return "image/webp"
        case "wav": return "audio/wav"
        case "m4a": return "audio/mp4"
        case "mp3": return "audio/mpeg"
        case "mp4": return "video/mp4"
        case "md": return "text/markdown; charset=utf-8"
        default: return "application/octet-stream"
        }
    }

    // MARK: MCP Tokens, Cloud Organize, Voice Assets

    public static func listMCPTokens() async throws -> (endpoint: String, tokens: [TeamMCPToken]) {
        let data = try await request(method: "GET", path: "/api/v1/auth/mcp-tokens")
        let r = try JSONDecoder().decode(MCPTokensResp.self, from: data)
        return (r.mcp_endpoint, r.tokens)
    }

    public static func createMCPToken(name: String) async throws -> (plain: String, info: TeamMCPToken) {
        let data = try await request(method: "POST", path: "/api/v1/auth/mcp-tokens", body: ["name": name])
        let r = try JSONDecoder().decode(CreateMCPTokenResp.self, from: data)
        return (r.token, r.token_info)
    }

    public static func revokeMCPToken(id: String) async throws {
        _ = try await request(method: "DELETE", path: "/api/v1/auth/mcp-tokens/\(id)")
    }

    public static func submitOrganizeJob(payload: [String: Any]) async throws -> [String: Any] {
        let data = try await request(method: "POST", path: "/api/v1/organize/jobs", body: payload)
        return (try JSONSerialization.jsonObject(with: data) as? [String: Any]) ?? [:]
    }

    public static func getOrganizeJob(jobID: String) async throws -> [String: Any] {
        let data = try await request(method: "GET", path: "/api/v1/organize/jobs/\(jobID)")
        return (try JSONSerialization.jsonObject(with: data) as? [String: Any]) ?? [:]
    }

    public static func finalizeVoiceAsset(payload: [String: Any]) async throws {
        _ = try await request(method: "POST", path: "/api/v1/assets/voice/finalize", body: payload)
    }

    // MARK: Cloud Voice Assets & Two-Tier Vocabulary

    public static func listVoiceAssets(
        sourceType: String = "dictation",
        afterUpdatedAt: String? = nil,
        includeDeleted: Bool = true,
        page: Int = 1,
        pageSize: Int = 100
    ) async throws -> (assets: [TeamVoiceAsset], total: Int, serverTime: String?) {
        var qs = [
            "source_type=\(sourceType.addingPercentEncoding(withAllowedCharacters: .urlQueryAllowed) ?? sourceType)",
            "include_deleted=\(includeDeleted ? "true" : "false")",
            "page=\(page)",
            "page_size=\(pageSize)",
        ]
        if let after = afterUpdatedAt, !after.isEmpty {
            let enc = after.addingPercentEncoding(withAllowedCharacters: .urlQueryAllowed) ?? after
            qs.append("after_updated_at=\(enc)")
        }
        let data = try await request(method: "GET", path: "/api/v1/assets/voice?" + qs.joined(separator: "&"))
        let resp = try JSONDecoder().decode(VoiceAssetsResp.self, from: data)
        return (resp.assets ?? [], resp.total ?? 0, resp.server_time)
    }

    public static func voiceAssetAudioURL(takeID: String) async throws -> URL {
        let enc = takeID.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? takeID
        let data = try await request(method: "GET", path: "/api/v1/assets/voice/\(enc)/audio-url")
        let resp = try JSONDecoder().decode(AudioURLResp.self, from: data)
        guard let url = URL(string: resp.download_url) else { throw TeamAPIError.invalidURL }
        return url
    }

    public static func deleteVoiceAsset(takeID: String) async throws {
        let enc = takeID.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? takeID
        _ = try await request(method: "DELETE", path: "/api/v1/assets/voice/\(enc)", timeout: 30)
    }

    private struct VoiceAssetResp: Decodable { let asset: TeamVoiceAsset? }

    /// Moves one of my dictations into a project, or to Unassigned when `projectID` is nil. Only the speaker can move a
    /// dictation; the server refuses a project I can't add to (403).
    public static func moveVoiceAsset(takeID: String, projectID: String?) async throws -> TeamVoiceAsset? {
        let enc = takeID.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? takeID
        let data = try await request(method: "PATCH", path: "/api/v1/assets/voice/\(enc)", body: [
            "project_id": projectID.map { $0 as Any } ?? NSNull(),
        ], timeout: 30)
        return (try? JSONDecoder().decode(VoiceAssetResp.self, from: data))?.asset
    }

    public static func batchDeleteVoiceAssets(takeIDs: [String]) async throws {
        _ = try await request(method: "POST", path: "/api/v1/assets/voice/batch-delete", body: [
            "take_ids": takeIDs,
        ], timeout: 30)
    }

    public static func vocabulary(userID: String, terms: [[String: Any]] = [], importing: Bool = false) async throws -> TeamVocabSyncResponse {
        let method = importing ? "POST" : terms.isEmpty ? "GET" : "PATCH"
        let data = try await request(method: method, path: importing ? "/api/v1/vocab/import" : "/api/v1/vocab/words",
                                     body: method == "GET" ? nil : ["user_id": userID, "terms": terms])
        return try JSONDecoder().decode(TeamVocabSyncResponse.self, from: data)
    }
}
