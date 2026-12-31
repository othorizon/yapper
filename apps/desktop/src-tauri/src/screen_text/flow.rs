//! Copy Text from Screen (Alt+Shift+C) and its translation (Alt+Shift+T) on Windows and Linux — the Mac's ScreenTextCopy,
//! ScreenTextCard and ScreenTextRefine (⌥C / ⌥T; docs/design/screen-text.md, windows-parity/snap-and-note.md §6):
//!
//!  • a crosshair and one drag (the picker's text mode: no dim, no toolbar); the area is read on this PC (RapidOCR
//!    through screen_ocr.py's warm server, Windows' OCR while it isn't there; rules.rs lays the lines out). On Linux
//!    the picture comes from GNOME's Screenshot portal (grab_linux); the first time, GNOME has to ask, and only does so
//!    with Blurt in front — the island says so and opens Settings, where the question is asked;
//!  • the text (or its translation) goes on the clipboard, and is Ctrl+V'd into the app in front when dictation's paste
//!    rules say so (paste_policy::screen_text: a text field, or one UI Automation can't read; never a password field,
//!    Blurt itself, or a focus that is clearly no field); the island's one line says what became of it, true to what
//!    happened — "Pasted" only once the field, read back, shows it;
//!  • the translation: "Translating…", then the line; the direction is decided here from the text's language
//!    (direction.rs: Auto = your language ↔ the other one, any other language into yours; the model gets one language — asked
//!    to pick the direction, the Mac's local model gave English back as English); a text already in a fixed target
//!    language is copied as it is (not sent) and the island says so; a failed translation copies the original, with
//!    Try Again;
//!  • Alt+Shift+C and Alt+Shift+T end the same way (2026-11-16, paste_policy::screen_text::shows_card): pasted into a
//!    field, the island's line says so and nothing else shows; only on the clipboard, the whole text is in a card under
//!    the island too (×, Copy; gone 10 s after the pointer leaves it; Esc closes it only while the pointer is on it);
//!  • every result goes into the history (history.rs: the Text & Translation page, Home's timeline) for as long as
//!    Settings → Text & Translation keeps it; no picture is kept;
//!  • the second reading (record.screen_text.refine on): the same picture read again by the connected cloud model that
//!    reads images (`screen_text.py read --stdin`), merged into the draft; the merge replaces the draft on the clipboard
//!    while the clipboard still holds the draft. (The Mac's local reader is an MLX model: not on Windows.)

use std::sync::Mutex;
use std::time::{Duration, Instant};

use serde_json::{json, Value};
use tauri::{AppHandle, Emitter, Listener, Manager};
use tauri_plugin_global_shortcut::{GlobalShortcutExt, ShortcutState};

use super::grab::{write_bmp, write_png, Grab};
use super::history::{self, Entry};
use super::direction;
#[cfg(windows)]
use super::ocr_win;
use crate::dictation::paste_policy::{self, screen_text::Outcome, Situation};
use crate::dictation::{cloud, insert as ins, server};
use crate::{capture, island, AppState};
use blurt_capture::overlay::{self, Kind};

/// One island line (the Mac's `capture.text.*`), `ms` long, with an optional button — led by the ok check for what
/// was copied or pasted, the attention triangle for a failure, nothing for "no text" (and "Translating…" gets its
/// spinner); never the dictation mic (ScreenTextCopy: `icon: .check` / `.warning`).
fn line(app: &AppHandle, msg: &str, vars: Value, ms: u64, action: Option<(&str, &str)>) {
    let mut op = json!({"op": "toast", "kind": "capture", "msg": msg, "vars": vars, "ms": ms, "key": "screen-text"});
    if let Some(m) = mark_of(msg) {
        op["mark"] = json!(m);
    }
    if let Some((a, label)) = action {
        op["action"] = json!({"a": a, "label": label});
    }
    island::send(app, op);
}

fn mark_of(msg: &str) -> Option<&'static str> {
    let k = msg.strip_prefix("capture.text.").unwrap_or(msg);
    match k {
        "translating" => None,
        "none" => Some("peep"),
        k if k == "failed" || k == "allow" || k.starts_with("translate_") => Some("warning"),
        _ => Some("check"),
    }
}

