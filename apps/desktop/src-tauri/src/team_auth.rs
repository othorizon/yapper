//! Yapper Team Cloud authentication (EAT Portal OIDC PKCE loopback relay + rotating refresh token + optional dev login).
//!
//! Refresh tokens are persisted in the OS secret store (Windows Credential Manager / Linux Secret Service via
//! `dictation::cloud::store_secret`). Access tokens and `/api/v1/bootstrap` payloads live in memory, refresh
//! proactively before expiry, and recycle the warm speech server (`dictation::server::invalidate_speech`) on rotation.

use std::io::{BufRead, BufReader, Write};
use std::net::TcpListener;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, OnceLock, RwLock};
use std::time::{Duration, Instant};

use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use chrono::{DateTime, Utc};
use rand::RngCore;
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use sha2::{Digest, Sha256};
use tauri::{AppHandle, Emitter};
use tauri_plugin_opener::OpenerExt;

use crate::dictation::cloud as secret_store;
use crate::{app_log, hotkeys, mainwin, settings, tray};

const SECRET_REFRESH_KEY: &str = "team-refresh-token";
const REFRESH_LEAD_SECS: i64 = 180;
const ACCESS_TTL_FALLBACK_SECS: u64 = 15 * 60;
const OIDC_TIMEOUT_SECS: u64 = 180;

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct TeamModelDefaults {
    pub asr: String,
    pub polish: String,
    pub translate: String,
    pub vision: String,
}

#[derive(Clone, Debug)]
struct SessionState {
    server_url: String,
    access_token: String,
    expires_at: DateTime<Utc>,
    bootstrap: Value,
    defaults: TeamModelDefaults,
    user_prefix: String,
}

fn state_lock() -> &'static RwLock<Option<SessionState>> {
    static STATE: OnceLock<RwLock<Option<SessionState>>> = OnceLock::new();
    STATE.get_or_init(|| RwLock::new(None))
}

fn app_slot() -> &'static OnceLock<AppHandle> {
    static APP: OnceLock<AppHandle> = OnceLock::new();
    &APP
}

fn refresh_mutex() -> &'static tokio::sync::Mutex<()> {
    static GATE: OnceLock<tokio::sync::Mutex<()>> = OnceLock::new();
    GATE.get_or_init(|| tokio::sync::Mutex::new(()))
}

fn oidc_cancel_slot() -> &'static Mutex<Option<Arc<AtomicBool>>> {
    static CANCEL: OnceLock<Mutex<Option<Arc<AtomicBool>>>> = OnceLock::new();
    CANCEL.get_or_init(|| Mutex::new(None))
}

static RESTORING: AtomicBool = AtomicBool::new(false);

pub fn http_client() -> reqwest::Client {
    static CLIENT: OnceLock<reqwest::Client> = OnceLock::new();
    CLIENT
        .get_or_init(|| {
            reqwest::Client::builder()
                .timeout(Duration::from_secs(60))
                .build()
                .expect("build reqwest client")
        })
        .clone()
}

fn blocking_rt() -> &'static tokio::runtime::Runtime {
    static RT: OnceLock<tokio::runtime::Runtime> = OnceLock::new();
    RT.get_or_init(|| {
        tokio::runtime::Builder::new_multi_thread()
            .worker_threads(1)
            .enable_all()
            .build()
            .expect("build team_auth blocking runtime")
    })
}

async fn parse_json_or_null(resp: reqwest::Response) -> (reqwest::StatusCode, Value, String) {
    let status = resp.status();
    let text = resp.text().await.unwrap_or_default();
    let val = serde_json::from_str::<Value>(&text).unwrap_or(Value::Null);
    (status, val, text)
}

fn extract_defaults_and_prefix(boot: &Value) -> (TeamModelDefaults, String) {
    let defaults = TeamModelDefaults {
        asr: boot
            .pointer("/models/defaults/asr")
            .and_then(Value::as_str)
            .unwrap_or("qwen3-asr-flash")
            .to_string(),
        polish: boot
            .pointer("/models/defaults/polish")
            .and_then(Value::as_str)
            .unwrap_or("deepseek-v4.1-flash")
            .to_string(),
        translate: boot
            .pointer("/models/defaults/translate")
            .and_then(Value::as_str)
            .unwrap_or("deepseek-v4.1-flash")
            .to_string(),
        vision: boot
            .pointer("/models/defaults/vision")
            .and_then(Value::as_str)
            .unwrap_or("qwen3.6-flash")
            .to_string(),
    };
    let user_prefix = boot
        .pointer("/storage/user_prefix")
        .and_then(Value::as_str)
        .unwrap_or("")
        .to_string();
    (defaults, user_prefix)
}

