//! The current project follows the app in front (docs/design/hindsight-memory.md §4.2; the Mac's BlurtCore
//! CurrentProjectRules). Saved on this computer only, in config.json `record.dictation`:
//!
//!   remember_last_project_per_app   bool — Use the app's last project
//!   app_project_bindings            {app: project id | "unassigned"} — Default project by app
//!   app_last_projects               {app: project id | "unassigned"} — written on every manual switch while on
//!
//! An app is its executable's lower-case stem (`apps::stem`: "WeChat.exe" → "wechat"). The current project itself is
//! the one projects.json already keeps (projects.py `use`), so it survives a restart as before.
//!
//! When another app comes to the front: its default project, else (setting on) its last project, else the current
//! project stays. A manual switch (the island, the tray, the main window) only changes the current project — never the
//! app's default — and, with the setting on, is saved as the app's last project. A project that was deleted or that
//! this member can no longer write to gives Unassigned, and the island says so. tests/current-project-rules/vectors.json
//! holds the cases both apps must agree on.

use std::collections::BTreeMap;
use std::sync::Mutex;

use serde_json::{json, Value};

use crate::projects::Registry;

/// The target that means Unassigned in the two tables.
pub const UNASSIGNED: &str = "unassigned";

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Rules {
    pub remember_last: bool,
    pub bindings: BTreeMap<String, String>,
    pub last: BTreeMap<String, String>,
}

/// What the current project becomes: `current` None = Unassigned; `notice`: the project asked for couldn't be used
/// (deleted, or read-only now), so Unassigned it is — said on the island.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Switch {
    pub current: Option<String>,
    pub notice: bool,
}

fn table(v: Option<&Value>) -> BTreeMap<String, String> {
    v.and_then(Value::as_object)
        .map(|o| {
            o.iter()
                .filter_map(|(k, v)| Some((k.clone(), v.as_str().filter(|s| !s.is_empty())?.to_string())))
                .collect()
        })
        .unwrap_or_default()
}

impl Rules {
    /// From config.json (keys an earlier version kept there — the team switch, the excluded apps — are ignored).
    pub fn from_config(cfg: &Value) -> Self {
        let d = cfg.pointer("/record/dictation");
        Rules {
            remember_last: d.and_then(|d| d.get("remember_last_project_per_app")).and_then(Value::as_bool).unwrap_or(false),
            bindings: table(d.and_then(|d| d.get("app_project_bindings"))),
            last: table(d.and_then(|d| d.get("app_last_projects"))),
        }
    }

    pub fn load() -> Self {
        Self::from_config(&crate::settings::read_config())
    }

    /// `app` came to the front (another app was in front before): what the current project becomes, or None — it stays.
    pub fn on_front(&self, app: &str, usable: impl Fn(&str) -> bool) -> Option<Switch> {
        let target = self.bindings.get(app).or_else(|| if self.remember_last { self.last.get(app) } else { None })?;
        Some(resolve(target, usable))
    }

    /// A manual switch to `target` while `front` is in front: the app whose last project it becomes (setting on).
    pub fn remembers<'a>(&self, front: Option<&'a str>) -> Option<&'a str> {
        front.filter(|a| self.remember_last && !a.is_empty())
    }
}

/// A project id or "unassigned" → the current project it gives.
pub fn resolve(target: &str, usable: impl Fn(&str) -> bool) -> Switch {
    if target == UNASSIGNED || target == "inbox" || target == "auto" || target.is_empty() {
        return Switch { current: None, notice: false };
    }
    if usable(target) {
        Switch { current: Some(target.to_string()), notice: false }
    } else {
        Switch { current: None, notice: true }
    }
}

/// The current project can't take anything any more (deleted, read-only now): Unassigned, said on the island.
pub fn lost(current: Option<&str>, usable: impl Fn(&str) -> bool) -> bool {
    current.is_some_and(|c| !usable(c))
}

/// A project of this computer's list this member can file into (a missing folder still counts: Locate… handles it).
pub fn usable(reg: &Registry, id: &str) -> bool {
    reg.project(id).is_some_and(|p| p.get("permission").and_then(Value::as_str) != Some("read"))
}

// ------------------------------------------------------------------------------------------------ on this computer

/// The app in front as the rules last saw it (not Yapper itself).
static FRONT: Mutex<Option<String>> = Mutex::new(None);
/// The current project the rules just chose, until projects.json says so (projects.py takes a moment): a dictation
/// started meanwhile goes there.
static PENDING: Mutex<Option<Option<String>>> = Mutex::new(None);

pub fn front() -> Option<String> {
    FRONT.lock().unwrap().clone()
}

/// The server project a dictation started now goes into: the current project, or the one the rules are switching to.
pub fn dictation_project_id(reg: &Registry) -> Option<String> {
    match PENDING.lock().unwrap().clone() {
        Some(Some(id)) => reg.server_project_id(&id),
        Some(None) => None,
        None => reg.dictation_project_id(),
    }
}