const OCR: &str = "screen-ocr";

/// The picture read by screen_ocr.py's warm server: one word per line (its whole text and box), in the grab's pixels.
fn rapid(g: &Grab) -> Option<Vec<super::rules::Line>> {
    // Linux has no other reader to fall back on: the first use may still be installing it (RapidOCR and its models, ~150 MB)
    let wait = if cfg!(windows) { 25 } else { 120 };
    if !server::wait_ready(OCR, Duration::from_secs(wait)) {
        return None;
    }
    let path = std::env::temp_dir().join(format!("blurt-screen-{}.bmp", std::process::id()));
    write_bmp(&path, g).ok()?;
    let v = server::call(
        OCR,
        &json!({"cmd": "ocr", "image": path.to_string_lossy()}),
        Duration::from_secs(20),
        None,
    );
    let _ = std::fs::remove_file(&path);
    let v = v.filter(|v| v["ok"] == json!(true))?;
    let lines = v["lines"].as_array()?;
    Some(
        lines
            .iter()
            .filter_map(|l| {
                let b = l["box"].as_array()?;
                let f = |i: usize| b.get(i).and_then(|x| x.as_f64()).unwrap_or(0.0);
                let text = l["text"].as_str()?.to_string();
                Some(super::line_from_text(
                    &text,
                    super::rules::Rect::new(f(0), f(1), f(2), f(3)),
                ))
            })
            .collect(),
    )
}

/// The text read and the picture, for Try Again (the island's button on a failed translation).
static LAST: Mutex<Option<String>> = Mutex::new(None);

pub fn start(app: &AppHandle, translate: bool) {
    let app = app.clone();
    std::thread::spawn(move || {
        // the reader warms while the user drags (the first use loads it: ~1 s)
        {
            let runner = app.state::<AppState>().runner();
            std::thread::spawn(move || {
                let _ = server::ensure(&runner, OCR, "screen_ocr.py", &["--preload"]);
            });
        }
        // the next ⌥C / ⌥T takes the card's place
        close_card(&app);
        let cfg = capture::overlay_config();
        let purpose = if translate { overlay::Purpose::Translate } else { overlay::Purpose::Text };
        island::busy(&app, true);
        let Ok(Some(r)) = overlay::pick_region(&app, &cfg, None, purpose) else {
            island::busy(&app, false);
            return;
        };
        island::busy(&app, false);
        // at once: Peep thinks in the ear while it reads (Windows' OCR takes a second: never dead air after letting go)
        island::send(&app, json!({"op": "working", "on": true}));
        // Windows: the area out of the picker's still (what the loupe showed; no overlay of ours in it — a grab now
        // could hold the island, black before Windows 10 2004); without one, grabbed now
        #[cfg(windows)]
        let grab = match super::grab::cut(r) {
            Some(g) => g,
            None => {
                // the picker's window is gone; give the screen a frame to repaint without it
                std::thread::sleep(Duration::from_millis(60));
                match ocr_win::grab(r.x, r.y, r.w, r.h) {
                    Ok(g) => {
                        if super::grab::near_black(&g) {
                            eprintln!("screen text: the grab is black (Windows build {:?})", blurt_capture::winver::windows_build());
                        }
                        g
                    }
                    Err(e) => {
                        eprintln!("screen text: {e}");
                        return line(&app, "capture.text.failed", json!({}), 4000, None);
                    }
                }
            }
        };
        #[cfg(target_os = "linux")]
        std::thread::sleep(Duration::from_millis(60));
        #[cfg(target_os = "linux")]
        let grab = match super::grab_linux::grab(&app, r.x, r.y, r.w, r.h) {
            Ok(g) => g,
            // GNOME asks first, and only with Blurt in front: Settings asks (its Allow…)
            Err(super::grab_linux::Failure::Permission) => {
                return line(&app, "capture.text.allow", json!({}), 10_000, Some(("text.allow", "capture.text.allow_action")));
            }
            Err(super::grab_linux::Failure::Other(e)) => {
                eprintln!("screen text: {e}");
                return line(&app, "capture.text.failed", json!({}), 4000, None);
            }
        };
        // RapidOCR (screen_ocr.py) first; Windows' own OCR while it isn't installed or doesn't answer
        let debug = std::env::var_os("BLURT_DEBUG_KEYS").is_some();
        let text = match rapid(&grab) {
            Some(lines) => {
                if debug {
                    eprintln!("screen text: rapidocr {} lines: {:?}", lines.len(), lines.iter().map(super::rules::join_words).collect::<Vec<_>>());
                }
                super::compose_lines(lines, &grab)
            }
            #[cfg(windows)]
            None => match ocr_win::read(&grab) {
                Ok(lines) => {
                    if debug {
                        eprintln!("screen text: windows ocr (rapidocr not ready), {} lines", lines.len());
                    }
                    super::compose(&lines, &grab)
                }
                Err(e) => {
                    eprintln!("screen text: {e}");
                    return line(&app, "capture.text.failed", json!({}), 4000, None);
                }
            },
            #[cfg(not(windows))]
            None => {
                eprintln!("screen text: the reader (screen_ocr.py) didn't answer");
                return line(&app, "capture.text.failed", json!({}), 4000, None);
            }
        };
        if debug {
            eprintln!("screen text: {text:?}");
        }
        if text.trim().is_empty() {
            return line(&app, "capture.text.none", json!({}), 3000, None);
        }
        if translate {
            translate_text(&app, &text);
        } else {
            copy(&app, &text, &grab);
        }
    });
}

