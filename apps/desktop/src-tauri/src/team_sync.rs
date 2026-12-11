//! Bidirectional Team Cloud sync engine for Windows / Linux Tauri (ports macOS `TeamSyncStore.swift`).
//!
//! Coordinates local cache (`~/.yapper/index.db`, `~/.yapper/projects.json`, `~/.yapper/cloud/`)
//! with the Yapper Team Server (Cloud Projects, Cloud Items, OSS V4 presigned attachments, and 2-level ACL).
//! Persists sync state in `~/.yapper/team-sync.json` so Copy Gate, retry banners, and offline queues survive relaunch.

use std::collections::{HashMap, HashSet};
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Mutex, OnceLock, RwLock};
use std::time::{Duration, Instant};

use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use tauri::{AppHandle, Emitter, Listener, Manager};

use crate::index::ItemQuery;
use crate::{app_log, island, items, paths, team_auth, team_cloud, watcher, AppState};

#[derive(Clone, Debug, Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct RemoteAttachment {
    #[serde(alias = "file_id")]
    pub file_id: String,
    #[serde(default)]
    pub kind: String,
    #[serde(default)]
    pub filename: Option<String>,
    #[serde(default)]
    pub caption: Option<String>,
    #[serde(default, alias = "time_sec")]
    pub time_sec: Option<i64>,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ItemRecord {
    pub uid: String,
    /// "syncing" | "synced" | "failed"
    pub sync_status: String,
    pub sync_error: Option<String>,
    pub cloud_version: Option<i64>,
    #[serde(rename = "ownerID")]
    pub owner_id: String,
    pub owner_name: String,
    /// "owner" | "write" | "read"
    pub permission: String,
    /// "private" | "shared"
    pub visibility: String,
    #[serde(default)]
    pub project_shared: bool,
    pub item_code: String,
    #[serde(default)]
    pub remote_attachments: Vec<Value>,
    #[serde(default)]
    pub source_video_file_id: Option<String>,
    #[serde(default)]
    pub updated_at: String,
    #[serde(default)]
    pub dirty: bool,
    /// the item's project on the server as last synced (None: Unassigned, or an older ledger)
    #[serde(default)]
    pub project_id: Option<String>,
}

/// Whether a push may send the item's project (a move): the item's owner, or the owner of the project it is in
/// on the server; other writers only edit it (docs/design/hindsight-memory.md §1.3).
fn may_send_project(rec: &ItemRecord, projects_by_id: &HashMap<String, Value>) -> bool {
    rec.permission == "owner"
        || rec
            .project_id
            .as_deref()
            .and_then(|pid| projects_by_id.get(pid))
            .is_some_and(|p| p["permission"].as_str() == Some("owner"))
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
struct PersistedLedger {
    #[serde(rename = "userID", default)]
    user_id: String,
    #[serde(default)]
    items: HashMap<String, ItemRecord>,
    #[serde(default)]
    uploaded_files: HashMap<String, String>, // sha256 -> file_id
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum SyncState {
    Syncing,
    Failed(String),
    Synced,
}

impl SyncState {
    pub fn as_str(&self) -> &'static str {
        match self {
            SyncState::Syncing => "syncing",
            SyncState::Failed(_) => "failed",
            SyncState::Synced => "synced",
        }
    }

    pub fn is_synced(&self) -> bool {
        matches!(self, SyncState::Synced)
    }
}

#[derive(Default)]
struct SyncInner {
    loaded_user_id: String,
    records: HashMap<String, ItemRecord>,
    uploaded_files: HashMap<String, String>,
    projects_by_id: HashMap<String, Value>,
    members: Vec<Value>,
    in_flight_pushes: HashSet<String>,
    pending_repush: HashSet<String>,
    last_pull_error: Option<String>,
    last_pull_at: Option<Instant>,
}

fn inner() -> &'static RwLock<SyncInner> {
    static STATE: OnceLock<RwLock<SyncInner>> = OnceLock::new();
    STATE.get_or_init(|| {
        let mut s = SyncInner::default();
        load_ledger_into(&mut s);
        RwLock::new(s)
    })
}

fn pulling_flag() -> &'static AtomicBool {
    static F: AtomicBool = AtomicBool::new(false);
    &F
}

fn pull_mutex() -> &'static tokio::sync::Mutex<()> {
    static M: OnceLock<tokio::sync::Mutex<()>> = OnceLock::new();
    M.get_or_init(|| tokio::sync::Mutex::new(()))
}

fn app_slot() -> &'static OnceLock<AppHandle> {
    static APP: OnceLock<AppHandle> = OnceLock::new();
    &APP
}

fn started_flag() -> &'static Mutex<bool> {
    static S: Mutex<bool> = Mutex::new(false);
    &S
}

pub fn ledger_path() -> PathBuf {
    paths::blurt_home().join("team-sync.json")
}

pub fn media_cache_dir() -> PathBuf {
    paths::blurt_home().join("cloud").join("media")
}

fn load_ledger_into(st: &mut SyncInner) {
    let Ok(bytes) = fs::read(ledger_path()) else {
        st.records.clear();
        st.uploaded_files.clear();
        return;
    };
    let Ok(ledger) = serde_json::from_slice::<PersistedLedger>(&bytes) else {
        st.records.clear();
        st.uploaded_files.clear();
        return;
    };
    if !st.loaded_user_id.is_empty() && !ledger.user_id.is_empty() && ledger.user_id != st.loaded_user_id {
        st.records.clear();
        st.uploaded_files.clear();
        return;
    }
    if st.loaded_user_id.is_empty() {
        st.loaded_user_id = ledger.user_id;
    }
    let before = ledger.items.len();
    st.records = ledger
        .items
        .into_iter()
        .filter(|(uid, rec)| !should_drop_unsynced(uid, None, rec.cloud_version))
        .collect();
    st.uploaded_files = ledger.uploaded_files;
    if st.records.len() != before {
        save_ledger(st);
    }
}

fn save_ledger(st: &SyncInner) {
    let path = ledger_path();
    let _lock = crate::settings::file_lock(&path.with_file_name(".team-sync.lock"));
    let uid = team_auth::current_user_id().unwrap_or_else(|| st.loaded_user_id.clone());
    // Merge on-disk uploadedFiles written concurrently by oss_sync.py so neither writer clobbers the other.
    let mut uploaded = st.uploaded_files.clone();
    if let Ok(bytes) = fs::read(&path) {
        if let Ok(disk) = serde_json::from_slice::<PersistedLedger>(&bytes) {
            if uid.is_empty() || disk.user_id.is_empty() || disk.user_id == uid {
                for (sha, fid) in disk.uploaded_files {
                    if !fid.is_empty() {
                        uploaded.entry(sha).or_insert(fid);
                    }
                }
            }
        }
    }
    let ledger = PersistedLedger {
        user_id: uid,
        items: st.records.clone(),
        uploaded_files: uploaded,
    };
    let Ok(data) = serde_json::to_vec_pretty(&ledger) else {
        return;
    };
    if let Some(dir) = path.parent() {
        let _ = fs::create_dir_all(dir);
    }
    let tmp = path.with_extension(format!("json.{}.tmp", std::process::id()));
    if fs::write(&tmp, data).is_ok() {
        for _ in 0..20 {
            if fs::rename(&tmp, &path).is_ok() {
                return;
            }
            std::thread::sleep(Duration::from_millis(50));
        }
        let _ = fs::remove_file(&tmp);
    }
}

fn notify_changed(app: Option<&AppHandle>) {
    items::bump();
    if let Some(h) = app.or_else(|| app_slot().get()) {
        let _ = h.emit("team://sync-changed", snapshot_value());
    }
}

// ------------------------------------------------------------------ Query helpers

/// Matches server `ulidRe` (`^[0-9A-HJKMNP-TV-Z]{26}$` after uppercasing):
/// 26-char Crockford Base32 ULIDs (excludes I, L, O, U — notably legacy `"L..."` UIDs).
pub fn is_valid_cloud_ulid(raw: &str) -> bool {
    let s = raw.trim();
    if s.len() != 26 {
        return false;
    }
    s.bytes().all(|b| {
        let up = b.to_ascii_uppercase();
        matches!(up, b'0'..=b'9' | b'A'..=b'H' | b'J'..=b'K' | b'M'..=b'N' | b'P'..=b'T' | b'V'..=b'Z')
    })
}

/// An item that has never been created on the cloud server (`cloud_version.is_none()`)
/// does not need to be uploaded once discarded locally, nor if its UID is not a valid cloud ULID.
pub fn should_drop_unsynced(uid: &str, state: Option<&str>, cloud_version: Option<i64>) -> bool {
    if cloud_version.is_some() {
        return false;
    }
    if !is_valid_cloud_ulid(uid) {
        return true;
    }
    state == Some("discarded")
}

/// Pure sync state precedence (matches macOS `TeamSyncStore.syncState` P1 fix):
/// `inFlight → failed → dirty/syncing → synced`.
pub fn compute_sync_state(in_flight: bool, rec: Option<&ItemRecord>) -> SyncState {
    if in_flight {
        return SyncState::Syncing;
    }
    let Some(r) = rec else {
        return SyncState::Syncing;
    };
    if r.sync_status == "failed" {
        return SyncState::Failed(
            r.sync_error
                .clone()
                .filter(|s| !s.is_empty())
                .unwrap_or_else(|| "Sync failed".into()),
        );
    }
    if r.dirty || r.sync_status == "syncing" {
        return SyncState::Syncing;
    }
    if r.cloud_version.is_some() {
        return SyncState::Synced;
    }
    SyncState::Syncing
}

