// Visible hemisphere of a dielectric ball lit by long softboxes. The exit
// normal for transmitted rays is on the opposite side of the same sphere.
precision highp float;
varying vec2 uv;
uniform float spin;

float falloff(float distance, float width) {
  float x = distance / width;
  return exp(-x*x);
}

vec3 spectrum(float position) {
  vec3 mint = vec3(.14, 1., .86);
  vec3 blue = vec3(.07, .42, 1.);
  vec3 violet = vec3(.67, .25, 1.);
  return mix(mix(mint, blue, smoothstep(-1.1,.24,position)), violet, smoothstep(-.1,1.12,position));
}

vec3 studio(vec3 ray) {
  float box = dot(ray,normalize(vec3(-.5,.83,.25)));
  float floorLight = dot(ray,normalize(vec3(.3,-.8,.65)));
  vec3 color = vec3(.06,.13,.28) * max(0.,ray.y+.2);
  color += vec3(.68,.94,1.) * (falloff(box-.85,.09) * .6 + falloff(box-.81,.024));
  color += vec3(.47,.57,1.) * falloff(floorLight-.88,.042);
  color += vec3(.25,.43,1.) * falloff(ray.y+.55,.11);
  return color;
}

void main() {
  vec2 q = uv;
  float r = length(q);
  if (r >= 1.) discard;
  float z = sqrt(1. - r*r);
  vec3 normal = vec3(q,z);
  vec3 view = vec3(0.,0.,-1.);
  vec3 entry = refract(view,normal,.725);
  vec3 farSide = normal - 2.*dot(normal,entry)*entry;
  vec3 through = refract(entry, -farSide, 1./.725);
  vec3 bounce = reflect(view,normal);
  float edge = pow(1.-z, 2.7);
  float angle = atan(q.y,q.x);
  float a = angle + .32 * sin(spin);
  float tint = dot(q, vec2(.86,-.7));
  vec3 hue = spectrum(tint);
  vec3 glass = vec3(.002,.004,.019) + hue*.009;

  // Moving caustics follow the two refracted coordinates inside the lens.
  float y = through.y + .12*sin(through.x*5.+spin) - .18*through.x;
  float u = abs(dot(through.xy, vec2(.53,.82)));
  float curl = length(vec2(through.x*.91,y)) + .06*sin(3.*a+spin);
  glass += hue * (.07 * falloff(y,.21) + .073*falloff(u,.26));
  glass += hue * (.42*falloff(curl-.83,.11) + .15*falloff(curl-.78,.02))*r*r;
  glass += vec3(.05,.26,.9) * falloff(farSide.y-.1,.105) * .28;
  float arc = .5 + .5*cos(2.*a+1.15);
  float thickness = .91 - .072*sin(a*2.+.65) - .026*cos(a*3.-spin);
  glass += hue * (.36*falloff(r-thickness,.062) + .33*falloff(r-thickness,.014)) * arc;
  glass += mix(hue,vec3(.87,.98,1.),.53)*falloff(r-thickness,.0034)*arc*.7;
  glass += studio(bounce) * (.024 + edge * .83 + .33*pow(r,6.));
  glass += hue * (.15 + .37*arc) * pow(r,7.);
  glass += vec3(.46,.8,1.) * falloff(length(q-vec2(-.48,.66)),.21)*.32;
  // A narrow line of light refracts twice through the back of the glass.
  float line = farSide.y + .17*farSide.x + .064*sin(farSide.x*7.+spin*.65) + .03;
  vec3 caustic = spectrum(q.x*1.2);
  glass += caustic*(.14*falloff(line,.18)+.23*falloff(line,.051)+.41*falloff(line,.009))*(.32+.88*r);
  float band = r + .14*sin(a+.66)+.055*cos(2.*a+1.)+.05*sin(a*3.-.3);
  float fade = smoothstep(.4,.78,r);
  glass += hue*(.47*falloff(band-.874,.037) + .45*falloff(band-.82,.006)) * fade;
  glass += vec3(.85,.92,1.) * falloff(band-.879,.003) * fade;
  float glint = .5+.5*cos(2.*a-4.1);
  glass += vec3(.93,.97,1.) * pow(glint,10.) * (falloff(r-.902,.014)+.58*falloff(r-.872,.038));
  glass += .30*vec3(.90,.94,1.)*falloff(r-.994,.006);
  glass += hue * .65*edge;
  glass += vec3(.95,.98,1.) * (falloff(r-.968,.003)*.58 + falloff(r-.997,.002)) * (.3+.7*arc);
  glass *= 1. - .51*falloff(r-.982,.009);
  glass *= 1.-.40*falloff(r-.93,.04);
  glass += vec3(.91,1.,1.)*falloff(r-.944,.006)*pow(arc,3.);
  glass *= .9;
  glass += (fract(sin(dot(gl_FragCoord.xy,vec2(12.9898,78.233)))*43758.54)-.5)*.015;
  gl_FragColor = vec4(glass, 1.);
}
