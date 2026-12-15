//! Speaker-embedding gate ("Only my voice", docs/design/voiceprint.md) for Windows/Linux Team Cloud dictation.
//!
//! Reuses the cross-platform Python voiceprint gate (`transcribe.py serve --no-download` → `vp_gate`), so Team Cloud
//! dictation keeps its direct Rust HTTP upload (`team_asr.rs`) while filtering out nearby speakers before upload:
//! - When `record.dictation.only_my_voice` is off (or no `$BLURT_HOME/voiceprint.json` exists), zero Python processes
//!   are spawned or called.
//! - When on, `asr-serve` starts without `--preload` (no local ASR model is loaded; `transcribe.py` pre-warms only
//!   CAM++ + pyannote segmentation ~30 MB in the background).
//! - For each dictation take or chunk, `vp_gate` returns `{match, drop: [[s, e], …]}`. If `match == false`, nothing
//!   is uploaded to Team Server; if `drop` is non-empty, those spans are silenced in memory with 10 ms fade ramps
//!   (identical to `Voiceprint.gate`), leaving the recorded WAV on disk untouched.
//! - Any missing model, missing profile, or server error fails open so dictation still works.

use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{Duration, Instant};

use serde_json::{json, Value};

use crate::app_log;
use crate::paths;
use crate::scripts::{self, Runner};
use crate::settings;

use super::server;
use super::team_asr;

pub const SR: usize = 16_000;

/// Start `transcribe.py serve` without `--preload` so Team Cloud mode never loads a local ASR model;
/// `transcribe.py` still warms `Voiceprint.extractor()` and `Voiceprint.diarizer()` in a daemon thread
/// when `only_my_voice` is enabled and a profile exists.
const VP_SERVE_ARGS: [&str; 1] = ["--no-download"];

static TEMP_SEQ: AtomicU64 = AtomicU64::new(1);

pub fn profile_path() -> PathBuf {
    paths::blurt_home().join("voiceprint.json")
}

/// Fast local check: "Only my voice" is turned on in config and a voiceprint profile file exists.
pub fn enabled() -> bool {
    let on = settings::read_config()
        .pointer("/record/dictation/only_my_voice")
        .and_then(Value::as_bool)
        == Some(true);
    on && profile_path().is_file()
}

/// Pre-warm `asr-serve` (voiceprint models only, no local ASR preload) when enabled.
pub fn warm(runner: &Runner) {
    if !enabled() {
        return;
    }
    if let Err(e) = server::ensure(runner, server::ASR, "transcribe.py", &VP_SERVE_ARGS) {
        app_log::error("voiceprint", &format!("warm stage=serve code=spawn_failed detail={}", e.len()));
    }
}

#[derive(Debug, Clone, PartialEq)]
pub enum GateVerdict {
    /// Gate disabled, fail-open, or all speech kept with nothing dropped.
    Pass,
    /// Nobody in the audio matched the enrolled voice: skip ASR upload and return empty text.
    DropAll { spans: Vec<[f64; 2]> },
    /// Mixed audio: keep the user's speech and silence `spans` before ASR upload.
    Mask { spans: Vec<[f64; 2]> },
}

impl GateVerdict {
    pub fn dropped_spans(&self) -> &[[f64; 2]] {
        match self {
            GateVerdict::Pass => &[],
            GateVerdict::DropAll { spans } | GateVerdict::Mask { spans } => spans,
        }
    }
}

