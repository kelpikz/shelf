// The wall of books, and the books that leave it. No drawing here.
// Units: one shelf row is 1 high. See shaders.js for the axes.

export const DEPTH = 0.72;
const BASE = 0.5;       // plinth height
const BOARD = 0.1;
const TAU = Math.PI * 2;

const { sin, cos, abs, min, max, hypot, exp, PI, random } = Math;
const rand = (a, b) => a + (b - a) * random();
const clamp = (v, a, b) => min(b, max(a, v));
const ease = t => t * t * (3 - 2 * t);

// --- Digits -------------------------------------------------------------

// u and v go from 0 to 1. v = 0 is the top.
function inZero(u, v, stroke) {
  const x = abs(u * 2 - 1), y = abs(v * 2 - 1);
  const outer = x ** 3.2 + y ** 3.2;
  const ix = x / (1 - stroke * 2), iy = y / (1 - stroke * 1.55);
  return outer < 1.02 && ix ** 3 + iy ** 3 > 1;
}

function inFour(u, v) {
  if (v > 0.6 && v < 0.8) return true;                 // bar
  if (u > 0.56 && u < 0.86) return true;               // stem
  const edge = 0.52 - v * 0.86;                        // diagonal
  return v <= 0.6 && u > edge && u < edge + 0.29;
}

const inGlyph = (glyph, u, v) => glyph === '0' ? inZero(u, v, 0.29) : inFour(u, v);

function isOpen(d, x, y) {
  const u = (x - d.x) / d.width, v = 1 - (y - BASE - d.row) / d.rows;
  return u > 0 && u < 1 && v > 0 && v < 1 && inGlyph(d.glyph, u, v);
}

// Open spans [x0, x1] of one row, cut from the digit at the row centre.
function spans(inside, x, width) {
  const n = 240, out = [];
  let start = -1;
  for (let i = 0; i <= n; i++) {
    const on = i < n && inside((i + 0.5) / n);
    if (on && start < 0) start = i;
    if (!on && start >= 0) {
      out.push([x + (start / n) * width, x + (i / n) * width]);
      start = -1;
    }
  }
  return out;
}

// --- Layout -------------------------------------------------------------

export function makeLayout(aspect) {
  const stacked = aspect < 0.85;
  const rows = stacked ? 8 : 10;
  const width = stacked ? 12.6 : 8;
  const first = 2;                            // rows of books below the digits
  const digits = ['4', '0', '4'].map((glyph, i) => ({
    glyph, width, rows,
    x: stacked ? -width / 2 : (i - 1) * 10 - width / 2,
    row: stacked ? first + (2 - i) * (rows + 1) : first,
  }));
  const bottom = BASE + first;
  const top = stacked ? bottom + rows * 3 + 2 : bottom + rows;

  // The frame is a rectangle on the wall plane.
  const height = stacked ? max(41, (width + 5) / aspect) : max(23, 32.5 / aspect);
  const spare = height - (stacked ? 41 : 23);
  const y0 = (stacked ? -10 : -8.2) - spare * 0.45;
  const frame = { x0: -height * aspect / 2, x1: height * aspect / 2, y0, y1: y0 + height };

  const wallW = max(frame.x1 + 5, 26);
  const wallRows = Math.ceil(max(frame.y1, top) + 4);
  return {
    stacked, digits, frame, bottom, top,
    centre: (bottom + top) / 2,
    pitch: stacked ? 13.6 : 10,
    wall: { half: wallW, rows: wallRows, height: BASE + wallRows },
    eye: { x: 0, y: stacked ? 3.4 : 2.7, z: stacked ? 40 : 34 },
    lamp: stacked ? { x: 0, y: top + 11, z: -12 } : { x: 0, y: 15.5, z: -12 },
  };
}

// --- Wall ---------------------------------------------------------------

// Instance layout: pos 3, size 3, seed, lean, material, present.
export const STRIDE = 10;
const BOOK = 0, PLANK = 1, PANEL = 3;

