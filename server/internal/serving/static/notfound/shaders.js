// GLSL for the 404 scene. World units: one shelf row is 1 high, the spines
// are at z = 0, the floor is y = 0, the viewer is at +z, the lamps at -z.

const HEAD = `#version 300 es
precision highp float;
precision highp int;
precision highp sampler3D;
precision highp sampler2DShadow;
`;

const COMMON = `
uniform vec3 uLamp;       // centre of the lamp row
uniform float uSpread;    // distance between lamps
uniform vec4 uWin;        // wall region in the window texture: x0, y0, 1/w, 1/h
uniform float uTime;
uniform float uPower;     // 0..1, light level

const float DEPTH = 0.72;
const int LAMPS = 7;
// Seven lamps, one per spectral band. They add up to white.
const vec3 BAND[7] = vec3[7](
  vec3(.345,.000,.010), vec3(.300,.085,.000), vec3(.200,.250,.000),
  vec3(.030,.310,.050), vec3(.000,.245,.260), vec3(.015,.100,.370),
  vec3(.110,.010,.310));

vec2 winUV(vec2 q) { return (q - uWin.xy) * uWin.zw; }

// Where the line from a lamp to p goes through the wall plane.
vec2 throughWall(vec3 p, vec3 lamp) {
  return lamp.xy + (p.xy - lamp.xy) * (-lamp.z / (p.z - lamp.z));
}
vec3 lampAt(int i) { return uLamp + vec3(float(i - 3) * uSpread, 0., 0.); }

float hash(float n) { return fract(sin(n * 127.1) * 43758.5453); }
float hash2(vec2 p) { return fract(sin(dot(p, vec2(127.1, 311.7))) * 43758.5453); }
// Interleaved gradient noise.
float ign(vec2 p) { return fract(52.9829189 * fract(dot(p, vec2(.06711056, .00583715)))); }
`;

// The light behind the wall: a slow vertical melt through the ink palette.
const FIELD = `
uniform sampler2D uPalette;
uniform sampler3D uNoise;
uniform vec3 uField;      // centre x, centre y, height of the digits
uniform vec2 uCore;       // the lamps, as seen on the wall plane
vec3 field(vec2 p) {
  vec2 c = (p - uField.xy) / uField.z;
  float t = uTime * .012;
  float a = texture(uNoise, vec3(c.x * .17 + .3, c.y * .06 - t, t * .6)).r - .5;
  float b = texture(uNoise, vec3(c.x * .62 + 3.1, c.y * .09 + t, t + .37)).r - .5;
  float u = .60 - c.y * .42 + a * .62 + b * .20 + uTime * .0035;
  vec3 ink = texture(uPalette, vec2(u, .5)).rgb;
  // Hot core where the lamps stand.
  vec2 d = c - (uCore - uField.xy) / uField.z;
  float heat = exp(-dot(d, d) * 2.2), core = exp(-dot(d, d) * 26.);
  return ink * (1.15 + 1.7 * heat) + (ink * .5 + .5) * core * 3.4;
}
`;

const SHADOW = `
uniform sampler2DShadow uShadow;
float zToDepth(float z) { return clamp(z / 40. + .05, 0., 1.); }
float castShadow(vec3 p) {
  return texture(uShadow, vec3(winUV(throughWall(p, uLamp)), zToDepth(p.z) - .004));
}
`;

const FULLSCREEN = HEAD + `
out vec2 vUV;
void main() {
  vec2 p = vec2(float((gl_VertexID << 1) & 2), float(gl_VertexID & 2));
  vUV = p;
  gl_Position = vec4(p * 2. - 1., 0., 1.);
}`;

const PROJECT = `
uniform mat4 uVP;
uniform int uPass;        // 0 view, 1 mirrored view, 2 window texture, 3 shadow map
vec4 project(vec3 p) {
  if (uPass == 0) return uVP * vec4(p, 1.);
  if (uPass == 1) return uVP * vec4(p.x, -p.y, p.z, 1.);
  vec2 uv = uPass == 2 ? winUV(p.xy) : winUV(throughWall(p, uLamp));
  return vec4(uv * 2. - 1., uPass == 2 ? 0. : clamp(p.z / 40. + .05, 0., 1.) * 2. - 1., 1.);
}
`;

