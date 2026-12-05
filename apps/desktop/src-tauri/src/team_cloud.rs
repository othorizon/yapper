//! Team Server REST client & Tauri commands for Cloud Projects, Collaborative Items (2-level ACL),
//! Cloud Handoff, OSS V4 Presigned Direct Upload/Download, Cloud Organize jobs, Voice Assets, and MCP Tokens.

use std::collections::HashMap;
use std::fs::{self, File};
use std::io::{Read, Seek, SeekFrom};
use std::path::{Path, PathBuf};
use std::time::Duration;

use reqwest::header::{HeaderMap, HeaderName, HeaderValue};
use serde_json::{json, Value};
use sha2::{Digest, Sha256};

use crate::team_auth;

#[derive(Debug, Clone)]
pub struct ApiError {
    pub status: u16,
    pub code: String,
    pub message: String,
}

impl std::fmt::Display for ApiError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "{}", self.message)
    }
}

impl From<ApiError> for String {
    fn from(e: ApiError) -> Self {
        e.message
    }
}

pub async fn request(method: reqwest::Method, path: &str, body: Option<Value>) -> Result<Value, ApiError> {
    let (status, out) = request_raw(method, path, body).await?;
    if !(200..300).contains(&status) {
        return Err(api_error_from(status, &out));
    }
    Ok(out)
}

fn api_error_from(status: u16, out: &Value) -> ApiError {
    let message = out["error"]
        .as_str()
        .filter(|s| !s.is_empty())
        .map(String::from)
        .unwrap_or_else(|| format!("Request failed (HTTP {status})"));
    let code = out["code"]
        .as_str()
        .filter(|s| !s.is_empty())
        .unwrap_or("server_error")
        .to_string();
    ApiError { status, code, message }
}

/// Sends an authenticated request and returns the HTTP status with the JSON body,
/// whether or not the status is a success. Network and sign-in failures are errors.
async fn request_raw(method: reqwest::Method, path: &str, body: Option<Value>) -> Result<(u16, Value), ApiError> {
    let mut creds = team_auth::ensure_access_token().await.map_err(|m| ApiError {
        status: 401,
        code: "not_signed_in".into(),
        message: m,
    })?;

    for attempt in 0..2 {
        let mut req = team_auth::http_client()
            .request(method.clone(), format!("{}{}", creds.0, path))
            .bearer_auth(&creds.1);
        if let Some(b) = &body {
            req = req.json(b);
        }
        let resp = req.send().await.map_err(|e| ApiError {
            status: 0,
            code: "network_error".into(),
            message: format!("team request failed: {e}"),
        })?;
        let status = resp.status();
        if status.as_u16() == 401 && attempt == 0 {
            creds = team_auth::ensure_access_token_with(true).await.map_err(|m| ApiError {
                status: 401,
                code: "unauthorized".into(),
                message: m,
            })?;
            continue;
        }
        let text = resp.text().await.unwrap_or_default();
        let out: Value = serde_json::from_str(&text).unwrap_or_else(|_| json!({}));
        return Ok((status.as_u16(), out));
    }

    Err(ApiError {
        status: 401,
        code: "unauthorized".into(),
        message: "Unauthorized".into(),
    })
}

async fn team_req(method: reqwest::Method, path: &str, body: Option<Value>) -> Result<Value, String> {
    request(method, path, body).await.map_err(String::from)
}

// ------------------------------------------------------------------ Native helpers (used by team_sync & handoff)

pub async fn list_members() -> Result<Vec<Value>, ApiError> {
    let out = request(reqwest::Method::GET, "/api/v1/team/members", None).await?;
    Ok(out["members"].as_array().cloned().unwrap_or_default())
}

pub async fn list_projects() -> Result<Vec<Value>, ApiError> {
    let out = request(reqwest::Method::GET, "/api/v1/projects", None).await?;
    Ok(out["projects"].as_array().cloned().unwrap_or_default())
}

pub async fn create_project(name: &str, key: &str, description: &str, visibility: &str) -> Result<Value, ApiError> {
    let out = request(
        reqwest::Method::POST,
        "/api/v1/projects",
        Some(json!({ "name": name, "key": key, "description": description, "visibility": visibility })),
    )
    .await?;
    Ok(out["project"].clone())
}

