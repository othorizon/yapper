//! Native Rust Team Cloud speech recognition (`POST {server_url}/api/v1/asr/transcribe`).
//!
//! When signed in to Yapper Team Cloud, dictation and voice notes call the Team Server's unified
//! ASR endpoint directly via `reqwest` with binary `multipart/form-data` instead of spawning
//! `uv run --script transcribe.py serve`:
//! - zero dependency on `uv`, Python, or `sherpa-onnx` wheels on fresh Windows installs;
//! - zero local model cold-start wait (never shows "正在加载语音模型");
//! - 4-way concurrent chunked uploads for live pre-upload and >50 s offline recordings;
//! - automatic 401 token refresh via `team_auth::ensure_access_token_with(true)`.

use std::path::Path;
use std::sync::{Arc, OnceLock};
use std::time::{Duration, Instant};

use rand::RngCore;
use serde_json::Value;

use super::cloud_chunker;
use crate::{app_log, settings, team_auth};

/// Maximum duration (seconds) sent as a single `stage="final"` request.
const SINGLE_MAX_SECS: usize = 50;
/// Fallback hard byte-split chunk duration (seconds) for non-16kHz / non-PCM16 WAVs > 50 s.
const FALLBACK_CHUNK_SECS: usize = 45;
/// Maximum concurrent chunk uploads per runtime / offline transcription.
const MAX_CONCURRENT_CHUNKS: usize = 4;
/// Maximum length (chars) of `context_prior` sent to the server.
const MAX_PRIOR_CHARS: usize = 80;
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

/// Shared concurrency gate (4 permits) for live streaming pre-upload chunks.
fn chunk_semaphore() -> &'static tokio::sync::Semaphore {
    static SEM: OnceLock<tokio::sync::Semaphore> = OnceLock::new();
    SEM.get_or_init(|| tokio::sync::Semaphore::new(MAX_CONCURRENT_CHUNKS))
}

/// Optional field/app context forwarded alongside audio to `/api/v1/asr/transcribe`.
#[derive(Clone, Debug, Default)]
pub struct Context {
    pub before: String,
    pub hint: String,
    pub app: String,
    pub app_bundle: String,
    pub prior: String,
    pub take_id: Option<String>,
    /// The take's project on the server (the current project when it started; None = Unassigned).
    pub project_id: Option<String>,
}

/// Result of `transcribe_with_meta` / `transcribe_preview_with_meta`, including chunk count and ASR model.
#[derive(Clone, Debug, PartialEq)]
pub struct TranscribeResult {
    pub text: String,
    pub chunked: bool,
    pub chunks: usize,
    pub model: Option<String>,
    /// Spans (`[start_s, end_s]`) dropped by "Only my voice" before ASR.
    pub voice_dropped: Vec<[f64; 2]>,
}

pub(super) fn configured_model() -> Option<String> {
    team_auth::current_credentials()
        .map(|(_, _, d, _)| d.asr)
        .map(|m| m.trim().to_string())
        .filter(|m| !m.is_empty())
}

/// Read the configured ASR language (`None` when unset, empty, or `"auto"`).
pub fn configured_language() -> Option<String> {
    let cfg = settings::read_config();
    cfg.pointer("/asr/language")
        .or_else(|| cfg.pointer("/record/dictation/language"))
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|l| !l.is_empty() && *l != "auto")
        .map(String::from)
}

/// Return the trimmed tail of `s`, clamped to at most `max_chars` Unicode scalar values.
pub fn tail_chars(s: &str, max_chars: usize) -> String {
    let t = s.trim();
    let count = t.chars().count();
    if count <= max_chars {
        t.to_string()
    } else {
        t.chars().skip(count - max_chars).collect()
    }
}

/// Build the system context string (app name, hint, prior text, field text) — kept for callers/tests.
pub fn build_context(ctx: &Context) -> String {
    let mut parts: Vec<String> = Vec::new();
    let app = ctx.app.trim();
    if !app.is_empty() {
        parts.push(app.to_string());
    }
    let hint = ctx.hint.trim();
    if !hint.is_empty() {
        parts.push(hint.to_string());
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
        pos = start.saturating_add(size.saturating_add(size % 2));
    }
    wav_bytes.len().saturating_sub(WAV_HEADER_BYTES)
}

pub fn extract_take_id(wav: &Path, override_id: Option<&str>) -> Option<String> {
    if let Some(tid) = override_id
        .map(str::trim)
        .filter(|s| s.starts_with("d-") || s.starts_with("v-") || s.starts_with("n-"))
    {
        return Some(tid.to_string());
    }
    wav.file_stem()
        .and_then(|s| s.to_str())
        .map(str::trim)
        .filter(|s| s.starts_with("d-") || s.starts_with("v-") || s.starts_with("n-"))
        .map(String::from)
}

/// Wrap raw PCM bytes into a complete RIFF/WAVE buffer.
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

/// Encode 16 kHz mono `f32` samples (−1…1) into a complete 16-bit s16le RIFF/WAVE buffer.
pub fn encode_f32_wav(samples: &[f32]) -> Vec<u8> {
    let mut pcm = Vec::with_capacity(samples.len() * 2);
    for &s in samples {
        let v = (s.clamp(-1.0, 1.0) * 32767.0) as i16;
        pcm.extend_from_slice(&v.to_le_bytes());
    }
    encode_pcm_wav(&pcm, SR as u32, 1, 16)
}