const CLOTH = `
// Bookcloth: oxblood, bottle green, navy, tobacco, black, sand, rust, plum.
vec3 cloth(float seed) {
  float k = hash(seed * 7.31) * 8.;
  vec3 c = vec3(.30, .045, .04);
  if (k > 1.) c = vec3(.035, .16, .11);
  if (k > 2.) c = vec3(.04, .075, .24);
  if (k > 3.) c = vec3(.27, .145, .055);
  if (k > 4.) c = vec3(.05, .05, .055);
  if (k > 5.) c = vec3(.50, .41, .27);
  if (k > 6.) c = vec3(.42, .115, .03);
  if (k > 7.) c = vec3(.17, .05, .16);
  return c * (.75 + .5 * hash(seed * 3.7));
}
`;

// Wall: books, boards, uprights, and the smoked panel behind each book.
export const wallVS = HEAD + COMMON + PROJECT + `
layout(location = 0) in vec3 aCorner;   // unit box, x -.5...5, y 0..1, z -1..0
layout(location = 1) in vec3 aNormal;
layout(location = 2) in vec3 iPos;      // bottom centre of the front face
layout(location = 3) in vec3 iSize;
layout(location = 4) in vec4 iMisc;     // seed, lean, material, present
uniform vec3 uPointer;                  // x, y on the wall, strength
out vec3 vWorld; out vec3 vNormal; out vec3 vLocal;
flat out vec2 vMisc; flat out vec2 vSize;
void main() {
  vec3 p = aCorner * iSize * step(.5, iMisc.w);
  float s = sin(iMisc.y), c = cos(iMisc.y);
  mat2 lean = mat2(c, s, -s, c);
  p.xy = lean * p.xy;
  p += iPos;
  if (iMisc.z < .5) {
    // Books near the pointer come out a little.
    vec2 d = iPos.xy + vec2(0., iSize.y * .5) - uPointer.xy;
    p.z += uPointer.z * exp(-dot(d, d) * .55) * (.22 + .34 * hash(iMisc.x));
    p.z -= .10 * hash(iMisc.x + 4.);
  }
  vWorld = p;
  vNormal = vec3(lean * aNormal.xy, aNormal.z);
  vLocal = vec3(aCorner.x + .5, aCorner.y, -aCorner.z);
  vMisc = vec2(iMisc.x, iMisc.z);
  vSize = iSize.xy;
  gl_Position = project(p);
}`;

