//! The current project follows the app in front (docs/design/hindsight-memory.md §4.2; the Mac's BlurtCore
//! CurrentProjectRules). Saved on this computer only, in config.json `record.dictation`:
//!
//!   remember_last_project_per_app   bool — Use the app's last project
//!   app_project_bindings            {app: project id | "unassigned"} — Default project by app
//!   default_project                optional project id or "unassigned", used when neither app rule applies
//!   app_last_projects               {app: project id | "unassigned"} — written on every manual switch while on
//!
//! An app is its executable's lower-case stem (`apps::stem`: "WeChat.exe" → "wechat"). The current project itself is
//! the one projects.json already keeps (projects.py `use`), so it survives a restart as before.
//!
//! When another app comes to the front: its default project, else (setting on) its last project, else the default project
//! if configured. A manual switch (the island, the tray, the main window) only changes the current project — never the
//! app's default — and, with the setting on, is saved as the app's last project. A project that was deleted or that
//! this member can no longer write to gives Unassigned, and the island says so. tests/current-project-rules/vectors.json
//! holds the cases both apps must agree on.

use std::collections::BTreeMap;
use std::sync::{Arc, Condvar, Mutex, OnceLock};

use serde_json::{json, Value};

use crate::projects::Registry;

/// The target that means Unassigned in the two tables.
pub const UNASSIGNED: &str = "unassigned";

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Rules {
    pub default_project: Option<String>,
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
            default_project: d.and_then(|d| d.get("default_project")).and_then(Value::as_str)
                .filter(|s| !s.is_empty()).map(str::to_owned),
            bindings: table(d.and_then(|d| d.get("app_project_bindings"))),
            last: table(d.and_then(|d| d.get("app_last_projects"))),
        }
    }

    pub fn load() -> Self {
        Self::from_config(&crate::settings::read_config())
    }

    /// `app` came to the front (another app was in front before): what the current project becomes, or None — it stays.
    pub fn on_front(&self, app: &str, usable: impl Fn(&str) -> bool) -> Option<Switch> {
        let target = self.bindings.get(app)
            .or_else(|| if self.remember_last { self.last.get(app) } else { None })
            .or(self.default_project.as_ref())?;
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

/// A project of this computer's list this member can file into: writable cloud project only.
pub fn usable(reg: &Registry, id: &str) -> bool {
    reg.server_project_id(id).is_some()
}

// ------------------------------------------------------------------------------------------------ on this computer

/// The app in front as the rules last saw it (not Yapper itself).
static FRONT: Mutex<Option<String>> = Mutex::new(None);
/// Single persistent serial worker that applies rule-driven `projects.py use` switches latest-wins.
static WORKER: OnceLock<SwitchWorker> = OnceLock::new();

#[derive(Debug, Clone, PartialEq, Eq)]
struct DesiredSwitch {
    /// None = Unassigned ("auto" for projects.py use).
    current: Option<String>,
    generation: u64,
}

#[derive(Default)]
struct SwitchState {
    /// Latest rule-driven switch waiting to be applied by the worker.
    desired: Option<DesiredSwitch>,
    /// Target of the rule-driven switch currently queued or in flight, so a dictation/capture started meanwhile
    /// lands there right away.
    pending: Option<Option<String>>,
    /// Monotonically increasing counter bumped on every enqueue and manual pick so stale in-flight switches never
    /// clear a newer pending target or overwrite a manual pick.
    generation: u64,
    working: bool,
    closed: bool,
}

struct SwitchWorker {
    pair: Arc<(Mutex<SwitchState>, Condvar)>,
    thread: Option<std::thread::JoinHandle<()>>,
}

impl SwitchWorker {
    fn spawn<A, R, S>(apply: A, read_registry: R, on_settled: S) -> Self
    where
        A: Fn(Option<&str>) -> Result<(), String> + Send + 'static,
        R: Fn() -> Registry + Send + 'static,
        S: Fn() + Send + 'static,
    {
        let pair = Arc::new((Mutex::new(SwitchState::default()), Condvar::new()));
        let worker_pair = Arc::clone(&pair);
        let thread = std::thread::Builder::new()
            .name("project-rule-switch".into())
            .spawn(move || run_worker_loop(worker_pair, apply, read_registry, on_settled))
            .expect("spawn project-rule-switch worker");
        SwitchWorker { pair, thread: Some(thread) }
    }

    fn spawn_for_app(handle: tauri::AppHandle) -> Self {
        use tauri::{Emitter, Manager};
        let h_apply = handle.clone();
        let h_settled = handle;
        Self::spawn(
            move |target| {
                let runner = h_apply.state::<crate::AppState>().runner();
                let id = target.unwrap_or("auto");
                crate::projects::use_project(&runner, id).map(|_| ())
            },
            Registry::load,
            move || {
                crate::island::refresh(&h_settled);
                let _ = h_settled.emit("projects://changed", json!({}));
            },
        )
    }

    fn enqueue(&self, current: Option<String>) {
        let (lock, cvar) = &*self.pair;
        let mut st = lock.lock().unwrap();
        st.generation = st.generation.wrapping_add(1);
        let generation = st.generation;
        st.pending = Some(current.clone());
        st.desired = Some(DesiredSwitch { current, generation });
        cvar.notify_one();
    }

    fn cancel_pending(&self) {
        let (lock, cvar) = &*self.pair;
        let mut st = lock.lock().unwrap();
        st.generation = st.generation.wrapping_add(1);
        st.desired = None;
        st.pending = None;
        cvar.notify_all();
    }

    fn pending(&self) -> Option<Option<String>> {
        self.pair.0.lock().unwrap().pending.clone()
    }

    #[cfg(test)]
    fn wait_idle(&self, timeout: std::time::Duration) -> bool {
        let (lock, cvar) = &*self.pair;
        let deadline = std::time::Instant::now() + timeout;
        let mut st = lock.lock().unwrap();
        while st.working || st.desired.is_some() {
            let Some(rem) = deadline.checked_duration_since(std::time::Instant::now()) else {
                return false;
            };
            let (guard, res) = cvar.wait_timeout(st, rem).unwrap();
            st = guard;
            if res.timed_out() && (st.working || st.desired.is_some()) {
                return false;
            }
        }
        true
    }
}

impl Drop for SwitchWorker {
    fn drop(&mut self) {
        {
            let (lock, cvar) = &*self.pair;
            let mut st = lock.lock().unwrap();
            st.closed = true;
            cvar.notify_all();
        }
        if let Some(t) = self.thread.take() {
            let _ = t.join();
        }
    }
}

fn run_worker_loop<A, R, S>(
    pair: Arc<(Mutex<SwitchState>, Condvar)>,
    apply: A,
    read_registry: R,
    on_settled: S,
) where
    A: Fn(Option<&str>) -> Result<(), String>,
    R: Fn() -> Registry,
    S: Fn(),
{
    let (lock, cvar) = &*pair;
    loop {
        let next = {
            let mut st = lock.lock().unwrap();
            loop {
                if let Some(d) = st.desired.take() {
                    st.working = true;
                    break d;
                }
                st.working = false;
                cvar.notify_all();
                if st.closed {
                    return;
                }
                st = cvar.wait(st).unwrap();
            }
        };

        if let Err(e) = apply(next.current.as_deref()) {
            eprintln!("blurt: projects.py use (app rule): {e}");
        }

        // If a newer switch arrived or a manual pick superseded this switch while `apply` ran, skip verification
        // for this stale target and let the loop handle whatever is latest.
        {
            let st = lock.lock().unwrap();
            if st.desired.is_some() || st.generation != next.generation {
                continue;
            }
        }

        // Re-read projects.json to verify it settled on the latest wanted value (e.g. a concurrent sync-cloud
        // may have raced with `use`). If mismatched and still valid, apply once more before clearing `pending`.
        let reg = read_registry();
        if reg.current != next.current {
            let can_retry = match next.current.as_deref() {
                None => true,
                Some(id) => usable(&reg, id),
            };
            if can_retry {
                let still_latest = {
                    let st = lock.lock().unwrap();
                    st.desired.is_none() && st.generation == next.generation
                };
                if still_latest {
                    if let Err(e) = apply(next.current.as_deref()) {
                        eprintln!("blurt: projects.py use (app rule retry): {e}");
                    }
                }
            }
        }

        let settled = {
            let mut st = lock.lock().unwrap();
            if st.desired.is_none() && st.generation == next.generation {
                st.pending = None;
                true
            } else {
                false
            }
        };
        if settled {
            on_settled();
        }
    }
}

fn pending() -> Option<Option<String>> {
    WORKER.get().and_then(SwitchWorker::pending)
}

fn cancel_pending() {
    if let Some(w) = WORKER.get() {
        w.cancel_pending();
    }
}

pub fn front() -> Option<String> {
    FRONT.lock().unwrap().clone()
}

/// The server project a dictation started now goes into: the current project, or the one the rules are switching to.
pub fn dictation_project_id(reg: &Registry) -> Option<String> {
    match pending() {
        Some(Some(id)) => reg.server_project_id(&id),
        Some(None) => None,
        None => reg.dictation_project_id(),
    }
}

/// The registry with any rule-driven switch that is still running (`projects.py use`) applied, so a capture started in
/// that window lands in the newly chosen project right away.
pub fn effective_registry() -> Registry {
    // Read `pending` before loading projects.json so if the worker clears `pending` after writing projects.json,
    // a reader that observes `None` is guaranteed to see the newly written file.
    let p = pending();
    let mut reg = Registry::load();
    if let Some(target) = p {
        reg.current = target;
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
    let p = pending();
    let reg = Registry::load();
    let Some(sw) = Rules::load().on_front(app, |id| usable(&reg, id)) else { return };
    let effective_current = p.unwrap_or(reg.current);
    if sw.current != effective_current {
        set_current(handle, sw.current.clone());
    }
    if sw.notice {
        say_unavailable(handle);
    }
}

/// A manual switch (the island, the tray, the main window) to `target` (a project id, or "auto" / "inbox" for
/// Unassigned) went through: saved as the last project of the app in front, with the setting on.
pub fn picked(target: &str) {
    cancel_pending();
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
    WORKER.get_or_init(|| SwitchWorker::spawn_for_app(handle.clone())).enqueue(current);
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
                "default_project": st["default_project"], "app_project_bindings": st["bindings"], "app_last_projects": st["last"]}}});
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
    fn a_read_only_local_or_missing_project_is_not_usable() {
        let reg = Registry::parse(&json!({"current": "w", "projects": [
            {"id": "w", "cloud": true, "permission": "write", "path": "/c/w"},
            {"id": "r", "cloud": true, "permission": "read", "path": "/c/r"},
            {"id": "local", "path": "/x/local"}]}));
        assert!(usable(&reg, "w"));
        assert!(!usable(&reg, "r"));
        assert!(!usable(&reg, "local"));
        assert!(!usable(&reg, "gone"));
    }

    fn test_registry(current: Option<&str>, projects: Value) -> Registry {
        Registry::parse(&json!({
            "current": current,
            "projects": projects,
        }))
    }

    #[test]
    fn rapid_switches_with_slow_first_call_settle_on_latest_unassigned() {
        use std::sync::atomic::{AtomicUsize, Ordering};
        use std::time::Duration;

        let fake_reg = Arc::new(Mutex::new(test_registry(
            None,
            json!([{"id": "P", "cloud": true, "permission": "write", "path": "/c/p"}]),
        )));
        let calls: Arc<Mutex<Vec<Option<String>>>> = Arc::new(Mutex::new(Vec::new()));
        let active = Arc::new(AtomicUsize::new(0));
        let max_concurrent = Arc::new(AtomicUsize::new(0));
        let settled = Arc::new(AtomicUsize::new(0));

        // Gate that holds the first (slow) `use P` call until the test enqueues `unassigned` (None).
        let gate = Arc::new((Mutex::new((false, false)), Condvar::new())); // (first_started, release_first)

        let worker = {
            let reg_apply = Arc::clone(&fake_reg);
            let reg_read = Arc::clone(&fake_reg);
            let calls = Arc::clone(&calls);
            let active = Arc::clone(&active);
            let max_concurrent = Arc::clone(&max_concurrent);
            let settled = Arc::clone(&settled);
            let gate = Arc::clone(&gate);
            SwitchWorker::spawn(
                move |target| {
                    let now = active.fetch_add(1, Ordering::SeqCst) + 1;
                    max_concurrent.fetch_max(now, Ordering::SeqCst);
                    calls.lock().unwrap().push(target.map(String::from));
                    if target == Some("P") {
                        let (lock, cvar) = &*gate;
                        let mut g = lock.lock().unwrap();
                        g.0 = true;
                        cvar.notify_all();
                        while !g.1 {
                            g = cvar.wait(g).unwrap();
                        }
                        // Extra delay to mimic a slow first `projects.py use P` subprocess.
                        std::thread::sleep(Duration::from_millis(30));
                    }
                    reg_apply.lock().unwrap().current = target.map(String::from);
                    active.fetch_sub(1, Ordering::SeqCst);
                    Ok(())
                },
                move || reg_read.lock().unwrap().clone(),
                move || {
                    settled.fetch_add(1, Ordering::SeqCst);
                },
            )
        };

        // Switch 1: Xcode (bound to public project P)
        worker.enqueue(Some("P".into()));
        assert_eq!(worker.pending(), Some(Some("P".into())));

        // Wait until slow `use P` is actively in flight.
        {
            let (lock, cvar) = &*gate;
            let mut g = lock.lock().unwrap();
            while !g.0 {
                g = cvar.wait(g).unwrap();
            }
        }

        // Switch 2: rapidly Alt-Tab to WeChat (bound to unassigned = None) while `use P` is still in flight.
        worker.enqueue(None);
        // Immediate routing for a dictation started in WeChat must already see unassigned (None).
        assert_eq!(worker.pending(), Some(None));

        // Release slow first call; worker must finish P, then immediately apply unassigned, never settling on P.
        {
            let (lock, cvar) = &*gate;
            let mut g = lock.lock().unwrap();
            g.1 = true;
            cvar.notify_all();
        }

        assert!(worker.wait_idle(Duration::from_secs(5)));
        assert_eq!(worker.pending(), None);
        assert_eq!(fake_reg.lock().unwrap().current, None);
        assert_eq!(max_concurrent.load(Ordering::SeqCst), 1);
        assert_eq!(*calls.lock().unwrap(), vec![Some("P".into()), None]);
        assert_eq!(settled.load(Ordering::SeqCst), 1);
    }

    #[test]
    fn intermediate_switches_are_coalesced_latest_wins() {
        use std::time::Duration;

        let fake_reg = Arc::new(Mutex::new(test_registry(
            None,
            json!([
                {"id": "P1", "cloud": true, "permission": "write", "path": "/c/p1"},
                {"id": "P2", "cloud": true, "permission": "write", "path": "/c/p2"},
                {"id": "P3", "cloud": true, "permission": "write", "path": "/c/p3"}
            ]),
        )));
        let calls: Arc<Mutex<Vec<Option<String>>>> = Arc::new(Mutex::new(Vec::new()));
        let gate = Arc::new((Mutex::new((false, false)), Condvar::new()));

        let worker = {
            let reg_apply = Arc::clone(&fake_reg);
            let reg_read = Arc::clone(&fake_reg);
            let calls = Arc::clone(&calls);
            let gate = Arc::clone(&gate);
            SwitchWorker::spawn(
                move |target| {
                    calls.lock().unwrap().push(target.map(String::from));
                    if target == Some("P1") {
                        let (lock, cvar) = &*gate;
                        let mut g = lock.lock().unwrap();
                        g.0 = true;
                        cvar.notify_all();
                        while !g.1 {
                            g = cvar.wait(g).unwrap();
                        }
                    }
                    reg_apply.lock().unwrap().current = target.map(String::from);
                    Ok(())
                },
                move || reg_read.lock().unwrap().clone(),
                || {},
            )
        };

        worker.enqueue(Some("P1".into()));
        {
            let (lock, cvar) = &*gate;
            let mut g = lock.lock().unwrap();
            while !g.0 {
                g = cvar.wait(g).unwrap();
            }
        }
        // Rapidly switch P2 -> P3 -> unassigned while P1 is running; P2 and P3 must be skipped.
        worker.enqueue(Some("P2".into()));
        worker.enqueue(Some("P3".into()));
        worker.enqueue(None);

        {
            let (lock, cvar) = &*gate;
            let mut g = lock.lock().unwrap();
            g.1 = true;
            cvar.notify_all();
        }

        assert!(worker.wait_idle(Duration::from_secs(5)));
        assert_eq!(*calls.lock().unwrap(), vec![Some("P1".into()), None]);
        assert_eq!(fake_reg.lock().unwrap().current, None);
    }

    #[test]
    fn post_switch_verification_recovers_from_concurrent_sync_mismatch() {
        use std::sync::atomic::{AtomicUsize, Ordering};
        use std::time::Duration;

        let fake_reg = Arc::new(Mutex::new(test_registry(
            Some("P"),
            json!([{"id": "P", "cloud": true, "permission": "write", "path": "/c/p"}]),
        )));
        let apply_count = Arc::new(AtomicUsize::new(0));

        let worker = {
            let reg_apply = Arc::clone(&fake_reg);
            let reg_read = Arc::clone(&fake_reg);
            let apply_count = Arc::clone(&apply_count);
            SwitchWorker::spawn(
                move |target| {
                    let n = apply_count.fetch_add(1, Ordering::SeqCst);
                    if n == 0 {
                        // Simulate a concurrent sync-cloud leaving projects.json stuck on P.
                        reg_apply.lock().unwrap().current = Some("P".into());
                    } else {
                        reg_apply.lock().unwrap().current = target.map(String::from);
                    }
                    Ok(())
                },
                move || reg_read.lock().unwrap().clone(),
                || {},
            )
        };

        worker.enqueue(None);
        assert!(worker.wait_idle(Duration::from_secs(5)));
        assert_eq!(apply_count.load(Ordering::SeqCst), 2);
        assert_eq!(fake_reg.lock().unwrap().current, None);
        assert_eq!(worker.pending(), None);
    }

    #[test]
    fn post_switch_verification_does_not_reapply_readonly_or_deleted_project() {
        use std::sync::atomic::{AtomicUsize, Ordering};
        use std::time::Duration;

        // Project P turned read-only during sync-cloud, so sync-cloud cleared `current` to None.
        let fake_reg = Arc::new(Mutex::new(test_registry(
            None,
            json!([{"id": "P", "cloud": true, "permission": "read", "path": "/c/p"}]),
        )));
        let apply_count = Arc::new(AtomicUsize::new(0));

        let worker = {
            let fake_reg = Arc::clone(&fake_reg);
            let apply_count = Arc::clone(&apply_count);
            SwitchWorker::spawn(
                move |_target| {
                    apply_count.fetch_add(1, Ordering::SeqCst);
                    Ok(())
                },
                move || fake_reg.lock().unwrap().clone(),
                || {},
            )
        };

        worker.enqueue(Some("P".into()));
        assert!(worker.wait_idle(Duration::from_secs(5)));
        // Must NOT retry selecting read-only project P.
        assert_eq!(apply_count.load(Ordering::SeqCst), 1);
        assert_eq!(worker.pending(), None);
    }

    #[test]
    fn manual_pick_cancels_queued_rule_switch() {
        use std::time::Duration;

        let fake_reg = Arc::new(Mutex::new(test_registry(
            None,
            json!([
                {"id": "P1", "cloud": true, "permission": "write", "path": "/c/p1"},
                {"id": "P2", "cloud": true, "permission": "write", "path": "/c/p2"}
            ]),
        )));
        let calls: Arc<Mutex<Vec<Option<String>>>> = Arc::new(Mutex::new(Vec::new()));
        let gate = Arc::new((Mutex::new((false, false)), Condvar::new()));

        let worker = {
            let reg_apply = Arc::clone(&fake_reg);
            let reg_read = Arc::clone(&fake_reg);
            let calls = Arc::clone(&calls);
            let gate = Arc::clone(&gate);
            SwitchWorker::spawn(
                move |target| {
                    calls.lock().unwrap().push(target.map(String::from));
                    if target == Some("P1") {
                        let (lock, cvar) = &*gate;
                        let mut g = lock.lock().unwrap();
                        g.0 = true;
                        cvar.notify_all();
                        while !g.1 {
                            g = cvar.wait(g).unwrap();
                        }
                    }
                    reg_apply.lock().unwrap().current = target.map(String::from);
                    Ok(())
                },
                move || reg_read.lock().unwrap().clone(),
                || {},
            )
        };

        worker.enqueue(Some("P1".into()));
        {
            let (lock, cvar) = &*gate;
            let mut g = lock.lock().unwrap();
            while !g.0 {
                g = cvar.wait(g).unwrap();
            }
        }
        worker.enqueue(Some("P2".into()));
        // User manually picks a project: cancels any queued rule switch and bumps generation.
        worker.cancel_pending();
        assert_eq!(worker.pending(), None);

        {
            let (lock, cvar) = &*gate;
            let mut g = lock.lock().unwrap();
            g.1 = true;
            cvar.notify_all();
        }

        assert!(worker.wait_idle(Duration::from_secs(5)));
        assert_eq!(*calls.lock().unwrap(), vec![Some("P1".into())]);
        assert_eq!(worker.pending(), None);
    }
}
