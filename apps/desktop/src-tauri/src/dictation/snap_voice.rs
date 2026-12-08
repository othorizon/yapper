//! The snap note's microphone on Windows (the Mac's NoteVoice + DictationStream in NoteBubble.swift): it listens as
//! the note opens, cut at pauses as it comes in (segmenter.rs, as a voice note is) and each piece sent to the warm
//! speech server as soon as it is complete — the words so far go to the note's page (`live`), grey, in the field's
//! place. Nothing ends it on a pause (the user commits the note): the mic stops after 20 s with nothing said (the note
//! stays, typed only), at 120 s, when the microphone goes away, or when the page says so (Tab took the words, typing
//! replaced them, the note closed). Kept, the last piece is recognised and the final words go to the page (`words`);
//! the audio waits for capture/snap.rs to write it as shots/NNN.wav once the note is done.
//! Ops to the page (note.ts `NoteOp`): voice, level, speech, live, ended, words.

use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc::{channel, Receiver, RecvTimeoutError, Sender};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use serde_json::{json, Value};
use tauri::{AppHandle, Manager};

use super::mic::{self, Mic};
use super::segmenter::DictationSegmenter;
use super::{server, stitch};
use crate::AppState;

const SR: usize = mic::SR as usize;
/// the mic stops after this long with nothing said (the bubble stays, typed only)…
const NO_SPEECH: f64 = 20.0;
/// …and after this long in all
const MAX_LISTEN: f64 = 120.0;
/// no audio for this long once it had started: the microphone is gone
const LOST: f64 = 1.5;
/// the longest piece without a pause: the first (its words show early), the rest
const FIRST_PIECE: f64 = 3.0;
const PIECE: f64 = 8.0;
/// drawing keeps the mic open this long past the stroke (the Mac's NoteBubble.inkGrace)
const INK_GRACE: Duration = Duration::from_millis(1500);

enum Ev {
    Frame(Vec<f32>),
    Piece(usize, Result<String, String>),
    Stop(bool),
    Finish { keep: bool, project_id: Option<String> },
    PauseForUndo,
    /// the pen is on the picture: the no-speech stop waits a moment more
    Activity,
}

/// What was said: the 16 kHz mono audio and its words (polished via the unified Dictation pipeline).
pub struct Take {
    pub audio: Vec<f32>,
    pub said: Option<String>,
    pub(crate) take_id: String,
    pub(super) project_id: Option<String>,
    pub(crate) finalized: bool,
}

pub struct NoteMic {
    tx: Sender<Ev>,
    done: Mutex<Option<Receiver<Option<Take>>>>,
    cancelled: Arc<AtomicBool>,
    has_speech: Arc<AtomicBool>,
    words_done: Arc<AtomicBool>,
}

/// How the note can listen now: "listen"; "busy" (a voice note has the mic: typed only); "nomic" (dictation is
/// listening, or no input device).
pub fn state() -> &'static str {
    if super::voice::active() {
        "busy"
    } else if super::voice::dictation_busy() {
        "nomic"
    } else {
        "listen"
    }
}

/// Starts listening; `emit` sends one op to the note's page. The page hears "nomic" itself if the mic won't open.
pub fn start(app: &AppHandle, emit: impl Fn(Value) + Send + 'static) -> NoteMic {
    let (tx, rx) = channel::<Ev>();
    let (dtx, drx) = channel::<Option<Take>>();
    let cancelled = Arc::new(AtomicBool::new(false));
    let has_speech = Arc::new(AtomicBool::new(false));
    let words_done = Arc::new(AtomicBool::new(false));
    let app = app.clone();
    let tx2 = tx.clone();
    let c2 = Arc::clone(&cancelled);
    let h2 = Arc::clone(&has_speech);
    let w2 = Arc::clone(&words_done);
    std::thread::spawn(move || {
        let take = listen(&app, tx2, rx, &emit, &c2, &h2, &w2);
        let _ = dtx.send(take);
    });
    NoteMic {
        tx,
        done: Mutex::new(Some(drx)),
        cancelled,
        has_speech,
        words_done,
    }
}