export const wallFS = HEAD + COMMON + FIELD + CLOTH + `
in vec3 vWorld; in vec3 vNormal; in vec3 vLocal;
flat in vec2 vMisc; flat in vec2 vSize;
uniform int uPass;
uniform sampler2D uWindow;
out vec4 o;

// Light that comes round the edge of an opening.
vec3 glowAt(vec2 p, float lod) { return textureLod(uWindow, winUV(p), lod).rgb; }

void main() {
  float seed = vMisc.x;
  bool book = vMisc.y < .5, panel = vMisc.y > 2.5;
  if (panel) { o = vec4(field(vWorld.xy) * .035 * uPower, 1.); return; }
  if (uPass == 2) { o = vec4(0., 0., 0., 1.); return; }
  if (uPass == 1 && vWorld.y < 0.) discard;

  vec3 N = normalize(vNormal);
  vec3 albedo; float gilt = 0.;
  bool front = vNormal.z > .5;
  if (book) {
    albedo = cloth(seed);
    if (front) {
      float u = vLocal.x * 2. - 1., v = vLocal.y;
      N = normalize(vec3(u * .85, 0., 1.));
      float px = fwidth(v) * .7 + .002;
      float kind = hash(seed * 1.9);
      #define LINE(y, h) (smoothstep(h + px, h - px, abs(v - (y))))
      if (kind < .45) {
        gilt = max(LINE(.10, .008), LINE(.90, .008));
        gilt = max(gilt, max(LINE(.135, .004), LINE(.865, .004)));
      } else if (kind < .75) {
        float label = LINE(.72, .085);
        albedo = mix(albedo, vec3(.035, .03, .03), label * .85);
        gilt = max(LINE(.81, .005), LINE(.63, .005));
        gilt = max(gilt, .8 * LINE(.735, .014) * step(abs(u), .5));
        gilt = max(gilt, .6 * LINE(.695, .008) * step(abs(u), .3));
      } else {
        float w = smoothstep(.30, .22, abs(u)) * step(.32, v) * step(v, .80);
        gilt = w * .7 * step(.35, hash2(vec2(floor(v * 46.), seed)));
        gilt = max(gilt, LINE(.16, .014) * step(abs(u), .42));
      }
      // Wear at the head and the tail of the spine.
      albedo *= 1. + .5 * smoothstep(.035, .0, min(v, 1. - v));
      albedo *= .55 + .45 * sqrt(max(0., 1. - u * u));
    } else {
      albedo = abs(vNormal.y) > .5 ? vec3(.46, .41, .33) : albedo;
    }
  } else {
    albedo = vec3(.085, .075, .07);
  }

  // Soft light in front of the wall: haze that glows near an opening, and
  // colour that bounces up from the floor.
  vec2 w = vWorld.xy;
  vec3 near = glowAt(w, 4.2), wide = glowAt(w, 6.0);
  vec3 left = glowAt(w - vec2(.9, 0.), 4.6), right = glowAt(w + vec2(.9, 0.), 4.6);
  vec3 light = near * .10 + wide * .20;
  light += (left * max(0., -N.x) + right * max(0., N.x)) * .75;
  vec3 floorGlow = glowAt(vec2(w.x * .8, uField.y - uField.z * .2), 7.) * uPower;
  light += floorGlow * exp(-w.y * .30) * (.55 + .45 * max(0., -N.y));
  light += vec3(.010, .014, .026) * (.6 + .5 * N.y);
  vec3 col = albedo * light;
  col += gilt * vec3(1., .74, .38) * (light * .85 + near * .25);

  if (!front) {
    // Faces inside an opening get the light directly.
    vec3 open = glowAt(w + N.xy * .14, 1.5);
    float inside = clamp(vLocal.z, 0., 1.);
    vec3 L = normalize(uLamp - vWorld);
    col += albedo * open * (.35 + 1.1 * max(0., dot(N, L))) * mix(.18, 2.3, inside * inside);
  } else if (book) {
    // A thin bright edge where the back light grazes the cloth.
    float edge = smoothstep(.80, 1., abs(vLocal.x * 2. - 1.));
    vec3 open = glowAt(w + vec2(sign(vLocal.x - .5) * .16, 0.), 1.5);
    col += open * edge * (albedo * .55 + .02);
  }
  o = vec4(col, 1.);
}`;

// The bright field behind the wall, full screen.
export const fieldFS = HEAD + COMMON + FIELD + `
in vec2 vUV; out vec4 o;
uniform vec4 uRect;       // far plane rectangle, or the wall region
void main() { o = vec4(field(mix(uRect.xy, uRect.zw, vUV)) * uPower, 1.); }`;

export const fullscreenVS = FULLSCREEN;