pub fn compute_sync_state_for_uid(uid: &str, in_flight: bool, rec: Option<&ItemRecord>) -> SyncState {
    if !in_flight && rec.is_none() && !is_valid_cloud_ulid(uid) {
        return SyncState::Synced;
    }
    compute_sync_state(in_flight, rec)
}

pub fn sync_state(uid: &str) -> SyncState {
    if !team_auth::is_signed_in() || team_auth::gate_bypassed() {
        return SyncState::Synced;
    }
    let guard = inner().read().unwrap_or_else(|e| e.into_inner());
    compute_sync_state_for_uid(uid, guard.in_flight_pushes.contains(uid), guard.records.get(uid))
}

pub fn is_synced(uid: &str) -> bool {
    sync_state(uid).is_synced()
}

pub fn can_edit_item(uid: &str) -> bool {
    let guard = inner().read().unwrap_or_else(|e| e.into_inner());
    match guard.records.get(uid) {
        Some(r) => r.permission != "read",
        None => true,
    }
}

/// Compact token folded into `items_poll` ETags so ReviewPane refreshes immediately on sync/ACL change.
pub fn sync_status_token(uids: &[String]) -> String {
    if !team_auth::is_signed_in() || team_auth::gate_bypassed() {
        return String::new();
    }
    let mut sorted = uids.to_vec();
    sorted.sort();
    sorted.dedup();
    let guard = inner().read().unwrap_or_else(|e| e.into_inner());
    sorted
        .iter()
        .map(|uid| {
            let st = match compute_sync_state_for_uid(uid, guard.in_flight_pushes.contains(uid), guard.records.get(uid)) {
                SyncState::Syncing => "s",
                SyncState::Failed(_) => "f",
                SyncState::Synced => "ok",
            };
            let ro = match guard.records.get(uid) {
                Some(r) if r.permission == "read" => "r",
                _ => "w",
            };
            format!("{uid}:{st}:{ro}")
        })
        .collect::<Vec<_>>()
        .join(",")
}

/// Inject `_sync` ("syncing" | "failed" | "synced") and `_readonly` onto every item in a review doc,
/// matching macOS `WebHostController.annotateDoc`.
pub fn annotate_doc(doc: &mut Value) -> Vec<String> {
    let mut uids = Vec::new();
    let Some(items_arr) = doc.get_mut("items").and_then(Value::as_array_mut) else {
        return uids;
    };
    let active = team_auth::is_signed_in() && !team_auth::gate_bypassed();
    let guard = inner().read().unwrap_or_else(|e| e.into_inner());
    for item in items_arr.iter_mut() {
        let Some(uid) = item.get("uid").and_then(Value::as_str).filter(|s| !s.is_empty()).map(String::from) else {
            continue;
        };
        uids.push(uid.clone());
        if !active {
            continue;
        }
        let st = compute_sync_state_for_uid(&uid, guard.in_flight_pushes.contains(&uid), guard.records.get(&uid));
        if let Some(obj) = item.as_object_mut() {
            obj.insert("_sync".into(), json!(st.as_str()));
            if let SyncState::Failed(err) = st {
                obj.insert("_sync_error".into(), json!(err));
            }
            if guard.records.get(&uid).is_some_and(|r| r.permission == "read") {
                obj.insert("_readonly".into(), json!(true));
            }
        }
    }
    uids
}

pub fn snapshot_value() -> Value {
    let me = team_auth::current_user_id().unwrap_or_default();
    let guard = inner().read().unwrap_or_else(|e| e.into_inner());
    let mut active_count = 0usize;
    let mut failed_count = 0usize;
    let mut synced_count = 0usize;
    let mut shared_with_me = Vec::new();
    let mut items_map = serde_json::Map::new();

    for (uid, rec) in &guard.records {
        let st = compute_sync_state(guard.in_flight_pushes.contains(uid), Some(rec));
        match st {
            SyncState::Syncing => active_count += 1,
            SyncState::Failed(_) => failed_count += 1,
            SyncState::Synced => synced_count += 1,
        }
        let is_shared_with_me = !me.is_empty() && !rec.owner_id.is_empty() && rec.owner_id != me;
        let is_shared_by_me = (me.is_empty() || rec.owner_id == me) && rec.visibility == "shared";
        if is_shared_with_me {
            shared_with_me.push(uid.clone());
        }
        items_map.insert(
            uid.clone(),
            json!({
                "uid": rec.uid,
                "syncStatus": st.as_str(),
                "syncError": rec.sync_error,
                "cloudVersion": rec.cloud_version,
                "ownerID": rec.owner_id,
                "ownerName": rec.owner_name,
                "permission": rec.permission,
                "visibility": rec.visibility,
                "projectShared": rec.project_shared,
                "itemCode": rec.item_code,
                "dirty": rec.dirty,
                "sharedWithMe": is_shared_with_me,
                "sharedByMe": is_shared_by_me,
                "canEdit": rec.permission != "read",
                "canManageShares": rec.permission == "owner" && rec.cloud_version.is_some(),
            }),
        );
    }

    json!({
        "pulling": pulling_flag().load(Ordering::SeqCst),
        "lastPullError": guard.last_pull_error,
        "activeCount": active_count,
        "failedCount": failed_count,
        "syncedCount": synced_count,
        "uploadedFileCount": guard.uploaded_files.len(),
        "sharedWithMeUIDs": shared_with_me,
        "items": Value::Object(items_map),
        "projects": guard.projects_by_id,
        "members": guard.members,
    })
}

// ------------------------------------------------------------------ Lifecycle

pub fn start(app: &AppHandle) {
    let _ = app_slot().set(app.clone());
    {
        let mut s = started_flag().lock().unwrap_or_else(|e| e.into_inner());
        if *s {
            return;
        }
        *s = true;
    }

    // React to auth changes (sign-in / sign-out / account switch).
    {
        let h = app.clone();
        app.listen_any("team://auth-changed", move |_| {
            on_auth_changed(&h);
        });
    }

    // Background 20-second sync ticker (matches macOS TeamSyncStore pollTimer).
    let h = app.clone();
    tauri::async_runtime::spawn(async move {
        let mut ticker = tokio::time::interval(Duration::from_secs(20));
        ticker.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
        loop {
            ticker.tick().await;
            if team_auth::is_signed_in() && !team_auth::gate_bypassed() {
                retry_all_failed(&h);
                pull_now(&h, false);
            }
        }
    });

    if team_auth::is_signed_in() && !team_auth::gate_bypassed() {
        on_auth_changed(app);
    }
}

pub fn clear_session(app: Option<&AppHandle>) {
    {
        let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
        *guard = SyncInner::default();
    }
    notify_changed(app);
}

pub fn on_auth_changed(app: &AppHandle) {
    if !team_auth::is_signed_in() || team_auth::gate_bypassed() {
        clear_session(Some(app));
        return;
    }
    if let Some(uid) = team_auth::current_user_id() {
        let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
        if guard.loaded_user_id != uid {
            guard.loaded_user_id = uid;
            load_ledger_into(&mut guard);
        }
    }
    pull_now(app, true);
}

pub fn pull_if_stale(app: &AppHandle, min_interval_secs: u64) {
    if !team_auth::is_signed_in() || team_auth::gate_bypassed() {
        return;
    }
    let stale = inner()
        .read()
        .ok()
        .and_then(|g| g.last_pull_at)
        .is_none_or(|t| t.elapsed() >= Duration::from_secs(min_interval_secs));
    if stale {
        pull_now(app, false);
    }
}

// ------------------------------------------------------------------ Push queue (Local -> Cloud)

pub fn enqueue_sync(app: &AppHandle, uids: &[String]) {
    if !team_auth::is_signed_in() || team_auth::gate_bypassed() {
        return;
    }
    let me = team_auth::current_user_id().unwrap_or_default();
    let me_name = team_auth::current_user_display_name();
    let mut to_spawn = Vec::new();
    let mut changed = false;

    {
        let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
        for raw in uids {
            let uid = raw.trim();
            if uid.is_empty() {
                continue;
            }
            if !is_valid_cloud_ulid(uid) {
                if guard.records.get(uid).is_some_and(|r| r.cloud_version.is_none()) {
                    guard.records.remove(uid);
                    changed = true;
                }
                continue;
            }
            if let Some(existing) = guard.records.get(uid) {
                if existing.permission == "read" {
                    continue;
                }
            }
            let rec = guard.records.entry(uid.to_string()).or_insert_with(|| ItemRecord {
                uid: uid.to_string(),
                sync_status: "syncing".into(),
                sync_error: None,
                cloud_version: None,
                owner_id: me.clone(),
                owner_name: me_name.clone(),
                permission: "owner".into(),
                visibility: "private".into(),
                project_shared: false,
                item_code: String::new(),
                remote_attachments: Vec::new(),
                source_video_file_id: None,
                updated_at: String::new(),
                dirty: true,
                project_id: None,
            });
            rec.sync_status = "syncing".into();
            rec.sync_error = None;
            rec.dirty = true;
            changed = true;

            if guard.in_flight_pushes.contains(uid) {
                guard.pending_repush.insert(uid.to_string());
            } else {
                guard.in_flight_pushes.insert(uid.to_string());
                to_spawn.push(uid.to_string());
            }
        }
        if changed {
            save_ledger(&guard);
        }
    }

    if changed {
        notify_changed(Some(app));
    }
    for uid in to_spawn {
        let h = app.clone();
        tauri::async_runtime::spawn(async move {
            run_push_loop(h, uid).await;
        });
    }
}

