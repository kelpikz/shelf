// The 404 scene. Books that are not on the shelf leave a hole, and light
// comes through. Plain WebGL2, no libraries.
import * as src from './shaders.js';
import { makeLayout, buildWall, Flock, Person, STRIDE, boxMesh, bookMesh, paletteTexels, noiseTexels } from './world.js';

const root = document.documentElement;
const canvas = document.getElementById('scene');
const slip = document.getElementById('address');
if (slip) slip.textContent = location.host + decode(location.pathname);

const calm = matchMedia('(prefers-reduced-motion: reduce)');
const MAX_BIRDS = 900;

function decode(path) {
  try { return decodeURIComponent(path); } catch { return path; }
}

try {
  start();
} catch (err) {
  console.warn('404 scene:', err.message);
  still();
}

// For browsers that cannot run the scene.
function still() {
  const img = new Image();
  img.className = 'still'; img.alt = ''; img.src = '/_shelf/notfound/still.webp';
  root.classList.remove('live');
  canvas.replaceWith(img);
}

function start() {
  const gl = canvas.getContext('webgl2', { alpha: false, antialias: false, depth: false, powerPreference: 'high-performance', failIfMajorPerformanceCaveat: true });
  if (!gl || !gl.getExtension('EXT_color_buffer_float')) throw Error('WebGL2 float targets are not available');

  // --- GL helpers ---

  const program = (vs, fs) => {
    const p = gl.createProgram();
    for (const [type, text] of [[gl.VERTEX_SHADER, vs], [gl.FRAGMENT_SHADER, fs]]) {
      const s = gl.createShader(type);
      gl.shaderSource(s, text); gl.compileShader(s); gl.attachShader(p, s);
      p.log = (p.log ?? '') + (gl.getShaderInfoLog(s) ?? '');
    }
    gl.linkProgram(p);
    return p;
  };
  // Check and read the uniforms after all programs started to compile.
  const finish = p => {
    if (!gl.getProgramParameter(p, gl.LINK_STATUS)) throw Error(gl.getProgramInfoLog(p) + p.log);
    const u = {};
    for (let i = 0, n = gl.getProgramParameter(p, gl.ACTIVE_UNIFORMS); i < n; i++) {
      const info = gl.getActiveUniform(p, i);
      u[info.name] = [gl.getUniformLocation(p, info.name), info.type];
    }
    return { p, u };
  };

  const compiled = {
    wall: program(src.wallVS, src.wallFS), field: program(src.fullscreenVS, src.fieldFS),
    book: program(src.bookVS, src.bookFS), person: program(src.personVS, src.personFS),
    floor: program(src.floorVS, src.floorFS), shaft: program(src.fullscreenVS, src.shaftFS),
    blur: program(src.fullscreenVS, src.blurFS), history: program(src.fullscreenVS, src.historyFS),
    down: program(src.fullscreenVS, src.downFS), up: program(src.fullscreenVS, src.upFS),
    dust: program(src.dustVS, src.dustFS), final: program(src.fullscreenVS, src.finalFS),
  };
  const prog = Object.fromEntries(Object.entries(compiled).map(([k, p]) => [k, finish(p)]));

  // Bind a program and set its uniforms. Textures take units in order.
  const use = ({ p, u }, values) => {
    gl.useProgram(p);
    let unit = 0;
    for (const name in u) {
      const [loc, type] = u[name];
      const v = values[name] ?? shared[name];
      if (v === undefined) throw Error('missing uniform ' + name);
      switch (type) {
        case gl.FLOAT: gl.uniform1f(loc, v); break;
        case gl.INT: gl.uniform1i(loc, v); break;
        case gl.FLOAT_VEC2: gl.uniform2fv(loc, v); break;
        case gl.FLOAT_VEC3: gl.uniform3fv(loc, v); break;
        case gl.FLOAT_VEC4: gl.uniform4fv(loc, v); break;
        case gl.FLOAT_MAT4: gl.uniformMatrix4fv(loc, false, v); break;
        default:
          gl.activeTexture(gl.TEXTURE0 + unit);
          gl.bindTexture(type === gl.SAMPLER_3D ? gl.TEXTURE_3D : gl.TEXTURE_2D, v);
          gl.uniform1i(loc, unit++);
      }
    }
  };

  const texture = (w, h, format, { mips = false, filter = gl.LINEAR, compare = false } = {}) => {
    const t = gl.createTexture();
    gl.bindTexture(gl.TEXTURE_2D, t);
    gl.texStorage2D(gl.TEXTURE_2D, mips ? Math.floor(Math.log2(Math.max(w, h))) + 1 : 1, format, w, h);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, mips ? gl.LINEAR_MIPMAP_LINEAR : filter);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, filter);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
    if (compare) gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_COMPARE_MODE, gl.COMPARE_REF_TO_TEXTURE);
    return t;
  };
  const target = (w, h, { color = gl.RGBA16F, mips = false, depth = null, compare = false } = {}) => {
    const t = { w, h, fb: gl.createFramebuffer() };
    gl.bindFramebuffer(gl.FRAMEBUFFER, t.fb);
    if (color) {
      t.tex = texture(w, h, color, { mips });
      gl.framebufferTexture2D(gl.FRAMEBUFFER, gl.COLOR_ATTACHMENT0, gl.TEXTURE_2D, t.tex, 0);
    }
    if (depth) {
      t.depth = texture(w, h, gl.DEPTH_COMPONENT24, { filter: compare ? gl.LINEAR : gl.NEAREST, compare });
      gl.framebufferTexture2D(gl.FRAMEBUFFER, gl.DEPTH_ATTACHMENT, gl.TEXTURE_2D, t.depth, 0);
    }
    return t;
  };
  const multisampled = (w, h) => {
    const t = { w, h, fb: gl.createFramebuffer(), buffers: [] };
    const samples = Math.min(4, gl.getParameter(gl.MAX_SAMPLES));
    gl.bindFramebuffer(gl.FRAMEBUFFER, t.fb);
    for (const [format, slot] of [[gl.RGBA16F, gl.COLOR_ATTACHMENT0], [gl.DEPTH_COMPONENT24, gl.DEPTH_ATTACHMENT]]) {
      const b = gl.createRenderbuffer();
      gl.bindRenderbuffer(gl.RENDERBUFFER, b);
      gl.renderbufferStorageMultisample(gl.RENDERBUFFER, samples, format, w, h);
      gl.framebufferRenderbuffer(gl.FRAMEBUFFER, slot, gl.RENDERBUFFER, b);
      t.buffers.push(b);
    }
    return t;
  };
  const destroy = t => {
    if (!t) return;
    gl.deleteFramebuffer(t.fb); gl.deleteTexture(t.tex ?? null); gl.deleteTexture(t.depth ?? null);
    t.buffers?.forEach(b => gl.deleteRenderbuffer(b));
  };
  const into = (t, clear) => {
    gl.bindFramebuffer(gl.FRAMEBUFFER, t ? t.fb : null);
    gl.viewport(0, 0, t ? t.w : canvas.width, t ? t.h : canvas.height);
    if (clear) gl.clear(clear);
  };
  const fullscreen = () => { gl.bindVertexArray(empty); gl.drawArrays(gl.TRIANGLES, 0, 3); };

  const buffer = (data, usage = gl.STATIC_DRAW) => {
    const b = gl.createBuffer();
    gl.bindBuffer(gl.ARRAY_BUFFER, b); gl.bufferData(gl.ARRAY_BUFFER, data, usage);
    return b;
  };
  // attrs: [buffer, stride in floats, divisor, [location, size]...]
  const vertexArray = (...groups) => {
    const vao = gl.createVertexArray();
    gl.bindVertexArray(vao);
    for (const [b, stride, divisor, ...attrs] of groups) {
      gl.bindBuffer(gl.ARRAY_BUFFER, b);
      let offset = 0;
      for (const [loc, size] of attrs) {
        gl.enableVertexAttribArray(loc);
        gl.vertexAttribPointer(loc, size, gl.FLOAT, false, stride * 4, offset * 4);
        gl.vertexAttribDivisor(loc, divisor);
        offset += size;
      }
    }
    return vao;
  };

  // --- Static resources ---

  const empty = gl.createVertexArray();
  const box = boxMesh(), book = bookMesh();
  const birdData = new Float32Array(MAX_BIRDS * 13);
  const birdBuffer = buffer(birdData, gl.DYNAMIC_DRAW);
  const birdVAO = vertexArray([buffer(book), 5, 0, [0, 4], [1, 1]], [birdBuffer, 13, 1, [2, 3], [3, 4], [4, 3], [5, 3]]);
  const boxBuffer = buffer(box);

  const palette = gl.createTexture();
  gl.bindTexture(gl.TEXTURE_2D, palette);
  gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA16F, 256, 1, 0, gl.RGBA, gl.FLOAT, paletteTexels());
  gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
  const noise = gl.createTexture();
  gl.bindTexture(gl.TEXTURE_3D, noise);
  gl.pixelStorei(gl.UNPACK_ALIGNMENT, 1);
  gl.texImage3D(gl.TEXTURE_3D, 0, gl.R8, 32, 32, 32, 0, gl.RED, gl.UNSIGNED_BYTE, noiseTexels());
  gl.texParameteri(gl.TEXTURE_3D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);

  // --- World ---

  let layout, wall, flock, person, wallBuffer, wallVAO, window_, shadow;
  const lamp = { x: 0, y: 0 }, pointer = { x: 0, y: 0, wallX: 0, wallY: -99, hover: 0, seen: -99, on: false };
  const eye = { x: 0, y: 0 };
  const phone = matchMedia('(pointer: coarse)').matches;

  function build(next) {
    layout = next;
    wall = buildWall(layout);
    flock = new Flock(layout, wall);
    person = new Person(layout);
    lamp.x = layout.lamp.x; lamp.y = layout.lamp.y;
    eye.x = layout.eye.x; eye.y = layout.eye.y;
    gl.deleteBuffer(wallBuffer ?? null); gl.deleteVertexArray(wallVAO ?? null);
    wallBuffer = buffer(wall.data, gl.DYNAMIC_DRAW);
    wallVAO = vertexArray([boxBuffer, 6, 0, [0, 3], [1, 3]], [wallBuffer, STRIDE, 1, [2, 3], [3, 3], [4, 4]]);
    destroy(window_); destroy(shadow);
    const w = phone ? 1024 : 2048, ratio = layout.wall.height / (layout.wall.half * 2);
    const [ww, wh] = ratio > 1 ? [Math.round(w / ratio), w] : [w, Math.round(w * ratio)];
    window_ = target(ww, wh, { mips: true });
    shadow = target(ww, wh, { color: null, depth: true, compare: true });
  }

  // --- Screen targets ---

  let scale = Math.min(devicePixelRatio || 1, phone ? 1.5 : 1.75), size = [0, 0], t = {};
  function resize() {
    const w = Math.max(2, Math.round(innerWidth * scale)), h = Math.max(2, Math.round(innerHeight * scale));
    if (w === size[0] && h === size[1]) return;
    size = [w, h];
    canvas.width = w; canvas.height = h;
    const next = makeLayout(w / h);
    if (!layout || next.stacked !== layout.stacked || next.wall.half > layout.wall.half || next.wall.rows > layout.wall.rows) {
      const again = !!layout;
      build(next);
      if (again) settle(8);
    } else Object.assign(layout, { frame: next.frame });
    Object.values(t).flat().forEach(destroy);
    const [hw, hh] = [w + 1 >> 1, h + 1 >> 1];
    t = {
      msaa: multisampled(w, h), scene: target(w, h, { depth: true }),
      mirror: target(hw, hh, { mips: true, depth: true }),
      shafts: [target(hw, hh), target(hw, hh), target(hw, hh), target(hw, hh)],
      bloom: [],
    };
    for (let i = 1, bw = hw, bh = hh; i <= 6 && Math.min(bw, bh) > 8; i++, bw >>= 1, bh >>= 1) t.bloom.push(target(bw, bh));
    fresh = true;
  }

  // Off-axis projection: the wall stays still on the screen, only depth moves.
  const vp = new Float32Array(16), inv = new Float32Array(16);
  function camera() {
    const f = layout.frame, ez = layout.eye.z, near = 1, far = 120, k = near / ez;
    const l = (f.x0 - eye.x) * k, r = (f.x1 - eye.x) * k, b = (f.y0 - eye.y) * k, tp = (f.y1 - eye.y) * k;
    const A = 2 * near / (r - l), B = 2 * near / (tp - b), C = (r + l) / (r - l), D = (tp + b) / (tp - b);
    const E = -(far + near) / (far - near), F = -2 * far * near / (far - near);
    vp.set([A, 0, 0, 0, 0, B, 0, 0, C, D, E, -1, -A * eye.x - C * ez, -B * eye.y - D * ez, F - E * ez, ez]);
    // Inverse of projection * translation.
    inv.set([1 / A, 0, 0, 0, 0, 1 / B, 0, 0, eye.x / F, eye.y / F, ez / F, 1 / F,
      C / A + eye.x * E / F, D / B + eye.y * E / F, -1 + ez * E / F, E / F]);
    return f;
  }

  // --- Frame ---

  let shared = {}, frame = 0, clock = 0, power = 0, fresh = true;

  function drawSolids(pass, extra) {
    const v = { uPass: pass, uVP: vp, ...extra };
    use(prog.wall, v);
    gl.bindVertexArray(wallVAO);
    gl.drawArraysInstanced(gl.TRIANGLES, 0, 36, wall.count);
    drawMovers(pass, v);
  }
  function drawMovers(pass, v) {
    if (birds) {
      use(prog.book, v);
      gl.bindVertexArray(birdVAO);
      gl.drawArraysInstanced(gl.TRIANGLES, 0, book.length / 5, birds);
    }
    use(prog.person, v);
    gl.bindVertexArray(empty);
    gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4);
  }

  let birds = 0;
  function render() {
    const f = camera();
    const { half, height } = layout.wall;
    const { x0, x1, y0, y1 } = f;
    // The far plane behind the wall, as the camera sees it.
    const back = 1 + 5 / layout.eye.z;
    const rect = [eye.x + (x0 - eye.x) * back, eye.y + (y0 - eye.y) * back, eye.x + (x1 - eye.x) * back, eye.y + (y1 - eye.y) * back];
    const toWall = layout.eye.z / (layout.eye.z - layout.lamp.z);
    shared = {
      uLamp: [lamp.x, lamp.y, layout.lamp.z], uSpread: 0.34, uWin: [-half, 0, 0.5 / half, 1 / height],
      uTime: clock, uPower: power, uPalette: palette, uNoise: noise, uWindow: window_.tex, uShadow: shadow.depth,
      uField: [0, layout.centre, layout.stacked ? 17 : layout.top - layout.bottom],
      uCore: [eye.x + (lamp.x - eye.x) * toWall, eye.y + (lamp.y - eye.y) * toWall],
      uPointer: [pointer.wallX, pointer.wallY, pointer.hover],
      uEye: [eye.x, eye.y, layout.eye.z], uFrame: frame % 1024, uRes: size, uVP: vp, uInvVP: inv,
      uPerson: [person.x, person.z, person.height, person.facing], uStride: person.stride, uWalk: person.walk,
      uBaseline: -y0 / (y1 - y0),
    };

    if (wall.dirty) {
      gl.bindBuffer(gl.ARRAY_BUFFER, wallBuffer); gl.bufferSubData(gl.ARRAY_BUFFER, 0, wall.data);
      wall.dirty = false;
    }
    birds = flock.write(birdData);
    gl.bindBuffer(gl.ARRAY_BUFFER, birdBuffer); gl.bufferSubData(gl.ARRAY_BUFFER, 0, birdData, 0, Math.max(1, birds) * 13);

    gl.disable(gl.BLEND); gl.disable(gl.DEPTH_TEST); gl.depthMask(true);

    // 1. What the lamps see of the wall: colour where it is open.
    into(window_);
    use(prog.field, { uRect: [-half, 0, half, height] }); fullscreen();
    use(prog.wall, { uPass: 2, uVP: vp, uWindow: noiseFree });
    gl.bindVertexArray(wallVAO); gl.drawArraysInstanced(gl.TRIANGLES, 0, 36, wall.count);
    gl.bindTexture(gl.TEXTURE_2D, window_.tex); gl.generateMipmap(gl.TEXTURE_2D);

    // 2. What stands in the light: books in flight, and the person.
    gl.enable(gl.DEPTH_TEST);
    into(shadow, gl.DEPTH_BUFFER_BIT);
    drawMovers(3, { uPass: 3, uVP: vp });

    // 3. The mirrored scene for the floor.
    into(t.mirror, gl.DEPTH_BUFFER_BIT);
    gl.enable(gl.SCISSOR_TEST);
    gl.scissor(0, 0, t.mirror.w, Math.ceil(t.mirror.h * (shared.uBaseline + 0.02)));
    gl.depthMask(false); gl.disable(gl.DEPTH_TEST);
    use(prog.field, { uRect: [rect[0], -rect[1], rect[2], -rect[3]] }); fullscreen();
    gl.depthMask(true); gl.enable(gl.DEPTH_TEST);
    drawSolids(1);
    gl.disable(gl.SCISSOR_TEST);
    gl.bindTexture(gl.TEXTURE_2D, t.mirror.tex); gl.generateMipmap(gl.TEXTURE_2D);

    // 4. The scene.
    into(t.msaa, gl.DEPTH_BUFFER_BIT);
    gl.depthMask(false); gl.disable(gl.DEPTH_TEST);
    use(prog.field, { uRect: rect }); fullscreen();
    gl.depthMask(true); gl.enable(gl.DEPTH_TEST);
    drawSolids(0);
    use(prog.floor, { uMirror: t.mirror.tex });
    gl.bindVertexArray(empty); gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4);
    gl.bindFramebuffer(gl.READ_FRAMEBUFFER, t.msaa.fb);
    gl.bindFramebuffer(gl.DRAW_FRAMEBUFFER, t.scene.fb);
    gl.blitFramebuffer(0, 0, ...size, 0, 0, ...size, gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT, gl.NEAREST);

    // 5. Dust in the light.
    into(t.scene);
    gl.depthMask(false); gl.enable(gl.BLEND); gl.blendFunc(gl.ONE, gl.ONE);
    use(prog.dust, { uScale: size[1] * layout.eye.z / (y1 - y0), uBox: [Math.min(half, x1 * 1.1), layout.top + 2, 22] });
    gl.bindVertexArray(empty); gl.drawArrays(gl.POINTS, 0, phone ? 500 : 1100);
    gl.disable(gl.BLEND); gl.disable(gl.DEPTH_TEST);

    // 6. Light shafts at half size.
    const [raw, pong, mixed, old] = t.shafts;
    into(raw); use(prog.shaft, { uDepth: t.scene.depth, uSteps: phone ? 28 : 42, uHaze: layout.stacked ? 0.42 : 1 }); fullscreen();
    into(mixed); use(prog.history, { uSrc: raw.tex, uOld: old.tex, uKeep: fresh ? 0 : 0.8 }); fullscreen();
    into(pong); use(prog.blur, { uSrc: mixed.tex, uDepth: t.scene.depth, uDir: [1 / raw.w, 0] }); fullscreen();
    into(raw); use(prog.blur, { uSrc: pong.tex, uDepth: t.scene.depth, uDir: [0, 1 / raw.h] }); fullscreen();
    t.shafts = [raw, pong, old, mixed];
    fresh = false;

    // 7. Bloom.
    let from = t.scene;
    for (const b of t.bloom) { into(b); use(prog.down, { uSrc: from.tex, uTexel: [1 / from.w, 1 / from.h] }); fullscreen(); from = b; }
    gl.enable(gl.BLEND); gl.blendFunc(gl.CONSTANT_ALPHA, gl.ONE_MINUS_CONSTANT_ALPHA); gl.blendColor(0, 0, 0, 0.62);
    for (let i = t.bloom.length - 2; i >= 0; i--) {
      const b = t.bloom[i + 1];
      into(t.bloom[i]); use(prog.up, { uSrc: b.tex, uTexel: [1 / b.w, 1 / b.h] }); fullscreen();
    }
    gl.disable(gl.BLEND);

    into(null);
    use(prog.final, { uScene: t.scene.tex, uShafts: raw.tex, uBloom: t.bloom[0].tex }); fullscreen();
    frame++;
  }
  const noiseFree = texture(1, 1, gl.RGBA8);

  // --- Motion ---

  function step(dt) {
    clock += dt;
    const p = layout.lamp;
    const idle = Math.min(1, Math.max(0, (clock - pointer.seen - 5) / 4));
    // With no pointer the light drifts on its own.
    const driftX = Math.sin(clock * 0.13) * 6, driftY = Math.sin(clock * 0.23 + 1) * 2.4;
    const goalX = p.x + (pointer.x * 13) * (1 - idle) + driftX * idle;
    const goalY = p.y + (pointer.y * 5.5) * (1 - idle) + driftY * idle;
    const k = 1 - Math.exp(-dt * 2.6);
    lamp.x += (goalX - lamp.x) * k; lamp.y += (goalY - lamp.y) * k;
    eye.x += (layout.eye.x + pointer.x * 2.6 - eye.x) * k;
    eye.y += (layout.eye.y + pointer.y * 0.7 - eye.y) * k;
    pointer.hover += ((pointer.on ? 1 : 0) - pointer.hover) * (1 - Math.exp(-dt * 7));
    // The light is low until the books go.
    const open = Math.min(1, Math.max(0, (clock - 0.9) / 2.6));
    power = 0.4 + 0.6 * open * open * (3 - 2 * open);
    if (frame % 20 === 0) person.seekLight(idle > 0.5 ? person.x : pointer.wallX * 0.7, lamp);
    flock.step(dt); person.step(dt);
  }
  function settle(seconds) {
    flock.openDigits(-3);
    for (let s = 0; s < seconds; s += 1 / 60) step(1 / 60);
  }

  const track = e => {
    pointer.x = e.clientX / innerWidth * 2 - 1;
    pointer.y = 1 - e.clientY / innerHeight * 2;
    const f = layout.frame;
    pointer.wallX = f.x0 + (f.x1 - f.x0) * e.clientX / innerWidth;
    pointer.wallY = f.y1 - (f.y1 - f.y0) * e.clientY / innerHeight;
    pointer.seen = clock;
    pointer.on = e.pointerType === 'mouse' && pointer.wallY > 0;
  };

  // --- Loop ---

  let last = 0, running = false, slow = 0, timed = 0, before = Infinity, fixed = false;
  function tick(now) {
    if (!running) return;
    requestAnimationFrame(tick);
    const ms = now - last; last = now;
    step(Math.min(ms, 50) / 1000);
    render();
    // Go to a lower resolution if the frames are late. Go back if it did not
    // help: some devices have a limit of 30 frames per second.
    if (ms < 250) { slow += ms; timed++; }
    if (timed === 50) {
      const mean = slow / timed;
      if (!fixed && mean > 24) {
        fixed = mean > before * 0.92 || scale < 0.6;
        scale *= fixed ? 1.25 : 0.8;
        before = mean;
        resize();
      }
      slow = timed = 0;
    }
  }
  function play(on) {
    if (on === running) return;
    running = on;
    if (on) { last = performance.now(); requestAnimationFrame(tick); }
  }

  resize();
  if (calm.matches) {
    // One still frame, with some books in the air.
    settle(5.2);
    for (let i = 0; i < 12; i++) render();
    addEventListener('resize', () => { resize(); for (let i = 0; i < 12; i++) render(); });
  } else {
    flock.openDigits(0.9);
    addEventListener('resize', resize);
    addEventListener('pointermove', track, { passive: true });
    document.addEventListener('pointerleave', () => { pointer.on = false; });
    addEventListener('pointerdown', e => {
      if (e.target.closest('a')) return;
      track(e);
      if (pointer.wallY > 0) flock.startle(pointer.wallX, pointer.wallY);
    });
    document.addEventListener('visibilitychange', () => play(!document.hidden));
    play(!document.hidden);
  }
  canvas.addEventListener('webglcontextlost', () => { running = false; still(); });
  root.classList.add('live');
}