// A flying book: two hinged halves. The spine is the body, the covers are wings.
export const bookVS = HEAD + COMMON + PROJECT + `
layout(location = 0) in vec4 aPart;     // along the wing, along the spine, thickness, side
layout(location = 1) in float aFace;    // 0 cover, 1 page, 2 page edge, 3 spine, 4+ loose leaf
layout(location = 2) in vec3 iPos;
layout(location = 3) in vec4 iQuat;
layout(location = 4) in vec3 iSize;     // thickness, height, depth
layout(location = 5) in vec3 iPose;     // hinge angle, bend, seed
out vec3 vWorld; out vec3 vNormal; out vec2 vCoord;
flat out float vSeed; flat out int vFace;
vec3 spin(vec4 q, vec3 v) { return v + 2. * cross(q.xyz, cross(q.xyz, v) + q.w * v); }
void main() {
  float a = aPart.x, s = aPart.w;
  float hinge = iPose.x, bend = iPose.y, leaf = aFace - 3.;
  if (leaf > .5) {
    // Leaves hang between the covers and follow late.
    hinge = iPose.x * (1. - .20 * leaf) - iPose.y * .22 * leaf;
    bend = iPose.y * (1. + .45 * leaf) + .22 * leaf * min(1., iPose.x);
  }
  float mid = hinge + bend * a * .5, tip = hinge + bend * a;
  vec2 along = vec2(s * sin(mid), -cos(mid));
  vec2 outer = vec2(s * cos(tip), sin(tip));
  vec2 xz = along * a * iSize.z + outer * iSize.x * mix(.5, .26, min(1., iPose.x)) * (1. - aPart.z);
  vec3 p = vec3(xz.x, (aPart.y - .5) * iSize.y, xz.y);
  vec3 n = vec3(outer.x, 0., outer.y);
  if (aFace > .5 && aFace < 1.5) n = -n;
  if (aFace > 1.5 && aFace < 2.5) n = a > .99 ? vec3(along.x, 0., along.y) : vec3(0., sign(aPart.y - .5), 0.);
  if (aFace > 2.5 && aFace < 3.5) n = vec3(-along.x, 0., -along.y);
  vWorld = iPos + spin(iQuat, p);
  vNormal = spin(iQuat, n);
  vCoord = vec2(a, aPart.y);
  vSeed = iPose.z;
  vFace = int(aFace + .5);
  gl_Position = project(vWorld);
}`;

export const bookFS = HEAD + COMMON + CLOTH + `
in vec3 vWorld; in vec3 vNormal; in vec2 vCoord;
flat in float vSeed; flat in int vFace;
uniform int uPass; uniform vec3 uEye;
uniform sampler2D uWindow;
out vec4 o;
void main() {
  if (uPass == 3) { o = vec4(1.); return; }
  if (uPass == 1 && vWorld.y < 0.) discard;
  vec3 N = normalize(vNormal);
  vec3 albedo = cloth(vSeed);
  if (vFace == 1 || vFace > 3) {
    // Two text blocks on each page.
    float margin = step(.14, vCoord.x) * step(vCoord.x, .88) * step(.12, vCoord.y) * step(vCoord.y, .88);
    float lines = smoothstep(.35, .5, abs(fract(vCoord.y * 17.) - .5));
    albedo = vec3(.86, .80, .68) * (1. - .28 * margin * (1. - lines));
  } else if (vFace == 2) albedo = vec3(.62, .56, .45);

  vec3 L = normalize(uLamp - vWorld);
  vec2 uv = winUV(throughWall(vWorld, uLamp));
  vec3 beam = textureLod(uWindow, uv, 1.5).rgb;
  vec3 haze = textureLod(uWindow, uv, 5.).rgb;
  float lit = dot(N, L);
  // Paper lets some light through.
  float through = vFace > 3 ? .95 : vFace == 1 ? .5 : vFace == 2 ? .3 : .0;
  vec3 col = albedo * beam * (max(0., lit) * 2.2 + max(0., -lit) * through * 2.2);
  col += albedo * haze * (.30 + .15 * N.y);
  col += albedo * vec3(.004, .006, .011);
  vec3 V = normalize(uEye - vWorld);
  col += beam * pow(1. - abs(dot(N, V)), 4.) * .35;
  o = vec4(col, 1.);
}`;

// The person: a camera-facing card with a 2D distance field.
export const personVS = HEAD + COMMON + PROJECT + `
uniform vec4 uPerson;     // x, z, height, facing (-1..1, 0 = the wall)
out vec2 vP; out vec3 vWorld;
void main() {
  vec2 c = vec2(float(gl_VertexID & 1), float(gl_VertexID >> 1));
  vP = vec2(c.x * 1.2 - .6, c.y * 1.12 - .04);
  vWorld = vec3(uPerson.x + vP.x * uPerson.z, vP.y * uPerson.z, uPerson.y);
  gl_Position = project(vWorld);
}`;