/// Decode a 16-bit mono PCM WAV buffer into normalized `f32` samples (−1…1) and its sample rate.
/// Returns `None` if the buffer is not a valid 16-bit mono PCM WAV.
pub fn decode_pcm16_wav_f32(wav_bytes: &[u8]) -> Option<(Vec<f32>, u32)> {
    if wav_bytes.len() < WAV_HEADER_BYTES || &wav_bytes[0..4] != b"RIFF" || &wav_bytes[8..12] != b"WAVE" {
        return None;
    }
    let mut pos = 12usize;
    let mut fmt_seen = false;
    let mut audio_format = 0u16;
    let mut channels = 0u16;
    let mut sample_rate = 0u32;
    let mut bits_per_sample = 0u16;
    let mut data_range: Option<(usize, usize)> = None;
    while pos + 8 <= wav_bytes.len() {
        let id = &wav_bytes[pos..pos + 4];
        let size = u32::from_le_bytes(wav_bytes[pos + 4..pos + 8].try_into().ok()?) as usize;
        let start = pos + 8;
        let end = start.saturating_add(size).min(wav_bytes.len());
        if id == b"fmt " && end - start >= 16 {
            fmt_seen = true;
            audio_format = u16::from_le_bytes(wav_bytes[start..start + 2].try_into().ok()?);
            channels = u16::from_le_bytes(wav_bytes[start + 2..start + 4].try_into().ok()?);
            sample_rate = u32::from_le_bytes(wav_bytes[start + 4..start + 8].try_into().ok()?);
            bits_per_sample = u16::from_le_bytes(wav_bytes[start + 14..start + 16].try_into().ok()?);
        } else if id == b"data" {
            data_range = Some((start, end));
            break;
        }
        pos = start.saturating_add(size.saturating_add(size % 2));
    }
    if !fmt_seen || audio_format != 1 || channels != 1 || bits_per_sample != 16 || sample_rate == 0 {
        return None;
    }
    let (d_start, d_end) = data_range?;
    let pcm = &wav_bytes[d_start..d_end];
    let mut samples = Vec::with_capacity(pcm.len() / 2);
    for &b in pcm.as_chunks::<2>().0 {
        samples.push(i16::from_le_bytes(b) as f32 / 32768.0);
    }
    Some((samples, sample_rate))
}

/// Fallback byte-level WAV splitter for non-16kHz / non-PCM16 WAVs:
/// keeps audio ≤ 50 s as a single chunk; splits longer audio into 45 s PCM chunks.
pub fn split_wav_chunks(wav_bytes: &[u8]) -> Vec<Vec<u8>> {
    if wav_bytes.len() < WAV_HEADER_BYTES || &wav_bytes[0..4] != b"RIFF" || &wav_bytes[8..12] != b"WAVE" {
        return vec![wav_bytes.to_vec()];
    }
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
        pos = start.saturating_add(size.saturating_add(size % 2));
    }
    let Some((d_start, d_end)) = data_range else {
        return vec![wav_bytes.to_vec()];
    };
    if audio_format != 1 || channels == 0 || sample_rate == 0 || bits_per_sample == 0 {
        return vec![wav_bytes.to_vec()];
    }
    let frame_bytes = (usize::from(channels) * usize::from(bits_per_sample) / 8).max(1);
    let single_limit_bytes = SINGLE_MAX_SECS * (sample_rate as usize) * frame_bytes;
    let pcm = &wav_bytes[d_start..d_end];
    if pcm.len() <= single_limit_bytes {
        return vec![wav_bytes.to_vec()];
    }
    let chunk_bytes = FALLBACK_CHUNK_SECS * (sample_rate as usize) * frame_bytes;
    pcm.chunks(chunk_bytes)
        .filter(|c| !c.is_empty())
        .map(|c| encode_pcm_wav(c, sample_rate, channels, bits_per_sample))
        .collect()
}

/// Extract transcript text and optional model from Team Server's `/api/v1/asr/transcribe` 200 OK JSON response:
/// `{"ok": true, "text": "...", "model": "...", "duration_ms": ..., ...}`.
pub fn extract_transcript_with_model(v: &Value) -> Result<(String, Option<String>), String> {
    if v["ok"].as_bool() != Some(true) {
        return Err("bad_response".into());
    }
    let Some(s) = v["text"].as_str() else {
        return Err("bad_response".into());
    };
    let model = v["model"]
        .as_str()
        .map(str::trim)
        .filter(|m| !m.is_empty())
        .map(String::from);
    Ok((s.trim().to_string(), model))
}

/// Extract transcript text from the Team Server's `/api/v1/asr/transcribe` 200 OK JSON response:
/// `{"ok": true, "text": "...", "model": "...", "duration_ms": ..., ...}`.
pub fn extract_transcript(v: &Value) -> Result<String, String> {
    extract_transcript_with_model(v).map(|(text, _)| text)
}

/// Map an HTTP error status code from the Team Server unified ASR endpoint to `AsrFailure` error codes.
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
                _ => "bad_response",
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
        .iter()
        .any(|s| low.contains(s))
    {
        return "network";
    }
    if crate::team_auth::current_credentials().is_none()
        || low.contains("unauthorized")
        || low.contains("authentication required")
    {
        return "auth";
    }
    "server"
}

fn make_boundary() -> String {
    let mut bytes = [0u8; 16];
    rand::rng().fill_bytes(&mut bytes);
    let mut hex = String::with_capacity(32);
    for b in bytes {
        use std::fmt::Write;
        let _ = write!(&mut hex, "{b:02x}");
    }
    format!("----YapperAsrBoundary{hex}")
}