export function buildWall(layout) {
  const { half, rows } = layout.wall;
  const slots = [];
  const planks = [];
  const add = (x, y, z, w, h, d, material) => planks.push([x, y, z, w, h, d, random(), 0, material, 1]);

  // Uprights stand between the digits.
  const uprights = [];
  for (let x = -layout.pitch / 2; x > -half - layout.pitch; x -= layout.pitch) uprights.unshift(x);
  for (let x = layout.pitch / 2; x < half + layout.pitch; x += layout.pitch) uprights.push(x);
  for (const x of uprights) add(x, 0, 0.05, 0.2, BASE + rows, DEPTH + 0.06, PLANK);
  for (let r = 0; r <= rows; r++) add(0, BASE + r - BOARD, 0.02, half * 2 + 20, BOARD, DEPTH + 0.03, PLANK);
  add(0, 0, 0.16, half * 2 + 20, BASE - BOARD, DEPTH, PLANK);

  let run = 0, series = null;
  const shape = () => {
    // Some books are volumes of one series: same cloth, same height.
    if (run-- > 0) return series;
    const h = rand(0.58, 0.84), one = { w: rand(0.13, 0.36), h, d: rand(0.5, DEPTH - 0.04), seed: rand(1, 900) };
    if (random() < 0.2) { series = { ...one, w: rand(0.15, 0.26) }; run = Math.floor(rand(2, 7)); }
    return one;
  };
  const fill = (x0, x1, y, open, leanEnd) => {
    let end = x1;
    if (leanEnd && x1 - x0 > 1.6 && random() < 0.55) {
      const w = rand(0.15, 0.24), h = rand(0.66, 0.8), a = rand(0.12, 0.3);
      const need = w * cos(a) + h * sin(a) + 0.02;
      const s = leanEnd;                               // 1: opening on the right
      const cx = s > 0 ? x1 - w / 2 * cos(a) : x0 + w / 2 * cos(a);
      slots.push({ x: cx, y: y + w / 2 * sin(a), w, h, d: 0.6, seed: rand(1, 900), lean: a * s, px: s > 0 ? x1 - need / 2 : x0 + need / 2, pw: need, py: y, open });
      if (s > 0) end = x1 - need; else x0 += need;
    }
    const books = [];
    let sum = 0;
    while (sum < end - x0) { const b = shape(); books.push(b); sum += b.w; }
    const k = (end - x0) / sum;
    let x = x0;
    for (const b of books) {
      const w = b.w * k;
      slots.push({ x: x + w / 2, y, w: w * 0.965, h: b.h, d: b.d, seed: b.seed, lean: 0, px: x + w / 2, pw: w, py: y, open });
      x += w;
    }
  };

  for (let r = 0; r < rows; r++) {
    const y = BASE + r;
    const cuts = [];
    for (const d of layout.digits) {
      const v = (d.row + d.rows - 1 - r + 0.5) / d.rows;
      if (v < 0 || v > 1) continue;
      cuts.push(...spans(u => inGlyph(d.glyph, u, v), d.x, d.width));
    }
    cuts.sort((a, b) => a[0] - b[0]);
    for (let i = 0; i + 1 < uprights.length; i++) {
      const x0 = uprights[i] + 0.1, x1 = uprights[i + 1] - 0.1;
      let x = x0;
      for (const [a, b] of cuts) {
        if (a < x0 || b > x1) continue;
        if (a - x > 0.1) fill(x, a, y, false, random() < 0.8 ? 1 : 0);
        fill(a, b, y, true, 0);
        x = b;
      }
      if (x1 - x > 0.1) fill(x, x1, y, false, x > x0 ? -1 : 0);
    }
  }

  // Panels first, then books, then planks. The window texture has no depth test.
  const count = slots.length * 2 + planks.length;
  const data = new Float32Array(count * STRIDE);
  slots.forEach((s, i) => {
    s.index = i;
    data.set([s.px, s.py, -DEPTH - 0.01, s.pw + 0.01, 1 - BOARD, 0.02, s.seed, 0, PANEL, 1], i * STRIDE);
    data.set([s.x, s.y, 0, s.w, s.h, s.d, s.seed, s.lean, BOOK, 1], (slots.length + i) * STRIDE);
  });
  planks.forEach((p, i) => data.set(p, (slots.length * 2 + i) * STRIDE));
  return { slots, data, count };
}

export function setPresent(wall, slot, on) {
  wall.data[slot.index * STRIDE + 9] = on;
  wall.data[(wall.slots.length + slot.index) * STRIDE + 9] = on;
  wall.dirty = true;
}

// --- Flight -------------------------------------------------------------

const SHELVED = 0, LEAVING = 1, FLYING = 2, HOMING = 3, DOCKING = 4, GONE = 5;
const LEAVE_TIME = 0.62, DOCK_TIME = 1.15;

