//! Mandatory Team Cloud OSS presigned direct upload bridge for Windows/Linux Tauri.
//! Pipes `{server_url, access_token, user_prefix}` over stdin to `skills/blurt/scripts/oss_sync.py --team-stdin`.

use std::time::Duration;

use serde_json::{json, Value};
use tauri::State;

use crate::{team_auth, AppState};

#[tauri::command]
pub async fn team_oss_status(state: State<'_, AppState>) -> Result<Value, String> {
    let runner = state.runner();
    tokio::task::spawn_blocking(move || {
        runner
            .run("oss_sync.py", &["status".to_string()], None, Duration::from_secs(15))
            .map_err(|e| e.to_string())
    })
    .await
    .map_err(|e| e.to_string())?
}

#[tauri::command]
pub async fn team_oss_sync_now(state: State<'_, AppState>, full: Option<bool>) -> Result<Value, String> {
    let (server_url, access_token) = team_auth::ensure_access_token().await?;
    let user_prefix = team_auth::current_credentials().map(|(_, _, _, p)| p).unwrap_or_default();
    let runner = state.runner();
    let is_full = full.unwrap_or(false);
    let stdin_payload = json!({
        "server_url": server_url,
        "access_token": access_token,
        "user_prefix": user_prefix,
    })
    .to_string();

    tokio::task::spawn_blocking(move || {
        let mut args = vec!["sync".to_string(), "--team-stdin".to_string()];
        if is_full {
            args.push("--full".to_string());
        }
        runner
            .run("oss_sync.py", &args, Some(stdin_payload.as_bytes()), Duration::from_secs(180))
            .map_err(|e| e.to_string())
    })
    .await
    .map_err(|e| e.to_string())?
}
