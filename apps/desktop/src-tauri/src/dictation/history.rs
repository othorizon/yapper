//! The Dictation page (the Mac's MainWindow/DictationPage.swift over BlurtCore/DictationHistory.swift): every
//! dictation in `$BLURT_HOME/dictation/history.jsonl`, read and edited through `dictation.py` (list · delete ·
//! restore · correct · clear · item · prune) — one place for the file's rules and its lock, the same lines the Mac app
//! writes — and Retry: the kept recording heard again by the warm speech server, polished as a take is (engine.rs),
//! written back as the same entry and copied (from the history there is no app to type into).
//!
//! The commands (web/apps/desktop/src/api.ts):
//!  • `dictation_history` → {entries: [entry + "audio_path" when its recording is there], retention_days, enabled,
//!    ready (dictation's model is on this PC; null: not known yet), can_retry}. The first call of a run prunes
//!    (record.dictation.retention_days) — the Mac does at launch.
//!  • `dictation_history_edit {edit}` — the history's edit lines: {"op":"delete","ids"} → {deleted: [entries]} ·
//!    {"op":"restore","entries"} (Undo) · {"op":"correct","id","text"|null} · {"op":"clear"}.
//!  • `dictation_history_item {id, project?, lang?}` → {item: {id, uid, title, kind, project, path} | {id, uid, already}}.
//!  • `dictation_retry {id}` → {entry} (Windows; elsewhere an `unsupported` error).

use std::collections::HashSet;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Mutex, OnceLock};
use std::time::Duration;

use serde_json::{json, Value};
use tauri::{AppHandle, Emitter, Manager};

use crate::{paths, scripts::Runner, settings, AppState};

type R<T> = Result<T, String>;

/// the history was pruned in this run
static PRUNED: AtomicBool = AtomicBool::new(false);

fn dir() -> PathBuf {
    paths::blurt_home().join("dictation")
}

/// A take landed in the history (or changed there): the page reloads (`dictation://changed`).
pub fn changed(app: &AppHandle) {
    let _ = app.emit("dictation://changed", json!({}));
}

/// One line appended to history.jsonl (O_APPEND: a line lands whole) — a take written by the engine.
pub fn append_line(row: &Value) {
    use std::io::Write;
    let d = dir();
    let _ = std::fs::create_dir_all(&d);
    if let Ok(mut f) = std::fs::OpenOptions::new()
        .create(true)
        .append(true)
        .open(d.join("history.jsonl"))
    {
        let _ = writeln!(f, "{row}");
    }
}

/// The reason a take the user cancelled (Esc) is kept under (engine.rs `cancel`): meant, so it is offered only on the
/// Dictation page — never in the tray or on Home.
pub const CANCELLED_REASON: &str = "asr_failed:cancelled";

/// Retry from the history works on this system (the Dictation page's, the tray's, Home's: `dictation_retry`).
pub const CAN_RETRY: bool = cfg!(windows);

/// The history's entries as they stand (dictation.py `load`'s rules: delete / clear / correct lines applied), newest
/// first — read from the file itself, since the tray's menu is worked out often and a `uv run` each time is too slow.
pub fn entries_in(raw: &str) -> Vec<Value> {
    let mut by_id: std::collections::HashMap<String, Value> = std::collections::HashMap::new();
    for ln in raw.lines() {
        let Ok(o) = serde_json::from_str::<Value>(ln) else { continue };
        match o["op"].as_str() {
            Some("delete") => {
                for i in o["ids"].as_array().into_iter().flatten().filter_map(Value::as_str) {
                    by_id.remove(i);
                }
            }
            Some("clear") => by_id.clear(),
            Some("correct") => {
                if let Some(e) = o["id"].as_str().and_then(|i| by_id.get_mut(i)) {
                    match o["text"].as_str() {
                        Some(t) => e["corrected"] = json!(t),
                        None => {
                            e.as_object_mut().map(|m| m.remove("corrected"));
                        }
                    }
                }
            }
            Some(_) => {}
            None => {
                if let (Some(id), true) = (o["id"].as_str(), o["raw"].is_string()) {
                    by_id.insert(id.to_string(), o.clone());
                }
            }
        }
    }
    let mut es: Vec<Value> = by_id.into_values().collect();
    es.sort_by(|a, b| b["t"].as_str().unwrap_or("").cmp(a["t"].as_str().unwrap_or("")));
    es
}

pub fn entries() -> Vec<Value> {
    std::fs::read_to_string(dir().join("history.jsonl")).map(|r| entries_in(&r)).unwrap_or_default()
}

fn cloud_cache_path() -> PathBuf {
    dir().join("cloud_history.json")
}

fn load_cloud_cache() -> std::collections::HashMap<String, Value> {
    let raw = match std::fs::read_to_string(cloud_cache_path()) {
        Ok(r) => r,
        Err(_) => return std::collections::HashMap::new(),
    };
    serde_json::from_str::<std::collections::HashMap<String, Value>>(&raw).unwrap_or_default()
}

fn save_cloud_cache(map: &std::collections::HashMap<String, Value>) {
    let d = dir();
    let _ = std::fs::create_dir_all(&d);
    let path = cloud_cache_path();
    let tmp = path.with_extension("json.tmp");
    if let Ok(bytes) = serde_json::to_vec(map) {
        if std::fs::write(&tmp, bytes).is_ok() {
            let _ = std::fs::rename(&tmp, &path);
        }
    }
}

