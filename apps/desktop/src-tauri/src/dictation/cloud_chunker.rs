//! Streaming cloud pre-upload chunker wrapping `DictationSegmenter` with 25 s soft / 45 s hard
//! thresholds for Team Cloud unified ASR (`POST /api/v1/asr/transcribe`).
//!
//! - Short takes (< 25 s) emit 0 chunks during listening and go out as a single `stage="final"`
//!   request at key-up (zero latency overhead).
//! - Longer takes emit a soft cut at the first ≥ 0.5 s pause once a chunk reaches 25 s, or a hard
//!   cut with 0.8 s overlap at 45 s if there was no pause. Each chunk uploads concurrently while
//!   the user keeps talking, leaving only the tail at key-up.

use super::segmenter::{level, DictationSegmenter};
use super::stitch;

/// Soft cut threshold (seconds): cut at the first pause once the current chunk is at least this long.
pub const SOFT_SECS: f64 = 25.0;
/// Hard cut threshold (seconds): force a cut (with overlap if mid-speech) once a chunk reaches this length.
pub const HARD_SECS: f64 = 45.0;
/// Pause duration (seconds) required to trigger a soft cut.
pub const PAUSE_SECS: f64 = 0.5;
/// Overlap duration (seconds) carried into the next chunk after a hard cut.
pub const OVERLAP_SECS: f64 = 0.8;
/// Minimum tail length (0.2 s at 16 kHz) worth dispatching as a final chunk at key-up.
pub const MIN_TAIL_SAMPLES: usize = 16_000 / 5;
/// Offline recordings at or below this duration (seconds) are sent as a single `stage="final"` request.
pub const OFFLINE_SINGLE_MAX_SECS: f64 = 50.0;

/// One chunk emitted by `CloudChunker`, in sample indices of the take's mono buffer.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct ChunkSpec {
    pub index: usize,
    pub start: usize,
    pub end: usize,
    /// True when this chunk started at a hard cut (overlaps the previous chunk by `OVERLAP_SECS`).
    pub hard_start: bool,
}

#[derive(Clone, Debug)]
pub struct CloudChunker {
    seg: DictationSegmenter,
    next_start: usize,
    next_hard: bool,
    emitted: usize,
}

impl Default for CloudChunker {
    fn default() -> Self {
        Self::new(16_000.0)
    }
}

impl CloudChunker {
    pub fn new(sample_rate: f64) -> Self {
        let mut seg = DictationSegmenter::new(sample_rate);
        seg.min_segment = SOFT_SECS;
        seg.max_segment = HARD_SECS;
        seg.pause = PAUSE_SECS;
        seg.overlap = OVERLAP_SECS;
        // Over 45 s of uninterrupted speech, 2 dB/s would let the floor climb into speech itself
        // and misclassify a mid-speech hard cut as a quiet soft cut.
        seg.floor_rise_db_per_sec = 0.2;
        Self {
            seg,
            next_start: 0,
            next_hard: false,
            emitted: 0,
        }
    }

    /// Feed mono PCM samples (−1…1) and return any newly completed chunks.
    pub fn feed(&mut self, samples: &[f32]) -> Vec<ChunkSpec> {
        let cuts = self.seg.feed(samples);
        let mut out = Vec::with_capacity(cuts.len());
        for cut in cuts {
            let start = self.next_start.min(cut.end);
            out.push(ChunkSpec {
                index: self.emitted,
                start,
                end: cut.end,
                hard_start: self.next_hard,
            });
            self.emitted += 1;
            self.next_start = cut.next_start;
            self.next_hard = cut.hard;
        }
        out
    }

    /// Called at key-up when `emitted > 0`. Returns the remaining tail chunk if it is long enough
    /// and contains speech or sustained audible signal above the noise floor.
    pub fn finish(&self, audio: &[f32]) -> Option<ChunkSpec> {
        if self.emitted == 0 {
            return None;
        }
        let start = self.next_start.min(audio.len());
        let tail = &audio[start..];
        let min_tail = min_tail_for_rate(self.seg.sample_rate());
        if tail.len() > min_tail
            && (self.seg.piece_has_speech() || tail_audible(tail, self.seg.floor_db()))
        {
            Some(ChunkSpec {
                index: self.emitted,
                start,
                end: audio.len(),
                hard_start: self.next_hard,
            })
        } else {
            None
        }
    }

    pub fn emitted(&self) -> usize {
        self.emitted
    }

    pub fn pauses(&self) -> &[Option<f64>] {
        self.seg.pauses()
    }

    /// Deduplicate hard-cut overlaps and join chunk transcripts using the segmenter's recorded pauses.
    pub fn stitch(&self, texts: &[String], hard_starts: &[bool]) -> String {
        stitch_chunks(texts, hard_starts, self.pauses())
    }

