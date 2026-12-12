import { Icon, Mascot } from '@blurt/icons'
import { memo, type CSSProperties } from 'react'
import { ease, en, mix, tasks, unit, type Camera } from './story'
import './scenes.css'

const move = (x: number, y: number) => 'translate3d(' + x + 'px,' + y + 'px,0) translate(-50%,-50%)'

// The recording and the still use the same physical sleeve. The scene is
// scrubbed in either direction, including strokes, captions and task results.
const etchings = [
  'M88 77 C83 73 75 78 76 85 S90 94 94 86 Q98 75 83 76',
  'M4 27 L4 12 Q4 4 13 4 L28 4 M72 4 L87 4 Q96 4 96 13 L96 27',
  'M7 86 Q31 85 52 86 L48 87',
]

const Artwork = memo(function Artwork() {
  return (
    <div className="art">
      <div className="sun" />
      <div className="ridge far" />
      <div className="ridge middle" />
      <div className="ridge near" />
      <div className="grain" />
    </div>
  )
})

function Album({ index, stroke, changed }: { index: number; stroke: number; changed: number }) {
  return (
    <div
      className="sleeve"
      style={
        {
          '--round': (index === 1 ? changed * 15 : 0) + '%',
          '--font': 8.4 + (index === 2 ? changed * 3.5 : 0) + 'cqw',
          '--love': index === 0 ? changed : 0,
        } as CSSProperties
      }
    >
      <Artwork />
      <div className="credits">
        <b>Afterglow</b>
        <span>Nova Lane</span>
      </div>
      <svg className="heart" viewBox="0 0 24 24" aria-hidden="true">
        <path d="M12 21C9 18.4 2 14 2 8.1A5.3 5.3 0 0 1 12 5.5a5.3 5.3 0 0 1 10 2.6C22 14 15 18.4 12 21Z" />
      </svg>
      <svg className="ink" viewBox="0 0 100 100" aria-hidden="true">
        <path
          opacity={stroke > 0 ? 1 : 0}
          pathLength="1"
          strokeDasharray="1"
          strokeDashoffset={1 - stroke}
          d={etchings[index]}
        />
      </svg>
    </div>
  )
}

function Dictation({ p }: { p: number }) {
  const intro = ease(0.59, 1.05, p)
  const clean = ease(1.08, 1.29, p)
  const phrase = en ? 'Make the heart ' : '把收藏图标'
  const filler = en ? 'um, ' : '，嗯，'
  const verb = en ? '' : '改成'
  const ending = verb + (en ? 'coral red.' : '珊瑚红。')
  const n = Math.ceil(intro * (phrase.length + filler.length + ending.length))
  const text = (phrase + filler + ending).slice(0, n)
  const hesitation = text.slice(phrase.length, phrase.length + filler.length)
  const last = text.slice(phrase.length + filler.length)
  // Fade the filler before closing its space so the following words never cross it.
  const gap = hesitation.length * (en ? 0.53 : 0.96) * (1 - ease(0.32, 1, clean))
  return (
    <div
      className="dictation"
      style={{
        opacity: ease(0.55, 0.82, p) * (1 - ease(1.4, 1.68, p)),
        transform: 'translate(-50%,-50%) scale(' + (0.8 + 0.2 * intro) + ')',
      }}
    >
      <span>{text.slice(0, phrase.length)}</span>
      {clean < 1 && (
        <span
          className="filler"
          style={{
            width: gap + 'em',
            opacity: 1 - ease(0, 0.32, clean),
          }}
        >
          {hesitation}
        </span>
      )}
      {last.slice(0, verb.length)}
      <span style={{ color: 'color-mix(in srgb,#ff8277 ' + clean * 100 + '%,white)' }}>
        {last.slice(verb.length)}
      </span>
      <i />
    </div>
  )
}

function Vinyl({ p, size, x, y }: { p: number; size: number; x: number; y: number }) {
  const show = ease(1.38, 1.77, p)
  const hide = ease(2.33, 2.73, p)
  return (
    <div
      className="vinyl"
      style={{
        width: size,
        height: size,
        opacity: show * (1 - hide),
        transform: `${move(x, y)} scale(${1 - 0.72 * hide})
          rotateY(${36 * (1 - show) + 54 * hide}deg) rotateZ(${(p - 1.62) * 192}deg)`,
      }}
    >
      <div />
      <i />
    </div>
  )
}

const agents = en
  ? ['My Codex', 'Mia’s Claude Code', 'My Codex']
  : ['我的 Codex', 'Mia 的 Claude Code', '我的 Codex']

