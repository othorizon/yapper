//! Clean image + text payload for copying main-window items directly to the clipboard (matching card copy,
//! without generating an agent handoff or changing item state).

use std::path::{Path, PathBuf};

use serde_json::Value;
use tauri::AppHandle;
use tauri_plugin_clipboard_manager::ClipboardExt;

use crate::island::{card_drop, clipboard_seq, drop_in};

const IMAGE_HEADINGS: &[&str] = &["截图", "screenshots"];
const QUOTE_HEADINGS: &[&str] = &["原话", "said"];
const TITLE_TRIM_CHARS: &[char] = &['.', '。', ';', '；', ',', '，', ':', '：', '、', ' '];

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct CopyEntry {
    pub images: Vec<PathBuf>,
    pub text: Option<String>,
}

struct Section {
    heading: Option<String>,
    is_quote: bool,
    body: String,
}

fn strip_front_matter(text: &str) -> &str {
    let mut lines = text.split('\n');
    let Some(first) = lines.next() else { return text };
    if first.trim() != "---" {
        return text;
    }
    let mut offset = first.len() + 1;
    for line in lines {
        offset += line.len() + 1;
        if line.trim() == "---" {
            return text.get(offset..).unwrap_or("");
        }
    }
    text
}

fn unescape_heading(line: &str) -> &str {
    let slashes = line.bytes().take_while(|&b| b == b'\\').count();
    if slashes > 0 && line[slashes..].starts_with("## ") {
        &line[1..]
    } else {
        line
    }
}

fn parse_sections(markdown: Option<&str>) -> Vec<Section> {
    let Some(md) = markdown.filter(|s| !s.is_empty()) else {
        return vec![];
    };
    let normalized = md.replace("\r\n", "\n").replace('\r', "\n");
    let body = strip_front_matter(&normalized);

    let mut out = Vec::new();
    let mut cur_heading: Option<String> = None;
    let mut cur_quote = false;
    let mut skip_section = false;
    let mut cur_lines: Vec<String> = Vec::new();

    let flush = |out: &mut Vec<Section>,
                 cur_heading: &Option<String>,
                 cur_quote: bool,
                 skip_section: bool,
                 cur_lines: &mut Vec<String>| {
        if skip_section {
            cur_lines.clear();
            return;
        }
        let processed: Vec<String> = cur_lines
            .drain(..)
            .map(|line| {
                let mut s = unescape_heading(&line);
                if cur_quote {
                    if let Some(rest) = s.strip_prefix("> ") {
                        s = rest;
                    } else if s == ">" {
                        s = "";
                    } else if let Some(rest) = s.strip_prefix('>') {
                        s = rest;
                    }
                }
                s.to_string()
            })
            .collect();
        let text = processed.join("\n").trim().to_string();
        if !text.is_empty() {
            out.push(Section {
                heading: cur_heading.clone(),
                is_quote: cur_quote,
                body: text,
            });
        }
    };

    for line in body.split('\n') {
        let trimmed = line.trim();
        if let Some(rest) = trimmed.strip_prefix("## ") {
            flush(&mut out, &cur_heading, cur_quote, skip_section, &mut cur_lines);
            let heading = rest.trim().to_string();
            let low = heading.to_lowercase();
            skip_section = IMAGE_HEADINGS.contains(&low.as_str());
            cur_quote = QUOTE_HEADINGS.contains(&low.as_str());
            cur_heading = Some(heading);
            continue;
        }
        if skip_section || trimmed.starts_with("![") {
            continue;
        }
        cur_lines.push(line.to_string());
    }
    flush(&mut out, &cur_heading, cur_quote, skip_section, &mut cur_lines);
    out
}

fn quote_starts_with_title(quote: &str, title: &str) -> bool {
    let mut base = title.trim();
    if let Some(stripped) = base.strip_suffix('…') {
        base = stripped;
    } else if let Some(stripped) = base.strip_suffix("...") {
        base = stripped;
    }
    let base = base.trim_matches(TITLE_TRIM_CHARS);
    if base.is_empty() {
        return true;
    }
    quote.trim().starts_with(base)
}

fn is_placeholder_snap_title(title: &str) -> bool {
    let rest = title
        .strip_prefix("截图 ")
        .or_else(|| title.strip_prefix("Screenshot "));
    let Some(hhmm) = rest else { return false };
    let b = hhmm.as_bytes();
    b.len() == 5
        && b[0].is_ascii_digit()
        && b[1].is_ascii_digit()
        && b[2] == b':'
        && b[3].is_ascii_digit()
        && b[4].is_ascii_digit()
}

