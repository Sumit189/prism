// prism's logo: lines of code flow into a glass prism. Clean code goes straight through as plain lines; issues
// bend inside the glass and leave as coloured streams (bug, security, performance), the way a prism splits light.
//
// mountPrismLogo(el, { quiet }) draws it into el (sized by CSS) and returns a dispose function. It uses three.js,
// loaded on demand from vendor/three. Without WebGL, or if three fails to load, el gets a static SVG of the same
// picture. Colours come from the theme's CSS variables and follow theme changes. prefers-reduced-motion gets one
// still frame. The loop runs at most 30 fps and stops while the tab is hidden or the logo is off screen.

const THREE_URL = new URL('./vendor/three/three.module.min.js', import.meta.url).href;
let threeP = null; // one load for every logo on the page

// ---------- the picture, in world units: the prism's middle plane is z = 0, its centroid the origin ----------
const H = Math.sqrt(3) / 2;
const TRI = [[0, (2 * H) / 3], [-0.5, -H / 3], [0.5, -H / 3]]; // apex, bottom left, bottom right
const DEPTH = 0.5;
const ROWS = [0.085, 0, -0.085]; // three lines of code in
const X0 = -1.85, X1 = 2.0; // where lines start and where they end
const EXIT_Y = -0.175; // issues leave the right face here
const ISSUES = ['--red', '--amber', '--accent']; // bug, security, performance
const ANGLES = [-0.14, -0.27, -0.4]; // each stream bends a little more, like a spectrum
const VIEW = { x0: -1.85, x1: 2.0, y0: -0.84, y1: 0.72 }; // the part of the plane the camera frames
const YAW = 0.24, PITCH = 0.12; // the prism turns a little, so it reads as glass and not as a flat triangle
const FOV = 18;
const SPEED = 0.2; // world units per second
const PERIOD = 4.6; // each row's run of tokens repeats after this many units (≥ the longest path)
const STILL_T = 6.2; // the frame shown with reduced motion and in the SVG

const leftX = (y) => -0.5 + ((y + H / 3) / H) * 0.5;
const rightX = (y) => -leftX(y);

function makePath(pts, sIn, sOut) {
  const cum = [0];
  for (let i = 1; i < pts.length; i++) cum.push(cum[i - 1] + Math.hypot(pts[i][0] - pts[i - 1][0], pts[i][1] - pts[i - 1][1]));
  return { pts, cum, len: cum[cum.length - 1], sIn: cum[sIn], sOut: cum[sOut] };
}
function at(p, s) {
  s = Math.max(0, Math.min(p.len, s));
  let i = 1;
  while (i < p.pts.length - 1 && p.cum[i] < s) i++;
  const a = p.pts[i - 1], b = p.pts[i], k = (s - p.cum[i - 1]) / (p.cum[i] - p.cum[i - 1] || 1);
  return [a[0] + (b[0] - a[0]) * k, a[1] + (b[1] - a[1]) * k];
}

const EXIT = [rightX(EXIT_Y), EXIT_Y];
const rayEnd = (k) => { const L = (X1 - 0.12 - EXIT[0]) / Math.cos(ANGLES[k]); return [EXIT[0] + L * Math.cos(ANGLES[k]), EXIT[1] + L * Math.sin(ANGLES[k])]; };
// paths[row][0] is clean code, straight through; paths[row][1 + k] is issue k: in, bend to the exit point, out at its angle
const PATHS = ROWS.map((y) => [
  makePath([[X0, y], [leftX(y), y], [rightX(y), y], [X1, y]], 1, 2),
  ...ISSUES.map((_, k) => makePath([[X0, y], [leftX(y), y], EXIT, rayEnd(k)], 1, 2)),
]);

// Tokens: runs of code of different lengths with gaps, now and then an empty line. Seeded: the same picture each time.
const TOKENS = (() => {
  let seed = 11;
  const rnd = () => { seed = (seed * 16807) % 2147483647; return seed / 2147483647; };
  const out = [];
  let next = 0;
  ROWS.forEach((_, r) => {
    let s = rnd() * 0.3, n = 0;
    while (s < PERIOD - 0.2) {
      const issue = n > 1 && rnd() < 0.34 ? 1 + (next++ % ISSUES.length) : 0; // the kinds take turns, so every stream flows
      const len = issue ? 0.07 + rnd() * 0.08 : 0.05 + rnd() * 0.2;
      out.push({ r, s0: s, len, type: issue });
      s += len + 0.045 + rnd() * 0.05 + (rnd() < 0.1 ? 0.22 : 0);
      n++;
    }
  });
  return out;
})();

