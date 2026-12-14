import { useCallback, useEffect, useRef, useState } from 'react'
import { createScore } from './music'
import { en } from './story'

export function Footer({ p }: { p: number }) {
  const score = useRef<ReturnType<typeof createScore> | null>(null)
  const [mode, setMode] = useState<'ready' | 'playing' | 'paused' | 'unavailable'>('ready')
  const attempted = useRef(false)
  const position = useRef(p)
  const playing = mode === 'playing'
  const unavailable = mode === 'unavailable'

  const play = useCallback(async (on: boolean, automatic = false) => {
    try {
      const music = (score.current ??= createScore())
      music.scene(position.current)
      await music.play(on)
      if (score.current === music) setMode(on ? 'playing' : 'paused')
    } catch (error) {
      if (automatic || (error instanceof DOMException && error.name === 'NotAllowedError')) return
      score.current?.dispose()
      score.current = null
      setMode('unavailable')
    }
  }, [])

  useEffect(() => {
    position.current = p
    score.current?.scene(p)
    if (p > 0 && mode === 'ready' && !attempted.current) {
      attempted.current = true
      void play(true, true)
    }
  }, [p, mode, play])

  useEffect(() => {
    // A wheel event may leave resume() pending. Retry inside an activation
    // gesture, but never after the visitor has explicitly paused playback.
    if (mode !== 'ready') return
    const activate = (event: Event) => {
      if (!attempted.current || (event.target instanceof Element && event.target.closest('a, button'))) return
      void play(true, true)
    }
    const gestures = ['pointerup', 'touchend', 'keydown']
    for (const event of gestures) document.addEventListener(event, activate, { passive: true })
    return () => {
      for (const event of gestures) document.removeEventListener(event, activate)
    }
  }, [mode, play])

  useEffect(() => {
    const sync = () => {
      if (mode === 'playing') void score.current?.visibility().catch(() => setMode('ready'))
    }
    document.addEventListener('visibilitychange', sync)
    return () => document.removeEventListener('visibilitychange', sync)
  }, [mode])

  useEffect(
    () => () => {
      score.current?.dispose()
      score.current = null
    },
    [],
  )

  const label = playing ? (en ? 'Pause music' : '暂停音乐') : en ? 'Play music' : '播放音乐'
  return (
    <footer>
      <button
        className="music"
        onClick={() => void play(!playing)}
        disabled={unavailable}
        data-playing={playing}
      >
        <span aria-hidden="true">
          <i />
          <i />
          <i />
          <i />
          <i />
        </span>
        {unavailable ? (en ? 'Music unavailable' : '音乐暂不可用') : label}
      </button>
      <a href="https://github.com/othorizon/yapper" target="_blank" rel="noopener noreferrer">
        GitHub
        <svg viewBox="0 0 16 16" width="15" height="15" fill="none" aria-hidden="true">
          <path
            d="M3 13 13 3M4 3h9v9"
            stroke="currentColor"
            strokeWidth="1.55"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </svg>
      </a>
    </footer>
  )
}