function quatFromAxes(x, y, z) {
  const t = x[0] + y[1] + z[2];
  if (t > 0) { const s = Math.sqrt(t + 1) * 2; return [(y[2] - z[1]) / s, (z[0] - x[2]) / s, (x[1] - y[0]) / s, s / 4]; }
  if (x[0] > y[1] && x[0] > z[2]) { const s = Math.sqrt(1 + x[0] - y[1] - z[2]) * 2; return [s / 4, (y[0] + x[1]) / s, (z[0] + x[2]) / s, (y[2] - z[1]) / s]; }
  if (y[1] > z[2]) { const s = Math.sqrt(1 + y[1] - x[0] - z[2]) * 2; return [(y[0] + x[1]) / s, s / 4, (z[1] + y[2]) / s, (z[0] - x[2]) / s]; }
  const s = Math.sqrt(1 + z[2] - x[0] - y[1]) * 2; return [(z[0] + x[2]) / s, (z[1] + y[2]) / s, s / 4, (x[1] - y[0]) / s];
}

function nlerp(a, b, t) {
  const s = a[0] * b[0] + a[1] * b[1] + a[2] * b[2] + a[3] * b[3] < 0 ? -1 : 1;
  const q = a.map((v, i) => v + (b[i] * s - v) * t), l = hypot(...q) || 1;
  return q.map(v => v / l);
}

const cross = (a, b) => [a[1] * b[2] - a[2] * b[1], a[2] * b[0] - a[0] * b[2], a[0] * b[1] - a[1] * b[0]];
const unit = a => { const l = hypot(...a) || 1; return a.map(v => v / l); };

// Spine along the flight path, turned to a three-quarter view so both wings show.
function flightPose(vel, bank) {
  const y = unit([vel[0], vel[1] * 0.45, vel[2] + (vel[2] < 0 ? -0.9 : 0.9) * abs(vel[0])]);
  const up = [bank, 1, -0.3];
  const k = up[0] * y[0] + up[1] * y[1] + up[2] * y[2];
  const z = unit(up.map((v, i) => v - y[i] * k));
  return quatFromAxes(cross(y, z), y, z);
}

export class Flock {
  constructor(layout, wall) {
    this.layout = layout;
    this.wall = wall;
    this.birds = [];
    this.time = 0;
  }

  // The digits empty in a wave from one book.
  openDigits(startAt) {
    const open = this.wall.slots.filter(s => s.open);
    const c = this.layout.centre;
    const seedBook = open.reduce((a, b) => hypot(b.x + 0.2, b.y - c - 2) < hypot(a.x + 0.2, a.y - c - 2) ? b : a);
    const residents = this.layout.stacked ? 26 : 54;
    open.sort(() => random() - 0.5);
    open.forEach((s, i) => {
      const far = hypot(s.x - seedBook.x, (s.y - seedBook.y) * 0.8);
      const delay = s === seedBook ? 0 : 0.95 + far * 0.13 + rand(0, 0.55);
      this.release(s, startAt + delay, { stays: i < residents, returns: false });
    });
  }

  release(slot, delay, { stays = false, returns = true } = {}) {
    if (slot.bird && slot.bird.state !== GONE) return;
    slot.bird = {
      slot, stays, returns, state: SHELVED, at: this.time + delay, t: 0,
      pos: [slot.x, slot.y + slot.h / 2, 0], vel: [0, 0, 0], q: [0, 0, 0, 1],
      open: 0, bend: 0, bank: 0,
      phase: rand(0, TAU), rate: rand(1.9, 3.1) * (0.8 / slot.h) ** 0.5,
      lag: rand(0, 1) ** 1.4 * 1.9, off: [rand(-1, 1) * 1.6, (rand(-1, 1) + rand(-1, 1)) * 1.1, rand(-1, 1) * 1.8],
      life: stays ? Infinity : rand(1.2, 4.2), home: rand(6, 11),
      seed: rand(0, 100),
    };
    this.birds.push(slot.bird);
  }

  // Books near a point take off. They come back later.
  startle(x, y, radius = 1.7) {
    const hit = this.wall.slots
      .filter(s => hypot(s.x - x, (s.y + s.h / 2 - y) * 0.95) < radius * rand(0.7, 1.1))
      .slice(0, 70);
    for (const s of hit) this.release(s, hypot(s.x - x, s.y + s.h / 2 - y) * 0.16 + rand(0, 0.12));
    // Birds in the air near that point turn away.
    for (const b of this.birds) {
      const d = hypot(b.pos[0] - x, b.pos[1] - y);
      if (b.state === FLYING && d < 5) { b.vel[0] += (b.pos[0] - x) / (d + 0.5) * 6; b.vel[1] += 3; b.vel[2] += 3; }
    }
    return hit.length;
  }