const smooth = (a, b, x) => { const t = Math.max(0, Math.min(1, (x - a) / (b - a))); return t * t * (3 - 2 * t); };

// Where each token is at time t: its two ends, its colour (0 = code colour, 1..3 = issue k-1 mixed in by `mix`) and alpha.
function tokenState(tok, t, quiet) {
  const p = PATHS[tok.r][tok.type];
  const s = ((tok.s0 + t * SPEED) % PERIOD + PERIOD) % PERIOD - 0.25; // start of the token along its path
  const a = Math.max(0, s), b = Math.min(p.len, s + tok.len);
  if (b - a < 0.01) return null;
  const mid = (a + b) / 2;
  let alpha = smooth(0, 0.55, mid);
  if (mid > p.sIn && mid < p.sOut) alpha *= 0.5; // seen through the glass
  if (tok.type) alpha *= 1 - 0.95 * smooth(p.sOut + 0.15, p.len, mid);
  else alpha *= (quiet ? 0.6 : 0.78) * (1 - smooth(p.len - 0.8, p.len, mid));
  const mix = tok.type ? smooth(p.sIn, p.sOut, mid) : 0;
  return { a: at(p, a), b: at(p, b), alpha, mix };
}

// Faint rails under the moving tokens, so a still frame still shows the paths.
const RAILS = [
  ...ROWS.flatMap((y) => [
    { a: [X0, y], b: [leftX(y), y], c: 0, a0: 0, a1: 0.11 },
    { a: [rightX(y), y], b: [X1, y], c: 0, a0: 0.11, a1: 0 },
  ]),
  ...ISSUES.map((_, k) => ({ a: EXIT, b: rayEnd(k), c: 1 + k, a0: 0.55, a1: 0.04 })),
];

// The prism's corners in 3D, turned like the 3D view, and a small perspective projection for the SVG.
function rotate([x, y, z]) {
  const cy = Math.cos(YAW), sy = Math.sin(YAW), cp = Math.cos(PITCH), sp = Math.sin(PITCH);
  const x1 = x * cy + z * sy, z1 = -x * sy + z * cy;
  return [x1, y * cp - z1 * sp, y * sp + z1 * cp];
}
const CORNERS = [...TRI.map(([x, y]) => [x, y, DEPTH / 2]), ...TRI.map(([x, y]) => [x, y, -DEPTH / 2])].map(rotate);
const FRONT_EDGES = [[0, 1], [1, 2], [2, 0]];
const BACK_EDGES = [[3, 4], [4, 5], [5, 3], [0, 3], [1, 4], [2, 5]];
// faces with a per-corner alpha: a soft gradient, and the right face catches a little more light
const FACES = [
  { v: [0, 1, 2], a: [0.11, 0.03, 0.06] },
  { v: [3, 5, 4], a: [0.05, 0.02, 0.02] },
  { v: [0, 2, 5, 3], a: [0.12, 0.05, 0.05, 0.1] },
  { v: [0, 3, 4, 1], a: [0.06, 0.05, 0.02, 0.02] },
  { v: [1, 4, 5, 2], a: [0.02, 0.02, 0.03, 0.03] },
];