/// Parse a `vp_gate` server response (`{"ok": true, "speaker": {...} | null}`).
/// Fail-open on null/missing `speaker` (no profile, missing model, or backend error).
pub fn parse_verdict(resp: &Value) -> GateVerdict {
    let Some(sp) = resp.get("speaker").and_then(Value::as_object) else {
        return GateVerdict::Pass;
    };
    let spans: Vec<[f64; 2]> = sp
        .get("drop")
        .and_then(Value::as_array)
        .map(|arr| {
            arr.iter()
                .filter_map(|item| {
                    let pair = item.as_array()?;
                    if pair.len() != 2 {
                        return None;
                    }
                    let a = pair[0].as_f64()?;
                    let b = pair[1].as_f64()?;
                    (a.is_finite() && b.is_finite() && b > a).then_some([a, b])
                })
                .collect()
        })
        .unwrap_or_default();

    if sp.get("match").and_then(Value::as_bool) == Some(false) {
        return GateVerdict::DropAll { spans };
    }
    if !spans.is_empty() {
        return GateVerdict::Mask { spans };
    }
    GateVerdict::Pass
}

/// Silence dropped `[start_s, end_s]` spans with 10 ms linear fade-out/fade-in ramps,
/// matching `Voiceprint.gate` in `skills/blurt/scripts/transcribe.py`.
pub fn mask_samples(samples: &[f32], drops: &[[f64; 2]], sample_rate: usize) -> Vec<f32> {
    if drops.is_empty() || samples.is_empty() || sample_rate == 0 {
        return samples.to_vec();
    }
    let mut mask = vec![1.0f32; samples.len()];
    let ramp = sample_rate / 100; // 10 ms
    for &[a_s, b_s] in drops {
        if !a_s.is_finite() || !b_s.is_finite() || b_s <= a_s {
            continue;
        }
        let a = ((a_s.max(0.0)) * sample_rate as f64) as usize;
        let b = ((b_s.max(0.0)) * sample_rate as f64) as usize;
        let a = a.min(samples.len());
        let b = b.min(samples.len());
        if b <= a {
            continue;
        }
        for m in &mut mask[a..b] {
            *m = 0.0;
        }
        let n_left = ramp.min(a);
        if n_left > 0 {
            let start = a - n_left;
            for i in 0..n_left {
                let v = if n_left == 1 {
                    1.0
                } else {
                    1.0 - (i as f32) / ((n_left - 1) as f32)
                };
                mask[start + i] = mask[start + i].min(v);
            }
        }
        let n_right = ramp.min(samples.len() - b);
        if n_right > 0 {
            for i in 0..n_right {
                let v = if n_right == 1 {
                    0.0
                } else {
                    (i as f32) / ((n_right - 1) as f32)
                };
                mask[b + i] = mask[b + i].min(v);
            }
        }
    }
    samples
        .iter()
        .zip(mask.iter())
        .map(|(&s, &m)| s * m)
        .collect()
}

/// Mask dropped `[start_s, end_s]` spans in a 16-bit mono 16 kHz PCM WAV buffer.
/// Falls back to returning the original WAV bytes unchanged if decoding fails.
pub fn mask_wav_bytes(wav_bytes: &[u8], drops: &[[f64; 2]]) -> Vec<u8> {
    if drops.is_empty() {
        return wav_bytes.to_vec();
    }
    if let Some((samples, sr)) = team_asr::decode_pcm16_wav_f32(wav_bytes) {
        if sr == SR as u32 {
            let masked = mask_samples(&samples, drops, SR);
            return team_asr::encode_f32_wav(&masked);
        }
    }
    wav_bytes.to_vec()
}

/// Parse `transcribe.py` stderr download progress lines (`"  12.3/29.8 MB"` → `(12.3, 29.8)` in MB).
/// Ignores auxiliary lines such as `"  vad 1.7/1.7 MB"` so model progress stays monotonic.
pub fn parse_progress_mb(line: &str) -> Option<(f64, f64)> {
    let trimmed = line.trim();
    let mut parts = trimmed.split_whitespace();
    let ratio = parts.next()?;
    let unit = parts.next()?;
    if parts.next().is_some() {
        return None;
    }
    let (done_s, total_s) = ratio.split_once('/')?;
    let done: f64 = done_s.parse().ok()?;
    let total: f64 = total_s.parse().ok()?;
    if !done.is_finite() || !total.is_finite() || done < 0.0 || total <= 0.0 {
        return None;
    }
    let scale = match unit {
        "MB" => 1.0,
        "GB" => 1024.0,
        "KB" => 1.0 / 1024.0,
        _ => return None,
    };
    Some((done * scale, total * scale))
}