    /// Split a complete offline recording (> 50 s) using the same 25 s soft / 45 s hard pause-aware
    /// boundaries, returning `(chunks, pauses)`.
    pub fn split_offline_samples(
        samples: &[f32],
        sample_rate: f64,
    ) -> (Vec<ChunkSpec>, Vec<Option<f64>>) {
        split_offline_samples(samples, sample_rate)
    }
}

fn min_tail_for_rate(sample_rate: f64) -> usize {
    if (sample_rate - 16_000.0).abs() < 1.0 {
        MIN_TAIL_SAMPLES
    } else {
        ((sample_rate / 5.0).round() as usize).max(1)
    }
}

/// Returns true when `tail` has sustained audible signal (≥ 60 ms) clearly above the room floor,
/// catching short final words missed by `SPEECH_FRAMES_MIN` while ignoring room noise and clicks.
fn tail_audible(tail: &[f32], floor_db: f32) -> bool {
    const FRAME: usize = 320; // 20 ms at 16 kHz
    const MIN_CONSECUTIVE_FRAMES: usize = 3; // 60 ms
    let threshold = (floor_db + 10.0).max(-55.0);
    let mut run = 0usize;
    for frame in tail.chunks_exact(FRAME) {
        if level(frame) > threshold {
            run += 1;
            if run >= MIN_CONSECUTIVE_FRAMES {
                return true;
            }
        } else {
            run = 0;
        }
    }
    false
}

/// Deduplicate hard-cut overlaps and join chunk transcripts using recorded inter-chunk pauses.
pub fn stitch_chunks(
    texts: &[String],
    hard_starts: &[bool],
    pauses: &[Option<f64>],
) -> String {
    let mut deduped: Vec<String> = Vec::with_capacity(texts.len());
    for (i, cur) in texts.iter().enumerate() {
        let cleaned = if i > 0 && hard_starts.get(i).copied().unwrap_or(false) {
            stitch::drop_overlap(&texts[i - 1], cur)
        } else {
            cur.clone()
        };
        deduped.push(cleaned);
    }
    stitch::join_pieces(&deduped, pauses)
}

/// Split an offline mono recording into cloud ASR chunks.
/// Recordings ≤ 50 s remain a single chunk; longer recordings are split via `CloudChunker`
/// (25 s soft / 45 s hard) plus any remaining tail longer than `MIN_TAIL_SAMPLES`.
pub fn split_offline_samples(
    samples: &[f32],
    sample_rate: f64,
) -> (Vec<ChunkSpec>, Vec<Option<f64>>) {
    if samples.is_empty() || sample_rate <= 0.0 {
        return (vec![], vec![]);
    }
    if (samples.len() as f64) / sample_rate <= OFFLINE_SINGLE_MAX_SECS {
        return (
            vec![ChunkSpec {
                index: 0,
                start: 0,
                end: samples.len(),
                hard_start: false,
            }],
            vec![],
        );
    }
    let mut chunker = CloudChunker::new(sample_rate);
    let mut chunks = chunker.feed(samples);
    let start = chunker.next_start.min(samples.len());
    let tail_len = samples.len().saturating_sub(start);
    let min_tail = min_tail_for_rate(sample_rate);
    if chunks.is_empty() {
        chunks.push(ChunkSpec {
            index: 0,
            start: 0,
            end: samples.len(),
            hard_start: false,
        });
    } else if tail_len > min_tail {
        chunks.push(ChunkSpec {
            index: chunker.emitted,
            start,
            end: samples.len(),
            hard_start: chunker.next_hard,
        });
    }
    let pauses = chunker.pauses().to_vec();
    (chunks, pauses)
}

#[cfg(test)]
mod tests {
    use super::*;

    const SR: f64 = 16_000.0;

    /// Synthetic speech: 200 Hz tone with a 4 Hz syllable envelope at −20 dBFS.
    fn speech(secs: f64) -> Vec<f32> {
        (0..(secs * SR) as usize)
            .map(|i| {
                let t = i as f64 / SR;
                let env = 0.6 + 0.4 * (2.0 * std::f64::consts::PI * 4.0 * t).sin();
                (0.1 * env * (2.0 * std::f64::consts::PI * 200.0 * t).sin()) as f32
            })
            .collect()
    }

    /// Synthetic quiet room at ~−65 dBFS.
    fn quiet(secs: f64) -> Vec<f32> {
        let mut x: u64 = 0x9E37_79B9_7F4A_7C15 ^ secs.to_bits();
        (0..(secs * SR) as usize)
            .map(|_| {
                x ^= x << 13;
                x ^= x >> 7;
                x ^= x << 17;
                ((x >> 11) as f64 / (1u64 << 53) as f64 * 0.002 - 0.001) as f32
            })
            .collect()
    }

