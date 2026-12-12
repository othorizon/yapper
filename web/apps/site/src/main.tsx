import { useLayoutEffect, useRef, useState, type CSSProperties } from 'react'
import { createRoot } from 'react-dom/client'
import fawn from '../../../../assets/brand/fawn/profile.svg'
import { camera, chapters, chapterAt, ease, en, end } from './story'
import { Wave, Voice } from './Wave'
import './style.css'
import { Scenes } from './Scenes'
import { Footer } from './Footer'

function Film() {
  const film = useRef<HTMLElement>(null)
  const [view, setView] = useState(() => camera(innerWidth, innerHeight, 0))
  useLayoutEffect(() => {
    const article = film.current!
    const scene = article.firstElementChild!
    const seek = () => {
      const rect = article.getBoundingClientRect()
      const frame = scene.getBoundingClientRect()
      const p = end * Math.max(0, Math.min(1, (frame.top - rect.top) / (rect.height - frame.height)))
      setView(camera(frame.width, frame.height, p))
    }
    const observer = new ResizeObserver(seek)
    observer.observe(scene)
    document.addEventListener('scroll', seek, { capture: true, passive: true })
    seek()
    return () => {
      observer.disconnect()
      document.removeEventListener('scroll', seek, true)
    }
  }, [])
  const { x, y, d, p, portrait } = view
  const step = chapterAt(p)
  return (
    <main ref={film}>
      <div
        className={'stage' + (portrait ? ' portrait' : '')}
        style={
          {
            '--x': x * 100 + '%',
            '--y': y * 100 + '%',
            '--d': d + 'px',
            '--progress': p / end,
          } as CSSProperties
        }
      >
        <Wave view={view} />
        <Voice p={p} />
        <div aria-hidden="true">
          <Scenes view={view} />
        </div>
        <header>
          <div className="brand">
            <img src={fawn} alt="" />
            Yapper
          </div>
          <div className="index" aria-hidden="true">
            <span className="chapter">{step > 0 && step < 6 ? chapters[step] : null}</span>0{step + 1}
            <span>
              <i />
            </span>
            07
          </div>
        </header>
        <div
          className="intro"
          style={{ opacity: 1 - ease(0.03, 0.56, p), transform: 'translate3d(0,' + (-50 - 55 * p) + '%,0)' }}
        >
          <h1>
            {en ? (
              <>
                You speak.
                <br />
                Agents act.
              </>
            ) : (
              <>
                你只管说，
                <br />
                Agent 来做。
              </>
            )}
          </h1>
        </div>
        <p className="transcript">
          {en
            ? 'Yapper turns speech into text. Add voice notes to a snap or talk through a screen recording. Send the resulting items to your agent or a teammate’s. The project overview combines team updates, risk alerts, recommendations and daily reports.'
            : '用 Yapper 听写文字，为截图添加语音备注，或边录屏边讲解。把整理出的事项派发给自己或队友的 Agent。在项目全景中查看团队进展、风险预警、决策建议和项目日报。'}
        </p>
        <div className="scroll" aria-hidden="true" style={{ opacity: 1 - ease(0.01, 0.24, p) }}>
          {en ? 'Scroll to explore' : '向下滚动'}
          <i />
        </div>
        <Footer p={p} />
      </div>
    </main>
  )
}
document.documentElement.lang = en ? 'en' : 'zh-CN'
if (en) {
  document.title = 'Yapper · You yap. We type.'
  document.querySelector<HTMLMetaElement>('meta[name="description"]')!.content =
    'Dictate, annotate screenshots with voice notes and narrate screen recordings. Assign items to agents and follow team progress in a project overview and daily reports.'
}
createRoot(document.getElementById('root')!).render(<Film />)