function Review({ view }: { view: Camera }) {
  const { p, w, h, portrait } = view
  const photo = ease(1.38, 1.96, p)
  const record = ease(2.34, 2.85, p)
  const handoff = ease(3.42, 3.94, p)
  const merge = ease(4.36, 4.99, p)
  const closeup = portrait ? Math.min(w * 0.59, h * 0.46) : Math.min(w * 0.37, h * 0.53)
  const cell = portrait ? Math.min(w * 0.56, h * 0.35) : Math.min(w * 0.258, h * 0.414)
  const finalSize = portrait ? Math.min(w * 0.235, h * 0.145) : Math.min(w * 0.208, h * 0.3)
  const reviewX = w * 0.5 - closeup * 0.22
  const reviewY = h * 0.458
  const reel = ease(2.69, 3.01, p) + ease(3.08, 3.41, p)
  const albumD = mix(mix(closeup, cell, record), finalSize, handoff)
  const disc = mix(Math.min(w, h) * 0.19, closeup * 0.958, photo)
  const stamp = unit((p - 2.48) / 1.04)
  return (
    <>
      <div className="sunlight" style={{ opacity: photo * (1 - merge) }} />
      <Vinyl
        p={p}
        x={mix(w * 0.5, reviewX + closeup * 0.565, photo)}
        y={mix(h * 0.407, reviewY, photo)}
        size={disc}
      />
      {tasks.map((task, i) => {
        const show = i === 0 ? ease(1.59, 1.94, p) : ease(2.39 + i * 0.07, 2.69 + i * 0.07, p)
        const focus = 1 - unit(Math.abs(reel - i))
        const depth = (1 - focus) * record * (1 - handoff)
        const shift = i - 1
        const reelX = w * 0.5 + (portrait ? (i - reel) * cell * 0.97 : shift * w * 0.289)
        const stackedX = portrait ? w * 0.207 : w * (0.5 + shift * 0.274)
        const stackedY = portrait ? h * (0.53 + shift * 0.203) : h * 0.412
        let x = mix(mix(reviewX, reelX, record), stackedX, handoff)
        let y = mix(mix(reviewY, h * 0.466, record), stackedY, handoff)
        x = mix(x, w * view.x, merge)
        y = mix(y, h * view.y, merge)
        const scale = (0.62 + 0.38 * show) * (1 - 0.17 * depth) * (1 - merge * 0.94)
        const turn = (1 - show) * -62 - (i === 0 ? 8 * (1 - record) : 0) + (reel - i) * depth * 19 + 86 * merge
        const tilt = (1 - record) * -4 + (1 - show) * 16 + merge * shift * 28
        const change = ease(3.98 + i * 0.055, 4.16 + i * 0.055, p)
        const draw = ease([1.92, 2.8, 3.17][i], [2.23, 3.08, 3.47][i], p)
        const style: CSSProperties = {
          width: closeup,
          height: closeup,
          opacity: show * (1 - ease(4.55, 4.95, p)) * (1 - 0.46 * depth),
          transform: `${move(x, y)} scale(${albumD / closeup}) perspective(${closeup * 3.4}px)
            rotateY(${turn}deg) rotateX(${(1 - photo) * 20}deg) rotateZ(${tilt}deg) scale(${scale})`,
        }
        const captionY = mix(h * (portrait ? 0.734 : 0.824), h * (portrait ? 0.748 : 0.794), record)
        const labelX = mix(w * 0.5, portrait ? w * 0.397 : stackedX, handoff)
        const labelY = mix(
          captionY,
          portrait ? stackedY - h * 0.019 : stackedY + finalSize * 0.5 + h * 0.065,
          handoff,
        )
        // Clear the recording caption before the sleeves rearrange into tasks.
        const spoken = ease(0.5, 0.8, focus) * (1 - ease(3.44, 3.59, p))
        const assigned = ease(3.85, 3.99, p)
        const sent = ease(3.76 + i * 0.04, 4.04 + i * 0.04, p)
        return (
          <div key={i} className="shot">
            <div className="album" style={style}>
              <Album index={i} stroke={draw * (1 - change)} changed={change} />
              {!i && (
                <div
                  className="crop"
                  style={{
                    opacity: ease(1.76, 1.98, p) * (1 - ease(2.3, 2.56, p)),
                    scale: 1.34 - 0.34 * ease(1.67, 2.04, p),
                  }}
                >
                  <i />
                  <i />
                  <i />
                  <i />
                </div>
              )}
            </div>
            <div
              className="note"
              style={{
                opacity: show * (spoken + assigned) * (1 - ease(4.38, 4.62, p)),
                transform: `translate(${labelX}px,${labelY}px)
                  translate(${-50 + (portrait ? 50 : 0) * handoff}%,-50%) scale(${1 - 0.28 * handoff})`,
                transformOrigin: portrait ? 'left center' : 'center',
              }}
            >
              <div className="phrase">
                <Icon name="waveform" size={26} />
                {task}
              </div>
              <div className="destination" style={{ opacity: sent }}>
                <span style={{ scale: '1 ' + sent }} />
                <div>
                  {change >= 0.93 ? <Icon name="check" size={19} /> : <Icon name="send" size={18} />}
                  {agents[i]}
                </div>
              </div>
            </div>
          </div>
        )
      })}
      <div className="timeline" style={{ opacity: ease(2.34, 2.56, p) * (1 - ease(3.4, 3.67, p)) }}>
        <span>
          <i />
          00:0{Math.floor(stamp * 9)}
        </span>
        <div className="track">
          <div style={{ transform: 'scaleX(' + stamp + ')' }} />
          {[0, 0.33, 0.66, 1].map((n) => (
            <i key={n} style={{ left: n * 100 + '%' }} />
          ))}
        </div>
      </div>
      <h2 className="summary" style={{ opacity: ease(3.48, 3.89, p) * (1 - ease(4.34, 4.67, p)) }}>
        {en ? 'One recording. Three items.' : '一段录屏，三条事项。'}
      </h2>
    </>
  )
}

