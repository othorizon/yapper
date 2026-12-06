// Streaming cloud ASR pre-upload chunker (docs/design/dictation.md §Cloud recognition):
//
// Short dictations (< 25 s) still go to Team Server as one single-shot `stage=final` request at key-up. Once a take
// passes `softSeconds` (25 s), this chunker cuts at the first real pause (`pauseSeconds` = 0.5 s) — or at
// `hardSeconds` (45 s) with `overlapSeconds` (0.8 s) overlap if there was no pause — so each completed chunk uploads
// while the user is still speaking and only the short tail remains at key-up.
//
// Pure (samples in, ChunkSpecs out; texts + hardStarts + pauses -> stitched text): DictationCloudChunkerTests.
import Foundation

public struct DictationCloudChunker {
    public static let softSeconds = 25.0
    public static let hardSeconds = 45.0
    public static let pauseSeconds = 0.5
    public static let overlapSeconds = 0.8
    public static let minTailSeconds = 0.2

    public struct ChunkSpec: Equatable {
        /// 0-based sequential chunk index within the take
        public let index: Int
        /// Inclusive start sample index in the take's audio buffer
        public let start: Int
        /// Exclusive end sample index in the take's audio buffer
        public let end: Int
        /// True when the cut before this chunk had no real pause (0.8 s audio overlap -> dropOverlap)
        public let hardStart: Bool

        public init(index: Int, start: Int, end: Int, hardStart: Bool) {
            self.index = index
            self.start = start
            self.end = end
            self.hardStart = hardStart
        }
    }

    public let sampleRate: Double
    private var seg: DictationSegmenter
    private var chunkStart = 0
    private var nextHardStart = false

    /// Number of chunks emitted so far during listening (0 = short take, single-shot at key-up).
    public private(set) var emitted = 0

    /// Pause duration (s) after each emitted cut; nil while unknown, 0 for a hard cut.
    public var pauses: [Double?] { seg.pauses }

    public init(sampleRate: Double = 16000) {
        self.sampleRate = sampleRate
        var s = DictationSegmenter(sampleRate: sampleRate)
        s.minSegment = Self.softSeconds
        s.maxSegment = Self.hardSeconds
        s.pause = Self.pauseSeconds
        s.overlap = Self.overlapSeconds
        // Over 45 s of uninterrupted speech, 2 dB/s would let the floor climb into speech itself
        // and misclassify a mid-speech hard cut as a quiet soft cut.
        s.floorRiseDBPerSec = 0.2
        self.seg = s
    }

    /// Feed mono PCM samples (−1…1); returns any chunks completed by these samples.
    public mutating func feed(_ x: [Float]) -> [ChunkSpec] {
        let cuts = seg.feed(x)
        var out: [ChunkSpec] = []
        for cut in cuts {
            guard cut.end > chunkStart else {
                chunkStart = cut.nextStart
                nextHardStart = cut.hard
                continue
            }
            let spec = ChunkSpec(index: emitted, start: chunkStart, end: cut.end, hardStart: nextHardStart)
            out.append(spec)
            emitted += 1
            chunkStart = cut.nextStart
            nextHardStart = cut.hard
        }
        return out
    }

    /// At key-up: if at least one chunk was already pre-uploaded (`emitted > 0`), return the remaining tail chunk when
    /// it is longer than `minTailSeconds` and contains speech/audible sound; otherwise nil.
    public func finish(audio: [Float]) -> ChunkSpec? {
        guard emitted > 0 else { return nil }
        let start = min(max(0, chunkStart), audio.count)
        let end = audio.count
        let minTailSamples = Int((Self.minTailSeconds * sampleRate).rounded())
        guard end - start > minTailSamples else { return nil }
        let tail = audio[start..<end]
        guard seg.pieceHasSpeech || Self.tailAudible(tail, floorDB: seg.floorDB, sampleRate: sampleRate) else {
            return nil
        }
        return ChunkSpec(index: emitted, start: start, end: end, hardStart: nextHardStart)
    }

    /// Stitch chunk transcripts in order: drop overlap words where `hardStarts[i]` is true (for i > 0), then join with
    /// DictationStitch.joinPieces using the recorded pause durations.
    public static func stitch(texts: [String], hardStarts: [Bool], pauses: [Double?]) -> String {
        var cleaned: [String] = []
        cleaned.reserveCapacity(texts.count)
        for i in 0..<texts.count {
            var t = texts[i].trimmingCharacters(in: .whitespacesAndNewlines)
            if i > 0, i < hardStarts.count, hardStarts[i], !t.isEmpty {
                t = DictationStitch.dropOverlap(previous: cleaned[i - 1], next: t)
            }
            cleaned.append(t)
        }
        return DictationStitch.joinPieces(cleaned, pauses: pauses)
    }

    /// True when the tail has at least 3 consecutive loud 20 ms frames (60 ms) above room floor + 10 dB (and > −55 dBFS),
    /// catching short final utterances that fall below DictationSegmenter's 10-frame (200 ms) threshold while ignoring
    /// room hiss and isolated clicks.
    private static func tailAudible(_ tail: ArraySlice<Float>, floorDB: Float, sampleRate: Double) -> Bool {
        let frameLen = max(1, Int((sampleRate * DictationSegmenter.frameSeconds).rounded()))
        let threshold = max(floorDB + 10, -55)
        var run = 0
        var i = tail.startIndex
        while i + frameLen <= tail.endIndex {
            let db = NoteEndpointer.level(tail[i..<(i + frameLen)])
            if db > threshold {
                run += 1
                if run >= 3 { return true }
            } else {
                run = 0
            }
            i += frameLen
        }
        return false
    }
}