/// The registry with any rule-driven switch that is still running (`projects.py use`) applied, so a capture started in
/// that window lands in the newly chosen project right away.
pub fn effective_registry() -> Registry {
    let mut reg = Registry::load();
    if let Some(pending) = PENDING.lock().unwrap().clone() {
        reg.current = pending;
    }
    reg
}

/// Check the app in front right now (before the poll notices a switch) so captures started immediately follow its rule.
#[cfg(dict)]
pub fn sync_front(handle: &tauri::AppHandle) {
    use crate::dictation::{apps, insert};
    if let Some(f) = insert::front().filter(|f| f.pid != std::process::id()) {
        front_changed(handle, &apps::stem(&f.exe));
    }
}

#[cfg(not(dict))]
pub fn sync_front(_handle: &tauri::AppHandle) {}

/// The app in front at launch: noted, no rule runs (the current project from before the restart stays).
pub fn launched(app: &str) {
    *FRONT.lock().unwrap() = Some(app.to_string());
}

/// `app` (an executable's stem) is in front now. Another app than before: the rules run, and when they change the
/// current project projects.py makes it so and the island says it.
pub fn front_changed(handle: &tauri::AppHandle, app: &str) {
    if app.is_empty() {
        return;
    }
    {
        let mut f = FRONT.lock().unwrap();
        if f.as_deref() == Some(app) {
            return;
        }
        *f = Some(app.to_string());
    }
    let reg = Registry::load();
    let Some(sw) = Rules::load().on_front(app, |id| usable(&reg, id)) else { return };
    if sw.current != reg.current {
        set_current(handle, sw.current.clone());
    }
    if sw.notice {
        say_unavailable(handle);
    }
}

/// A manual switch (the island, the tray, the main window) to `target` (a project id, or "auto" / "inbox" for
/// Unassigned) went through: saved as the last project of the app in front, with the setting on.
pub fn picked(target: &str) {
    let rules = Rules::load();
    let front = front();
    let Some(app) = rules.remembers(front.as_deref()) else { return };
    let t = if matches!(target, "auto" | "inbox" | "") { UNASSIGNED } else { target };
    if rules.last.get(app).map(String::as_str) == Some(t) {
        return;
    }
    let (app, t) = (app.to_string(), t.to_string());
    let _ = crate::settings::update(move |cfg| {
        if !cfg.get("record").is_some_and(Value::is_object) {
            cfg["record"] = json!({});
        }
        if !cfg["record"].get("dictation").is_some_and(Value::is_object) {
            cfg["record"]["dictation"] = json!({});
        }
        let d = &mut cfg["record"]["dictation"];
        if !d.get("app_last_projects").is_some_and(Value::is_object) {
            d["app_last_projects"] = json!({});
        }
        d["app_last_projects"][app.as_str()] = json!(t);
    });
}

/// projects.json changed under us (a cloud sync removed the current project or made it read-only — projects.py
/// sync-cloud then clears it): `before` was the current project; when it can't be used any more the island says so.
pub fn after_sync(handle: &tauri::AppHandle, before: Option<&str>) {
    let reg = Registry::load();
    if before.is_some() && reg.current.as_deref() != before && lost(before, |id| usable(&reg, id)) {
        say_unavailable(handle);
    }
}

fn set_current(handle: &tauri::AppHandle, current: Option<String>) {
    use tauri::{Emitter, Manager};
    *PENDING.lock().unwrap() = Some(current.clone());
    let h = handle.clone();
    std::thread::spawn(move || {
        let runner = h.state::<crate::AppState>().runner();
        let id = current.clone().unwrap_or_else(|| "auto".into());
        if let Err(e) = crate::projects::use_project(&runner, &id) {
            eprintln!("blurt: projects.py use (app rule): {e}");
        }
        let mut p = PENDING.lock().unwrap();
        if p.as_ref() == Some(&current) {
            *p = None;
        }
        drop(p);
        crate::island::refresh(&h);
        let _ = h.emit("projects://changed", json!({}));
    });
}

fn say_unavailable(handle: &tauri::AppHandle) {
    crate::island::send(handle, json!({"op": "toast", "kind": "line", "msg": "island.project_unavailable", "mark": "warning"}));
}

/// Windows and Linux: follow the app in front (a light poll — neither tells us when it changes without a hook).
#[cfg(dict)]
pub fn watch(handle: tauri::AppHandle) {
    use crate::dictation::{apps, insert};
    std::thread::spawn(move || {
        let me = std::process::id();
        let mut seen: Option<u32> = None;
        // the app in front now is where we start: no rule runs for it
        if let Some(f) = insert::front().filter(|f| f.pid != me) {
            launched(&apps::stem(&f.exe));
            seen = Some(f.pid);
        }
        loop {
            std::thread::sleep(std::time::Duration::from_millis(400));
            let Some(f) = insert::front() else { continue };
            // Yapper's own windows (the island, Settings) never count: picking a project there is for the app before
            if f.pid == me || seen == Some(f.pid) {
                continue;
            }
            seen = Some(f.pid);
            let app = apps::stem(&f.exe);
            if !app.is_empty() {
                front_changed(&handle, &app);
            }
        }
    });
}