const signals = en
  ? [
      ['Risk alert', 'Favorites can disappear offline.'],
      ['Recommendation', 'Release the player update first.'],
      ['Daily report', 'Remind Mia to retest sync tomorrow.'],
    ]
  : [
      ['风险预警', '离线收藏可能丢失'],
      ['决策建议', '先发布新版播放页'],
      ['项目日报', '提醒 Mia 明天复测同步功能'],
    ]

// The three trails end at the same moment as their matching insights.
const routes = [
  { color: '#ff9b7a', x: 69, y: 21, path: 'M12,65 Q20,16 69,21' },
  { color: '#89fbe0', x: 87, y: 56, path: 'M24,13 Q41,68 87,56' },
  { color: '#90bfff', x: 42, y: 82, path: 'M91,34 Q83,82 42,82' },
]
function insight(p: number, i: number) {
  return ease(4.79 + i * 0.17, 5.09 + i * 0.17, p)
}

function Orbits({ p }: { p: number }) {
  return (
    <svg
      className="orbits"
      viewBox="0 0 100 100"
      fill="none"
      aria-hidden="true"
      style={{
        opacity: ease(4.71, 5.04, p) * (1 - ease(5.81, 6, p)),
        transform: 'rotate(' + (p - 5.26) * 22 + 'deg)',
      }}
    >
      {routes.map(({ color, x, y, path }, i) => {
        const amount = insight(p, i)
        return (
          <g key={color} stroke={color}>
            <path
              d={path}
              pathLength="1"
              strokeWidth=".25"
              strokeDasharray="1"
              strokeDashoffset={1 - amount}
              opacity={amount * 0.69}
            />
            <g opacity={ease(0.82, 1, amount)}>
              <circle cx={x} cy={y} r="2.1" strokeWidth=".22" opacity=".5" />
              <circle
                cx={x}
                cy={y}
                r=".84"
                strokeWidth=".42"
                fill="white"
                style={{ filter: 'drop-shadow(0 0 1.6px ' + color + ')' }}
              />
            </g>
          </g>
        )
      })}
    </svg>
  )
}

function Team({ p }: { p: number }) {
  return (
    <section className="team" style={{ opacity: ease(4.65, 4.99, p) * (1 - ease(5.81, 6, p)) }}>
      <h2>{en ? 'Your project at a glance.' : '项目进展，一目了然。'}</h2>
      {signals.map(([label, detail], i) => {
        const build = insight(p, i)
        return (
          <div
            key={label}
            className="signal"
            style={{ opacity: build, transform: 'translateX(' + (1 - build) * 35 + 'px)' }}
          >
            <span>
              <Icon name={(['warning', 'lightbulb', 'bell'] as const)[i]} />
              {label}
            </span>
            {detail}
          </div>
        )
      })}
    </section>
  )
}

export function Scenes({ view }: { view: Camera }) {
  const { p } = view
  return (
    <>
      {p > 0.5 && p < 1.7 && <Dictation p={p} />}
      {p > 1.34 && p < 5 && <Review view={view} />}
      {p > 4.6 && p < 6.1 && (
        <>
          <Orbits p={p} />
          <Team p={p} />
        </>
      )}
      {p > 6.21 && (
        <div
          className="fawn"
          style={{
            top: view.logoY,
            opacity: ease(6.23, 6.45, p),
          }}
        >
          <Mascot clip="hello" then="idle" size={view.logoSize} />
        </div>
      )}
      <div
        className="finale"
        style={{
          opacity: ease(6.05, 6.48, p),
          transform: 'translateX(-50%) scale(' + mix(0.78, 1, ease(5.98, 6.56, p)) + ')',
        }}
      >
        <strong>Yapper</strong>
        <p>You yap. We type.</p>
      </div>
    </>
  )
}
