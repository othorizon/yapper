//! Cloud projects registry (pure Team Cloud mode). `$BLURT_HOME/projects.json` is a local mirror of Team Cloud
//! projects synced by `projects.py sync-cloud`; each project's local directory (`$BLURT_HOME/cloud/projects/<id>/`)
//! is strictly a local asset cache / staging store, auto-created on demand.
//!
//! Dictation, screenshots, voice notes, and recordings all resolve the active writable cloud project through the
//! exact same rule (`dictation_project_id` / `server_project_id`), falling back to Unassigned (`inbox`).

use std::path::{Path, PathBuf};
use std::time::Duration;

use serde_json::{json, Value};

use crate::index::Index;
use crate::scripts::{self, Runner};
use crate::{l10n, paths, settings};

#[derive(Debug, Clone, Default)]
pub struct Registry {
    /// None = auto
    pub current: Option<String>,
    pub projects: Vec<Value>,
}

impl Registry {
    pub fn load() -> Self {
        Self::parse(&settings::read_json(&paths::projects_file()).unwrap_or_else(|| json!({})))
    }

    pub fn parse(v: &Value) -> Self {
        let mut projects: Vec<Value> = v
            .get("projects")
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default()
            .into_iter()
            .filter(|p| p.get("cloud").and_then(Value::as_bool).unwrap_or(false))
            .collect();
        // pinned first, then the most recently used (ISO strings sort by time when they share a zone)
        projects.sort_by(|a, b| {
            let pin = |p: &Value| p.get("pinned").and_then(Value::as_bool).unwrap_or(false);
            let used = |p: &Value| p.get("last_used").and_then(Value::as_str).unwrap_or("").to_string();
            pin(b).cmp(&pin(a)).then(used(b).cmp(&used(a)))
        });
        let current = v
            .get("current")
            .and_then(Value::as_str)
            .filter(|c| !c.is_empty() && *c != "auto")
            .filter(|c| projects.iter().any(|p| p.get("id").and_then(Value::as_str) == Some(*c)))
            .map(str::to_owned);
        Registry { current, projects }
    }

    pub fn project(&self, id: &str) -> Option<&Value> {
        self.projects.iter().find(|p| p.get("id").and_then(Value::as_str) == Some(id))
    }

    pub fn current_project(&self) -> Option<&Value> {
        self.current.as_deref().and_then(|id| self.project(id))
    }

    /// The server project a dictation started now goes into: the current project when it is a cloud project this
    /// member can write to; None (Unassigned) otherwise — read-only, local folder projects and `auto` included.
    pub fn dictation_project_id(&self) -> Option<String> {
        self.server_project_id(self.current.as_deref()?)
    }

    /// `id` as the server knows it, when it is a cloud project this member can write to (else None = Unassigned).
    pub fn server_project_id(&self, id: &str) -> Option<String> {
        let p = self.project(id)?;
        if !p.get("cloud").and_then(Value::as_bool).unwrap_or(false) {
            return None;
        }
        if p.get("permission").and_then(Value::as_str) == Some("read") {
            return None;
        }
        p.get("id").and_then(Value::as_str).filter(|id| !id.is_empty()).map(String::from)
    }

    /// The local cache store captures go to now: unified with `dictation_project_id` so dictation, screenshots,
    /// voice notes, and recordings always select the exact same writable cloud project (or Unassigned / inbox).
    /// Local directories are pure caches and are recreated on demand.
    pub fn capture_store(&self) -> (Option<String>, PathBuf) {
        let Some(id) = self.dictation_project_id() else {
            return (None, paths::inbox_store());
        };
        let cache_root = self
            .project(&id)
            .and_then(path_of)
            .unwrap_or_else(|| paths::blurt_home().join("cloud").join("projects").join(&id));
        let store = paths::store_of(&cache_root);
        let _ = std::fs::create_dir_all(store.join("sessions"));
        (Some(id), store)
    }

    pub fn store_for(&self, id: &str) -> Option<PathBuf> {
        if id == "inbox" {
            return Some(paths::inbox_store());
        }
        self.project(id).and_then(path_of).map(|p| paths::store_of(&p))
    }

    /// Every store to watch and to let the asset protocol serve: the projects' and the inbox.
    pub fn stores(&self) -> Vec<PathBuf> {
        let mut v: Vec<PathBuf> = self.projects.iter().filter_map(path_of).map(|p| paths::store_of(&p)).collect();
        v.push(paths::inbox_store());
        v
    }

