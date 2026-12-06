import XCTest
@testable import BlurtCore

final class DictationCloudChunkerTests: XCTestCase {
    let sr = 16000.0

    /// Synthetic speech: 200 Hz tone with a syllable-like envelope at −20 dBFS.
    private func speech(_ s: Double) -> [Float] {
        (0..<Int(s * sr)).map { i in
            let t = Double(i) / sr
            let env = 0.6 + 0.4 * sin(2 * .pi * 4 * t)
            return Float(0.1 * env * sin(2 * .pi * 200 * t))
        }
    }

    /// Synthetic quiet room at −60 dBFS.
    private func quiet(_ s: Double) -> [Float] {
        var g = SystemRandomNumberGenerator()
        return (0..<Int(s * sr)).map { _ in Float.random(in: -0.001...0.001, using: &g) }
    }

    private func run(_ parts: [[Float]], chunk: Int = 1600) -> ([DictationCloudChunker.ChunkSpec], DictationCloudChunker, [Float]) {
        var chunker = DictationCloudChunker(sampleRate: sr)
        let audio = parts.flatMap { $0 }
        var specs: [DictationCloudChunker.ChunkSpec] = []
        var i = 0
        while i < audio.count {
            specs += chunker.feed(Array(audio[i..<min(audio.count, i + chunk)]))
            i += chunk
        }
        return (specs, chunker, audio)
    }

    func testShortTakeUnder25sEmitsNothing() {
        let (specs, chunker, audio) = run([quiet(0.3), speech(10), quiet(0.8), speech(10)])
        XCTAssertTrue(specs.isEmpty)
        XCTAssertEqual(chunker.emitted, 0)
        XCTAssertNil(chunker.finish(audio: audio))
    }

    func testSoftCutAtPauseAfter25sAndAudibleTailOnFinish() {
        // 0.3 s room, 26 s speech, 0.8 s pause (triggers soft cut), 3 s speech tail
        let (specs, chunker, audio) = run([quiet(0.3), speech(26), quiet(0.8), speech(3)])
        XCTAssertEqual(specs.count, 1)
        XCTAssertEqual(chunker.emitted, 1)
        XCTAssertEqual(specs[0].index, 0)
        XCTAssertEqual(specs[0].start, 0)
        XCTAssertFalse(specs[0].hardStart)
        let cutSec = Double(specs[0].end) / sr
        XCTAssertGreaterThan(cutSec, 26.3)
        XCTAssertLessThan(cutSec, 27.2)

        let tail = chunker.finish(audio: audio)
        XCTAssertNotNil(tail)
        XCTAssertEqual(tail?.index, 1)
        XCTAssertEqual(tail?.start, specs[0].end)
        XCTAssertEqual(tail?.end, audio.count)
        XCTAssertEqual(tail?.hardStart, false)
    }

    func testSilentTailAfterSoftCutIsSkippedOnFinish() {
        // 0.3 s room, 26 s speech, 3 s quiet tail -> no wasted tail chunk
        let (specs, chunker, audio) = run([quiet(0.3), speech(26), quiet(3.0)])
        XCTAssertEqual(specs.count, 1)
        XCTAssertNil(chunker.finish(audio: audio))
    }

    func testVeryShortTailUnderMinTailSecondsIsSkipped() {
        // 0.3 s room, 26 s speech, 0.55 s quiet (cuts around mid-pause -> ~0.25 s quiet left),
        // then slice audio to leave only 0.1 s after the cut.
        let (specs, chunker, audio) = run([quiet(0.3), speech(26), quiet(0.8)])
        XCTAssertEqual(specs.count, 1)
        let tiny = Array(audio[0..<min(audio.count, specs[0].end + Int(0.1 * sr))])
        XCTAssertNil(chunker.finish(audio: tiny))
    }

    func testHardCutAt45sSetsOverlapAndHardStartOnNextChunk() {
        // 50 s of continuous speech without any pause -> hard cut near 45 s, next chunk overlaps 0.8 s
        let (specs, chunker, audio) = run([quiet(0.3), speech(50)])
        XCTAssertEqual(specs.count, 1)
        XCTAssertEqual(specs[0].index, 0)
        XCTAssertFalse(specs[0].hardStart)
        let cutSec = Double(specs[0].end) / sr
        XCTAssertLessThanOrEqual(cutSec, 45.5)
        XCTAssertGreaterThanOrEqual(cutSec, 42.5)

        let tail = chunker.finish(audio: audio)
        XCTAssertNotNil(tail)
        XCTAssertEqual(tail?.index, 1)
        XCTAssertEqual(tail?.hardStart, true)
        XCTAssertEqual(specs[0].end - (tail?.start ?? 0), Int(DictationCloudChunker.overlapSeconds * sr))
        XCTAssertEqual(tail?.end, audio.count)
    }

    func testStitchDropsOverlapOnHardStartAndJoinsWithPauses() {
        let stitchedHard = DictationCloudChunker.stitch(
            texts: ["我们今天讨论一下发布计划", "讨论一下发布计划，然后下周一上线。"],
            hardStarts: [false, true],
            pauses: [0.0]
        )
        XCTAssertEqual(stitchedHard, "我们今天讨论一下发布计划然后下周一上线。")

        let stitchedSoft = DictationCloudChunker.stitch(
            texts: ["第一段说完了。", "第二段接着说。"],
            hardStarts: [false, false],
            pauses: [1.5]
        )
        XCTAssertEqual(stitchedSoft, "第一段说完了。第二段接着说。")
    }
}