pub fn retry_all_failed(app: &AppHandle) {
    let (failed, pruned): (Vec<String>, bool) = {
        let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
        let mut to_remove = Vec::new();
        let mut failed = Vec::new();
        for (uid, rec) in &guard.records {
            if rec.sync_status == "failed" {
                if should_drop_unsynced(uid, None, rec.cloud_version) {
                    to_remove.push(uid.clone());
                } else {
                    failed.push(uid.clone());
                }
            }
        }
        let pruned = !to_remove.is_empty();
        for uid in to_remove {
            guard.records.remove(&uid);
        }
        if pruned {
            save_ledger(&guard);
        }
        (failed, pruned)
    };
    if pruned {
        notify_changed(Some(app));
    }
    if !failed.is_empty() {
        enqueue_sync(app, &failed);
    }
}

pub fn enqueue_unsynced_local_items(app: &AppHandle) {
    if !team_auth::is_signed_in() || team_auth::gate_bypassed() {
        return;
    }
    let st = app.state::<AppState>();
    let Ok(page) = st.index().items(&ItemQuery {
        limit: Some(5000),
        ..Default::default()
    }) else {
        return;
    };
    let rows = page.items;
    let to_push: Vec<String> = {
        let guard = inner().read().unwrap_or_else(|e| e.into_inner());
        rows.into_iter()
            .filter_map(|row| row["uid"].as_str().map(String::from))
            .filter(|uid| {
                if let Some(rec) = guard.records.get(uid) {
                    rec.permission != "read" && (rec.dirty || rec.sync_status == "failed" || rec.cloud_version.is_none())
                } else {
                    is_valid_cloud_ulid(uid)
                }
            })
            .collect()
    };
    if !to_push.is_empty() {
        enqueue_sync(app, &to_push);
    }
}

async fn run_push_loop(app: AppHandle, uid: String) {
    loop {
        run_push_once(&app, &uid).await;
        let again = {
            let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
            if guard.pending_repush.remove(&uid) {
                true
            } else {
                guard.in_flight_pushes.remove(&uid);
                false
            }
        };
        if !again {
            notify_changed(Some(&app));
            break;
        }
    }
}

async fn run_push_once(app: &AppHandle, uid: &str) {
    let runner = app.state::<AppState>().runner();
    let uid_owned = uid.to_string();
    let local_res = tokio::task::spawn_blocking(move || {
        runner.run("items.py", &["get".into(), uid_owned], None, Duration::from_secs(30))
    })
    .await;

    let local_obj = match local_res {
        Ok(Ok(v)) => v,
        Ok(Err(e)) if e.message.contains("not_found") || e.message.contains("merged") => {
            let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
            guard.records.remove(uid);
            save_ledger(&guard);
            return;
        }
        Ok(Err(e)) => {
            mark_push_failed(app, uid, &e.message);
            return;
        }
        Err(e) => {
            mark_push_failed(app, uid, &e.to_string());
            return;
        }
    };

    let Some(item) = local_obj.get("item").filter(|v| v.is_object()) else {
        let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
        guard.records.remove(uid);
        save_ledger(&guard);
        return;
    };

    let state = item["state"].as_str().unwrap_or("new");
    let (existing_ver, may_move, remote_atts) = inner()
        .read()
        .ok()
        .and_then(|g| {
            g.records.get(uid).map(|r| {
                (r.cloud_version, may_send_project(r, &g.projects_by_id), r.remote_attachments.clone())
            })
        })
        .unwrap_or_else(|| (None, true, Vec::new()));

    if should_drop_unsynced(uid, Some(state), existing_ver) {
        let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
        guard.records.remove(uid);
        save_ledger(&guard);
        return;
    }

    let local_attachments = match upload_local_attachments(item).await {
        Ok(a) => a,
        Err(e) => {
            mark_push_failed(app, uid, &e);
            return;
        }
    };
    let attachments = merge_attachments_for_push(&local_attachments, &remote_atts);

    let project_raw = item["project"].as_str().unwrap_or("inbox");
    let project_known = {
        let guard = inner().read().unwrap_or_else(|e| e.into_inner());
        guard.projects_by_id.contains_key(project_raw)
    };
    let project_id: Option<&str> = if project_raw.is_empty() || project_raw == "inbox" || !project_known {
        None
    } else {
        Some(project_raw)
    };

    let title_raw = item["title"].as_str().unwrap_or("").trim();
    let title = if !title_raw.is_empty() {
        title_raw
    } else {
        item["id"].as_str().unwrap_or(uid)
    };
    let kind = item["kind"].as_str().unwrap_or("note");
    let quote = item["quote"].as_str().unwrap_or("");
    let severity = item["severity"].as_str().unwrap_or("");
    let work_meta = item.get("work").filter(|v| v.is_object()).cloned();
    let (body_md, source_meta) = build_cloud_content(item);

    let synced_res = if let Some(ver) = existing_ver {
        let patch_project = may_move.then(|| project_id.unwrap_or("inbox"));
        let patch = build_update_payload(
            Some(ver),
            patch_project,
            kind,
            state,
            title,
            &body_md,
            quote,
            severity,
            &attachments,
            work_meta.as_ref(),
            &source_meta,
        );
        match team_cloud::update_item(uid, patch).await {
            Ok(it) => Ok(it),
            Err(e) if e.status == 404 => {
                if state == "discarded" {
                    let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
                    guard.records.remove(uid);
                    save_ledger(&guard);
                    return;
                }
                let create = build_create_payload(
                    uid,
                    project_id,
                    kind,
                    state,
                    title,
                    &body_md,
                    quote,
                    severity,
                    &attachments,
                    &source_meta,
                );
                team_cloud::create_item(create).await
            }
            Err(e) if e.status == 409 => match team_cloud::get_item(uid).await {
                Ok(latest) => {
                    let latest_ver = latest["version"].as_i64().unwrap_or(ver);
                    let retry_patch = build_update_payload(
                        Some(latest_ver),
                        patch_project,
                        kind,
                        state,
                        title,
                        &body_md,
                        quote,
                        severity,
                        &attachments,
                        work_meta.as_ref(),
                        &source_meta,
                    );
                    team_cloud::update_item(uid, retry_patch).await
                }
                Err(ge) => Err(ge),
            },
            Err(e) => Err(e),
        }
    } else {
        let create = build_create_payload(
            uid,
            project_id,
            kind,
            state,
            title,
            &body_md,
            quote,
            severity,
            &attachments,
            &source_meta,
        );
        team_cloud::create_item(create).await
    };

    match synced_res {
        Ok(synced) => {
            let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
            let still_pending = guard.pending_repush.contains(uid);
            guard.records.insert(
                uid.to_string(),
                ItemRecord {
                    uid: uid.to_string(),
                    sync_status: if still_pending { "syncing".into() } else { "synced".into() },
                    sync_error: None,
                    cloud_version: synced["version"].as_i64().or(Some(1)),
                    owner_id: synced["owner_id"].as_str().unwrap_or("").to_string(),
                    owner_name: synced["owner_name"].as_str().unwrap_or("").to_string(),
                    permission: synced["permission"].as_str().unwrap_or("owner").to_string(),
                    visibility: synced["visibility"].as_str().unwrap_or("private").to_string(),
                    project_shared: synced["project_shared"].as_bool().unwrap_or(false),
                    item_code: synced["item_code"].as_str().unwrap_or("").to_string(),
                    remote_attachments: synced["attachments"].as_array().cloned().unwrap_or_default(),
                    source_video_file_id: synced
                        .pointer("/source_meta/source_video_file_id")
                        .and_then(Value::as_str)
                        .filter(|s| !s.is_empty())
                        .map(String::from),
                    updated_at: synced["updated_at"].as_str().unwrap_or("").to_string(),
                    dirty: still_pending,
                    project_id: synced["project_id"].as_str().filter(|s| !s.is_empty()).map(String::from),
                },
            );
            save_ledger(&guard);
        }
        Err(e) => {
            mark_push_failed(app, uid, &e.message);
        }
    }
}

fn mark_push_failed(app: &AppHandle, uid: &str, err: &str) {
    app_log::error("team-sync", &format!("push {uid} failed: {err}"));
    let me = team_auth::current_user_id().unwrap_or_default();
    let me_name = team_auth::current_user_display_name();
    {
        let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
        let rec = guard.records.entry(uid.to_string()).or_insert_with(|| ItemRecord {
            uid: uid.to_string(),
            sync_status: "failed".into(),
            sync_error: Some(err.to_string()),
            cloud_version: None,
            owner_id: me,
            owner_name: me_name,
            permission: "owner".into(),
            visibility: "private".into(),
            project_shared: false,
            item_code: String::new(),
            remote_attachments: Vec::new(),
            source_video_file_id: None,
            updated_at: String::new(),
            dirty: true,
            project_id: None,
        });
        rec.sync_status = "failed".into();
        rec.sync_error = Some(err.to_string());
        rec.dirty = true;
        save_ledger(&guard);
    }
    notify_changed(Some(app));
}