export const personFS = HEAD + COMMON + `
in vec2 vP; in vec3 vWorld;
uniform vec4 uPerson; uniform float uStride; uniform float uWalk;
uniform int uPass; uniform sampler2D uWindow;
out vec4 o;
float limb(vec2 p, vec2 a, vec2 b, float ra, float rb) {
  vec2 d = b - a; float h = clamp(dot(p - a, d) / dot(d, d), 0., 1.);
  return length(p - a - d * h) - mix(ra, rb, h);
}
float join(float a, float b, float k) {
  float h = max(k - abs(a - b), 0.) / k; return min(a, b) - h * h * k * .25;
}
float leg(vec2 p, float phase, float hipX) {
  float s = sin(phase) * uWalk, lift = max(0., cos(phase)) * uWalk;
  vec2 hip = vec2(hipX * .8, .48);
  vec2 foot = vec2(hipX + s * .150, .020 + lift * .045);
  vec2 knee = mix(hip, foot, .5) + vec2(.030 * uWalk + lift * .03, 0.);
  float d = min(limb(p, hip, knee, .046, .034), limb(p, knee, foot, .034, .021));
  return min(d, limb(p, foot, foot + vec2(mix(hipX * .35, .050, uWalk), -.006), .019, .013));
}
// 1 unit high. Seen from the back when still, from the side in a walk.
float person(vec2 p) {
  float side = uWalk, breath = sin(uTime * 1.4) * .0015;
  p.y -= abs(cos(uStride)) * .010 * side;
  p.x *= uPerson.w < 0. ? -1. : 1.;
  p.x -= p.y * .035 * side;                           // lean into the walk
  float d = min(leg(p, uStride, -mix(.040, .006, side)), leg(p, uStride + 3.1416, mix(.046, .006, side)));

  // Long coat: hem below the knee, waist, chest.
  float hem = .235, y = clamp((p.y - hem) / (.80 - hem), 0., 1.);
  float swing = (sin(uStride) * .030 * side + sin(uTime * .9) * .003) * (1. - y) * (1. - y);
  float back = mix(mix(.106, .080, smoothstep(0., .62, y)), .098, smoothstep(.55, .95, y));
  float prof = mix(mix(.092, .052, smoothstep(0., .62, y)), .066, smoothstep(.55, .95, y));
  float coat = max(abs(p.x - swing) - mix(back, prof, side), max(hem - p.y, p.y - .80)) - .006;
  // Sloped shoulders, collar.
  float yoke = mix(.088, .030, side);
  coat = join(coat, limb(p, vec2(-yoke, .782 + breath), vec2(yoke, .782 + breath), .034, .034), .05);
  coat = join(coat, limb(p, vec2(0., .80), vec2(.004 * side, .860), .046, .026), .05);
  // Arms: hands in the pockets when still, a small swing in a walk.
  float arm = sin(uStride) * .085 * side;
  for (float k = -1.; k < 2.; k += 2.) {
    vec2 a = vec2(k * mix(.106, .004, side), .770 + breath);
    vec2 b = vec2(k * mix(.133, .0, side) + k * arm * .5 - .012 * side, .625);
    vec2 c = vec2(k * mix(.104, .0, side) + k * arm * 1.3 + .010 * side, .490);
    float limbs = min(limb(p, a, b, .031, .027), limb(p, b, c, .027, .021));
    coat = join(coat, limbs, .028);
  }
  d = min(d, coat);

  // Head and hair.
  vec2 h = p - vec2(.010 * side, .925);
  d = join(d, length(h * vec2(1.22, .94)) - .052, .012);
  d = min(d, length((h - vec2(-.012 * side, .010)) * vec2(1.06, 1.)) - .053);
  return d;
}
void main() {
  float d = person(vP);
  if (d > 0.) discard;
  if (uPass == 3) { o = vec4(1.); return; }
  if (uPass == 1 && vWorld.y < 0.) discard;
  vec3 beam = textureLod(uWindow, winUV(throughWall(vWorld, uLamp)), 2.5).rgb;
  float rim = smoothstep(-.0075, 0., d);
  o = vec4(vec3(.004, .005, .008) + beam * rim * .42 * smoothstep(.2, .9, vP.y), 1.);
}`;