fn collapse_blank_lines(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    let mut newlines = 0usize;
    for ch in s.chars() {
        if ch == '\n' {
            newlines += 1;
            if newlines <= 2 {
                out.push(ch);
            }
        } else {
            newlines = 0;
            out.push(ch);
        }
    }
    out.trim().to_string()
}

/// Extract clean plain text from an item's title and `.md` contents (mirrors macOS `ItemCopyContent.extractText`).
pub fn extract_text(
    title: &str,
    markdown: Option<&str>,
    source_type: Option<&str>,
    has_images: bool,
) -> Option<String> {
    let clean_title = title.trim();
    let sections = parse_sections(markdown);

    let raw = if sections.is_empty() {
        if has_images && source_type == Some("snap") && is_placeholder_snap_title(clean_title) {
            None
        } else if clean_title.is_empty() {
            None
        } else {
            Some(clean_title.to_string())
        }
    } else if sections.len() == 1 && (sections[0].is_quote || sections[0].heading.is_none()) {
        let body = &sections[0].body;
        if clean_title.is_empty() || quote_starts_with_title(body, clean_title) {
            Some(body.clone())
        } else {
            Some(format!("{clean_title}\n\n{body}"))
        }
    } else {
        let mut blocks = Vec::new();
        if !clean_title.is_empty() {
            blocks.push(clean_title.to_string());
        }
        if !(sections.len() == 1 && sections[0].body == clean_title) {
            for s in &sections {
                if let Some(h) = s.heading.as_deref().filter(|h| !h.is_empty()) {
                    blocks.push(format!("{h}\n{}", s.body));
                } else {
                    blocks.push(s.body.clone());
                }
            }
        }
        if blocks.is_empty() {
            None
        } else {
            Some(blocks.join("\n\n"))
        }
    };

    raw.map(|t| collapse_blank_lines(&t)).filter(|t| !t.is_empty())
}

fn parse_front_matter_fields(markdown: &str) -> (Option<String>, Vec<Value>) {
    let normalized = markdown.replace("\r\n", "\n").replace('\r', "\n");
    let mut lines = normalized.split('\n');
    let Some(first) = lines.next() else {
        return (None, vec![]);
    };
    if first.trim() != "---" {
        return (None, vec![]);
    }
    let mut source_type = None;
    let mut frames = Vec::new();
    for line in lines {
        if line.trim() == "---" {
            break;
        }
        if let Some(rest) = line.strip_prefix("source:") {
            if let Ok(v) = serde_json::from_str::<Value>(rest.trim()) {
                if let Some(t) = v.get("type").and_then(Value::as_str) {
                    source_type = Some(t.to_string());
                }
            }
        } else if let Some(rest) = line.strip_prefix("frames:") {
            if let Ok(Value::Array(arr)) = serde_json::from_str::<Value>(rest.trim()) {
                frames = arr;
            }
        }
    }
    (source_type, frames)
}

fn has_frame_annotation(frame: &Value) -> bool {
    for key in ["caption", "text", "note"] {
        if frame
            .get(key)
            .and_then(Value::as_str)
            .is_some_and(|s| !s.trim().is_empty())
        {
            return true;
        }
    }
    false
}

fn is_snap_raw_duplicate(marked_path: &str, candidate_path: &str) -> bool {
    let m_name = Path::new(marked_path).file_name().and_then(|s| s.to_str()).unwrap_or("");
    let c_name = Path::new(candidate_path).file_name().and_then(|s| s.to_str()).unwrap_or("");
    let Some((m_stem, m_ext)) = m_name.split_once(".marked.") else {
        return false;
    };
    if c_name.contains(".marked.") {
        return false;
    }
    let c_path = Path::new(c_name);
    let c_stem = c_path.file_stem().and_then(|s| s.to_str()).unwrap_or("");
    let c_ext = c_path.extension().and_then(|s| s.to_str()).unwrap_or("");
    if !m_ext.eq_ignore_ascii_case(c_ext) {
        return false;
    }
    if c_stem == m_stem {
        return true;
    }
    match (m_stem.parse::<u64>(), c_stem.parse::<u64>()) {
        (Ok(m), Ok(c)) => c == m + 1,
        _ => false,
    }
}

