import { useLayoutEffect, useRef } from 'react'
import { fawnTexture } from './fawn'
import vertex from './wave.vert?raw'
import fragment from './wave.frag?raw'
import glass from './lens.frag?raw'
import { ease, mix, type Camera } from './story'

const quad = `
attribute vec2 vertex;
varying vec2 uv;
uniform vec2 resolution;
uniform vec3 ball;
void main() {
  uv = vertex;
  vec2 centre = vec2(ball.x, 1.-ball.y);
  gl_Position = vec4(2.*(centre + ball.z * vertex / resolution)-1., 0., 1.);
}`

function particles(columns: number, rows: number) {
  const data = new Float32Array(columns * rows * 4)
  let seed = 97271
  const random = () => (seed = (seed * 16807) % 2147483647) / 2147483647
  for (let i = 0; i < columns * rows; i++) {
    data[i * 4] = ((i % columns) + random() * 0.6) / columns
    data[i * 4 + 1] = (Math.floor(i / columns) + random() * 0.22) / rows
    data[i * 4 + 2] = random()
    data[i * 4 + 3] = random()
  }
  return data
}

function pipeline(gl: WebGLRenderingContext, vs: string, fs: string, data: Float32Array, components: number) {
  const program = gl.createProgram()!
  for (const [type, source] of [
    [gl.VERTEX_SHADER, vs],
    [gl.FRAGMENT_SHADER, fs],
  ] as const) {
    const shader = gl.createShader(type)!
    gl.shaderSource(shader, source)
    gl.compileShader(shader)
    if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS)) console.warn(gl.getShaderInfoLog(shader))
    gl.attachShader(program, shader)
    gl.deleteShader(shader)
  }
  gl.bindAttribLocation(program, 0, components === 2 ? 'vertex' : 'point')
  gl.linkProgram(program)
  if (!gl.getProgramParameter(program, gl.LINK_STATUS)) {
    gl.deleteProgram(program)
    return
  }
  const buffer = gl.createBuffer()
  gl.bindBuffer(gl.ARRAY_BUFFER, buffer)
  gl.bufferData(gl.ARRAY_BUFFER, data, gl.STATIC_DRAW)
  const uniform = (name: string) => gl.getUniformLocation(program, name)
  const resolution = uniform('resolution')
  const ball = uniform('ball')
  return {
    uniform,
    use({ w, h, x, y, d }: Camera) {
      gl.useProgram(program)
      gl.bindBuffer(gl.ARRAY_BUFFER, buffer)
      gl.vertexAttribPointer(0, components, gl.FLOAT, false, 0, 0)
      gl.uniform2f(resolution, w, h)
      gl.uniform3f(ball, x, y, d / 2)
    },
    destroy() {
      gl.deleteBuffer(buffer)
      gl.deleteProgram(program)
    },
  }
}

function mount(canvas: HTMLCanvasElement) {
  const gl = canvas.getContext('webgl', { antialias: false, alpha: false, depth: false })
  if (!gl) return
  const compact = canvas.clientWidth < 720
  const data = particles(compact ? 620 : 1050, 180)
  const wave = pipeline(gl, vertex, fragment, data, 4)
  const lens = pipeline(gl, quad, glass, new Float32Array([-1, -1, 1, -1, -1, 1, 1, 1]), 2)
  if (!wave || !lens) {
    wave?.destroy()
    lens?.destroy()
    return
  }
  const logo = wave.uniform('logo')
  const fawn = fawnTexture(gl)
  const time = wave.uniform('time')
  const progress = wave.uniform('progress')
  const size = wave.uniform('size')
  const spin = lens.uniform('spin')
  gl.enableVertexAttribArray(0)
  gl.enable(gl.BLEND)
  return {
    render(view: Camera, seconds: number) {
      const { w, h, p, crystal } = view
      const ratio = Math.min(2180 / w, 2050 / h, 2, Math.max(1.25, devicePixelRatio))
      const width = Math.round(w * ratio),
        height = Math.round(h * ratio)
      if (canvas.width !== width || canvas.height !== height) {
        canvas.width = width
        canvas.height = height
        gl.viewport(0, 0, width, height)
      }
      gl.clear(gl.COLOR_BUFFER_BIT)
      wave.use(view)
      gl.blendFunc(gl.ONE, gl.ONE)
      gl.uniform1f(progress, p)
      if (p > 5.8) gl.uniform2f(logo, view.logoY, fawn.prepare() ? view.logoSize : 0)
      gl.uniform1f(size, width / (compact ? 800 : 1410))
      gl.uniform1f(time, seconds)
      gl.drawArrays(gl.POINTS, 0, data.length / 4)
      if (crystal > 0) {
        lens.use(view)
        gl.blendColor(0, 0, 0, crystal)
        gl.blendFunc(gl.CONSTANT_ALPHA, gl.ONE_MINUS_CONSTANT_ALPHA)
        gl.uniform1f(spin, seconds * 0.19 + p * 4)
        gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4)
      }
    },
    destroy() {
      fawn.destroy()
      wave.destroy()
      lens.destroy()
    },
  }
}

