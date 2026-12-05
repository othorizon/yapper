//! Local cache of Team Cloud memory privacy preferences (`user_memory_prefs`):
//! `share_dictation_to_team` (default true) and `excluded_apps` (default empty).
//! Synced with `GET/PUT /api/v1/memory/prefs` and evaluated on the client before ASR/Polish requests.

use std::path::PathBuf;
use std::sync::{OnceLock, RwLock};

use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::paths;

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct ExcludedApp {
    pub platform: String,
    pub id: String,
    pub name: String,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct MemoryPrefs {
    #[serde(default = "default_true")]
    pub share_dictation_to_team: bool,
    #[serde(default)]
    pub excluded_apps: Vec<ExcludedApp>,
}

fn default_true() -> bool {
    true
}

impl Default for MemoryPrefs {
    fn default() -> Self {
        Self {
            share_dictation_to_team: true,
            excluded_apps: Vec::new(),
        }
    }
}

static CACHE: OnceLock<RwLock<Option<MemoryPrefs>>> = OnceLock::new();

fn cache() -> &'static RwLock<Option<MemoryPrefs>> {
    CACHE.get_or_init(|| RwLock::new(None))
}

fn prefs_path() -> PathBuf {
    paths::blurt_home().join("dictation").join("memory_prefs.json")
}

/// Returns the cached memory privacy preferences (loading from disk on first access).
pub fn current() -> MemoryPrefs {
    if let Ok(guard) = cache().read() {
        if let Some(p) = guard.as_ref() {
            return p.clone();
        }
    }
    let loaded = load_from_disk().unwrap_or_default();
    if let Ok(mut guard) = cache().write() {
        *guard = Some(loaded.clone());
    }
    loaded
}

/// Persists updated preferences to memory cache and disk.
pub fn save_local(prefs: &MemoryPrefs) {
    if let Ok(mut guard) = cache().write() {
        *guard = Some(prefs.clone());
    }
    let path = prefs_path();
    if let Some(parent) = path.parent() {
        let _ = std::fs::create_dir_all(parent);
    }
    if let Ok(bytes) = serde_json::to_vec_pretty(prefs) {
        let tmp = path.with_extension("json.tmp");
        if std::fs::write(&tmp, bytes).is_ok() {
            let _ = std::fs::rename(&tmp, &path);
        }
    }
}

/// Parses server response `{ ok, prefs: { share_dictation_to_team, excluded_apps } }` and updates local cache.
pub fn update_from_server_response(resp: &Value) -> MemoryPrefs {
    let node = resp.get("prefs").unwrap_or(resp);
    let parsed = serde_json::from_value::<MemoryPrefs>(node.clone()).unwrap_or_default();
    save_local(&parsed);
    parsed
}

fn load_from_disk() -> Option<MemoryPrefs> {
    let raw = std::fs::read_to_string(prefs_path()).ok()?;
    serde_json::from_str(&raw).ok()
}

/// Current desktop platform tag matching server `excluded_apps.platform`.
pub fn current_platform() -> &'static str {
    if cfg!(windows) {
        "windows"
    } else if cfg!(target_os = "macos") {
        "macos"
    } else {
        "linux"
    }
}

/// Evaluates whether a dictation in `(app_bundle_or_exe, app_name)` is eligible for team activity.
pub fn evaluate_dictation(app_bundle: &str, app_name: &str) -> (bool, Option<&'static str>) {
    evaluate_with(&current(), app_bundle, app_name)
}

pub fn evaluate_with(prefs: &MemoryPrefs, app_bundle: &str, app_name: &str) -> (bool, Option<&'static str>) {
    if !prefs.share_dictation_to_team {
        return (false, Some("setting_off"));
    }
    if matches_excluded(&prefs.excluded_apps, app_bundle, app_name) {
        return (false, Some("app_excluded"));
    }
    (true, None)
}

pub fn matches_excluded(excluded: &[ExcludedApp], app_bundle: &str, app_name: &str) -> bool {
    if excluded.is_empty() {
        return false;
    }
    let bundle = app_bundle.trim().to_ascii_lowercase();
    let bundle_stem = super::apps::stem(app_bundle);
    let name = app_name.trim().to_ascii_lowercase();
    for e in excluded {
        let eid = e.id.trim().to_ascii_lowercase();
        let eid_stem = super::apps::stem(&e.id);
        let ename = e.name.trim().to_ascii_lowercase();
        if !bundle.is_empty() && !eid.is_empty() && (bundle == eid || (!bundle_stem.is_empty() && bundle_stem == eid_stem)) {
            return true;
        }
        if !name.is_empty() && ((!ename.is_empty() && name == ename) || (!eid.is_empty() && name == eid)) {
            return true;
        }
    }
    false
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn default_prefs_allow_and_empty_blacklist() {
        let p = MemoryPrefs::default();
        assert!(p.share_dictation_to_team);
        assert!(p.excluded_apps.is_empty());
        assert_eq!(evaluate_with(&p, "WeChat.exe", "微信"), (true, None));
    }

    #[test]
    fn setting_off_and_app_blacklist_gate_dictations() {
        let mut p = MemoryPrefs::default();
        p.excluded_apps.push(ExcludedApp {
            platform: "windows".into(),
            id: "wechat.exe".into(),
            name: "微信".into(),
        });
        assert_eq!(evaluate_with(&p, "C:\\Program Files\\Tencent\\WeChat\\WeChat.exe", "WeChat"), (false, Some("app_excluded")));
        assert_eq!(evaluate_with(&p, "cursor.exe", "Cursor"), (true, None));
        p.share_dictation_to_team = false;
        assert_eq!(evaluate_with(&p, "cursor.exe", "Cursor"), (false, Some("setting_off")));
    }
}