/// Pure merge of local `history.jsonl` entries with cloud `voice_assets` rows (source_type=dictation).
/// - Cloud rows with `deleted_at != null` filter out matching local entries (multi-device delete sync).
/// - Matching local entries retain local timings & audio_path while overlaying the cloud's project (id, name, project
///   memory status, filtered summary).
/// - Cloud-only entries (recorded on other devices) are synthesized into the history list.
pub fn merge_local_and_cloud(local: Vec<Value>, cloud: &std::collections::HashMap<String, Value>) -> Vec<Value> {
    let mut by_id = std::collections::HashMap::<String, Value>::new();
    for mut row in local {
        let id = row["id"].as_str().unwrap_or("").to_string();
        if id.is_empty() {
            continue;
        }
        if let Some(c) = cloud.get(&id) {
            if !c["deleted_at"].is_null() && c["deleted_at"].as_str().is_some_and(|s| !s.is_empty()) {
                continue;
            }
            overlay_cloud_fields(&mut row, c);
        }
        by_id.insert(id, row);
    }

    for (take_id, c) in cloud {
        if !c["deleted_at"].is_null() && c["deleted_at"].as_str().is_some_and(|s| !s.is_empty()) {
            continue;
        }
        if by_id.contains_key(take_id) {
            continue;
        }
        let raw = c["raw_text"].as_str().unwrap_or("").to_string();
        let polished = c["polished_text"].as_str().filter(|s| !s.is_empty()).map(String::from);
        let corrected = c["corrected_text"].as_str().filter(|s| !s.is_empty()).map(String::from);
        let text = polished.clone().unwrap_or_else(|| raw.clone());
        if raw.is_empty() && text.is_empty() && corrected.is_none() {
            continue;
        }
        let duration = c["duration_ms"].as_f64().unwrap_or(0.0) / 1000.0;
        let app_name = c["app_name"].as_str().unwrap_or("").trim().to_string();
        let app_bundle = c["app_bundle"].as_str().unwrap_or("").trim().to_string();
        let asr_model = c["asr_model"].as_str().filter(|s| !s.is_empty()).map(String::from);
        let polish_model = c["polish_model"].as_str().filter(|s| !s.is_empty()).map(String::from);
        let asr_chunks = c.pointer("/metadata/asr_chunks").and_then(Value::as_u64);
        let mut entry = json!({
            "id": take_id,
            "t": c["timestamp"].as_str().unwrap_or(""),
            "app": if !app_name.is_empty() { app_name.clone() } else { app_bundle.clone() },
            "app_name": if !app_name.is_empty() { json!(app_name) } else { Value::Null },
            "bundle": if !app_bundle.is_empty() { json!(app_bundle) } else { Value::Null },
            "duration": (duration * 100.0).round() / 100.0,
            "raw": raw,
            "polished": polished,
            "text": text,
            "corrected": corrected,
            "asr_model": asr_model,
            "model": polish_model,
            "fell_back": false,
            "reason": Value::Null,
            "asr_chunks": asr_chunks,
            "from_cloud": true,
            "cloud_has_audio": !c["audio_path"].as_str().unwrap_or("").is_empty(),
            "project_id": c["project_id"].clone(),
            "project_name": c["project_name"].as_str().unwrap_or(""),
            "project_memory_status": c["project_memory_status"].as_str().unwrap_or("unassigned"),
            "project_summary": c["project_summary"].as_str().unwrap_or(""),
        });
        if entry["corrected"].is_null() {
            entry.as_object_mut().unwrap().remove("corrected");
        }
        if entry["asr_chunks"].is_null() {
            entry.as_object_mut().unwrap().remove("asr_chunks");
        }
        by_id.insert(take_id.clone(), entry);
    }

    let mut out: Vec<Value> = by_id.into_values().collect();
    out.sort_by(|a, b| {
        b["t"]
            .as_str()
            .unwrap_or("")
            .cmp(a["t"].as_str().unwrap_or(""))
    });
    out
}

fn overlay_cloud_fields(local: &mut Value, cloud: &Value) {
    if let Some(obj) = local.as_object_mut() {
        obj.insert("project_id".into(), cloud["project_id"].clone());
        obj.insert("project_name".into(), json!(cloud["project_name"].as_str().unwrap_or("")));
        if let Some(st) = cloud["project_memory_status"].as_str().filter(|s| !s.is_empty()) {
            obj.insert("project_memory_status".into(), json!(st));
        }
        if let Some(sum) = cloud["project_summary"].as_str().filter(|s| !s.is_empty()) {
            obj.insert("project_summary".into(), json!(sum));
        } else {
            obj.remove("project_summary");
        }
        if !cloud["audio_path"].as_str().unwrap_or("").is_empty() {
            obj.insert("cloud_has_audio".into(), json!(true));
        }
        if obj.get("corrected").and_then(Value::as_str).unwrap_or("").is_empty() {
            if let Some(ct) = cloud["corrected_text"].as_str().filter(|s| !s.is_empty()) {
                obj.insert("corrected".into(), json!(ct));
            }
        }
    }
}

/// The text as it went out: the user's correction, else the text typed (polished, heard).
fn final_text(e: &Value) -> Option<String> {
    ["corrected", "text", "polished", "raw"]
        .iter()
        .find_map(|k| e[*k].as_str().filter(|t| !t.trim().is_empty()))
        .map(str::to_owned)
}

/// The last thing dictated, as it went out, for the tray's Copy last dictation. None: nothing with text.
pub fn last_text() -> Option<String> {
    entries().iter().find_map(final_text)
}

pub fn last_text_in(raw: &str) -> Option<String> {
    entries_in(raw).iter().find_map(final_text)
}

/// Recognition failed (no text) and the user didn't cancel it: the speech model failed, was too slow, the app quit
/// before the text came (the Mac's DictationRetry.failed).
pub fn failed(e: &Value) -> bool {
    let reason = e["reason"].as_str().unwrap_or("");
    e["text"].as_str().unwrap_or("").is_empty() && reason.starts_with("asr_failed") && reason != CANCELLED_REASON
}

/// Its recording is still on disk.
pub fn audio_kept(e: &Value) -> bool {
    e["audio"].as_str().is_some_and(|a| {
        let p = std::path::Path::new(a);
        if p.is_absolute() { p.is_file() } else { dir().join(a).is_file() }
    })
}

/// The tray's row for the last dictation (the Mac's DictationRetry.MenuRow).
#[derive(Clone, Debug, PartialEq)]
pub enum MenuRow {
    /// copy this text (the newest dictation with text)
    Copy(String),
    /// retry this entry (the newest, failed, its recording kept)
    Retry(Value),
}

/// `entries` newest first; `audio_kept`: its recording is still on disk; `can_retry`: Retry works here. A cancelled
/// or recording-less failed take leaves Copy of the last text.
pub fn menu_row(entries: &[Value], audio_kept: impl Fn(&Value) -> bool, can_retry: bool) -> Option<MenuRow> {
    if let Some(first) = entries.first().filter(|f| can_retry && failed(f) && audio_kept(f)) {
        return Some(MenuRow::Retry(first.clone()));
    }
    entries.iter().find_map(final_text).map(MenuRow::Copy)
}

/// The tray's row now.
pub fn menu_row_now() -> Option<MenuRow> {
    menu_row(&entries(), audio_kept, CAN_RETRY)
}

/// "14:02 · 0:12" (en: "2:02 PM · 0:12"; another day: "Nov 15 2:02 PM"): when a take was, and how long — the tray's
/// Retry row says which take it is.
pub fn when_and_length(e: &Value, now: chrono::DateTime<chrono::Local>, zh: bool) -> String {
    let secs = e["duration"].as_f64().unwrap_or(0.0).max(0.0).round() as u64;
    let length = format!("{}:{:02}", secs / 60, secs % 60);
    let Some(t) = e["t"].as_str().and_then(|t| chrono::DateTime::parse_from_rfc3339(t).ok()) else { return length };
    let t = t.with_timezone(&chrono::Local);
    let time = match (zh, t.date_naive() == now.date_naive()) {
        (true, true) => t.format("%H:%M").to_string(),
        (true, false) => t.format("%-m月%-d日 %H:%M").to_string(),
        (false, true) => t.format("%-I:%M %p").to_string(),
        (false, false) => t.format("%b %-d %-I:%M %p").to_string(),
    };
    format!("{time} · {length}")
}

fn run(runner: &Runner, args: &[&str], stdin: Option<&Value>) -> R<Value> {
    let a: Vec<String> = args.iter().map(|s| s.to_string()).collect();
    let body = stdin.map(|v| v.to_string().into_bytes());
    runner
        .run("dictation.py", &a, body.as_deref(), Duration::from_secs(60))
        .map_err(String::from)
}

fn retention_days(cfg: &Value) -> u64 {
    cfg.pointer("/record/dictation/retention_days")
        .and_then(Value::as_u64)
        .unwrap_or(30)
}

