precision highp float;
attribute vec4 point;
uniform vec2 resolution;
uniform float size;
uniform float time;
uniform float progress;
uniform vec3 ball;
uniform sampler2D fawn;
uniform vec2 logo;
varying vec3 color;

float sq(float x) { return x*x; }

void main() {
  float x = point.x * 1.04 - .02;
  float seed = point.z;
  float depth = point.y;
  float mist = step(.885,depth);
  float phase = 6.28318*mix(depth/.885, seed, mist);
  float t = time * .27 + progress * 1.7;
  float motion = sin(t + phase + x*8.);
  float hero = 1. - smoothstep(0.,.88,progress);
  float fold = smoothstep(1.22,1.94,progress);
  float split = smoothstep(3.15,4.1,progress);
  float converge = smoothstep(4.36,5.14,progress);
  float finale = smoothstep(5.7,6.55,progress);
  float pinch = exp(-25.*sq(x - ball.x));
  float amp = .088 + .088 * cos(8.*x + 1.6 + t*.71);
  float y = .52 + amp*(.65*sin(8.*x + phase*.7 + .67*motion) + .42*sin(12.*x + phase*1.1 + t*.67));
  y += .043*sin(16.*x + phase*.52 - .9*cos(t)) + .045*cos(phase*2.+x*8.+t);
  y += .024*motion + .033*(depth-.5);
  y += (seed-.5) * (.002 + .036*pow(point.w, 7.));
  y += mist*(point.w-.5)*(.69+.14*cos(t+seed*56.));
  x += mist*.012*cos(point.w*200.+t);
  float cross = smoothstep(.06,ball.x,x);
  y += hero * (.36 * (1. - cross) - .075 * smoothstep(ball.x,1.,x));
  y = mix(y,ball.y + (y-.50)*.44,pinch*hero);
  y = mix(y, .40+(y-.52)*.27, (1.-hero)*(1.-fold));
  y += fold * .065;
  float lane = floor(point.y*3.);
  y += (lane - 1.)*.19*split*(1.-converge);
  float f = mix(.38,1.,smoothstep(.25,.64,x));
  float light = mix(1., f, hero) * (1.-.45*(1.-hero)*(1.-fold));
  light *= 1.-.87*fold + .48*split;
  float hi = pow(.5+.5*sin(phase*2.+x*8.-.8*sin(t)),3.);
  float sparkle = pow(seed, 13.);
  float lit = (.20+.50*hi+sparkle*.67)*(.80+.2*sin(x*17.+phase*8.+t));
  float halo = step(point.w,.14)*(1.-mist);
  vec3 pigment = mix(vec3(.03,.92,.78),vec3(.05,.36,1.),smoothstep(.02,.65,x-.16*motion));
  pigment = mix(pigment,vec3(.62,.22,1.),smoothstep(.54,1.,x-.15*motion));
  pigment = mix(pigment,vec3(.74,.97,1.),.26*hi+.19*sparkle);

  // Turn the same points into a rotating 3D view of the project.
  vec2 pos = vec2(x,y);
  if (converge > 0.) {
    float longitude = 6.28318*point.x + t*.77 + depth * 3.;
    float latitude = 3.14159 * (depth-.5);
    vec3 sphere = vec3(cos(longitude)*cos(latitude), sin(latitude), sin(longitude)*cos(latitude));
    sphere.xy = mat2(.9,.436,-.436,.9)*sphere.xy;
    float radius = .88 + .12*sin(depth*19.+t+2.*longitude);
    radius += mist*(point.w-.5)*.44;
    radius += pow(seed,10.)*.16;
    float perspective = 2.8/(3.2-sphere.z);
    vec2 world = ball.xy + ball.z * sphere.xy * radius * perspective / resolution;
    pos = mix(pos,world,converge);
    float front = .36+.8*smoothstep(-.7,1.,sphere.z);
    light = mix(light,front*(.40+sparkle*1.43),converge);
    pigment = mix(pigment,mix(vec3(.07,.6,1.),vec3(.24,1.,.83),.5-.5*sphere.y),converge*.49);
    pos += finale * sphere.xy * (.09+seed*.16);
    light *= 1. - .54*finale;
    light *= mix(1., smoothstep(0.,.07,min(point.x,1.-point.x)),4.*converge*(1.-converge));
  }
  color = pigment * light * mix(lit,(.025+sparkle*.95)*(1.-abs(point.w-.5)*1.68),mist);
  color *= mix(1., .074, halo);
  // One stream turns into the fawn. Keep the other points in the sky.
  float dotSize = max(1.4, (1.85+.80*point.w+mist*sparkle*2.8+17.*halo)*pow(size,.7));
  if (progress > 5.8 && progress < 6.48 && logo.y > 0. && fract(point.x*37.) < .10) {
    vec4 pixel = texture2D(fawn,point.zw);
    float arrive = smoothstep(5.81+.16*point.y,6.24+.04*point.y,progress);
    float fade = 1.-smoothstep(6.29,6.48,progress);
    vec2 target = vec2(.5,logo.x/resolution.y) + (point.zw-.5)*logo.y/resolution;
    vec2 arc = vec2(sin(phase+t),cos(phase+t)) * .18;
    pos = mix(pos,target,arrive)+arc*arrive*(1.-arrive);
    color = mix(color, pixel.rgb * pixel.a * (.50+seed*.4), arrive) * fade;
    dotSize = mix(dotSize, max(1.6,2.35*sqrt(size)),arrive);
  }
  gl_Position = vec4(pos.x*2.-1.,1.-pos.y*2.,0.,1.);
  gl_PointSize = dotSize;
}