/// Optional build-time default server URL injected by release CI (`YAPPER_DEFAULT_SERVER_URL`).
pub fn bundled_default_server_url() -> String {
    option_env!("YAPPER_DEFAULT_SERVER_URL")
        .map(str::trim)
        .unwrap_or("")
        .trim_end_matches('/')
        .to_string()
}

/// Configured Team Server base URL: `config.json team.server_url` → env `YAPPER_TEAM_SERVER_URL` /
/// `BLURT_TEAM_SERVER_URL` → build-time `YAPPER_DEFAULT_SERVER_URL`.
pub fn configured_server_url() -> String {
    let from_cfg = settings::read_config()
        .pointer("/team/server_url")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(String::from);
    from_cfg
        .or_else(|| {
            std::env::var("YAPPER_TEAM_SERVER_URL")
                .or_else(|_| std::env::var("BLURT_TEAM_SERVER_URL"))
                .ok()
                .map(|s| s.trim().to_string())
                .filter(|s| !s.is_empty())
        })
        .or_else(|| {
            let b = bundled_default_server_url();
            (!b.is_empty()).then_some(b)
        })
        .unwrap_or_default()
        .trim_end_matches('/')
        .to_string()
}

pub fn save_server_url(server_url: &str) -> Result<String, String> {
    let clean = server_url.trim().trim_end_matches('/').to_string();
    if !(clean.starts_with("https://") || clean.starts_with("http://")) {
        return Err("Server URL must start with https:// or http://".into());
    }
    let mut team = settings::read_config().get("team").cloned().unwrap_or_else(|| json!({}));
    team["server_url"] = json!(clean);
    settings::merge(json!({ "team": team }))?;
    Ok(clean)
}

/// Test-only escape hatch used by local non-cloud desktop e2e harness when explicitly set.
pub fn gate_bypassed() -> bool {
    std::env::var_os("YAPPER_TEST_BYPASS_TEAM_GATE").is_some()
        || std::env::var_os("BLURT_TEST_BYPASS_TEAM_GATE").is_some()
}

pub fn is_signed_in() -> bool {
    if gate_bypassed() {
        return true;
    }
    state_lock()
        .read()
        .ok()
        .and_then(|g| g.as_ref().map(|s| !s.access_token.is_empty()))
        .unwrap_or(false)
}

/// Returns active `(server_url, access_token, defaults, user_prefix)` if signed in.
pub fn current_credentials() -> Option<(String, String, TeamModelDefaults, String)> {
    let guard = state_lock().read().ok()?;
    let st = guard.as_ref()?;
    if st.access_token.is_empty() {
        return None;
    }
    Some((
        st.server_url.clone(),
        st.access_token.clone(),
        st.defaults.clone(),
        st.user_prefix.clone(),
    ))
}

pub fn current_user_id() -> Option<String> {
    let guard = state_lock().read().ok()?;
    let st = guard.as_ref()?;
    st.bootstrap
        .pointer("/user/id")
        .and_then(Value::as_str)
        .filter(|s| !s.is_empty())
        .map(String::from)
}

pub fn current_user_display_name() -> String {
    state_lock()
        .read()
        .ok()
        .and_then(|g| {
            let st = g.as_ref()?;
            st.bootstrap
                .pointer("/user/display_name")
                .and_then(Value::as_str)
                .filter(|s| !s.is_empty())
                .or_else(|| st.bootstrap.pointer("/user/email").and_then(Value::as_str))
                .map(String::from)
        })
        .unwrap_or_default()
}

pub fn session_snapshot() -> Value {
    if let Ok(guard) = state_lock().read() {
        if let Some(st) = guard.as_ref() {
            if !st.access_token.is_empty() {
                return json!({
                    "signed_in": true,
                    "restoring": false,
                    "server_url": st.server_url,
                    "bootstrap": st.bootstrap,
                });
            }
        }
    }
    json!({
        "signed_in": false,
        "restoring": RESTORING.load(Ordering::SeqCst),
        "server_url": configured_server_url(),
        "bootstrap": Value::Null,
    })
}

fn handle_signed_out_cleanup(app: Option<&AppHandle>) {
    let _ = team_login_cancel();
    let handle = app.or_else(|| app_slot().get());
    #[cfg(dict)]
    crate::dictation::engine::cancel_if_active();
    if let Some(h) = handle {
        crate::capture::cancel_if_active(h);
        crate::remote::on_sign_out(h);
        crate::team_sync::clear_session(Some(h));
        mainwin::login_frame(h, true, None);
    } else {
        crate::team_sync::clear_session(None);
    }
}