/// Pure-Rust RFC 2046 `multipart/form-data` encoder for `POST /api/v1/asr/transcribe`.
/// Team Server owns ASR model selection, so no `model` field is encoded.
pub fn encode_multipart(
    boundary: &str,
    wav_bytes: &[u8],
    language: Option<&str>,
    stage: &str,
    source_type: &str,
    ctx: &Context,
) -> Vec<u8> {
    let mut out = Vec::with_capacity(wav_bytes.len() + 1024);

    // 1. Binary audio file part
    out.extend_from_slice(b"--");
    out.extend_from_slice(boundary.as_bytes());
    out.extend_from_slice(
        b"\r\nContent-Disposition: form-data; name=\"audio\"; filename=\"audio.wav\"\r\nContent-Type: audio/wav\r\n\r\n",
    );
    out.extend_from_slice(wav_bytes);
    out.extend_from_slice(b"\r\n");

    let mut push_field = |name: &str, value: &str| {
        out.extend_from_slice(b"--");
        out.extend_from_slice(boundary.as_bytes());
        out.extend_from_slice(b"\r\nContent-Disposition: form-data; name=\"");
        out.extend_from_slice(name.as_bytes());
        out.extend_from_slice(b"\"\r\n\r\n");
        out.extend_from_slice(value.as_bytes());
        out.extend_from_slice(b"\r\n");
    };

    if let Some(l) = language.map(str::trim).filter(|l| !l.is_empty() && *l != "auto") {
        push_field("language", l);
    }
    push_field("stage", stage);
    if let Some(tid) = ctx.take_id.as_deref().map(str::trim).filter(|t| !t.is_empty()) {
        push_field("take_id", tid);
    }
    push_field("source_type", source_type);
    if !ctx.app.trim().is_empty() {
        push_field("app_name", ctx.app.trim());
    }
    if !ctx.app_bundle.trim().is_empty() {
        push_field("app_bundle", ctx.app_bundle.trim());
    }
    if let Some(pid) = ctx.project_id.as_deref().map(str::trim).filter(|p| !p.is_empty()) {
        push_field("project_id", pid);
    }
    if !ctx.before.trim().is_empty() {
        push_field("context_before", ctx.before.trim());
    }
    let prior = tail_chars(&ctx.prior, MAX_PRIOR_CHARS);
    if !prior.is_empty() {
        push_field("context_prior", &prior);
    }
    if !ctx.hint.trim().is_empty() {
        push_field("context_hint", ctx.hint.trim());
    }
    push_field("use_cloud_vocab", "true");

    // Closing boundary
    out.extend_from_slice(b"--");
    out.extend_from_slice(boundary.as_bytes());
    out.extend_from_slice(b"--\r\n");
    out
}

async fn ensure_legacy_words_imported() {
    if super::commands::legacy_words_pending() {
        if let Err(err) = super::commands::word_document().await {
            app_log::error("vocab", &err);
            // Recognition can still use the member's existing cloud words. Retry the import next time.
        }
    }
}

async fn post_chunk(
    wav_bytes: &[u8],
    language: Option<&str>,
    ctx: &Context,
    stage: &str,
    source_type: &str,
) -> Result<(String, Option<String>), String> {
    let t0 = Instant::now();
    let mut creds = team_auth::ensure_access_token().await.map_err(|e| {
        app_log::error("team-asr", &format!("token unavailable: {e}"));
        token_error_code(&e).to_string()
    })?;

    let mut refreshed_401 = false;
    let mut retried_5xx = false;
    loop {
        let boundary = make_boundary();
        let body = encode_multipart(
            &boundary,
            wav_bytes,
            language,
            stage,
            source_type,
            ctx,
        );
        let url = format!("{}/api/v1/asr/transcribe", creds.0);
        let req = team_auth::http_client()
            .post(&url)
            .bearer_auth(&creds.1)
            .header(
                reqwest::header::CONTENT_TYPE,
                format!("multipart/form-data; boundary={boundary}"),
            )
            .body(body);

        let resp = match req.send().await {
            Ok(r) => r,
            Err(e) => {
                if !retried_5xx && stage == "chunk" {
                    retried_5xx = true;
                    tokio::time::sleep(Duration::from_millis(400)).await;
                    continue;
                }
                app_log::error("team-asr", &format!("request error: {e}"));
                return Err(if e.is_timeout() { "timeout" } else { "network" }.into());
            }
        };
        let status = resp.status();
        let resp_body = resp.text().await.unwrap_or_default();
        let code = status_to_code(status.as_u16(), &resp_body);
        if code == "auth" && !refreshed_401 {
            refreshed_401 = true;
            creds = team_auth::ensure_access_token_with(true)
                .await
                .map_err(|e| token_error_code(&e).to_string())?;
            continue;
        }
        let provider_err = status.as_u16() == 503
            && serde_json::from_str::<Value>(&resp_body)
                .ok()
                .and_then(|v| v["code"].as_str().map(|s| s == "provider_error"))
                .unwrap_or(false);
        if matches!(status.as_u16(), 502..=504) && !provider_err && !retried_5xx {
            retried_5xx = true;
            tokio::time::sleep(Duration::from_millis(400)).await;
            continue;
        }
        if !status.is_success() {
            app_log::error(
                "team-asr",
                &format!(
                    "HTTP {} from {}: {}",
                    status.as_u16(),
                    url,
                    resp_body.chars().take(300).collect::<String>()
                ),
            );
            return Err(code.into());
        }
        let parsed: Value = serde_json::from_str(&resp_body).map_err(|e| {
            app_log::error("team-asr", &format!("invalid JSON response: {e}"));
            "bad_response".to_string()
        })?;
        let (text, resp_model) = extract_transcript_with_model(&parsed)?;
        if text.is_empty() {
            let pcm_ms = (wav_pcm_bytes(wav_bytes) as u64 * 1000) / (SR as u64 * 2);
            app_log::info(
                "team-asr",
                &format!(
                    "empty transcript: take_id={} source={} stage={} pcm_ms={} wav_bytes={} elapsed_ms={} echo={} context_dump={}",
                    ctx.take_id.as_deref().unwrap_or("<none>"),
                    source_type,
                    stage,
                    pcm_ms,
                    wav_bytes.len(),
                    t0.elapsed().as_millis(),
                    parsed["echo"].as_bool().unwrap_or(false),
                    parsed["context_dump"].as_bool().unwrap_or(false),
                ),
            );
        }
        return Ok((text, resp_model.or_else(configured_model)));
    }
}