  step(dt) {
    this.time += dt;
    for (const b of this.birds) this.move(b, dt);
    this.birds = this.birds.filter(b => b.state !== GONE);
  }

  move(b, dt) {
    const { slot, pos, vel } = b;
    const { frame, centre } = this.layout;
    b.t += dt;
    switch (b.state) {
      case SHELVED:
        if (this.time < b.at) return;
        b.state = LEAVING; b.t = 0;
        setPresent(this.wall, slot, 0);
        break;
      case LEAVING: {
        const k = clamp(b.t / LEAVE_TIME, 0, 1);
        pos[2] = (DEPTH + 0.75) * k * k * (1.7 - 0.7 * k);
        pos[0] = slot.x + sin(k * 21 + b.seed) * 0.02 * (1 - k);
        if (k < 1) break;
        vel[0] = rand(-0.8, 0.8); vel[1] = rand(-0.6, 0.6); vel[2] = 3.4;
        b.state = FLYING; b.t = 0;
        break;
      }
      case FLYING: case HOMING: {
        // One flock: each book follows a point on the same slow loop.
        const s = this.time * 0.36 - b.lag, w = this.time * 0.9 + b.seed;
        const far = this.layout.stacked ? 7 : min(frame.x1 * 0.72, 15);
        const goal = [
          sin(s) * far + b.off[0] + sin(w) * 0.5,
          centre + 1.2 + sin(s * 2 + 0.7) * (this.layout.stacked ? 9 : 3.6) + b.off[1] + cos(w * 1.3) * 0.5,
          8 + cos(s) * 5.5 + b.off[2],
        ];
        let want = goal.map((g, i) => (g - pos[i]) * 1.1);
        const speed = hypot(...want), limit = min(9, max(2.5, speed)) / (speed || 1);
        want = want.map(v => v * limit);
        if (b.state === FLYING && b.t > b.life) {       // up and out of the frame
          want[0] += 1.5; want[1] = 7; want[2] = 0.4;
          if (pos[1] > frame.y1 + 4 && !b.returns) { b.state = GONE; return; }
        }
        if (b.returns && b.state === FLYING && b.t > b.home) { b.state = HOMING; b.t = 0; }
        let hold = 1.5;
        if (b.state === HOMING) {
          const d = [slot.x - pos[0], slot.y + slot.h / 2 - pos[1], 3.2 - pos[2]], l = hypot(...d);
          const v = min(8, 1.4 + l * 1.5);
          want = d.map(q => q / l * v); hold = 3.2;
          if (l < 0.9) { b.state = DOCKING; b.t = 0; b.from = [...pos]; b.fromVel = [...vel]; b.fromQ = b.q; b.fromOpen = b.open; break; }
        }
        if (pos[2] < 2) want[2] += (2 - pos[2]) * 4;
        if (pos[1] < 1.6) want[1] += (1.6 - pos[1]) * 5;
        const old = vel[0];
        for (let i = 0; i < 3; i++) { vel[i] += (want[i] - vel[i]) * min(1, dt * hold); pos[i] += vel[i] * dt; }
        b.bank += (clamp((vel[0] - old) / dt * 0.09, -0.8, 0.8) - b.bank) * min(1, dt * 5);
        const climb = clamp(0.62 + vel[1] * 0.16, 0.25, 1.25);
        b.phase += dt * TAU * b.rate * (0.6 + climb * 0.55);
        const free = b.state === FLYING ? ease(clamp(b.t / 0.55, 0, 1)) : 1;
        b.open = free * (1.9 + sin(b.phase) * 0.78 * climb);
        b.bend = free * (-0.12 - cos(b.phase) * 0.7 * climb);
        b.q = nlerp(b.q, flightPose(vel, b.bank), min(1, dt * (b.t < 0.5 && b.state === FLYING ? 4 : 9)));
        break;
      }
      case DOCKING: {
        const k = clamp(b.t / DOCK_TIME, 0, 1), k2 = k * k, k3 = k2 * k, T = DOCK_TIME;
        const end = [slot.x, slot.y + slot.h / 2, 0], endVel = [0, 0, -1.6];
        for (let i = 0; i < 3; i++)
          pos[i] = (2 * k3 - 3 * k2 + 1) * b.from[i] + (k3 - 2 * k2 + k) * T * b.fromVel[i]
                 + (3 * k2 - 2 * k3) * end[i] + (k3 - k2) * T * endVel[i];
        const turn = ease(clamp(k / 0.62, 0, 1));
        b.q = nlerp(b.fromQ, [0, 0, sin(slot.lean / 2), cos(slot.lean / 2)], turn);
        b.open = b.fromOpen * (1 - turn); b.bend *= 1 - turn;
        if (k >= 1) { b.state = GONE; setPresent(this.wall, slot, 1); }
      }
    }
  }