export const floorVS = HEAD + COMMON + `
uniform mat4 uVP;
out vec3 vWorld;
void main() {
  vec2 c = vec2(float(gl_VertexID & 1), float(gl_VertexID >> 1));
  vWorld = vec3(mix(-90., 90., c.x), 0., mix(0., 33., c.y));
  gl_Position = uVP * vec4(vWorld, 1.);
}`;

// Polished black stone: a mirror image, plus the light that falls on it.
export const floorFS = HEAD + COMMON + SHADOW + `
in vec3 vWorld;
uniform sampler2D uWindow; uniform sampler2D uMirror; uniform sampler3D uNoise;
uniform vec2 uRes; uniform vec3 uEye; uniform float uBaseline;
out vec4 o;
void main() {
  const float TILE = 3.;
  vec2 cell = floor(vec2(vWorld.x / TILE + .5, vWorld.z / TILE));
  vec2 f = vec2(fract(vWorld.x / TILE + .5), fract(vWorld.z / TILE));
  vec2 w = fwidth(vec2(vWorld.x, vWorld.z) / TILE);
  vec2 g = min(f, 1. - f);
  float joint = max(smoothstep(.006 + w.x, .006, g.x) * min(1., .012 / w.x),
                    smoothstep(.006 + w.y, .006, g.y) * min(1., .012 / w.y));
  float r1 = hash2(cell), r2 = hash2(cell + 7.);
  float vein = texture(uNoise, vec3(vWorld.xz * .11, r1)).r;

  float dither = hash2(gl_FragCoord.xy + fract(uTime) * 61.);
  vec3 lit = vec3(0.);
  // Soft shadow: 16 taps on a disc that grows with the distance from the wall.
  float shade = 0., turn = dither * 6.2832, wide = .015 + vWorld.z * vWorld.z * .0004;
  vec2 at = throughWall(vWorld, uLamp);
  for (int i = 0; i < 16; i++) {
    float a = float(i) * 2.39996 + turn;
    vec2 tap = at + vec2(cos(a), sin(a)) * sqrt((float(i) + .5) / 16.) * wide;
    shade += texture(uShadow, vec3(winUV(tap), zToDepth(vWorld.z) - .004)) / 16.;
  }
  for (int i = 0; i < LAMPS; i++) {
    vec3 lamp = lampAt(i);
    vec2 q = throughWall(vWorld, lamp);
    // The book depth cuts light that comes in at an angle.
    vec2 back = lamp.xy + (vWorld.xy - lamp.xy) * ((-DEPTH - lamp.z) / (vWorld.z - lamp.z));
    float blur = 1.1 + vWorld.z * .085;
    vec3 c = min(textureLod(uWindow, winUV(q), blur).rgb, textureLod(uWindow, winUV(back), blur).rgb * 1.4);
    lit += c * BAND[i];
  }
  float fall = -uLamp.z / (vWorld.z - uLamp.z);
  vec3 L = normalize(uLamp - vWorld);
  vec3 diffuse = lit * shade * fall * L.y * (.42 + .45 * vein) * (.8 + .4 * r2);

  // Mirror: sharp at the wall, soft and stretched near the viewer.
  vec2 uv = gl_FragCoord.xy / uRes;
  float drop = max(0., uBaseline - uv.y);
  uv.x += (r1 - .5) * .010 * smoothstep(0., .2, drop);
  float len = .003 + drop * .10;
  vec3 mirror = vec3(0.); float sum = 0.;
  for (int i = 0; i < 12; i++) {
    float k = (float(i) + dither) / 12. * 2. - 1.;
    float wgt = exp(-k * k * 2.2);
    vec2 off = vec2((hash2(gl_FragCoord.yx + float(i) * 17.) - .5) * .25, k) * len;
    mirror += textureLod(uMirror, uv + off, drop * 5.).rgb * wgt; sum += wgt;
  }
  mirror /= sum;
  vec3 V = normalize(uEye - vWorld);
  float fres = .10 + .75 * pow(1. - V.y, 5.);
  vec3 col = diffuse + mirror * fres * (.75 + .5 * r2) * (.8 + .4 * vein);
  col *= 1. - joint * .75;
  col += vec3(.0016, .002, .0036);
  o = vec4(col, 1.);
}`;

