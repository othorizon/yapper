precision mediump float;
varying vec3 color;
void main() {
  vec2 p = gl_PointCoord - .5;
  float alpha = max(0.0, 1.0 - dot(p, p) * 4.0);
  gl_FragColor = vec4(color * alpha * alpha, 1.);
}