fn wait_ready_cancellable(timeout: Duration, give_up: Option<&dyn Fn() -> bool>) -> bool {
    let t0 = Instant::now();
    while t0.elapsed() < timeout {
        if give_up.is_some_and(|g| g()) {
            return false;
        }
        if server::call(
            server::ASR,
            &json!({"cmd": "ping"}),
            Duration::from_millis(800),
            give_up,
        )
        .is_some_and(|v| v["ok"] == json!(true))
        {
            return true;
        }
        std::thread::sleep(Duration::from_millis(150));
    }
    false
}

/// Run the Python voiceprint gate (`vp_gate`) on `wav`. Fail-open on any server/model issue.
pub fn gate_wav(
    runner: &Runner,
    wav: &Path,
    audio_secs: f64,
    give_up: Option<&dyn Fn() -> bool>,
) -> GateVerdict {
    if !enabled() || give_up.is_some_and(|g| g()) {
        return GateVerdict::Pass;
    }
    if !server::running(server::ASR) {
        if server::ensure(runner, server::ASR, "transcribe.py", &VP_SERVE_ARGS).is_err() {
            app_log::error("voiceprint", "gate stage=serve code=spawn_failed");
            return GateVerdict::Pass;
        }
        if !wait_ready_cancellable(Duration::from_secs(20), give_up) {
            if !give_up.is_some_and(|g| g()) {
                app_log::error("voiceprint", "gate stage=serve code=not_ready");
            }
            return GateVerdict::Pass;
        }
    }
    let timeout = Duration::from_secs_f64((15.0 + audio_secs.max(0.0) * 0.25).clamp(15.0, 35.0));
    let req = json!({"cmd": "vp_gate", "wav": scripts::s(wav)});
    let Some(resp) = server::call(server::ASR, &req, timeout, give_up) else {
        if !give_up.is_some_and(|g| g()) {
            app_log::error("voiceprint", "gate stage=call code=no_response");
        }
        return GateVerdict::Pass;
    };
    if resp["ok"] != json!(true) {
        let code = resp["code"].as_str().unwrap_or("error");
        app_log::error("voiceprint", &format!("gate stage=call code={code}"));
        return GateVerdict::Pass;
    }
    let verdict = parse_verdict(&resp);
    match &verdict {
        GateVerdict::DropAll { spans } => {
            app_log::info(
                "voiceprint",
                &format!("gate decision=drop_all spans={}", spans.len()),
            );
        }
        GateVerdict::Mask { spans } => {
            app_log::info(
                "voiceprint",
                &format!("gate decision=mask spans={}", spans.len()),
            );
        }
        GateVerdict::Pass => {
            if let Some(why) = resp["why"].as_str() {
                app_log::info("voiceprint", &format!("gate decision=fail_open why={why}"));
            }
        }
    }
    verdict
}

struct TempFile(PathBuf);

impl Drop for TempFile {
    fn drop(&mut self) {
        let _ = std::fs::remove_file(&self.0);
    }
}

