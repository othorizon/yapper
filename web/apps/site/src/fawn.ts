import { MASCOT, registerPeepSheets } from '@blurt/icons/mascot'
import hello from '../../../packages/icons/peep/l-hello.webp'
import idle from '../../../packages/icons/peep/l-idle.webp'
import '@blurt/icons/mascot.css'

registerPeepSheets('l', { hello, idle })

// The first idle frame supplies the colour of each arriving particle.
const { square, cell } = MASCOT.tiers.l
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
