//! Native Rust Team Cloud speech recognition (`POST {server_url}/api/v1/proxy/asr/chat/completions`).
//!
//! When signed in to Yapper Team Cloud, dictation and voice notes call the Team Server's Bailian
//! ASR proxy directly via `reqwest` instead of spawning `uv run --script transcribe.py serve`:
//! - zero dependency on `uv`, Python, or `sherpa-onnx` wheels on fresh Windows installs;
//! - zero local model cold-start wait (never shows "正在加载语音模型");
//! - automatic 401 token refresh via `team_auth::ensure_access_token_with(true)`.

use std::path::Path;
use std::sync::OnceLock;
use std::time::{Duration, Instant};

use base64::engine::general_purpose::STANDARD as BASE64;
use base64::Engine;
use serde_json::{json, Value};

use crate::{app_log, paths, settings, team_auth};

/// Maximum duration (seconds) per request sent to DashScope compatible ASR (matches `transcribe.py` `DashScope.max_chunk`).
const MAX_CHUNK_SECS: usize = 50;
/// 16 kHz mono 16-bit PCM WAV sample rate (`mic::SR`).
const SR: usize = 16_000;
/// Standard PCM WAV header size in bytes (matching `mic::write_wav`).
const WAV_HEADER_BYTES: usize = 44;
/// Minimum PCM data bytes required (~0.1 s at 16 kHz mono 16-bit PCM).
const MIN_PCM_BYTES: usize = 3200;

fn rt() -> &'static tokio::runtime::Runtime {
    static RT: OnceLock<tokio::runtime::Runtime> = OnceLock::new();
    RT.get_or_init(|| {
        tokio::runtime::Builder::new_multi_thread()
            .worker_threads(2)
            .thread_name("yapper-asr")
            .enable_all()
            .build()
            .expect("build team_asr tokio runtime")
    })
}

/// Optional field/app context forwarded as system context to Qwen3-ASR (same shape as `engine::AsrCtx`).
#[derive(Clone, Debug, Default)]
pub struct Context {
    pub before: String,
    pub hint: String,
    pub app: String,
    pub app_bundle: String,
    pub prior: String,
    pub take_id: Option<String>,
    pub team_eligible: Option<bool>,
    pub team_exclude_reason: Option<String>,
}

/// Build the system context string sent alongside the audio (active vocabulary terms, app name, hint, prior text, field text).
pub fn build_context(ctx: &Context, vocab_terms: &[String]) -> String {
    let mut parts: Vec<String> = Vec::new();
    let app = ctx.app.trim();
    if !app.is_empty() {
        parts.push(app.to_string());
    }
    let hint = ctx.hint.trim();
    if !hint.is_empty() {
        parts.push(hint.to_string());
    }
    if !vocab_terms.is_empty() {
        parts.push(vocab_terms.join(", "));
    }
    let prior = ctx.prior.trim();
    if !prior.is_empty() {
        parts.push(prior.to_string());
    }
    let before = ctx.before.trim();
    if !before.is_empty() {
        parts.push(before.to_string());
    }
    parts.join("\n")
}

fn is_cjk_or_fullwidth(c: char) -> bool {
    matches!(
        c,
        '\u{3000}'..='\u{303F}'
            | '\u{3040}'..='\u{30FF}'
            | '\u{3400}'..='\u{4DBF}'
            | '\u{4E00}'..='\u{9FFF}'
            | '\u{F900}'..='\u{FAFF}'
            | '\u{AC00}'..='\u{D7AF}'
            | '\u{FF00}'..='\u{FFEF}'
    )
}

fn is_cjk_punct(c: char) -> bool {
    matches!(c, '\u{3000}'..='\u{303F}' | '\u{FF00}'..='\u{FFEF}')
}

/// Join multi-chunk ASR transcripts cleanly (no spaces inside CJK spans; spaces between Latin/mixed spans).
pub fn join_chunks(chunks: &[String]) -> String {
    let mut out = String::new();
    for piece in chunks {
        let t = piece.trim();
        if t.is_empty() {
            continue;
        }
        if let (Some(prev), Some(next)) = (out.chars().last(), t.chars().next()) {
            let need_space = !prev.is_whitespace()
                && !next.is_whitespace()
                && !is_cjk_punct(prev)
                && !is_cjk_punct(next)
                && !(is_cjk_or_fullwidth(prev) && is_cjk_or_fullwidth(next))
                && !matches!(next, '.' | ',' | '!' | '?' | ';' | ':' | ')' | ']');
            if need_space {
                out.push(' ');
            }
        }
        out.push_str(t);
    }
    out
}