/// What the page reads besides the file: where the recording is (for playback, through the asset protocol).
fn with_audio_path(mut e: Value) -> Value {
    if let Some(a) = e.get("audio").and_then(Value::as_str) {
        let p = if std::path::Path::new(a).is_absolute() {
            PathBuf::from(a)
        } else {
            dir().join(a)
        };
        if p.is_file() {
            e["audio_path"] = json!(p.to_string_lossy());
        }
    }
    e
}

/// An entry as the file keeps it (without what the page added).
fn as_stored(mut e: Value) -> Value {
    if let Some(o) = e.as_object_mut() {
        o.remove("audio_path");
    }
    e
}

fn run_team(runner: &Runner, args: &[&str], stdin: Option<&Value>) -> R<Value> {
    let a: Vec<String> = args.iter().map(|s| s.to_string()).collect();
    let body = stdin.map(|v| v.to_string().into_bytes());
    let mut env: Vec<(&'static str, String)> = Vec::new();
    if crate::team_auth::is_signed_in() && !crate::team_auth::gate_bypassed() {
        let _ = crate::team_auth::ensure_access_token_blocking(false);
        if let Some((url, tok, _, _)) = crate::team_auth::current_credentials() {
            env.push(("BLURT_TEAM_SERVER_URL", url));
            env.push(("BLURT_TEAM_TOKEN", tok));
        }
    }
    if env.is_empty() {
        runner
            .run("dictation.py", &a, body.as_deref(), Duration::from_secs(60))
            .map_err(String::from)
    } else {
        runner
            .run_env("dictation.py", &a, body.as_deref(), Duration::from_secs(60), &env)
            .map_err(String::from)
    }
}

#[tauri::command(async)]
pub fn dictation_history(app: AppHandle) -> R<Value> {
    let runner = app.state::<AppState>().runner();
    if !PRUNED.swap(true, Ordering::SeqCst) {
        std::thread::spawn(move || {
            let _ = run(&runner, &["prune"], None);
        });
    }
    let _ = app
        .asset_protocol_scope()
        .allow_directory(dir().join("audio"), false);
    let local_entries: Vec<Value> = entries().into_iter().map(with_audio_path).collect();
    let merged = if crate::team_auth::is_signed_in() && !crate::team_auth::gate_bypassed() {
        let cache = load_cloud_cache();
        if cache.is_empty() {
            local_entries
        } else {
            merge_local_and_cloud(local_entries, &cache)
        }
    } else {
        local_entries
    };
    let cfg = settings::read_config();
    let ready = crate::team_auth::is_signed_in() || super::commands::READY.lock().unwrap().unwrap_or(false);
    Ok(json!({
        "entries": merged,
        "retention_days": retention_days(&cfg),
        "enabled": cfg.pointer("/record/dictation/enabled").and_then(Value::as_bool).unwrap_or(true),
        "ready": ready,
        "can_retry": cfg!(windows),
    }))
}

/// Pulls cloud dictation voice_assets (including deletion tombstones), updates local cache,
/// propagates cross-device deletions to local `history.jsonl`, and emits `dictation://changed`.
#[tauri::command]
pub async fn dictation_history_sync(app: AppHandle) -> R<Value> {
    if !crate::team_auth::is_signed_in() || crate::team_auth::gate_bypassed() {
        return Ok(json!({ "ok": true, "synced": 0 }));
    }
    let resp = crate::team_cloud::voice_assets_list(Some("dictation"), None, true, 500)
        .await
        .map_err(|e| e.message)?;
    let list = resp["assets"].as_array().cloned().unwrap_or_default();
    let mut cache = load_cloud_cache();
    let mut deleted_ids = Vec::<String>::new();
    for item in &list {
        let take_id = item["take_id"].as_str().unwrap_or("").trim().to_string();
        if take_id.is_empty() {
            continue;
        }
        if !item["deleted_at"].is_null() && item["deleted_at"].as_str().is_some_and(|s| !s.is_empty()) {
            deleted_ids.push(take_id.clone());
        }
        cache.insert(take_id, item.clone());
    }
    save_cloud_cache(&cache);

    // Propagate cross-device tombstones to local history.jsonl (without calling cloud delete again).
    if !deleted_ids.is_empty() {
        let local_ids: std::collections::HashSet<String> = entries()
            .into_iter()
            .filter_map(|e| e["id"].as_str().map(String::from))
            .collect();
        let to_drop: Vec<String> = deleted_ids
            .into_iter()
            .filter(|id| local_ids.contains(id))
            .collect();
        if !to_drop.is_empty() {
            let runner = app.state::<AppState>().runner();
            let _ = tauri::async_runtime::spawn_blocking(move || {
                let mut args = vec!["delete"];
                let refs: Vec<&str> = to_drop.iter().map(String::as_str).collect();
                args.extend(refs);
                let _ = run(&runner, &args, None);
            })
            .await;
        }
    }

    changed(&app);
    Ok(json!({ "ok": true, "synced": list.len() }))
}

/// Commits a dictation deletion AFTER the client Undo toast expires naturally:
/// 1. When signed into Team Cloud, sends idempotent DELETE / batch-delete to the server FIRST.
/// 2. Only after server confirms success, deletes local history entry & audio and updates cloud cache.
/// 3. On failure, returns typed error (`offline` | `timeout` | `server`) so UI can restore or reconcile.
#[tauri::command]
pub async fn dictation_history_commit_delete(app: AppHandle, ids: Vec<String>) -> R<Value> {
    let ids: Vec<String> = ids
        .into_iter()
        .map(|s| s.trim().to_string())
        .filter(|s| !s.is_empty())
        .collect();
    if ids.is_empty() {
        return Ok(json!({ "ok": true, "deleted": 0 }));
    }

    if crate::team_auth::is_signed_in() && !crate::team_auth::gate_bypassed() {
        let cloud_res = if ids.len() == 1 {
            crate::team_cloud::voice_asset_delete(&ids[0]).await
        } else {
            crate::team_cloud::voice_assets_batch_delete(&ids).await
        };
        if let Err(err) = cloud_res {
            let low = err.message.to_lowercase();
            let kind = if err.status == 0 && (low.contains("timed out") || low.contains("timeout")) {
                "timeout"
            } else if err.status == 0 || low.contains("dns") || low.contains("connect") || low.contains("network") {
                "offline"
            } else {
                "server"
            };
            return Ok(json!({
                "ok": false,
                "error_kind": kind,
                "error": err.message,
            }));
        }
    }

    // Server confirmed (or local-only mode): remove local entries and audio files now.
    let mut cache = load_cloud_cache();
    for id in &ids {
        cache.remove(id);
    }
    save_cloud_cache(&cache);

    let local_ids: std::collections::HashSet<String> = entries()
        .into_iter()
        .filter_map(|e| e["id"].as_str().map(String::from))
        .collect();
    let local_to_delete: Vec<String> = ids
        .iter()
        .filter(|id| local_ids.contains(*id))
        .cloned()
        .collect();

    if !local_to_delete.is_empty() {
        let runner = app.state::<AppState>().runner();
        let del_ids = local_to_delete.clone();
        let _ = tauri::async_runtime::spawn_blocking(move || {
            let mut args = vec!["delete"];
            let refs: Vec<&str> = del_ids.iter().map(String::as_str).collect();
            args.extend(refs);
            let _ = run(&runner, &args, None);
            // Purge the temporary audio/.deleted/ copies immediately since Undo window has expired.
            let deleted_dir = dir().join("audio").join(".deleted");
            for id in &del_ids {
                let _ = std::fs::remove_file(deleted_dir.join(format!("{id}.wav")));
            }
        })
        .await;
    }

    changed(&app);
    Ok(json!({ "ok": true, "deleted": ids.len() }))
}

/// Moves one dictation into a server project, or to Unassigned when `project_id` is null or empty.
/// Only my own dictations can be moved; the server refuses a project I can't add to.
#[tauri::command]
pub async fn dictation_history_move(app: AppHandle, take_id: String, project_id: Option<String>) -> R<Value> {
    let res = crate::team_cloud::voice_asset_move(&take_id, project_id.as_deref())
        .await
        .map_err(|e| e.message)?;
    if res["asset"].is_object() {
        let mut cache = load_cloud_cache();
        cache.insert(take_id.trim().to_string(), res["asset"].clone());
        save_cloud_cache(&cache);
    }
    changed(&app);
    Ok(json!({ "ok": true, "asset": res["asset"].clone() }))
}

/// Fetches a short-lived presigned playback URL for a cloud-archived dictation WAV.
#[tauri::command]
pub async fn dictation_history_audio_url(take_id: String) -> R<Value> {
    crate::team_cloud::voice_asset_audio_url(&take_id)
        .await
        .map_err(|e| e.message)
}

#[tauri::command(async)]
pub fn dictation_history_edit(app: AppHandle, edit: Value) -> R<Value> {
    let runner = app.state::<AppState>().runner();
    match edit["op"].as_str() {
        Some("delete") => {
            let ids: Vec<&str> = edit["ids"]
                .as_array()
                .map(|a| a.iter().filter_map(Value::as_str).collect())
                .unwrap_or_default();
            if ids.is_empty() {
                return Ok(json!({"ok": true, "deleted": []}));
            }
            let mut args = vec!["delete"];
            args.extend(ids);
            run(&runner, &args, None)
        }
        Some("restore") => {
            let entries: Vec<Value> = edit["entries"]
                .as_array()
                .cloned()
                .unwrap_or_default()
                .into_iter()
                .map(as_stored)
                .collect();
            run(&runner, &["restore"], Some(&json!({ "entries": entries })))
        }
        Some("correct") => {
            let id = edit["id"].as_str().ok_or("correct: no id")?;
            match edit["text"].as_str() {
                Some(t) => run_team(&runner, &["correct", id, "--text", t], None),
                None => run_team(&runner, &["correct", id], None),
            }
        }
        Some("clear") => run(&runner, &["clear"], None),
        other => Err(format!("unknown history edit {other:?}")),
    }
}

/// Turn into Item: `dictation.py item ID --project <the current project, else Unassigned> --lang`.
#[tauri::command(async)]
pub fn dictation_history_item(
    app: AppHandle,
    id: String,
    project: Option<String>,
    lang: Option<String>,
) -> R<Value> {
    let runner = app.state::<AppState>().runner();
    let project = project
        .filter(|p| !p.is_empty() && p != "auto")
        .unwrap_or_else(|| "inbox".into());
    let mut args = vec!["item", id.as_str(), "--project", project.as_str()];
    let lang = lang.map(|l| if l.starts_with("zh") { "zh".to_string() } else { "en".to_string() });
    if let Some(l) = &lang {
        args.extend(["--lang", l.as_str()]);
    }
    let out = run(&runner, &args, None)?;
    crate::items::bump();
    if let Some(uid) = out.pointer("/item/uid").and_then(Value::as_str).filter(|u| !u.is_empty()) {
        crate::team_sync::enqueue_sync(&app, &[uid.to_string()]);
    }
    Ok(out)
}

/// The take as it should read after Retry (`heard`: raw, text, polished, model, fell_back, reason, timings): heard
/// again, polished again, copied — the Mac's retry from the history.
#[cfg_attr(not(dict), allow(dead_code))]
fn retried(old: &Value, heard: &Value) -> Value {
    let mut e = as_stored(old.clone());
    if let (Some(o), Some(h)) = (e.as_object_mut(), heard.as_object()) {
        o.remove("corrected"); // a correction of the text that was there before
        for (k, v) in h {
            o.insert(k.clone(), v.clone());
        }
        o.insert("insert".into(), json!("copied"));
    }
    e
}

/// Retry: the whole recording heard again with today's settings, polished, written back and copied.
#[tauri::command(async)]
pub fn dictation_retry(app: AppHandle, id: String) -> R<Value> {
    retry(&app, &id)
}

#[cfg(dict)]
fn retry(app: &AppHandle, id: &str) -> R<Value> {
    use std::time::Instant;
    use tauri_plugin_clipboard_manager::ClipboardExt;
    let runner = app.state::<AppState>().runner();
    let old = entries()
        .into_iter()
        .find(|e| e["id"] == json!(id))
        .ok_or_else(|| format!("no dictation {id} [not_found]"))?;
    let wav = old["audio"]
        .as_str()
        .map(|a| dir().join(a))
        .filter(|p| p.is_file())
        .ok_or("The recording no longer exists [retry_gone]")?;
    let t0 = Instant::now();
    let raw = super::engine::recognise(&runner, &wav, "", Some("dictation"))
        .map_err(|code| format!("not recognized [{code}]"))?;
    if raw.trim().is_empty() {
        return Err("nothing was heard [nothing]".into());
    }
    let asr_ms = t0.elapsed().as_millis() as u64;
    let structured = old["style"].as_str() == Some("structured");
    let p = super::engine::polish_text_with(
        &runner,
        &raw,
        old["app"].as_str().map(String::from),
        structured,
        false,
        Some(id),
        Some("dictation"),
        // the take keeps the project it already has on the server
        None,
    );
    let e = retried(
        &old,
        &json!({"raw": raw, "text": p.text, "polished": p.polished, "model": p.model, "fell_back": p.fell_back,
                "reason": p.reason, "asr_ms": asr_ms, "polish_ms": p.ms}),
    );
    run(&runner, &["restore"], Some(&json!({ "entries": [e.clone()] })))?;
    let _ = app.clipboard().write_text(e["text"].as_str().unwrap_or("").to_string());
    changed(app); // the tray's Retry row, Home's row
    Ok(json!({"ok": true, "entry": with_audio_path(e)}))
}

#[cfg(not(dict))]
fn retry(_app: &AppHandle, _id: &str) -> R<Value> {
    Err("Retry isn't available on this system yet [unsupported]".into())
}

// ------------------------------------------------------------------ Re-recognize (preview / cancel / apply)

static CANCELLED_JOBS: OnceLock<Mutex<HashSet<String>>> = OnceLock::new();
static TEMP_AUDIO_SEQ: AtomicU64 = AtomicU64::new(1);

fn cancelled_jobs() -> &'static Mutex<HashSet<String>> {
    CANCELLED_JOBS.get_or_init(|| Mutex::new(HashSet::new()))
}

