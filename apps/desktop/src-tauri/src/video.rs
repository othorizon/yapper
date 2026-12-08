//! Standalone resizable video player window for Windows / Linux (Tauri).
//!
//! Single-window reuse (`label = "video"`): opening another clip or original recording replaces the active source,
//! updates the window title, and focuses the window. Local paths are verified against the same allow-list as
//! `review_file` (docs loaded by the page or already within the asset protocol scope).

use std::sync::{Mutex, OnceLock};

use serde::{Deserialize, Serialize};
use tauri::{AppHandle, Emitter, LogicalSize, Manager, WebviewUrl, WebviewWindowBuilder};

const LABEL: &str = "video";
const DEFAULT_SIZE: (f64, f64) = (960.0, 540.0);
const MIN_SIZE: (f64, f64) = (400.0, 240.0);

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct OpenVideoSibling {
    #[serde(default)]
    pub uid: Option<String>,
    #[serde(default)]
    pub id: Option<String>,
    #[serde(default)]
    pub title: Option<String>,
    pub start: f64,
    #[serde(default)]
    pub end: Option<f64>,
    #[serde(default)]
    pub discarded: bool,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct OpenVideoRequest {
    #[serde(default)]
    pub path: Option<String>,
    #[serde(default)]
    pub file_id: Option<String>,
    #[serde(default = "default_kind")]
    pub kind: String,
    #[serde(default)]
    pub time: Option<f64>,
    #[serde(default)]
    pub title: Option<String>,
    #[serde(default)]
    pub fullscreen: bool,
    #[serde(default)]
    pub siblings: Vec<OpenVideoSibling>,
}

fn default_kind() -> String {
    "clip".into()
}

fn slot() -> &'static Mutex<Option<OpenVideoRequest>> {
    static CURRENT: OnceLock<Mutex<Option<OpenVideoRequest>>> = OnceLock::new();
    CURRENT.get_or_init(|| Mutex::new(None))
}

fn clamp_initial_size(work_w: f64, work_h: f64) -> (f64, f64) {
    let w = DEFAULT_SIZE.0.min((work_w * 0.85).max(MIN_SIZE.0)).max(MIN_SIZE.0);
    let h = DEFAULT_SIZE.1.min((work_h * 0.85).max(MIN_SIZE.1)).max(MIN_SIZE.1);
    (w.round(), h.round())
}

#[tauri::command]
pub fn open_video(app: AppHandle, state: tauri::State<'_, crate::AppState>, mut req: OpenVideoRequest) -> Result<(), String> {
    // Allow only local files that belong to a loaded doc or are already within the asset protocol scope.
    if let Some(ref raw) = req.path {
        let p = std::path::Path::new(raw);
        if p.exists() && (state.docs.listed(raw) || app.asset_protocol_scope().is_allowed(p)) {
            let _ = app.asset_protocol_scope().allow_file(p);
        } else {
            req.path = None;
        }
    }
    let has_file_id = req.file_id.as_deref().is_some_and(|s| !s.trim().is_empty());
    if req.path.is_none() && !has_file_id {
        return Err("video unavailable".into());
    }

    let title = req
        .title
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or("Video")
        .to_string();

    *slot().lock().unwrap() = Some(req.clone());

    if let Some(w) = app.get_webview_window(LABEL) {
        let _ = w.set_title(&title);
        let _ = w.unminimize();
        let _ = w.show();
        let _ = w.set_focus();
        let _ = app.emit_to(LABEL, "video://open", &req);
        return Ok(());
    }

    let (init_w, init_h) = app
        .get_webview_window("main")
        .and_then(|m| m.current_monitor().ok().flatten())
        .map(|m| {
            let k = m.scale_factor();
            let a = m.work_area();
            clamp_initial_size(a.size.width as f64 / k, a.size.height as f64 / k)
        })
        .unwrap_or(DEFAULT_SIZE);

    let w = WebviewWindowBuilder::new(&app, LABEL, WebviewUrl::App("index.html?video=1".into()))
        .title(title)
        .inner_size(init_w, init_h)
        .min_inner_size(MIN_SIZE.0, MIN_SIZE.1)
        .disable_drag_drop_handler()
        .build()
        .map_err(|e| e.to_string())?;

    crate::mainwin::sync_element_fullscreen(&w);
    if req.fullscreen {
        let _ = w.set_fullscreen(true);
    }
    Ok(())
}

#[tauri::command]
pub fn video_get() -> Option<OpenVideoRequest> {
    slot().lock().unwrap().clone()
}

pub fn window_closed() {
    *slot().lock().unwrap() = None;
}

pub fn close(app: &AppHandle) {
    *slot().lock().unwrap() = None;
    if let Some(w) = app.get_webview_window(LABEL) {
        let _ = w.close();
    }
}

/// Kept for future aspect-fit sizing helpers from Rust if needed.
#[allow(dead_code)]
pub fn fit_size(w: &tauri::WebviewWindow, natural_w: f64, natural_h: f64) -> Option<LogicalSize<f64>> {
    if natural_w <= 0.0 || natural_h <= 0.0 {
        return None;
    }
    let ratio = natural_w / natural_h;
    let (max_w, max_h) = w
        .current_monitor()
        .ok()
        .flatten()
        .map(|m| {
            let k = m.scale_factor();
            let a = m.work_area();
            ((a.size.width as f64 / k * 0.78).max(MIN_SIZE.0), (a.size.height as f64 / k * 0.78).max(MIN_SIZE.1))
        })
        .unwrap_or((1280.0, 720.0));
    let mut tw = natural_w.min(max_w);
    let mut th = tw / ratio;
    if th > max_h {
        th = max_h;
        tw = th * ratio;
    }
    tw = tw.clamp(MIN_SIZE.0, max_w);
    th = th.clamp(MIN_SIZE.1, max_h);
    Some(LogicalSize::new(tw.round(), th.round()))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn initial_size_clamps_to_small_screen_and_keeps_minimum() {
        assert_eq!(clamp_initial_size(1920.0, 1080.0), (960.0, 540.0));
        assert_eq!(clamp_initial_size(800.0, 600.0), (680.0, 510.0));
        assert_eq!(clamp_initial_size(320.0, 200.0), (400.0, 240.0));
    }
}