async fn upload_local_attachments(item: &Value) -> Result<Vec<Value>, String> {
    let mut result = Vec::new();
    let mut seen_file_ids = HashSet::new();

    async fn upload_file_id(path: &Path, category: &str) -> Result<Option<String>, String> {
        if !path.exists() {
            return Ok(None);
        }
        let sha = team_cloud::sha256_hex(path).map_err(|e| e.message)?;
        let cached = inner().read().ok().and_then(|g| g.uploaded_files.get(&sha).cloned());
        if let Some(fid) = cached.filter(|s| !s.is_empty()) {
            return Ok(Some(fid));
        }
        let up = team_cloud::upload_file_direct(path, category)
            .await
            .map_err(|e| e.message)?;
        {
            let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
            guard.uploaded_files.insert(sha, up.file_id.clone());
            save_ledger(&guard);
        }
        Ok(Some(up.file_id))
    }

    // Local helper constructs one attachment entry and appends it to `out`.
    #[allow(clippy::too_many_arguments)]
    async fn upload_one(
        path: &Path,
        category: &str,
        kind: &str,
        caption: Option<&str>,
        time_sec: Option<f64>,
        text: Option<&str>,
        note: Option<&str>,
        voice_file_id: Option<&str>,
        seen: &mut HashSet<String>,
        out: &mut Vec<Value>,
    ) -> Result<(), String> {
        let Some(file_id) = upload_file_id(path, category).await? else {
            return Ok(());
        };
        if !seen.insert(file_id.clone()) {
            return Ok(());
        }
        let filename = path.file_name().and_then(|s| s.to_str()).unwrap_or("attachment");
        let mut att = json!({
            "file_id": file_id,
            "kind": kind,
            "filename": filename,
        });
        if let Some(c) = caption.filter(|s| !s.is_empty()) {
            att["caption"] = json!(c);
        }
        if let Some(t) = time_sec.filter(|&v| v > 0.0) {
            att["t"] = json!(t);
        }
        if let Some(tx) = text.map(str::trim).filter(|s| !s.is_empty()) {
            att["text"] = json!(tx);
        }
        if let Some(nt) = note.map(str::trim).filter(|s| !s.is_empty()) {
            att["note"] = json!(nt);
        }
        if let Some(vfid) = voice_file_id.filter(|s| !s.is_empty()) {
            att["voice_file_id"] = json!(vfid);
        }
        out.push(att);
        Ok(())
    }

    let resolve_path = |raw: &str| -> PathBuf {
        let p = PathBuf::from(raw);
        if p.is_absolute() {
            return p;
        }
        if let Some(store) = item.get("store").and_then(Value::as_str).filter(|s| !s.is_empty()) {
            return PathBuf::from(store).join(&p);
        }
        if let Some(item_path) = item.get("path").and_then(Value::as_str).filter(|s| !s.is_empty()) {
            if let Some(store_root) = Path::new(item_path).parent().and_then(|d| d.parent()) {
                return store_root.join(&p);
            }
        }
        p
    };

    if let Some(frames) = item.get("frames").and_then(Value::as_array) {
        for f in frames {
            let Some(p) = f.get("path").and_then(Value::as_str).filter(|s| !s.is_empty()) else {
                continue;
            };
            let abs = resolve_path(p);
            let cap = f.get("caption").and_then(Value::as_str);
            let t = f.get("t").and_then(Value::as_f64);
            let text = f.get("text").and_then(Value::as_str);
            let note = f.get("note").and_then(Value::as_str);
            let voice_fid = if let Some(vp) = f.get("voice").and_then(Value::as_str).filter(|s| !s.is_empty()) {
                let vabs = resolve_path(vp);
                upload_file_id(&vabs, "voice_memo").await?
            } else {
                None
            };
            upload_one(
                &abs,
                "screenshot",
                "frame",
                cap,
                t,
                text,
                note,
                voice_fid.as_deref(),
                &mut seen_file_ids,
                &mut result,
            )
            .await?;
        }
    }
    if let Some(clip) = item.get("clip").and_then(Value::as_str).filter(|s| !s.is_empty()) {
        let abs = resolve_path(clip);
        let t = item.pointer("/time/start").and_then(Value::as_f64);
        upload_one(&abs, "item_media", "clip", None, t, None, None, None, &mut seen_file_ids, &mut result).await?;
    }
    if let Some(voice) = item.pointer("/source/voice").and_then(Value::as_str).filter(|s| !s.is_empty()) {
        let abs = resolve_path(voice);
        upload_one(&abs, "voice_memo", "voice", None, None, None, None, None, &mut seen_file_ids, &mut result).await?;
    }
    if let Some(atts) = item.get("attachments").and_then(Value::as_array) {
        for a in atts {
            let Some(p) = a.as_str().filter(|s| !s.is_empty()) else {
                continue;
            };
            let abs = resolve_path(p);
            let path = abs.as_path();
            let ext = path
                .extension()
                .and_then(|s| s.to_str())
                .map(|s| s.to_ascii_lowercase())
                .unwrap_or_default();
            let cat = if ["wav", "m4a", "mp3", "ogg", "opus"].contains(&ext.as_str()) {
                "voice_memo"
            } else if ["png", "jpg", "jpeg", "webp", "heic", "gif", "bmp"].contains(&ext.as_str()) {
                "screenshot"
            } else if ["mp4", "mov", "webm", "mkv"].contains(&ext.as_str()) {
                "recording"
            } else {
                "item_media"
            };
            // User-attached audio files stay kind="file" so Cloud Handoff distinguishes them
            // from the item's own transcribed voice recording (source.voice, kind="voice").
            upload_one(path, cat, "file", None, None, None, None, None, &mut seen_file_ids, &mut result).await?;
        }
    }

    Ok(result)
}

pub fn build_cloud_content(item: &Value) -> (String, Value) {
    const FIELD_KEYS: &[&str] = &[
        "summary",
        "why",
        "inspired_by",
        "actual",
        "expected",
        "steps",
        "details",
        "done_when",
        "next_steps",
        "open_questions",
        "answer",
        "code_refs",
        "module",
    ];
    let mut fields = serde_json::Map::new();
    let mut body_parts = Vec::new();
    for k in FIELD_KEYS {
        let Some(v) = item.get(*k) else { continue };
        if let Some(s) = v.as_str() {
            if !s.trim().is_empty() {
                fields.insert((*k).to_string(), json!(s));
                body_parts.push(s.to_string());
            }
        } else if let Some(arr) = v.as_array() {
            if !arr.is_empty() {
                fields.insert((*k).to_string(), Value::Array(arr.clone()));
                let lines = arr
                    .iter()
                    .map(|x| match x.as_str() {
                        Some(s) => format!("- {s}"),
                        None => format!("- {x}"),
                    })
                    .collect::<Vec<_>>()
                    .join("\n");
                body_parts.push(lines);
            }
        }
    }
    let mut meta = serde_json::Map::new();
    if let Some(st) = item.pointer("/source/type").and_then(Value::as_str).filter(|s| !s.is_empty()) {
        meta.insert("source_type".into(), json!(st));
    }
    if let Some(sp) = item.pointer("/source/split").and_then(Value::as_bool) {
        meta.insert("split".into(), json!(sp));
    }
    if let Some(sess) = item.pointer("/source/session").and_then(Value::as_str).filter(|s| !s.is_empty()) {
        let sess_path = Path::new(sess);
        if let Some(name) = sess_path.file_name().and_then(|n| n.to_str()) {
            meta.insert("session_id".into(), json!(name));
        }
        if let Some(vfid) = archived_video_file_id(sess_path) {
            meta.insert("source_video_file_id".into(), json!(vfid));
        }
    }
    if let Some(t) = item.get("time").and_then(Value::as_object) {
        if let Some(start) = t.get("start").and_then(Value::as_f64) {
            let mut tm = serde_json::Map::new();
            tm.insert("start".into(), json!(start));
            if let Some(end) = t.get("end").and_then(Value::as_f64) {
                tm.insert("end".into(), json!(end));
            }
            meta.insert("time".into(), Value::Object(tm));
        }
    }
    if !fields.is_empty() {
        meta.insert("fields".into(), Value::Object(fields));
    }
    (body_parts.join("\n\n"), Value::Object(meta))
}

/// Preserve remote non-preview (`voice`/`file`) attachments not present locally so multi-device or
/// collaborator edits never wipe them on PATCH.
pub fn merge_attachments_for_push(local: &[Value], remote: &[Value]) -> Vec<Value> {
    let mut merged = local.to_vec();
    let mut seen: HashSet<String> = local
        .iter()
        .filter_map(|a| a.get("file_id").and_then(Value::as_str).map(String::from))
        .collect();
    for att in remote {
        let k = att.get("kind").and_then(Value::as_str).unwrap_or("").to_ascii_lowercase();
        if k == "frame" || k == "clip" {
            continue;
        }
        let Some(fid) = att.get("file_id").and_then(Value::as_str).filter(|s| !s.is_empty()) else {
            continue;
        };
        if seen.insert(fid.to_string()) {
            merged.push(att.clone());
        }
    }
    merged
}

fn normalize_oss_path(raw: &str) -> String {
    let trimmed = raw.strip_prefix("\\\\?\\").unwrap_or(raw).replace('\\', "/");
    let b = trimmed.as_bytes();
    if trimmed.starts_with("//") || (b.len() > 1 && b[0].is_ascii_alphabetic() && b[1] == b':') {
        trimmed.to_ascii_lowercase()
    } else {
        trimmed
    }
}

fn archived_video_file_id_from_state(raw: &Value, session_dir: &Path) -> Option<String> {
    let video = session_dir.join("recording.mp4");
    let canon = video.canonicalize().unwrap_or_else(|_| video.clone());
    let video_raw_norm = normalize_oss_path(&video.to_string_lossy());
    let video_canon_norm = normalize_oss_path(&canon.to_string_lossy());
    let sess_name = session_dir.file_name()?.to_str()?;
    let suffix_sess = format!("/sessions/{sess_name}/recording.mp4").to_ascii_lowercase();
    let suffix_rec = format!("/recordings/{sess_name}/recording.mp4").to_ascii_lowercase();
    let mut tables = Vec::new();
    if let Some(f) = raw.get("files").and_then(Value::as_object) {
        tables.push(f);
    }
    if let Some(others) = raw.get("other_targets").and_then(Value::as_object) {
        for v in others.values() {
            if let Some(f) = v.get("files").and_then(Value::as_object) {
                tables.push(f);
            } else if let Some(t) = v.as_object() {
                tables.push(t);
            }
        }
    }
    for table in tables {
        for (k, v) in table {
            let Some(fid) = v.get("file_id").and_then(Value::as_str).filter(|s| !s.is_empty()) else {
                continue;
            };
            let kn = normalize_oss_path(k);
            let kl = kn.to_ascii_lowercase();
            let logical = v
                .get("logical")
                .and_then(Value::as_str)
                .map(normalize_oss_path)
                .unwrap_or_default()
                .to_ascii_lowercase();
            if kn == video_raw_norm
                || kn == video_canon_norm
                || kl.ends_with(&suffix_sess)
                || kl.ends_with(&suffix_rec)
                || logical.ends_with(&suffix_sess)
                || logical.ends_with(&suffix_rec)
            {
                return Some(fid.to_string());
            }
        }
    }
    None
}