/// Gate an in-memory 16 kHz mono f32 slice (used by Team Cloud chunked pre-upload).
pub fn gate_samples(
    runner: &Runner,
    samples: &[f32],
    give_up: Option<&dyn Fn() -> bool>,
) -> GateVerdict {
    if !enabled() || samples.is_empty() || give_up.is_some_and(|g| g()) {
        return GateVerdict::Pass;
    }
    let seq = TEMP_SEQ.fetch_add(1, Ordering::Relaxed);
    let tmp = TempFile(
        std::env::temp_dir().join(format!("yapper-vp-{}-{seq}.wav", std::process::id())),
    );
    let wav_bytes = team_asr::encode_f32_wav(samples);
    if std::fs::write(&tmp.0, &wav_bytes).is_err() {
        app_log::error("voiceprint", "gate stage=temp_wav code=write_failed");
        return GateVerdict::Pass;
    }
    gate_wav(runner, &tmp.0, samples.len() as f64 / SR as f64, give_up)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parse_verdict_handles_pass_mask_drop_all_and_fail_open() {
        assert_eq!(parse_verdict(&json!({"ok": true, "speaker": null})), GateVerdict::Pass);
        assert_eq!(parse_verdict(&json!({"ok": true})), GateVerdict::Pass);
        assert_eq!(
            parse_verdict(&json!({"ok": true, "speaker": {"match": true, "drop": []}})),
            GateVerdict::Pass
        );
        assert_eq!(
            parse_verdict(&json!({"ok": true, "speaker": {"match": false, "drop": [[0.0, 2.5]]}})),
            GateVerdict::DropAll { spans: vec![[0.0, 2.5]] }
        );
        assert_eq!(
            parse_verdict(&json!({"ok": true, "speaker": {"match": true, "drop": [[1.0, 2.25], [3.5, 3.0]]}})),
            GateVerdict::Mask { spans: vec![[1.0, 2.25]] }
        );
    }

    #[test]
    fn mask_samples_zeros_dropped_span_with_10ms_ramps() {
        let sr = 1000; // 10 ms ramp = 10 samples
        let samples = vec![1.0f32; 1000];
        let masked = mask_samples(&samples, &[[0.2, 0.5]], sr);
        assert_eq!(masked.len(), 1000);
        // Well before ramp: untouched
        assert!((masked[100] - 1.0).abs() < 1e-6);
        // Left ramp (190..200): linearly fades 1.0 -> 0.0
        assert!((masked[190] - 1.0).abs() < 1e-6);
        assert!(masked[195] > 0.3 && masked[195] < 0.7);
        assert!(masked[199].abs() < 1e-6);
        // Dropped interior (200..500): silent
        for &s in &masked[200..500] {
            assert!(s.abs() < 1e-6);
        }
        // Right ramp (500..510): linearly fades 0.0 -> 1.0
        assert!(masked[500].abs() < 1e-6);
        assert!(masked[505] > 0.3 && masked[505] < 0.7);
        assert!((masked[509] - 1.0).abs() < 1e-6);
        // Well after ramp: untouched
        assert!((masked[700] - 1.0).abs() < 1e-6);
    }

    #[test]
    fn mask_wav_bytes_roundtrips_16khz_pcm16() {
        let samples = vec![0.5f32; SR * 2]; // 2 s
        let wav = team_asr::encode_f32_wav(&samples);
        let masked_wav = mask_wav_bytes(&wav, &[[0.5, 1.5]]);
        let (decoded, sr) = team_asr::decode_pcm16_wav_f32(&masked_wav).expect("valid wav");
        assert_eq!(sr, SR as u32);
        assert_eq!(decoded.len(), SR * 2);
        // Kept region near 0.2 s
        assert!((decoded[SR / 5] - 0.5).abs() < 0.01);
        // Dropped region near 1.0 s
        assert!(decoded[SR].abs() < 0.001);
        // Kept region near 1.8 s
        assert!((decoded[SR * 9 / 5] - 0.5).abs() < 0.01);
    }

    #[test]
    fn parse_progress_mb_reads_model_lines_and_skips_aux() {
        assert_eq!(parse_progress_mb("  12.3/29.8 MB"), Some((12.3, 29.8)));
        assert_eq!(parse_progress_mb("0.0/28.5 MB\n"), Some((0.0, 28.5)));
        assert_eq!(parse_progress_mb("  vad 1.7/1.7 MB"), None);
        assert_eq!(parse_progress_mb("{\"ok\": true}"), None);
        assert_eq!(parse_progress_mb("1.0/2.0 GB"), Some((1024.0, 2048.0)));
    }
}
