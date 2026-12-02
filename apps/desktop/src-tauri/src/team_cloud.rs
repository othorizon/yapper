//! Team Server REST commands for Cloud Projects, Collaborative Items (2-level ACL),
//! Cloud Organize jobs, Voice Asset finalization, and Personal MCP Tokens.

use serde_json::{json, Value};

use crate::team_auth;

async fn team_req(method: reqwest::Method, path: &str, body: Option<Value>) -> Result<Value, String> {
    let (server_url, token) = team_auth::ensure_access_token().await?;
    let mut req = team_auth::http_client()
        .request(method, format!("{server_url}{path}"))
        .bearer_auth(token);
    if let Some(b) = body {
        req = req.json(&b);
    }
    let resp = req.send().await.map_err(|e| format!("team request failed: {e}"))?;
    let status = resp.status();
    let out: Value = resp.json().await.map_err(|e| format!("decode response: {e}"))?;
    if !status.is_success() {
        return Err(out["error"].as_str().unwrap_or("request failed").to_string());
    }
    Ok(out)
}

#[tauri::command]
pub async fn team_members_list() -> Result<Value, String> {
    team_req(reqwest::Method::GET, "/api/v1/team/members", None).await
}

#[tauri::command]
pub async fn team_projects_list() -> Result<Value, String> {
    team_req(reqwest::Method::GET, "/api/v1/projects", None).await
}

#[tauri::command]
pub async fn team_projects_create(name: String, key: Option<String>, description: Option<String>) -> Result<Value, String> {
    team_req(
        reqwest::Method::POST,
        "/api/v1/projects",
        Some(json!({ "name": name, "key": key.unwrap_or_default(), "description": description.unwrap_or_default() })),
    )
    .await
}

#[tauri::command]
pub async fn team_projects_delete(id: String) -> Result<Value, String> {
    team_req(reqwest::Method::DELETE, &format!("/api/v1/projects/{id}"), None).await
}

#[tauri::command]
pub async fn team_project_shares_list(id: String) -> Result<Value, String> {
    team_req(reqwest::Method::GET, &format!("/api/v1/projects/{id}/shares"), None).await
}

#[tauri::command]
pub async fn team_project_shares_set(id: String, target_user_id: String, permission: String) -> Result<Value, String> {
    team_req(
        reqwest::Method::PUT,
        &format!("/api/v1/projects/{id}/shares"),
        Some(json!({ "target_user_id": target_user_id, "permission": permission })),
    )
    .await
}

#[tauri::command]
pub async fn team_project_shares_remove(id: String, target_user_id: String) -> Result<Value, String> {
    team_req(
        reqwest::Method::DELETE,
        &format!("/api/v1/projects/{id}/shares/{target_user_id}"),
        None,
    )
    .await
}

#[tauri::command]
pub async fn team_items_list(scope: Option<String>, project_id: Option<String>, query: Option<String>) -> Result<Value, String> {
    let mut url = url::Url::parse("http://placeholder/api/v1/items").unwrap();
    {
        let mut pairs = url.query_pairs_mut();
        if let Some(s) = scope.filter(|s| !s.is_empty()) {
            pairs.append_pair("scope", &s);
        }
        if let Some(p) = project_id.filter(|s| !s.is_empty()) {
            pairs.append_pair("project_id", &p);
        }
        if let Some(q) = query.filter(|s| !s.is_empty()) {
            pairs.append_pair("query", &q);
        }
    }
    let path = match url.query() {
        Some(q) if !q.is_empty() => format!("/api/v1/items?{q}"),
        _ => "/api/v1/items".to_string(),
    };
    team_req(reqwest::Method::GET, &path, None).await
}

#[tauri::command]
pub async fn team_items_create(payload: Value) -> Result<Value, String> {
    team_req(reqwest::Method::POST, "/api/v1/items", Some(payload)).await
}

#[tauri::command]
pub async fn team_items_update(id: String, payload: Value) -> Result<Value, String> {
    team_req(reqwest::Method::PATCH, &format!("/api/v1/items/{id}"), Some(payload)).await
}

#[tauri::command]
pub async fn team_items_delete(id: String) -> Result<Value, String> {
    team_req(reqwest::Method::DELETE, &format!("/api/v1/items/{id}"), None).await
}

#[tauri::command]
pub async fn team_item_shares_list(id: String) -> Result<Value, String> {
    team_req(reqwest::Method::GET, &format!("/api/v1/items/{id}/shares"), None).await
}

#[tauri::command]
pub async fn team_item_shares_set(id: String, target_user_id: String, permission: String) -> Result<Value, String> {
    team_req(
        reqwest::Method::PUT,
        &format!("/api/v1/items/{id}/shares"),
        Some(json!({ "target_user_id": target_user_id, "permission": permission })),
    )
    .await
}

#[tauri::command]
pub async fn team_item_shares_remove(id: String, target_user_id: String) -> Result<Value, String> {
    team_req(
        reqwest::Method::DELETE,
        &format!("/api/v1/items/{id}/shares/{target_user_id}"),
        None,
    )
    .await
}

#[tauri::command]
pub async fn team_organize_submit(payload: Value) -> Result<Value, String> {
    team_req(reqwest::Method::POST, "/api/v1/organize/jobs", Some(payload)).await
}

#[tauri::command]
pub async fn team_organize_status(id: String) -> Result<Value, String> {
    team_req(reqwest::Method::GET, &format!("/api/v1/organize/jobs/{id}"), None).await
}

#[tauri::command]
pub async fn team_mcp_tokens_list() -> Result<Value, String> {
    team_req(reqwest::Method::GET, "/api/v1/auth/mcp-tokens", None).await
}

#[tauri::command]
pub async fn team_mcp_tokens_create(name: String) -> Result<Value, String> {
    team_req(reqwest::Method::POST, "/api/v1/auth/mcp-tokens", Some(json!({ "name": name }))).await
}

#[tauri::command]
pub async fn team_mcp_tokens_revoke(id: String) -> Result<Value, String> {
    team_req(reqwest::Method::DELETE, &format!("/api/v1/auth/mcp-tokens/{id}"), None).await
}

#[tauri::command]
pub async fn team_voice_finalize(payload: Value) -> Result<Value, String> {
    team_req(reqwest::Method::POST, "/api/v1/assets/voice/finalize", Some(payload)).await
}