pub(crate) fn archived_video_file_id(session_dir: &Path) -> Option<String> {
    let raw = crate::settings::read_json(&paths::blurt_home().join("oss-state.json"))?;
    archived_video_file_id_from_state(&raw, session_dir)
}

/// Re-enqueue owner items after OSS archival finishes so `source_video_file_id` is backfilled.
pub fn backfill_archived_video_metadata(app: &AppHandle) {
    if !team_auth::is_signed_in() || team_auth::gate_bypassed() {
        return;
    }
    let Some(raw) = crate::settings::read_json(&paths::blurt_home().join("oss-state.json")) else {
        return;
    };
    let rows = app
        .state::<AppState>()
        .index()
        .items(&ItemQuery {
            limit: Some(5000),
            ..Default::default()
        })
        .map(|p| p.items)
        .unwrap_or_default();
    let mut session_by_uid: HashMap<String, String> = HashMap::new();
    for r in rows {
        if let (Some(u), Some(s)) = (
            r["uid"].as_str().filter(|s| !s.is_empty()),
            r["session_dir"].as_str().filter(|s| !s.is_empty()),
        ) {
            session_by_uid.insert(u.to_string(), s.to_string());
        }
    }
    let owner_uids: Vec<String> = {
        let guard = inner().read().unwrap_or_else(|e| e.into_inner());
        guard
            .records
            .values()
            .filter(|r| r.permission == "owner" && r.sync_status == "synced")
            .filter(|r| {
                session_by_uid
                    .get(&r.uid)
                    .and_then(|sd| archived_video_file_id_from_state(&raw, Path::new(sd)))
                    .is_some_and(|vfid| r.source_video_file_id.as_deref() != Some(vfid.as_str()))
            })
            .map(|r| r.uid.clone())
            .collect()
    };
    if !owner_uids.is_empty() {
        enqueue_sync(app, &owner_uids);
    }
}

#[tauri::command]
pub async fn team_presign_file(file_id: String) -> Result<Value, String> {
    let fid = file_id.trim();
    if fid.is_empty() {
        return Err("missing file_id".into());
    }
    let url = team_cloud::presign_download_url(fid).await.map_err(|e| e.to_string())?;
    Ok(json!({ "url": url }))
}

// Maps each synced item field into the Team Server create-item JSON payload.
#[allow(clippy::too_many_arguments)]
fn build_create_payload(
    uid: &str,
    project_id: Option<&str>,
    kind: &str,
    state: &str,
    title: &str,
    body_md: &str,
    quote: &str,
    severity: &str,
    attachments: &[Value],
    source_meta: &Value,
) -> Value {
    let mut body = json!({
        "id": uid,
        "title": title,
        "kind": kind,
        "state": state,
        "body_md": body_md,
        "quote": quote,
        "severity": severity,
        "attachments": attachments,
    });
    if let Some(pid) = project_id.filter(|s| !s.is_empty() && *s != "inbox") {
        body["project_id"] = json!(pid);
    }
    if source_meta.as_object().is_some_and(|m| !m.is_empty()) {
        body["source_meta"] = source_meta.clone();
    }
    body
}

// Maps each synced item field into the Team Server update-item JSON payload.
#[allow(clippy::too_many_arguments)]
fn build_update_payload(
    expected_version: Option<i64>,
    project_id: Option<&str>,
    kind: &str,
    state: &str,
    title: &str,
    body_md: &str,
    quote: &str,
    severity: &str,
    attachments: &[Value],
    work_meta: Option<&Value>,
    source_meta: &Value,
) -> Value {
    let mut body = json!({
        "kind": kind,
        "state": state,
        "title": title,
        "body_md": body_md,
        "quote": quote,
        "severity": severity,
        "attachments": attachments,
    });
    if let Some(pid) = project_id {
        body["project_id"] = json!(pid);
    }
    if let Some(v) = expected_version {
        body["expected_version"] = json!(v);
    }
    if let Some(wm) = work_meta {
        body["work_meta"] = wm.clone();
    }
    if source_meta.as_object().is_some_and(|m| !m.is_empty()) {
        body["source_meta"] = source_meta.clone();
    }
    body
}

// ------------------------------------------------------------------ Pull engine (Cloud -> Local mirror)

pub fn pull_now(app: &AppHandle, sweep_local: bool) {
    if !team_auth::is_signed_in() || team_auth::gate_bypassed() {
        return;
    }
    if pulling_flag().swap(true, Ordering::SeqCst) {
        return;
    }
    let h = app.clone();
    tauri::async_runtime::spawn(async move {
        let _lock = pull_mutex().lock().await;
        let _ = run_pull_inner(&h, sweep_local).await;
        pulling_flag().store(false, Ordering::SeqCst);
        notify_changed(Some(&h));
    });
}

/// Wait for any in-flight pull and execute a fresh full pull (projects + items).
pub async fn sync_now(app: &AppHandle) -> Result<(), String> {
    if !team_auth::is_signed_in() || team_auth::gate_bypassed() {
        return Ok(());
    }
    let _lock = pull_mutex().lock().await;
    pulling_flag().store(true, Ordering::SeqCst);
    let res = run_pull_inner(app, true).await;
    pulling_flag().store(false, Ordering::SeqCst);
    notify_changed(Some(app));
    res
}

async fn run_pull_inner(app: &AppHandle, sweep_local: bool) -> Result<(), String> {
    let pull_res: Result<(), String> = async {
        pull_projects_inner(app).await?;
        pull_items_inner(app).await?;
        let need_members = inner().read().ok().is_some_and(|g| g.members.is_empty());
        if need_members {
            if let Ok(m) = team_cloud::list_members().await {
                let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
                guard.members = m;
            }
        }
        Ok(())
    }
    .await;

    match pull_res {
        Ok(()) => {
            {
                let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
                guard.last_pull_error = None;
                guard.last_pull_at = Some(Instant::now());
            }
            if sweep_local {
                enqueue_unsynced_local_items(app);
            }
            Ok(())
        }
        Err(e) => {
            app_log::error("team-sync", &format!("pull failed: {e}"));
            if let Ok(mut guard) = inner().write() {
                guard.last_pull_error = Some(e.clone());
            }
            Err(e)
        }
    }
}

/// The local registry row (projects.py sync-cloud) of a project from the server, with its id.
fn cloud_project_row(p: &Value) -> Option<(String, Value)> {
    let id = p["id"].as_str().filter(|s| !s.is_empty())?.to_string();
    let row = json!({
        "id": id,
        "name": p["name"].as_str().unwrap_or(""),
        "key": p["key"].as_str().unwrap_or(""),
        "description": p["description"].as_str().unwrap_or(""),
        "permission": p["permission"].as_str().unwrap_or("owner"),
        "visibility": p["visibility"].as_str().unwrap_or("private"),
        "daily_report_enabled": p["daily_report_enabled"].as_bool().unwrap_or(false),
        "overview_enabled": p["overview_enabled"].as_bool().unwrap_or(false),
        "owner_id": p["owner_id"].as_str().unwrap_or(""),
        "owner_name": p["owner_name"].as_str().unwrap_or(""),
    });
    Some((id, row))
}

async fn pull_projects_inner(app: &AppHandle) -> Result<(), String> {
    let remote = team_cloud::list_projects().await.map_err(|e| e.message)?;
    let mut by_id = HashMap::new();
    let mut payload = Vec::new();
    for p in remote {
        let Some((id, row)) = cloud_project_row(&p) else {
            continue;
        };
        payload.push(row);
        by_id.insert(id, p);
    }
    {
        let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
        guard.projects_by_id = by_id;
    }

    let stdin_bytes = serde_json::to_vec(&json!({
        "projects": payload,
        "prune": true,
    }))
    .map_err(|e| e.to_string())?;
    let runner = app.state::<AppState>().runner();
    // the current project before: when the sync takes it away (deleted, read-only now) the island says so
    let before = crate::projects::Registry::load().current;
    tokio::task::spawn_blocking(move || {
        runner
            .run(
                "projects.py",
                &["sync-cloud".into(), "--stdin".into()],
                Some(&stdin_bytes),
                Duration::from_secs(30),
            )
            .map_err(|e| e.message)
    })
    .await
    .map_err(|e| e.to_string())??;

    crate::project_rules::after_sync(app, before.as_deref());
    watcher::refresh(app);
    island::refresh(app);
    let _ = app.emit("projects://changed", json!({}));
    Ok(())
}