    fn feed_parts(parts: &[Vec<f32>]) -> (Vec<f32>, Vec<ChunkSpec>, CloudChunker) {
        let audio: Vec<f32> = parts.concat();
        let mut chunker = CloudChunker::new(SR);
        let mut specs = Vec::new();
        for frame in audio.chunks(1600) {
            specs.extend(chunker.feed(frame));
        }
        (audio, specs, chunker)
    }

    #[test]
    fn short_take_under_25s_emits_no_chunks() {
        let (audio, specs, chunker) = feed_parts(&[
            quiet(0.3),
            speech(10.0),
            quiet(1.0),
            speech(10.0),
            quiet(1.0),
        ]);
        assert!(specs.is_empty());
        assert_eq!(chunker.emitted(), 0);
        assert!(chunker.finish(&audio).is_none());
    }

    #[test]
    fn sixty_second_take_with_pauses_emits_soft_cuts_and_tail() {
        let (audio, specs, chunker) = feed_parts(&[
            quiet(0.3),
            speech(26.0),
            quiet(0.8),
            speech(26.0),
            quiet(0.8),
            speech(6.0),
        ]);
        assert_eq!(specs.len(), 2);
        assert_eq!(specs[0].index, 0);
        assert_eq!(specs[0].start, 0);
        assert!(!specs[0].hard_start);
        assert_eq!(specs[1].index, 1);
        assert!(!specs[1].hard_start);
        assert_eq!(specs[1].start, specs[0].end);

        let tail = chunker.finish(&audio).expect("expected audible tail chunk");
        assert_eq!(tail.index, 2);
        assert!(!tail.hard_start);
        assert_eq!(tail.start, specs[1].end);
        assert_eq!(tail.end, audio.len());
    }

    #[test]
    fn fifty_second_continuous_speech_emits_hard_cut_at_45s_with_overlap() {
        let (audio, specs, chunker) = feed_parts(&[speech(50.0)]);
        assert_eq!(specs.len(), 1);
        assert_eq!(specs[0].index, 0);
        assert!(!specs[0].hard_start);
        let cut_secs = specs[0].end as f64 / SR;
        assert!(cut_secs >= 43.0 && cut_secs <= 45.1, "cut_secs={cut_secs}");

        let tail = chunker.finish(&audio).expect("expected tail after hard cut");
        assert_eq!(tail.index, 1);
        assert!(tail.hard_start);
        assert_eq!(specs[0].end - tail.start, (OVERLAP_SECS * SR) as usize);
        assert_eq!(tail.end, audio.len());
    }

    #[test]
    fn silent_tail_after_soft_cut_returns_none_on_finish() {
        let (audio, specs, chunker) = feed_parts(&[quiet(0.3), speech(26.0), quiet(3.0)]);
        assert_eq!(specs.len(), 1);
        assert!(chunker.finish(&audio).is_none());
    }

    #[test]
    fn stitch_drops_hard_cut_overlap_and_joins_pauses() {
        // Chunk 0 -> Chunk 1: hard cut (overlap dropped, pause 0.0)
        // Chunk 1 -> Chunk 2: long pause 1.5s (keeps trailing sentence mark)
        let texts = vec![
            "我觉得短句的时候比".to_string(),
            "的时候比 Typeless 要快一点。".to_string(),
            "后面这一句是停顿之后说的。".to_string(),
        ];
        let hard_starts = vec![false, true, false];
        let pauses = vec![Some(0.0), Some(1.5)];
        let joined = stitch_chunks(&texts, &hard_starts, &pauses);
        assert_eq!(
            joined,
            "我觉得短句的时候比Typeless 要快一点。后面这一句是停顿之后说的。"
        );
    }

    #[test]
    fn offline_split_keeps_short_and_splits_over_50s() {
        let short = speech(49.0);
        let (chunks, pauses) = split_offline_samples(&short, SR);
        assert_eq!(chunks.len(), 1);
        assert_eq!(chunks[0], ChunkSpec { index: 0, start: 0, end: short.len(), hard_start: false });
        assert!(pauses.is_empty());

        let long: Vec<f32> = [quiet(0.3), speech(28.0), quiet(0.8), speech(28.0)].concat();
        let (chunks, pauses) = split_offline_samples(&long, SR);
        assert_eq!(chunks.len(), 2);
        assert!(!chunks[0].hard_start);
        assert!(!chunks[1].hard_start);
        assert_eq!(chunks[0].end, chunks[1].start);
        assert_eq!(chunks[1].end, long.len());
        assert_eq!(pauses.len(), 1);
    }
}