pub fn wav_pcm_bytes(wav_bytes: &[u8]) -> usize {
    if wav_bytes.len() < WAV_HEADER_BYTES || &wav_bytes[0..4] != b"RIFF" || &wav_bytes[8..12] != b"WAVE" {
        return wav_bytes.len().saturating_sub(WAV_HEADER_BYTES);
    }
    let mut pos = 12usize;
    while pos + 8 <= wav_bytes.len() {
        let id = &wav_bytes[pos..pos + 4];
        let size = u32::from_le_bytes(wav_bytes[pos + 4..pos + 8].try_into().unwrap()) as usize;
        let start = pos + 8;
        let end = start.saturating_add(size).min(wav_bytes.len());
        if id == b"data" {
            return end.saturating_sub(start);
        }
        pos = start.saturating_add(size + (size % 2));
    }
    wav_bytes.len().saturating_sub(WAV_HEADER_BYTES)
}

pub fn extract_take_id(wav: &Path, override_id: Option<&str>) -> Option<String> {
    if let Some(tid) = override_id.map(str::trim).filter(|s| s.starts_with("d-") || s.starts_with("v-") || s.starts_with("n-")) {
        return Some(tid.to_string());
    }
    wav.file_stem()
        .and_then(|s| s.to_str())
        .map(str::trim)
        .filter(|s| s.starts_with("d-") || s.starts_with("v-") || s.starts_with("n-"))
        .map(String::from)
}

/// Read active vocabulary terms from `$BLURT_HOME/dictation/vocabulary.json` (mirrors `engine::vocab()`).
fn active_vocab_terms() -> Vec<String> {
    let p = paths::blurt_home().join("dictation").join("vocabulary.json");
    let v: Value = std::fs::read_to_string(p)
        .ok()
        .and_then(|s| serde_json::from_str(&s).ok())
        .unwrap_or(json!({}));
    super::words::active(&v)
        .into_iter()
        .filter_map(|item| item.get("term").and_then(Value::as_str).map(str::trim).filter(|s| !s.is_empty()).map(String::from))
        .collect()
}

/// Wrap raw 16-bit mono 16 kHz PCM bytes into a complete RIFF/WAVE buffer.
fn encode_pcm_wav(pcm: &[u8], sample_rate: u32, channels: u16, bits_per_sample: u16) -> Vec<u8> {
    let byte_rate = sample_rate * u32::from(channels) * u32::from(bits_per_sample) / 8;
    let block_align = channels * bits_per_sample / 8;
    let data_len = pcm.len() as u32;
    let mut out = Vec::with_capacity(WAV_HEADER_BYTES + pcm.len());
    out.extend_from_slice(b"RIFF");
    out.extend_from_slice(&(36u32.saturating_add(data_len)).to_le_bytes());
    out.extend_from_slice(b"WAVEfmt ");
    out.extend_from_slice(&16u32.to_le_bytes());
    out.extend_from_slice(&1u16.to_le_bytes()); // PCM
    out.extend_from_slice(&channels.to_le_bytes());
    out.extend_from_slice(&sample_rate.to_le_bytes());
    out.extend_from_slice(&byte_rate.to_le_bytes());
    out.extend_from_slice(&block_align.to_le_bytes());
    out.extend_from_slice(&bits_per_sample.to_le_bytes());
    out.extend_from_slice(b"data");
    out.extend_from_slice(&data_len.to_le_bytes());
    out.extend_from_slice(pcm);
    out
}