export function Wave({ view }: { view: Camera }) {
  const canvas = useRef<HTMLCanvasElement>(null)
  const draw = useRef<(view: Camera) => void>(undefined)
  useLayoutEffect(() => {
    const node = canvas.current!
    const renderer = mount(node)
    if (!renderer) return
    const reduced = matchMedia('(prefers-reduced-motion: reduce)')
    let current: Camera
    let frame = 0,
      last = 0,
      seconds = 0
    function animate(now: number) {
      if (now - last >= 32) {
        if (last) seconds += Math.min(now - last, 66) / 1000
        last = now
        renderer!.render(current, seconds)
      }
      frame = requestAnimationFrame(animate)
    }
    function update() {
      cancelAnimationFrame(frame)
      last = 0
      if (draw.current && !document.hidden && !reduced.matches) frame = requestAnimationFrame(animate)
    }
    function lost() {
      cancelAnimationFrame(frame)
      draw.current = undefined
      node.classList.remove('ready')
    }
    draw.current = (next) => {
      current = next
      // An input frame replaces the next idle frame.
      last = performance.now()
      renderer.render(next, seconds)
      node.classList.add('ready')
    }
    node.addEventListener('webglcontextlost', lost)
    document.addEventListener('visibilitychange', update)
    reduced.addEventListener('change', update)
    update()
    return () => {
      lost()
      renderer.destroy()
      node.removeEventListener('webglcontextlost', lost)
      reduced.removeEventListener('change', update)
      document.removeEventListener('visibilitychange', update)
    }
  }, [])
  useLayoutEffect(() => draw.current?.(view), [view])
  return (
    <div className="light" aria-hidden="true">
      <canvas ref={canvas} />
      <Poster view={view} />
    </div>
  )
}

// Offline layers exported from the same shaders, for software-only browsers.
function Poster({ view }: { view: Camera }) {
  const { p, portrait, crystal } = view
  const pinch = ease(0, 1, p)
  const fold = ease(1.28, 1.9, p)
  const gather = ease(4.18, 5.02, p)
  const dissolve = ease(5.72, 6.6, p)
  const y = mix(portrait ? 0.12 : 0, -0.125, pinch) + 0.13 * fold
  return (
    <div className="poster">
      <div
        className="stream"
        style={{
          opacity: (1 - gather) * (1 - 0.77 * fold + 0.39 * ease(3.4, 4.1, p)),
          transform: 'translateY(' + 100 * y + '%) scaleY(' + (1 - 0.82 * pinch + 0.72 * fold) + ')',
        }}
      />
      <div
        className="globe"
        style={{
          opacity: gather * (1 - 0.7 * dissolve),
          transform: 'rotate(' + (p - 5.4) * 32 + 'deg) scale(1.32)',
        }}
      />
      <div className="bubble" style={{ opacity: crystal, transform: 'rotate(' + p * 36 + 'deg)' }} />
    </div>
  )
}

const amplitudes = [
  0.04, 0.12, 0.23, 0.09, 0.38, 0.58, 0.23, 0.48, 0.93, 0.56, 0.29, 0.68, 0.37, 0.17, 0.44, 0.81, 0.35, 0.17,
  0.27, 0.1, 0.04,
]
export function Voice({ p }: { p: number }) {
  return (
    <div aria-hidden="true" className="voice" style={{ opacity: 1 - ease(1.36, 1.76, p) }}>
      {amplitudes.map((v, i) => (
        <i key={i} style={{ height: v * (0.85 + 0.15 * Math.cos(i * 2.4 + p * 23)) * 46 + 2.4 + '%' }} />
      ))}
    </div>
  )
}