pub async fn update_project(id: &str, name: Option<&str>, description: Option<&str>) -> Result<Value, ApiError> {
    let mut body = serde_json::Map::new();
    if let Some(n) = name {
        body.insert("name".into(), json!(n));
    }
    if let Some(d) = description {
        body.insert("description".into(), json!(d));
    }
    let out = request(reqwest::Method::PATCH, &format!("/api/v1/projects/{id}"), Some(Value::Object(body))).await?;
    Ok(out["project"].clone())
}

/// Result of asking the server to change a project's visibility.
#[derive(Debug, Clone, PartialEq)]
pub enum VisibilityChange {
    /// Changed; the updated project.
    Changed(Value),
    /// The change would let more people see `affected` existing entries; resend with confirm.
    ConfirmRequired { affected: i64 },
}

/// Reads the server's answer to a visibility PATCH (owner only; widening needs `confirm`).
pub fn visibility_change_from(status: u16, out: &Value) -> Result<VisibilityChange, ApiError> {
    if (200..300).contains(&status) {
        return Ok(VisibilityChange::Changed(out["project"].clone()));
    }
    if status == 409 && out["code"].as_str() == Some("confirm_required") {
        return Ok(VisibilityChange::ConfirmRequired {
            affected: out["affected"].as_i64().unwrap_or(0),
        });
    }
    Err(api_error_from(status, out))
}

/// Sets a project's visibility: "public" | "invite_only" | "private".
pub async fn set_project_visibility(id: &str, visibility: &str, confirm: bool) -> Result<VisibilityChange, ApiError> {
    let mut body = json!({ "visibility": visibility });
    if confirm {
        body["confirm"] = json!(true);
    }
    let (status, out) = request_raw(reqwest::Method::PATCH, &format!("/api/v1/projects/{id}"), Some(body)).await?;
    visibility_change_from(status, &out)
}

pub async fn delete_project(id: &str) -> Result<(), ApiError> {
    let _ = request(reqwest::Method::DELETE, &format!("/api/v1/projects/{id}"), None).await?;
    Ok(())
}

pub async fn list_items(
    scope: Option<&str>,
    project_id: Option<&str>,
    query: Option<&str>,
    include_discarded: bool,
    limit: Option<usize>,
) -> Result<Vec<Value>, ApiError> {
    let mut url = url::Url::parse("http://placeholder/api/v1/items").unwrap();
    {
        let mut pairs = url.query_pairs_mut();
        if let Some(s) = scope.filter(|s| !s.is_empty()) {
            pairs.append_pair("scope", s);
        }
        if let Some(p) = project_id.filter(|s| !s.is_empty()) {
            pairs.append_pair("project_id", p);
        }
        if let Some(q) = query.filter(|s| !s.is_empty()) {
            pairs.append_pair("query", q);
        }
        if include_discarded {
            pairs.append_pair("include_discarded", "true");
        }
        if let Some(l) = limit.filter(|&l| l > 0) {
            pairs.append_pair("limit", &l.to_string());
        }
    }
    let path = match url.query() {
        Some(q) if !q.is_empty() => format!("/api/v1/items?{q}"),
        _ => "/api/v1/items".to_string(),
    };
    let out = request(reqwest::Method::GET, &path, None).await?;
    Ok(out["items"].as_array().cloned().unwrap_or_default())
}

pub async fn get_item(id: &str) -> Result<Value, ApiError> {
    let out = request(reqwest::Method::GET, &format!("/api/v1/items/{id}"), None).await?;
    Ok(out["item"].clone())
}

pub async fn create_item(payload: Value) -> Result<Value, ApiError> {
    let out = request(reqwest::Method::POST, "/api/v1/items", Some(payload)).await?;
    Ok(out["item"].clone())
}

pub async fn update_item(id: &str, payload: Value) -> Result<Value, ApiError> {
    let out = request(reqwest::Method::PATCH, &format!("/api/v1/items/{id}"), Some(payload)).await?;
    Ok(out["item"].clone())
}

pub async fn create_handoff(item_ids: &[String], lang: &str, mark: bool, ttl_minutes: Option<u32>) -> Result<Value, ApiError> {
    let mut body = json!({
        "item_ids": item_ids,
        "lang": lang,
        "mark": mark,
    });
    if let Some(ttl) = ttl_minutes.filter(|&t| t > 0) {
        body["ttl_minutes"] = json!(ttl);
    }
    request(reqwest::Method::POST, "/api/v1/handoff", Some(body)).await
}

pub async fn submit_organize_job(payload: Value) -> Result<Value, ApiError> {
    request(reqwest::Method::POST, "/api/v1/organize/jobs", Some(payload)).await
}