fn notify_auth_changed(app: Option<&AppHandle>) {
    if is_signed_in() {
        RESTORING.store(false, Ordering::SeqCst);
    }
    crate::dictation::commands::sync_team_ready();
    crate::dictation::server::invalidate_speech();
    let handle = app.or_else(|| app_slot().get());
    if let Some(h) = handle {
        let _ = h.emit("team://auth-changed", session_snapshot());
        tray::refresh(h);
        hotkeys::apply(h, None);
    }
}

/// Start proactive session restoration and background token refresh loop.
pub fn start(app: &AppHandle) {
    let _ = app_slot().set(app.clone());
    let server_url = configured_server_url();
    let will_restore = !server_url.is_empty() && secret_store::read_team_secret(SECRET_REFRESH_KEY).is_some();
    if will_restore {
        RESTORING.store(true, Ordering::SeqCst);
    }
    let h = app.clone();
    tauri::async_runtime::spawn(async move {
        if will_restore {
            let res = refresh_session_locked(false).await;
            RESTORING.store(false, Ordering::SeqCst);
            match res {
                Ok(_) => {
                    app_log::info("team-auth", "restored team session on launch");
                }
                Err(e) => {
                    app_log::error("team-auth", &format!("launch session restore failed: {e}"));
                    notify_auth_changed(Some(&h));
                }
            }
        }
        let mut interval = tokio::time::interval(Duration::from_secs(30));
        interval.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
        loop {
            interval.tick().await;
            let should_refresh = state_lock()
                .read()
                .ok()
                .and_then(|g| {
                    g.as_ref().map(|st| {
                        !st.access_token.is_empty()
                            && st.expires_at <= Utc::now() + chrono::Duration::seconds(REFRESH_LEAD_SECS)
                    })
                })
                .unwrap_or_else(|| {
                    !configured_server_url().is_empty()
                        && secret_store::read_team_secret(SECRET_REFRESH_KEY).is_some()
                });
            if should_refresh {
                if let Err(e) = refresh_session_locked(false).await {
                    app_log::error("team-auth", &format!("proactive refresh failed: {e}"));
                }
            }
            let _ = &h;
        }
    });
}

/// Called when the main window regains focus (e.g., after sleep/wake or network recovery).
pub fn on_window_focus(app: &AppHandle) {
    let _ = app_slot().set(app.clone());
    let needs_refresh = state_lock()
        .read()
        .ok()
        .and_then(|g| {
            g.as_ref().map(|st| {
                st.expires_at <= Utc::now() + chrono::Duration::seconds(REFRESH_LEAD_SECS)
            })
        })
        .unwrap_or_else(|| {
            !configured_server_url().is_empty()
                && secret_store::read_team_secret(SECRET_REFRESH_KEY).is_some()
        });
    if needs_refresh {
        tauri::async_runtime::spawn(async move {
            let _ = refresh_session_locked(false).await;
        });
    }
}

/// Returns a valid `(server_url, access_token)`, refreshing via the stored refresh token when needed.
pub async fn ensure_access_token() -> Result<(String, String), String> {
    ensure_access_token_with(false).await
}

/// Synchronous wrapper safe to call from blocking worker threads (`dictation/engine`, `dictation/history`, `screen_text`).
pub fn ensure_access_token_blocking(force: bool) -> Result<(String, String), String> {
    if !force {
        if let Ok(guard) = state_lock().read() {
            if let Some(st) = guard.as_ref() {
                if !st.access_token.is_empty()
                    && st.expires_at > Utc::now() + chrono::Duration::seconds(45)
                {
                    return Ok((st.server_url.clone(), st.access_token.clone()));
                }
            }
        }
    }
    let (tx, rx) = std::sync::mpsc::channel();
    blocking_rt().spawn(async move {
        let _ = tx.send(ensure_access_token_with(force).await);
    });
    rx.recv_timeout(Duration::from_secs(30))
        .map_err(|_| "token refresh timed out".to_string())?
}

/// Returns a valid `(server_url, access_token)`; when `force` is true (e.g. after a 401), rotates via refresh token.
pub async fn ensure_access_token_with(force: bool) -> Result<(String, String), String> {
    if !force {
        if let Ok(guard) = state_lock().read() {
            if let Some(st) = guard.as_ref() {
                if !st.access_token.is_empty()
                    && st.expires_at > Utc::now() + chrono::Duration::seconds(45)
                {
                    return Ok((st.server_url.clone(), st.access_token.clone()));
                }
            }
        }
    }
    refresh_session_locked(force).await?;
    let guard = state_lock().read().map_err(|_| "lock poisoned".to_string())?;
    let st = guard.as_ref().ok_or_else(|| "not signed in".to_string())?;
    Ok((st.server_url.clone(), st.access_token.clone()))
}