/// The island's Try Again on a failed translation.
pub fn retry(app: &AppHandle) {
    let Some(text) = LAST.lock().unwrap().clone() else { return };
    let app = app.clone();
    std::thread::spawn(move || translate_text(&app, &text));
}

// ------------------------------------------------------------------ copy (and the second reading)

fn copy(app: &AppHandle, draft: &str, grab: &Grab) {
    let o = deliver(draft, true);
    let key = paste_policy::screen_text::line_key(o, false);
    line(app, key, json!({}), if o == Outcome::Unconfirmed { 5000 } else { 2000 }, None);
    if paste_policy::screen_text::shows_card(o) {
        show_card(app, draft);
    }
    let entry = remember(app, Entry { outcome: Some(o.as_str().into()), ..Entry::new(false, draft) });
    // the second reading: over the draft on the clipboard, never over something the user copied since
    let refine_on = crate::settings::read_config()
        .pointer("/record/screen_text/refine")
        .is_some_and(|v| v == &json!("on") || v == &json!(true));
    let team_cloud = cloud::team_managed();
    if team_cloud {
        let _ = crate::team_auth::ensure_access_token_blocking(false);
    }
    let Some(c) = refine_on.then(|| cloud::payload("vision")).flatten() else { return };
    let seq = ins::sequence();
    let png = std::env::temp_dir().join(format!("blurt-screen-{}-{}.png", std::process::id(), seq));
    if write_png(&png, grab).is_err() {
        return;
    }
    let runner = app.state::<AppState>().runner();
    let body = json!({"draft": draft, "cloud": c}).to_string();
    let png_str = png.to_string_lossy().into_owned();
    let mut r = runner.run("screen_text.py", &["read".into(), "--image".into(), png_str.clone(), "--stdin".into()], Some(body.as_bytes()), Duration::from_secs(30));
    if team_cloud {
        let is_auth = r.as_ref().is_err_and(|e| {
            let code = serde_json::from_str::<Value>(&e.stdout).ok().and_then(|v| v["code"].as_str().map(String::from));
            code.as_deref() == Some("auth") || e.message.contains("401")
        });
        if is_auth && crate::team_auth::ensure_access_token_blocking(true).is_ok() {
            if let Some(c2) = cloud::payload("vision") {
                let body2 = json!({"draft": draft, "cloud": c2}).to_string();
                r = runner.run("screen_text.py", &["read".into(), "--image".into(), png_str, "--stdin".into()], Some(body2.as_bytes()), Duration::from_secs(30));
            }
        }
    }
    let _ = std::fs::remove_file(&png);
    let Some(t) = r.ok().and_then(|v| v["text"].as_str().map(str::to_owned)).filter(|t| !t.trim().is_empty() && t != draft) else { return };
    if ins::sequence() == seq {
        ins::set_text(&t);
        // the card still showing the draft shows what is on the clipboard now; so does the history
        let on_card = CARD.lock().unwrap().as_ref().is_some_and(|c| c.text.trim() == draft.trim());
        if on_card {
            show_card(app, &t);
        }
        if let Some(id) = entry {
            history::shared().update(&id, &t);
            let _ = app.emit(history::CHANGED, json!({}));
        }
    } else {
        eprintln!("screen text: refine not applied (the clipboard changed)");
    }
}