impl NoteMic {
    /// Stop now (Tab, typing, Cancel Voice): `keep` what was said — its final words then go to the page.
    pub fn stop(&self, keep: bool) {
        if !keep {
            self.cancelled.store(true, Ordering::Relaxed);
        }
        let _ = self.tx.send(Ev::Stop(keep));
    }

    /// Whether the recorder has speech whose transcription has not finished yet.
    pub fn is_words_pending(&self) -> bool {
        self.has_speech.load(Ordering::Relaxed) && !self.words_done.load(Ordering::Relaxed)
    }

    /// Release the mic immediately. The discarded note is only transcribed if Undo asks for it.
    pub fn pause_for_undo(&self) {
        let _ = self.tx.send(Ev::PauseForUndo);
    }

    /// The user is drawing: the no-speech stop waits for the pen.
    pub fn activity(&self) {
        let _ = self.tx.send(Ev::Activity);
    }

    /// The note is done: stop (if it still listens) and hand over the take when it is kept. `final_project_id` is the
    /// screenshot's final writable cloud project (None = Unassigned / Copy Only), resolved at commit time so ASR,
    /// polish and Team Cloud archival always match where the screenshot actually went.
    pub fn finish(&self, keep: bool, final_project_id: Option<String>) -> Option<Take> {
        if !keep {
            self.cancelled.store(true, Ordering::Relaxed);
        }
        let _ = self.tx.send(Ev::Finish {
            keep,
            project_id: final_project_id.clone(),
        });
        let rx = self.done.lock().unwrap().take()?;
        if !keep {
            // If the mic had already stopped early (e.g. Tab) and archived the voice memo in Team Cloud,
            // clean up that server record once the background listen thread finishes (serialized behind finalize).
            std::thread::spawn(move || {
                if let Ok(Some(take)) = rx.recv_timeout(Duration::from_secs(240)) {
                    if take.finalized {
                        super::engine::delete_voice_memo_asset(&take.take_id);
                    }
                }
            });
            return None;
        }
        let mut take = rx.recv_timeout(Duration::from_secs(240)).ok().flatten()?;
        // If the mic stopped early (e.g. Tab) and the user later retargeted the project (or switched to
        // Unassigned / Copy Only) before committing, move the server's voice_assets record to the final project.
        if take.finalized && take.project_id != final_project_id {
            super::engine::move_voice_memo_asset(&take.take_id, final_project_id.as_deref());
            take.project_id = final_project_id;
        }
        Some(take)
    }
}

impl Drop for NoteMic {
    fn drop(&mut self) {
        self.cancelled.store(true, Ordering::Relaxed);
        let _ = self.tx.send(Ev::Stop(false));
    }
}

fn joined(texts: &[Option<String>], pauses: &[Option<f64>], upto_done: bool) -> String {
    let t: Vec<String> = if upto_done {
        texts.iter().map_while(|x| x.clone()).collect()
    } else {
        texts.iter().map(|x| x.clone().unwrap_or_default()).collect()
    };
    let p: Vec<Option<f64>> = (0..t.len()).map(|i| pauses.get(i).copied().flatten()).collect();
    stitch::join_pieces(&t, &p)
}

/// The save decision uses the recorder's samples even when the page has not received any words yet.
fn keep_recording(requested: bool, team_cloud: bool, seg: &DictationSegmenter, heard: bool) -> bool {
    requested && if team_cloud { seg.cloud_worth_sending(heard) } else { heard && seg.samples() >= SR / 3 }
}

#[test]
fn saving_a_short_cloud_note_does_not_need_a_live_transcript() {
    let mut seg = DictationSegmenter::new(SR as f64);
    seg.feed(&vec![0.0; SR / 10]);
    seg.feed(&[0.04; 320]); // a single audible frame
    assert!(!keep_recording(true, true, &seg, false));
    seg.feed(&vec![0.04; 4 * 320]); // 100 ms of sound in a take shorter than 1/3 s
    assert!(!seg.piece_has_speech());
    assert!(keep_recording(true, true, &seg, false));
    assert!(!keep_recording(false, true, &seg, false));
}

