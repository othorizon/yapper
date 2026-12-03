import Foundation
import BlurtCore

/// Typed async HTTP client for Blurt Cloud Team Server (Projects, Items, 2-level ACL Shares, Cloud Organize, MCP Tokens).
public enum TeamAPI {
    private static func request(method: String, path: String, body: [String: Any]? = nil) async throws -> Data {
        let bodyData = try body.map { try JSONSerialization.data(withJSONObject: $0) }
        var creds = try await TeamAuthStore.shared.ensureFreshCredentials()
        for attempt in 0..<2 {
            guard let url = URL(string: creds.serverURL + path) else {
                throw NSError(domain: "BlurtTeamAPI", code: 400, userInfo: [NSLocalizedDescriptionKey: "Invalid server URL"])
            }
            var req = URLRequest(url: url)
            req.httpMethod = method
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
            guard (200...299).contains(status) else {
                let msg = (try? JSONSerialization.jsonObject(with: data) as? [String: Any])?["error"] as? String ?? "Request failed"
                throw NSError(domain: "BlurtTeamAPI", code: status, userInfo: [NSLocalizedDescriptionKey: msg])
            }
            return data
        }
        throw NSError(domain: "BlurtTeamAPI", code: 401, userInfo: [NSLocalizedDescriptionKey: "Unauthorized"])
    }

    private struct MembersResp: Decodable { let members: [TeamMember] }
    private struct ProjectsResp: Decodable { let projects: [TeamProject] }
    private struct ProjectResp: Decodable { let project: TeamProject }
    private struct ItemsResp: Decodable { let items: [TeamItem] }
    private struct ItemResp: Decodable { let item: TeamItem }
    private struct SharesResp: Decodable { let shares: [TeamShare] }
    private struct MCPTokensResp: Decodable { let mcp_endpoint: String; let tokens: [TeamMCPToken] }
    private struct CreateMCPTokenResp: Decodable { let token: String; let token_info: TeamMCPToken }

    public static func listMembers() async throws -> [TeamMember] {
        let data = try await request(method: "GET", path: "/api/v1/team/members")
        return try JSONDecoder().decode(MembersResp.self, from: data).members
    }

    public static func listProjects() async throws -> [TeamProject] {
        let data = try await request(method: "GET", path: "/api/v1/projects")
        return try JSONDecoder().decode(ProjectsResp.self, from: data).projects
    }

    public static func createProject(name: String, key: String = "", description: String = "") async throws -> TeamProject {
        let data = try await request(method: "POST", path: "/api/v1/projects", body: [
            "name": name, "key": key, "description": description,
        ])
        return try JSONDecoder().decode(ProjectResp.self, from: data).project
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

    public static func listItems(scope: String = "all", projectID: String? = nil) async throws -> [TeamItem] {
        var qs = ["scope=\(scope)"]
        if let pid = projectID, !pid.isEmpty { qs.append("project_id=\(pid)") }
        let data = try await request(method: "GET", path: "/api/v1/items?" + qs.joined(separator: "&"))
        return try JSONDecoder().decode(ItemsResp.self, from: data).items
    }

    public static func createItem(projectID: String?, title: String, kind: String = "task", bodyMD: String = "") async throws -> TeamItem {
        var body: [String: Any] = ["title": title, "kind": kind, "body_md": bodyMD]
        if let pid = projectID, !pid.isEmpty, pid != "inbox" { body["project_id"] = pid }
        let data = try await request(method: "POST", path: "/api/v1/items", body: body)
        return try JSONDecoder().decode(ItemResp.self, from: data).item
    }

    public static func updateItemState(itemID: String, state: String, expectedVersion: Int) async throws -> TeamItem {
        let data = try await request(method: "PATCH", path: "/api/v1/items/\(itemID)", body: [
            "state": state, "expected_version": expectedVersion,
        ])
        return try JSONDecoder().decode(ItemResp.self, from: data).item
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

    public static func finalizeVoiceAsset(payload: [String: Any]) async throws {
        _ = try await request(method: "POST", path: "/api/v1/assets/voice/finalize", body: payload)
    }
}