/// `text` on the clipboard, and Ctrl+V'd into the app in front when the paste rules say so (`may_paste`: false for a
/// text that isn't what was asked for — a failed translation's original). What became of it: for a paste, once the
/// field, read back, shows the text, or once that can't be told (at most 1.5 s).
fn deliver(text: &str, may_paste: bool) -> Outcome {
    let front = ins::front();
    let ours = front.as_ref().is_some_and(|f| f.pid == std::process::id());
    let blocked = front.as_ref().is_some_and(|f| ins::blocks_input(f.pid));
    let mut sit = Situation::new(front.is_some(), ours, false, !blocked);
    let focus = ins::focus_read(true);
    if let Some(f) = &focus {
        sit.focus_secure = f.password;
        sit.focus_is_text = f.editable;
    }
    let paste = may_paste && paste_policy::screen_text::decide(&sit) == paste_policy::screen_text::Decision::Paste;
    ins::set_text(text);
    if !paste {
        return Outcome::Copied;
    }
    let before = focus.and_then(|f| f.field);
    std::thread::sleep(Duration::from_millis(30));
    let pasted = ins::paste_keys();
    let mut seen = false;
    if pasted {
        if let Some(b) = &before {
            let t0 = Instant::now();
            while t0.elapsed().as_secs_f64() < paste_policy::landing::CONFIRM_TIMEOUT {
                std::thread::sleep(Duration::from_secs_f64(paste_policy::landing::POLL));
                if ins::field_text().is_some_and(|now| paste_policy::landing::landed(&b.text, b.sel_start, b.sel_len, &now, text) || landed_lines(&b.text, &now, text)) {
                    seen = true;
                    break;
                }
            }
        }
    }
    paste_policy::screen_text::outcome(pasted, seen)
}

/// Several lines pasted: the field reads its line breaks back its own way (Notepad's RichEdit: `\r`), so the text is
/// looked for with every break as `\n` (the field changed, and now holds it).
fn landed_lines(before: &str, now: &str, text: &str) -> bool {
    let nl = |s: &str| s.replace("\r\n", "\n").replace('\r', "\n");
    let (b, n, t) = (nl(before), nl(now), nl(text));
    t.contains('\n') && n != b && n.contains(t.trim_end())
}

// ------------------------------------------------------------------ translate

