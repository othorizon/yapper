import { ease } from './story'

// Afterglow. Four beats per bar at 80 BPM. The top voice changes on the
// second pass while the bass and the arpeggio hold the harmony together.
const beat = 60 / 80
const chords = [
  [38, 45, 54, 61, 64],
  [37, 45, 52, 59, 64],
  [42, 49, 57, 59, 64],
  [40, 47, 52, 57, 61],
  [35, 42, 50, 57, 61],
  [38, 45, 54, 61, 64],
  [33, 45, 52, 59, 61],
  [40, 47, 56, 59, 66],
]
const melody = [
  [76, 0, 73, 0],
  [71, 0, 0, 69],
  [0, 73, 76, 0],
  [0, 0, 71, 0],
  [69, 0, 66, 0],
  [0, 0, 69, 73],
  [71, 0, 0, 0],
  [68, 0, 0, 0],
  [0, 73, 76, 0],
  [81, 0, 0, 76],
  [78, 0, 73, 0],
  [71, 0, 69, 0],
  [0, 66, 0, 69],
  [73, 0, 0, 0],
  [76, 0, 71, 0],
  [0, 68, 71, 0],
]

export function createScore() {
  const ctx = new AudioContext({ latencyHint: 'playback' })
  const master = ctx.createGain()
  const pulse = ctx.createGain()
  const mix = ctx.createGain()
  const tone = ctx.createBiquadFilter()
  master.gain.value = pulse.gain.value = 0
  tone.frequency.value = 1100
  tone.Q.value = 0.1
  pulse.connect(mix)
  mix.connect(tone).connect(master).connect(ctx.destination)

  // Dotted echoes return on opposite sides. The feedback decays between phrases.
  for (const side of [-1, 1]) {
    const delay = ctx.createDelay()
    const send = ctx.createGain()
    const pan = ctx.createStereoPanner()
    delay.delayTime.value = beat * (side < 0 ? 0.75 : 1)
    send.gain.value = 0.23
    pan.pan.value = side * 0.8
    mix.connect(delay).connect(send).connect(pan).connect(tone)
    send.connect(delay)
  }

  const keys = ctx.createPeriodicWave(new Float32Array(5), new Float32Array([0, 1, 0.27, 0.09, 0.025]))
  function note(midi: number, at: number, level: number, attack: number, length: number, bus = mix, cents = 0) {
    const voice = ctx.createOscillator()
    const envelope = ctx.createGain()
    if (attack < 0.1) voice.setPeriodicWave(keys)
    voice.frequency.value = 440 * 2 ** ((midi - 69) / 12)
    voice.detune.value = cents
    envelope.gain.setValueAtTime(0, at)
    envelope.gain.linearRampToValueAtTime(level, at + attack)
    envelope.gain.exponentialRampToValueAtTime(0.0001, at + length)
    voice.connect(envelope).connect(bus)
    voice.start(at)
    voice.stop(at + length)
  }

  function playBeat(index: number, at: number) {
    const bar = Math.floor(index / 4)
    const chord = chords[bar % chords.length]
    const step = index % 4
    if (!step) {
      note(chord[0], at, 0.18, 0.17, 4.8)
      for (const pitch of chord.slice(1)) {
        note(pitch, at, 0.063, 0.48, 6.4, mix, -4)
        note(pitch, at, 0.054, 0.86, 6.8, mix, 4)
      }
    }
    const high = melody[bar % melody.length][step]
    if (high) note(high, at + (step === 3 ? beat / 2 : 0), 0.128, 0.025, 3.5)
    note(chord[[1, 3, 2, 4][step]] + 12, at, 0.066, 0.026, 1.55, pulse)
    note(chord[[2, 4, 3, 2][step]] + 12, at + beat / 2, 0.042, 0.014, 1.15, pulse)
  }

  let index = 0
  let next = 0
  let enabled = false
  let clock: number | undefined
  let sleep: number | undefined
  function schedule() {
    next = Math.max(next, ctx.currentTime + 0.025)
    while (next < ctx.currentTime + 0.45) {
      playBeat(index++, next)
      next += beat
    }
  }
  async function sync() {
    window.clearTimeout(sleep)
    window.clearInterval(clock)
    const audible = enabled && !document.hidden
    if (audible) {
      await ctx.resume()
      if (!enabled || document.hidden || ctx.state === 'closed') return
      window.clearInterval(clock)
      schedule()
      clock = window.setInterval(schedule, 120)
    }
    master.gain.setTargetAtTime(audible ? 0.58 : 0, ctx.currentTime, audible ? 0.16 : 0.025)
    if (!audible) sleep = window.setTimeout(() => void ctx.suspend(), 160)
  }
  return {
    scene(p: number) {
      // Keep time independent of the scroll direction. Bring in the pulse
      // with the record and let it recede as the team view disperses.
      const intensity = ease(1.3, 2.6, p) * (1 - ease(5.4, 6.56, p))
      pulse.gain.setTargetAtTime(intensity, ctx.currentTime, 0.32)
      tone.frequency.setTargetAtTime(1100 + intensity * 1450, ctx.currentTime, 0.4)
    },
    play(on: boolean) {
      enabled = on
      return sync()
    },
    visibility: sync,
    dispose() {
      enabled = false
      window.clearTimeout(sleep)
      window.clearInterval(clock)
      void ctx.close()
    },
  }
}
