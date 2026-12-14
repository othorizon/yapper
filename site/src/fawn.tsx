import { useLayoutEffect, useRef } from 'react'
import hello from './assets/hello.webp'
import idle from './assets/idle.webp'

// Each sheet has 45 frames in a 10 × 5 grid. The extra border gives the fawn room to hop.
const square = 192
const cell = 230
const columns = 10
const frames = 45
const rows = Math.ceil(frames / columns)

export function Fawn({ size }: { size: number }) {
  const ref = useRef<HTMLSpanElement>(null)
  useLayoutEffect(() => {
    const el = ref.current!
    const reduced = matchMedia('(prefers-reduced-motion: reduce)')
    el.style.setProperty('--bleed', `${((cell - square) / (2 * square)) * 100}%`)
    el.style.setProperty('--grid', `${columns * 100}% ${rows * 100}%`)
    let animation = 0

    function play() {
      cancelAnimationFrame(animation)
      if (reduced.matches) {
        el.style.setProperty('--sheet', `url("${idle}")`)
        el.style.setProperty('--frame', '0% 0%')
        return
      }

      let greeting = true
      let start = performance.now()
      let shown = -1
      el.style.setProperty('--sheet', `url("${hello}")`)

      function tick(now: number) {
        const fps = greeting ? 30 : 15
        let frame = Math.floor((Math.max(0, now - start) * fps) / 1000)
        if (frame >= frames) {
          // Greet once, then leave a short pause between blinks.
          start = now + (greeting ? 0 : Math.random() * 2000)
          if (greeting) el.style.setProperty('--sheet', `url("${idle}")`)
          greeting = false
          frame = 0
        }
        if (frame !== shown) {
          const x = ((frame % columns) * 100) / (columns - 1)
          const y = (Math.floor(frame / columns) * 100) / (rows - 1)
          el.style.setProperty('--frame', `${x}% ${y}%`)
          shown = frame
        }
        animation = requestAnimationFrame(tick)
      }
      tick(start)
    }
    play()
    reduced.addEventListener('change', play)
    return () => {
      cancelAnimationFrame(animation)
      reduced.removeEventListener('change', play)
    }
  }, [])

  return <span ref={ref} className="mascot" aria-hidden="true" style={{ width: size, height: size }} />
}

// The first idle frame supplies the colour of each arriving particle.
const sheet = new Image()
sheet.src = idle

export function fawnTexture(gl: WebGLRenderingContext) {
  const texture = gl.createTexture()
  gl.bindTexture(gl.TEXTURE_2D, texture)
  gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR)
  gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE)
  gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE)
  gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, 1, 1, 0, gl.RGBA, gl.UNSIGNED_BYTE, null)
  let ready = false
  return {
    prepare() {
      if (ready || !sheet.naturalWidth) return ready
      const canvas = document.createElement('canvas')
      canvas.width = canvas.height = square
      const inset = (cell - square) / 2
      canvas.getContext('2d')!.drawImage(sheet, inset, inset, square, square, 0, 0, square, square)
      gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, canvas)
      ready = true
      return true
    },
    destroy: () => gl.deleteTexture(texture),
  }
}