    /// Which project a store or session path belongs to (`inbox` for the inbox store).
    pub fn project_of_path(&self, p: &Path) -> Option<String> {
        if p.starts_with(paths::inbox_store()) {
            return Some("inbox".into());
        }
        self.projects
            .iter()
            .filter_map(|x| Some((x.get("id")?.as_str()?.to_string(), paths::store_of(&path_of(x)?))))
            .filter(|(_, s)| p.starts_with(s))
            .max_by_key(|(_, s)| s.components().count())
            .map(|(id, _)| id)
    }
}

fn path_of(p: &Value) -> Option<PathBuf> {
    p.get("path").and_then(Value::as_str).map(PathBuf::from)
}

/// The inbox pseudo-project (K2: not in the registry, fixed id / key, localised name).
pub fn inbox_row() -> Value {
    json!({"id": "inbox", "key": "IN", "slug": "inbox", "kind": "inbox",
           "name": if l10n::lang() == "zh-Hans" { "未归类" } else { "Unassigned" },
           "path": scripts::s(&paths::inbox_store()), "store": scripts::s(&paths::inbox_store()), "exists": true})
}

/// `projects_list` → {current: "auto" | id, projects: [Row], inbox: Row}; Row = the registry entry + {exists, store,
/// items, open_items, inbox, new, to_verify} (K3 counts from index.db v3; zero while the index is being built).
pub fn list(index: &Index) -> Value {
    let reg = Registry::load();
    let counts = index.project_counts().unwrap_or_default();
    let with_counts = |mut row: Value| {
        let id = row.get("id").and_then(Value::as_str).unwrap_or("").to_string();
        let c = counts.get(&id).cloned().unwrap_or_else(|| json!({}));
        for k in ["items", "open_items", "inbox", "new", "to_verify"] {
            row[k] = c.get(k).cloned().unwrap_or(json!(0));
        }
        row
    };
    let projects: Vec<Value> = reg
        .projects
        .iter()
        .map(|p| {
            let mut row = p.clone();
            let path = path_of(p).unwrap_or_default();
            row["exists"] = json!(true);
            row["store"] = json!(scripts::s(&paths::store_of(&path)));
            row["kind"] = json!("cloud");
            with_counts(row)
        })
        .collect();
    json!({"current": reg.current.clone().unwrap_or_else(|| "auto".into()), "projects": projects, "inbox": with_counts(inbox_row())})
}

pub fn use_project(runner: &Runner, id: &str) -> Result<Value, String> {
    runner.run("projects.py", &["use".into(), id.into()], None, Duration::from_secs(20)).map_err(String::from)
}

pub fn set(runner: &Runner, id: &str, patch: &Value) -> Result<Value, String> {
    runner.run("projects.py", &["set".into(), id.into(), "--json".into(), patch.to_string()], None, Duration::from_secs(20)).map_err(String::from)
}

/// The user's order (the sidebar, dragged): these first, in this order — ⌘5–⌘9 follow it; using a project never
/// reorders (projects.py order).
pub fn order(runner: &Runner, ids: &[String]) -> Result<Value, String> {
    let mut args = vec!["order".to_string()];
    args.extend(ids.iter().cloned());
    runner.run("projects.py", &args, None, Duration::from_secs(20)).map_err(String::from)
}

/// Remove from Blurt (the folder and its items stay): the answer carries the entry as it was, for `restore`.
pub fn remove(runner: &Runner, id: &str) -> Result<Value, String> {
    runner.run("projects.py", &["remove".into(), id.into()], None, Duration::from_secs(20)).map_err(String::from)
}

/// Undo of `remove`: exactly what it answered goes back (name, key, settings, place in the list, current or not).
pub fn restore(runner: &Runner, removed: &Value) -> Result<Value, String> {
    runner.run("projects.py", &["restore".into(), "--json".into(), removed.to_string()], None, Duration::from_secs(20)).map_err(String::from)
}

/// `YYYYMMDD-HHMMSS`, local time (the session dir names every host uses).
pub fn timestamp() -> String {
    chrono::Local::now().format("%Y%m%d-%H%M%S").to_string()
}

/// ISO 8601 with the local offset (contract: every time on disk).
pub fn iso_now() -> String {
    chrono::Local::now().format("%Y-%m-%dT%H:%M:%S%:z").to_string()
}

/// A new recording session in the capture store: `<store>/sessions/<ts>`.
pub fn new_video_session(reg: &Registry) -> (Option<String>, PathBuf) {
    let (project, store) = reg.capture_store();
    (project, unique(store.join("sessions").join(timestamp())))
}

fn unique(p: PathBuf) -> PathBuf {
    if !p.exists() {
        return p;
    }
    (2..).map(|n| PathBuf::from(format!("{}-{n}", p.display()))).find(|c| !c.exists()).unwrap_or(p)
}

/// The open shots batch of the capture store (the newest `<ts>-shots` session nobody has processed yet), or a new one.
pub fn shots_session(reg: &Registry) -> (Option<String>, PathBuf) {
    let (project, store) = reg.capture_store();
    (project, open_shots_session(&store))
}