/// Spawn a live pre-upload chunk onto the shared Tokio runtime (up to 4 concurrent via semaphore).
/// Returns an `AbortHandle` so `Esc` cancel or `TakeDeadline` timeout aborts the HTTP request immediately.
pub fn spawn_chunk(
    wav_bytes: Vec<u8>,
    language: Option<String>,
    ctx: Context,
    stage: &'static str,
    source_type: &'static str,
    on_done: impl FnOnce(Result<String, String>, u64) + Send + 'static,
) -> tokio::task::AbortHandle {
    spawn_chunk_meta(wav_bytes, language, ctx, stage, source_type, move |res, ms| {
        on_done(res.map(|(text, _)| text), ms);
    })
}

pub fn spawn_chunk_meta(
    wav_bytes: Vec<u8>,
    language: Option<String>,
    ctx: Context,
    stage: &'static str,
    source_type: &'static str,
    on_done: impl FnOnce(Result<(String, Option<String>), String>, u64) + Send + 'static,
) -> tokio::task::AbortHandle {
    rt().spawn(async move {
        let Ok(_permit) = chunk_semaphore().acquire().await else {
            on_done(Err("error".into()), 0);
            return;
        };
        let t0 = Instant::now();
        ensure_legacy_words_imported().await;
        let res = post_chunk(&wav_bytes, language.as_deref(), &ctx, stage, source_type).await;
        on_done(res, t0.elapsed().as_millis() as u64);
    })
    .abort_handle()
}

struct CancelOnDrop(Arc<std::sync::atomic::AtomicBool>);

impl Drop for CancelOnDrop {
    fn drop(&mut self) {
        self.0.store(true, std::sync::atomic::Ordering::Relaxed);
    }
}

/// Spawn a live pre-upload chunk gated by the Python voiceprint server (`vp_gate`) before uploading.
/// Aborting the returned handle cancels both the blocking voiceprint check and the HTTP upload.
#[allow(clippy::too_many_arguments)]
pub fn spawn_chunk_gated(
    samples: Vec<f32>,
    runner: crate::scripts::Runner,
    language: Option<String>,
    ctx: Context,
    stage: &'static str,
    source_type: &'static str,
    on_done: impl FnOnce(Result<String, String>, u64, Vec<[f64; 2]>) + Send + 'static,
) -> tokio::task::AbortHandle {
    rt().spawn(async move {
        let t0 = Instant::now();
        let cancelled = Arc::new(std::sync::atomic::AtomicBool::new(false));
        let _cancel_guard = CancelOnDrop(cancelled.clone());
        let cancel_flag = cancelled.clone();
        let gated = tokio::task::spawn_blocking(move || {
            let give_up = || cancel_flag.load(std::sync::atomic::Ordering::Relaxed);
            match super::voiceprint::gate_samples(&runner, &samples, Some(&give_up)) {
                super::voiceprint::GateVerdict::DropAll { spans } => (None, spans),
                super::voiceprint::GateVerdict::Mask { spans } => {
                    let masked = super::voiceprint::mask_samples(&samples, &spans, SR);
                    (Some(encode_f32_wav(&masked)), spans)
                }
                super::voiceprint::GateVerdict::Pass => (Some(encode_f32_wav(&samples)), vec![]),
            }
        })
        .await;
        if cancelled.load(std::sync::atomic::Ordering::Relaxed) {
            return;
        }
        let (wav_bytes, spans) = match gated {
            Ok((Some(bytes), spans)) => (bytes, spans),
            Ok((None, spans)) => {
                on_done(Ok(String::new()), t0.elapsed().as_millis() as u64, spans);
                return;
            }
            Err(_) => {
                on_done(Err("error".into()), t0.elapsed().as_millis() as u64, vec![]);
                return;
            }
        };
        let Ok(_permit) = chunk_semaphore().acquire().await else {
            on_done(Err("error".into()), 0, spans);
            return;
        };
        ensure_legacy_words_imported().await;
        let res = post_chunk(&wav_bytes, language.as_deref(), &ctx, stage, source_type)
            .await
            .map(|(text, _)| text);
        on_done(res, t0.elapsed().as_millis() as u64, spans);
    })
    .abort_handle()
}

enum OfflinePlan {
    Single(Vec<u8>),
    PauseSplit {
        chunks: Vec<Vec<u8>>,
        hard_starts: Vec<bool>,
        pauses: Vec<Option<f64>>,
    },
    FallbackSplit(Vec<Vec<u8>>),
}

fn plan_offline_wav(wav_bytes: &[u8]) -> OfflinePlan {
    if let Some((samples, sr)) = decode_pcm16_wav_f32(wav_bytes) {
        if sr == SR as u32 {
            let (specs, pauses) = cloud_chunker::split_offline_samples(&samples, sr as f64);
            if specs.len() <= 1 {
                return OfflinePlan::Single(wav_bytes.to_vec());
            }
            let chunks = specs
                .iter()
                .map(|s| encode_f32_wav(&samples[s.start..s.end]))
                .collect();
            let hard_starts = specs.iter().map(|s| s.hard_start).collect();
            return OfflinePlan::PauseSplit {
                chunks,
                hard_starts,
                pauses,
            };
        }
    }
    let chunks = split_wav_chunks(wav_bytes);
    if chunks.len() <= 1 {
        OfflinePlan::Single(wav_bytes.to_vec())
    } else {
        OfflinePlan::FallbackSplit(chunks)
    }
}