fn translate_text(app: &AppHandle, text: &str) {
    *LAST.lock().unwrap() = Some(text.to_string());
    // ⌥T's own target (Settings → Text & Translation, record.screen_text.translate.target — as the Mac's
    // ScreenTranslateConfig, not dictation's): Auto, or a language. The direction is decided here from the text's
    // language (direction.rs); the model gets one language
    let setting = crate::settings::read_config()
        .pointer("/record/screen_text/translate/target")
        .and_then(|v| v.as_str())
        .map(|t| if t == "zh-Hans" { "zh" } else { t })
        .filter(|t| !t.is_empty())
        .unwrap_or("auto")
        .to_owned();
    let detected = direction::language(text);
    if std::env::var_os("BLURT_DEBUG_KEYS").is_some() {
        eprintln!("screen text: translate {setting:?}, the text reads as {detected:?}");
    }
    let target = match direction::plan(&setting, &detected, &direction::pair()) {
        direction::Plan::Already(lang) => return already_in(app, text, &lang),
        direction::Plan::Send(t) => t,
    };
    line(app, "capture.text.translating", json!({}), 30_000, None);
    let team_cloud = cloud::team_managed();
    if team_cloud {
        if let Err(code) = cloud::refresh_team_token(false) {
            return failed(app, text, code, team_cloud);
        }
    }
    // Windows polishes and translates in the cloud only (no local polish model here): without one, say what it takes
    let Some(c) = cloud::payload("translate").or_else(|| cloud::payload("polish")) else {
        if team_cloud {
            return failed(app, text, "auth", team_cloud);
        }
        ins::set_text(text);
        return line(app, "capture.text.translate_needs_model", json!({}), 8000, None);
    };
    let runner = app.state::<AppState>().runner();
    if !server::start_polish(&runner).is_ok_and(|start| start.ready(Duration::from_secs(20))) {
        return failed(app, text, "", team_cloud);
    }
    let req = json!({"cmd": "translate", "text": text, "target": target, "cloud": c});
    let mut r = server::call(server::POLISH, &req, Duration::from_secs(40), None);
    let mut code = r.as_ref().and_then(|v| v["code"].as_str()).unwrap_or("").to_string();
    if team_cloud && r.as_ref().is_none_or(|v| v["ok"] != json!(true)) && (code == "auth" || code == "cloud_auth") {
        if let Err(code) = cloud::refresh_team_token(true) {
            return failed(app, text, code, team_cloud);
        }
        if let Some(c2) = cloud::payload("translate") {
            let req2 = json!({"cmd": "translate", "text": text, "target": target, "cloud": c2});
            r = server::call(server::POLISH, &req2, Duration::from_secs(40), None);
            code = r.as_ref().and_then(|v| v["code"].as_str()).unwrap_or("").to_string();
        }
    }
    let out = r.as_ref().filter(|v| v["ok"] == json!(true)).and_then(|v| v["text"].as_str()).map(str::trim).unwrap_or("").to_string();
    if out.is_empty() {
        return failed(app, text, &code, team_cloud);
    }
    // a fixed language the text was in already, which the identifier wasn't sure of ("X|keep" given back as it was)
    if let Some(lang) = target.strip_suffix("|keep").filter(|_| out == text.trim()) {
        return already_in(app, text, lang);
    }
    // the translation is on the clipboard (and pasted by dictation's rules), the island's one line says what became of
    // it, and when it went nowhere else the card under the island shows it whole, with Copy
    let o = deliver(&out, true);
    line(app, paste_policy::screen_text::line_key(o, true), json!({}), 5000, None);
    if paste_policy::screen_text::shows_card(o) {
        show_card(app, &out);
    }
    remember(app, Entry { source: Some(text.to_string()), target: Some(target), outcome: Some(o.as_str().into()), ..Entry::new(true, &out) });
}

/// A fixed language the text is in already: the original, copied as it is (not pasted: it isn't a translation), and
/// the island says so — "Already in English · original copied". No card: the text is on the screen.
fn already_in(app: &AppHandle, text: &str, lang: &str) {
    let o = deliver(text, false);
    line(app, "capture.text.already", json!({"lang": language_name(lang)}), 5000, None);
    remember(app, Entry { outcome: Some(o.as_str().into()), ..Entry::new(false, text) });
}

/// The result into the history with the app in front now (never Blurt itself) → its id (None: nothing is kept).
fn remember(app: &AppHandle, mut e: Entry) -> Option<String> {
    if let Some(f) = ins::front().filter(|f| f.pid != std::process::id()) {
        e.app = ins::app_name(&f).filter(|n| !n.is_empty()).or_else(|| (!f.exe.is_empty()).then(|| f.exe.clone()));
        e.bundle = (!f.exe.is_empty()).then(|| f.exe.clone());
    }
    history::remember(app, e)
}