/// Deduplicate frame paths for a snap item so copying matches ⌥A → ⌘↩ (annotated image only, plus any extra images).
pub fn deduplicated_frame_paths(frames: &[Value], source_type: Option<&str>) -> Vec<String> {
    let mut skip_index = None;
    if source_type == Some("snap") && frames.len() >= 2 {
        let p0 = frames[0].get("path").and_then(Value::as_str).unwrap_or("");
        let p1 = frames[1].get("path").and_then(Value::as_str).unwrap_or("");
        if !p0.is_empty()
            && !p1.is_empty()
            && !has_frame_annotation(&frames[1])
            && is_snap_raw_duplicate(p0, p1)
        {
            skip_index = Some(1);
        }
    }
    frames
        .iter()
        .enumerate()
        .filter(|(idx, _)| Some(*idx) != skip_index)
        .filter_map(|(_, f)| {
            f.get("path")
                .and_then(Value::as_str)
                .filter(|p| !p.is_empty())
                .map(str::to_owned)
        })
        .collect()
}

fn resolve_frame(path_str: &str, bases: &[PathBuf]) -> Option<PathBuf> {
    let p = PathBuf::from(path_str);
    if p.is_absolute() {
        return p.is_file().then_some(p);
    }
    for base in bases {
        let cand = crate::paths::normalize(&base.join(path_str));
        if cand.is_file() {
            return Some(cand);
        }
    }
    None
}

/// Build `CopyEntry` values for indexed item rows.
pub fn collect_entries(rows: &[Value]) -> Vec<CopyEntry> {
    let mut out = Vec::new();
    for row in rows {
        if row.get("parse_error").and_then(Value::as_str).is_some_and(|s| !s.is_empty()) {
            continue;
        }
        let raw_path = row.get("path").and_then(Value::as_str).unwrap_or("");
        let legacy = raw_path.contains('#');
        let file_path = PathBuf::from(raw_path.split('#').next().unwrap_or(raw_path));
        let md = if !legacy && file_path.is_file() {
            std::fs::read_to_string(&file_path).ok()
        } else {
            None
        };
        let (fm_source, fm_frames) = md
            .as_deref()
            .map(parse_front_matter_fields)
            .unwrap_or((None, vec![]));
        let source_type = row
            .get("source_type")
            .and_then(Value::as_str)
            .filter(|s| !s.is_empty())
            .map(str::to_owned)
            .or(fm_source);

        let mut bases = Vec::new();
        if let Some(store_root) = file_path.parent().and_then(Path::parent) {
            bases.push(store_root.to_path_buf());
        }
        if let Some(sd) = row.get("session_dir").and_then(Value::as_str).filter(|s| !s.is_empty()) {
            bases.push(PathBuf::from(sd));
        }

        let mut images = Vec::new();
        for rel in deduplicated_frame_paths(&fm_frames, source_type.as_deref()) {
            if let Some(found) = resolve_frame(&rel, &bases) {
                images.push(found);
            }
        }
        if images.is_empty() {
            if let Some(pf) = row.get("primary_frame").and_then(Value::as_str).filter(|s| !s.is_empty()) {
                let p = PathBuf::from(pf);
                if p.is_file() {
                    images.push(p);
                }
            }
        }

        let title = row.get("title").and_then(Value::as_str).unwrap_or("");
        let mut text = extract_text(title, md.as_deref(), source_type.as_deref(), !images.is_empty());
        if text.is_none() && images.is_empty() {
            if let Some(q) = row.get("quote").and_then(Value::as_str).map(str::trim).filter(|s| !s.is_empty()) {
                text = Some(q.to_string());
            }
        }
        if images.is_empty() && text.is_none() {
            continue;
        }
        out.push(CopyEntry { images, text });
    }
    out
}

fn escape_html(s: &str) -> String {
    s.replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;")
        .replace('\n', "<br>")
}