fn mark_cancelled(job_id: &str) {
    let trimmed = job_id.trim();
    if trimmed.is_empty() {
        return;
    }
    let mut set = cancelled_jobs().lock().unwrap();
    if set.len() > 256 {
        set.clear();
    }
    set.insert(trimmed.to_string());
}

fn is_cancelled(job_id: &str) -> bool {
    let trimmed = job_id.trim();
    !trimmed.is_empty() && cancelled_jobs().lock().unwrap().contains(trimmed)
}

fn clear_cancelled(job_id: &str) {
    let trimmed = job_id.trim();
    if !trimmed.is_empty() {
        cancelled_jobs().lock().unwrap().remove(trimmed);
    }
}

#[cfg_attr(not(dict), allow(dead_code))]
struct JobCleanup(String);

impl Drop for JobCleanup {
    fn drop(&mut self) {
        clear_cancelled(&self.0);
    }
}

#[cfg_attr(not(dict), allow(dead_code))]
struct TempAudioGuard(Option<PathBuf>);

impl Drop for TempAudioGuard {
    fn drop(&mut self) {
        if let Some(p) = self.0.take() {
            let _ = std::fs::remove_file(p);
        }
    }
}

#[cfg(dict)]
fn audio_download_client() -> reqwest::Client {
    static CLIENT: OnceLock<reqwest::Client> = OnceLock::new();
    CLIENT
        .get_or_init(|| {
            reqwest::Client::builder()
                .timeout(Duration::from_secs(120))
                .build()
                .expect("build rerecognize audio client")
        })
        .clone()
}