/// Split a PCM WAV buffer into chunks of at most `MAX_CHUNK_SECS` seconds.
/// Returns the original buffer as a single chunk when already short enough or non-standard WAV.
pub fn split_wav_chunks(wav_bytes: &[u8]) -> Vec<Vec<u8>> {
    if wav_bytes.len() < WAV_HEADER_BYTES || &wav_bytes[0..4] != b"RIFF" || &wav_bytes[8..12] != b"WAVE" {
        return vec![wav_bytes.to_vec()];
    }
    // Parse fmt + data chunks safely (handles extra metadata chunks if any).
    let mut pos = 12usize;
    let mut audio_format = 1u16;
    let mut channels = 1u16;
    let mut sample_rate = SR as u32;
    let mut bits_per_sample = 16u16;
    let mut data_range: Option<(usize, usize)> = None;
    while pos + 8 <= wav_bytes.len() {
        let id = &wav_bytes[pos..pos + 4];
        let size = u32::from_le_bytes(wav_bytes[pos + 4..pos + 8].try_into().unwrap()) as usize;
        let start = pos + 8;
        let end = start.saturating_add(size).min(wav_bytes.len());
        if id == b"fmt " && end - start >= 16 {
            audio_format = u16::from_le_bytes(wav_bytes[start..start + 2].try_into().unwrap());
            channels = u16::from_le_bytes(wav_bytes[start + 2..start + 4].try_into().unwrap());
            sample_rate = u32::from_le_bytes(wav_bytes[start + 4..start + 8].try_into().unwrap());
            bits_per_sample = u16::from_le_bytes(wav_bytes[start + 14..start + 16].try_into().unwrap());
        } else if id == b"data" {
            data_range = Some((start, end));
            break;
        }
        pos = start.saturating_add(size + (size % 2));
    }
    let Some((d_start, d_end)) = data_range else {
        return vec![wav_bytes.to_vec()];
    };
    if audio_format != 1 || channels == 0 || sample_rate == 0 || bits_per_sample == 0 {
        return vec![wav_bytes.to_vec()];
    }
    let frame_bytes = (usize::from(channels) * usize::from(bits_per_sample) / 8).max(1);
    let max_bytes = MAX_CHUNK_SECS * (sample_rate as usize) * frame_bytes;
    let pcm = &wav_bytes[d_start..d_end];
    if pcm.len() <= max_bytes {
        return vec![wav_bytes.to_vec()];
    }
    pcm.chunks(max_bytes)
        .filter(|c| !c.is_empty())
        .map(|c| encode_pcm_wav(c, sample_rate, channels, bits_per_sample))
        .collect()
}

/// Extract transcript text from an OpenAI-compatible DashScope ASR response JSON.
pub fn extract_transcript(v: &Value) -> Result<String, String> {
    let Some(content) = v.pointer("/choices/0/message/content") else {
        return Err("bad_response".into());
    };
    if let Some(s) = content.as_str() {
        return Ok(s.trim().to_string());
    }
    if let Some(arr) = content.as_array() {
        let joined: String = arr
            .iter()
            .filter_map(|p| p.get("text").and_then(Value::as_str))
            .collect();
        return Ok(joined.trim().to_string());
    }
    Err("bad_response".into())
}

/// Map an HTTP error status code from the Team Server ASR proxy to `AsrFailure` error codes.
fn status_to_code(status: u16, body: &str) -> &'static str {
    match status {
        401 | 402 => {
            let body = serde_json::from_str::<Value>(body).unwrap_or(Value::Null);
            if body["ok"].as_bool() != Some(false) {
                return "bad_response";
            }
            match (status, body["code"].as_str()) {
                (401, Some("unauthorized" | "auth_expired")) => "auth",
                (402, Some("quota_exceeded")) => "quota",
                _ => "bad_response", // The proxy forwards the provider's own errors as well.
            }
        }
        429 => "rate_limited",
        408 | 504 => "timeout",
        500..=599 => "network",
        _ => "bad_response",
    }
}

pub(super) fn token_error_code(err: &str) -> &'static str {
    let low = err.to_ascii_lowercase();
    if ["refresh failed", "request failed", "timed out", "dns", "connect"]
        .iter().any(|s| low.contains(s))
    {
        return "network";
    }
    if crate::team_auth::current_credentials().is_none()
        || low.contains("unauthorized") || low.contains("authentication required")
    {
        return "auth";
    }
    "server"
}