/// Write `entries` to the system clipboard:
///  • 1 image + no text → native bitmap (`write_image`, marked as ours so Ctrl+V in Yapper doesn't re-import)
///  • text only → plain text (`write_text`)
///  • image(s) + text (or multiple images) → HTML + plain text fallback (`write_html`, matching `island::copy_cards`)
pub fn copy_entries(app: &AppHandle, entries: &[CopyEntry]) -> Result<bool, String> {
    if entries.is_empty() {
        return Ok(false);
    }
    let total_images: usize = entries.iter().map(|e| e.images.len()).sum();
    let texts: Vec<&str> = entries.iter().filter_map(|e| e.text.as_deref()).collect();

    if total_images == 0 {
        if texts.is_empty() {
            return Ok(false);
        }
        app.clipboard()
            .write_text(texts.join("\n\n"))
            .map_err(|e| e.to_string())?;
        return Ok(true);
    }

    if total_images == 1 && texts.is_empty() {
        if let Some(img_path) = entries.iter().flat_map(|e| e.images.iter()).next() {
            if let Ok(img) = tauri::image::Image::from_path(img_path) {
                app.clipboard().write_image(&img).map_err(|e| e.to_string())?;
                drop_in::mark_ours(clipboard_seq(), (img.width(), img.height()));
                return Ok(true);
            }
        }
    }

    let mut html = String::new();
    let mut lines: Vec<card_drop::DragCard> = Vec::new();
    for entry in entries {
        if entry.images.is_empty() {
            if let Some(t) = &entry.text {
                html.push_str(&format!("<p>{}</p>", escape_html(t)));
                lines.push(card_drop::DragCard { file: None, note: Some(t.clone()) });
            }
            continue;
        }
        for (idx, path) in entry.images.iter().enumerate() {
            let url = tauri::Url::from_file_path(path).map(|u| u.to_string()).unwrap_or_default();
            if !url.is_empty() {
                html.push_str(&format!("<p><img src=\"{url}\"></p>"));
            }
            let note = if idx + 1 == entry.images.len() { entry.text.clone() } else { None };
            lines.push(card_drop::DragCard { file: Some(path.clone()), note });
        }
        if let Some(t) = &entry.text {
            html.push_str(&format!("<p>{}</p>", escape_html(t)));
        }
    }
    let plain = card_drop::copy_text(&lines).unwrap_or_else(|| texts.join("\n\n"));
    app.clipboard()
        .write_html(html, Some(plain))
        .map_err(|e| e.to_string())?;
    Ok(true)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn snap_single_sentence_quote_avoids_duplication() {
        let md = "---\nschema: 3\ntitle: \"这个按钮点不动\"\nsource: {\"type\": \"snap\", \"shot\": 1}\n---\n\n## 原话\n\n> 这个按钮点不动。\n\n## 截图\n\n![](assets/u1/1.png)\n";
        assert_eq!(
            extract_text("这个按钮点不动", Some(md), Some("snap"), true).as_deref(),
            Some("这个按钮点不动。")
        );
    }

    #[test]
    fn snap_truncated_title_and_multiline_quote() {
        let long_first = "测试文本".repeat(25);
        let truncated = format!("{}…", long_first.chars().take(79).collect::<String>());
        let md = format!("---\nschema: 3\n---\n\n## 原话\n\n> {long_first}\n> 第二行补充\n");
        assert_eq!(
            extract_text(&truncated, Some(&md), Some("snap"), true).as_deref(),
            Some(format!("{long_first}\n第二行补充").as_str())
        );
    }

    #[test]
    fn snap_edited_title_keeps_title_and_quote() {
        let md = "---\nschema: 3\n---\n\n## 原话\n\n> 点确认按钮没有任何反应\n";
        assert_eq!(
            extract_text("支付弹窗 Bug", Some(md), Some("snap"), true).as_deref(),
            Some("支付弹窗 Bug\n\n点确认按钮没有任何反应")
        );
    }

    #[test]
    fn bare_snap_placeholder_title_returns_none() {
        let md = "---\nschema: 3\n---\n\n## 截图\n\n![](assets/u1/1.png)\n";
        assert_eq!(extract_text("截图 15:30", Some(md), Some("snap"), true), None);
        assert_eq!(extract_text("Screenshot 09:05", Some(md), Some("snap"), true), None);
    }

    #[test]
    fn structured_item_keeps_sections_without_screenshots() {
        let md = "---\nschema: 3\n---\n\n## Said\n\n> Clicking login does nothing.\n\n## Actual\n\nNothing happens.\n\n## Screenshots\n\n![](assets/u1/1.png)\n";
        assert_eq!(
            extract_text("Login button", Some(md), Some("recording"), true).as_deref(),
            Some("Login button\n\nSaid\nClicking login does nothing.\n\nActual\nNothing happens.")
        );
    }

    #[test]
    fn deduplicated_frames_skips_snap_unmarked_original() {
        let frames = vec![
            json!({"path": "assets/u1/1.marked.png"}),
            json!({"path": "assets/u1/2.png"}),
            json!({"path": "assets/u1/3.png"}),
        ];
        assert_eq!(
            deduplicated_frame_paths(&frames, Some("snap")),
            vec!["assets/u1/1.marked.png", "assets/u1/3.png"]
        );
        assert_eq!(
            deduplicated_frame_paths(&frames, Some("recording")),
            vec!["assets/u1/1.marked.png", "assets/u1/2.png", "assets/u1/3.png"]
        );
    }
}