/// Apply a preview re-recognize result onto an existing entry while preserving metadata
/// (`id`, `t`, `app`, `bundle`, `duration`, `audio`, `insert`, `item`, `item_uid`, `style`, etc.)
/// and clearing any previous user correction.
pub(crate) fn applied_rerecognize(old: &Value, preview: &Value) -> Value {
    let mut e = as_stored(old.clone());
    if let Some(o) = e.as_object_mut() {
        o.remove("corrected");
        if let Some(raw) = preview.get("raw").and_then(Value::as_str) {
            o.insert("raw".into(), json!(raw));
        }
        if let Some(pol) = preview.get("polished") {
            o.insert("polished".into(), pol.clone());
        }
        if let Some(text) = preview
            .get("text")
            .and_then(Value::as_str)
            .or_else(|| preview.get("raw").and_then(Value::as_str))
        {
            o.insert("text".into(), json!(text));
        }
        if let Some(asr_model) = preview.get("asr_model") {
            if !asr_model.is_null() {
                o.insert("asr_model".into(), asr_model.clone());
            }
        }
        if let Some(model) = preview.get("model") {
            o.insert("model".into(), model.clone());
        }
        if let Some(fell_back) = preview.get("fell_back") {
            o.insert("fell_back".into(), fell_back.clone());
        }
        if let Some(reason) = preview.get("reason") {
            o.insert("reason".into(), reason.clone());
        }
        if let Some(asr_ms) = preview.get("asr_ms") {
            if !asr_ms.is_null() {
                o.insert("asr_ms".into(), asr_ms.clone());
            }
        }
        if let Some(polish_ms) = preview.get("polish_ms") {
            if !polish_ms.is_null() {
                o.insert("polish_ms".into(), polish_ms.clone());
            }
        }
        if let Some(asr_chunks) = preview.get("asr_chunks") {
            if !asr_chunks.is_null() {
                o.insert("asr_chunks".into(), asr_chunks.clone());
            }
        }
    }
    e
}

#[cfg(dict)]
fn find_entry_for_rerecognize(id: &str) -> Option<Value> {
    let signed_in = crate::team_auth::is_signed_in() && !crate::team_auth::gate_bypassed();
    if let Some(mut local) = entries().into_iter().find(|e| e["id"] == json!(id)) {
        if signed_in {
            let cache = load_cloud_cache();
            if let Some(c) = cache.get(id) {
                overlay_cloud_fields(&mut local, c);
            }
        }
        return Some(with_audio_path(local));
    }
    if signed_in {
        let cache = load_cloud_cache();
        if let Some(c) = cache.get(id) {
            let mut single = std::collections::HashMap::new();
            single.insert(id.to_string(), c.clone());
            return merge_local_and_cloud(Vec::new(), &single).into_iter().next();
        }
    }
    None
}

/// Cancel an in-flight re-recognize preview job cleanly.
#[tauri::command]
pub fn dictation_rerecognize_cancel(job_id: String) -> R<Value> {
    mark_cancelled(&job_id);
    Ok(json!({ "ok": true }))
}