fn listen(
    app: &AppHandle,
    tx: Sender<Ev>,
    rx: Receiver<Ev>,
    emit: &dyn Fn(Value),
    cancelled: &Arc<AtomicBool>,
    has_speech: &Arc<AtomicBool>,
    words_done: &Arc<AtomicBool>,
) -> Option<Take> {
    let (ftx, frx) = channel::<Vec<f32>>();
    let m = match Mic::open_configured(ftx) {
        Ok(m) => m,
        Err(e) => {
            eprintln!("snap note: mic: {e}");
            emit(json!({"op": "voice", "state": "nomic"}));
            return None;
        }
    };
    {
        let tx = tx.clone();
        std::thread::spawn(move || {
            while let Ok(f) = frx.recv() {
                if tx.send(Ev::Frame(f)).is_err() {
                    break;
                }
            }
        });
    }
    emit(json!({"op": "voice", "state": "listening"}));
    let runner = app.state::<AppState>().runner();
    let team_cloud = super::cloud::team_managed();
    let memo_ctx = super::engine::capture_voice_memo_context();
    // default project fallback if stopped early (e.g. Tab); overridden by Ev::Finish's final project_id on commit
    crate::project_rules::sync_front(app);
    let default_project = crate::project_rules::dictation_project_id(&crate::projects::Registry::load());
    // its words come from the warm server (local/BYOK mode only; Team Cloud calls the proxy directly)
    if !team_cloud {
        let runner = runner.clone();
        std::thread::spawn(move || {
            let _ = server::ensure(&runner, server::ASR, "transcribe.py", &["--preload", "--purpose", "dictation", "--no-download"]);
        });
    }
    let piece_ctx = super::engine::AsrCtx {
        app: memo_ctx.app_name.clone(),
        app_bundle: memo_ctx.exe.clone().unwrap_or_default(),
        source_type: Some("voice_memo".into()),
        ..Default::default()
    };
    let (ptx, prx) = channel::<(usize, std::path::PathBuf, String)>();
    {
        let (tx, runner, piece_ctx) = (tx.clone(), runner.clone(), piece_ctx.clone());
        std::thread::spawn(move || {
            while let Ok((i, wav, prior)) = prx.recv() {
                let r = super::engine::recognise_with(&runner, &wav, &prior, Some("dictation"), &piece_ctx, None);
                let _ = std::fs::remove_file(&wav);
                if tx.send(Ev::Piece(i, r)).is_err() {
                    break;
                }
            }
        });
    }
    let tmp = crate::paths::blurt_home().join("dictation").join("audio").join("pieces");
    let _ = std::fs::create_dir_all(&tmp);
    let started = Instant::now();
    let tag = format!("n-{}-{}", std::process::id(), chrono::Utc::now().format("%Y%m%d%H%M%S%9f"));
    let mut cloud_memo = team_cloud.then(|| {
        super::engine::StreamingCloudMemo::new(tag.clone(), memo_ctx.clone(), default_project.clone())
    });
    let mut audio: Vec<f32> = vec![];
    let mut seg = DictationSegmenter::new(SR as f64);
    // the first piece is cut early, so the first grey words show within ~3 s of talking without a pause (the Mac's
    // come within ~1 s); after it, pieces run to 8 s or the next pause (fewer CPU calls; snap-and-note.md §2.4)
    seg.max_segment = FIRST_PIECE;
    let mut pieces: Vec<(usize, usize)> = vec![];
    let mut hard: Vec<bool> = vec![];
    let mut texts: Vec<Option<String>> = vec![];
    let mut next_start = 0usize;
    let mut failed = false;
    let mut heard = false;
    let mut said_live = false;
    let mut first_audio: Option<Instant> = None;
    let mut last_audio = Instant::now();
    let mut level_at = Instant::now();
    let mut grace_until = started;
    let queue = |audio: &[f32], texts: &[Option<String>], i: usize, s: usize, e: usize| {
        let wav = tmp.join(format!("{tag}-{i}.wav"));
        if mic::write_wav(&wav, &audio[s.min(audio.len())..e.min(audio.len())]).is_ok() {
            let prior: String = texts.iter().flatten().cloned().collect::<Vec<_>>().join("");
            let _ = ptx.send((i, wav, prior));
        }
    };
    let mut paused_for_undo = false;
    let mut final_project: Option<Option<String>> = None;
    let requested = loop {
        let ev = match rx.recv_timeout(Duration::from_millis(200)) {
            Ok(ev) => Some(ev),
            Err(RecvTimeoutError::Timeout) => None,
            Err(RecvTimeoutError::Disconnected) => break false,
        };
        match ev {
            Some(Ev::Frame(f)) => {
                last_audio = Instant::now();
                first_audio.get_or_insert(last_audio);
                let lvl = mic::level(&f);
                audio.extend_from_slice(&f);
                if team_cloud {
                    for _cut in seg.feed(&f) {
                        seg.max_segment = PIECE;
                    }
                    if let Some(cm) = cloud_memo.as_mut() {
                        cm.feed(&f, &audio);
                    }
                } else {
                    for cut in seg.feed(&f) {
                        seg.max_segment = PIECE;
                        let start = next_start.min(cut.end);
                        next_start = cut.next_start;
                        pieces.push((start, cut.end));
                        hard.push(cut.hard);
                        texts.push(None);
                        queue(&audio, &texts, pieces.len() - 1, start, cut.end);
                    }
                }
                if !heard && (seg.piece_has_speech() || (team_cloud && seg.cloud_worth_sending(false))) {
                    heard = true;
                    has_speech.store(true, Ordering::Relaxed);
                    emit(json!({"op": "speech"}));
                }
                if level_at.elapsed() > Duration::from_millis(60) {
                    level_at = Instant::now();
                    // the Mac's NoteVoice: (dB + 55) / 45; mic::level is (dB + 60) / 60
                    let db = lvl * 60.0 - 60.0;
                    emit(json!({"op": "level", "v": ((db + 55.0) / 45.0).clamp(0.0, 1.0)}));
                }
            }
            Some(Ev::Piece(i, r)) => {
                match r {
                    Ok(s) => texts[i] = Some(super::engine::after_hard_cut(&hard, &texts, i, s)),
                    Err(_) => {
                        texts[i] = Some(String::new());
                        failed = true;
                    }
                }
                let live = joined(&texts, seg.pauses(), true);
                said_live |= !live.trim().is_empty();
                emit(json!({"op": "live", "committed": live, "pending": ""}));
            }
            Some(Ev::PauseForUndo) => {
                if let Some(mut cm) = cloud_memo.take() {
                    cm.abort();
                }
                paused_for_undo = true;
                break true;
            }
            Some(Ev::Stop(keep)) => break keep,
            Some(Ev::Finish { keep, project_id }) => {
                final_project = Some(project_id);
                break keep;
            }
            Some(Ev::Activity) => grace_until = Instant::now() + INK_GRACE,
            None => {}
        }
        let t = started.elapsed().as_secs_f64();
        if !heard && !said_live && t >= NO_SPEECH && Instant::now() >= grace_until {
            emit(json!({"op": "ended", "why": "nospeech"}));
            break false;
        }
        if t >= MAX_LISTEN {
            emit(json!({"op": "ended", "why": "maxed"}));
            break true;
        }
        let gone = match first_audio {
            Some(_) => last_audio.elapsed().as_secs_f64() > LOST,
            None => t > 3.0,
        };
        if gone {
            emit(json!({"op": "ended", "why": "lost"}));
            break true;
        }
    };
    drop(m);
    if !keep_recording(requested, team_cloud, &seg, heard || said_live) {
        words_done.store(true, Ordering::Relaxed);
        if requested {
            // Let the bubble exit its transcribing state cleanly if speech was too brief / silent.
            emit(json!({"op": "words", "said": Value::Null, "empty": true}));
        }
        return None;
    }
    if paused_for_undo {
        loop {
            match rx.recv() {
                Ok(Ev::Stop(true)) => break,
                Ok(Ev::Finish { keep: true, project_id }) => {
                    final_project = Some(project_id);
                    break;
                }
                Ok(Ev::Stop(false)) | Ok(Ev::Finish { keep: false, .. }) | Err(_) => return None,
                _ => {}
            }
        }
    }
    let server_project = final_project.unwrap_or(default_project);
    let duration = audio.len() as f64 / SR as f64;
    let stage_cb = |s: &str| emit(json!({"op": "stage", "stage": s}));
    let result = if team_cloud {
        let wav = tmp.join(format!("{tag}-all.wav"));
        let res = if mic::write_wav(&wav, &audio).is_ok() {
            if let Some(cm) = cloud_memo {
                cm.finish(
                    &runner,
                    &audio,
                    &wav,
                    duration,
                    false,
                    server_project.as_deref(),
                    Some(&stage_cb),
                    Some(cancelled),
                )
            } else {
                super::engine::transcribe_and_polish_voice_memo_with_stage(
                    &runner,
                    &wav,
                    duration,
                    &tag,
                    &memo_ctx,
                    false,
                    server_project.as_deref(),
                    Some(&stage_cb),
                    Some(cancelled),
                    Some(Instant::now() + Duration::from_secs(200)),
                )
            }
        } else {
            super::engine::VoiceMemoResult::default()
        };
        let _ = std::fs::remove_file(&wav);
        if cancelled.load(Ordering::Relaxed) {
            return None;
        }
        res
    } else {
        stage_cb("asr");
        // the last piece, then every piece's words
        let (start, end) = (next_start, audio.len());
        if end > start + SR / 5 {
            pieces.push((start, end));
            hard.push(false);
            texts.push(None);
            queue(&audio, &texts, pieces.len() - 1, start, end);
        }
        let local_deadline = Instant::now() + Duration::from_secs(200);
        let deadline = Instant::now() + Duration::from_secs(90);
        while texts.iter().any(Option::is_none) && Instant::now() < deadline {
            if cancelled.load(Ordering::Relaxed) {
                return None;
            }
            match rx.recv_timeout(Duration::from_millis(250)) {
                Ok(Ev::Piece(i, r)) => match r {
                    Ok(s) => texts[i] = Some(super::engine::after_hard_cut(&hard, &texts, i, s)),
                    Err(_) => {
                        texts[i] = Some(String::new());
                        failed = true;
                    }
                },
                // not kept after all (the note discarded, or typed over): nothing more to recognise
                Ok(Ev::Stop(false)) | Ok(Ev::Finish { keep: false, .. }) => return None,
                Ok(_) | Err(RecvTimeoutError::Timeout) => {}
                Err(RecvTimeoutError::Disconnected) => break,
            }
        }
        if cancelled.load(Ordering::Relaxed) {
            return None;
        }
        let mut raw = joined(&texts, seg.pauses(), false).trim().to_string();
        if raw.is_empty() || failed || texts.iter().any(Option::is_none) {
            let wav = tmp.join(format!("{tag}-all.wav"));
            if mic::write_wav(&wav, &audio).is_ok() {
                let give_up = || cancelled.load(Ordering::Relaxed) || Instant::now() >= local_deadline;
                if let Ok(t) = super::engine::recognise_with(&runner, &wav, "", Some("dictation"), &piece_ctx, Some(&give_up)) {
                    if !t.trim().is_empty() {
                        raw = t.trim().to_string();
                    }
                }
                let _ = std::fs::remove_file(&wav);
            }
        }
        if cancelled.load(Ordering::Relaxed) {
            return None;
        }
        stage_cb("polish");
        let res = super::engine::polish_and_finalize_voice_memo_with_cancel(
            &runner,
            &raw,
            None,
            duration,
            &tag,
            &memo_ctx,
            false,
            server_project.as_deref(),
            false,
            None,
            Some(cancelled),
            Some(local_deadline),
        );
        if cancelled.load(Ordering::Relaxed) {
            return None;
        }
        res
    };
    words_done.store(true, Ordering::Relaxed);
    let said = Some(result.text).filter(|s| !s.is_empty());
    let finalized = !result.raw.is_empty() && said.is_some();
    emit(json!({"op": "words", "said": said}));
    Some(Take {
        audio,
        said,
        take_id: tag,
        project_id: server_project,
        finalized,
    })
}

/// shots/NNN.wav (16 kHz mono, 16-bit).
pub fn write(take: &Take, path: &std::path::Path) -> std::io::Result<()> {
    if let Some(d) = path.parent() {
        std::fs::create_dir_all(d)?;
    }
    mic::write_wav(path, &take.audio)
}