// ---------- colours from the theme ----------
function readColors(host) {
  const probe = document.createElement('i');
  probe.style.display = 'none';
  host.append(probe);
  const get = (v) => {
    probe.style.color = `var(${v})`;
    const c = getComputedStyle(probe).color;
    const f = c.match(/color\(srgb ([\d.e-]+) ([\d.e-]+) ([\d.e-]+)/);
    if (f) return f.slice(1, 4).map(Number);
    const m = c.match(/([\d.]+)[,\s]+([\d.]+)[,\s]+([\d.]+)/);
    return m ? m.slice(1, 4).map((x) => Number(x) / 255) : [0.9, 0.9, 0.9];
  };
  const out = [get('--fg'), ...ISSUES.map(get)];
  probe.remove();
  return out;
}

// ---------- the static SVG: the fallback, the same frame as the still 3D view ----------
export function prismLogoSVG({ quiet = false } = {}) {
  const S = 100, f = (n) => Math.round(n * S * 10) / 10;
  const vw = VIEW.x1 - VIEW.x0, vh = VIEW.y1 - VIEW.y0;
  const X = (x) => f(x - VIEW.x0), Y = (y) => f(VIEW.y1 - y);
  const col = (c) => `var(${c ? ISSUES[c - 1] : '--fg'})`;
  const line = (a, b, c, o, w) => `<line x1="${X(a[0])}" y1="${Y(a[1])}" x2="${X(b[0])}" y2="${Y(b[1])}" style="stroke:${col(c)}" stroke-opacity="${o.toFixed(2)}" stroke-width="${w}"/>`;
  let out = RAILS.map((r) => line(r.a, r.b, r.c, (r.a0 + r.a1) / 2.4, 1.6)).join('');
  for (const tok of TOKENS) {
    const st = tokenState(tok, STILL_T, quiet);
    if (!st || st.alpha < 0.02) continue;
    out += line(st.a, st.b, st.mix > 0.5 ? tok.type : 0, st.alpha, 2.2);
  }
  // the prism, projected like the camera sees it (close enough for a flat picture)
  const P = CORNERS.map(([x, y]) => [X(x), Y(y)]);
  const poly = (vs) => vs.map((i) => P[i].join(',')).join(' ');
  out += FACES.map((fc) => `<polygon points="${poly(fc.v)}" style="fill:var(--fg)" fill-opacity="${(fc.a.reduce((a, b) => a + b) / fc.a.length).toFixed(3)}"/>`).join('');
  out += BACK_EDGES.map(([i, j]) => `<line x1="${P[i][0]}" y1="${P[i][1]}" x2="${P[j][0]}" y2="${P[j][1]}" style="stroke:var(--fg)" stroke-opacity=".3" stroke-width="1.2"/>`).join('');
  out += `<polygon points="${poly([0, 1, 2])}" fill="none" style="stroke:var(--fg)" stroke-opacity=".9" stroke-width="1.6" stroke-linejoin="round"/>`;
  return `<svg class="prism-logo" viewBox="0 0 ${f(vw)} ${f(vh)}" preserveAspectRatio="xMidYMid meet" aria-hidden="true" focusable="false"><g stroke-linecap="round">${out}</g></svg>`;
}

// ---------- the 3D logo ----------
export function mountPrismLogo(host, { quiet = false } = {}) {
  let dead = false, stop = () => {};
  const fallback = () => { if (!dead) host.innerHTML = prismLogoSVG({ quiet }); };
  (threeP ||= import(THREE_URL)).then((THREE) => {
    if (dead) return;
    try { stop = start(THREE, host, quiet, fallback); }
    catch (e) { stop(); fallback(); }
  }, fallback);
  return () => { if (dead) return; dead = true; stop(); };
}

function start(THREE, host, quiet, fallback) {
  const renderer = new THREE.WebGLRenderer({ antialias: true, alpha: true, powerPreference: 'low-power' }); // throws without WebGL 2
  renderer.setClearColor(0x000000, 0);
  const canvas = renderer.domElement;
  canvas.setAttribute('aria-hidden', 'true');
  canvas.className = 'prism-logo';
  canvas.style.cssText = 'display:block;width:100%;height:100%;opacity:0;transition:opacity .5s ease';

  const scene = new THREE.Scene();
  const camera = new THREE.PerspectiveCamera(FOV, 1, 0.1, 100);
  const cx = (VIEW.x0 + VIEW.x1) / 2, cy = (VIEW.y0 + VIEW.y1) / 2;
  const disposables = [];
  const keep = (x) => (disposables.push(x), x);

  // tokens and rails: one instanced quad, one draw call. Per instance: colour and alpha at each end (fades).
  const N = TOKENS.length + RAILS.length;
  const quad = keep(new THREE.PlaneGeometry(1, 1).translate(0.5, 0, 0));
  const aColor = new THREE.InstancedBufferAttribute(new Float32Array(N * 3), 3);
  const aAlpha = new THREE.InstancedBufferAttribute(new Float32Array(N * 2), 2);
  aColor.setUsage(THREE.DynamicDrawUsage); aAlpha.setUsage(THREE.DynamicDrawUsage);
  quad.setAttribute('aColor', aColor);
  quad.setAttribute('aAlpha', aAlpha);
  const tokMat = keep(new THREE.ShaderMaterial({
    transparent: true, depthWrite: false, depthTest: false,
    vertexShader: 'attribute vec3 aColor; attribute vec2 aAlpha; varying vec3 vC; varying float vA;\nvoid main() { vC = aColor; vA = mix(aAlpha.x, aAlpha.y, uv.x); gl_Position = projectionMatrix * modelViewMatrix * instanceMatrix * vec4(position, 1.0); }',
    fragmentShader: 'varying vec3 vC; varying float vA;\nvoid main() { gl_FragColor = vec4(vC, vA); }', // colours are sRGB already, like CSS
  }));
  const tokens = new THREE.InstancedMesh(quad, tokMat, N);
  tokens.instanceMatrix.setUsage(THREE.DynamicDrawUsage);
  tokens.frustumCulled = false;
  tokens.renderOrder = 1;
  scene.add(tokens);

  // the prism: glass faces with a soft gradient, a crisp front outline, fainter edges behind
  const prism = new THREE.Group();
  scene.add(prism);
  const local = [...TRI.map(([x, y]) => [x, y, DEPTH / 2]), ...TRI.map(([x, y]) => [x, y, -DEPTH / 2])];
  const facePos = [], faceA = [];
  for (const fc of FACES) {
    const tris = fc.v.length === 3 ? [[0, 1, 2]] : [[0, 1, 2], [0, 2, 3]];
    for (const tri of tris) for (const i of tri) { facePos.push(...local[fc.v[i]]); faceA.push(fc.a[i] * (quiet ? 0.8 : 1)); }
  }
  const faceGeo = keep(new THREE.BufferGeometry());
  faceGeo.setAttribute('position', new THREE.Float32BufferAttribute(facePos, 3));
  const faceCol = new THREE.Float32BufferAttribute(new Float32Array(faceA.length * 4), 4);
  faceGeo.setAttribute('color', faceCol);
  const faceMat = keep(new THREE.MeshBasicMaterial({ vertexColors: true, transparent: true, depthWrite: false, depthTest: false, side: THREE.DoubleSide }));
  const faces = new THREE.Mesh(faceGeo, faceMat);
  faces.renderOrder = 2;
  prism.add(faces);

  // edges are thin cylinders: GL lines are one device pixel wide, too faint on a 2x screen
  const edgeGeo = (pairs, r) => {
    const pos = [], up = new THREE.Vector3(0, 1, 0), m = new THREE.Matrix4(), q = new THREE.Quaternion();
    for (const [i, j] of pairs) {
      const a = new THREE.Vector3(...local[i]), b = new THREE.Vector3(...local[j]), d = b.clone().sub(a);
      const c = new THREE.CylinderGeometry(r, r, d.length(), 6, 1, true).toNonIndexed();
      m.compose(a.clone().add(b).multiplyScalar(0.5), q.setFromUnitVectors(up, d.normalize()), new THREE.Vector3(1, 1, 1));
      c.applyMatrix4(m);
      pos.push(...c.attributes.position.array);
      c.dispose();
    }
    const g = new THREE.BufferGeometry();
    g.setAttribute('position', new THREE.Float32BufferAttribute(pos, 3));
    return g;
  };
  const frontMat = keep(new THREE.MeshBasicMaterial({ transparent: true, opacity: quiet ? 0.75 : 0.92, depthWrite: false, depthTest: false }));
  const backMat = keep(new THREE.MeshBasicMaterial({ transparent: true, opacity: quiet ? 0.22 : 0.3, depthWrite: false, depthTest: false }));
  const front = new THREE.Mesh(new THREE.BufferGeometry(), frontMat), back = new THREE.Mesh(new THREE.BufferGeometry(), backMat);
  back.renderOrder = 0; front.renderOrder = 3;
  prism.add(back, front);

  // ---- colours ----
  let cols = readColors(host);
  const applyColors = () => {
    cols = readColors(host);
    const fg = new THREE.Color().setRGB(...cols[0], THREE.SRGBColorSpace); // three works in linear; this converts
    frontMat.color.copy(fg); backMat.color.copy(fg);
    for (let i = 0; i < faceA.length; i++) faceCol.setXYZW(i, fg.r, fg.g, fg.b, faceA[i]);
    faceCol.needsUpdate = true;
  };

  // ---- size: fit VIEW into the canvas; line widths are set in CSS pixels ----
  let pxPerUnit = 100, w = 0, h = 0;
  const resize = () => {
    w = Math.max(1, host.clientWidth); h = Math.max(1, host.clientHeight);
    renderer.setPixelRatio(Math.min(2, devicePixelRatio || 1));
    renderer.setSize(w, h, false);
    const viewH = Math.max(VIEW.y1 - VIEW.y0, (VIEW.x1 - VIEW.x0) / (w / h));
    camera.aspect = w / h;
    camera.position.set(cx, cy, viewH / 2 / Math.tan((FOV * Math.PI) / 360));
    camera.updateProjectionMatrix();
    pxPerUnit = h / viewH;
    const px = (n) => n / pxPerUnit;
    front.geometry.dispose(); back.geometry.dispose();
    front.geometry = edgeGeo(FRONT_EDGES, px(quiet ? 0.6 : 0.8));
    back.geometry = edgeGeo(BACK_EDGES, px(0.5));
  };

  // ---- one frame ----
  const thick = () => Math.max(1.2, Math.min(2.2, h / 70)) / pxPerUnit;
  const M = tokens.instanceMatrix.array;
  const put = (i, a, b, th, rgb, a0, a1) => {
    const dx = b[0] - a[0], dy = b[1] - a[1], L = Math.hypot(dx, dy) || 1e-4, c = dx / L, s = dy / L, o = i * 16;
    M[o] = L * c; M[o + 1] = L * s; M[o + 2] = 0; M[o + 3] = 0;
    M[o + 4] = -th * s; M[o + 5] = th * c; M[o + 6] = 0; M[o + 7] = 0;
    M[o + 8] = 0; M[o + 9] = 0; M[o + 10] = 1; M[o + 11] = 0;
    M[o + 12] = a[0]; M[o + 13] = a[1]; M[o + 14] = 0; M[o + 15] = 1;
    aColor.setXYZ(i, rgb[0], rgb[1], rgb[2]); aAlpha.setXY(i, a0, a1);
  };
  const lerp3 = (x, y, k) => [x[0] + (y[0] - x[0]) * k, x[1] + (y[1] - x[1]) * k, x[2] + (y[2] - x[2]) * k];
  const draw = (t) => {
    const th = thick();
    let i = 0;
    for (const r of RAILS) put(i++, r.a, r.b, th * 0.7, cols[r.c], r.a0 * (quiet ? 0.8 : 1), r.a1);
    for (const tok of TOKENS) {
      const st = tokenState(tok, t, quiet);
      if (!st) { put(i++, [0, 0], [0, 0], 0, cols[0], 0, 0); continue; }
      const c = tok.type ? lerp3(cols[0], cols[tok.type], st.mix) : cols[0];
      put(i++, st.a, st.b, th, c, st.alpha, st.alpha);
    }
    tokens.instanceMatrix.needsUpdate = true; aColor.needsUpdate = true; aAlpha.needsUpdate = true;
    prism.rotation.set(PITCH, YAW + (still ? 0 : 0.05 * Math.sin((t / 16) * Math.PI * 2)), 0, 'XYZ');
    renderer.render(scene, camera);
  };

  // ---- loop: ≤ 30 fps, only while the tab is visible and the logo is on screen ----
  const reduce = matchMedia('(prefers-reduced-motion: reduce)');
  let still = reduce.matches, raf = 0, last = 0, t = STILL_T, onScreen = true, shown = false;
  const show = () => { if (!shown) { shown = true; host.replaceChildren(canvas); requestAnimationFrame(() => (canvas.style.opacity = '1')); } };
  const frame = (now) => {
    raf = 0;
    if (!host.isConnected) return dispose();
    if (now - last >= 1000 / 30 - 2) {
      t += Math.min(0.1, last ? (now - last) / 1000 : 0);
      last = now;
      draw(t);
    }
    kick();
  };
  function kick() {
    if (still || raf || document.hidden || !onScreen) { if (!raf) last = 0; return; }
    raf = requestAnimationFrame(frame);
  }
  const redraw = () => { if (still) draw(STILL_T); };
  const onMotion = () => { still = reduce.matches; if (still) { cancelAnimationFrame(raf); raf = 0; draw(STILL_T); } else kick(); };
  const onVis = () => kick();
  const io = new IntersectionObserver((es) => { onScreen = es[es.length - 1].isIntersecting; kick(); });
  const ro = new ResizeObserver(() => { resize(); still ? draw(STILL_T) : draw(t); });
  const themeMO = new MutationObserver(() => { applyColors(); redraw(); });
  const scheme = matchMedia('(prefers-color-scheme: dark)');
  const onScheme = () => { applyColors(); redraw(); };
  const onLost = (e) => { e.preventDefault(); dispose(); fallback(); };

  let disposed = false;
  function dispose() {
    if (disposed) return;
    disposed = true;
    cancelAnimationFrame(raf);
    io.disconnect(); ro.disconnect(); themeMO.disconnect();
    reduce.removeEventListener('change', onMotion);
    scheme.removeEventListener('change', onScheme);
    document.removeEventListener('visibilitychange', onVis);
    canvas.removeEventListener('webglcontextlost', onLost);
    front.geometry.dispose(); back.geometry.dispose();
    for (const d of disposables) d.dispose();
    renderer.dispose();
    renderer.forceContextLoss();
    canvas.remove();
  }

  applyColors();
  resize();
  draw(t);
  show();
  reduce.addEventListener('change', onMotion);
  scheme.addEventListener('change', onScheme);
  document.addEventListener('visibilitychange', onVis);
  canvas.addEventListener('webglcontextlost', onLost);
  themeMO.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme', 'data-accent', 'class', 'style'] });
  io.observe(host);
  ro.observe(host);
  kick();
  return dispose;
}