/// The open shots batch of Unassigned (the inbox store), whatever the current project: where things dropped on the
/// island hang (drag-drop.md §3 — "hang it" is what was asked, not "file it").
pub fn inbox_shots_session() -> PathBuf {
    open_shots_session(&paths::inbox_store())
}

/// `store`'s newest shots batch still collecting, else a new one's path.
fn open_shots_session(store: &Path) -> PathBuf {
    let dir = store.join("sessions");
    let open = std::fs::read_dir(&dir)
        .ok()
        .into_iter()
        .flatten()
        .filter_map(Result::ok)
        .map(|e| e.path())
        .filter(|p| p.file_name().is_some_and(|n| n.to_string_lossy().ends_with("-shots")) && is_open_batch(p))
        .max();
    open.unwrap_or_else(|| unique(dir.join(format!("{}-shots", timestamp()))))
}

/// A shots session still collecting: no agent has written its items yet.
pub fn is_open_batch(p: &Path) -> bool {
    p.is_dir() && !["batch.json", "items.json", "items.ingested.json", "items.v2.json"].iter().any(|f| p.join(f).exists())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn registry_order_and_lookup() {
        let v = json!({"current": "b", "projects": [
            {"id": "a", "cloud": true, "path": "/x/a", "last_used": "2026-10-20T10:00:00+08:00"},
            {"id": "b", "cloud": true, "path": "/x/b", "last_used": "2026-10-22T10:00:00+08:00"},
            {"id": "c", "cloud": true, "path": "/x/c", "pinned": true},
            {"id": "legacy", "path": "/x/legacy"}]});
        let r = Registry::parse(&v);
        let ids: Vec<&str> = r.projects.iter().map(|p| p["id"].as_str().unwrap()).collect();
        assert_eq!(ids, ["c", "b", "a"]);
        assert_eq!(r.current.as_deref(), Some("b"));
        assert_eq!(r.store_for("a"), Some(PathBuf::from("/x/a/.blurt")));
        assert_eq!(r.project_of_path(Path::new("/x/a/.blurt/sessions/s1")).as_deref(), Some("a"));
        assert_eq!(Registry::parse(&json!({"current": "auto"})).current, None);
        // Legacy local folder project as current is cleared to None (Unassigned)
        assert_eq!(
            Registry::parse(&json!({"current": "legacy", "projects": [{"id": "legacy", "path": "/x/legacy"}]})).current,
            None
        );
    }

    #[test]
    fn dictation_and_capture_project_selection_are_identical() {
        let tmp = tempfile::tempdir().unwrap();
        let w_cache = tmp.path().join("cloud-w");
        let o_cache = tmp.path().join("cloud-o");
        let local_dir = tmp.path().join("local-dir");
        std::fs::create_dir_all(&local_dir).unwrap();
        let reg = |current: &str| {
            Registry::parse(&json!({"current": current, "projects": [
                {"id": "01CLOUDWRITE", "cloud": true, "permission": "write", "path": w_cache},
                {"id": "01CLOUDOWNER", "cloud": true, "permission": "owner", "path": o_cache},
                {"id": "01CLOUDREAD", "cloud": true, "permission": "read", "path": "/c/r"},
                {"id": "local1", "path": local_dir}]}))
        };
        for current in ["01CLOUDWRITE", "01CLOUDOWNER", "01CLOUDREAD", "local1", "auto", "01GONE"] {
            let r = reg(current);
            let dict_id = r.dictation_project_id();
            let (cap_id, cap_store) = r.capture_store();
            assert_eq!(cap_id, dict_id, "current={current}");
            if current == "01CLOUDWRITE" {
                assert_eq!(dict_id.as_deref(), Some("01CLOUDWRITE"));
                // Local cache directory is auto-created on demand even when absent
                assert!(cap_store.join("sessions").is_dir());
            } else if current == "01CLOUDOWNER" {
                assert_eq!(dict_id.as_deref(), Some("01CLOUDOWNER"));
                assert!(cap_store.join("sessions").is_dir());
            } else {
                assert_eq!(dict_id, None, "current={current}");
            }
        }
    }

    #[test]
    fn open_batches() {
        let d = tempfile::tempdir().unwrap();
        let s = d.path().join("20261022-101500-shots");
        std::fs::create_dir_all(&s).unwrap();
        assert!(is_open_batch(&s));
        std::fs::write(s.join("batch.json"), "{}").unwrap();
        assert!(!is_open_batch(&s));
        assert!(iso_now().len() >= 25, "{}", iso_now());
        assert_eq!(timestamp().len(), 15);
    }
}