async fn post_chunk_once(
    wav_bytes: &[u8],
    language: Option<&str>,
    context: &str,
    take_id: Option<&str>,
    source_type: &str,
    privacy: &Context,
) -> Result<String, String> {
    let mut creds = team_auth::ensure_access_token().await.map_err(|e| {
        app_log::error("team-asr", &format!("token unavailable: {e}"));
        token_error_code(&e).to_string()
    })?;
    let audio = format!("data:audio/wav;base64,{}", BASE64.encode(wav_bytes));
    let mut asr_options = json!({ "enable_itn": true });
    if let Some(lang) = language.filter(|l| !l.is_empty() && *l != "auto") {
        asr_options["language"] = json!(lang);
    }

    let ctx_trimmed = context.trim();
    // Always include the system turn (matching transcribe.py DashScope._request and Bailian qwen3-asr-flash docs).
    let messages = vec![
        json!({ "role": "system", "content": [{ "type": "text", "text": ctx_trimmed }] }),
        json!({ "role": "user", "content": [{ "type": "input_audio", "input_audio": { "data": audio } }] }),
    ];

    let mut refreshed_401 = false;
    let mut retried_5xx = false;
    loop {
        let model = team_auth::current_credentials()
            .map(|(_, _, d, _)| d.asr)
            .filter(|m| !m.trim().is_empty())
            .unwrap_or_else(|| "qwen3-asr-flash".to_string());
        let payload = json!({
            "model": model.trim(),
            "stream": false,
            "messages": messages,
            "asr_options": asr_options,
        });
        let url = format!("{}/api/v1/proxy/asr/chat/completions", creds.0);
        let mut req = team_auth::http_client()
            .post(&url)
            .bearer_auth(&creds.1)
            .header("X-Blurt-Source-Type", source_type)
            .json(&payload);
        if let Some(tid) = take_id.filter(|t| !t.is_empty()) {
            req = req.header("X-Blurt-Take-Id", tid);
        }
        if !privacy.app.trim().is_empty() {
            req = req.header("X-Blurt-App-Name", crate::team_cloud::uri_encode(privacy.app.trim()));
        }
        if !privacy.app_bundle.trim().is_empty() {
            req = req.header("X-Blurt-App-Bundle", crate::team_cloud::uri_encode(privacy.app_bundle.trim()));
        }
        if let Some(eligible) = privacy.team_eligible {
            req = req.header("X-Blurt-Team-Eligible", if eligible { "true" } else { "false" });
        }
        if let Some(reason) = privacy.team_exclude_reason.as_deref().map(str::trim).filter(|s| !s.is_empty()) {
            req = req.header("X-Blurt-Team-Exclude-Reason", reason);
        }

        let resp = match req.send().await {
            Ok(r) => r,
            Err(e) => {
                app_log::error("team-asr", &format!("request error: {e}"));
                return Err(if e.is_timeout() { "timeout" } else { "network" }.into());
            }
        };
        let status = resp.status();
        let body = resp.text().await.unwrap_or_default();
        let code = status_to_code(status.as_u16(), &body);
        if code == "auth" && !refreshed_401 {
            refreshed_401 = true;
            creds = team_auth::ensure_access_token_with(true).await.map_err(|e| token_error_code(&e).to_string())?;
            continue;
        }
        if matches!(status.as_u16(), 502 | 503 | 504) && !retried_5xx {
            retried_5xx = true;
            tokio::time::sleep(Duration::from_millis(400)).await;
            continue;
        }
        if !status.is_success() {
            app_log::error(
                "team-asr",
                &format!("HTTP {} from {}: {}", status.as_u16(), url, body.chars().take(300).collect::<String>()),
            );
            return Err(code.into());
        }
        let parsed: Value = serde_json::from_str(&body).map_err(|e| {
            app_log::error("team-asr", &format!("invalid JSON response: {e}"));
            "bad_response".to_string()
        })?;
        return extract_transcript(&parsed);
    }
}