pub async fn get_organize_job(id: &str) -> Result<Value, ApiError> {
    request(reqwest::Method::GET, &format!("/api/v1/organize/jobs/{id}"), None).await
}

// ------------------------------------------------------------------ Direct OSS V4 Presigned Upload / Download

#[derive(Debug, Clone)]
pub struct UploadedFile {
    pub file_id: String,
    pub object_key: String,
    pub sha256: String,
    pub size_bytes: u64,
    pub deduplicated: bool,
}

pub fn sha256_hex(path: &Path) -> Result<String, ApiError> {
    let mut f = File::open(path).map_err(|e| ApiError {
        status: 0,
        code: "file_unreadable".into(),
        message: format!("Cannot read {}: {e}", path.display()),
    })?;
    let mut hasher = Sha256::new();
    let mut buf = vec![0u8; 256 * 1024];
    loop {
        let n = f.read(&mut buf).map_err(|e| ApiError {
            status: 0,
            code: "file_unreadable".into(),
            message: format!("Cannot read {}: {e}", path.display()),
        })?;
        if n == 0 {
            break;
        }
        hasher.update(&buf[..n]);
    }
    let digest = hasher.finalize();
    Ok(digest.iter().map(|b| format!("{b:02x}")).collect())
}

pub fn mime_type_for(path: &Path) -> &'static str {
    match path
        .extension()
        .and_then(|s| s.to_str())
        .map(|s| s.to_ascii_lowercase())
        .as_deref()
    {
        Some("png") => "image/png",
        Some("jpg" | "jpeg") => "image/jpeg",
        Some("webp") => "image/webp",
        Some("gif") => "image/gif",
        Some("bmp") => "image/bmp",
        Some("svg") => "image/svg+xml",
        Some("wav") => "audio/wav",
        Some("m4a") => "audio/mp4",
        Some("mp3") => "audio/mpeg",
        Some("ogg") => "audio/ogg",
        Some("opus") => "audio/opus",
        Some("mp4") => "video/mp4",
        Some("mov") => "video/quicktime",
        Some("webm") => "video/webm",
        Some("pdf") => "application/pdf",
        Some("md") => "text/markdown; charset=utf-8",
        Some("txt") => "text/plain; charset=utf-8",
        Some("json") => "application/json",
        _ => "application/octet-stream",
    }
}

fn oss_client() -> reqwest::Client {
    static CLIENT: std::sync::OnceLock<reqwest::Client> = std::sync::OnceLock::new();
    CLIENT
        .get_or_init(|| {
            reqwest::Client::builder()
                .timeout(Duration::from_secs(180))
                .build()
                .expect("build oss reqwest client")
        })
        .clone()
}

async fn put_presigned(url: &str, data: Vec<u8>, headers: &HashMap<String, String>) -> Result<String, ApiError> {
    let mut hmap = HeaderMap::new();
    for (k, v) in headers {
        if let (Ok(hn), Ok(hv)) = (HeaderName::from_bytes(k.as_bytes()), HeaderValue::from_str(v)) {
            hmap.insert(hn, hv);
        }
    }
    let resp = oss_client()
        .put(url)
        .headers(hmap)
        .body(data)
        .send()
        .await
        .map_err(|e| ApiError {
            status: 0,
            code: "oss_upload_failed".into(),
            message: format!("OSS upload failed: {e}"),
        })?;
    let status = resp.status();
    if !status.is_success() {
        return Err(ApiError {
            status: status.as_u16(),
            code: "oss_upload_failed".into(),
            message: format!("OSS upload HTTP {}", status.as_u16()),
        });
    }
    let etag = resp
        .headers()
        .get("etag")
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .trim_matches(|c| c == '"' || c == ' ')
        .to_string();
    Ok(etag)
}