/// Transcribe `wav` synchronously via `POST /api/v1/asr/transcribe`, returning transcript text,
/// chunk metadata, and resolved ASR model.
/// Polls `give_up` so Esc cancels immediately and aborts all in-flight HTTP chunk requests.
pub fn transcribe_with_meta(
    wav: &Path,
    purpose: Option<&str>,
    ctx: &Context,
    give_up: Option<&dyn Fn() -> bool>,
) -> Result<TranscribeResult, String> {
    transcribe_with_options(wav, purpose, ctx, give_up, None)
}

/// Transcribe `wav` in preview mode (`stage="preview"` for both single-chunk and multi-chunk requests)
/// so Team Server never archives preview runs.
pub fn transcribe_preview_with_meta(
    wav: &Path,
    purpose: Option<&str>,
    ctx: &Context,
    give_up: Option<&dyn Fn() -> bool>,
) -> Result<TranscribeResult, String> {
    transcribe_with_options(wav, purpose, ctx, give_up, Some("preview"))
}

/// Transcribe pre-loaded WAV bytes (e.g. voiceprint-masked audio) without touching the original WAV on disk.
pub fn transcribe_wav_bytes_with_meta(
    wav: &Path,
    wav_bytes: Vec<u8>,
    purpose: Option<&str>,
    ctx: &Context,
    give_up: Option<&dyn Fn() -> bool>,
    stage_override: Option<&str>,
) -> Result<TranscribeResult, String> {
    transcribe_bytes_with_options(wav, wav_bytes, purpose, ctx, give_up, stage_override)
}

fn transcribe_with_options(
    wav: &Path,
    purpose: Option<&str>,
    ctx: &Context,
    give_up: Option<&dyn Fn() -> bool>,
    stage_override: Option<&str>,
) -> Result<TranscribeResult, String> {
    if give_up.is_some_and(|g| g()) {
        return Err("cancelled".into());
    }
    let wav_bytes = std::fs::read(wav).map_err(|e| {
        app_log::error("team-asr", &format!("failed to read {}: {e}", wav.display()));
        "error".to_string()
    })?;
    transcribe_bytes_with_options(wav, wav_bytes, purpose, ctx, give_up, stage_override)
}

fn transcribe_bytes_with_options(
    wav: &Path,
    wav_bytes: Vec<u8>,
    purpose: Option<&str>,
    ctx: &Context,
    give_up: Option<&dyn Fn() -> bool>,
    stage_override: Option<&str>,
) -> Result<TranscribeResult, String> {
    if give_up.is_some_and(|g| g()) {
        return Err("cancelled".into());
    }
    if wav_pcm_bytes(&wav_bytes) < MIN_PCM_BYTES {
        return Ok(TranscribeResult {
            text: String::new(),
            chunked: false,
            chunks: 0,
            model: configured_model(),
            voice_dropped: vec![],
        });
    }

    let plan = plan_offline_wav(&wav_bytes);
    let total_chunks = match &plan {
        OfflinePlan::Single(_) => 1,
        OfflinePlan::PauseSplit { chunks, .. } => chunks.len(),
        OfflinePlan::FallbackSplit(chunks) => chunks.len(),
    };
    let language = configured_language();
    let take_id = extract_take_id(wav, ctx.take_id.as_deref());
    let source_type = if purpose == Some("dictation") {
        "dictation"
    } else {
        "voice_memo"
    }
    .to_string();
    let is_preview = stage_override == Some("preview");
    let stage_override_owned = stage_override.map(String::from);

    let timeout = Duration::from_secs(60u64.saturating_mul(total_chunks.max(1) as u64).min(180));
    let (tx, rx) = std::sync::mpsc::channel::<Result<TranscribeResult, String>>();
    let archive_wav_bytes = if !is_preview && total_chunks > 1 && source_type != "dictation" {
        wav_bytes.clone()
    } else {
        Vec::new()
    };
    let archive_take_id = take_id.clone();
    let archive_source_type = source_type.clone();
    let archive_ctx = ctx.clone();
    let base_ctx = ctx.clone();

    let handle = rt().spawn(async move {
        ensure_legacy_words_imported().await;
        match plan {
            OfflinePlan::Single(single_wav) => {
                let mut req_ctx = base_ctx;
                req_ctx.take_id = take_id;
                let stage = stage_override_owned.as_deref().unwrap_or("final");
                let res = post_chunk(&single_wav, language.as_deref(), &req_ctx, stage, &source_type)
                    .await
                    .map(|(text, model)| TranscribeResult {
                        text,
                        chunked: false,
                        chunks: 1,
                        model,
                        voice_dropped: vec![],
                    });
                let _ = tx.send(res);
            }
            OfflinePlan::PauseSplit {
                chunks,
                hard_starts,
                pauses,
            } => {
                let chunk_stage = stage_override_owned.unwrap_or_else(|| "chunk".to_string());
                let res = run_concurrent_chunks(chunks, language, base_ctx, take_id, source_type, chunk_stage)
                    .await
                    .map(|(texts, model)| TranscribeResult {
                        text: cloud_chunker::stitch_chunks(&texts, &hard_starts, &pauses),
                        chunked: true,
                        chunks: total_chunks,
                        model,
                        voice_dropped: vec![],
                    });
                let _ = tx.send(res);
            }
            OfflinePlan::FallbackSplit(chunks) => {
                let chunk_stage = stage_override_owned.unwrap_or_else(|| "chunk".to_string());
                let res = run_concurrent_chunks(chunks, language, base_ctx, take_id, source_type, chunk_stage)
                    .await
                    .map(|(texts, model)| TranscribeResult {
                        text: join_chunks(&texts),
                        chunked: true,
                        chunks: total_chunks,
                        model,
                        voice_dropped: vec![],
                    });
                let _ = tx.send(res);
            }
        }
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
            Ok(res) => {
                if let Ok(ref out) = res {
                    if !is_preview && out.chunked && archive_source_type == "recording" && !out.text.trim().is_empty() {
                        spawn_non_dictation_archive(
                            archive_wav_bytes,
                            archive_take_id,
                            archive_source_type,
                            out.text.clone(),
                            archive_ctx,
                        );
                    }
                }
                return res;
            }
            Err(std::sync::mpsc::RecvTimeoutError::Timeout) => continue,
            Err(std::sync::mpsc::RecvTimeoutError::Disconnected) => return Err("error".into()),
        }
    }
}