/// Preview re-recognition of a dictation recording without modifying history, clipboard, or cloud archival.
#[tauri::command]
pub async fn dictation_rerecognize_preview(app: AppHandle, id: String, job_id: String) -> R<Value> {
    #[cfg(not(dict))]
    {
        let _ = (app, id, job_id);
        return Err("Re-recognize isn't available on this system yet [unsupported]".into());
    }
    #[cfg(dict)]
    {
        use std::time::Instant;

        let _cleanup = JobCleanup(job_id.clone());
        if is_cancelled(&job_id) {
            return Err("cancelled [cancelled]".into());
        }
        let entry = find_entry_for_rerecognize(&id)
            .ok_or_else(|| format!("no dictation {id} [not_found]"))?;

        // Resolve local audio file or download cloud-archived recording into a temporary WAV.
        let local_wav = entry["audio"]
            .as_str()
            .map(|a| {
                let p = PathBuf::from(a);
                if p.is_absolute() { p } else { dir().join(a) }
            })
            .filter(|p| p.is_file());

        let mut _temp_guard = TempAudioGuard(None);
        let wav_path = if let Some(p) = local_wav {
            p
        } else if entry["cloud_has_audio"] == json!(true)
            && crate::team_auth::is_signed_in()
            && !crate::team_auth::gate_bypassed()
        {
            let info = crate::team_cloud::voice_asset_audio_url(&id).await.map_err(|e| {
                if e.status == 404 || e.code == "not_found" {
                    "The recording no longer exists [retry_gone]".to_string()
                } else {
                    e.message
                }
            })?;
            if is_cancelled(&job_id) {
                return Err("cancelled [cancelled]".into());
            }
            let dl_url = info["download_url"]
                .as_str()
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .ok_or_else(|| "The recording no longer exists [retry_gone]".to_string())?;
            let resp = audio_download_client()
                .get(dl_url)
                .send()
                .await
                .map_err(|e| format!("audio download failed: {e}"))?;
            let status = resp.status();
            if status.as_u16() == 404 {
                return Err("The recording no longer exists [retry_gone]".into());
            }
            if !status.is_success() {
                return Err(format!("audio download HTTP {}", status.as_u16()));
            }
            let bytes = resp
                .bytes()
                .await
                .map_err(|e| format!("audio download read failed: {e}"))?;
            if bytes.is_empty() {
                return Err("The recording no longer exists [retry_gone]".into());
            }
            if is_cancelled(&job_id) {
                return Err("cancelled [cancelled]".into());
            }
            let seq = TEMP_AUDIO_SEQ.fetch_add(1, Ordering::Relaxed);
            let safe_id: String = id
                .chars()
                .map(|c| if c.is_ascii_alphanumeric() || c == '-' || c == '_' { c } else { '_' })
                .collect();
            let tmp_path = std::env::temp_dir().join(format!("yapper-rerec-{safe_id}-{seq}.wav"));
            std::fs::write(&tmp_path, &bytes)
                .map_err(|e| format!("failed to write temp audio: {e}"))?;
            _temp_guard = TempAudioGuard(Some(tmp_path.clone()));
            let _ = app.emit(
                "dictation://rerecognize-phase",
                json!({ "job_id": job_id, "phase": "transcribing" }),
            );
            tmp_path
        } else {
            return Err("The recording no longer exists [retry_gone]".into());
        };

        let runner = app.state::<AppState>().runner();
        let id_clone = id.clone();
        let job_id_clone = job_id.clone();
        let entry_clone = entry.clone();

        let res = tauri::async_runtime::spawn_blocking(move || -> R<Value> {
            let give_up = || is_cancelled(&job_id_clone);
            if give_up() {
                return Err("cancelled [cancelled]".into());
            }
            let asr_ctx = super::engine::AsrCtx {
                before: entry_clone["before"].as_str().unwrap_or("").to_string(),
                hint: entry_clone["hint"].as_str().unwrap_or("").to_string(),
                app: entry_clone["app_name"]
                    .as_str()
                    .or_else(|| entry_clone["app"].as_str())
                    .unwrap_or("")
                    .to_string(),
                app_bundle: entry_clone["bundle"].as_str().unwrap_or("").to_string(),
                project_id: None,
                ..Default::default()
            };
            let t0 = Instant::now();
            let rec = super::engine::recognise_preview(&runner, &wav_path, &asr_ctx, Some(&give_up))
                .map_err(|code| {
                    if code == "cancelled" || give_up() {
                        "cancelled [cancelled]".to_string()
                    } else {
                        format!("not recognized [{code}]")
                    }
                })?;
            if give_up() {
                return Err("cancelled [cancelled]".into());
            }
            if rec.text.trim().is_empty() {
                return Err("nothing was heard [nothing]".into());
            }
            let asr_ms = t0.elapsed().as_millis() as u64;

            let style_str = entry_clone["style"].as_str();
            let was_polish_off = entry_clone["polished"].is_null()
                && !entry_clone["fell_back"].as_bool().unwrap_or(false);
            let app_for_polish = entry_clone["bundle"]
                .as_str()
                .or_else(|| entry_clone["app"].as_str());
            let p = super::engine::polish_preview(
                &runner,
                &rec.text,
                app_for_polish,
                style_str,
                was_polish_off,
                Some(&id_clone),
                Some(&give_up),
            );
            if give_up() {
                return Err("cancelled [cancelled]".into());
            }
            Ok(json!({
                "ok": true,
                "raw": rec.text,
                "polished": p.polished,
                "text": p.text,
                "asr_model": rec.model,
                "model": p.model,
                "fell_back": p.fell_back,
                "reason": p.reason,
                "asr_ms": asr_ms,
                "polish_ms": p.ms,
                "asr_chunks": rec.chunks,
            }))
        })
        .await
        .map_err(|e| format!("re-recognize task failed: {e}"))??;

        Ok(res)
    }
}

/// Apply an accepted re-recognize preview result to local history and (when signed in) Team Cloud.
#[tauri::command]
pub async fn dictation_rerecognize_apply(app: AppHandle, id: String, result: Value) -> R<Value> {
    let raw = result["raw"]
        .as_str()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .ok_or("re-recognize apply: empty raw text")?
        .to_string();
    let text = result["text"]
        .as_str()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or(&raw)
        .to_string();
    let polished = result["polished"]
        .as_str()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(String::from);
    let asr_model = result["asr_model"]
        .as_str()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(String::from);
    let polish_model = result["model"]
        .as_str()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(String::from);
    let asr_chunks = result["asr_chunks"].as_u64();

    let signed_in = crate::team_auth::is_signed_in() && !crate::team_auth::gate_bypassed();
    let local_old = entries().into_iter().find(|e| e["id"] == json!(id));

    if local_old.is_none() && !(signed_in && load_cloud_cache().contains_key(&id)) {
        return Err(format!("no dictation {id} [not_found]"));
    }

    let mut updated_local: Option<Value> = None;
    if let Some(old) = &local_old {
        let updated = applied_rerecognize(old, &result);
        let runner = app.state::<AppState>().runner();
        let to_store = updated.clone();
        tauri::async_runtime::spawn_blocking(move || {
            run(&runner, &["restore"], Some(&json!({ "entries": [to_store] })))
        })
        .await
        .map_err(|e| format!("restore task failed: {e}"))??;
        updated_local = Some(updated);
    }

    let mut updated_cloud_asset: Option<Value> = None;
    if signed_in {
        let mut payload = json!({
            "take_id": id,
            "source_type": "dictation",
            "raw_text": raw,
            "polished_text": polished.as_deref().unwrap_or(""),
            "clear_corrected": true,
        });
        if let Some(m) = &asr_model {
            payload["asr_model"] = json!(m);
        }
        if let Some(pm) = &polish_model {
            payload["polish_model"] = json!(pm);
        }
        if let Some(chunks) = asr_chunks {
            payload["metadata"] = json!({ "asr_chunks": chunks });
        }
        match crate::team_cloud::finalize_voice_asset(payload).await {
            Ok(res) => {
                let mut cache = load_cloud_cache();
                if res["asset"].is_object() {
                    let asset = res["asset"].clone();
                    cache.insert(id.clone(), asset.clone());
                    save_cloud_cache(&cache);
                    updated_cloud_asset = Some(asset);
                } else if let Some(existing) = cache.get_mut(&id) {
                    if let Some(obj) = existing.as_object_mut() {
                        obj.insert("raw_text".into(), json!(raw));
                        obj.insert("polished_text".into(), json!(polished.as_deref().unwrap_or("")));
                        obj.remove("corrected_text");
                        if let Some(m) = &asr_model {
                            obj.insert("asr_model".into(), json!(m));
                        }
                        if let Some(pm) = &polish_model {
                            obj.insert("polish_model".into(), json!(pm));
                        }
                        if let Some(chunks) = asr_chunks {
                            let meta = obj.entry("metadata").or_insert_with(|| json!({}));
                            if let Some(mo) = meta.as_object_mut() {
                                mo.insert("asr_chunks".into(), json!(chunks));
                            }
                        }
                    }
                    updated_cloud_asset = Some(existing.clone());
                    save_cloud_cache(&cache);
                }
            }
            Err(e) => {
                if local_old.is_none() {
                    return Err(e.message);
                }
                crate::app_log::error(
                    "dictation",
                    &format!("rerecognize finalize_voice_asset failed for {id}: {e}"),
                );
                // Clear stale corrected_text in local cache so overlay_cloud_fields doesn't resurrect it.
                let mut cache = load_cloud_cache();
                if let Some(existing) = cache.get_mut(&id) {
                    if let Some(obj) = existing.as_object_mut() {
                        obj.remove("corrected_text");
                    }
                    save_cloud_cache(&cache);
                }
            }
        }
    }

    let returned_entry = if let Some(mut loc) = updated_local {
        if let Some(c) = &updated_cloud_asset {
            overlay_cloud_fields(&mut loc, c);
        } else if signed_in {
            let cache = load_cloud_cache();
            if let Some(c) = cache.get(&id) {
                overlay_cloud_fields(&mut loc, c);
            }
        }
        with_audio_path(loc)
    } else if let Some(c) = updated_cloud_asset {
        let mut single = std::collections::HashMap::new();
        single.insert(id.clone(), c);
        merge_local_and_cloud(Vec::new(), &single)
            .into_iter()
            .next()
            .unwrap_or_else(|| json!({ "id": id, "raw": raw, "polished": polished, "text": text }))
    } else {
        json!({ "id": id, "raw": raw, "polished": polished, "text": text })
    };

    changed(&app);
    Ok(json!({ "ok": true, "entry": returned_entry }))
}

