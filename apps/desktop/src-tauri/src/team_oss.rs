//! Mandatory Team Cloud OSS presigned direct upload bridge for Windows/Linux Tauri.
//! Pipes `{server_url, access_token, user_prefix}` over stdin to `skills/blurt/scripts/oss_sync.py --team-stdin`.

use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::OnceLock;
use std::time::Duration;

use serde_json::{json, Value};
use tauri::{AppHandle, Manager, State};

use crate::{team_auth, team_sync, AppState};

static OSS_SYNCING: AtomicBool = AtomicBool::new(false);
static TRIGGER_PENDING: AtomicBool = AtomicBool::new(false);

fn trigger_slot() -> &'static tokio::sync::Notify {
    static N: OnceLock<tokio::sync::Notify> = OnceLock::new();
    N.get_or_init(tokio::sync::Notify::new)
}

/// Schedule a debounced (3 s) OSS archival run (after sign-in, recording stop, etc.).
pub fn trigger_sync(app: &AppHandle) {
    if !team_auth::is_signed_in() || team_auth::gate_bypassed() {
        return;
    }
    if TRIGGER_PENDING.swap(true, Ordering::SeqCst) {
        trigger_slot().notify_one();
        return;
    }
    let app_handle = app.clone();
    tauri::async_runtime::spawn(async move {
        loop {
            tokio::time::sleep(Duration::from_secs(3)).await;
            TRIGGER_PENDING.store(false, Ordering::SeqCst);
            if team_auth::is_signed_in() && !team_auth::gate_bypassed() {
                let _ = run_sync(&app_handle, false).await;
            }
            if !TRIGGER_PENDING.load(Ordering::SeqCst) {
                break;
            }
        }
    });
}

pub fn start(app: &AppHandle) {
    let app_handle = app.clone();
    tauri::async_runtime::spawn(async move {
        tokio::time::sleep(Duration::from_secs(12)).await;
        loop {
            if team_auth::is_signed_in() && !team_auth::gate_bypassed() {
                let _ = run_sync(&app_handle, false).await;
            }
            tokio::time::sleep(Duration::from_secs(300)).await;
        }
    });
}

async fn run_sync(app: &AppHandle, is_full: bool) -> Result<Value, String> {
    if OSS_SYNCING.swap(true, Ordering::SeqCst) {
        return Ok(json!({ "ok": true, "skipped": true, "busy": true }));
    }
    struct Reset;
    impl Drop for Reset {
        fn drop(&mut self) {
            OSS_SYNCING.store(false, Ordering::SeqCst);
        }
    }
    let _reset = Reset;

    let (server_url, access_token) = team_auth::ensure_access_token().await?;
    let user_prefix = team_auth::current_credentials().map(|(_, _, _, p)| p).unwrap_or_default();
    let runner = app.state::<AppState>().runner();
    let stdin_payload = json!({
        "server_url": server_url,
        "access_token": access_token,
        "user_prefix": user_prefix,
    })
    .to_string();

    let out = tokio::task::spawn_blocking(move || {
        let mut args = vec!["sync".to_string(), "--team-stdin".to_string()];
        if is_full {
            args.push("--full".to_string());
        }
        runner
            .run("oss_sync.py", &args, Some(stdin_payload.as_bytes()), Duration::from_secs(180))
            .map_err(|e| e.to_string())
    })
    .await
    .map_err(|e| e.to_string())??;

    if out.get("uploaded").and_then(Value::as_u64).unwrap_or(0) > 0 {
        team_sync::backfill_archived_video_metadata(app);
    }
    Ok(out)
}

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
pub async fn team_oss_sync_now(app: AppHandle, full: Option<bool>) -> Result<Value, String> {
    run_sync(&app, full.unwrap_or(false)).await
}