/// The translation failed: the original is copied (never pasted), the line says why, with Try Again.
fn failed(app: &AppHandle, text: &str, code: &str, team_cloud: bool) {
    deliver(text, false);
    let (key, action) = match code {
        c if c.contains("auth") || c.contains("key") => {
            if team_cloud {
                ("capture.text.translate_team_auth", Some(("team.sign_in", "dictation.toast.team_auth.action")))
            } else {
                ("capture.text.translate_key", Some(("text.retry", "capture.text.try_again")))
            }
        }
        c if c.contains("rate") || c.contains("quota") => {
            if team_cloud {
                ("capture.text.translate_team_quota", Some(("team.account", "dictation.toast.team_quota.action")))
            } else {
                ("capture.text.translate_quota", Some(("text.retry", "capture.text.try_again")))
            }
        }
        c if c.contains("network") || c.contains("timeout") || c.contains("offline") => {
            ("capture.text.translate_offline", Some(("text.retry", "capture.text.try_again")))
        }
        c if !team_cloud && c.contains("no_model") => return line(app, "capture.text.translate_needs_model", json!({}), 8000, None),
        _ => ("capture.text.translate_failed", Some(("text.retry", "capture.text.try_again"))),
    };
    line(app, key, json!({}), 8000, action);
}

/// A target language's name in the UI language ("Already in English · original copied").
fn language_name(code: &str) -> String {
    let zh = crate::l10n::lang().starts_with("zh");
    let names: &[(&str, &str, &str)] = &[
        ("en", "English", "英文"),
        ("zh", "Chinese", "中文"),
        ("zh-Hans", "Chinese", "中文"),
        ("zh-Hant", "Traditional Chinese", "繁体中文"),
        ("ja", "Japanese", "日文"),
        ("ko", "Korean", "韩文"),
        ("fr", "French", "法文"),
        ("de", "German", "德文"),
        ("es", "Spanish", "西班牙文"),
        ("ru", "Russian", "俄文"),
        ("pt", "Portuguese", "葡萄牙文"),
        ("it", "Italian", "意大利文"),
    ];
    names.iter().find(|(c, _, _)| *c == code).map_or(code.to_string(), |(_, en, z)| if zh { z } else { en }.to_string())
}

// ------------------------------------------------------------------ the card (the Mac's ScreenTextCard): ⌥C's text or ⌥T's translation

/// The card's text (Copy puts it on the clipboard again) and whether it holds Esc now.
static CARD: Mutex<Option<CardState>> = Mutex::new(None);

struct CardState {
    /// which card this is (a destroyed card's late event never clears the next one's state)
    gen: u64,
    text: String,
    esc: bool,
    listener: tauri::EventId,
}

const CARD_W: f64 = 400.0;
/// room for the card's shadow left and right of it (textcard.css margin): the window is wider than the card
const SHADOW_ROOM: f64 = 24.0;

/// Under the island, in the live panel's width and place; a card already up takes the new text. Only for a text that
/// went nowhere but the clipboard (`shows_card`).
fn show_card(app: &AppHandle, text: &str) {
    let label = Kind::TextCard.label();
    if let Some(c) = CARD.lock().unwrap().as_mut() {
        c.text = text.to_string();
        let _ = app.emit_to(label, overlay::ev::NOTE, json!({"op": "text", "text": text}));
        return;
    }
    let Some(isl) = island::rect(app) else { return };
    let scale = app
        .available_monitors()
        .ok()
        .and_then(|ms| ms.into_iter().find(|m| m.position().x <= isl.x && isl.x < m.position().x + m.size().width as i32))
        .map_or(1.0, |m| m.scale_factor());
    let w = ((CARD_W + 2.0 * SHADOW_ROOM) * scale).round() as u32;
    // under the island — and under the hanging cards while they are down (the island page says where they end)
    let top = island::below_cards(app).unwrap_or(isl.y + (42.0 * scale) as i32);
    let at = blurt_capture::Region::new(isl.x + isl.w as i32 / 2 - w as i32 / 2, top, w, (120.0 * scale) as u32);
    open_card(app, text, at, &capture::overlay_config());
}

/// The page normally fades out after 10 s. Also retire a window whose page never
/// starts, or whose close message never arrives (#39).
const CARD_TIMEOUT: Duration = Duration::from_secs(12);