pub fn generate_pkce() -> (String, String) {
    let mut bytes = [0u8; 32];
    rand::rng().fill_bytes(&mut bytes);
    let verifier = URL_SAFE_NO_PAD.encode(bytes);
    let challenge = pkce_challenge(&verifier);
    (verifier, challenge)
}

pub fn pkce_challenge(verifier: &str) -> String {
    let digest = Sha256::digest(verifier.as_bytes());
    URL_SAFE_NO_PAD.encode(digest)
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum CallbackOutcome {
    Ignore,
    NotFound,
    Error(String),
    Code { code: String, state: String },
}

pub fn parse_callback_request(request_line: &str) -> CallbackOutcome {
    let trimmed = request_line.trim();
    if trimmed.is_empty() {
        return CallbackOutcome::Ignore;
    }
    let Some(path) = trimmed.split_whitespace().nth(1) else {
        return CallbackOutcome::Ignore;
    };
    let full = format!("http://127.0.0.1{path}");
    let Ok(parsed) = url::Url::parse(&full) else {
        return CallbackOutcome::NotFound;
    };
    if parsed.path() != "/callback" {
        return CallbackOutcome::NotFound;
    }
    let mut code = String::new();
    let mut state = String::new();
    let mut err = String::new();
    let mut err_desc = String::new();
    for (k, v) in parsed.query_pairs() {
        match k.as_ref() {
            "code" => code = v.into_owned(),
            "state" => state = v.into_owned(),
            "error" => err = v.into_owned(),
            "error_description" => err_desc = v.into_owned(),
            _ => {}
        }
    }
    if !err.is_empty() {
        let msg = if !err_desc.is_empty() { err_desc } else { err };
        return CallbackOutcome::Error(msg);
    }
    if code.is_empty() {
        CallbackOutcome::Error("Missing authorization code in callback".into())
    } else {
        CallbackOutcome::Code { code, state }
    }
}

pub fn parse_callback_query(request_line: &str) -> Option<(String, String)> {
    match parse_callback_request(request_line) {
        CallbackOutcome::Code { code, state } => Some((code, state)),
        _ => None,
    }
}

fn parse_expiry(tokens: &Value) -> DateTime<Utc> {
    if let Some(iso) = tokens["expires_at"].as_str().map(str::trim).filter(|s| !s.is_empty()) {
        if let Ok(dt) = DateTime::parse_from_rfc3339(iso) {
            return dt.with_timezone(&Utc);
        }
    }
    let ttl_secs = tokens["expires_in"]
        .as_u64()
        .filter(|&n| (60..=3600).contains(&n))
        .unwrap_or(ACCESS_TTL_FALLBACK_SECS);
    Utc::now() + chrono::Duration::seconds(ttl_secs as i64)
}

async fn apply_tokens_and_bootstrap(server_url: String, tokens: &Value, app: Option<&AppHandle>) -> Result<Value, String> {
    let access = tokens["access_token"]
        .as_str()
        .filter(|s| !s.is_empty())
        .ok_or_else(|| "server response missing access_token".to_string())?
        .to_string();
    let expires_at = parse_expiry(tokens);
    if let Some(rt) = tokens["refresh_token"].as_str().filter(|s| !s.is_empty()) {
        secret_store::store_team_secret(SECRET_REFRESH_KEY, rt)?;
    }

    let client = http_client();
    let resp_res = client
        .get(format!("{server_url}/api/v1/bootstrap"))
        .bearer_auth(&access)
        .send()
        .await;
    let boot = match resp_res {
        Ok(resp) => {
            let (status, boot, text) = parse_json_or_null(resp).await;
            if status.is_success() {
                boot
            } else if status.as_u16() == 401 || status.as_u16() == 403 {
                return Err(boot["error"]
                    .as_str()
                    .filter(|s| !s.is_empty())
                    .map(String::from)
                    .unwrap_or_else(|| format!("bootstrap unauthorized ({})", status.as_u16())));
            } else if let Some(prev) = existing_bootstrap_and_update(&server_url, &access, expires_at) {
                app_log::error(
                    "team-auth",
                    &format!(
                        "bootstrap transient HTTP {}; preserved rotated access token ({})",
                        status.as_u16(),
                        text.chars().take(120).collect::<String>()
                    ),
                );
                notify_auth_changed(app);
                return Ok(prev);
            } else {
                return Err(boot["error"]
                    .as_str()
                    .filter(|s| !s.is_empty())
                    .map(String::from)
                    .unwrap_or_else(|| format!("bootstrap failed (HTTP {})", status.as_u16())));
            }
        }
        Err(e) => {
            if let Some(prev) = existing_bootstrap_and_update(&server_url, &access, expires_at) {
                app_log::error(
                    "team-auth",
                    &format!("bootstrap network error during refresh; preserved rotated access token: {e}"),
                );
                notify_auth_changed(app);
                return Ok(prev);
            }
            return Err(format!("bootstrap request failed: {e}"));
        }
    };

    let (defaults, user_prefix) = extract_defaults_and_prefix(&boot);

    if let Ok(mut guard) = state_lock().write() {
        *guard = Some(SessionState {
            server_url: server_url.clone(),
            access_token: access,
            expires_at,
            bootstrap: boot.clone(),
            defaults,
            user_prefix,
        });
    }
    RESTORING.store(false, Ordering::SeqCst);
    notify_auth_changed(app);
    if let Some(h) = app {
        crate::team_oss::trigger_sync(h);
    }
    Ok(boot)
}

fn existing_bootstrap_and_update(server_url: &str, access: &str, expires_at: DateTime<Utc>) -> Option<Value> {
    let mut guard = state_lock().write().ok()?;
    let st = guard.as_mut()?;
    if !st.bootstrap.is_object() {
        return None;
    }
    st.server_url = server_url.to_string();
    st.access_token = access.to_string();
    st.expires_at = expires_at;
    Some(st.bootstrap.clone())
}

pub async fn refresh_session() -> Result<Value, String> {
    refresh_session_locked(true).await
}

async fn refresh_session_locked(force: bool) -> Result<Value, String> {
    let _single_flight = refresh_mutex().lock().await;
    if !force {
        if let Ok(guard) = state_lock().read() {
            if let Some(st) = guard.as_ref() {
                if !st.access_token.is_empty()
                    && st.expires_at > Utc::now() + chrono::Duration::seconds(REFRESH_LEAD_SECS)
                {
                    return Ok(st.bootstrap.clone());
                }
            }
        }
    }
    let server_url = configured_server_url();
    if server_url.is_empty() {
        return Err("team server_url is not configured".into());
    }
    let rt = secret_store::read_team_secret(SECRET_REFRESH_KEY).ok_or_else(|| "not signed in".to_string())?;
    let client = http_client();
    let resp = client
        .post(format!("{server_url}/api/v1/auth/refresh"))
        .json(&json!({ "refresh_token": rt, "device_name": hostname_hint() }))
        .send()
        .await
        .map_err(|e| format!("refresh failed: {e}"))?;
    let (status, body, text) = parse_json_or_null(resp).await;
    if !status.is_success() {
        // Only wipe stored refresh token when the server explicitly rejects it (401/403).
        if status.as_u16() == 401 || status.as_u16() == 403 {
            clear_session_state(None);
        }
        return Err(body["error"]
            .as_str()
            .filter(|s| !s.is_empty())
            .map(String::from)
            .unwrap_or_else(|| {
                if text.trim().is_empty() {
                    format!("session expired (HTTP {})", status.as_u16())
                } else {
                    format!("session expired (HTTP {})", status.as_u16())
                }
            }));
    }
    apply_tokens_and_bootstrap(server_url, &body["tokens"], None).await
}

fn hostname_hint() -> String {
    std::env::var("COMPUTERNAME")
        .or_else(|_| std::env::var("HOSTNAME"))
        .unwrap_or_else(|_| "Yapper Desktop".into())
}

#[tauri::command]
pub async fn team_providers(server_url: String) -> Result<Value, String> {
    let clean = server_url.trim().trim_end_matches('/').to_string();
    if !(clean.starts_with("https://") || clean.starts_with("http://")) {
        return Err("Server URL must start with https:// or http://".into());
    }
    let resp = http_client()
        .get(format!("{clean}/api/v1/auth/providers"))
        .send()
        .await
        .map_err(|e| format!("cannot reach server: {e}"))?;
    let (status, body, _) = parse_json_or_null(resp).await;
    if !status.is_success() {
        return Err(body["error"]
            .as_str()
            .filter(|s| !s.is_empty())
            .map(String::from)
            .unwrap_or_else(|| format!("server returned HTTP {}", status.as_u16())));
    }
    if !body.is_object() {
        return Err("invalid providers response".into());
    }
    Ok(body)
}

#[tauri::command]
pub async fn team_status(app: AppHandle) -> Result<Value, String> {
    let _ = app_slot().set(app.clone());
    let server_url = configured_server_url();
    if let Ok(guard) = state_lock().read() {
        if let Some(st) = guard.as_ref() {
            if !st.access_token.is_empty() {
                return Ok(json!({
                    "signed_in": true,
                    "restoring": false,
                    "server_url": st.server_url,
                    "bootstrap": st.bootstrap,
                }));
            }
        }
    }
    if !server_url.is_empty() && secret_store::read_team_secret(SECRET_REFRESH_KEY).is_some() {
        let res = refresh_session_locked(false).await;
        RESTORING.store(false, Ordering::SeqCst);
        if let Ok(boot) = res {
            return Ok(json!({
                "signed_in": true,
                "restoring": false,
                "server_url": server_url,
                "bootstrap": boot,
            }));
        }
    }
    Ok(json!({
        "signed_in": false,
        "restoring": RESTORING.load(Ordering::SeqCst),
        "server_url": server_url,
        "bootstrap": Value::Null,
    }))
}

#[tauri::command]
pub async fn team_bootstrap() -> Result<Value, String> {
    let mut creds = ensure_access_token().await?;
    for attempt in 0..2 {
        let resp = http_client()
            .get(format!("{}/api/v1/bootstrap", creds.0))
            .bearer_auth(&creds.1)
            .send()
            .await
            .map_err(|e| format!("bootstrap failed: {e}"))?;
        let status = resp.status();
        if status.as_u16() == 401 && attempt == 0 {
            creds = ensure_access_token_with(true).await?;
            continue;
        }
        let (_, boot, _) = parse_json_or_null(resp).await;
        if !status.is_success() {
            return Err(boot["error"]
                .as_str()
                .filter(|s| !s.is_empty())
                .map(String::from)
                .unwrap_or_else(|| format!("bootstrap failed (HTTP {})", status.as_u16())));
        }
        let (defaults, user_prefix) = extract_defaults_and_prefix(&boot);
        if let Ok(mut g) = state_lock().write() {
            if let Some(st) = g.as_mut() {
                st.bootstrap = boot.clone();
                st.defaults = defaults;
                st.user_prefix = user_prefix;
            }
        }
        crate::dictation::commands::sync_team_ready();
        return Ok(boot);
    }
    Err("bootstrap unauthorized".into())
}

#[tauri::command]
pub async fn team_login_dev(
    app: AppHandle,
    server_url: String,
    email: String,
    display_name: Option<String>,
) -> Result<Value, String> {
    let _ = app_slot().set(app.clone());
    let clean = save_server_url(&server_url)?;
    let resp = http_client()
        .post(format!("{clean}/api/v1/auth/dev-login"))
        .json(&json!({
            "email": email,
            "display_name": display_name.unwrap_or_default(),
            "device_name": hostname_hint(),
        }))
        .send()
        .await
        .map_err(|e| format!("dev login request failed: {e}"))?;
    let (status, body, _) = parse_json_or_null(resp).await;
    if !status.is_success() {
        return Err(body["error"]
            .as_str()
            .filter(|s| !s.is_empty())
            .map(String::from)
            .unwrap_or_else(|| format!("sign in failed (HTTP {})", status.as_u16())));
    }
    let boot = apply_tokens_and_bootstrap(clean.clone(), &body["tokens"], Some(&app)).await?;
    RESTORING.store(false, Ordering::SeqCst);
    Ok(json!({ "signed_in": true, "restoring": false, "server_url": clean, "bootstrap": boot }))
}

struct OidcCancelGuard {
    flag: Arc<AtomicBool>,
}

impl Drop for OidcCancelGuard {
    fn drop(&mut self) {
        if let Ok(mut slot) = oidc_cancel_slot().lock() {
            if slot.as_ref().is_some_and(|f| Arc::ptr_eq(f, &self.flag)) {
                *slot = None;
            }
        }
    }
}

fn html_escape(s: &str) -> String {
    s.replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;")
        .replace('"', "&quot;")
}

fn oidc_callback_html(title_key: &str, body_key: &str) -> String {
    let title = html_escape(&crate::l10n::t(title_key));
    let body = html_escape(&crate::l10n::t(body_key));
    format!(
        "<!doctype html><html><head><meta charset=\"utf-8\"><title>Yapper</title></head><body style=\"font-family:system-ui;padding:40px;text-align:center\"><h2>{title}</h2><p>{body}</p></body></html>"
    )
}

fn clear_session_state(app: Option<&AppHandle>) {
    secret_store::delete_team_secret(SECRET_REFRESH_KEY);
    if let Ok(mut g) = state_lock().write() {
        *g = None;
    }
    handle_signed_out_cleanup(app);
    notify_auth_changed(app);
}

/// Clears cached credentials and notifies listeners when an action requires a fresh team sign-in.
pub fn clear_expired_session(app: &AppHandle) {
    RESTORING.store(false, Ordering::SeqCst);
    clear_session_state(Some(app));
}

fn write_http_response(stream: &mut std::net::TcpStream, status_line: &str, content_type: Option<&str>, body: &str) {
    let mut header = format!(
        "HTTP/1.1 {status_line}\r\nContent-Length: {}\r\nConnection: close\r\n",
        body.len()
    );
    if let Some(ct) = content_type {
        header.push_str(&format!("Content-Type: {ct}\r\n"));
    }
    header.push_str("\r\n");
    let _ = stream.write_all(header.as_bytes());
    if !body.is_empty() {
        let _ = stream.write_all(body.as_bytes());
    }
    let _ = stream.flush();
}

#[tauri::command]
pub fn team_login_cancel() -> Result<Value, String> {
    if let Ok(mut slot) = oidc_cancel_slot().lock() {
        if let Some(flag) = slot.take() {
            flag.store(true, Ordering::SeqCst);
        }
    }
    Ok(json!({ "ok": true }))
}

#[tauri::command]
pub async fn team_login_oidc(app: AppHandle, server_url: String) -> Result<Value, String> {
    let _ = app_slot().set(app.clone());
    let clean = save_server_url(&server_url)?;

    // Cancel any previous in-flight OIDC listener before starting a new one.
    let cancel_flag = Arc::new(AtomicBool::new(false));
    {
        let mut slot = oidc_cancel_slot().lock().unwrap_or_else(|e| e.into_inner());
        if let Some(prev) = slot.replace(cancel_flag.clone()) {
            prev.store(true, Ordering::SeqCst);
        }
    }
    let _cancel_guard = OidcCancelGuard {
        flag: cancel_flag.clone(),
    };

    let listener = TcpListener::bind("127.0.0.1:0").map_err(|e| format!("bind loopback callback: {e}"))?;
    let port = listener.local_addr().map_err(|e| e.to_string())?.port();
    let callback = format!("http://127.0.0.1:{port}/callback");

    let (verifier, challenge) = generate_pkce();
    let (state, _) = generate_pkce();

    let mut login_url = url::Url::parse(&format!("{clean}/auth/login")).map_err(|e| e.to_string())?;
    login_url
        .query_pairs_mut()
        .append_pair("desktop_callback", &callback)
        .append_pair("desktop_challenge", &challenge)
        .append_pair("desktop_state", &state);

    app.opener()
        .open_url(login_url.as_str(), None::<&str>)
        .map_err(|e| format!("open browser: {e}"))?;

    let expected_state = state.clone();
    let flag = cancel_flag.clone();
    let code = tokio::task::spawn_blocking(move || -> Result<String, String> {
        let deadline = Instant::now() + Duration::from_secs(OIDC_TIMEOUT_SECS);
        listener.set_nonblocking(true).ok();
        let (tx, rx) = std::sync::mpsc::channel::<Result<String, String>>();
        loop {
            if flag.load(Ordering::SeqCst) {
                return Err("Sign in cancelled".into());
            }
            if let Ok(res) = rx.try_recv() {
                return res;
            }
            match listener.accept() {
                Ok((mut stream, _)) => {
                    let tx = tx.clone();
                    let expected = expected_state.clone();
                    std::thread::spawn(move || {
                        stream.set_read_timeout(Some(Duration::from_secs(5))).ok();
                        let mut reader = BufReader::new(&stream);
                        let mut line = String::new();
                        match reader.read_line(&mut line) {
                            Ok(0) | Err(_) => return, // browser speculative preconnect or idle close
                            Ok(_) => {}
                        }
                        match parse_callback_request(&line) {
                            CallbackOutcome::Ignore => {}
                            CallbackOutcome::NotFound => {
                                write_http_response(&mut stream, "404 Not Found", None, "");
                            }
                            CallbackOutcome::Error(msg) => {
                                let html = oidc_callback_html("team.oidc.failed.title", "team.oidc.failed.body");
                                write_http_response(&mut stream, "400 Bad Request", Some("text/html; charset=utf-8"), &html);
                                let _ = tx.send(Err(msg));
                            }
                            CallbackOutcome::Code { code, state } => {
                                if state != expected {
                                    let html = oidc_callback_html("team.oidc.failed.title", "team.oidc.failed.body");
                                    write_http_response(&mut stream, "400 Bad Request", Some("text/html; charset=utf-8"), &html);
                                    let _ = tx.send(Err("OIDC state mismatch".into()));
                                } else {
                                    let html = oidc_callback_html("team.oidc.ok.title", "team.oidc.ok.body");
                                    write_http_response(&mut stream, "200 OK", Some("text/html; charset=utf-8"), &html);
                                    let _ = tx.send(Ok(code));
                                }
                            }
                        }
                    });
                }
                Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                    if Instant::now() > deadline {
                        return Err("Sign in timed out".into());
                    }
                    std::thread::sleep(Duration::from_millis(60));
                }
                Err(e) => return Err(format!("callback accept error: {e}")),
            }
        }
    })
    .await
    .map_err(|e| format!("callback task failed: {e}"))??;

    let resp = http_client()
        .post(format!("{clean}/api/v1/auth/desktop/exchange"))
        .json(&json!({
            "code": code,
            "code_verifier": verifier,
            "device_name": hostname_hint(),
        }))
        .send()
        .await
        .map_err(|e| format!("exchange failed: {e}"))?;
    let (status, body, _) = parse_json_or_null(resp).await;
    if !status.is_success() {
        return Err(body["error"]
            .as_str()
            .filter(|s| !s.is_empty())
            .map(String::from)
            .unwrap_or_else(|| format!("exchange failed (HTTP {})", status.as_u16())));
    }
    let boot = apply_tokens_and_bootstrap(clean.clone(), &body["tokens"], Some(&app)).await?;
    RESTORING.store(false, Ordering::SeqCst);
    Ok(json!({ "signed_in": true, "restoring": false, "server_url": clean, "bootstrap": boot }))
}