// Light shafts: march the view ray, ask at each step which lamp shines there.
export const shaftFS = HEAD + COMMON + SHADOW + `
in vec2 vUV; out vec4 o;
uniform sampler2D uWindow; uniform sampler2D uDepth; uniform sampler3D uNoise;
uniform mat4 uInvVP; uniform vec3 uEye; uniform float uFrame; uniform float uHaze; uniform int uSteps;
void main() {
  float depth = texture(uDepth, vUV).r;
  vec4 h = uInvVP * vec4(vUV * 2. - 1., depth * 2. - 1., 1.);
  vec3 end = h.xyz / h.w;
  vec3 ray = end - uEye;
  // Only the air between the wall and the viewer.
  if (end.z < 0.) { end = uEye + ray * (uEye.z / -ray.z); ray = end - uEye; }
  vec3 start = uEye + ray * .06;
  ray = end - start;
  float len = length(ray);
  vec3 V = ray / len;
  float jitter = ign(gl_FragCoord.xy + 5.588238 * mod(uFrame, 64.));
  int shift = int(hash2(gl_FragCoord.xy + uFrame) * 7.);
  vec3 acc = vec3(0.);
  float n = float(uSteps);
  for (int i = 0; i < uSteps; i++) {
    float t = (float(i) + jitter) / n;
    vec3 p = start + ray * t;
    int j = (i + shift) % LAMPS;
    vec3 lamp = lampAt(j);
    vec2 q = throughWall(p, lamp);
    vec2 back = lamp.xy + (p.xy - lamp.xy) * ((-DEPTH - lamp.z) / (p.z - lamp.z));
    float lod = 1. + p.z * .07;
    vec3 c = min(textureLod(uWindow, winUV(q), lod).rgb, textureLod(uWindow, winUV(back), lod).rgb * 1.4);
    if (c.r + c.g + c.b < .002) continue;
    vec3 L = normalize(p - uLamp);
    float g = .52, mu = dot(L, -V);
    float phase = (1. - g * g) / pow(1. + g * g - 2. * g * mu, 1.5);
    float haze = texture(uNoise, p * vec3(.045, .06, .045) + vec3(uTime * .006, -uTime * .011, 0.)).r;
    haze *= .45 + 1.1 * texture(uNoise, p * vec3(.16, .13, .16) + vec3(-uTime * .013, uTime * .008, 0.)).r;
    float fall = -lamp.z / (p.z - lamp.z);
    // Clear air near the viewer. Without this a beam on the camera is a white-out.
    float air = 1. - smoothstep(.30, .78, p.z / uEye.z);
    acc += c * BAND[j] * castShadow(p) * phase * fall * air * (.10 + 1.75 * haze);
  }
  acc *= 7. / n * len * .020 * uHaze;
  // Soft limit, so the shelf stays dark next to the light.
  o = vec4(acc / (1. + .55 * max(acc.r, max(acc.g, acc.b))), 1.);
}`;

export const blurFS = HEAD + `
in vec2 vUV; out vec4 o;
uniform sampler2D uSrc; uniform sampler2D uDepth; uniform vec2 uDir;
void main() {
  float d0 = texture(uDepth, vUV).r; vec3 c = vec3(0.); float sum = 0.;
  for (int i = -4; i <= 4; i++) {
    vec2 uv = vUV + uDir * float(i);
    float w = exp(-float(i * i) * .09) * exp(-abs(texture(uDepth, uv).r - d0) * 260.);
    c += texture(uSrc, uv).rgb * w; sum += w;
  }
  o = vec4(c / sum, 1.);
}`;

export const historyFS = HEAD + `
in vec2 vUV; out vec4 o;
uniform sampler2D uSrc; uniform sampler2D uOld; uniform float uKeep;
void main() { o = vec4(mix(texture(uSrc, vUV).rgb, texture(uOld, vUV).rgb, uKeep), 1.); }`;