fn open_card(app: &AppHandle, text: &str, at: blurt_capture::Region, cfg: &overlay::OverlayConfig) {
    let label = Kind::TextCard.label();
    static GEN: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(0);
    let gen = GEN.fetch_add(1, std::sync::atomic::Ordering::SeqCst) + 1;
    let mut params = std::collections::BTreeMap::new();
    params.insert("text", text.to_string());
    params.insert("g", gen.to_string());
    // A fast page can send its first size before open returns. Queue it for the
    // window's worker, and never deliver a previous page's close to this card.
    let (tx, rx) = std::sync::mpsc::channel();
    let id = overlay::listen_from(app, overlay::ev::ACTION, label, move |v| {
        if v["g"].as_u64() == Some(gen) {
            let _ = tx.send(v);
        }
    });
    let Ok(win) = overlay::open(app, Kind::TextCard, cfg, at, params) else {
        app.unlisten(id);
        return;
    };
    *CARD.lock().unwrap() = Some(CardState { gen, text: text.to_string(), esc: false, listener: id });
    {
        let a = app.clone();
        win.on_window_event(move |e| {
            if matches!(e, tauri::WindowEvent::Destroyed) {
                card_gone(&a, Some(gen));
            }
        });
    }
    let a = app.clone();
    std::thread::spawn(move || {
        let mut last = (f64::NAN, f64::NAN);
        let mut shown = false;
        let mut inside = false;
        let mut active = Instant::now();
        // A non-activating window may get no pointerenter on Windows until clicked.
        // Keep feeding the page the pointer, even while clicks go through it.
        let tick = Duration::from_millis(if cfg!(windows) { 33 } else { 100 });
        loop {
            let event = rx.recv_timeout(tick);
            if !CARD.lock().unwrap().as_ref().is_some_and(|c| c.gen == gen) {
                return;
            }
            if let Ok(v) = event {
                match v["action"].as_str() {
                    Some("textcard.size") => {
                        let Some(h) = v["h"].as_f64().filter(|h| *h > 34.0) else { continue };
                        if win.set_size(tauri::LogicalSize::new(CARD_W + 2.0 * SHADOW_ROOM, h)).is_err() {
                            break;
                        }
                        if !shown {
                            #[cfg(windows)]
                            let _ = win.set_ignore_cursor_events(true);
                            if win.show().is_err() {
                                break;
                            }
                            shown = true;
                        }
                        active = Instant::now();
                        last = (f64::NAN, f64::NAN);
                    }
                    // A stationary cursor can outlive a crashed renderer. Only the
                    // live page can confirm the card is still being read.
                    Some("textcard.hover") if inside => active = Instant::now(),
                    Some("textcard.copy") => {
                        let text = CARD.lock().unwrap().as_ref().filter(|c| c.gen == gen).map(|c| c.text.clone());
                        if let Some(t) = text {
                            ins::set_text(&t);
                        }
                    }
                    Some("textcard.pointer") if shown => {
                        inside = v["inside"] == true;
                        #[cfg(windows)]
                        let _ = win.set_ignore_cursor_events(!inside);
                        hold_esc(&a, gen, inside);
                        active = Instant::now();
                    }
                    Some("textcard.close") => {
                        // Release the mouse and Esc at the start of the fade. Only
                        // destroy this window, even if its label has been reused.
                        if shown {
                            let _ = win.set_ignore_cursor_events(true);
                            hold_esc(&a, gen, false);
                            std::thread::sleep(Duration::from_millis(320));
                        }
                        break;
                    }
                    _ => {}
                }
            }
            if active.elapsed() >= CARD_TIMEOUT {
                break;
            }
            if !shown {
                continue;
            }
            let (Ok(c), Ok(o), Ok(k)) = (a.cursor_position(), win.outer_position(), win.scale_factor()) else { continue };
            let at = (((c.x - o.x as f64) / k).round(), ((c.y - o.y as f64) / k).round());
            if at != last {
                last = at;
                let _ = win.emit_to(label, overlay::ev::NOTE, json!({"op": "cursor", "x": at.0, "y": at.1}));
            }
        }
        if CARD.lock().unwrap().as_ref().is_some_and(|c| c.gen == gen) {
            let _ = win.hide();
            let _ = win.destroy();
        }
        card_gone(&a, Some(gen));
    });
}

