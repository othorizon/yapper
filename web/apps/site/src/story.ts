// Units are scene positions, independent of elapsed time and scroll direction.
export const end = 6.6
export const unit = (v: number) => Math.max(0, Math.min(1, v))
export function ease(start: number, finish: number, p: number) {
  const t = unit((p - start) / (finish - start))
  return t * t * (3 - 2 * t)
}
export const mix = (a: number, b: number, t: number) => a + (b - a) * t

export const en = new URLSearchParams(location.search).get('lang') === 'en'
export const chapters = en
  ? [
      'Yapper',
      'Dictation',
      'Snap & annotate',
      'Screen recording',
      'Agent handoff',
      'Project overview',
      'Yapper',
    ]
  : ['Yapper', '语音听写', '截图备注', '录屏讲解', '派发给 Agent', '项目全景', 'Yapper']

export const tasks = en
  ? ['Make the heart coral red', 'Round the cover corners', 'Enlarge the title']
  : ['把收藏图标改成珊瑚红', '封面改成圆角', '歌名再大一点']

export function chapterAt(p: number) {
  return [0.59, 1.68, 2.53, 3.65, 4.71, 5.97].filter((at) => at <= p).length
}

export function camera(w: number, h: number, p: number) {
  const portrait = w / h < 1.09
  const dim = Math.min(w, h)
  const speak = ease(0, 0.98, p)
  const photo = ease(1.3, 2.08, p)
  const team = ease(4.12, 5.04, p)
  const end = ease(5.72, 6.56, p)
  const heroD = portrait ? Math.min(w * 0.77, h * 0.44) : Math.min(w * 0.433, h * 0.7)
  const firstX = portrait ? 0.5 : 0.715
  const firstY = portrait ? 0.594 : 0.495
  let x = mix(firstX, 0.5, speak)
  let y = mix(firstY, 0.4, speak)
  let d = mix(heroD, dim * 0.143, speak)
  x = mix(x, portrait ? 0.5 : 0.552, photo)
  y = mix(y, 0.5, photo)
  d = mix(d, dim * 0.56, photo)
  x = mix(x, portrait ? 0.5 : 0.303, team)
  y = mix(y, portrait ? 0.343 : 0.5, team)
  d = mix(d, portrait ? Math.min(w * 0.8, h * 0.43) : Math.min(w * 0.49, h * 0.767), team)
  x = mix(x, 0.5, end)
  y = mix(y, 0.5, end)
  d = mix(d, dim * 1.23, end)
  const logoSize = Math.round(Math.min(w * 0.39, h * 0.245, 192))
  const logoY = h * 0.463 - logoSize / 2
  return { w, h, p, x, y, d, portrait, logoSize, logoY, crystal: 1 - ease(1.38, 1.92, p) }
}
export type Camera = ReturnType<typeof camera>