export const downFS = HEAD + `
in vec2 vUV; out vec4 o; uniform sampler2D uSrc; uniform vec2 uTexel;
void main() {
  vec3 c = texture(uSrc, vUV).rgb * 4.;
  c += texture(uSrc, vUV + uTexel * vec2(1., 1.)).rgb + texture(uSrc, vUV + uTexel * vec2(-1., 1.)).rgb;
  c += texture(uSrc, vUV + uTexel * vec2(1., -1.)).rgb + texture(uSrc, vUV + uTexel * vec2(-1., -1.)).rgb;
  o = vec4(min(c / 8., 40.), 1.);
}`;

export const upFS = HEAD + `
in vec2 vUV; out vec4 o; uniform sampler2D uSrc; uniform vec2 uTexel;
void main() {
  vec3 c = vec3(0.);
  for (int x = -1; x <= 1; x++) for (int y = -1; y <= 1; y++)
    c += texture(uSrc, vUV + uTexel * vec2(x, y)).rgb * float((2 - abs(x)) * (2 - abs(y)));
  o = vec4(c / 16., 1.);
}`;

export const dustVS = HEAD + COMMON + SHADOW + `
uniform mat4 uVP; uniform float uScale; uniform vec3 uBox;
uniform sampler2D uWindow;
out vec3 vCol;
void main() {
  float id = float(gl_VertexID);
  vec3 r = vec3(hash(id + .1), hash(id + .37), hash(id + .73));
  vec3 p = r * vec3(uBox.x * 2., uBox.y, uBox.z);
  p += vec3(sin(uTime * .13 + r.y * 40.), uTime * (.05 + .10 * r.x), cos(uTime * .11 + r.x * 40.)) * vec3(.9, 1., .9);
  p.y = mod(p.y, uBox.y);
  p.x -= uBox.x; p.z += 1.;
  gl_Position = uVP * vec4(p, 1.);
  vec3 c = textureLod(uWindow, winUV(throughWall(p, uLamp)), 1.).rgb * castShadow(p);
  float size = uScale * (.018 + .035 * r.z * r.z) / gl_Position.w;
  float twinkle = .35 + .65 * pow(.5 + .5 * sin(uTime * (.6 + 2. * r.y) + r.z * 60.), 3.);
  vCol = c * twinkle * .9 * min(1., size * size * .35);
  gl_PointSize = clamp(size, 1.5, 9.);
}`;

export const dustFS = HEAD + `
in vec3 vCol; out vec4 o;
void main() { float d = length(gl_PointCoord - .5); o = vec4(vCol * smoothstep(.5, .1, d), 0.); }`;

export const finalFS = HEAD + COMMON + `
in vec2 vUV; out vec4 o;
uniform sampler2D uScene; uniform sampler2D uShafts; uniform sampler2D uBloom;
uniform vec2 uRes; uniform float uFrame;
void main() {
  vec3 c = texture(uScene, vUV).rgb + texture(uShafts, vUV).rgb;
  c = mix(c, texture(uBloom, vUV).rgb, .13);
  vec2 v = vUV - vec2(.5, .52);
  c *= 1. - dot(v, v) * .75;
  // Dark lower edge, for the text.
  c *= mix(.40, 1., smoothstep(-.02, .27, vUV.y));
  c *= 1.25;
  // Less green in dim light: yellow goes to amber and not to olive.
  c.g *= mix(.66, 1., smoothstep(.0, .85, max(c.r, max(c.g, c.b))));
  // Per-channel shoulder, like overlapping inks. Keeps the colour strong.
  c = 1. - exp(-c);
  c = pow(c, vec3(1. / 2.2));
  c = mix(c, c * c * (3. - 2. * c), .28);
  // Print grain, strongest in the midtones.
  float luma = dot(c, vec3(.3, .59, .11));
  float n = hash2(gl_FragCoord.xy + fract(uFrame * .137) * 311.) + hash2(gl_FragCoord.yx + fract(uFrame * .271) * 173.) - 1.;
  c += n * (.014 + .055 * luma * (1. - luma));
  o = vec4(c, 1.);
}`;