/// Archive a multi-chunk `recording` directly to OSS and finalize its `voice_assets` row in the background when
/// chunks used `stage="chunk"`. (`dictation` and `voice_memo` own their own single full-WAV upload + finalize.)
fn spawn_non_dictation_archive(
    wav_bytes: Vec<u8>,
    take_id: Option<String>,
    source_type: String,
    raw_text: String,
    ctx: Context,
) {
    static ARCHIVE_SEQ: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(1);
    let tid = take_id.unwrap_or_else(|| {
        let ts = chrono::Utc::now().format("%Y%m%d-%H%M%S");
        let n = ARCHIVE_SEQ.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        format!("v-{ts}-{:04x}", n & 0xffff)
    });
    let duration_ms = (wav_pcm_bytes(&wav_bytes) as u64 * 1000) / (SR as u64 * 2);
    let asr_model = team_auth::current_credentials()
        .map(|(_, _, d, _)| super::cloud::team_model_for("asr", &d))
        .unwrap_or_else(|| "qwen3-asr-flash".to_string());
    rt().spawn(async move {
        let tmp = std::env::temp_dir().join(format!(
            "yapper-asr-archive-{tid}-{}.wav",
            ARCHIVE_SEQ.fetch_add(1, std::sync::atomic::Ordering::Relaxed)
        ));
        let mut audio_file_id: Option<String> = None;
        if std::fs::write(&tmp, &wav_bytes).is_ok() {
            match crate::team_cloud::upload_file_direct(&tmp, "asr_audio").await {
                Ok(up) => audio_file_id = Some(up.file_id),
                Err(e) => app_log::error("team-asr", &format!("non-dictation archive upload failed for {tid}: {e}")),
            }
            let _ = std::fs::remove_file(&tmp);
        }
        let mut payload = serde_json::json!({
            "take_id": tid,
            "source_type": source_type,
            "raw_text": raw_text,
            "duration_ms": duration_ms,
            "asr_model": asr_model,
            "app_name": ctx.app.trim(),
            "app_bundle": ctx.app_bundle.trim(),
            "timestamp": chrono::Utc::now().to_rfc3339_opts(chrono::SecondsFormat::Secs, true),
        });
        if let Some(fid) = audio_file_id {
            payload["audio_file_id"] = serde_json::json!(fid);
        }
        if let Some(pid) = ctx.project_id.as_deref().map(str::trim).filter(|p| !p.is_empty()) {
            payload["project_id"] = serde_json::json!(pid);
        }
        if let Err(e) = crate::team_cloud::finalize_voice_asset(payload).await {
            app_log::error("team-asr", &format!("non-dictation finalize failed for {tid}: {e}"));
        }
    });
}

/// Dispatch offline chunks concurrently (up to `MAX_CONCURRENT_CHUNKS` = 4 via semaphore) and
/// return their transcripts in strict chunk index order.
/// Uses `JoinSet` so cancelling the parent task or encountering an error aborts remaining requests.
async fn run_concurrent_chunks(
    chunks: Vec<Vec<u8>>,
    language: Option<String>,
    base_ctx: Context,
    take_id: Option<String>,
    source_type: String,
    stage: String,
) -> Result<(Vec<String>, Option<String>), String> {
    let total = chunks.len();
    let sem = Arc::new(tokio::sync::Semaphore::new(MAX_CONCURRENT_CHUNKS));
    let mut set = tokio::task::JoinSet::new();

    for (idx, chunk_wav) in chunks.into_iter().enumerate() {
        let sem = sem.clone();
        let lang = language.clone();
        let src = source_type.clone();
        let st = stage.clone();
        let mut chunk_ctx = base_ctx.clone();
        // Always send the real take_id (never append -p0/-p1).
        chunk_ctx.take_id = take_id.clone();
        // Only chunk 0 sends field context_before; chunk 1..N must leave it empty.
        if idx > 0 {
            chunk_ctx.before.clear();
        }
        set.spawn(async move {
            let _permit = sem.acquire_owned().await.map_err(|_| "error".to_string())?;
            let (text, model) = post_chunk(&chunk_wav, lang.as_deref(), &chunk_ctx, &st, &src).await?;
            Ok::<(usize, String, Option<String>), String>((idx, text, model))
        });
    }

    let mut texts = vec![String::new(); total];
    let mut models: Vec<Option<String>> = vec![None; total];
    while let Some(joined) = set.join_next().await {
        match joined {
            Ok(Ok((idx, text, model))) => {
                texts[idx] = text;
                models[idx] = model;
            }
            Ok(Err(code)) => return Err(code),
            Err(_) => return Err("error".into()),
        }
    }
    let resolved_model = models.into_iter().flatten().next().or_else(configured_model);
    Ok((texts, resolved_model))
}