#[tauri::command]
pub async fn team_logout(app: AppHandle) -> Result<Value, String> {
    let _ = app_slot().set(app.clone());
    RESTORING.store(false, Ordering::SeqCst);
    let server_url = configured_server_url();
    if let Some(rt) = secret_store::read_team_secret(SECRET_REFRESH_KEY) {
        if !server_url.is_empty() {
            let _ = http_client()
                .post(format!("{server_url}/api/v1/auth/logout"))
                .json(&json!({ "refresh_token": rt }))
                .send()
                .await;
        }
    }
    clear_expired_session(&app);
    Ok(json!({ "ok": true }))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn pkce_challenge_is_deterministic_s256() {
        // RFC 7636 Appendix B test vector
        let verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk";
        assert_eq!(pkce_challenge(verifier), "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM");
    }

    #[test]
    fn parse_callback_extracts_code_and_state() {
        let req = "GET /callback?code=blt_dc_abc&state=st_123 HTTP/1.1\r\n";
        assert_eq!(parse_callback_query(req), Some(("blt_dc_abc".into(), "st_123".into())));
        assert_eq!(parse_callback_query("GET /callback?error=denied HTTP/1.1"), None);
    }

    #[test]
    fn parse_callback_request_handles_preconnect_and_non_callback_probes() {
        assert_eq!(parse_callback_request(""), CallbackOutcome::Ignore);
        assert_eq!(parse_callback_request("   \r\n"), CallbackOutcome::Ignore);
        assert_eq!(parse_callback_request("GET /favicon.ico HTTP/1.1\r\n"), CallbackOutcome::NotFound);
        assert_eq!(parse_callback_request("GET /robots.txt HTTP/1.1\r\n"), CallbackOutcome::NotFound);
        assert_eq!(
            parse_callback_request("GET /callback?error=access_denied&error_description=Cancelled HTTP/1.1\r\n"),
            CallbackOutcome::Error("Cancelled".into())
        );
        assert_eq!(
            parse_callback_request("GET /callback HTTP/1.1\r\n"),
            CallbackOutcome::Error("Missing authorization code in callback".into())
        );
        assert_eq!(
            parse_callback_request("GET /callback?code=c1&state=s1 HTTP/1.1\r\n"),
            CallbackOutcome::Code { code: "c1".into(), state: "s1".into() }
        );
    }

    #[test]
    fn cancel_sets_active_flag() {
        let flag = Arc::new(AtomicBool::new(false));
        *oidc_cancel_slot().lock().unwrap() = Some(flag.clone());
        let _ = team_login_cancel();
        assert!(flag.load(Ordering::SeqCst));
    }
}