/// Upload a local file directly to Alibaba Cloud OSS via server-issued V4 presigned PUT URL(s) and commit it.
pub async fn upload_file_direct(path: &Path, category: &str) -> Result<UploadedFile, ApiError> {
    let meta = fs::metadata(path).map_err(|e| ApiError {
        status: 0,
        code: "file_unreadable".into(),
        message: format!("Cannot inspect {}: {e}", path.display()),
    })?;
    if !meta.is_file() {
        return Err(ApiError {
            status: 0,
            code: "file_unreadable".into(),
            message: format!("Not a regular file: {}", path.display()),
        });
    }
    let size_bytes = meta.len();
    let sha = sha256_hex(path)?;
    let content_type = mime_type_for(path);
    let filename = path
        .file_name()
        .and_then(|s| s.to_str())
        .unwrap_or("attachment")
        .to_string();

    let pre = request(
        reqwest::Method::POST,
        "/api/v1/storage/presign-upload",
        Some(json!({
            "category": category,
            "filename": filename,
            "content_type": content_type,
            "size_bytes": size_bytes,
            "sha256": sha,
            "local_meta": {},
        })),
    )
    .await?;

    let file_id = pre["file_id"]
        .as_str()
        .filter(|s| !s.is_empty())
        .ok_or_else(|| ApiError {
            status: 500,
            code: "presign_failed".into(),
            message: "Invalid presign-upload response (missing file_id)".into(),
        })?
        .to_string();
    let object_key = pre["object_key"].as_str().unwrap_or("").to_string();
    if pre["deduplicated"].as_bool() == Some(true) {
        return Ok(UploadedFile {
            file_id,
            object_key,
            sha256: sha,
            size_bytes,
            deduplicated: true,
        });
    }

    let mode = pre["mode"].as_str().unwrap_or("single");
    if mode == "multipart" {
        let parts = pre["parts"].as_array().cloned().unwrap_or_default();
        let mut f = File::open(path).map_err(|e| ApiError {
            status: 0,
            code: "file_unreadable".into(),
            message: format!("Cannot open {}: {e}", path.display()),
        })?;
        let mut completed = Vec::new();
        for p in parts {
            let Some(part_num) = p["part_number"].as_u64() else { continue };
            let Some(offset) = p["offset"].as_u64() else { continue };
            let Some(part_size) = p["size"].as_u64() else { continue };
            let Some(put_url) = p["upload_url"].as_str() else { continue };
            f.seek(SeekFrom::Start(offset)).map_err(|e| ApiError {
                status: 0,
                code: "file_unreadable".into(),
                message: format!("Seek failed: {e}"),
            })?;
            let mut chunk = vec![0u8; part_size as usize];
            f.read_exact(&mut chunk).map_err(|e| ApiError {
                status: 0,
                code: "file_unreadable".into(),
                message: format!("Read part failed: {e}"),
            })?;
            let etag = put_presigned(put_url, chunk, &HashMap::new()).await?;
            completed.push(json!({ "part_number": part_num, "etag": etag }));
        }
        let _ = request(
            reqwest::Method::POST,
            "/api/v1/storage/commit",
            Some(json!({
                "file_id": file_id,
                "size_bytes": size_bytes,
                "parts": completed,
            })),
        )
        .await?;
    } else {
        let put_url = pre["upload_url"]
            .as_str()
            .filter(|s| !s.is_empty())
            .ok_or_else(|| ApiError {
                status: 500,
                code: "presign_failed".into(),
                message: "Missing upload_url in presign response".into(),
            })?;
        let raw = fs::read(path).map_err(|e| ApiError {
            status: 0,
            code: "file_unreadable".into(),
            message: format!("Read failed: {e}"),
        })?;
        let mut headers = HashMap::new();
        if let Some(obj) = pre["headers"].as_object() {
            for (k, v) in obj {
                if let Some(vs) = v.as_str() {
                    headers.insert(k.clone(), vs.to_string());
                }
            }
        }
        if headers.is_empty() {
            headers.insert("Content-Type".into(), content_type.into());
        }
        let etag = put_presigned(put_url, raw, &headers).await?;
        let _ = request(
            reqwest::Method::POST,
            "/api/v1/storage/commit",
            Some(json!({
                "file_id": file_id,
                "etag": etag,
                "size_bytes": size_bytes,
            })),
        )
        .await?;
    }

    Ok(UploadedFile {
        file_id,
        object_key,
        sha256: sha,
        size_bytes,
        deduplicated: false,
    })
}

/// Obtain a short-lived presigned GET URL for a committed OSS file (enforced by server ACL).
pub async fn presign_download_url(file_id: &str) -> Result<String, ApiError> {
    let mut u = url::Url::parse("http://placeholder/api/v1/storage/presign-download").unwrap();
    u.query_pairs_mut().append_pair("file_id", file_id);
    let path = format!("/api/v1/storage/presign-download?{}", u.query().unwrap_or(""));
    let info = request(reqwest::Method::GET, &path, None).await?;
    info["download_url"]
        .as_str()
        .filter(|s| !s.is_empty())
        .map(str::to_owned)
        .ok_or_else(|| ApiError {
            status: 500,
            code: "presign_download_failed".into(),
            message: "Missing download_url".into(),
        })
}

