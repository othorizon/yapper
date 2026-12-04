"""blurt sounds: the cues a take plays (Capture/Dictation/DictationSound.swift), all synthesized (no recordings).

    python3 assets/sounds/build.py            # write the outputs
    python3 assets/sounds/build.py --check    # exit 1 if an output is stale (tests run this)

Sources
  the fawn's call one young deer's "you↗": a voiced syllable rising 600 → 900 Hz as the mouth opens (three formants
                  over a band-limited glottal source, a little breath and a fawn's flutter). 2026-12-04: the mascot is
                  a deer now; the founder picked it over a bell, a bell with a call, and two-beat calls that copied
                  the old peep (docs/design/dictation.md, Sounds). It replaced Peep's peep (two chirps, 2.5 → 4 kHz)
  the peck        two clicks of filtered noise (blurt-media/film/audio/mix.py peck())

Outputs (skills/blurt/recorder/macos/Sources/BlurtApp/Resources/Sounds, 48 kHz 16-bit mono WAV; record.py copies them
into Blurt.app; the same three in apps/desktop/src-tauri/sounds for the Windows / Linux app)
  start.wav    the fawn's call: listening has started, talk now
  stop.wav     the double peck: the take is done, the words are on their way
  cancel.wav   one softer, darker peck: the take was thrown away

Outputs for the Windows app's recordings (apps/desktop/src-tauri/sounds; the Mac plays macOS's own Pop and Submarine
there, which can't ship with the app — docs/design/windows-parity/recording.md §3.4, §6.1)
  rec-tick.wav   a short pop, once a second of the countdown (the Mac's Pop)
  rec-done.wav   a low round bloop: the take is saved (the Mac's Submarine)

Standard library only, seeded: the same bytes on every run.
"""
from __future__ import annotations

import math
import random
import struct
import sys
import wave
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
OUT = ROOT / "skills/blurt/recorder/macos/Sources/BlurtApp/Resources/Sounds"
WIN = ROOT / "apps/desktop/src-tauri/sounds"
SR = 48000
# the call's peak; at this level its loudest 400 ms reads −26.6 LUFS (ffmpeg ebur128, the clip padded to 0.6 s), the
# same as the peep it replaced
START_PEAK_DB = -16.7