async fn pull_items_inner(app: &AppHandle) -> Result<(), String> {
    let remote_items = team_cloud::list_items(Some("all"), None, None, true, Some(500))
        .await
        .map_err(|e| e.message)?;
    let remote_ids: HashSet<String> = remote_items
        .iter()
        .filter_map(|it| it["id"].as_str().map(String::from))
        .collect();

    let (prev_records, in_flight) = {
        let guard = inner().read().unwrap_or_else(|e| e.into_inner());
        (guard.records.clone(), guard.in_flight_pushes.clone())
    };
    let mut updated_records = prev_records.clone();
    let mut mirror_payload = Vec::new();
    let idx = app.state::<AppState>().index();

    for it in &remote_items {
        let Some(uid) = it["id"].as_str().filter(|s| !s.is_empty()) else {
            continue;
        };
        if in_flight.contains(uid) || prev_records.get(uid).is_some_and(|r| r.dirty) {
            continue;
        }
        let ver = it["version"].as_i64().unwrap_or(1);
        let vis = it["visibility"].as_str().unwrap_or("private");
        let project_shared = it["project_shared"].as_bool().unwrap_or(false);
        let perm = it["permission"].as_str().unwrap_or("owner");
        let prev = prev_records.get(uid);
        let local_exists = idx.item(uid).ok().flatten().is_some();
        let needs_mirror = prev.is_none()
            || prev.is_some_and(|p| {
                p.cloud_version != Some(ver)
                    || p.visibility != vis
                    || p.project_shared != project_shared
                    || p.permission != perm
                    || p.sync_status != "synced"
            })
            || !local_exists;

        if needs_mirror {
            let local_frames = download_frame_previews(app, it).await;
            let mut obj = json!({
                "uid": uid,
                "item_code": it["item_code"].as_str().unwrap_or(""),
                "project_id": it["project_id"].as_str().filter(|s| !s.is_empty()).unwrap_or("inbox"),
                "kind": it["kind"].as_str().unwrap_or("note"),
                "state": it["state"].as_str().unwrap_or("new"),
                "title": it["title"].as_str().unwrap_or(""),
                "body_md": it["body_md"].as_str().unwrap_or(""),
                "quote": it["quote"].as_str().unwrap_or(""),
                "severity": it["severity"].as_str().unwrap_or(""),
                "owner_id": it["owner_id"].as_str().unwrap_or(""),
                "owner_name": it["owner_name"].as_str().unwrap_or(""),
                "permission": perm,
                "visibility": vis,
                "project_shared": project_shared,
                "version": ver,
                "created_at": it["created_at"].as_str().unwrap_or(""),
                "updated_at": it["updated_at"].as_str().unwrap_or(""),
            });
            if let Some(wm) = it.get("work_meta").filter(|v| v.is_object()) {
                obj["work_meta"] = wm.clone();
            }
            if let Some(sm) = it.get("source_meta").filter(|v| v.is_object()) {
                obj["source_meta"] = sm.clone();
            }
            if !local_frames.is_empty() {
                obj["local_frames"] = Value::Array(local_frames);
            }
            if let Some(local_clip) = download_clip_preview(app, it).await {
                obj["local_clip"] = json!(local_clip);
            }
            mirror_payload.push(obj);
        }

        updated_records.insert(
            uid.to_string(),
            ItemRecord {
                uid: uid.to_string(),
                sync_status: "synced".into(),
                sync_error: None,
                cloud_version: Some(ver),
                owner_id: it["owner_id"].as_str().unwrap_or("").to_string(),
                owner_name: it["owner_name"].as_str().unwrap_or("").to_string(),
                permission: perm.to_string(),
                visibility: vis.to_string(),
                project_shared,
                item_code: it["item_code"].as_str().unwrap_or("").to_string(),
                remote_attachments: it["attachments"].as_array().cloned().unwrap_or_default(),
                source_video_file_id: it
                    .pointer("/source_meta/source_video_file_id")
                    .and_then(Value::as_str)
                    .filter(|s| !s.is_empty())
                    .map(String::from),
                updated_at: it["updated_at"].as_str().unwrap_or("").to_string(),
                dirty: false,
                project_id: it["project_id"].as_str().filter(|s| !s.is_empty()).map(String::from),
            },
        );
    }

    let mut prune_uids = Vec::new();
    for (uid, rec) in &prev_records {
        if rec.cloud_version.is_some() && !rec.dirty && !in_flight.contains(uid) && !remote_ids.contains(uid) {
            prune_uids.push(uid.clone());
            updated_records.remove(uid);
        }
    }

    if !mirror_payload.is_empty() || !prune_uids.is_empty() {
        let stdin_bytes = serde_json::to_vec(&json!({
            "items": mirror_payload,
            "prune_uids": prune_uids,
        }))
        .map_err(|e| e.to_string())?;
        let runner = app.state::<AppState>().runner();
        tokio::task::spawn_blocking(move || {
            runner
                .run(
                    "items.py",
                    &["cloud-mirror".into(), "--stdin".into()],
                    Some(&stdin_bytes),
                    Duration::from_secs(60),
                )
                .map_err(|e| e.message)
        })
        .await
        .map_err(|e| e.to_string())??;
        items::bump();
        let _ = app.emit("index://changed", json!({}));
    }

    {
        let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
        for (uid, rec) in updated_records {
            if !guard.in_flight_pushes.contains(&uid) && !guard.records.get(&uid).is_some_and(|r| r.dirty) {
                guard.records.insert(uid, rec);
            }
        }
        for uid in &prune_uids {
            if !guard.in_flight_pushes.contains(uid) && !guard.records.get(uid).is_some_and(|r| r.dirty) {
                guard.records.remove(uid);
            }
        }
        save_ledger(&guard);
    }

    Ok(())
}

async fn download_frame_previews(app: &AppHandle, item: &Value) -> Vec<Value> {
    let Some(atts) = item.get("attachments").and_then(Value::as_array) else {
        return Vec::new();
    };
    let dir = media_cache_dir();
    let _ = fs::create_dir_all(&dir);
    let _ = app.asset_protocol_scope().allow_directory(&dir, true);

    let mut out = Vec::new();
    for att in atts {
        let Some(fid) = att["file_id"].as_str().filter(|s| !s.is_empty()) else {
            continue;
        };
        let filename = att["filename"].as_str().unwrap_or("");
        let ext = Path::new(filename)
            .extension()
            .and_then(|s| s.to_str())
            .map(|s| s.to_ascii_lowercase())
            .unwrap_or_default();
        let is_image = att["kind"].as_str() == Some("frame")
            || ["png", "jpg", "jpeg", "webp", "heic", "gif", "bmp"].contains(&ext.as_str());
        if !is_image {
            continue;
        }
        let suffix = if ext.is_empty() { "png" } else { ext.as_str() };
        let dest = dir.join(format!("{fid}.{suffix}"));
        if !dest.exists() {
            let _ = team_cloud::download_file(fid, &dest).await;
        }
        if dest.exists() {
            let _ = app.asset_protocol_scope().allow_file(&dest);
            let mut frame = json!({ "path": dest.to_string_lossy() });
            if let Some(cap) = att["caption"].as_str().filter(|s| !s.is_empty()) {
                frame["caption"] = json!(cap);
            }
            if let Some(t) = att["t"].as_f64().or_else(|| att["time_sec"].as_f64()).filter(|&v| v > 0.0) {
                frame["t"] = json!(t);
            }
            if let Some(tx) = att["text"].as_str().filter(|s| !s.is_empty()) {
                frame["text"] = json!(tx);
            }
            if let Some(nt) = att["note"].as_str().filter(|s| !s.is_empty()) {
                frame["note"] = json!(nt);
            }
            if let Some(vfid) = att["voice_file_id"].as_str().filter(|s| !s.is_empty()) {
                let vdest = dir.join(format!("{vfid}.wav"));
                if !vdest.exists() {
                    let _ = team_cloud::download_file(vfid, &vdest).await;
                }
                if vdest.exists() {
                    let _ = app.asset_protocol_scope().allow_file(&vdest);
                    frame["voice"] = json!(vdest.to_string_lossy());
                }
            }
            out.push(frame);
        }
    }
    out
}

async fn download_clip_preview(app: &AppHandle, item: &Value) -> Option<String> {
    let atts = item.get("attachments").and_then(Value::as_array)?;
    let dir = media_cache_dir();
    let _ = fs::create_dir_all(&dir);
    let _ = app.asset_protocol_scope().allow_directory(&dir, true);

    for att in atts {
        if att["kind"].as_str() != Some("clip") {
            continue;
        }
        let Some(fid) = att["file_id"].as_str().filter(|s| !s.is_empty()) else {
            continue;
        };
        let filename = att["filename"].as_str().unwrap_or("");
        let ext = Path::new(filename)
            .extension()
            .and_then(|s| s.to_str())
            .map(|s| s.to_ascii_lowercase())
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| "mp4".into());
        let dest = dir.join(format!("{fid}.{ext}"));
        if !dest.exists() {
            let _ = team_cloud::download_file(fid, &dest).await;
        }
        if dest.exists() {
            let _ = app.asset_protocol_scope().allow_file(&dest);
            return Some(dest.to_string_lossy().into_owned());
        }
    }
    None
}

// ------------------------------------------------------------------ Cloud Project CRUD & Cloud Organize

#[tauri::command]
pub fn team_sync_snapshot() -> Value {
    snapshot_value()
}

#[tauri::command]
pub async fn team_sync_now(app: AppHandle) -> Result<Value, String> {
    retry_all_failed(&app);
    sync_now(&app).await?;
    Ok(snapshot_value())
}

#[tauri::command]
pub fn team_sync_retry(app: AppHandle, uid: String) -> Result<Value, String> {
    enqueue_sync(&app, &[uid]);
    Ok(snapshot_value())
}

#[tauri::command]
pub fn team_sync_retry_all(app: AppHandle) -> Result<Value, String> {
    retry_all_failed(&app);
    Ok(snapshot_value())
}