  // Instance layout: pos 3, quat 4, size 3, hinge, bend, seed.
  write(out) {
    let n = 0;
    for (const b of this.birds) {
      if (b.state === SHELVED || (n + 1) * 13 > out.length) continue;
      const s = b.slot;
      out.set([...b.pos, ...b.q, s.w, s.h, s.d, b.open, b.bend, s.seed], n++ * 13);
    }
    return n;
  }
}

// --- Person -------------------------------------------------------------

export class Person {
  constructor(layout) {
    this.x = layout.stacked ? 3 : 7;
    this.z = 12;
    this.layout = layout;
    this.goal = this.x;
    this.height = 1.9;
    this.stride = 0; this.walk = 0; this.facing = 1; this.speed = 0;
  }
  // Find a place near x where light from the lamp reaches the person.
  seekLight(x, lamp) {
    const { digits, frame, lamp: { z } } = this.layout;
    const k = -z / (this.z - z), edge = min(15, frame.x1 * (this.layout.stacked ? 0.5 : 0.62));
    let best = -Infinity;
    for (let i = -40; i <= 40; i++) {
      const at = i / 40 * edge;
      let lit = 0;
      for (const h of [0.2, 0.7, 1.2, 1.7]) for (const side of [-0.35, 0, 0.35]) {
        const qx = lamp.x + (at + side - lamp.x) * k, qy = lamp.y + (h - lamp.y) * k;
        if (digits.some(d => isOpen(d, qx, qy))) lit++;
      }
      const score = lit * 0.5 - abs(at - x) * 0.55 - abs(at - this.x) * 0.12;
      if (score > best) { best = score; this.goal = at; }
    }
  }
  step(dt) {
    const d = this.goal - this.x;
    const want = abs(d) > (this.walk > 0.1 ? 0.12 : 1.6) ? clamp(d * 1.4, -1.25, 1.25) : 0;
    this.speed += (want - this.speed) * min(1, dt * 4);
    this.x += this.speed * dt;
    this.walk += (min(1, abs(this.speed) * 1.3) - this.walk) * min(1, dt * 6);
    if (abs(this.speed) > 0.05) this.facing = this.speed < 0 ? -1 : 1;
    this.stride += dt * abs(this.speed) * 5.4;
  }
}

// --- Meshes and tables --------------------------------------------------

export function boxMesh() {
  const v = [];
  const face = (n, a, b, c, d) => { for (const p of [a, b, c, a, c, d]) v.push(...p, ...n); };
  const [l, r, b, t, f, k] = [-0.5, 0.5, 0, 1, 0, -1];
  face([0, 0, 1], [l, b, f], [r, b, f], [r, t, f], [l, t, f]);
  face([0, 0, -1], [r, b, k], [l, b, k], [l, t, k], [r, t, k]);
  face([-1, 0, 0], [l, b, k], [l, b, f], [l, t, f], [l, t, k]);
  face([1, 0, 0], [r, b, f], [r, b, k], [r, t, k], [r, t, f]);
  face([0, 1, 0], [l, t, f], [r, t, f], [r, t, k], [l, t, k]);
  face([0, -1, 0], [l, b, k], [r, b, k], [r, b, f], [l, b, f]);
  return new Float32Array(v);
}