/// Download a committed OSS file to a local cache path via presigned GET URL.
pub async fn download_file(file_id: &str, dest: &Path) -> Result<PathBuf, ApiError> {
    let dl_url = presign_download_url(file_id).await?;

    let resp = oss_client().get(&dl_url).send().await.map_err(|e| ApiError {
        status: 0,
        code: "download_failed".into(),
        message: format!("Download failed: {e}"),
    })?;
    let status = resp.status();
    if !status.is_success() {
        return Err(ApiError {
            status: status.as_u16(),
            code: "download_failed".into(),
            message: format!("Download failed (HTTP {})", status.as_u16()),
        });
    }
    let bytes = resp.bytes().await.map_err(|e| ApiError {
        status: 0,
        code: "download_failed".into(),
        message: format!("Download body error: {e}"),
    })?;
    if let Some(dir) = dest.parent() {
        let _ = fs::create_dir_all(dir);
    }
    let tmp = dest.with_extension(format!("tmp.{}", std::process::id()));
    fs::write(&tmp, &bytes).map_err(|e| ApiError {
        status: 0,
        code: "write_failed".into(),
        message: format!("Write failed: {e}"),
    })?;
    let _ = fs::remove_file(dest);
    fs::rename(&tmp, dest).map_err(|e| ApiError {
        status: 0,
        code: "write_failed".into(),
        message: format!("Rename failed: {e}"),
    })?;
    Ok(dest.to_path_buf())
}

// ------------------------------------------------------------------ Tauri commands

#[tauri::command]
pub async fn team_members_list() -> Result<Value, String> {
    team_req(reqwest::Method::GET, "/api/v1/team/members", None).await
}

#[tauri::command]
pub async fn team_projects_list() -> Result<Value, String> {
    team_req(reqwest::Method::GET, "/api/v1/projects", None).await
}

#[tauri::command]
pub async fn team_projects_create(
    name: String,
    key: Option<String>,
    description: Option<String>,
    visibility: Option<String>,
) -> Result<Value, String> {
    team_req(
        reqwest::Method::POST,
        "/api/v1/projects",
        Some(json!({
            "name": name,
            "key": key.unwrap_or_default(),
            "description": description.unwrap_or_default(),
            "visibility": visibility.unwrap_or_else(|| "private".into()),
        })),
    )
    .await
}