#[tauri::command]
pub async fn team_sync_create_project(
    app: AppHandle,
    name: String,
    key: Option<String>,
    description: Option<String>,
    visibility: Option<String>,
) -> Result<Value, String> {
    let p = team_cloud::create_project(
        name.trim(),
        key.as_deref().unwrap_or("").trim(),
        description.as_deref().unwrap_or("").trim(),
        visibility.as_deref().unwrap_or("private"),
    )
    .await
    .map_err(|e| e.message)?;
    pull_projects_inner(&app).await?;
    notify_changed(Some(&app));
    Ok(json!({ "project": p }))
}

#[tauri::command]
pub async fn team_sync_update_project(
    app: AppHandle,
    id: String,
    name: Option<String>,
    description: Option<String>,
) -> Result<Value, String> {
    let p = team_cloud::update_project(&id, name.as_deref(), description.as_deref())
        .await
        .map_err(|e| e.message)?;
    pull_projects_inner(&app).await?;
    notify_changed(Some(&app));
    Ok(json!({ "project": p }))
}

/// Changes who can see a cloud project ("public" | "invite_only" | "private"; owner only).
/// Returns `{project}` once changed, or `{confirm_required: true, affected}` when the change
/// would let more people see existing entries and has to be resent with `confirm`.
#[tauri::command]
pub async fn team_sync_set_project_visibility(
    app: AppHandle,
    id: String,
    visibility: String,
    confirm: Option<bool>,
) -> Result<Value, String> {
    match team_cloud::set_project_visibility(&id, &visibility, confirm.unwrap_or(false))
        .await
        .map_err(|e| e.message)?
    {
        team_cloud::VisibilityChange::ConfirmRequired { affected } => {
            Ok(json!({ "confirm_required": true, "affected": affected }))
        }
        team_cloud::VisibilityChange::Changed(p) => {
            pull_projects_inner(&app).await?;
            notify_changed(Some(&app));
            Ok(json!({ "project": p }))
        }
    }
}

/// Turns a cloud project's daily report on or off (owner only), then refreshes the local projects.
#[tauri::command]
pub async fn team_sync_set_project_daily_report(app: AppHandle, id: String, enabled: bool) -> Result<Value, String> {
    let p = team_cloud::set_project_daily_report(&id, enabled)
        .await
        .map_err(|e| e.message)?;
    pull_projects_inner(&app).await?;
    notify_changed(Some(&app));
    Ok(json!({ "project": p }))
}

/// Turns a cloud project's standing overview on or off (owner only), then refreshes the local projects.
#[tauri::command]
pub async fn team_sync_set_project_overview(app: AppHandle, id: String, enabled: bool) -> Result<Value, String> {
    let p = team_cloud::set_project_overview(&id, enabled)
        .await
        .map_err(|e| e.message)?;
    pull_projects_inner(&app).await?;
    notify_changed(Some(&app));
    Ok(json!({ "project": p }))
}

#[tauri::command]
pub async fn team_sync_set_items_project_shared(
    app: AppHandle,
    uids: Vec<String>,
    project_shared: bool,
) -> Result<Value, String> {
    let items = team_cloud::set_items_project_shared(&uids, project_shared)
        .await
        .map_err(|e| e.message)?;
    {
        let mut guard = inner().write().unwrap_or_else(|e| e.into_inner());
        for it in &items {
            let Some(uid) = it["id"].as_str().filter(|s| !s.is_empty()) else {
                continue;
            };
            if let Some(rec) = guard.records.get_mut(uid) {
                rec.project_shared = it["project_shared"].as_bool().unwrap_or(project_shared);
                rec.visibility = it["visibility"].as_str().unwrap_or(&rec.visibility).to_string();
                if let Some(v) = it["version"].as_i64() {
                    rec.cloud_version = Some(v);
                }
                if let Some(u) = it["updated_at"].as_str().filter(|s| !s.is_empty()) {
                    rec.updated_at = u.to_string();
                }
            }
        }
        save_ledger(&guard);
    }
    notify_changed(Some(&app));
    Ok(json!({ "items": items }))
}

#[tauri::command]
pub async fn team_sync_delete_project(app: AppHandle, id: String) -> Result<Value, String> {
    team_cloud::delete_project(&id).await.map_err(|e| e.message)?;

    // Migrate any dirty/unsynced local items in this project to inbox before pruning projects.json
    // and cleaning up the old local mirror folder (matches macOS 591f2744 P2 fix).
    let dirty_uids: Vec<String> = {
        let st = app.state::<AppState>();
        let local_rows = st
            .index()
            .items(&ItemQuery {
                project: Some(id.clone()),
                limit: Some(5000),
                ..Default::default()
            })
            .map(|p| p.items)
            .unwrap_or_default();
        let guard = inner().read().unwrap_or_else(|e| e.into_inner());
        local_rows
            .into_iter()
            .filter_map(|r| r["uid"].as_str().map(String::from))
            .filter(|uid| match guard.records.get(uid) {
                None => true,
                Some(rec) => guard.in_flight_pushes.contains(uid) || rec.dirty || rec.cloud_version.is_none(),
            })
            .collect()
    };

    if !dirty_uids.is_empty() {
        let runner = app.state::<AppState>().runner();
        let uids_move = dirty_uids.clone();
        let _ = tokio::task::spawn_blocking(move || items::move_items(&runner, &uids_move, "inbox")).await;
        enqueue_sync(&app, &dirty_uids);
    }

    sync_now(&app).await?;

    let still_exists = inner().read().ok().is_some_and(|g| g.projects_by_id.contains_key(&id));
    if !still_exists {
        let mirror_dir = paths::blurt_home().join("cloud").join("projects").join(&id);
        if mirror_dir.exists() {
            let _ = fs::remove_dir_all(&mirror_dir);
        }
    }
    let _ = app.emit("projects://changed", json!({}));
    let _ = app.emit("index://changed", json!({}));
    notify_changed(Some(&app));
    Ok(json!({ "ok": true }))
}

/// Give the remote recording job a local process row so all Retry and progress surfaces
/// refer to the same run. The script checkpoints the server job before polling it.
pub(crate) fn organize_recording(app: &AppHandle, session: &Path, project: Option<String>, parent: Option<String>) -> String {
    static CLAIMS: crate::agents::Claims = crate::agents::Claims::new();
    let key = crate::paths::normalize(session);
    let claim = CLAIMS.claim(key.clone(), || {
        crate::jobs::list(true, 200).into_iter().find_map(|job| {
            (job["type"] == "process" && job["session"].as_str()
                .is_some_and(|s| crate::paths::normalize(Path::new(s)) == key))
                .then(|| job["id"].as_str().map(String::from)).flatten()
        })
    });
    let _claim = match claim { Ok(c) => c, Err(id) => return id };
    let project = project.or_else(|| {
        let meta = crate::settings::read_json(&session.join("meta.json"));
        match meta.as_ref().and_then(|m| m.get("project")) {
            Some(p) => p.as_str().map(String::from),
            None => crate::projects::Registry::load().project_of_path(session),
        }
    });
    let job = crate::jobs::JobWriter::new("process", project.as_deref(), Some(session), parent.as_deref(), None, &[]);
    let id = job.id.clone();
    let app = app.clone();
    let session = session.to_path_buf();
    let runner = app.state::<crate::AppState>().runner();
    let owner = crate::team_auth::current_user_id();
    tauri::async_runtime::spawn(async move {
        let result: Result<Vec<String>, String> = async {
            let (url, token) = crate::team_auth::ensure_access_token().await?;
            if owner.is_none() || owner != crate::team_auth::current_user_id() {
                return Err(crate::l10n::t("team.login.title"));
            }
            let mut args = vec![crate::scripts::s(&session), "--language".into(), crate::l10n::short_lang().to_owned()];
            if let Some(pid) = project {
                args.extend(["--project-id".into(), pid]);
            }
            if let Some(fid) = archived_video_file_id(&session) {
                args.extend(["--video-file-id".into(), fid]);
            }
            let reply = tokio::task::spawn_blocking(move || runner.run_env("team_recording.py", &args, None,
                Duration::from_secs(3 * 3600), &[("YAPPER_TEAM_SERVER_URL", url), ("YAPPER_TEAM_TOKEN", token)]))
                .await.map_err(|e| e.to_string())??;
            if owner != crate::team_auth::current_user_id() {
                return Err(crate::l10n::t("team.login.title"));
            }
            sync_now(&app).await?;
            let ids = reply["item_ids"].as_array().ok_or("Missing organize result")?;
            Ok(ids.iter().filter_map(Value::as_str).map(String::from).collect())
        }.await;
        match result {
            Ok(ids) => { job.set_items(&ids); job.finish("done", None); }
            Err(e) => job.finish("failed", Some(("cloud", &e))),
        }
        crate::watcher::update(&app, &[session]);
        crate::island::refresh(&app);
    });
    id
}