/// The tray's Retry last dictation (and the Mac's menu-bar row): the recording heard again, the text onto the clipboard
/// only — by then the user may be anywhere, so it is never pasted — and the usual "Copied" line. The island says it is
/// at work meanwhile; a take that fails again says so and keeps its row in the tray.
pub fn retry_from_tray(app: &AppHandle, id: String) {
    use crate::island;
    const KEY: &str = "dictation.retry_last";
    let line = |msg: &str, mark: Option<&str>, ms: u64| {
        let mut op = json!({"op": "toast", "kind": "dictation", "msg": msg, "key": KEY, "ms": ms});
        if let Some(m) = mark {
            op["mark"] = json!(m);
        }
        island::send(app, op);
    };
    // the take's own failure line and its Retry: this is that Retry
    island::send(app, json!({"op": "toast_drop", "keys": [super::flow::toast_keys::failed(&id)]}));
    line("island.dictation.transcribing", Some("spinner"), 60_000);
    match retry(app, &id) {
        Ok(_) => line("dictation.toast.copied", Some("check"), 2400),
        Err(e) if e.contains("[retry_gone]") => line("dictation.toast.retry_gone", Some("warning"), 3000),
        Err(_) => line("dictation.toast.asr_failed", Some("warning"), 5000),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn last_text_applies_the_edit_lines() {
        let raw = [
            r#"{"id":"a","t":"2026-11-16T10:00:00Z","raw":"one","text":"One."}"#,
            r#"{"id":"b","t":"2026-11-16T11:00:00Z","raw":"two","text":"Two."}"#,
            r#"{"id":"c","t":"2026-11-16T12:00:00Z","raw":"","text":""}"#,
            r#"{"op":"correct","id":"b","text":"Two!"}"#,
        ]
        .join("\n");
        assert_eq!(last_text_in(&raw).as_deref(), Some("Two!"));
        let raw = format!("{raw}\n{}", r#"{"op":"delete","ids":["b"]}"#);
        assert_eq!(last_text_in(&raw).as_deref(), Some("One."));
        let raw = format!("{raw}\n{}", r#"{"op":"clear"}"#);
        assert_eq!(last_text_in(&raw), None);
    }

    fn ok(id: &str, t: &str, text: &str) -> Value {
        json!({"id": id, "t": t, "raw": text, "text": text, "reason": null, "insert": "pasted", "duration": 2.0})
    }
    fn failed_take(id: &str, t: &str, reason: &str) -> Value {
        json!({"id": id, "t": t, "raw": "", "text": "", "reason": reason, "insert": "none", "duration": 12.4,
               "audio": format!("audio/{id}.wav")})
    }
    fn id(r: Option<MenuRow>) -> Option<String> {
        r.map(|r| match r {
            MenuRow::Copy(t) => format!("copy:{t}"),
            MenuRow::Retry(e) => format!("retry:{}", e["id"].as_str().unwrap()),
        })
    }

    #[test]
    fn a_failed_take_is_not_a_cancelled_one() {
        assert!(failed(&failed_take("f", "", "asr_failed:timeout")));
        assert!(failed(&failed_take("i", "", "asr_failed:interrupted")));
        assert!(failed(&failed_take("m", "", "asr_failed:model_missing")));
        assert!(!failed(&failed_take("c", "", CANCELLED_REASON)));
        assert!(!failed(&ok("a", "", "hello")));
        assert!(!failed(&json!({"id": "x", "raw": "", "text": "", "reason": "nothing"})));
    }

    #[test]
    fn the_tray_retries_the_last_take_when_it_failed() {
        let kept = |_: &Value| true;
        let gone = |_: &Value| false;
        let es = [failed_take("f", "2026-11-16T14:02:00+08:00", "asr_failed:timeout"), ok("a", "2026-11-16T14:00:00+08:00", "hello")];
        assert_eq!(id(menu_row(&es, kept, true)), Some("retry:f".into()));
        // its recording gone, or Retry not on this system: Copy of the last text, as before
        assert_eq!(id(menu_row(&es, gone, true)), Some("copy:hello".into()));
        assert_eq!(id(menu_row(&es, kept, false)), Some("copy:hello".into()));
        // a cancelled take was meant: never offered in the tray
        let es = [failed_take("c", "2026-11-16T14:02:00+08:00", CANCELLED_REASON), ok("a", "2026-11-16T14:00:00+08:00", "hello")];
        assert_eq!(id(menu_row(&es, kept, true)), Some("copy:hello".into()));
        assert_eq!(id(menu_row(&es[..1], kept, true)), None);
        assert_eq!(id(menu_row(&[], kept, true)), None);
        // only the newest: an older failure under a newer dictation is the Dictation page's
        let es = [ok("a", "2026-11-16T14:05:00+08:00", "hello"), failed_take("f", "2026-11-16T14:02:00+08:00", "asr_failed:timeout")];
        assert_eq!(id(menu_row(&es, kept, true)), Some("copy:hello".into()));
    }

    #[test]
    fn entries_are_newest_first_with_the_edits_applied() {
        let raw = [
            r#"{"id":"a","t":"2026-11-16T10:00:00Z","raw":"one","text":"One."}"#,
            r#"{"id":"f","t":"2026-11-16T12:00:00Z","raw":"","text":"","reason":"asr_failed:timeout"}"#,
            r#"{"id":"b","t":"2026-11-16T11:00:00Z","raw":"two","text":"Two."}"#,
        ]
        .join("\n");
        let ids: Vec<_> = entries_in(&raw).iter().map(|e| e["id"].as_str().unwrap().to_string()).collect();
        assert_eq!(ids, ["f", "b", "a"]);
        let raw = format!("{raw}\n{}", r#"{"op":"delete","ids":["f"]}"#);
        assert_eq!(entries_in(&raw)[0]["id"], json!("b"));
    }

    #[test]
    fn history_shows_each_dictations_project_from_the_cloud() {
        let cloud: std::collections::HashMap<String, Value> = [
            ("a".to_string(), json!({"take_id": "a", "deleted_at": null, "project_id": "01GW", "project_name": "Gateway",
                "project_memory_status": "filtered_non_work", "project_summary": ""})),
            ("c".to_string(), json!({"take_id": "c", "deleted_at": null, "timestamp": "2026-11-16T12:00:00Z", "raw_text": "hi",
                "project_id": "01GW", "project_name": "Gateway", "project_memory_status": "included", "project_summary": "Did X"})),
        ]
        .into_iter()
        .collect();
        let local = vec![ok("a", "2026-11-16T10:00:00Z", "one"), ok("b", "2026-11-16T11:00:00Z", "two")];
        let out = merge_local_and_cloud(local, &cloud);
        let row = |id: &str| out.iter().find(|e| e["id"] == json!(id)).unwrap().clone();
        assert_eq!(row("a")["project_id"], json!("01GW"));
        assert_eq!(row("a")["project_name"], json!("Gateway"));
        assert_eq!(row("a")["project_memory_status"], json!("filtered_non_work"));
        assert_eq!(row("c")["project_name"], json!("Gateway"));
        assert_eq!(row("c")["project_summary"], json!("Did X"));
        // a local take the cloud doesn't know (from before the upgrade, or not signed in) has no project: Unassigned
        assert!(row("b")["project_id"].is_null());
        assert!(row("b").get("project_name").is_none());
    }

    #[test]
    fn the_retry_row_says_when_and_how_long() {
        use chrono::TimeZone;
        let now = chrono::Local.with_ymd_and_hms(2026, 11, 16, 15, 0, 0).unwrap();
        let at = chrono::Local.with_ymd_and_hms(2026, 11, 16, 14, 2, 0).unwrap();
        let e = json!({"t": at.to_rfc3339(), "duration": 12.4});
        assert_eq!(when_and_length(&e, now, true), "14:02 · 0:12");
        assert_eq!(when_and_length(&e, now, false), "2:02 PM · 0:12");
        let e = json!({"t": (at - chrono::Duration::days(1)).to_rfc3339(), "duration": 75.0});
        assert_eq!(when_and_length(&e, now, true), "11月15日 14:02 · 1:15");
        assert_eq!(when_and_length(&e, now, false), "Nov 15 2:02 PM · 1:15");
        assert_eq!(when_and_length(&json!({"duration": 3.0}), now, false), "0:03");
    }

    #[test]
    fn retried_entry_is_copied_and_drops_the_old_correction() {
        let old = json!({"id": "d-1", "t": "2026-11-02T10:00:00+08:00", "raw": "", "text": "", "corrected": "x",
                         "reason": "asr_failed:asr_slow", "insert": "none", "audio": "audio/d-1.wav",
                         "audio_path": "C:\\x\\d-1.wav", "item": "BA-1", "item_uid": "01X"});
        let e = retried(&old, &json!({"raw": "um hello", "text": "Hello.", "polished": "Hello.", "reason": null}));
        assert_eq!(e["text"], json!("Hello."));
        assert_eq!(e["raw"], json!("um hello"));
        assert_eq!(e["insert"], json!("copied"));
        assert_eq!(e["reason"], Value::Null);
        assert!(e.get("corrected").is_none());
        assert!(e.get("audio_path").is_none());
        assert_eq!(e["item"], json!("BA-1")); // restore writes its item link again
    }

    #[test]
    fn retention_defaults_to_30_days() {
        assert_eq!(retention_days(&json!({})), 30);
        assert_eq!(retention_days(&json!({"record": {"dictation": {"retention_days": 7}}})), 7);
    }

    #[test]
    fn applied_rerecognize_preserves_metadata_and_clears_correction() {
        let old = json!({
            "id": "d-42",
            "t": "2026-12-01T10:00:00+08:00",
            "app": "Feishu",
            "bundle": "Feishu.exe",
            "duration": 18.5,
            "raw": "old raw",
            "polished": "Old polished.",
            "text": "Old polished.",
            "corrected": "User fixed",
            "asr_model": "old-asr",
            "model": "old-polish",
            "fell_back": false,
            "reason": null,
            "insert": "pasted",
            "audio": "audio/d-42.wav",
            "audio_path": "C:\\blurt\\dictation\\audio\\d-42.wav",
            "item": "BA-9",
            "item_uid": "01UID",
            "style": "structured"
        });
        let preview = json!({
            "raw": "new raw transcript",
            "polished": "New polished transcript.",
            "text": "New polished transcript.",
            "asr_model": "qwen3-asr-flash",
            "model": "deepseek-v4-flash",
            "fell_back": false,
            "reason": null,
            "asr_ms": 820,
            "polish_ms": 430,
            "asr_chunks": 2
        });
        let updated = applied_rerecognize(&old, &preview);
        assert_eq!(updated["id"], json!("d-42"));
        assert_eq!(updated["t"], json!("2026-12-01T10:00:00+08:00"));
        assert_eq!(updated["app"], json!("Feishu"));
        assert_eq!(updated["bundle"], json!("Feishu.exe"));
        assert_eq!(updated["duration"], json!(18.5));
        assert_eq!(updated["insert"], json!("pasted")); // preserved, never forced to copied
        assert_eq!(updated["audio"], json!("audio/d-42.wav"));
        assert_eq!(updated["item"], json!("BA-9"));
        assert_eq!(updated["item_uid"], json!("01UID"));
        assert_eq!(updated["style"], json!("structured"));
        assert!(updated.get("corrected").is_none());
        assert!(updated.get("audio_path").is_none());
        assert_eq!(updated["raw"], json!("new raw transcript"));
        assert_eq!(updated["polished"], json!("New polished transcript."));
        assert_eq!(updated["text"], json!("New polished transcript."));
        assert_eq!(updated["asr_model"], json!("qwen3-asr-flash"));
        assert_eq!(updated["model"], json!("deepseek-v4-flash"));
        assert_eq!(updated["asr_ms"], json!(820));
        assert_eq!(updated["polish_ms"], json!(430));
        assert_eq!(updated["asr_chunks"], json!(2));
    }

    #[test]
    fn cancellation_registry_and_temp_audio_guard_work() {
        let jid = "test-job-cancel-1";
        assert!(!is_cancelled(jid));
        mark_cancelled(jid);
        assert!(is_cancelled(jid));
        {
            let _cleanup = JobCleanup(jid.to_string());
            assert!(is_cancelled(jid));
        }
        assert!(!is_cancelled(jid));

        let tmp = std::env::temp_dir().join(format!("yapper-temp-guard-{}.wav", std::process::id()));
        std::fs::write(&tmp, b"RIFF").unwrap();
        assert!(tmp.is_file());
        {
            let _guard = TempAudioGuard(Some(tmp.clone()));
            assert!(tmp.is_file());
        }
        assert!(!tmp.exists());
    }

    #[test]
    fn cloud_only_entry_carries_models_and_asr_chunks() {
        let mut cloud = std::collections::HashMap::new();
        cloud.insert(
            "d-cloud".to_string(),
            json!({
                "take_id": "d-cloud",
                "timestamp": "2026-12-05T10:00:00Z",
                "raw_text": "hello cloud",
                "polished_text": "Hello, cloud.",
                "asr_model": "qwen3-asr-flash",
                "polish_model": "deepseek-chat",
                "audio_path": "oss://bucket/d-cloud.wav",
                "metadata": { "asr_chunks": 3 }
            }),
        );
        let merged = merge_local_and_cloud(Vec::new(), &cloud);
        assert_eq!(merged.len(), 1);
        assert_eq!(merged[0]["asr_model"], json!("qwen3-asr-flash"));
        assert_eq!(merged[0]["model"], json!("deepseek-chat"));
        assert_eq!(merged[0]["asr_chunks"], json!(3));
        assert_eq!(merged[0]["cloud_has_audio"], json!(true));
    }
}