/// Esc is a system-wide key only while the pointer is over the card (an Esc meant for the app in front is never
/// taken otherwise).
fn hold_esc(app: &AppHandle, gen: u64, on: bool) {
    let mut g = CARD.lock().unwrap();
    let Some(c) = g.as_mut() else { return };
    if c.gen != gen || c.esc == on {
        return;
    }
    c.esc = on;
    // Shortcut registration waits for the main thread, which can itself be
    // handling Destroyed and waiting for CARD.
    drop(g);
    let gs = app.global_shortcut();
    if on {
        let _ = gs.on_shortcut("Escape", |app, _sc, ev| {
            if ev.state == ShortcutState::Pressed {
                let _ = app.emit_to(Kind::TextCard.label(), overlay::ev::NOTE, json!({"op": "close"}));
            }
        });
    } else {
        let _ = gs.unregister("Escape");
    }
}

fn card_gone(app: &AppHandle, gen: Option<u64>) {
    let card = CARD.lock().unwrap().take_if(|c| gen.is_none_or(|g| g == c.gen));
    if let Some(c) = card {
        if c.esc {
            let _ = app.global_shortcut().unregister("Escape");
        }
        app.unlisten(c.listener);
    }
}

/// The next ⌥C / ⌥T: the card goes.
fn close_card(app: &AppHandle) {
    if let Some(w) = app.get_webview_window(Kind::TextCard.label()) {
        let _ = w.destroy();
    }
    card_gone(app, None);
}

/// Run with a desktop (Linux: xvfb-run -a cargo test --lib text_card_lifetime -- --ignored).
/// A real overlay with a missing page, then the events a working page would send.
#[cfg(test)]
#[test]
#[ignore = "requires a desktop and a Tauri event loop"]
fn text_card_lifetime() {
    fn wait_for(limit: Duration, condition: impl Fn() -> bool) {
        let start = Instant::now();
        while !condition() {
            assert!(start.elapsed() < limit, "card did not reach the expected state");
            std::thread::sleep(Duration::from_millis(20));
        }
    }

    let mut context = tauri::generate_context!();
    context.config_mut().build.dev_url = None;
    let app = tauri::Builder::default()
        .any_thread()
        .plugin(tauri_plugin_global_shortcut::Builder::new().build())
        .build(context)
        .unwrap();
    let a = app.handle().clone();
    let task = std::thread::spawn(move || {
        let label = Kind::TextCard.label();
        let cfg = overlay::OverlayConfig { base: "missing/".into(), ..Default::default() };
        let at = blurt_capture::Region::new(544, 46, 448, 120);
        let open = || {
            open_card(&a, "test", at, &cfg);
            let gen = CARD.lock().unwrap().as_ref().unwrap().gen;
            (gen, a.get_webview_window(label).unwrap())
        };
        let send = |gen: u64, action: &str| {
            a.emit(overlay::ev::ACTION, json!({"label": label, "g": gen, "action": action, "h": 84, "inside": true})).unwrap();
        };
        let second = Duration::from_secs(1);
        let (first, win) = open();
        assert!(!win.is_visible().unwrap(), "unrendered card covers the desktop");
        send(first, "textcard.size");
        wait_for(second, || win.is_visible().unwrap());
        send(first, "textcard.close");
        close_card(&a);
        wait_for(second, || a.get_webview_window(label).is_none());

        let (next, win) = open();
        send(next, "textcard.size");
        wait_for(second, || win.is_visible().unwrap());
        send(first, "textcard.close");
        std::thread::sleep(Duration::from_millis(500));
        assert!(win.is_visible().unwrap(), "an old close dismissed the replacement");
        // The page stops answering mid-hover. A stationary pointer must not keep the window alive.
        win.set_cursor_position(tauri::PhysicalPosition::new(80, 20)).unwrap();
        send(next, "textcard.pointer");
        wait_for(second, || CARD.lock().unwrap().as_ref().is_some_and(|c| c.esc));
        send(next, "textcard.hover");
        wait_for(CARD_TIMEOUT + second, || a.get_webview_window(label).is_none() && CARD.lock().unwrap().is_none());
    });
    let handle = app.handle().clone();
    let done = std::thread::spawn(move || {
        let result = task.join();
        handle.exit(0);
        result
    });
    app.run_return(|_, _| {});
    done.join().unwrap().unwrap();
}