/// Thin wrapper around `transcribe_with_meta` for callers that only need the transcript text
/// (`voice.rs`, `snap_voice.rs`, `capture.rs`).
pub fn transcribe(
    wav: &Path,
    purpose: Option<&str>,
    ctx: &Context,
    give_up: Option<&dyn Fn() -> bool>,
) -> Result<String, String> {
    transcribe_with_meta(wav, purpose, ctx, give_up).map(|r| r.text)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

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
        assert_eq!(build_context(&ctx), "Feishu\nDeploy note\nhello");
    }

    #[test]
    fn join_chunks_respects_cjk_and_latin_spacing() {
        assert_eq!(join_chunks(&["你好".into(), "世界".into()]), "你好世界");
        assert_eq!(join_chunks(&["hello".into(), "world".into()]), "hello world");
        assert_eq!(
            join_chunks(&["用".into(), "Yapper".into(), "听写".into()]),
            "用 Yapper 听写"
        );
    }

    #[test]
    fn short_wav_guard_and_take_id_prefixes() {
        let tiny = encode_pcm_wav(&[0u8; 1000], SR as u32, 1, 16);
        assert!(wav_pcm_bytes(&tiny) < MIN_PCM_BYTES);
        let normal = encode_pcm_wav(&[0u8; 4000], SR as u32, 1, 16);
        assert!(wav_pcm_bytes(&normal) >= MIN_PCM_BYTES);

        assert_eq!(
            extract_take_id(Path::new("/tmp/d-123.wav"), None).as_deref(),
            Some("d-123")
        );
        assert_eq!(
            extract_take_id(Path::new("/tmp/v-456.wav"), None).as_deref(),
            Some("v-456")
        );
        assert_eq!(
            extract_take_id(Path::new("/tmp/n-789.wav"), None).as_deref(),
            Some("n-789")
        );
        assert_eq!(
            extract_take_id(Path::new("/tmp/001.wav"), Some("v-999")).as_deref(),
            Some("v-999")
        );
        assert_eq!(extract_take_id(Path::new("/tmp/001.wav"), None), None);
    }

    #[test]
    fn f32_wav_round_trip_preserves_samples_and_rate() {
        let orig: Vec<f32> = (0..1600).map(|i| ((i as f32 / 160.0).sin()) * 0.5).collect();
        let wav = encode_f32_wav(&orig);
        let (decoded, sr) = decode_pcm16_wav_f32(&wav).expect("decode valid 16kHz mono PCM16");
        assert_eq!(sr, SR as u32);
        assert_eq!(decoded.len(), orig.len());
        for (a, b) in orig.iter().zip(decoded.iter()) {
            assert!((a - b).abs() < 1e-3, "sample drift: {a} vs {b}");
        }
        // Stereo WAV is rejected by mono f32 decoder (triggers byte-split fallback)
        let stereo = encode_pcm_wav(&[0u8; 640], SR as u32, 2, 16);
        assert!(decode_pcm16_wav_f32(&stereo).is_none());
    }

    #[test]
    fn multipart_encoding_follows_server_contract() {
        let wav = encode_f32_wav(&[0.0, 0.25, -0.25]);
        let long_prior = "a".repeat(120);
        let ctx = Context {
            before: "cursor text".into(),
            hint: "Issue #42".into(),
            app: "飞书".into(),
            app_bundle: "Feishu.exe".into(),
            prior: long_prior,
            take_id: Some("d-20261206-120000-abcd".into()),
            project_id: Some("proj-1".into()),
        };
        let body = encode_multipart(
            "TESTBOUNDARY",
            &wav,
            Some("zh"),
            "chunk",
            "dictation",
            &ctx,
        );
        let s = String::from_utf8_lossy(&body);
        assert!(s.starts_with("--TESTBOUNDARY\r\nContent-Disposition: form-data; name=\"audio\"; filename=\"audio.wav\"\r\nContent-Type: audio/wav\r\n\r\n"));
        assert!(!s.contains("name=\"model\""));
        assert!(s.contains("name=\"language\"\r\n\r\nzh\r\n"));
        assert!(s.contains("name=\"stage\"\r\n\r\nchunk\r\n"));
        assert!(s.contains("name=\"take_id\"\r\n\r\nd-20261206-120000-abcd\r\n"));
        assert!(s.contains("name=\"source_type\"\r\n\r\ndictation\r\n"));
        assert!(s.contains("name=\"app_name\"\r\n\r\n飞书\r\n"));
        assert!(s.contains("name=\"app_bundle\"\r\n\r\nFeishu.exe\r\n"));
        assert!(s.contains("name=\"project_id\"\r\n\r\nproj-1\r\n"));
        assert!(s.contains("name=\"context_before\"\r\n\r\ncursor text\r\n"));
        assert!(s.contains(&format!("name=\"context_prior\"\r\n\r\n{}\r\n", "a".repeat(80))));
        assert!(s.contains("name=\"context_hint\"\r\n\r\nIssue #42\r\n"));
        assert!(s.contains("name=\"use_cloud_vocab\"\r\n\r\ntrue\r\n"));
        assert!(s.ends_with("--TESTBOUNDARY--\r\n"));

        // auto language & empty optional fields must be omitted
        let min_body = encode_multipart(
            "MINB",
            &wav,
            Some("auto"),
            "final",
            "voice_memo",
            &Context::default(),
        );
        let ms = String::from_utf8_lossy(&min_body);
        assert!(!ms.contains("name=\"model\""));
        assert!(!ms.contains("name=\"language\""));
        assert!(!ms.contains("name=\"take_id\""));
        assert!(!ms.contains("name=\"context_before\""));
        assert!(!ms.contains("name=\"context_prior\""));
        assert!(ms.contains("name=\"stage\"\r\n\r\nfinal\r\n"));
        assert!(ms.contains("name=\"source_type\"\r\n\r\nvoice_memo\r\n"));
        assert!(ms.contains("name=\"use_cloud_vocab\"\r\n\r\ntrue\r\n"));
    }

    #[test]
    fn extract_transcript_parses_unified_asr_json() {
        let ok = json!({
            "ok": true,
            "text": "  你好世界  ",
            "model": "qwen3-asr-flash",
            "duration_ms": 1234,
            "asr_seconds": 2,
            "retried": false,
            "echo": false,
            "context_dump": false
        });
        assert_eq!(extract_transcript(&ok).unwrap(), "你好世界");
        assert_eq!(
            extract_transcript_with_model(&ok).unwrap(),
            ("你好世界".into(), Some("qwen3-asr-flash".into()))
        );
        assert_eq!(
            extract_transcript_with_model(&json!({"ok": true, "text": "", "model": "  "})).unwrap(),
            ("".into(), None)
        );
        assert_eq!(
            extract_transcript_with_model(&json!({"ok": true, "text": "ok"})).unwrap(),
            ("ok".into(), None)
        );
        assert!(extract_transcript(&json!({"ok": false, "code": "bad_request"})).is_err());
        assert!(extract_transcript(&json!({"choices": [{"message": {"content": "old"}}]})).is_err());
    }

    #[test]
    fn preview_stage_is_encoded_and_tiny_wav_returns_zero_chunks() {
        let wav = encode_f32_wav(&[0.0, 0.25, -0.25]);
        let preview_body = encode_multipart(
            "PREVB",
            &wav,
            None,
            "preview",
            "dictation",
            &Context::default(),
        );
        let s = String::from_utf8_lossy(&preview_body);
        assert!(s.contains("name=\"stage\"\r\n\r\npreview\r\n"));

        let tmp = std::env::temp_dir().join(format!("yapper-team-asr-tiny-{}.wav", std::process::id()));
        let tiny = encode_pcm_wav(&[0u8; 640], SR as u32, 1, 16);
        std::fs::write(&tmp, &tiny).unwrap();
        let res = transcribe_preview_with_meta(&tmp, Some("dictation"), &Context::default(), None).unwrap();
        let _ = std::fs::remove_file(&tmp);
        assert_eq!(res.text, "");
        assert!(!res.chunked);
        assert_eq!(res.chunks, 0);
    }

    #[test]
    fn split_wav_chunks_keeps_under_50s_and_splits_over_50s_into_45s() {
        let short_pcm = vec![0u8; SR * 2 * 50]; // 50 s -> stays 1 chunk
        let short_wav = encode_pcm_wav(&short_pcm, SR as u32, 1, 16);
        let chunks = split_wav_chunks(&short_wav);
        assert_eq!(chunks.len(), 1);
        assert_eq!(chunks[0], short_wav);

        let long_pcm = vec![0u8; SR * 2 * 115]; // 115 s -> 45 + 45 + 25
        let long_wav = encode_pcm_wav(&long_pcm, SR as u32, 1, 16);
        let chunks = split_wav_chunks(&long_wav);
        assert_eq!(chunks.len(), 3);
        assert_eq!(chunks[0].len(), WAV_HEADER_BYTES + SR * 2 * 45);
        assert_eq!(chunks[1].len(), WAV_HEADER_BYTES + SR * 2 * 45);
        assert_eq!(chunks[2].len(), WAV_HEADER_BYTES + SR * 2 * 25);
    }

    #[test]
    fn plan_offline_wav_uses_pause_split_for_16k_mono_over_50s() {
        // <= 50s -> Single
        let short = encode_f32_wav(&vec![0.1; SR * 20]);
        assert!(matches!(plan_offline_wav(&short), OfflinePlan::Single(_)));

        // > 50s 16kHz mono -> PauseSplit
        let mut samples = Vec::with_capacity(SR * 60);
        for i in 0..(SR * 60) {
            let t = i as f64 / SR as f64;
            let in_pause = (26.0..27.0).contains(&t);
            let v = if in_pause {
                0.0
            } else {
                (0.1 * (2.0 * std::f64::consts::PI * 200.0 * t).sin()) as f32
            };
            samples.push(v);
        }
        let long = encode_f32_wav(&samples);
        match plan_offline_wav(&long) {
            OfflinePlan::PauseSplit { chunks, hard_starts, pauses } => {
                assert_eq!(chunks.len(), 2);
                assert_eq!(hard_starts, vec![false, false]);
                assert_eq!(pauses.len(), 1);
            }
            _ => panic!("expected PauseSplit for >50s 16kHz mono WAV"),
        }

        // > 50s stereo -> FallbackSplit
        let stereo_long = encode_pcm_wav(&vec![0u8; SR * 4 * 60], SR as u32, 2, 16);
        match plan_offline_wav(&stereo_long) {
            OfflinePlan::FallbackSplit(chunks) => assert_eq!(chunks.len(), 2),
            _ => panic!("expected FallbackSplit for stereo WAV"),
        }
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
        assert_eq!(status_to_code(408, ""), "timeout");
        assert_eq!(status_to_code(504, ""), "timeout");
        assert_eq!(status_to_code(502, ""), "network");
        assert_eq!(status_to_code(503, ""), "network");
        assert_eq!(status_to_code(400, ""), "bad_response");
    }
}