export function bookMesh() {
  const v = [], N = 6;
  const quad = (face, side, a, b, c, d) => { for (const p of [a, b, c, a, c, d]) v.push(...p, side, face); };
  for (const s of [-1, 1]) {
    for (let i = 0; i < N; i++) {
      const a = i / N, b = (i + 1) / N;
      quad(0, s, [a, 0, 0], [b, 0, 0], [b, 1, 0], [a, 1, 0]);
      quad(1, s, [a, 0, 1], [b, 0, 1], [b, 1, 1], [a, 1, 1]);
      quad(2, s, [a, 0, 0], [b, 0, 0], [b, 0, 1], [a, 0, 1]);
      quad(2, s, [a, 1, 0], [b, 1, 0], [b, 1, 1], [a, 1, 1]);
    }
    quad(2, s, [1, 0, 0], [1, 1, 0], [1, 1, 1], [1, 0, 1]);
    quad(3, s, [0, 0, 0], [0, 1, 0], [0, 1, 1], [0, 0, 1]);
    for (let leaf = 4; leaf < 7; leaf++) for (let i = 0; i < N; i++)
      quad(leaf, s, [i / N * 0.95, 0.03, 1], [(i + 1) / N * 0.95, 0.03, 1], [(i + 1) / N * 0.95, 0.97, 1], [i / N * 0.95, 0.97, 1]);
  }
  return new Float32Array(v);
}

// Inks from the reference posters, mixed in OKLab. The strip repeats.
export function paletteTexels(size = 256) {
  const inks = ['#1a14a0', '#1668f0', '#9fe4f2', '#ffe25a', '#ff9420', '#ff3f2b', '#f2218c', '#7a22cc'];
  const lin = v => v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
  const lab = inks.map(h => {
    const [r, g, b] = [1, 3, 5].map(i => lin(parseInt(h.slice(i, i + 2), 16) / 255));
    const l = Math.cbrt(0.4122214708 * r + 0.5363325363 * g + 0.0514459929 * b);
    const m = Math.cbrt(0.2119034982 * r + 0.6806995451 * g + 0.1073969566 * b);
    const s = Math.cbrt(0.0883024619 * r + 0.2817188376 * g + 0.6299787005 * b);
    return [0.2104542553 * l + 0.793617785 * m - 0.0040720468 * s, 1.9779984951 * l - 2.428592205 * m + 0.4505937099 * s, 0.0259040371 * l + 0.7827717662 * m - 0.808675766 * s];
  });
  const out = new Float32Array(size * 4);
  for (let i = 0; i < size; i++) {
    const p = i / size * lab.length, k = Math.floor(p), t = ease(p - k);
    const [L, a, b] = lab[k].map((v, j) => v + (lab[(k + 1) % lab.length][j] - v) * t);
    const l = (L + 0.3963377774 * a + 0.2158037573 * b) ** 3;
    const m = (L - 0.1055613458 * a - 0.0638541728 * b) ** 3;
    const s = (L - 0.0894841775 * a - 1.291485548 * b) ** 3;
    out.set([4.0767416621 * l - 3.3077115913 * m + 0.2309699292 * s, -1.2684380046 * l + 2.6097574011 * m - 0.3413193965 * s, -0.0041960863 * l - 0.7034186147 * m + 1.707614701 * s, 1].map(v => max(0, v)), i * 4);
  }
  return out;
}

// Smooth noise that tiles in 3D.
export function noiseTexels(size = 32, cells = 8) {
  // Fixed seed: the colours of the light are composed, not random.
  let seed = 404;
  const g = new Float32Array(cells ** 3).map(() => (seed = seed * 48271 % 2147483647) / 2147483647);
  const at = (x, y, z) => g[((z % cells) * cells + (y % cells)) * cells + (x % cells)];
  const out = new Uint8Array(size ** 3);
  const mix = (a, b, t) => a + (b - a) * t;
  for (let z = 0, i = 0; z < size; z++) for (let y = 0; y < size; y++) for (let x = 0; x < size; x++, i++) {
    const [fx, fy, fz] = [x, y, z].map(v => v / size * cells), [X, Y, Z] = [fx, fy, fz].map(Math.floor);
    const [tx, ty, tz] = [ease(fx - X), ease(fy - Y), ease(fz - Z)];
    out[i] = 255 * mix(
      mix(mix(at(X, Y, Z), at(X + 1, Y, Z), tx), mix(at(X, Y + 1, Z), at(X + 1, Y + 1, Z), tx), ty),
      mix(mix(at(X, Y, Z + 1), at(X + 1, Y, Z + 1), tx), mix(at(X, Y + 1, Z + 1), at(X + 1, Y + 1, Z + 1), tx), ty), tz);
  }
  return out;
}