#[cfg(not(dict))]
pub fn watch(_handle: tauri::AppHandle) {}

#[cfg(test)]
mod tests {
    use super::*;

    /// One case of the shared vectors, played on the same functions the app uses.
    struct Sim {
        rules: Rules,
        current: Option<String>,
        front: Option<String>,
        projects: BTreeMap<String, String>,
    }

    impl Sim {
        fn usable(&self, id: &str) -> bool {
            self.projects.get(id).is_some_and(|p| p != "read")
        }

        /// → whether the island says the project couldn't be used
        fn step(&mut self, s: &Value) -> bool {
            if let Some(app) = s["front"].as_str() {
                if self.front.as_deref() == Some(app) {
                    return false;
                }
                self.front = Some(app.to_string());
                let Some(sw) = self.rules.on_front(app, |id| self.usable(id)) else { return false };
                self.current = sw.current;
                return sw.notice;
            }
            if let Some(app) = s["launch"].as_str() {
                self.front = Some(app.to_string());
                return false;
            }
            if let Some(t) = s["pick"].as_str() {
                let sw = resolve(t, |id| self.usable(id));
                self.current = sw.current;
                if !sw.notice {
                    if let Some(app) = self.rules.remembers(self.front.as_deref()) {
                        self.rules.last.insert(app.to_string(), t.to_string());
                    }
                }
                return sw.notice;
            }
            let gone = if let Some(id) = s["delete"].as_str() {
                self.projects.remove(id);
                true
            } else if let Some(id) = s["read_only"].as_str() {
                self.projects.insert(id.to_string(), "read".into());
                true
            } else {
                false
            };
            if gone {
                if lost(self.current.as_deref(), |id| self.usable(id)) {
                    self.current = None;
                    return true;
                }
                return false;
            }
            if let Some(on) = s["remember_last"].as_bool() {
                self.rules.remember_last = on;
                return false;
            }
            if let Some(b) = s["bind"].as_object() {
                for (app, p) in b {
                    match p.as_str() {
                        Some(p) => self.rules.bindings.insert(app.clone(), p.to_string()),
                        None => self.rules.bindings.remove(app),
                    };
                }
                return false;
            }
            panic!("unknown step {s}");
        }
    }

    #[test]
    fn the_shared_vectors_hold() {
        let f = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../tests/current-project-rules/vectors.json");
        let v: Value = serde_json::from_slice(&std::fs::read(&f).unwrap()).unwrap();
        let cases = v["cases"].as_array().unwrap();
        assert!(cases.len() >= 10);
        for c in cases {
            let name = c["name"].as_str().unwrap();
            let st = &c["start"];
            let cfg = json!({"record": {"dictation": {"remember_last_project_per_app": st["remember_last"],
                "app_project_bindings": st["bindings"], "app_last_projects": st["last"]}}});
            let mut sim = Sim {
                rules: Rules::from_config(&cfg),
                current: st["current"].as_str().map(String::from),
                front: None,
                projects: table(Some(&st["projects"])),
            };
            for (i, s) in c["steps"].as_array().unwrap().iter().enumerate() {
                let notice = sim.step(s);
                assert_eq!(sim.current.as_deref(), s["current"].as_str(), "{name}: step {i} {s}");
                assert_eq!(notice, s["notice"].as_bool().unwrap_or(false), "{name}: step {i} {s} notice");
                if let Some(last) = s.get("last") {
                    assert_eq!(sim.rules.last, table(Some(last)), "{name}: step {i} {s} last");
                }
            }
        }
    }

    #[test]
    fn old_keys_in_the_config_are_ignored() {
        let cfg = json!({"record": {"dictation": {"share_dictation_to_team": false,
            "excluded_apps": [{"platform": "windows", "id": "wechat.exe", "name": "WeChat"}],
            "app_project_bindings": {"wechat": "unassigned", "bad": 3}}}});
        let r = Rules::from_config(&cfg);
        assert!(!r.remember_last);
        assert_eq!(r.bindings, BTreeMap::from([("wechat".to_string(), "unassigned".to_string())]));
        assert!(r.last.is_empty());
        assert_eq!(Rules::from_config(&json!({})), Rules::default());
    }

    #[test]
    fn a_read_only_or_missing_project_is_not_usable() {
        let reg = Registry::parse(&json!({"current": "w", "projects": [
            {"id": "w", "path": "/x/w"}, {"id": "r", "cloud": true, "permission": "read", "path": "/c/r"}]}));
        assert!(usable(&reg, "w"));
        assert!(!usable(&reg, "r"));
        assert!(!usable(&reg, "gone"));
    }
}