/// Submit hanging cards / shots to Team Server Cloud Organize (`POST /api/v1/organize/jobs`)
/// and poll until complete, then pull the resulting items into the local mirror.
pub async fn organize_cards_cloud(
    app: &AppHandle,
    cards: Vec<Value>,
    project_id: Option<&str>,
    lang: &str,
) -> Result<Vec<String>, String> {
    let mut payload_cards = Vec::new();
    for card in cards {
        let mut out = json!({
            "type": card["type"].as_str().unwrap_or("shot"),
            "text": card["text"].as_str().unwrap_or(""),
            "said": card["said"].as_str().unwrap_or(""),
            "kind": card["kind"].as_str().unwrap_or(""),
        });
        if let Some(t) = card["t"].as_f64() {
            out["t"] = json!(t);
        }
        if let Some(marked) = card["marked"].as_str().filter(|s| !s.is_empty() && Path::new(s).exists()) {
            let up = team_cloud::upload_file_direct(Path::new(marked), "screenshot")
                .await
                .map_err(|e| e.message)?;
            out["marked_file_id"] = json!(up.file_id);
            out["file_id"] = json!(up.file_id);
        } else if let Some(img) = card["image"].as_str().filter(|s| !s.is_empty() && Path::new(s).exists()) {
            let up = team_cloud::upload_file_direct(Path::new(img), "screenshot")
                .await
                .map_err(|e| e.message)?;
            out["file_id"] = json!(up.file_id);
        } else if let Some(wav) = card["voice"].as_str().filter(|s| !s.is_empty() && Path::new(s).exists()) {
            let up = team_cloud::upload_file_direct(Path::new(wav), "voice_memo")
                .await
                .map_err(|e| e.message)?;
            out["file_id"] = json!(up.file_id);
        }
        payload_cards.push(out);
    }

    let mut payload = json!({
        "job_type": "cards",
        "language": lang,
        "cards": payload_cards,
    });
    if let Some(pid) = project_id.filter(|s| !s.is_empty() && *s != "inbox") {
        payload["project_id"] = json!(pid);
    }
    let sub = team_cloud::submit_organize_job(payload).await.map_err(|e| e.message)?;
    let job_id = sub
        .pointer("/job/id")
        .and_then(Value::as_str)
        .ok_or_else(|| "Missing organize job id".to_string())?
        .to_string();

    for _ in 0..90 {
        tokio::time::sleep(Duration::from_millis(1500)).await;
        let res = team_cloud::get_organize_job(&job_id).await.map_err(|e| e.message)?;
        let st = res.pointer("/job/status").and_then(Value::as_str).unwrap_or("");
        if st == "done" {
            let _ = sync_now(app).await;
            let ids = res
                .pointer("/job/result_item_ids")
                .and_then(Value::as_array)
                .map(|arr| arr.iter().filter_map(Value::as_str).map(String::from).collect())
                .unwrap_or_default();
            return Ok(ids);
        }
        if st == "failed" {
            let msg = res
                .pointer("/job/error_message")
                .and_then(Value::as_str)
                .unwrap_or("Cloud organize failed");
            return Err(msg.to_string());
        }
    }
    Err("Cloud organize timed out".into())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn cloud_project_rows_carry_the_daily_report_switch() {
        let (id, row) = cloud_project_row(&json!({
            "id": "p1", "name": "Checkout", "key": "CHK", "permission": "owner",
            "visibility": "invite_only", "daily_report_enabled": true, "overview_enabled": true,
            "owner_id": "u1", "owner_name": "Alice",
        }))
        .unwrap();
        assert_eq!(id, "p1");
        assert_eq!(row["daily_report_enabled"], json!(true));
        assert_eq!(row["overview_enabled"], json!(true));
        assert_eq!(row["visibility"], json!("invite_only"));

        // Off unless the server says on.
        let (_, off) = cloud_project_row(&json!({ "id": "p2", "name": "Mobile" })).unwrap();
        assert_eq!(off["daily_report_enabled"], json!(false));
        assert_eq!(off["overview_enabled"], json!(false));

        assert!(cloud_project_row(&json!({ "name": "no id" })).is_none());
    }

    fn sample_rec(status: &str, dirty: bool, ver: Option<i64>, err: Option<&str>) -> ItemRecord {
        ItemRecord {
            uid: "01TEST00000000000000000000".into(),
            sync_status: status.into(),
            sync_error: err.map(String::from),
            cloud_version: ver,
            owner_id: "u1".into(),
            owner_name: "Alice".into(),
            permission: "owner".into(),
            visibility: "private".into(),
            project_shared: false,
            item_code: "T-1".into(),
            remote_attachments: vec![],
            source_video_file_id: None,
            updated_at: String::new(),
            dirty,
            project_id: None,
        }
    }

    #[test]
    fn failed_takes_precedence_over_dirty_when_not_in_flight() {
        let rec = sample_rec("failed", true, None, Some("Not a regular file"));
        assert_eq!(compute_sync_state(false, Some(&rec)), SyncState::Failed("Not a regular file".into()));
        assert_eq!(compute_sync_state(true, Some(&rec)), SyncState::Syncing);
    }

    #[test]
    fn synced_requires_cloud_version_and_not_dirty() {
        let ok = sample_rec("synced", false, Some(2), None);
        assert_eq!(compute_sync_state(false, Some(&ok)), SyncState::Synced);
        let dirty = sample_rec("synced", true, Some(2), None);
        assert_eq!(compute_sync_state(false, Some(&dirty)), SyncState::Syncing);
        let no_ver = sample_rec("synced", false, None, None);
        assert_eq!(compute_sync_state(false, Some(&no_ver)), SyncState::Syncing);
    }

    #[test]
    fn build_cloud_content_extracts_fields_and_source() {
        let item = json!({
            "summary": "Login hangs on retry",
            "steps": ["Open app", "Click retry"],
            "source": {"type": "manual"}
        });
        let (body, meta) = build_cloud_content(&item);
        assert!(body.contains("Login hangs on retry"));
        assert!(body.contains("- Open app"));
        assert_eq!(meta["source_type"], "manual");
        assert_eq!(meta["fields"]["summary"], "Login hangs on retry");
    }

    #[test]
    fn cloud_ulid_validation_and_unsynced_drop_rules() {
        let valid = "01JABCDEFGHJKMNPQRSTVWXYZ0";
        let legacy = "L1234567890abcdef123456789";
        assert!(is_valid_cloud_ulid(valid));
        assert!(is_valid_cloud_ulid(&valid.to_lowercase()));
        assert!(!is_valid_cloud_ulid(legacy));
        assert!(!is_valid_cloud_ulid("short"));
        assert!(!is_valid_cloud_ulid("01OABCDEFGHJKMNPQRSTVWXYZ0"));

        assert!(should_drop_unsynced(valid, Some("discarded"), None));
        assert!(should_drop_unsynced(legacy, Some("new"), None));
        assert!(should_drop_unsynced(legacy, None, None));
        assert!(!should_drop_unsynced(valid, Some("new"), None));
        assert!(!should_drop_unsynced(valid, Some("discarded"), Some(1)));

        assert_eq!(compute_sync_state_for_uid(legacy, false, None), SyncState::Synced);
        assert_eq!(compute_sync_state_for_uid(valid, false, None), SyncState::Syncing);
    }

    #[test]
    fn only_the_item_owner_or_its_project_owner_sends_a_move() {
        let projects: HashMap<String, Value> = [
            ("mine".to_string(), json!({"permission": "owner"})),
            ("theirs".to_string(), json!({"permission": "write"})),
        ]
        .into_iter()
        .collect();
        let mut rec = sample_rec("synced", false, Some(1), None);
        assert!(may_send_project(&rec, &projects), "the item's owner moves it");
        rec.permission = "write".into();
        rec.project_id = Some("theirs".into());
        assert!(!may_send_project(&rec, &projects), "a writer in someone else's project only edits");
        rec.project_id = Some("mine".into());
        assert!(may_send_project(&rec, &projects), "the project's owner moves anyone's item in it");
        rec.project_id = None;
        assert!(!may_send_project(&rec, &projects), "an Unassigned item that is not mine stays put");
    }

    #[test]
    fn non_owner_patch_omits_project_id_and_preserves_remote_voice_file_attachments() {
        let local = vec![json!({"file_id": "f1", "kind": "frame", "filename": "s.png"})];
        let remote = vec![
            json!({"file_id": "f_old", "kind": "frame", "filename": "old.png"}),
            json!({"file_id": "v1", "kind": "voice", "filename": "note.wav"}),
            json!({"file_id": "a1", "kind": "file", "filename": "spec.pdf"}),
        ];
        let merged = merge_attachments_for_push(&local, &remote);
        assert_eq!(merged.len(), 3);
        let fids: Vec<&str> = merged.iter().filter_map(|v| v["file_id"].as_str()).collect();
        assert_eq!(fids, ["f1", "v1", "a1"]);

        let patch_write = build_update_payload(Some(2), None, "task", "todo", "T", "", "", "", &merged, None, &json!({}));
        assert!(patch_write.get("project_id").is_none());
        let patch_owner = build_update_payload(Some(2), Some("p1"), "task", "todo", "T", "", "", "", &merged, None, &json!({}));
        assert_eq!(patch_owner["project_id"], "p1");
    }

    #[test]
    fn archived_video_file_id_normalizes_windows_paths_and_other_targets_files() {
        let state = json!({
            "files": {
                "C:\\Users\\Alice\\.yapper\\cloud\\projects\\p1\\.blurt\\sessions\\20261204-010203\\recording.mp4": {
                    "file_id": "fid_win",
                    "logical": "users/u1/projects/p1/sessions/20261204-010203/recording.mp4"
                }
            },
            "other_targets": {
                "[\"team-presigned\",\"http://x\"]": {
                    "files": {
                        "D:\\Data\\inbox\\sessions\\20261204-999999\\recording.mp4": {
                            "file_id": "fid_other"
                        }
                    }
                }
            }
        });
        assert_eq!(normalize_oss_path("\\\\?\\C:\\Users\\Alice\\recording.mp4"), "c:/users/alice/recording.mp4");
        assert_eq!(
            archived_video_file_id_from_state(&state, Path::new("/tmp/sessions/20261204-010203")).as_deref(),
            Some("fid_win")
        );
        assert_eq!(
            archived_video_file_id_from_state(&state, Path::new("/tmp/sessions/20261204-999999")).as_deref(),
            Some("fid_other")
        );
    }
}