async fn post_chunk(
    wav_bytes: &[u8],
    language: Option<&str>,
    context: &str,
    take_id: Option<&str>,
    source_type: &str,
    privacy: &Context,
) -> Result<String, String> {
    let t0 = Instant::now();
    let mut text = post_chunk_once(wav_bytes, language, context, take_id, source_type, privacy).await?;
    let ctx_trimmed = context.trim();
    if !ctx_trimmed.is_empty() && text == ctx_trimmed {
        // Mirror transcribe.py: if the model echoed the system context verbatim, retry once without context
        // instead of discarding legitimate speech that happened to match a short app name or prompt.
        text = post_chunk_once(wav_bytes, language, "", take_id, source_type, privacy).await?;
    }
    if text.is_empty() {
        let pcm_ms = (wav_pcm_bytes(wav_bytes) as u64 * 1000) / (SR as u64 * 2);
        app_log::info(
            "team-asr",
            &format!(
                "empty transcript: take_id={} source={} pcm_ms={} wav_bytes={} elapsed_ms={}",
                take_id.unwrap_or("<none>"),
                source_type,
                pcm_ms,
                wav_bytes.len(),
                t0.elapsed().as_millis()
            ),
        );
    }
    Ok(text)
}

/// Transcribe `wav` synchronously via the Team Server ASR proxy, polling `give_up` so Esc cancels immediately.
pub fn transcribe(
    wav: &Path,
    purpose: Option<&str>,
    ctx: &Context,
    give_up: Option<&dyn Fn() -> bool>,
) -> Result<String, String> {
    if give_up.is_some_and(|g| g()) {
        return Err("cancelled".into());
    }
    let wav_bytes = std::fs::read(wav).map_err(|e| {
        app_log::error("team-asr", &format!("failed to read {}: {e}", wav.display()));
        "error".to_string()
    })?;
    if wav_pcm_bytes(&wav_bytes) < MIN_PCM_BYTES {
        return Ok(String::new());
    }
    let chunks = split_wav_chunks(&wav_bytes);
    let cfg = settings::read_config();
    let language = cfg
        .pointer("/asr/language")
        .or_else(|| cfg.pointer("/record/dictation/language"))
        .and_then(Value::as_str)
        .filter(|l| !l.is_empty() && *l != "auto")
        .map(String::from);
    let vocab_terms = active_vocab_terms();
    let context_str = build_context(ctx, &vocab_terms);
    let take_id = extract_take_id(wav, ctx.take_id.as_deref());
    let source_type = if purpose == Some("dictation") {
        "dictation"
    } else {
        "voice_memo"
    }
    .to_string();

    let total_chunks = chunks.len();
    let timeout = Duration::from_secs(60u64.saturating_mul(total_chunks.max(1) as u64).min(180));
    let (tx, rx) = std::sync::mpsc::channel::<Result<String, String>>();
    let privacy_ctx = ctx.clone();
    let handle = rt().spawn(async move {
        let mut texts = Vec::with_capacity(total_chunks);
        for (idx, chunk) in chunks.into_iter().enumerate() {
            let chunk_tid = take_id.as_ref().map(|tid| {
                if total_chunks > 1 {
                    format!("{tid}-p{idx}")
                } else {
                    tid.clone()
                }
            });
            match post_chunk(&chunk, language.as_deref(), &context_str, chunk_tid.as_deref(), &source_type, &privacy_ctx).await {
                Ok(t) => {
                    if !t.is_empty() {
                        texts.push(t);
                    }
                }
                Err(code) => {
                    let _ = tx.send(Err(code));
                    return;
                }
            }
        }
        let _ = tx.send(Ok(join_chunks(&texts)));
    });

    let deadline = Instant::now() + timeout;
    loop {
        if give_up.is_some_and(|g| g()) {
            handle.abort();
            return Err("cancelled".into());
        }
        let left = deadline.saturating_duration_since(Instant::now());
        if left.is_zero() {
            handle.abort();
            return Err("timeout".into());
        }
        match rx.recv_timeout(left.min(Duration::from_millis(150))) {
            Ok(res) => return res,
            Err(std::sync::mpsc::RecvTimeoutError::Timeout) => continue,
            Err(std::sync::mpsc::RecvTimeoutError::Disconnected) => return Err("error".into()),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn context_combines_non_empty_parts() {
        let ctx = Context {
            app: "Feishu".into(),
            before: "hello ".into(),
            hint: "Deploy note".into(),
            prior: "".into(),
            take_id: None,
            ..Default::default()
        };
        assert_eq!(
            build_context(&ctx, &["Yapper".into(), "DashScope".into()]),
            "Feishu\nDeploy note\nYapper, DashScope\nhello"
        );
    }

    #[test]
    fn join_chunks_respects_cjk_and_latin_spacing() {
        assert_eq!(join_chunks(&["你好".into(), "世界".into()]), "你好世界");
        assert_eq!(join_chunks(&["hello".into(), "world".into()]), "hello world");
        assert_eq!(join_chunks(&["用".into(), "Yapper".into(), "听写".into()]), "用 Yapper 听写");
    }

    #[test]
    fn short_wav_guard_and_take_id_prefixes() {
        let tiny = encode_pcm_wav(&[0u8; 1000], SR as u32, 1, 16);
        assert!(wav_pcm_bytes(&tiny) < MIN_PCM_BYTES);
        let normal = encode_pcm_wav(&[0u8; 4000], SR as u32, 1, 16);
        assert!(wav_pcm_bytes(&normal) >= MIN_PCM_BYTES);

        assert_eq!(extract_take_id(Path::new("/tmp/d-123.wav"), None).as_deref(), Some("d-123"));
        assert_eq!(extract_take_id(Path::new("/tmp/v-456.wav"), None).as_deref(), Some("v-456"));
        assert_eq!(extract_take_id(Path::new("/tmp/n-789.wav"), None).as_deref(), Some("n-789"));
        assert_eq!(extract_take_id(Path::new("/tmp/001.wav"), Some("v-999")).as_deref(), Some("v-999"));
        assert_eq!(extract_take_id(Path::new("/tmp/001.wav"), None), None);
    }

    #[test]
    fn extract_transcript_handles_string_and_parts() {
        let s = json!({"choices": [{"message": {"content": "  你好世界  "}}]});
        assert_eq!(extract_transcript(&s).unwrap(), "你好世界");
        let a = json!({"choices": [{"message": {"content": [{"type": "text", "text": "hello "}, {"type": "text", "text": "world"}]}}]});
        assert_eq!(extract_transcript(&a).unwrap(), "hello world");
        assert!(extract_transcript(&json!({"choices": []})).is_err());
    }

    #[test]
    fn split_wav_chunks_keeps_short_and_splits_long() {
        let short_pcm = vec![0u8; SR * 2 * 10]; // 10 s
        let short_wav = encode_pcm_wav(&short_pcm, SR as u32, 1, 16);
        let chunks = split_wav_chunks(&short_wav);
        assert_eq!(chunks.len(), 1);
        assert_eq!(chunks[0], short_wav);

        let long_pcm = vec![0u8; SR * 2 * 115]; // 115 s -> 50 + 50 + 15
        let long_wav = encode_pcm_wav(&long_pcm, SR as u32, 1, 16);
        let chunks = split_wav_chunks(&long_wav);
        assert_eq!(chunks.len(), 3);
        assert_eq!(chunks[0].len(), WAV_HEADER_BYTES + SR * 2 * 50);
        assert_eq!(chunks[1].len(), WAV_HEADER_BYTES + SR * 2 * 50);
        assert_eq!(chunks[2].len(), WAV_HEADER_BYTES + SR * 2 * 15);
    }

    #[test]
    fn maps_http_status_codes() {
        assert_eq!(status_to_code(401, r#"{"ok":false,"code":"auth_expired"}"#), "auth");
        assert_eq!(status_to_code(401, r#"{"ok":false,"code":"unauthorized"}"#), "auth");
        assert_eq!(status_to_code(401, r#"{"error":{"code":"invalid_api_key"}}"#), "bad_response");
        assert_eq!(status_to_code(403, r#"{"ok":false,"code":"model_not_allowed"}"#), "bad_response");
        assert_eq!(status_to_code(403, r#"{"ok":false,"code":"account_disabled"}"#), "bad_response");
        assert_eq!(status_to_code(402, r#"{"ok":false,"code":"quota_exceeded"}"#), "quota");
        assert_eq!(status_to_code(402, r#"{"error":{"code":"insufficient_balance"}}"#), "bad_response");
        assert_eq!(status_to_code(429, ""), "rate_limited");
        assert_eq!(status_to_code(504, ""), "timeout");
        assert_eq!(status_to_code(502, ""), "network");
        assert_eq!(status_to_code(400, ""), "bad_response");
    }
}