#[tauri::command]
pub async fn team_projects_update(id: String, name: Option<String>, description: Option<String>) -> Result<Value, String> {
    update_project(&id, name.as_deref(), description.as_deref())
        .await
        .map(|p| json!({ "project": p }))
        .map_err(String::from)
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
pub async fn team_items_list(
    scope: Option<String>,
    project_id: Option<String>,
    query: Option<String>,
    include_discarded: Option<bool>,
    limit: Option<usize>,
) -> Result<Value, String> {
    let items = list_items(
        scope.as_deref(),
        project_id.as_deref(),
        query.as_deref(),
        include_discarded.unwrap_or(false),
        limit,
    )
    .await
    .map_err(String::from)?;
    Ok(json!({ "items": items }))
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

pub async fn finalize_voice_asset(payload: Value) -> Result<Value, ApiError> {
    request(reqwest::Method::POST, "/api/v1/assets/voice/finalize", Some(payload)).await
}

pub async fn memory_prefs_get() -> Result<Value, ApiError> {
    let resp = request(reqwest::Method::GET, "/api/v1/memory/prefs", None).await?;
    crate::dictation::memory_prefs::update_from_server_response(&resp);
    Ok(resp)
}

pub async fn memory_prefs_update(payload: Value) -> Result<Value, ApiError> {
    let resp = request(reqwest::Method::PUT, "/api/v1/memory/prefs", Some(payload)).await?;
    crate::dictation::memory_prefs::update_from_server_response(&resp);
    Ok(resp)
}

pub(crate) fn uri_encode(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for b in s.bytes() {
        match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => out.push(b as char),
            _ => out.push_str(&format!("%{b:02X}")),
        }
    }
    out
}

pub async fn voice_assets_list(
    source_type: Option<&str>,
    after_updated_at: Option<&str>,
    include_deleted: bool,
    page_size: usize,
) -> Result<Value, ApiError> {
    let mut qs = vec![format!("page_size={}", page_size.clamp(1, 500))];
    if let Some(st) = source_type.map(str::trim).filter(|s| !s.is_empty()) {
        qs.push(format!("source_type={}", uri_encode(st)));
    }
    if let Some(after) = after_updated_at.map(str::trim).filter(|s| !s.is_empty()) {
        qs.push(format!("after_updated_at={}", uri_encode(after)));
    }
    if include_deleted {
        qs.push("include_deleted=true".into());
    }
    let path = format!("/api/v1/assets/voice?{}", qs.join("&"));
    request(reqwest::Method::GET, &path, None).await
}

pub async fn voice_asset_audio_url(take_id: &str) -> Result<Value, ApiError> {
    let path = format!("/api/v1/assets/voice/{}/audio-url", uri_encode(take_id.trim()));
    request(reqwest::Method::GET, &path, None).await
}

pub async fn voice_asset_set_visibility(take_id: &str, team_eligible: bool) -> Result<Value, ApiError> {
    let path = format!("/api/v1/assets/voice/{}", uri_encode(take_id.trim()));
    request(reqwest::Method::PATCH, &path, Some(json!({ "team_eligible": team_eligible }))).await
}

pub async fn voice_asset_delete(take_id: &str) -> Result<Value, ApiError> {
    let path = format!("/api/v1/assets/voice/{}", uri_encode(take_id.trim()));
    request(reqwest::Method::DELETE, &path, None).await
}

pub async fn voice_assets_batch_delete(take_ids: &[String]) -> Result<Value, ApiError> {
    request(
        reqwest::Method::POST,
        "/api/v1/assets/voice/batch-delete",
        Some(json!({ "take_ids": take_ids })),
    )
    .await
}

pub async fn vocab_sync(payload: Value) -> Result<Value, ApiError> {
    request(reqwest::Method::POST, "/api/v1/vocab/sync", Some(payload)).await
}

#[tauri::command]
pub async fn team_memory_prefs_get() -> Result<Value, String> {
    if !crate::team_auth::is_signed_in() || crate::team_auth::gate_bypassed() {
        return Ok(json!({ "ok": true, "prefs": crate::dictation::memory_prefs::current() }));
    }
    memory_prefs_get().await.map_err(|e| e.message)
}

#[tauri::command]
pub async fn team_memory_prefs_update(payload: Value) -> Result<Value, String> {
    if !crate::team_auth::is_signed_in() || crate::team_auth::gate_bypassed() {
        let mut cur = crate::dictation::memory_prefs::current();
        if let Some(v) = payload.get("share_dictation_to_team").and_then(Value::as_bool) {
            cur.share_dictation_to_team = v;
        }
        if let Some(arr) = payload.get("excluded_apps") {
            if let Ok(apps) = serde_json::from_value(arr.clone()) {
                cur.excluded_apps = apps;
            }
        }
        crate::dictation::memory_prefs::save_local(&cur);
        return Ok(json!({ "ok": true, "prefs": cur }));
    }
    memory_prefs_update(payload).await.map_err(|e| e.message)
}

#[tauri::command]
pub async fn team_voice_audio_url(take_id: String) -> Result<Value, String> {
    voice_asset_audio_url(&take_id).await.map_err(|e| e.message)
}

#[tauri::command]
pub async fn team_voice_set_visibility(take_id: String, team_eligible: bool) -> Result<Value, String> {
    voice_asset_set_visibility(&take_id, team_eligible)
        .await
        .map_err(|e| e.message)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn visibility_change_reads_the_servers_answer() {
        let done = visibility_change_from(200, &json!({ "ok": true, "project": { "id": "p1", "visibility": "public" } })).unwrap();
        assert_eq!(done, VisibilityChange::Changed(json!({ "id": "p1", "visibility": "public" })));

        let ask = visibility_change_from(
            409,
            &json!({ "ok": false, "code": "confirm_required", "error": "confirm required", "affected": 12 }),
        )
        .unwrap();
        assert_eq!(ask, VisibilityChange::ConfirmRequired { affected: 12 });

        let denied = visibility_change_from(403, &json!({ "ok": false, "code": "forbidden", "error": "permission denied" })).unwrap_err();
        assert_eq!((denied.status, denied.code.as_str(), denied.message.as_str()), (403, "forbidden", "permission denied"));

        // Another 409 is an error, not a confirmation.
        let conflict = visibility_change_from(409, &json!({ "code": "version_conflict", "error": "conflict" })).unwrap_err();
        assert_eq!(conflict.code, "version_conflict");
    }
}