def encode(x: list[float]) -> bytes:
    import io
    b = io.BytesIO()
    with wave.open(b, "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(SR)
        w.writeframes(struct.pack(f"<{len(x)}h", *(max(-32767, min(32767, round(s * 32767))) for s in x)))
    return b.getvalue()


def onepole(x: list[float], hz: float) -> list[float]:
    """Low-pass."""
    a = 1 - math.exp(-2 * math.pi * hz / SR)
    y, out = 0.0, []
    for s in x:
        y += a * (s - y)
        out.append(y)
    return out


def hp(x: list[float], hz: float) -> list[float]:
    lo = onepole(x, hz)
    return [s - l for s, l in zip(x, lo)]


def fade(x: list[float], inn: float, out: float) -> list[float]:
    n, a, b = len(x), int(inn * SR), int(out * SR)
    return [s * min(1.0, i / a if a else 1.0, (n - i) / b if b else 1.0) for i, s in enumerate(x)]


def norm(x: list[float], peak_db: float) -> list[float]:
    m = max(abs(s) for s in x) or 1.0
    g = 10 ** (peak_db / 20) / m
    return [s * g for s in x]


def smoothstep(u: float) -> float:
    u = max(0.0, min(1.0, u))
    return u * u * (3 - 2 * u)


def curve(pts: list[tuple[float, float]], u: float) -> float:
    """Eased between (u, value) points, u from 0 to 1."""
    if u <= pts[0][0]:
        return pts[0][1]
    for (u0, v0), (u1, v1) in zip(pts, pts[1:]):
        if u <= u1:
            return v0 + (v1 - v0) * smoothstep((u - u0) / max(1e-9, u1 - u0))
    return pts[-1][1]


class Formant:
    """A two-pole resonator with unity gain at its peak; centre and bandwidth may move every sample."""

    def __init__(self) -> None:
        self.y1 = self.y2 = 0.0

    def step(self, x: float, hz: float, bw: float) -> float:
        r = math.exp(-math.pi * bw / SR)
        w = 2 * math.pi * hz / SR
        g = (1 - r) * math.sqrt(max(1e-12, 1 - 2 * r * math.cos(2 * w) + r * r))
        y = g * x + 2 * r * math.cos(w) * self.y1 - r * r * self.y2
        self.y2, self.y1 = self.y1, y
        return y


def glottal(ph: float, f0: float, alpha: float = 1.26, oq: float = 0.62) -> float:
    """A voice's source: harmonics falling off as k^-alpha, none above 7.5 kHz (tapered from 6.4), unit power."""
    acc = norm2 = 0.0
    for k in range(1, int(7500 // f0) + 1):
        fk = k * f0
        a = k ** -alpha * (0.72 + 0.28 * abs(math.sin(math.pi * k * oq) / (math.pi * k * oq)))
        if fk > 6400:
            a *= 0.5 * (1 + math.cos(math.pi * (fk - 6400) / 1100))
        acc += a * math.sin(k * ph + 0.48 * (k - 1))
        norm2 += a * a
    return acc / math.sqrt(norm2)


def fawn(rng: random.Random) -> list[float]:
    """The fawn's call: one 0.19 s syllable, 600 → 900 Hz, the mouth opening (F1 0.9 → 1.4 kHz, F2 2.2 → 2.6 kHz),
    breath at the onset and a 25 Hz flutter coming in after 40 ms; 0.2 s with its edges."""
    dur, n = 0.194, round(0.194 * SR)
    f0s = [(0.0, 600.0), (0.55, 860.0), (0.80, 900.0), (1.0, 880.0)]
    f1s = [(0.0, 900.0), (0.50, 1400.0), (1.0, 1330.0)]
    f2s = [(0.0, 2200.0), (0.50, 2600.0), (1.0, 2520.0)]
    f3s = [(0.0, 3500.0), (1.0, 3550.0)]

    def unit(x: list[float]) -> list[float]:
        r = math.sqrt(sum(v * v for v in x) / len(x)) or 1.0
        return [v / r for v in x]

    breath = unit(onepole(hp([rng.gauss(0, 1) for _ in range(n)], 1400), 3800))
    jitter = unit(onepole([rng.gauss(0, 1) for _ in range(n)], 45))
    fa, fb, fc = Formant(), Formant(), Formant()
    ph = flutter = prev = 0.0
    out = []
    for i in range(n):
        t = i / SR
        u = t / (dur - 1 / SR)
        ramp = smoothstep((t - 0.040) / 0.025) if t > 0.040 else 0.0
        flutter += 2 * math.pi * 25 / SR
        fl = math.sin(flutter)
        f0 = curve(f0s, u) * (1 + ramp * 0.010 * fl + 0.003 * jitter[i])
        ph += 2 * math.pi * f0 / SR
        x = glottal(ph, f0) + 0.060 * (1 + 1.1 * math.exp(-t / 0.020)) * breath[i]
        e, prev = x - 0.55 * prev, x  # a little pre-emphasis, so the fundamental doesn't boom
        tract = (0.94 * fa.step(e, curve(f1s, u), 150) - 0.70 * fb.step(e, curve(f2s, u), 220)
                 + 0.25 * fc.step(e, curve(f3s, u), 340))
        env = 1.0
        if t < 0.016:
            env = 0.5 * (1 - math.cos(math.pi * t / 0.016))
        elif t > dur - 0.055:
            env = 0.5 * (1 - math.cos(math.pi * (dur - t) / 0.055))
        out.append((0.24 * math.sin(ph) + 0.76 * tract) * env * (1 + ramp * 0.045 * fl))
    out = hp(onepole(out, 5400), 90)
    pad = [0.0] * round(0.003 * SR)
    clip = (pad + out + [0.0] * (round(0.200 * SR) - len(pad) - n))[: round(0.200 * SR)]
    return fade(clip, 0.003, 0.010)


def peck(rng: random.Random, hits=((0.0, 1.0), (0.045, 0.55)), bright=4200.0) -> list[float]:
    """The film's peck: short bursts of decaying noise, a bright click over a low knock."""
    out = [0.0] * int((max(o for o, _ in hits) + 0.045) * SR)
    n = int(0.03 * SR)
    for o, g in hits:
        x = [rng.gauss(0, 1) * math.exp(-(i / SR) / 0.0012) for i in range(n)]
        b = [2.2 * c + 0.8 * k for c, k in zip(onepole(hp(x, 1500), bright), onepole(x, 700))]
        i = int(o * SR)
        for j, s in enumerate(b):
            out[i + j] += s * g
    return out


def pop() -> list[float]:
    """A bubble's pop: a sine swept down 1.6 → 0.6 kHz in 25 ms under a fast decay, 60 ms in all."""
    n, out, ph = int(0.06 * SR), [], 0.0
    for i in range(n):
        t = i / SR
        ph += 2 * math.pi * (600 + 1000 * math.exp(-t / 0.008)) / SR
        out.append(math.sin(ph) * math.exp(-t / 0.012) * min(1.0, t / 0.001))
    return out


def bloop() -> list[float]:
    """A low round bloop: 520 Hz settling to 470 Hz with a soft octave above that fades first, 0.6 s."""
    n, out, ph = int(0.6 * SR), [], 0.0
    for i in range(n):
        t = i / SR
        ph += 2 * math.pi * (470 + 50 * math.exp(-t / 0.05)) / SR
        out.append((math.sin(ph) * math.exp(-t / 0.16) + 0.3 * math.sin(2 * ph) * math.exp(-t / 0.06)) * min(1.0, t / 0.004))
    return out


def build_win() -> dict[str, bytes]:
    return {"rec-tick.wav": encode(norm(pop(), -12)), "rec-done.wav": encode(norm(fade(bloop(), 0.0, 0.05), -9))}


def build() -> dict[str, bytes]:
    rng = random.Random(7)
    # levels by ear-loudness, not peak: the call is a dense voice tone, a peck mostly silence around a click (≈ 25 dB
    # crest), so the call sits far under full scale and the pecks near it; the call is as loud as the peep it replaced,
    # which matched the stop peck (ITU-R BS.1770, measured with ffmpeg ebur128 on the clips)
    start = norm(fawn(random.Random(2027)), START_PEAK_DB)
    stop = norm(peck(rng), -1)
    cancel = norm(fade(peck(rng, hits=((0.0, 1.0),), bright=1800), 0.0, 0.01), -6)
    return {"start.wav": encode(start), "stop.wav": encode(stop), "cancel.wav": encode(cancel)}


def main() -> int:
    check = "--check" in sys.argv
    stale = []
    take = build()
    outputs = [(n, d, OUT / n) for n, d in take.items()] + [(n, d, WIN / n) for n, d in take.items()]
    for name, data, p in outputs + [(n, d, WIN / n) for n, d in build_win().items()]:
        if p.exists() and p.read_bytes() == data:
            continue
        if check:
            stale.append(name)
        else:
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_bytes(data)
            print(f"wrote {p.relative_to(ROOT)} ({len(data) // 1024} KB)")
    if stale:
        print("stale: " + ", ".join(stale) + " (run python3 assets/sounds/build.py)", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
