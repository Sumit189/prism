'use strict';
{
// ---------- 1. helpers ----------
const $ = (s, el = document) => el.querySelector(s);
const $$ = (s, el = document) => [...el.querySelectorAll(s)];
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const app = $('#app');

const qs = new URLSearchParams(location.search);
if (qs.get('signin') === 'preview') queueMicrotask(() => showLogin({ preview: true })); // Settings → Google sign-in
const SIGNED_OUT = !!qs.get('signed_out'); // after Sign out: the sign-in screen says so
if (SIGNED_OUT) history.replaceState(null, '', location.pathname + location.hash);
// The startup token. prism makes a new one each time it starts and prints the link in the terminal (main.go). It is
// kept in localStorage, so a second tab or a reopened browser works until prism restarts; Sign out forgets it, and
// so does the server turning it down (the sign-in screen then shows). Read on every call: another tab may have
// stored a newer one.
const TOKEN_KEY = 'prism:t';
const STORE = (() => { try { return localStorage; } catch { return null; } })();
const getToken = () => STORE?.getItem(TOKEN_KEY) || '';
const setToken = (t) => STORE?.setItem(TOKEN_KEY, t);
const dropToken = (t) => { if (!t || getToken() === t) STORE?.removeItem(TOKEN_KEY); }; // t: only if it is still the one stored
try { const old = sessionStorage.getItem(TOKEN_KEY); if (old) { if (!getToken()) setToken(old); sessionStorage.removeItem(TOKEN_KEY); } } catch {} // where it used to live
// The server turned the caller away (server.go routes, onboard.go): no valid token and no Google session. login says
// whether Google sign-in is on. Other 401/403s (an admin-only action, the database form) carry no boolean login.
const authFailed = (res, data) => (res.status === 401 || res.status === 403) && typeof data?.login === 'boolean';
// A token in the link (?t=) replaces the stored one only once /api/me accepts it on its own (no cookie), as a pasted
// link does (pasteLink): a stale or mistyped link can't sign this browser out. Every API call waits for the check.
const URL_TOKEN = qs.get('t') || '';
if (URL_TOKEN) history.replaceState(null, '', location.pathname + location.hash);
const TOKEN_READY = !URL_TOKEN || URL_TOKEN === getToken() ? Promise.resolve() : fetch('/api/me', { credentials: 'omit', headers: { 'X-Token': URL_TOKEN, 'X-Prism': '1' } })
  .then(async (res) => { const data = await res.json().catch(() => ({})); if (res.ok && !authFailed(res, data)) setToken(URL_TOKEN); })
  .catch(() => {});

// api: a JSON call. A read (GET) runs the progress bar unless it is quiet (polls, and loads with their own indicator).
async function api(path, { quiet, ...opts } = {}) {
  await TOKEN_READY;
  if (SIGNIN) throw Object.assign(new Error('Sign in to continue'), { status: 401 }); // turned away already: polls stop here
  const end = quiet || (opts.method && opts.method !== 'GET') ? null : progress();
  try {
    const sent = getToken();
    const res = await fetch(path, { ...opts, headers: { 'X-Token': sent, 'X-Prism': '1', 'Content-Type': 'application/json', ...(opts.headers || {}) }, body: opts.body && JSON.stringify(opts.body) });
    const data = await res.json().catch(() => ({}));
    if (authFailed(res, data)) { if (sent) dropToken(sent); showLogin({ sso: data.login, stale: !!sent }); }
    else if (sent && res.headers.get('X-Prism-Token') === 'stale') tokenStale(sent);
    if (!res.ok) throw Object.assign(new Error(data.error || (res.headers.get('X-Prism-Server') ? `HTTP ${res.status}` : refusedBefore(path, res.status))), { status: res.status, data });
    return data;
  } finally { end?.(); }
}

// refusedBefore: an error answer without prism's X-Prism-Server header (server.go securityHeaders) never reached
// prism: a firewall, proxy or load balancer in front of it refused the request (for example a WAF rule on body size
// or on code-like text). Say so, instead of a bare "HTTP 403" that reads like prism's own refusal.
const refusedBefore = (path, status) => `Something in front of prism (a firewall, proxy or load balancer) refused this request (HTTP ${status}), so prism never saw it. Ask whoever runs it to allow requests to ${path.split('?')[0].split('/').slice(0, 3).join('/')}/…`;

// tokenStale: prism restarted, so the token t is dead, and a Google session answered instead (server.go routes): the
// calls are that account's, which may not be an admin. Forget t and draw the page again for who is signed in, so it
// doesn't keep offering what only the token's admin may do (Apply in a chat answered "only an admin can change this").
function tokenStale(t) {
  if (getToken() !== t) return; // another call saw it first
  dropToken(t);
  refreshMe().then((me) => {
    toast(`prism restarted, so its terminal link no longer signs you in here. You’re signed in as ${me.user?.email || 'your Google account'}${me.admin ? '' : ': to do what only an admin can, open the new link from the terminal'}.`);
    route();
  });
}

// The sign-in screen, in place of the app when the server turns the caller away (api, authFailed): no valid token and
// no Google session. Two faces: with Google sign-in on and no token tried, "Sign in to prism" with Google (and the
// terminal link tucked below, for whoever started prism); otherwise "Open prism from its link", with a field that
// takes the link (or just its token) and a Google button when Google sign-in is on.
const LOGIN_ERR = { store: 'prism couldn’t save your sign-in. Try again in a moment.', domain: 'That Google account is not allowed here. Use your Google Workspace work account, or ask an admin to invite you.', unverified: 'Google has not verified that email address.', expired: 'The sign-in took too long or was started in another tab. Try again.', google: "Couldn't reach Google to finish signing in. Try again.", cancelled: 'Sign-in was cancelled.' };
let loginShown = false;
// A faint pull request behind the card, as a minimap: rows of code, a few added and removed blocks, review dots.
// Seeded, so it is the same picture on every visit.
function prBackdrop() {
  let seed = 7;
  const rnd = () => { seed = (seed * 16807) % 2147483647; return seed / 2147483647; };
  const SEV = ['--red', '--amber', '--accent'];
  let out = '';
  for (let col = 0; col < 4; col++) {
    const x0 = 48 + col * 400, w = 330;
    let y = 56 + Math.floor(rnd() * 30), block = 0, kind = '';
    while (y < 960) {
      if (!block && rnd() < 0.04) { block = 2 + Math.floor(rnd() * 4); kind = rnd() < 0.55 ? '--green' : '--red'; }
      const indent = Math.floor(rnd() * 4) * 14, len = Math.max(30, Math.floor((0.25 + rnd() * 0.6) * (w - indent)));
      if (rnd() < 0.12) { y += 18; continue; } // a blank line
      if (block) out += `<rect x="${x0 - 8}" y="${y - 6}" width="${w + 16}" height="18" style="fill:var(${kind})" opacity=".05"/>`;
      out += `<rect x="${x0 + indent}" y="${y}" width="${len}" height="6" rx="3" style="fill:var(${block ? kind : '--fg'})" opacity="${block ? 0.22 : 0.08}"/>`;
      if (rnd() < 0.025) out += `<circle cx="${x0 + indent + len + 14}" cy="${y + 3}" r="4" style="fill:var(${SEV[Math.floor(rnd() * 3)]})" opacity=".55"/>`;
      if (block) block--;
      y += 18;
    }
  }
  return `<svg class="login-bg" viewBox="0 0 1600 1000" preserveAspectRatio="xMidYMid slice" aria-hidden="true">${out}</svg>`;
}

// prism's animated logo (three.js, with an SVG fallback), loaded the first time a page shows it. Returns a stop function.
let LOGO_P;
function logo(el, opts) {
  if (!el) return () => {};
  let stopped = false, stop = () => {};
  (LOGO_P ||= import('./prism-logo.js')).then((m) => { if (!stopped) stop = m.mountPrismLogo(el, opts); }, () => {});
  return () => { stopped = true; stop(); };
}

let SIGNIN = false; // the sign-in screen is up: no pages, shortcuts or data requests behind it
function showLogin({ preview = false, sso = true, stale = false } = {}) {
  if (loginShown) return;
  loginShown = true;
  if (!preview) { SIGNIN = true; document.documentElement.classList.add('signin'); }
  const err = LOGIN_ERR[qs.get('login_error')] || '';
  if (qs.get('login_error')) history.replaceState(null, '', location.pathname + location.hash);
  document.title = 'Sign in · prism';
  // an overlay, not a body swap: the app underneath keeps its elements, so its pending work can't throw
  for (const el of document.body.children) el.inert = true;
  const box = document.createElement('div');
  box.className = 'login-o';
  document.body.append(box);
  // code in, split into findings: prism's logo (ui/prism-logo.js), the page's only flourish
  const art = '<div class="login-art" aria-hidden="true"></div>';
  const G = `<svg viewBox="0 0 48 48" width="18" height="18" aria-hidden="true"><path fill="#EA4335" d="M24 9.5c3.5 0 6.6 1.2 9.1 3.6l6.8-6.8C35.8 2.4 30.3 0 24 0 14.6 0 6.6 5.4 2.6 13.3l7.9 6.1C12.4 13.7 17.7 9.5 24 9.5z"/><path fill="#4285F4" d="M46.1 24.5c0-1.6-.1-3.1-.4-4.5H24v9h12.4c-.5 2.9-2.2 5.3-4.6 7l7.2 5.6c4.2-3.9 7.1-9.6 7.1-17.1z"/><path fill="#FBBC05" d="M10.5 28.6c-.5-1.4-.8-3-.8-4.6s.3-3.2.8-4.6l-7.9-6.1C.9 16.6 0 20.2 0 24s.9 7.4 2.6 10.7l7.9-6.1z"/><path fill="#34A853" d="M24 48c6.5 0 11.9-2.1 15.9-5.8l-7.2-5.6c-2 1.4-4.7 2.3-8.7 2.3-6.3 0-11.6-4.2-13.5-9.9l-7.9 6.1C6.6 42.6 14.6 48 24 48z"/></svg>`;
  const bar = preview ? `<div class="login-pv"><span>Preview: what teammates see when they aren’t signed in.</span><button class="btn sm" type="button" id="login-pv-x">Close preview</button></div>` : '';
  const google = (label) => `<a class="login-g" href="/auth/google/login">${G}<span>${label}</span></a>`;
  // what the terminal shows when prism starts (main.go), with this address
  const term = `<pre class="login-term" aria-label="What the terminal shows"><span class="login-ps" aria-hidden="true">$</span> prism\nprism running at <b>${esc(location.origin)}/?t=…</b></pre>`;
  const paste = `<form class="login-paste" novalidate>
      <label for="login-t">Paste the link</label>
      <div class="login-row"><input id="login-t" name="t" type="text" inputmode="url" autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="${esc(location.origin)}/?t=…" aria-describedby="login-t-err"><button class="btn primary" type="submit">Sign in</button></div>
      <p class="login-err" id="login-t-err" role="alert" hidden></p>
    </form>`;
  const linkFirst = !sso || stale;
  box.innerHTML = `${bar}<main class="login">${prBackdrop()}<div class="login-c${linkFirst ? ' login-tk' : ''}">
    ${art}
    <div class="login-b">${linkFirst ? `
      <h1>${SIGNED_OUT ? 'You’re signed out' : 'Open prism from its link'}</h1>
      <p class="login-lead">${SIGNED_OUT ? 'To come back, open the link prism printed in the terminal when it started, or paste it here.' : 'prism prints a sign-in link in the terminal each time it starts. Links from an earlier start stop working.'}</p>
      ${term}
      ${paste}
      ${sso ? `<div class="login-or" role="separator"><span>or</span></div>${google('Sign in with Google')}` : ''}` : `
      <h1>${SIGNED_OUT ? 'You’re signed out' : 'Sign in to prism'}</h1>
      <p class="login-lead">${SIGNED_OUT ? 'Sign in again with your Google work account.' : 'Pull request reviews for your team. Use your Google work account.'}</p>
      ${err ? `<p class="login-err" role="alert">${esc(err)}</p>` : ''}
      ${google('Continue with Google')}`}
    </div>${linkFirst ? '' : `
    <div class="login-f">
      <p>Can’t get in? Ask a prism admin to add your work email.</p>
      <details class="login-more"><summary>Started prism yourself? Paste its link</summary>${term}${paste}</details>
    </div>`}
  </div></main>`;
  const stopLogo = logo($('.login-art', box));
  const form = $('.login-paste', box);
  form.onsubmit = (e) => { e.preventDefault(); pasteLink(form); };
  if (linkFirst && !preview) $('#login-t', box).focus();
  if (preview) {
    $('#login-pv-x', box).onclick = () => { stopLogo(); box.remove(); loginShown = false; document.title = 'prism'; for (const el of document.body.children) el.inert = false; history.replaceState(null, '', location.pathname + location.hash); route(); };
  }
}
// linkToken: the token in a pasted link (…/?t=TOKEN#/page), or a pasted token on its own
function linkToken(s) {
  const m = s.match(/[?&]t=([A-Za-z0-9_-]+)/);
  if (m) return m[1];
  return /^[A-Za-z0-9_-]{16,128}$/.test(s) ? s : '';
}
// pasteLink checks the pasted link's token with the server, keeps it as the terminal link would and reloads (on the
// link's page, if it names one).
async function pasteLink(form) {
  const input = $('input', form), out = $('.login-err', form), btn = $('[type="submit"]', form);
  const raw = input.value.trim(), t = linkToken(raw);
  const fail = (msg) => { out.textContent = msg; out.hidden = false; input.setAttribute('aria-invalid', 'true'); input.focus(); };
  if (!t) return fail(raw ? 'That isn’t prism’s link. Copy the whole address after “prism running at” in the terminal.' : 'Paste the link prism printed in the terminal.');
  out.hidden = true; input.removeAttribute('aria-invalid');
  let res = null, data = {};
  try { res = await busy(btn, 'Checking…', fetch('/api/me', { headers: { 'X-Token': t, 'X-Prism': '1' } }), { lock: [input] }); data = await res.json().catch(() => ({})); } catch {}
  if (!res) return fail('Couldn’t reach prism. Check that it is still running, then try again.');
  if (authFailed(res, data)) return fail('That link is from an earlier start of prism. Paste the newest one from the terminal.');
  if (!res.ok) return fail(data.error ? sentence(data.error) : `prism answered with an error (${res.status}). Try again.`);
  setToken(t);
  history.replaceState(null, '', location.pathname + (raw.match(/#\/[^\s]*$/)?.[0] || location.hash));
  location.reload();
}

const ago = (iso) => {
  const s = (Date.now() - new Date(iso)) / 1000;
  if (s < 60) return 'just now';
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
  if (s < 30 * 86400) { const d = Math.floor(s / 86400); return `${plural(d, 'day')} ago`; }
  return new Date(iso).toLocaleDateString();
};
const agoHTML = (iso) => `<time datetime="${esc(iso)}" title="${esc(new Date(iso).toLocaleString())}">${esc(ago(iso)).replace(/\d+/g, '<span class="num">$&</span>')}</time>`;
// A link dreaming flagged (the "Check repo links" switch): prism hasn't found it in code since then; the reason on hover.
const staleBadge = (l) => (l?.stale_since ? ` <span class="pill amber" title="${esc(l.stale_reason || '')}">stale since ${esc(new Date(l.stale_since).toLocaleDateString())}</span>` : '');
const plural = (n, w) => `${n} ${w}${n === 1 ? '' : 's'}`;
const num = (n) => `<span class="num">${esc(n)}</span>`;
const mono = (s) => `<span class="mono">${esc(s)}</span>`;
const cap = (s) => String(s || '').charAt(0).toUpperCase() + String(s || '').slice(1);
const pct = (x) => `${Math.round((x || 0) * 100)}%`;
// Claude Code subscription usage as the CLI reports it (rate_limit_event): fractions of the 5-hour and 7-day windows
const usageText = (u) => {
  if (!u) return '';
  const reset = u.resets_at ? new Date(u.resets_at * 1000) : null;
  if (reset && reset < new Date()) return 'The 5-hour window has reset since the last review';
  const at = reset ? ` · resets ${reset.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })}` : '';
  return `5-hour window ${pct(u.five_hour)} used · 7-day ${pct(u.seven_day)}${at}`;
};
// the whole usage answer: the Claude Code window (usage) and this month's tokens and estimated cost (month)
const getUsageAll = () => api('/api/usage').catch(() => null);
const kTok = (n) => (n >= 1e6 ? `${(n / 1e6).toFixed(1)}M` : n >= 1e3 ? `${(n / 1e3).toFixed(1)}k` : String(n || 0));
// tokens and estimated cost: "12.3k tokens in · 2.1k out · ≈ $0.04 (estimate)"; local models cost nothing per run
const tokText = (t, usd) => `${kTok(t?.in)} tokens in · ${kTok(t?.out)} out${isLocal() ? ' · runs locally, no per-run cost' : ` · ≈ $${(usd || 0).toFixed(2)} (estimate)`}`;
// what a usage line says: the Claude Code 5-hour window when there is one, else this month's tokens and cost
const usageLine = (x) => (x?.usage ? usageText(x.usage) : x?.month && (x.month.runs || x.month.in) ? `This month: ${tokText(x.month, x.month.usd)}` : '');
const enc = encodeURIComponent;
const flash = (el) => { if (!el) return; el.classList.remove('flash'); void el.offsetWidth; el.classList.add('flash'); setTimeout(() => el.classList.remove('flash'), 1200); };
const tilde = (p) => String(p || '').replace(/^\/(Users|home)\/[^/]+/, '~');
const PR_RE = /^(?:https?:\/\/github\.com\/)?([\w.-]+)\/([\w.-]+)(?:\/pull\/|#)(\d+)/;
const isMac = /Mac|iPhone|iPad/.test(navigator.platform);
const MOD = isMac ? '⌘' : 'Ctrl ';
const TOP = parseInt(getComputedStyle(document.documentElement).getPropertyValue('--top'), 10) || 48;

// ---------- loading: one visual language for whatever loads, refetches or runs ----------
// skeleton(kind, n)       placeholders shaped like the content they stand in for (rows, kpi, dl, chat, card, map, code…)
// pace(p, t0)             p's value, held so a placeholder that showed stays up long enough to read (no flash)
// loadInto(box, p, kind)  a region's data: a skeleton the first time, then the old content kept while it refetches
// refreshing(el, p)       old content stays, dimmed, with a "Refreshing…" pill over it, until p settles
// busy(btn, label, work)  a button runs work: spinner and label (e.g. "Syncing…"), width kept, a check on success
// progress()              the thin bar under the top bar: route changes and every GET (api) that isn't quiet
// live(el, o)             long work without its own panel (dreaming, an import): an animated strip with the elapsed time
// say(text)               a polite announcement for screen readers
// Nothing flashes: placeholders and spinners show only after WAIT ms, and once shown they stay at least MIN_SHOW ms.
const WAIT = 150, MIN_SHOW = 300;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const say = (t) => { const el = $('#sr-live'); if (!el) return; el.textContent = ''; setTimeout(() => { el.textContent = t; }, 40); };
let skAt = 0; // when the page's skeleton went in (mount): pace() holds the content back from that
async function pace(p, t0 = skAt) {
  let v, err, ok = true;
  try { v = await p; } catch (e) { ok = false; err = e; }
  const dt = performance.now() - t0;
  if (dt > WAIT && dt < WAIT + MIN_SHOW) await sleep(WAIT + MIN_SHOW - dt);
  if (!ok) throw err;
  return v;
}
// a skeleton block: w is its width (any CSS length); cls: l (a 20px text line, the default), s (secondary), xl (a
// 32px figure), h (a heading), c (a circle), il (inline in text), r (pushed right), hide-sm/hide-md (as the column)
const sb = (w, cls = 'l', style = '') => `<i class="skel ${cls}" style="width:${w}${style ? `;${style}` : ''}"></i>`;
const SKW = [74, 58, 88, 52, 68, 82, 46, 64];
const skw = (i, less = 0) => `${SKW[i % SKW.length] - less}%`;
// a skeleton already on screen is replaced by the next without the reveal delay, so a page in stages doesn't blink
const skShown = (root = app) => !!$('.sk', root) && performance.now() - skAt > WAIT;
function skeleton(kind, n = 3, o = {}) {
  const rep = (f, k = n) => Array.from({ length: k }, (_, i) => f(i)).join('');
  const field = (i) => `<div class="sk-f">${sb(`${7 + (i * 3) % 6}em`, 's')}${sb('min(100%, 480px)', 'in')}${sb(skw(i + 2, 8), 's')}</div>`;
  const B = {
    lines: () => rep((i) => sb(i === n - 1 ? '42%' : skw(i))),
    head: () => `<div class="sk-head">${o.lead ? sb('24px', 'c', 'height:24px') : ''}${sb(o.w || '42%', 'xl')}</div>${o.meta === false ? '' : sb(o.meta || '58%', 's')}`,
    rows: () => `${o.head === false ? '' : `<div class="sk-th">${sb('9em', 's')}</div>`}${rep((i) => `<div class="sk-r"><div class="sk-r1">${o.avatar ? sb('20px', 'c', 'height:20px') : ''}<div>${sb(skw(i, 12))}${sb(`${24 + (i * 7) % 18}%`, 's')}</div></div>${o.compact ? '' : `${sb('7em', 'hide-sm')}${sb('4em', 'hide-md')}`}${sb('6.5em', 'hide-sm')}${sb('4.5em')}</div>`)}`,
    kpi: () => `<div class="kpi">${rep((i) => `<div class="kpi-c">${sb(`${48 + (i * 9) % 30}%`, 's')}${sb(`${30 + (i * 13) % 25}%`, 'xl')}${sb(`${50 + (i * 11) % 30}%`, 's')}</div>`)}</div>`,
    list: () => rep((i) => `<div class="sk-li">${sb('8px', 'c dt', 'height:8px')}<div>${sb(skw(i, 14))}${sb(`${30 + (i * 9) % 20}%`, 's')}</div>${sb('6.5em', 'bt')}</div>`),
    dl: () => rep((i) => `<div class="sk-dl">${sb(`${5 + (i * 2) % 5}em`, 's')}${sb(skw(i + 3, 20))}</div>`),
    chat: () => rep((i) => (i % 2 ? `<div class="sk-m me">${sb(`${42 + (i * 11) % 30}%`, 'bub')}</div>`
      : `<div class="sk-m">${sb('26px', 'c', 'height:26px')}<div class="sk-mb">${sb('5em', 's')}${rep((j) => sb(j === 2 ? '46%' : skw(i + j, 6)), 3)}</div></div>`)),
    card: () => `<div class="sk-card">${sb('34%', 's')}${sb('68%', 'xl')}${sb('28%', 's')}${rep((i) => sb(i === n - 1 ? '52%' : skw(i)))}<div class="sk-acts">${sb('5em', 'bt')}${sb('8em', 'bt')}${sb('6em', 'bt')}</div></div>`,
    code: () => `<div class="sk-code"><div class="sk-cap">${sb('7em', 's')}</div>${rep((i) => `<div class="sk-ln${i % 5 === 2 ? ' d' : i % 5 === 3 ? ' a' : ''}">${sb('2.2em', 's')}${sb(`${18 + (i * 17) % 60}%`, 's', `margin-left:${(i % 3) * 2}ch`)}</div>`, n || 8)}</div>`,
    form: () => rep(field) + sb('6em', 'bt'),
    tabs: () => `<div class="sk-tabs">${rep((i) => sb(`${4 + (i * 3) % 5}em`, 's'))}</div>`,
    toolbar: () => `<div class="sk-tools">${sb('280px', 'in')}${sb('150px', 'in hide-sm')}${sb('110px', 'in hide-sm')}</div>`,
    spark: () => `<div class="sk-spark">${rep((i) => `<i class="skel" style="height:${12 + ((i * 37) % 70)}%"></i>`, 30)}</div>${sb('100%', 's')}`,
    side: () => rep((i) => `<div class="sk-side">${sb(skw(i, 10))}${sb(`${30 + (i * 9) % 25}%`, 's')}</div>`),
    // the map: repositories round a ring and the links between them, drawing in turn
    map: () => {
      const k = Math.max(3, n), R = 120, at = (i) => [200 + R * Math.cos((2 * Math.PI * i) / k - Math.PI / 2), 160 + R * Math.sin((2 * Math.PI * i) / k - Math.PI / 2)];
      const edges = rep((i) => { const [x1, y1] = at(i), [x2, y2] = at((i + 2) % k); return `<line class="sk-e" x1="${x1}" y1="${y1}" x2="${x2}" y2="${y2}" pathLength="1" style="--i:${i}"/>`; }, k);
      const nodes = rep((i) => { const [x, y] = at(i); return `<rect class="sk-n" x="${x - 46}" y="${y - 14}" width="92" height="28" rx="6" style="--i:${i}"/>`; }, k);
      return `<svg class="sk-map-art" viewBox="0 0 400 320" preserveAspectRatio="xMidYMid meet">${edges}${nodes}</svg>`;
    },
  };
  const now = o.now ?? skShown();
  return `<div class="sk sk-k-${kind}${now ? ' sk-now' : ''}${o.cls ? ` ${o.cls}` : ''}" aria-hidden="true">${B[kind]()}</div>`;
}
const skH = (w = '9em') => `<div class="sk-h2">${sb(w, 'h')}</div>`; // a section heading's place

// loadInto: the first time, box shows a skeleton until p settles (held by pace); once box has drawn its content
// (box.dataset.ready), the old content stays, dimmed, while p refetches it.
// A skeleton already in box (drawn with the page) is kept, and paced from when it went in (box.dataset.skAt).
// kind may be a list of [kind, n, o], for a region of several shapes (a form above a table).
const skeletons = (kind, n, o) => (Array.isArray(kind) ? kind.map(([k, n2, o2]) => skeleton(k, n2, { ...o, ...o2 })).join('') : skeleton(kind, n, o));
function loadInto(box, p, kind, n, o) {
  if (!box) return Promise.resolve(p);
  if (box.dataset.ready) return refreshing(box, p);
  if (!$(':scope > .sk', box)) { box.innerHTML = skeletons(kind, n, { now: false, ...o }); box.dataset.skAt = performance.now(); }
  box.setAttribute('aria-busy', 'true');
  return pace(p, +box.dataset.skAt || skAt).finally(() => {
    box.removeAttribute('aria-busy');
    setTimeout(() => { if (!$('#app .sk')) app.removeAttribute('aria-busy'); }, 0); // the page is busy while any of it is a skeleton
  });
}

// refreshing: el keeps what it shows, dimmed, with a small "Refreshing…" pill over its top (no layout shift).
// Overlapping refreshes of one element (a search typed fast) share one pill: it goes when the last one settles.
const RF = new WeakMap();
function refreshing(el, p, label = 'Refreshing…') {
  if (!el) return Promise.resolve(p);
  const st = RF.get(el) || { n: 0, pill: null, shown: 0, t: 0 };
  RF.set(el, st);
  if (++st.n === 1 && !st.pill) st.t = setTimeout(() => {
    st.shown = performance.now();
    el.classList.add('is-refreshing'); el.setAttribute('aria-busy', 'true');
    st.pill = Object.assign(document.createElement('span'), { className: 'rf' });
    st.pill.setAttribute('role', 'status');
    st.pill.innerHTML = `<span class="spin" aria-hidden="true"></span>${esc(label)}`;
    el.append(st.pill);
  }, WAIT);
  const end = async () => {
    if (st.shown) { const left = MIN_SHOW - (performance.now() - st.shown); if (left > 0) await sleep(left); }
    if (--st.n > 0) return;
    clearTimeout(st.t);
    st.pill?.remove(); st.pill = null; st.shown = 0;
    el.classList.remove('is-refreshing'); el.removeAttribute('aria-busy');
  };
  return Promise.resolve(p).then(async (v) => { await end(); return v; }, async (e) => { await end(); throw e; });
}

// busy: btn runs work (a promise, or a function returning one). Clicks and submits are refused at once; after WAIT a
// spinner and label replace its content, its width kept (a longer label widens it once, to fit, until the work
// ends); it stays focusable and named. o.done: a check and this label for a moment on success; o.lock:
// other controls disabled meanwhile; o.elapsed: the seconds after the label; o.ctl gets label(t), to change what it
// says while it works. Resolves or rejects as work does.
function busy(btn, label, work, o = {}) {
  const run = () => (typeof work === 'function' ? work() : work);
  if (!btn?.isConnected || btn.getAttribute('aria-busy') === 'true') return Promise.resolve().then(run);
  const html = btn.innerHTML, width = btn.style.width, lock = (o.lock || []).filter((x) => x && x !== btn && !x.disabled);
  const field = btn.matches('select, input');
  if (!field) btn.style.width = `${btn.getBoundingClientRect().width}px`;
  btn.setAttribute('aria-busy', 'true'); btn.setAttribute('aria-disabled', 'true'); // a field shows its spinner in CSS
  lock.forEach((x) => (x.disabled = true));
  let shown = 0, clock = null, mine = html; // mine: what busy last drew; a caller that relabels the button meanwhile keeps its label
  if (o.ctl) o.ctl.label = (t) => { label = t; const x = $('.bz-t', btn); if (x) { x.textContent = t; fit(); } if (shown) say(t); }; // a label that moves on (Adding 2 of 3…)
  const paint = (inner, cls = '') => {
    if (btn.innerHTML !== mine) return;
    btn.innerHTML = `<span class="bz-o" aria-hidden="true">${html}</span><span class="bz-l${cls}">${inner}</span>`;
    mine = btn.innerHTML;
    fit();
  };
  // a label longer than the button (Resume → Resuming…) widens it, to fit, and it holds that width until the work
  // ends; only where it can't grow (a full-width row) does the spinner show alone, the label still read out
  const fit = () => {
    const l = $('.bz-l', btn);
    if (!l) return;
    btn.classList.remove('bz-tight');
    l.style.maxWidth = 'none'; // its natural width, measured uncapped
    const need = l.getBoundingClientRect().width;
    l.style.maxWidth = '';
    const cs = getComputedStyle(btn), room = () => btn.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight);
    if (need > room() + 0.5) btn.style.width = `${parseFloat(btn.style.width) + need - room() + 1}px`;
    btn.classList.toggle('bz-tight', need > room() + 1);
    mine = btn.innerHTML; // its own changes (the clock, a new label) are still its own when it restores
  };

  const t0 = performance.now();
  const show = setTimeout(() => {
    shown = performance.now();
    btn.classList.add('is-busy');
    if (field) return;
    paint(`<span class="spin" aria-hidden="true"></span><span class="bz-t">${esc(label)}</span>`);
    if (o.elapsed) clock = setInterval(() => { const t = $('.bz-t', btn); if (t) { t.textContent = `${label} ${fmtDur(performance.now() - t0)}`; fit(); } }, 1000);
  }, WAIT);
  const long = setTimeout(() => say(label), 1000); // a long one is announced; a quick one only shows
  const finish = async (ok) => {
    clearTimeout(show); clearTimeout(long); clearInterval(clock);
    if (shown) { const left = MIN_SHOW - (performance.now() - shown); if (left > 0) await sleep(left); }
    if (ok && o.done && btn.isConnected && !field) {
      btn.classList.add('is-busy');
      paint(`${ICON.check}<span class="bz-t">${esc(o.done)}</span>`, ' bz-ok');
      say(o.done);
      await sleep(1100);
    }
    btn.classList.remove('is-busy', 'bz-tight');
    if (!field) { if (btn.innerHTML === mine) btn.innerHTML = html; btn.style.width = width; }
    btn.removeAttribute('aria-busy'); btn.removeAttribute('aria-disabled');
    lock.forEach((x) => { if (x.isConnected) x.disabled = false; });
  };
  return Promise.resolve().then(run).then(async (v) => { await finish(true); return v; }, async (e) => { await finish(false); throw e; });
}
// busyFor: busy until the returned end() is called, for work that is easier to write around it than inside it
const busyFor = (btn, label, o) => { let end; busy(btn, label, new Promise((r) => (end = r)), o).catch(() => {}); return () => end(); };
// okMark: a check and label on a button for a moment (a section drawn again after a save: its new Save button)
function okMark(btn, label = 'Saved') {
  if (!btn) return;
  busy(btn, '', Promise.resolve(), { done: label });
}
// a busy button refuses clicks and its form's submits (it isn't disabled, so it keeps focus and its name)
document.addEventListener('click', (e) => { if (e.target.closest?.('[aria-busy="true"][aria-disabled="true"]')) { e.preventDefault(); e.stopImmediatePropagation(); } }, true);
document.addEventListener('submit', (e) => {
  const f = e.target, sub = e.submitter || $('[type="submit"], button:not([type])', f);
  if (sub?.getAttribute('aria-busy') === 'true') { e.preventDefault(); e.stopImmediatePropagation(); }
}, true);

// progress: the thin bar along the bottom edge of the top bar. Counted, so overlapping loads share it; it shows only
// after WAIT and stays at least MIN_SHOW, then runs to the end and fades. Returns done().
const PROG = { n: 0, t: 0, shown: 0, hide: 0 };
function progress() {
  const el = $('#topbar');
  if (!el) return () => {};
  if (++PROG.n === 1) {
    clearTimeout(PROG.hide);
    if (!el.classList.contains('on')) { el.classList.remove('fin'); PROG.t = setTimeout(() => { el.classList.add('on'); PROG.shown = performance.now(); }, WAIT); }
  }
  let done = false;
  return () => {
    if (done) return;
    done = true;
    if (--PROG.n > 0) return;
    clearTimeout(PROG.t);
    if (!el.classList.contains('on')) return;
    PROG.hide = setTimeout(() => {
      if (PROG.n) return;
      el.classList.add('fin');
      PROG.hide = setTimeout(() => { if (!PROG.n) el.classList.remove('on', 'fin'); }, 260);
    }, Math.max(0, MIN_SHOW - (performance.now() - PROG.shown)));
  };
}

// live: long work that has no panel of its own (dreaming, reading an import): an animated strip in el with what is
// happening, the time since it started and how long it usually takes. Returns stop().
function live(el, { title, hint = '' }) {
  if (!el) return () => {};
  const t0 = Date.now();
  el.innerHTML = `<div class="wk" role="status"><span class="typing" aria-hidden="true"><i></i><i></i><i></i></span><div class="wk-b"><p><b>${esc(title)}</b> <span class="muted num wk-el">0s</span>${hint ? `<span class="muted"> · ${esc(hint)}</span>` : ''}</p><div class="run-bar" aria-hidden="true"><i></i></div></div></div>`;
  el.hidden = false;
  const tick = setInterval(() => { const s = $('.wk-el', el); if (!s?.isConnected) return clearInterval(tick); s.textContent = fmtDur(Date.now() - t0); }, 1000);
  return () => { clearInterval(tick); el.innerHTML = ''; };
}

const ic = (d) => `<svg class="ic" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${d}</svg>`;
const ICON = {
  mark: '<svg class="mark" viewBox="0 0 32 32" width="16" height="16" aria-hidden="true"><path d="M16 3 29 27H3z" fill="currentColor"/><path class="facet" d="M16 3 20 27H3z"/></svg>',
  home: ic('<path d="M2.5 7 8 2.5 13.5 7v6.5h-3.5v-4h-4v4H2.5z"/>'),
  refresh: ic('<path d="M13 8a5 5 0 1 1-1.46-3.54M13 2.5v3h-3"/>'),
  send: ic('<path d="M8 13V3.5M3.75 7.5 8 3.25l4.25 4.25"/>'),
  single: ic('<rect x="2.5" y="4" width="11" height="8" rx="1"/><path d="M5 7h6M5 9.5h3.5"/>'),
  cards: ic('<rect x="2.5" y="2.5" width="11" height="3" rx=".75"/><rect x="2.5" y="6.75" width="11" height="3" rx=".75"/><rect x="2.5" y="11" width="11" height="3" rx=".75"/>'),
  list: ic('<path d="M6 4h7.5M6 8h7.5M6 12h7.5M2.5 4h.5M2.5 8h.5M2.5 12h.5"/>'),
  inbox: ic('<path d="M2.5 9.5 4 3.5h8l1.5 6v3a1 1 0 0 1-1 1h-9a1 1 0 0 1-1-1z"/><path d="M2.5 9.5h3.2l.8 1.5h3l.8-1.5h3.2"/>'),
  repo: ic('<path d="M3.5 12.5v-9a1 1 0 0 1 1-1h8v9h-8a1 1 0 0 0-1 1 1 1 0 0 0 1 1h8"/>'),
  chart: ic('<path d="M2.5 13.5h11M4.5 11V8M8 11V4M11.5 11V6.5"/>'),
  book: ic('<path d="M8 4C6.5 3 4.5 2.5 2.5 2.5v10c2 0 4 .5 5.5 1.5 1.5-1 3.5-1.5 5.5-1.5v-10C11.5 2.5 9.5 3 8 4zM8 4v10"/>'),
  gear: ic('<circle cx="8" cy="8" r="2"/><path d="M8 1.5v2M8 12.5v2M1.5 8h2M12.5 8h2M3.4 3.4l1.4 1.4M11.2 11.2l1.4 1.4M3.4 12.6l1.4-1.4M11.2 4.8l1.4-1.4"/>'),
  search: ic('<circle cx="7" cy="7" r="4.5"/><path d="M10.5 10.5 14 14"/>'),
  plus: ic('<path d="M8 3v10M3 8h10"/>'),
  menu: ic('<path d="M2.5 4h11M2.5 8h11M2.5 12h11"/>'),
  sidebar: ic('<rect x="2" y="2.5" width="12" height="11" rx="1.5"/><path d="M6 2.5v11"/>'),
  external: ic('<path d="M9.5 2.5h4v4M13.5 2.5l-6 6M11.5 9.5v3a1 1 0 0 1-1 1h-7a1 1 0 0 1-1-1v-7a1 1 0 0 1 1-1h3"/>'),
  copy: ic('<rect x="5.5" y="5.5" width="8" height="8" rx="1"/><path d="M10.5 5.5v-2a1 1 0 0 0-1-1h-6a1 1 0 0 0-1 1v6a1 1 0 0 0 1 1h2"/>'),
  alert: ic('<path d="M8 2.5l6 11H2z"/><path d="M8 6.5v3M8 11.5v.01"/>'),
  sunmoon: ic('<circle cx="8" cy="8" r="5.5"/><path d="M8 2.5a5.5 5.5 0 0 1 0 11z" fill="currentColor"/>'),
  keyboard: ic('<rect x="1.5" y="4" width="13" height="8" rx="1"/><path d="M4 6.5h.01M6.5 6.5h.01M9 6.5h.01M11.5 6.5h.01M5 9.5h6"/>'),
  checkc: ic('<circle cx="8" cy="8" r="6"/><path d="M5.5 8.2 7.2 10l3.3-3.7"/>'),
  trash: ic('<path d="M2.5 4h11M6 4V2.5h4V4M4 4l.7 9.5h6.6L12 4M6.5 6.5v5M9.5 6.5v5"/>'),
  more: '<svg class="ic" width="16" height="16" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true"><circle cx="3" cy="8" r="1.3"/><circle cx="8" cy="8" r="1.3"/><circle cx="13" cy="8" r="1.3"/></svg>',
  chev: ic('<path d="M4 6l4 4 4-4"/>'),
  left: ic('<path d="M10 3.5 5.5 8l4.5 4.5"/>'),
  right: ic('<path d="M6 3.5 10.5 8 6 12.5"/>'),
  updown: ic('<path d="M5.5 6 8 3.5 10.5 6M5.5 10 8 12.5 10.5 10"/>'),
  check: ic('<path d="M3 8.5l3 3 7-7"/>'),
  x: ic('<path d="M4 4l8 8M12 4l-8 8"/>'),
  chat: ic('<path d="M2.5 3.5a1 1 0 0 1 1-1h9a1 1 0 0 1 1 1v6.5a1 1 0 0 1-1 1H7l-3 2.5V11h-.5a1 1 0 0 1-1-1z"/>'),
  clock: ic('<circle cx="8" cy="8" r="6"/><path d="M8 4.5V8l2.5 1.5"/>'),
  play: ic('<path d="M5 3.5v9l7-4.5z"/>'),
  lock: ic('<rect x="3.5" y="7" width="9" height="6.5" rx="1"/><path d="M5.5 7V5a2.5 2.5 0 0 1 5 0v2"/>'),
  every: ic('<path d="M13 8a5 5 0 1 1-1.46-3.54M13 2.5v3h-3"/><path d="M8 5.5V8l1.5 1"/>'),
  cal: ic('<rect x="2.5" y="3.5" width="11" height="10" rx="1"/><path d="M2.5 6.5h11M5.5 2v3M10.5 2v3"/>'),
  code: ic('<path d="M6 4.5 2.5 8 6 11.5M10 4.5 13.5 8 10 11.5"/>'),
  off: ic('<circle cx="8" cy="8" r="6"/><path d="M4 12 12 4"/>'),
};

// ---------- markdown (escape first, then a small safe subset) ----------
// inline: code, bold, emphasis and links. links false for text a model or a member wrote next to a decision (a
// dreaming item's reason, a bypass note): a trusted-looking link beside Keep is where a prompt injection would aim.
function inline(s, links = true) {
  const t = s
    .replace(/`([^`]+)`/g, (_, c) => `<code>${c}</code>`)
    .replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>')
    .replace(/(^|[^*])\*([^*\s][^*]*)\*/g, '$1<em>$2</em>');
  return (links ? t.replace(/\[([^\]]+)\]\((https?:\/\/[^)\s]+)\)/g, '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>') : t)
    .replace(/&lt;(\/?)(sub|sup|b|i|code|strong|em|br)&gt;/g, '<$1$2>');
}
function md(src) {
  const lines = esc(String(src ?? '').replace(/<!--[\s\S]*?-->/g, '')).split('\n');
  let out = '', i = 0;
  while (i < lines.length) {
    const l = lines[i];
    const fence = l.match(/^(`{3,})(\w*)/);
    if (fence) {
      const buf = []; i++;
      while (i < lines.length && !lines[i].startsWith(fence[1])) buf.push(lines[i++]);
      i++;
      out += `<pre${fence[2] === 'suggestion' ? ' class="sugg"' : ''}><code>${buf.join('\n')}</code></pre>`;
      continue;
    }
    if (/^&lt;\/?(details|summary)&gt;/.test(l.trim()) || /^&lt;summary&gt;.*&lt;\/summary&gt;$/.test(l.trim())) {
      out += l.trim().replace(/&lt;(\/?)(details|summary)&gt;/g, '<$1$2>').replace(/&lt;(\/?)code&gt;/g, '<$1code>'); i++; continue;
    }
    if (/^\|.*\|\s*$/.test(l) && /^\|[\s:|-]+\|\s*$/.test(lines[i + 1] || '')) {
      const row = (r) => r.trim().slice(1, -1).split(/(?<!\\)\|/).map((c) => inline(c.trim().replace(/\\\|/g, '|')));
      out += '<table><thead><tr>' + row(l).map((c) => `<th>${c}</th>`).join('') + '</tr></thead><tbody>';
      i += 2;
      while (i < lines.length && /^\|.*\|\s*$/.test(lines[i])) out += '<tr>' + row(lines[i++]).map((c) => `<td>${c}</td>`).join('') + '</tr>';
      out += '</tbody></table>';
      continue;
    }
    const h = l.match(/^(#{1,4})\s+(.*)/);
    if (h) { out += `<h${h[1].length + 1}>${inline(h[2])}</h${h[1].length + 1}>`; i++; continue; }
    if (/^\s*([-*]|\d+\.)\s+/.test(l)) {
      const ordered = /^\s*\d+\./.test(l);
      out += ordered ? '<ol>' : '<ul>';
      while (i < lines.length && /^\s*([-*]|\d+\.)\s+/.test(lines[i])) {
        let item = lines[i++].replace(/^\s*([-*]|\d+\.)\s+/, ''), tail = '';
        // continuation lines join the item; an indented ``` fence becomes a code block inside it
        while (i < lines.length && (/^\s{2,}\S/.test(lines[i]) || (/^\s*$/.test(lines[i]) && /^\s{2,}`{3}/.test(lines[i + 1] || ''))) && !/^\s*([-*]|\d+\.)\s+/.test(lines[i])) {
          const f = lines[i].match(/^(\s+)(`{3,})/);
          if (!f) { if (lines[i].trim()) { if (tail) break; item += ' ' + lines[i].trim(); } i++; continue; }
          const buf = []; i++;
          while (i < lines.length && !lines[i].trim().startsWith(f[2])) buf.push(lines[i++].replace(new RegExp(`^ {0,${f[1].length}}`), ''));
          i++;
          tail += `<pre><code>${buf.join('\n')}</code></pre>`;
        }
        out += `<li>${inline(item)}${tail}</li>`;
      }
      out += ordered ? '</ol>' : '</ul>';
      continue;
    }
    if (l.startsWith('&gt;')) { out += `<blockquote>${inline(l.replace(/^&gt;\s?/, ''))}</blockquote>`; i++; continue; }
    if (!l.trim()) { i++; continue; }
    const para = [l]; i++;
    while (i < lines.length && lines[i].trim() && !/^(#{1,4}\s|`{3}|\s*([-*]|\d+\.)\s|\||&gt;|&lt;\/?(details|summary))/.test(lines[i])) para.push(lines[i++]);
    out += `<p>${inline(para.join(' '))}</p>`;
  }
  return out;
}

const avatar = (url, size = 20, alt = '') => (/^https:\/\/([a-z0-9-]+\.)*githubusercontent\.com\//.test(url || '') ? `<img class="av" src="${esc(url)}&s=${size * 2}" width="${size}" height="${size}" alt="${esc(alt)}" loading="lazy">` : /^https:\/\/lh\d\.googleusercontent\.com\//.test(url || '') ? `<img class="av" src="${esc(url)}" width="${size}" height="${size}" alt="${esc(alt)}" loading="lazy" referrerpolicy="no-referrer">` : `<span class="av av-ph" style="width:${size}px;height:${size}px;font-size:${Math.round(size * 0.4)}px" aria-hidden="true">${esc(initials(alt))}</span>`);
// initials: up to two letters for a picture-less avatar ("Ada Lovelace" → "AL", "ana@x.com" → "A"); empty without a name.
const initials = (s) => { const w = String(s || '').replace(/@.*/, '').split(/[\s._-]+/).filter(Boolean); return w.length ? (w[0][0] + (w.length > 1 ? w[w.length - 1][0] : '')).toUpperCase() : ''; };
const ownerAvatar = (repo, size = 20) => avatar(`https://avatars.githubusercontent.com/${enc(repo.split('/')[0])}?v=4`, size);
const editsKey = (id) => `prism:edits:${id}`;
const loadEdits = (id) => { try { return JSON.parse(localStorage.getItem(editsKey(id))) || {}; } catch { return {}; } };

// ---------- 2. api and state ----------
const pref = (k, d) => localStorage.getItem(`prism:${k}`) || d;
const setPref = (k, v, d) => (v === d ? localStorage.removeItem(`prism:${k}`) : localStorage.setItem(`prism:${k}`, v));
// How model runs are paid for (server: billing). On a Claude subscription the CLI's dollars are a list-price estimate
// of usage, not a bill, so the UI says "usage" and "usage limit"; with an API key they are spend, estimated from a
// price table; a local model (Ollama) costs nothing per run.
let BILLING = null; // 'api' | 'subscription' | 'local' once /api/me answers
let PROVIDER = { id: '', label: 'the model' }; // the model provider reviews run on, once /api/me answers
const onSub = () => BILLING === 'subscription';
const isLocal = () => BILLING === 'local';
const loadMe = () => api('/api/me').then((m) => {
  if (m && !m.error) { BILLING = m.billing || m.claude_billing || BILLING; if (m.provider) PROVIDER = { id: m.provider, label: m.provider_label || m.provider }; }
  return m;
}).catch((e) => ({ error: e.message }));
let ME_P = loadMe();
const modelOK = (me) => (me.model_ok ?? me.claude_ok) !== false;
const PROV_LABEL = { claudecode: 'Claude Code', anthropic: 'Anthropic API', openai: 'OpenAI', ollama: 'Ollama', litellm: 'LiteLLM' };
const provLabel = (me) => me.provider_label || PROV_LABEL[me.provider] || me.provider || 'Claude Code';
// a review's runs: who ran them (provider · model), and their cost in the wording of how each provider bills
const runsCost = (runs) => {
  const usd = runs.reduce((a, x) => a + (x.cost_usd || 0), 0), ps = new Set(runs.map((x) => x.provider || 'claudecode'));
  if ([...ps].every((p) => p === 'ollama')) return 'runs locally, no per-run cost';
  if ([...ps].every((p) => p === 'claudecode') && onSub()) return `Usage: ≈ $${usd.toFixed(2)} at list price (an estimate, not a bill)`;
  return `Cost: ≈ $${usd.toFixed(2)} (an estimate from list prices)`;
};
const runsTitle = (runs) => {
  const who = [...new Set(runs.map((x) => [PROV_LABEL[x.provider || 'claudecode'] || x.provider, x.model].filter(Boolean).join(' · ')))];
  return `${who.join('\n')}${who.length ? '\n' : ''}${runsCost(runs)}`;
};
// tokens in and out over a review's runs, for providers prism runs itself (Claude Code reports its own usage)
const runsTokens = (runs) => {
  if (!runs.length || runs.every((x) => (x.provider || 'claudecode') === 'claudecode')) return '';
  const t = runs.reduce((a, x) => ({ in: a.in + (x.tokens?.in || 0) + (x.tokens?.cache_read || 0) + (x.tokens?.cache_write || 0), out: a.out + (x.tokens?.out || 0) }), { in: 0, out: 0 });
  return t.in || t.out ? `${num(kTok(t.in))} in · ${num(kTok(t.out))} out <span class="muted">· ${esc(runsCost(runs).replace(/^Cost: /, ''))}</span>` : '';
};
// Onboarding gate: until prism has a database and an admin account, the token link sees only setup (the server
// enforces the same: 503 without a database, 409 on writes before the account).
let GATED = false;
const gateOf = (me) => !!(me && !me.error && (me.needs_database || (me.needs_account && me.via_token)));
function applyGate(me) {
  GATED = gateOf(me);
  document.documentElement.classList.toggle('onb', GATED);
  if (!GATED) refreshSummary();
}
// The summary of the reviews (GET /api/summary: counts per repository, the last 30 days, the few reviews the
// Overview and the sidebar show) is shared by the sidebar, the Overview, Repositories and Insights; no page loads
// every review. Moving between pages reuses it for SUM_TTL; starting, stopping, submitting or deleting a review
// refreshes it. The Reviews page reads its rows a page at a time (pagedReviews).
let SUM_P, SUM_AT = 0;
const SUM_TTL = 30000;
const TZ = (() => { try { return Intl.DateTimeFormat().resolvedOptions().timeZone || ''; } catch { return ''; } })();
function refreshSummary() {
  SUM_AT = Date.now();
  SUM_P = api(`/api/summary?${new URLSearchParams({ tz: TZ, recent: recentIds().join(',') })}`);
  SUM_P.then(paintSide, () => { SUM_AT = 0; paintSide(null); });
  return SUM_P;
}
const summaryStale = () => { SUM_AT = 0; };
// the repository's row of the summary (names are case-insensitive), or an empty one
const sameRepo = (a, b) => String(a).toLowerCase() === String(b).toLowerCase();
const repoSum = (s, repo) => s?.repos?.find((x) => sameRepo(x.repo, repo)) || { repo, reviews: 0, triage: 0, last_at: '', verified: 0, uncertain: 0, refuted: 0, with_findings: 0 };
const STATS = new Map();
const statsFor = (repo) => { if (!STATS.has(repo)) STATS.set(repo, api(`/api/stats?repo=${enc(repo)}`).catch(() => null)); return STATS.get(repo); };
// every repository's stats in one call: {decisions, total, categories, by_repo: [per-repo stats]}
const allStats = () => { if (!STATS.has('')) STATS.set('', api('/api/stats').catch(() => null)); return STATS.get(''); };
const repoOf = (r) => `${r.pr.owner}/${r.pr.repo}`;
// prism posts finished reviews itself; a person posts only when an admin held posting, or prism's own post failed
const personPosts = (r) => r.status === 'done' && !r.submitted && (!!r.manual || !!r.post_error);
// the pull request's state (server: prstate.go): a review of a merged or closed one can't be posted, so it waits
// under Closed instead of Waiting to post, and comes back when the pull request is reopened
const prClosed = (r) => r.pr_state === 'merged' || r.pr_state === 'closed';
// prism's own post of a finished review stopped and waits for a person (recovery.go: a crash loop), so nothing posts
const postStuck = (r) => r.status === 'done' && !r.submitted && r.recovery?.state === 'needs_attention';
const DEPTHS = [
  ['auto', 'Auto', 'prism picks Quick for small changes and Standard otherwise.'],
  ['quick', 'Quick', 'One pass with the fast model. Lightest usage, about a quarter of a standard review.'],
  ['standard', 'Standard', 'Full review, includes the Explainer. Most reviews use this.'],
  ['deep', 'Deep', 'Most thorough: sharded review, second votes. About 2-3x the usage of standard. Asks you to confirm.'],
];

// Starts a review. The server answers 409 when it wants a confirmation first (deep, or model usage is high).
const startReviewReq = (url, depth, confirm, extra = {}) => api('/api/reviews', { method: 'POST', body: { url, ...(depth && depth !== 'auto' ? { depth } : {}), ...(confirm ? { confirm: true } : {}), ...extra } });

// ---------- 3. shell ----------
// PAGES are the app's pages: nav key, hash, icon, label and the letter of its G chord (sidebar, palette, shortcuts).
const PAGES = [['overview', '#/', 'home', 'Overview', 'O'], ['triage', '#/reviews?status=triage', 'inbox', 'Waiting to post', 'T'], ['reviews', '#/reviews', 'list', 'Reviews', 'R'], ['repos', '#/repos', 'repo', 'Repositories', 'P'], ['insights', '#/insights', 'chart', 'Insights', 'I'], ['learnings', '#/learnings', 'book', 'Learnings', 'L'], ['schedules', '#/schedules', 'clock', 'Schedules', 'C'], ['settings', '#/settings', 'gear', 'Settings', 'S']];
const CHORDS = Object.fromEntries(PAGES.map((p) => [p[4].toLowerCase(), p[1]]));
const navLink = ([k, href, icon, label, key]) => `<a href="${href}" data-nav="${k}" data-tip="${label} · G ${key}">${ICON[icon]}<span class="lbl">${label}</span><span class="cnt num" data-cnt="${k}"></span></a>`;
const narrow = matchMedia('(max-width: 899px)');

function renderShell() {
  $('#side').innerHTML = `<div class="side-h"><button class="ws" id="ws" type="button" aria-haspopup="menu" aria-expanded="false" aria-label="Workspace">${ICON.mark}<span class="ws-t" title="prism · Self-hosted workspace"><b>prism</b><span>Self-hosted</span></span>${ICON.updown}</button><button class="ib" id="collapse" type="button"></button></div>
    <div class="side-acts"><button class="search-t" id="searcht" type="button" data-tip="Search or jump to · ${MOD}K">${ICON.search}<span class="lbl">Search or jump to</span><kbd>${MOD}K</kbd></button>
    <button class="btn side-new" id="newb" type="button" data-tip="New review · N">${ICON.plus}<span class="lbl">New review</span><kbd>N</kbd></button></div>
    <nav class="side-nav" aria-label="Main">${PAGES.filter((p) => p[0] !== 'settings').map(navLink).join('')}</nav>
    <div class="side-recent" id="recent" hidden><div class="side-lbl">Recent</div><div id="recent-l"></div></div>
    <div class="side-f"><a class="health" id="health" href="#/settings" hidden></a>
      <button class="acct" id="acct" type="button" aria-haspopup="menu" aria-expanded="false">${avatar('', 24)}<span class="acct-t"><span class="acct-n">Account</span><span class="acct-l"></span></span></button></div>`;
  $('#collapse').onclick = toggleSide;
  $('#searcht').onclick = openPalette;
  $('#menub').onclick = () => (document.documentElement.classList.contains('drawer-open') ? closeDrawer() : openDrawer());
  $('#scrim').onclick = closeDrawer;
  $('#newb').onclick = $('#newt').onclick = () => openNewReview();
  $('#ws').onclick = (e) => wsMenu(e.currentTarget);
  $('#acct').onclick = (e) => accountMenu(e.currentTarget);
  setSide(pref('side', '') === 'collapsed');
  ME_P.then((me) => { paintHealth(me); paintAcct(me); });
  paintAttention();
}
function paintHealth(me) {
  // without a database prism hasn't checked GitHub or the model provider yet: onboarding shows them later
  const warn = me.error ? me.error : me.needs_database ? '' : [!me.github_ok && (me.github_source ? 'GitHub refused prism’s GitHub App' : 'GitHub not connected'), !modelOK(me) && `${provLabel(me)} isn’t ready`].filter(Boolean).join(' · ');
  // the recovery banner (recovery.go): a pause in force, and work that needs a person (admins)
  const p = me.problems || {};
  const pause = p.paused ? `Paused: ${cap(p.paused)}${p.until ? `; continues at ${new Date(p.until).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })}` : ''}` : '';
  const att = p.attention ? `${plural(p.attention, 'job')} ${p.attention === 1 ? 'needs' : 'need'} attention` : '';
  const text = warn || pause || att, h = $('#health');
  h.hidden = !text;
  h.href = warn ? '#/settings' : me.admin ? '#/problems' : '#/';
  h.innerHTML = `<span class="dot${warn || att ? ' red' : ''}"></span><span class="lbl">${esc(text)}</span>`;
  h.title = [warn, pause, att].filter(Boolean).join(' · ');
  clearTimeout(HEALTH_END); // read again just after the pause ends, so it clears without a reload
  // at most a minute ahead: a far reset (past 24.8 days a browser fires at once) or a clock running ahead must not
  // make every tab ask /api/me back to back; the 30 s refresh carries on meanwhile
  if (p.until) HEALTH_END = setTimeout(() => refreshHealth(true), Math.min(Math.max(0, new Date(p.until) - Date.now()), 60000) + 1500);
}
// The banner follows the server without a reload: /api/me is read again, quietly, on a page change (at most every
// 10 s), every 30 s while the tab is shown, and just after a pause's end, so a pause shows and clears on every page.
let HEALTH_AT = Date.now(), HEALTH_END = 0;
function refreshHealth(force) {
  if (SIGNIN || (!force && Date.now() - HEALTH_AT < 10000)) return;
  HEALTH_AT = Date.now();
  api('/api/me', { quiet: true }).then((me) => { if (me && !me.error) paintHealth(me); }, () => {});
}
setInterval(() => { if (!document.hidden) { refreshHealth(true); refreshAttention(true); } }, 30000);
document.addEventListener('visibilitychange', () => { if (!document.hidden) { refreshHealth(); refreshAttention(); } });
// The account button shows the person signed in: a Google account, or for the token link the account created at
// first run. The GitHub identity prism posts as is not a sign-in, so it never stands in for the person.
function paintAcct(me) {
  const u = me.user;
  $('#acct').innerHTML = u
    ? `${avatar(u.picture, 24, u.name || u.email)}<span class="acct-t"><span class="acct-n">${esc(u.name || u.email)}</span><span class="acct-l">${esc(u.email)}${me.admin ? ' · admin' : ''}</span></span>`
    : me.via_token ? `${avatar('', 24)}<span class="acct-t"><span class="acct-n">Token link</span><span class="acct-l">admin</span></span>`
    : `${avatar('', 24)}<span class="acct-t"><span class="acct-n">Account</span></span>`;
  $('#acct').setAttribute('aria-label', `Account: ${u ? u.email : me.via_token ? 'the terminal’s token link' : 'unknown'}`);
}
async function wsMenu(trigger) {
  const me = await ME_P, dir = tilde(me.data_dir);
  menu(trigger, [
    { note: `<b>Self-hosted workspace</b><br>Reviews and learnings are stored in the prism database${me.storage ? ` (<span class="mono">${esc(me.storage)}</span>)` : ''}.` },
    ...(dir ? [{ note: `Clones and scratch: <span class="mono">${esc(dir)}</span>` }] : []),
    ...(me.model ? [{ note: `Model: ${esc(me.model)}` }] : []),
    { sep: true },
    ...(me.data_dir ? [{ label: 'Copy data folder path', fn: () => copyText(me.data_dir, 'Data folder path copied') }] : []),
    { label: 'Settings', kbd: 'G S', fn: () => (location.hash = '#/settings') },
  ], false, true);
}

function paintSide(sum) {
  const set = (k, n) => { const el = $(`[data-cnt="${k}"]`); if (el) el.textContent = n || ''; };
  const t = sum?.triage || 0;
  set('triage', t);
  $('[data-cnt="triage"]').title = t ? `${t} not posted yet` : '';
  // prism posts reviews by itself; the item only shows when something is waiting for a person (posting held)
  const nav = $('[data-cnt="triage"]')?.closest('a');
  if (nav) nav.hidden = !t && !location.hash.includes('status=triage');
  // Recent = reviews you opened lately, newest first (prism:recent); the summary carries them
  const rec = (sum?.recent || []).slice(0, 5);
  $('#recent').hidden = !rec.length;
  $('#recent-l').innerHTML = rec.map((r) => `<a href="#/reviews/${enc(r.id)}" title="${esc(`${repoOf(r)} #${r.pr.number} ${r.pr.title || ''}`)}"><span class="rt-t">${esc(r.pr.title || `${repoOf(r)} #${r.pr.number}`)}</span>${r.status === 'running' ? '<span class="dot accent"></span>' : r.status === 'error' && !r.stopped ? '<span class="dot red"></span>' : ''}</a>`).join('');
}
const recentIds = () => { try { return JSON.parse(localStorage.getItem('prism:recent')) || []; } catch { return []; } };
const pushRecent = (id) => localStorage.setItem('prism:recent', JSON.stringify([id, ...recentIds().filter((x) => x !== id)].slice(0, 8)));

function setSide(collapsed) {
  const html = document.documentElement;
  collapsed ? (html.dataset.side = 'collapsed') : delete html.dataset.side;
  const b = $('#collapse'), label = collapsed ? 'Expand sidebar' : 'Collapse sidebar';
  b.innerHTML = ICON.sidebar; b.setAttribute('aria-label', label); b.title = `${label} · [`;
  $$('#side [data-tip]').forEach((a) => (collapsed ? (a.title = a.dataset.tip) : a.removeAttribute('title')));
  $('#searcht').setAttribute('aria-label', 'Search or jump to');
}
function toggleSide() {
  if (narrow.matches) return document.documentElement.classList.contains('drawer-open') ? closeDrawer() : openDrawer();
  const c = document.documentElement.dataset.side !== 'collapsed';
  setSide(c); setPref('side', c ? 'collapsed' : '', '');
  dockWidth(pref('chatW', DOCK_W)); // the page beside the chat got wider or narrower
}
function openDrawer() {
  document.documentElement.classList.add('drawer-open');
  $('#menub').setAttribute('aria-expanded', 'true');
  $('#side .side-nav a')?.focus();
}
function closeDrawer() {
  const html = document.documentElement;
  if (!html.classList.contains('drawer-open')) return;
  const back = $('#side').contains(document.activeElement);
  html.classList.remove('drawer-open');
  $('#menub').setAttribute('aria-expanded', 'false');
  if (back) $('#menub').focus();
}
const setNav = (k) => $$('[data-nav]').forEach((a) => (a.dataset.nav === k ? a.setAttribute('aria-current', 'page') : a.removeAttribute('aria-current')));
// crumbs: [[label, href?, mono?]]
const setCrumbs = (cs) => {
  $('#crumbs').innerHTML = `<ol>${cs.map(([l, href, m], i) => {
    const t = l == null ? `${sb('7em', 'il')}<span class="sr">Loading</span>` : `<span${m ? ' class="mono"' : ''}>${esc(l)}</span>`; // null: not known yet
    return `<li>${i === cs.length - 1 ? `<span class="cur" aria-current="page">${t}</span>` : `<a href="${esc(href)}">${t}</a>`}</li>`;
  }).join('')}</ol>`;
};

// one shared popover menu: items [{label, href, ext, fn, kbd, radio, note, sep, danger}]
let menuFor = null, menuClosed = { t: 0, el: null };
function menu(trigger, items, up, left) {
  const pop = $('#menu');
  if (menuClosed.el === trigger && Date.now() - menuClosed.t < 300) return;
  pop.innerHTML = items.map((it, i) => it.sep ? '<div class="menu-sep" role="separator"></div>'
    : it.note ? `<div class="menu-note">${it.note}</div>`
    : it.href ? `<a role="menuitem" href="${esc(it.href)}" data-i="${i}"${it.ext ? ' target="_blank" rel="noopener"' : ''}><span>${esc(it.label)}</span>${it.ext ? ICON.external : ''}</a>`
    : `<button type="button" role="${it.radio != null ? 'menuitemradio' : 'menuitem'}" data-i="${i}"${it.radio != null ? ` aria-checked="${it.radio}"` : ''}${it.danger ? ' class="danger"' : ''}>${it.radio != null ? `<span class="menu-ck">${it.radio ? ICON.check : ''}</span>` : ''}<span>${esc(it.label)}</span>${it.kbd ? `<kbd>${it.kbd}</kbd>` : ''}</button>`).join('');
  pop.onclick = (e) => { const b = e.target.closest('[data-i]'); if (!b) return; pop.hidePopover(); items[+b.dataset.i].fn?.(); };
  menuFor = trigger;
  pop.style.left = '0px'; pop.style.top = '0px';
  pop.showPopover();
  const b = trigger.getBoundingClientRect(), pw = pop.offsetWidth, ph = pop.offsetHeight;
  if (up) { pop.style.left = `${Math.max(8, b.left)}px`; pop.style.top = `${Math.max(8, b.top - ph - 4)}px`; }
  else if (left) { pop.style.left = `${Math.max(8, b.left)}px`; pop.style.top = `${b.bottom + 4}px`; }
  else { pop.style.left = `${Math.max(8, Math.min(innerWidth - pw - 8, b.right - pw))}px`; pop.style.top = `${b.bottom + 4 + ph > innerHeight - 8 ? Math.max(8, b.top - ph - 4) : b.bottom + 4}px`; }
  trigger.setAttribute('aria-expanded', 'true');
  $('[role^="menuitem"]', pop)?.focus();
}
function initMenu() {
  const pop = $('#menu');
  pop.addEventListener('toggle', (e) => {
    if (e.newState !== 'closed' || !menuFor) return;
    menuFor.setAttribute('aria-expanded', 'false');
    menuClosed = { t: Date.now(), el: menuFor };
    if (document.activeElement === document.body && menuFor.isConnected) menuFor.focus();
  });
  pop.addEventListener('keydown', (e) => {
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
    e.preventDefault();
    const its = $$('[role^="menuitem"]', pop), i = its.indexOf(document.activeElement);
    its[(i + (e.key === 'ArrowDown' ? 1 : -1) + its.length) % its.length]?.focus();
  });
}
let meUser = null;
const ME_USER = () => meUser;
async function accountMenu(trigger) {
  const me = await ME_P;
  meUser = me.via_token ? null : me.user || null; // the Google session, if that is how this browser signed in
  // who is signed in, then (separately) the GitHub account prism posts as (its GitHub App's bot): that is not a sign-in
  const who = me.user ? `Signed in as <b>${esc(me.user.email)}</b>${me.admin ? ' · admin' : ''}` : me.via_token ? 'Signed in with the terminal’s token link · admin' : '';
  menu(trigger, [
    ...(who ? [{ note: who }] : []),
    { note: me.login ? `Posts to GitHub as <b>${esc(me.login)}</b>` : esc(me.error || me.github_error || 'GitHub not connected') },
    { label: 'Settings', fn: () => (location.hash = '#/settings') },
    { label: 'Keyboard shortcuts', kbd: '?', fn: openKeys },
    ...(me.user || getToken() ? [{ sep: true }, { label: 'Sign out', fn: signOut }] : []),
  ], true); // the theme lives in Settings → Appearance
}

// signOut ends the Google session and forgets the terminal link's token in this browser.
async function signOut() {
  if (!(await confirmDlg({ title: 'Sign out of prism?', text: getToken() && !ME_USER() ? 'To come back, you’ll need the link prism printed in the terminal.' : 'You can sign in again with Google.', action: 'Sign out' }))) return;
  progress(); // the page is left at once; the bar shows the sign-out meanwhile
  try { await api('/auth/logout', { method: 'POST' }); } catch {}
  dropToken(); // every tab of this browser: the link has to be opened (or pasted) again
  location.replace('/?signed_out=1');
}

// Appearance. html[data-theme] picks a palette (no attribute follows the system's light or dark), data-accent the
// accent colour and data-size the text size; index.html applies them before the first paint.
// [value, label, swatch: side, background, text, accent]
const THEMES = [['system', 'System', ['#f7f8f9', '#0e1116', '#9aa3ad', '#0b62d6']], ['light', 'Light', ['#f7f8f9', '#ffffff', '#1c2128', '#0b62d6']], ['dark', 'Dark', ['#13171d', '#0e1116', '#e4e7eb', '#5ea3f5']], ['github-dark', 'GitHub Dark', ['#161b22', '#0d1117', '#e6edf3', '#238636']],
  ['dim', 'Dim', ['#22272e', '#1c2128', '#cdd9e5', '#6cb6ff']], ['midnight', 'Midnight', ['#080808', '#000000', '#ececec', '#5ea3f5']], ['nord', 'Nord', ['#3b4252', '#2e3440', '#eceff4', '#88c0d0']],
  ['solarized', 'Solarized', ['#eee8d5', '#fdf6e3', '#3b4a50', '#268bd2']], ['paper', 'Paper', ['#f2f0ea', '#faf9f6', '#23211d', '#0b62d6']], ['contrast', 'High contrast', ['#000000', '#000000', '#ffffff', '#71b7ff']]];
const ACCENTS = [['', 'Theme default', '#0b62d6'], ['purple', 'Purple', '#7c3aed'], ['green', 'Green', '#1a7f37'], ['orange', 'Orange', '#c2410c'], ['pink', 'Pink', '#bf3989'], ['teal', 'Teal', '#0f766e']];
const applyAccent = (v) => { v ? (document.documentElement.dataset.accent = v) : delete document.documentElement.dataset.accent; setPref('accent', v, ''); };
const applySize = (v) => { v !== 'default' ? (document.documentElement.dataset.size = v) : delete document.documentElement.dataset.size; setPref('size', v, 'default'); };
function applyTheme(v, announce) {
  v === 'system' ? delete document.documentElement.dataset.theme : (document.documentElement.dataset.theme = v);
  setPref('theme', v, 'system');
  if (announce) toast('Theme saved');
}
const cycleTheme = () => applyTheme({ system: 'light', light: 'dark', dark: 'system' }[pref('theme', 'system')] ?? 'system', true);

// ---------- 4. dialogs ----------
function initDialogs() {
  $$('dialog').forEach((d) => d.addEventListener('click', (e) => { if (e.target === d) d.close(); }));
}

function confirmDlg({ title, text, action, danger, check }) {
  const d = $('#confirmdlg');
  d.innerHTML = `<form method="dialog" class="dlg-b"><h2 class="dlg-t">${esc(title)}</h2><p class="dlg-x">${esc(text)}</p>
    ${check ? `<label class="chk dlg-chk"><input type="checkbox" id="dlg-chk"${check.on ? ' checked' : ''}><span>${esc(check.label)}${check.hint ? `<span class="muted"> ${esc(check.hint)}</span>` : ''}</span></label>` : ''}
    <div class="dlg-f"><button class="btn quiet" value="no">Cancel</button><button class="btn primary${danger ? ' danger' : ''}" value="yes">${esc(action)}</button></div></form>`;
  d.returnValue = '';
  d.showModal();
  $('[value="no"]', d).focus();
  return new Promise((res) => d.addEventListener('close', () => { if (check) check.on = !!$('#dlg-chk', d)?.checked; res(d.returnValue === 'yes'); }, { once: true }));
}

// Removing a repository: reviews stop; with "also delete" everything prism stored about it goes too.
async function deleteRepoFlow(repo, btn, lock = []) {
  const check = { on: false, label: 'Also delete everything prism stored about it', hint: '(reviews, chats, learnings, code graph, links, advisories and the local clone). This can’t be undone.' };
  if (!(await confirmDlg({ title: `Delete ${repo}?`, text: 'prism stops reviewing it: automatic and on-demand reviews, the summary comment and watching. Nothing changes on GitHub.', action: 'Delete', danger: true, check }))) return false;
  await busy(btn, 'Deleting…', api(`/api/repos/${repoPath(repo)}${check.on ? '?purge=1' : ''}`, { method: 'DELETE' }), { lock });
  toast(check.on ? `${repo} and its data deleted` : `${repo} removed; its reviews and learnings are kept`);
  return true;
}

function openNewReview({ url = '', depth } = {}) {
  const d = $('#newdlg');
  depth = depth || pref('depth', 'auto');
  d.innerHTML = `<form class="dlg-b" novalidate>
    <div class="dlg-h"><h2 class="dlg-t">New review</h2><button class="ib" type="button" data-k="x" aria-label="Close">${ICON.x}</button></div>
    <p class="dlg-x muted">The reviewer reads the pull request, a second pass tries to disprove every finding, and you choose what to post.</p>
    <div class="nd-form">
      <label class="fl" for="nd-url">Pull request</label>
      <input id="nd-url" autocomplete="off" spellcheck="false" placeholder="PR link or owner/repo#123">
      <p class="err" role="alert" hidden></p>
      <fieldset class="fs"><legend class="fl">Depth</legend>
        <div class="seg">${DEPTHS.map(([v, l]) => `<label><input type="radio" name="depth" value="${v}"${v === depth ? ' checked' : ''}><span>${l}</span></label>`).join('')}</div>
        <p class="hint" id="nd-hint"></p><p class="hint" id="nd-usage"></p></fieldset>
    </div>
    <div class="nd-confirm" hidden></div>
    <div class="dlg-f"><button class="btn quiet" type="button" data-k="back">Cancel</button><button class="btn primary" type="submit">Start review</button></div></form>`;
  const form = $('form', d), input = $('#nd-url', d), err = $('.err', d), go = $('[type="submit"]', d), back = $('[data-k="back"]', d);
  const hint = () => { $('#nd-hint', d).textContent = DEPTHS.find(([v]) => v === $('input[name="depth"]:checked', d).value)[2]; };
  $$('input[name="depth"]', d).forEach((i) => (i.onchange = hint));
  hint();
  $('#nd-usage', d).innerHTML = sb('64%', 's');
  getUsageAll().then((x) => { const el = $('#nd-usage', d); if (el) el.textContent = x?.usage ? `Your Claude subscription: ${usageText(x.usage)}` : usageLine(x); });
  input.value = url;
  let confirming = false;
  const setForm = (on, label) => { $$('input, button', d).forEach((x) => (x.disabled = on)); go.textContent = label; };
  const showForm = () => { confirming = false; $('.nd-form', d).hidden = false; $('.nd-confirm', d).hidden = true; back.textContent = 'Cancel'; setForm(false, 'Start review'); input.focus(); };
  back.onclick = () => (confirming ? showForm() : d.close());
  $('[data-k="x"]', d).onclick = () => d.close();
  form.onsubmit = async (e) => {
    e.preventDefault();
    const u = input.value.trim(), dep = $('input[name="depth"]:checked', d).value;
    if (!PR_RE.test(u)) { err.textContent = 'Enter a pull request link or owner/repo#123'; err.hidden = false; input.focus(); return; }
    err.hidden = true;
    const end = busyFor(go, 'Starting…', { lock: $$('input, button', d) });
    try {
      const { id } = await startReviewReq(u, dep, confirming);
      summaryStale();
      end();
      d.close();
      toast('Review started');
      location.hash = `#/reviews/${enc(id)}`;
    } catch (x) {
      end();
      if (x.status === 409 && x.data?.no_new_commits) return noNewCommits(x.data, u, dep);
      if (x.status === 409 && x.data?.confirm && !confirming) { // only a usage question can be overridden
        confirming = true;
        $('.nd-form', d).hidden = true;
        const c = $('.nd-confirm', d);
        c.hidden = false;
        c.innerHTML = banner('warning', esc(x.message));
        setForm(false, 'Start anyway');
        back.textContent = 'Back';
        go.focus();
        return;
      }
      if (confirming) showForm();
      setForm(false, 'Start review');
      err.textContent = x.message; err.hidden = false; input.focus();
    }
  };
  // Review latest code with nothing pushed since the last review: re-check its findings, or review from scratch (rereview.go)
  const noNewCommits = (data, u, dep) => {
    const base = data.base_review, at = (data.base_head || '').slice(0, 7);
    $('.nd-form', d).hidden = true;
    const c = $('.nd-confirm', d);
    c.hidden = false;
    c.innerHTML = banner('info', `<b>No new commits since the last review</b><p>Review <a href="#/reviews/${enc(base)}">${esc(base)}</a> already covered ${at ? `commit <span class="mono">${esc(at)}</span>` : 'this commit'}.</p>`)
      + `<div class="nd-choices"><div><button class="btn" type="button" data-k="recheck">Re-check findings only</button><p class="hint">Verifies that review's findings again with the current model and prompts. Only the verifier runs, so it uses little model usage.</p></div>
        <div><button class="btn" type="button" data-k="fresh">Review again from scratch</button><p class="hint">A full review of the whole pull request.</p></div></div>`;
    go.hidden = true;
    confirming = true;
    back.textContent = 'Back';
    back.onclick = () => { go.hidden = false; back.onclick = () => (confirming ? showForm() : d.close()); showForm(); };
    setForm(false, 'Start review');
    const start = (extra, b) => busy(b, 'Starting…', async () => {
      try {
        const depth = extra.recheck ? '' : dep;
        let res;
        try { res = await startReviewReq(u, depth, false, extra); }
        catch (x) {
          if (x.status !== 409 || x.data?.no_new_commits || !(await confirmDlg({ title: 'Start anyway?', text: x.message, action: 'Start anyway' }))) throw x;
          res = await startReviewReq(u, depth, true, extra);
        }
        summaryStale();
        d.close();
        toast(extra.recheck ? 'Re-checking the findings' : 'Review started');
        location.hash = `#/reviews/${enc(res.id)}`;
      } catch (x) { toast(x.message, true); }
    }, { lock: [...$$('button', c), back] });
    $('[data-k="recheck"]', c).onclick = (e) => start({ recheck: true, base }, e.currentTarget);
    $('[data-k="fresh"]', c).onclick = async (e) => {
      const b = e.currentTarget;
      if (!(await confirmDlg({ title: 'Review again from scratch?', text: 'Nothing was pushed since the last review. A full review runs the reviewer and the verifier again on the whole pull request, and uses about as much model usage as the first review.', action: 'Review from scratch' }))) return;
      start({ fresh: true }, b);
    };
    $('[data-k="recheck"]', c).focus();
  };
  d.showModal();
  input.focus();
}

const KEYS = [
  ['General', [[[`${MOD}K`], 'Command palette'], [['N'], 'New review'], [['/'], 'Filter the list'], ...PAGES.map(([, , , l, k]) => [['G', k], `Go to ${l}`]), [['['], 'Collapse or expand the sidebar'], [['?'], 'Keyboard shortcuts'], [['Esc'], 'Close a dialog, menu or the drawer']]],
  ['Chat', [[['C'], 'Open or close the chat (a review, a repository, the map, the learnings)'], [['Enter'], 'Send'], [['Shift', 'Enter'], 'New line'], [['Esc'], 'Close the chat, from inside it'], [['←', '→'], 'Resize, on its left edge']]],
  ['Review', [[['1', '2', '3', '4'], 'Switch tabs'], [['←', '→'], 'Previous or next finding'], [['P'], 'Post this finding'], [['S'], 'Skip it'], [['E'], 'Edit the comment'], [['D'], 'Bypass it']]],
  ['Files changed and List', [[['J', 'K'], 'Next or previous comment'], [['X'], 'Include or leave out'], [['E'], 'Edit'], [['A'], 'Ask about this in the chat'], [['D'], 'Bypass']]],
  ['Explainer graph', [[['+', '−', '0'], 'Zoom in, zoom out, reset'], [['Enter'], 'Inspect the node'], [['Esc'], 'Deselect']]],
  ['Learnings', [[[`${MOD}S`], 'Save']]],
];
const keysTable = () => `<div class="keys">${KEYS.map(([g, rows]) => `<section><h3>${g}</h3><dl>${rows.map(([ks, t]) => `<div><dt>${ks.map((k) => `<kbd>${esc(k)}</kbd>`).join('')}</dt><dd>${t}</dd></div>`).join('')}</dl></section>`).join('')}</div>`;
function openKeys() {
  const d = $('#keysdlg');
  d.innerHTML = `<div class="dlg-b"><div class="dlg-h"><h2 class="dlg-t">Keyboard shortcuts</h2><button class="ib" type="button" aria-label="Close">${ICON.x}</button></div>${keysTable()}</div>`;
  $('.ib', d).onclick = () => d.close();
  d.showModal();
}

function openPalette() {
  const d = $('#palette');
  if (d.open) return d.close();
  d.innerHTML = `<div class="pal-in">${ICON.search}<input id="pal-q" role="combobox" aria-expanded="true" aria-controls="pal-l" aria-autocomplete="list" autocomplete="off" spellcheck="false" placeholder="Paste a PR link, or search reviews and pages" aria-label="Search or jump to"><span class="spin pal-spin" aria-hidden="true"></span></div>
    <div class="pal-l" id="pal-l" role="listbox" aria-label="Results"></div><div class="sr" aria-live="polite" id="pal-n"></div>`;
  d.showModal();
  const input = $('#pal-q', d), box = $('#pal-l', d);
  let sum = null, sumWait = !!SUM_P, found = [], latest = null, items = [], act = 0, qSeq = 0, qTimer = null;
  const searching = (on) => $('.pal-in', d).classList.toggle('searching', on);
  const nav = (h) => () => (location.hash = h);
  const GO = PAGES.map(([, h, i, l, k]) => ({ group: 'Go to', icon: i, label: `Go to ${l}`, kbd: `G ${k}`, run: nav(h) }));
  const ACTS = [
    { label: 'New review', icon: 'plus', kbd: 'N', run: () => openNewReview() },
    { label: 'Toggle sidebar', icon: 'sidebar', kbd: '[', run: toggleSide },
    { label: 'Switch theme', icon: 'sunmoon', ctx: `Now: ${cap(pref('theme', 'system'))}`, run: cycleTheme },
    { label: 'Keyboard shortcuts', icon: 'keyboard', kbd: '?', run: openKeys },
  ].map((x) => ({ group: 'Actions', ...x }));
  const rev = (g) => (r) => ({ group: g, icon: 'list', label: r.pr.title || `${repoOf(r)} #${r.pr.number}`, ctx: `${repoOf(r)} #${r.pr.number}`, run: nav(`#/reviews/${enc(r.id)}`) });
  // reviews come from the server (search, the latest review of a PR), debounced; pages and actions are local
  const ask = () => {
    clearTimeout(qTimer);
    const q = input.value.trim(), m = q.match(PR_RE), mine = ++qSeq;
    found = []; latest = null;
    if (!q) return searching(false);
    searching(true); // from the first key: no "No results" while the reviews are still being asked
    qTimer = setTimeout(async () => {
      const p = m ? { repo: `${m[1]}/${m[2]}`, pr: m[3], limit: 1 } : { q, limit: 8 };
      searching(true);
      const page = await api(`/api/reviews?${new URLSearchParams(p)}`, { quiet: true }).catch(() => null);
      if (mine !== qSeq || !d.open) return;
      searching(false);
      if (!page) return build(true);
      if (m) latest = page.items[0] || null; else found = page.items;
      build(true);
    }, 250);
  };
  const build = (keep) => {
    const was = keep ? items[act]?.label : null; // a late answer keeps the highlighted option where it is
    const q = input.value.trim(), ql = q.toLowerCase(), m = q.match(PR_RE);
    if (m) {
      const [, o, n, k] = m;
      items = [{ group: 'Pull request', icon: 'plus', label: `Review ${o}/${n} #${k}…`, run: () => openNewReview({ url: q }) }];
      if (latest) items.push({ group: 'Pull request', icon: 'list', label: `Open latest review of ${o}/${n} #${k}`, run: nav(`#/reviews/${enc(latest.id)}`) });
    } else if (!q) items = [...(sum?.latest || []).slice(0, 5).map(rev('Recent reviews')), ...GO, ...ACTS];
    else {
      const hit = (s) => s.toLowerCase().includes(ql);
      items = [...found.map(rev('Reviews')),
        ...(sum?.repos || []).map((x) => x.repo).filter(hit).slice(0, 8).map((x) => ({ group: 'Repositories', icon: 'repo', label: x, mono: true, run: nav(`#/repos/${x}`) })),
        ...GO.filter((x) => hit(x.label)).slice(0, 8), ...ACTS.filter((x) => hit(x.label)).slice(0, 8)];
    }
    act = 0; paint();
    if (was) setAct(Math.max(0, items.findIndex((x) => x.label === was)));
  };
  const paint = () => {
    let g = '', h = '';
    items.forEach((it, i) => {
      if (it.group !== g) { if (g) h += '</div>'; g = it.group; h += `<div role="group" aria-label="${esc(g)}"><div class="pal-g" aria-hidden="true">${esc(g)}</div>`; }
      h += `<div role="option" class="pal-o" id="pal-o${i}" data-i="${i}" aria-selected="${i === act}" title="${esc(it.label + (it.ctx ? ` · ${it.ctx}` : ''))}">${ICON[it.icon]}<span class="pal-t${it.mono ? ' mono' : ''}">${esc(it.label)}</span>${it.ctx ? `<span class="pal-c">${esc(it.ctx)}</span>` : ''}${it.kbd ? `<span class="pal-k">${it.kbd.split(' ').map((k) => `<kbd>${esc(k)}</kbd>`).join('')}</span>` : ''}</div>`;
    });
    if (g) h += '</div>';
    // the recent reviews come with the summary: their rows hold their place until it answers
    if (sumWait && !input.value.trim()) h = `<div class="sk" role="group" aria-label="Recent reviews" aria-busy="true"><div class="pal-g" aria-hidden="true">Recent reviews</div>${[62, 48, 70].map((w) => `<div class="pal-o" aria-hidden="true">${sb('16px', 'c', 'height:16px;border-radius:4px')}${sb(`${w}%`)}</div>`).join('')}</div>${h}`;
    box.innerHTML = items.length ? h : $('.pal-in', d).classList.contains('searching') ? '<p class="pal-empty">Searching reviews…</p>' : `<p class="pal-empty">No results for “${esc(input.value.trim())}”. Paste a PR link to start a review.</p>`;
    items.length ? input.setAttribute('aria-activedescendant', `pal-o${act}`) : input.removeAttribute('aria-activedescendant');
    $('#pal-n', d).textContent = plural(items.length, 'result');
  };
  const setAct = (i) => {
    if (!items.length) return;
    act = (i + items.length) % items.length;
    $$('.pal-o', box).forEach((o) => o.setAttribute('aria-selected', String(+o.dataset.i === act)));
    input.setAttribute('aria-activedescendant', `pal-o${act}`);
    $(`#pal-o${act}`, box)?.scrollIntoView({ block: 'nearest' });
  };
  const run = (i) => { const it = items[i]; if (!it) return; d.close(); it.run(); };
  input.oninput = () => { ask(); build(); };
  input.onkeydown = (e) => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { e.preventDefault(); setAct(act + (e.key === 'ArrowDown' ? 1 : -1)); }
    else if (e.key === 'Enter') { e.preventDefault(); run(act); }
  };
  box.onmousemove = (e) => { const o = e.target.closest('.pal-o'); if (o && +o.dataset.i !== act) setAct(+o.dataset.i); };
  box.onclick = (e) => { const o = e.target.closest('.pal-o'); if (o) run(+o.dataset.i); };
  build();
  input.focus();
  SUM_P?.then((x) => { sum = x; }, () => {}).finally(() => { sumWait = false; if (d.open) build(true); });
}

// ---------- 5. toast and banner ----------
function toast(msg, o = {}) {
  if (o === true) o = { error: true };
  const box = $('#toasts');
  while (box.children.length >= 3) box.firstElementChild.remove();
  const t = document.createElement('div');
  t.className = 'toast';
  if (o.error) t.setAttribute('role', 'alert');
  const a = o.action;
  t.innerHTML = `${o.error ? '<span class="dot red"></span>' : ''}<span class="toast-m">${esc(msg)}</span>${a ? (a.href ? `<a href="${esc(a.href)}" target="_blank" rel="noopener">${esc(a.label)}</a>` : `<button class="lnk" type="button">${esc(a.label)}</button>`) : ''}<button class="ib sm" type="button" aria-label="Dismiss">${ICON.x}</button>`;
  if (a?.fn) $('.lnk', t).onclick = a.fn;
  $('[aria-label="Dismiss"]', t).onclick = () => t.remove();
  box.append(t);
  let left = o.error || a ? 8000 : 4000, start = Date.now(), timer = setTimeout(() => t.remove(), left);
  t.onmouseenter = () => { clearTimeout(timer); left -= Date.now() - start; };
  t.onmouseleave = () => { start = Date.now(); timer = setTimeout(() => t.remove(), Math.max(1000, left)); };
}
const banner = (kind, html) => `<div class="banner" data-kind="${kind}"><span class="dot"></span><div class="banner-b">${html}</div></div>`;

async function copyText(s, msg = 'Link copied') {
  try { await navigator.clipboard.writeText(s); }
  catch {
    const ta = Object.assign(document.createElement('textarea'), { value: s });
    document.body.append(ta); ta.select(); document.execCommand('copy'); ta.remove();
  }
  toast(msg);
}

// ---------- 6. shared blocks ----------
// top: a top-level page; the topbar already shows its name, so the h1 is for screen readers only
function pageHeader({ title, lead = '', status = '', meta = [], actions = '', top }) {
  const m = meta.filter(Boolean), mp = m.length ? `<p class="ph-meta">${m.map((x) => `<span>${x}</span>`).join('')}</p>` : '';
  const acts = actions ? `<div class="ph-acts">${actions}</div>` : '';
  if (top) return `<header class="ph ph-top"><h1 class="sr" tabindex="-1">${title}</h1>${mp || acts ? `<div class="ph-row">${mp}${acts}</div>` : ''}</header>`;
  return `<header class="ph"><div class="ph-row"><h1 tabindex="-1">${lead}${title}</h1>${status ? `<span class="ph-st">${status}</span>` : ''}${acts}</div>${mp}</header>`;
}

// cells: [{label, value, sub, href}]
const kpiStrip = (cells) => `<div class="kpi">${cells.map((c) => `<${c.href ? `a href="${c.href}"` : 'div'} class="kpi-c"><span class="kpi-l">${c.label}</span><span class="kpi-v mono">${c.value}</span>${c.sub ? `<span class="kpi-s">${c.sub}</span>` : ''}</${c.href ? 'a' : 'div'}>`).join('')}</div>`;

const bar = (x) => `<span class="bar" aria-hidden="true"><i style="width:${Math.round(Math.min(1, x || 0) * 100)}%"></i></span>`;
const rateCell = (x, none) => (none ? '<span class="muted">—</span>' : `<span class="rate">${bar(x)}<span class="mono">${pct(x)}</span></span>`);

// action: {label, href} | {label, attrs}
function emptyState({ icon = 'search', title, text, action, code }) {
  const a = action ? (action.href ? `<a class="btn" href="${action.href}">${esc(action.label)}</a>` : `<button class="btn" type="button" ${action.attrs || ''}>${esc(action.label)}</button>`) : '';
  return `<div class="empty">${icon === 'mark' ? `<div class="empty-logo" aria-hidden="true">${ICON.mark}</div>` : ICON[icon]}<h2>${esc(title)}</h2><p>${text}</p>${a}${code ? `<pre class="code"><code>${esc(code)}</code></pre>` : ''}</div>`;
}
const FIRST_USE = () => emptyState({ icon: 'mark', title: 'Review your first pull request', text: 'Paste a pull request link. prism reviews it, a second pass tries to disprove every finding, and you post only what survives.', action: { label: 'New review', attrs: 'data-new' } });
// the first-use page: a smaller, quieter logo in place of the mark, stopped when the page changes
const firstUse = (head) => { mount(head + FIRST_USE()); cleanup = logo($('.empty-logo', app), { quiet: true }); };
const loadError = (what, e) => emptyState({ icon: 'alert', title: `Couldn't load ${what}`, text: esc(e.message), action: { label: 'Try again', attrs: 'data-retry' } });

// a review prism continues by itself (recovery.go) is paused or retrying, not failed; one that needs a person says so;
// one continued in another review (resumed_by) is neither: that review carries on
const recoveryKey = (rc) => ({ paused: 'paused', retrying: 'retrying' }[rc?.state] || 'attention');
const statusKey = (r) => (r.status === 'running' ? 'running' : r.status === 'error' ? (r.resumed_by ? 'continued' : r.stopped ? 'stopped' : r.recovery ? recoveryKey(r.recovery) : 'failed') : r.recovery && !r.submitted ? recoveryKey(r.recovery) : r.submitted ? (r.submitted.none ? 'settled' : 'submitted') : prClosed(r) ? 'unposted' : !personPosts(r) ? 'posting' : localStorage.getItem(editsKey(r.id)) != null ? 'progress' : 'triage');
const EVENT = { COMMENT: 'Commented', APPROVE: 'Approved', REQUEST_CHANGES: 'Changes requested' };
function statusOf(r) {
  const k = statusKey(r);
  const lead = { running: '<span class="spin"></span>', failed: '<span class="dot red"></span>', paused: '<span class="dot"></span>', retrying: '<span class="dot accent"></span>', attention: '<span class="dot red"></span>', stopped: '<span class="dot"></span>', continued: '<span class="dot"></span>', submitted: `<span class="st-ic">${ICON.check}</span>`, settled: `<span class="st-ic">${ICON.check}</span>`, posting: '<span class="spin"></span>', progress: '<span class="dot ring accent"></span>', triage: '<span class="dot ring"></span>', unposted: '<span class="dot"></span>' }[k];
  const label = { running: 'Running', failed: 'Failed', paused: 'Paused', retrying: 'Retrying', attention: 'Needs attention', stopped: 'Stopped', continued: 'Continued', submitted: r.submitted?.auto ? 'Posted by prism' : 'Posted', settled: 'Nothing new to post', posting: r.deferred ? 'Waiting for a newer review' : 'Posting', progress: 'Being edited', triage: 'Waiting to post', unposted: 'Not posted' }[k];
  const ev = k === 'submitted' && EVENT[r.submitted?.event] ? ` <span class="muted">· ${EVENT[r.submitted.event]}</span>` : '';
  const why = k === 'continued' ? ` title="Continued in review ${esc(r.resumed_by)}"` : k === 'stopped' && r.error && r.error !== STOPPED_BY_YOU ? ` title="${esc(r.error)}"` : r.recovery ? ` title="${esc(recoveryLine(r.recovery))}"` : '';
  return `<span class="st"${why}>${lead}<span>${label}${ev}</span></span>`;
}
const STOPPED_BY_YOU = 'Stopped by you'; // server: stoppedMsg; any other reason (a merged pull request) is shown
// recoveryLine: a review's recovery state in one line (Paused / Retrying at <time> / Needs attention: <reason>)
const atTime = (iso) => new Date(iso).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
const recoveryLine = (rc) => (rc.state === 'paused' ? `Paused: ${rc.message}${rc.until ? `; continues at ${atTime(rc.until)}` : ''}`
  : rc.state === 'retrying' ? `Retrying${rc.until ? ` at ${atTime(rc.until)}` : ''}: ${rc.message}` : `Needs attention: ${rc.message}`);
// the pull request's state as a small label: Open, Merged or Closed; nothing while it is unknown
const PR_STATE = { open: 'Open', merged: 'Merged', closed: 'Closed' };
// why a review of a merged or closed pull request can't be posted (server: prClosedErr)
const closedNote = (r) => `This pull request was ${r.pr_state === 'merged' ? 'merged' : 'closed'}${r.pr_state_at ? ` ${ago(r.pr_state_at)}` : ''}, so this review can’t be posted.${r.pr_state === 'merged' ? '' : ' Reopen it on GitHub to post.'}`;
const prStateLabel = (r) => (PR_STATE[r.pr_state] ? `<span class="label prs prs-${r.pr_state}"${r.pr_state !== 'open' && r.pr_state_at ? ` title="${esc(`${PR_STATE[r.pr_state]} ${new Date(r.pr_state_at).toLocaleString()}`)}"` : ''}><span class="sr">Pull request </span>${PR_STATE[r.pr_state]}</span>` : '');
// risk is text weight only; coloured dots are reserved for status
const riskBadge = (risk, suffix = '') => `<span class="risk risk-${esc(risk)}">${esc(cap(risk))}${suffix}</span>`;
const riskCell = (risk) => (risk ? riskBadge(risk) : '<span class="muted">—</span>');
const findingsCell = (c = {}) => {
  const parts = [['verified', c.verified], ['to check', c.uncertain], ['refuted', c.refuted]].filter(([, n]) => n).map(([w, n]) => `<span class="nw">${num(n)} <span class="muted">${w}</span></span>`);
  return parts.length ? `<span class="fnd">${parts.join('')}</span>` : '<span class="muted">—</span>';
};
// first line of an error, sentence case
const errLine = (e) => cap(String(e || '').split('\n')[0]);

function reviewTable(list, { compact, noRepo, dep = !compact && list.some((r) => r.depth) } = {}) {
  return `<table class="tbl rt"><thead><tr><th>Pull request</th>${compact ? '' : `<th class="hide-sm">Findings</th><th class="hide-md">Risk</th>${dep ? '<th class="hide-md">Depth</th>' : ''}`}<th class="hide-sm">Status</th><th class="r created">Created</th></tr></thead><tbody>${reviewRows(list, { compact, noRepo, dep })}</tbody></table>`;
}
function reviewRows(list, { compact, noRepo, dep }) {
  return list.map((r) => {
    const href = `#/reviews/${enc(r.id)}`, err = r.status === 'error' && !r.stopped && r.error ? r.error : '';
    return `<tr data-href="${href}" data-id="${esc(r.id)}">
      <td class="pr"><a class="t" href="${href}">${r.pr.title ? esc(r.pr.title) : `${sb('14em', 'il')}<span class="sr">Loading the pull request</span>`}</a><span class="sub"><span class="mono">${noRepo ? '' : `${esc(repoOf(r))} `}#${r.pr.number}</span>${prStateLabel(r)}<span class="st-sm">${statusOf(r)}</span></span>${err ? `<span class="err-l" title="${esc(err)}">${esc(errLine(err))}</span>` : ''}</td>
      ${compact ? '' : `<td class="hide-sm">${findingsCell(r.counts)}</td><td class="hide-md">${riskCell(r.risk)}</td>${dep ? `<td class="hide-md">${r.depth ? esc(cap(r.depth)) : '<span class="muted">—</span>'}${r.base_review ? `<span class="muted" title="${esc(`Continued from review ${r.base_review}`)}"> · continued</span>` : ''}</td>` : ''}`}
      <td class="hide-sm">${statusOf(r)}</td><td class="r created muted">${agoHTML(r.created_at)}${compact ? '' : `<button class="ib row-more" type="button" aria-label="Actions for ${esc(repoOf(r))} #${r.pr.number}" aria-haspopup="menu" aria-expanded="false">${ICON.more}</button>`}</td></tr>`;
  }).join('');
}
// A review table read a page at a time (GET /api/reviews, newest first): Load more adds the next page under it.
// params are the list's filters (status, repo, risk, q). onPage(page, items) sees each answer and every row so far;
// the first answer carries the tab counts. Returns { reload } to read page 1 again.
function pagedReviews(box, params, { noRepo, limit = 50, empty, onPage } = {}) {
  let all = [], next = '', dep = false, gen = 0;
  const url = (cursor) => `/api/reviews?${new URLSearchParams([...Object.entries(params).filter(([, v]) => v), ['limit', limit], ...(cursor ? [['cursor', cursor]] : [])])}`;
  const foot = () => (next ? `<div class="more-row"><button class="btn" type="button" data-more>Load more</button></div>` : '');
  const said = (t) => { const el = $('.more-said', box); if (el) el.textContent = t; };
  const wireMore = () => {
    const b = $('[data-more]', box);
    if (b) b.onclick = () => more(b);
  };
  const more = async (b) => {
    const my = gen, refocus = document.activeElement === b;
    let page;
    try { page = await busy(b, 'Loading more…', api(url(next))); } catch (e) { toast(`Couldn't load more reviews. ${e.message}`, true); return; }
    if (my !== gen || !box.isConnected) return;
    next = page.next_cursor;
    const seen = new Set(all.map((r) => r.id)), add = page.items.filter((r) => !seen.has(r.id));
    all = all.concat(add);
    $('tbody', box).insertAdjacentHTML('beforeend', reviewRows(add, { noRepo, dep }));
    $('.more-row', box)?.remove();
    $('table', box).insertAdjacentHTML('afterend', foot());
    wireRows(box, all); wireMore();
    said(`${plural(add.length, 'more review')} loaded${next ? '' : ', the end of the list'}`);
    onPage?.(page, all);
    if (refocus) ($(`tr[data-id="${CSS.escape(add[0]?.id || '')}"] a.t`, box) || $('[data-more]', box) || $('tbody tr:last-child a.t', box))?.focus();
  };
  // the first answer replaces a skeleton of rows; a new filter keeps the rows shown, dimmed, until its answer
  const reload = async () => {
    const my = ++gen;
    let page;
    try { page = await loadInto(box, api(url('')), 'rows', Math.min(limit, 8), { avatar: false }); } catch (e) { if (my === gen && box.isConnected) { box.innerHTML = loadError('reviews', e); box.dataset.ready = ''; } return null; }
    if (my !== gen || !box.isConnected) return null;
    all = page.items; next = page.next_cursor; dep = all.some((r) => r.depth);
    box.innerHTML = all.length ? `${reviewTable(all, { noRepo, dep })}${foot()}<p class="sr more-said" aria-live="polite"></p>` : (empty || '<p class="muted">No reviews.</p>');
    box.dataset.ready = '1';
    wireRows(box, all); wireMore();
    onPage?.(page, all);
    return page;
  };
  return { reload, items: () => all };
}
const rowsClickable = (box) => $$('tr[data-href]', box).forEach((tr) => (tr.onclick = (e) => { if (!e.target.closest('a,button')) location.hash = tr.dataset.href; }));
async function deleteReview(r) {
  if (!(await confirmDlg({ title: 'Delete this review?', text: `The review of ${repoOf(r)} #${r.pr.number} is deleted from the prism database. GitHub is not changed.`, action: 'Delete review', danger: true }))) return false;
  const done = progress(); // started from a menu: no button to spin
  try { await api(`/api/reviews/${enc(r.id)}`, { method: 'DELETE' }); summaryStale(); toast('Review deleted'); return true; }
  catch (e) { toast(`Couldn't delete the review. ${e.message}`, true); return false; }
  finally { done(); }
}
// by: the Stop button that asked; it spins "Stopping…" from the confirmation until the page is drawn again (the
// review's stream says it ended). Without one (a menu), the top bar shows the request.
async function stopReview(r, by) {
  await ME_P; // the wording follows the billing mode
  if (!(await confirmDlg({ title: 'Stop this review?', text: `The review of ${repoOf(r)} #${r.pr.number} ends now and its model runs are stopped. ${isLocal() ? '' : onSub() ? 'The usage so far still counts. ' : 'What was already spent is not refunded. '}You can run it again later.`, action: 'Stop review', danger: true }))) return false;
  const done = by ? busyFor(by, 'Stopping…') : progress();
  try { await api(`/api/reviews/${enc(r.id)}/stop`, { method: 'POST' }); toast('Review stopped'); refreshSummary(); if (!by) done(); return true; }
  catch (e) { done(); toast(`Couldn't stop the review. ${e.message}`, true); return false; }
}
// onPage: the review page has Open on GitHub, Sync comments and Review latest code as buttons, so its menu leaves them out
const reviewMenu = (r, trigger, onDelete, onPage = false) => menu(trigger, [
  ...(onPage ? [] : [{ label: 'Open', fn: () => (location.hash = `#/reviews/${enc(r.id)}`) }, { label: 'Open on GitHub', href: r.pr.url, ext: true }]),
  { label: 'Copy PR link', fn: () => copyText(r.pr.url) },
  ...(r.status === 'running' ? [{ label: 'Stop review…', fn: () => stopReview(r) }]
    : onPage ? [] : [{ label: 'Review latest code…', fn: () => openNewReview({ url: r.input_url || r.pr.url, depth: r.depth || r.preset?.name }) }]),
  ...(r.submitted && !onPage ? [{ label: 'Sync comments', fn: async () => {
    const done = progress();
    try { const x = await api(`/api/reviews/${enc(r.id)}/watch`, { method: 'POST' }).finally(done); toast(x.changed ? `${plural(x.changed, 'comment')} updated` : 'Comments are up to date'); if (x.changed) { summaryStale(); route(); } }
    catch (e) { toast(e.message, true); }
  } }] : []),
  { sep: true },
  { label: 'Delete…', danger: true, fn: async () => { if (await deleteReview(r)) onDelete(); } },
]);
function wireRows(box, list) {
  rowsClickable(box);
  const byId = Object.fromEntries(list.map((r) => [r.id, r]));
  $$('.row-more', box).forEach((b) => (b.onclick = () => reviewMenu(byId[b.closest('tr').dataset.id], b, () => route())));
}

// A history read in pages, newest first (server: pages.go): load() reads the newest page, older() the page before
// the oldest kept, newer() what came after the newest kept (what a page polling for new messages asks), one(id) a
// single item again (after it changed). Items are kept by id, oldest first; more is true while older ones exist.
// key is the answer's list (messages, events); idOf an item's id. Its reads are quiet: every history (a chat, a
// review's feed) shows its own loading, and a chat polls.
function historyOf(url, key = 'messages', idOf = (x) => x.id) {
  const h = { items: [], cursor: '', get more() { return !!h.cursor; } };
  const get = (u) => api(u, { quiet: true });
  const q = (p) => `${url}${url.includes('?') ? '&' : '?'}${new URLSearchParams(p)}`;
  h.merge = (xs = []) => {
    const m = new Map(h.items.map((x) => [String(idOf(x)), x]));
    for (const x of xs) m.set(String(idOf(x)), x);
    h.items = [...m.values()].sort((a, b) => Number(idOf(a)) - Number(idOf(b)));
  };
  // a page answered by a POST (the newest page): merged; it sets where older pages start when nothing was kept
  h.take = (d) => { if (!h.items.length) h.cursor = d.next_cursor || ''; h.merge(d[key]); return d; };
  h.load = async () => { const d = await get(url); h.items = []; h.cursor = d.next_cursor || ''; h.merge(d[key]); return d; };
  h.older = async () => { const d = await get(q({ before: h.cursor })); h.cursor = d.next_cursor || ''; h.merge(d[key]); return d; };
  h.newer = async () => {
    const last = h.items.at(-1);
    if (!last) return h.load();
    let d = await get(q({ after: idOf(last) }));
    h.merge(d[key]);
    for (let n = 0; d.next_cursor && n < 10; n++) { d = await get(q({ after: d.next_cursor })); h.merge(d[key]); }
    return d;
  };
  // the newest before id+1 is id itself: ?after=id-1 would send after=0 for the first message, which reads the newest
  h.one = async (id) => { const d = await get(q({ before: Number(id) + 1, limit: 1 })); h.merge(d[key]); return d; };
  return h;
}
// "Show older" at the top of a history: loads the page before and keeps the reader's place (and focus) in log.
const olderBtn = (label = 'Show older messages') => `<div class="older-row"><button class="btn quiet sm" type="button" data-older>${label}</button></div>`;
function wireOlder(log, h, repaint) {
  const b = $('[data-older]', log);
  if (!b) return;
  b.onclick = async () => {
    const focus = document.activeElement === b;
    try { await busy(b, 'Loading older…', h.older()); } catch (e) { toast(e.message, true); return; }
    if (!log.isConnected) return;
    // the message that was on top stays where it was: the log scrolls itself, or the page does
    const own = log.scrollHeight > log.clientHeight + 1, before = log.scrollHeight;
    repaint();
    const dh = log.scrollHeight - before;
    if (own) { log.style.scrollBehavior = 'auto'; log.scrollTop += dh; log.style.scrollBehavior = ''; } else scrollBy(0, dh);
    if (!focus) return;
    const next = $('[data-older]', log);
    if (next) next.focus({ preventScroll: true });
    else { log.tabIndex = -1; log.focus({ preventScroll: true }); }
  };
}

// cats: CategoryStat[]; single = keep demote/prior notes
const CAT = { bug: 'Bug', security: 'Security', performance: 'Performance', reliability: 'Reliability', data: 'Data', maintainability: 'Maintainability', convention: 'Convention', tests: 'Tests', overengineering: 'Over-engineering' };
const catTable = (cats, single) => `<table class="tbl ct"><thead><tr><th>Category</th><th class="r">Surfaced</th><th class="r">Posted</th><th class="r hide-sm">Dismissed</th><th class="pr-rate">Post rate</th>${single ? '<th class="hide-sm">Note</th>' : ''}</tr></thead><tbody>${[...cats].sort((a, b) => b.surfaced - a.surfaced).map((c) => `<tr>
    <td>${esc(CAT[c.category] || cap(c.category))}</td><td class="r mono">${c.surfaced}</td><td class="r mono">${c.posted}</td><td class="r mono hide-sm">${c.dismissed}</td>
    <td class="pr-rate">${rateCell(c.post_rate)}</td>${single ? `<td class="hide-sm note">${c.demote ? esc(cap(c.demote)) : c.prior > 1 ? 'Ranked higher' : ''}</td>` : ''}</tr>`).join('')}</tbody></table>`;
// sums CategoryStat lists by category and recomputes post_rate
function combine(statsList) {
  const m = new Map(), total = { surfaced: 0, posted: 0, edited: 0, dismissed: 0, skipped: 0, addressed: 0, resolved: 0, disputed: 0, ignored: 0 };
  for (const s of statsList) for (const c of s?.categories || []) {
    const x = m.get(c.category) || { category: c.category, surfaced: 0, posted: 0, edited: 0, dismissed: 0, skipped: 0, addressed: 0, resolved: 0, disputed: 0, ignored: 0, prior: c.prior, demote: c.demote };
    for (const k of Object.keys(total)) { x[k] += c[k] || 0; total[k] += c[k] || 0; }
    m.set(c.category, x);
  }
  const cats = [...m.values()].map((c) => ({ ...c, post_rate: c.surfaced ? c.posted / c.surfaced : 0 }));
  return { cats, total, decisions: statsList.reduce((a, s) => a + (s?.decisions || 0), 0) };
}

// ---------- 7. router ----------
let cleanup = () => {}, current = null, NAV = 0, wantFocus = false;
let mountedNav = -1;
// The page's width (style.css, .main[data-w]): the route's (wide data pages, 'read' for settings-like ones), or
// 'notice' when what is mounted is only a header and an empty state: not found, no access, nothing yet, an error.
let PAGE_W = '';
const noticeOnly = () => {
  const kids = [...app.children], lone = (el) => el.matches('.empty') || (el.childElementCount === 1 && el.firstElementChild.matches('.empty'));
  return kids.some(lone) && kids.every((el) => el.matches('.ph') || lone(el));
};
const setWidth = (w) => { const m = app.parentElement; w ? (m.dataset.w = w) : delete m.dataset.w; };
const mount = (html) => {
  const refocus = wantFocus || document.activeElement?.matches?.('#app h1');
  // a skeleton marks the page busy; a fresh one (not continuing one already on screen) restarts pace()'s clock
  const sk = html.includes('class="sk sk-');
  if (sk && !html.includes(' sk-now')) skAt = performance.now();
  sk ? app.setAttribute('aria-busy', 'true') : app.removeAttribute('aria-busy');
  app.innerHTML = html;
  setWidth(noticeOnly() ? 'notice' : PAGE_W);
  if (mountedNav !== NAV) { mountedNav = NAV; app.classList.remove('enter'); void app.offsetWidth; app.classList.add('enter'); } // a new page fades in; refreshes don't
  countUp(app);
  paintAttention(); // the rows' "waiting for you" counts (attSlot) fill from what is known
  const h = $('h1', app);
  if (refocus && h && h.textContent.trim()) { h.focus({ preventScroll: true }); wantFocus = false; }
};
// countUp: KPI numbers count to their value the first time a page shows them, and from the old value when it changes.
const KPI_SEEN = new Map();
function countUp(root) {
  if (matchMedia('(prefers-reduced-motion: reduce)').matches) return;
  $$('.kpi-c', root).forEach((c) => {
    const v = $('.kpi-v', c), m = v?.textContent.trim().match(/^([$]?)([\d,]+(?:\.\d+)?)(%?)$/);
    if (!m) return;
    const key = location.hash + '|' + $('.kpi-l', c)?.textContent, to = parseFloat(m[2].replace(/,/g, '')), from = KPI_SEEN.get(key) ?? 0;
    KPI_SEEN.set(key, to);
    if (from === to) return;
    const dp = (m[2].split('.')[1] || '').length, t0 = performance.now(), D = 700, final = v.textContent;
    const step = (t) => {
      if (!v.isConnected) return;
      const k = Math.min(1, (t - t0) / D), e = 1 - (1 - k) ** 3;
      v.textContent = k === 1 ? final : `${m[1]}${(from + (to - from) * e).toLocaleString('en-US', { minimumFractionDigits: dp, maximumFractionDigits: dp })}${m[3]}`;
      if (k < 1) requestAnimationFrame(step);
    };
    requestAnimationFrame(step);
  });
}
const dec = (x) => { try { return decodeURIComponent(x); } catch { return x; } };
// A repository's owner or name from a hash route: what GitHub allows, never "." or "..", so a crafted link can't
// point an API call at another path.
const repoSeg = (x) => /^[\w.-]+$/.test(x) && x !== '.' && x !== '..';
// repoPath is owner/name for an API path, each part encoded.
const repoPath = (repo) => String(repo).split('/').map(encodeURIComponent).join('/');
const ROUTES = [
  { re: /^\/$/, view: viewOverview, nav: 'overview', crumbs: () => [['Overview']], title: () => 'Overview' },
  { re: /^\/reviews$/, view: viewReviews, nav: 'reviews', crumbs: () => [['Reviews']], title: () => 'Reviews' },
  { re: /^\/reviews\/([^/]+)(?:\/(findings|files|explainer|learned))?$/, review: true, chat: true, view: (m) => viewReview(dec(m[1]), m[2]), nav: 'reviews', crumbs: () => [['Reviews', '#/reviews'], [null]], title: () => 'Review' },
  { re: /^\/learned\/([^/]+)\/([^/]+)\/(\d+)$/, repo: true, view: (m) => viewLearned(`${dec(m[1])}/${dec(m[2])}`, +m[3]), nav: 'reviews', crumbs: (m) => [['Reviews', '#/reviews'], [`${dec(m[1])}/${dec(m[2])} #${m[3]}`, '', true]], title: () => 'Learned from a PR' },
  { re: /^\/repos$/, view: viewRepos, nav: 'repos', crumbs: () => [['Repositories']], title: () => 'Repositories' },
  { re: /^\/map$/, chat: true, view: viewMap, nav: 'repos', crumbs: () => [['Repositories', '#/repos'], ['Map']], title: () => 'Map' },
  { re: /^\/repos\/([^/]+)\/([^/]+)$/, repo: true, chat: true, view: (m) => viewRepo(`${dec(m[1])}/${dec(m[2])}`), nav: 'repos', crumbs: (m) => [['Repositories', '#/repos'], [`${dec(m[1])}/${dec(m[2])}`, '', true]], title: (m) => `${dec(m[1])}/${dec(m[2])}` },
  { re: /^\/insights$/, view: viewInsights, nav: 'insights', crumbs: () => [['Insights']], title: () => 'Insights' },
  { re: /^\/learnings(?:\/([^/]+)\/([^/]+))?$/, repo: true, chat: true, w: 'read', view: (m) => viewLearnings(m[1] ? `${dec(m[1])}/${dec(m[2])}` : ''), nav: 'learnings', crumbs: (m) => (m[1] ? [['Learnings', '#/learnings'], [`${dec(m[1])}/${dec(m[2])}`, '', true]] : [['Learnings']]), title: () => 'Learnings' },
  { re: /^\/setup$/, w: 'read', view: viewSetup, nav: 'settings', crumbs: () => (GATED ? [['Set up prism']] : [['Settings', '#/settings'], ['Setup']]), title: () => 'Setup' },
  { re: /^\/schedules$/, view: viewSchedules, nav: 'schedules', crumbs: () => [['Schedules']], title: () => 'Schedules' },
  { re: /^\/problems$/, view: viewProblems, nav: 'schedules', crumbs: () => [['Schedules', '#/schedules'], ['Problems']], title: () => 'Problems' },
  { re: /^\/settings$/, w: 'read', view: viewSettings, nav: 'settings', crumbs: () => [['Settings']], title: () => 'Settings' },
];
const NOT_FOUND = { re: /$^/, w: 'notice', view: viewNotFound, nav: '', crumbs: () => [['Not found']], title: () => 'Not found' };
let lastQ = new URLSearchParams();
function route() {
  if (SIGNIN) return;
  let h = location.hash.slice(1) || '/';
  const old = h.match(/^\/r\/(.+)$/);
  if (old) { h = `/reviews/${old[1]}`; history.replaceState(null, '', `#${h}`); }
  let [path, query = ''] = h.split('?');
  if (GATED && path !== '/setup') { path = '/setup'; query = ''; history.replaceState(null, '', '#/setup'); } // onboarding first
  let rt = ROUTES.find((r) => r.re.test(path)) || NOT_FOUND, m = path.match(rt.re) || [];
  if (rt.repo && m[1] && !(repoSeg(dec(m[1])) && repoSeg(dec(m[2])))) { rt = NOT_FOUND; m = []; } // not a repository name
  if (rt.review && current && current.id === dec(m[1])) return current.show(m[2] || 'findings');
  closeDrawer();
  $$('dialog[open]').forEach((d) => d.close()); // a question asked on the page you left no longer applies
  cleanup(); cleanup = () => {}; current = null; NAV++;
  dockLeave(!!rt.chat && !GATED); // the chat dock goes with the page; a page with a chat claims it again (chatDock)
  if (!GATED) { if (!SUM_P || Date.now() - SUM_AT > SUM_TTL) refreshSummary(); } // onboarding has no reviews to show
  refreshHealth(); // the banner: a pause that began or ended since the last page
  refreshAttention(); // what waits for you
  STATS.clear();
  scrollTo(0, 0);
  PAGE_W = rt.w || '';
  setNav(rt.nav === 'reviews' && !rt.review && new URLSearchParams(query).get('status') === 'triage' ? 'triage' : rt.nav); setCrumbs(rt.crumbs(m));
  document.title = `${rt.title(m)} · prism`;
  wantFocus = true;
  lastQ = new URLSearchParams(query);
  const nav = NAV, done = progress(); // the bar runs until the page has drawn what it waited for
  Promise.resolve(rt.view(m, lastQ)).finally(() => { done(); if (nav === NAV && DOCK.nav !== nav && DOCK.chat === null) dockLeave(false); });
}
addEventListener('hashchange', route);
// filters write the hash query without adding history entries
const setQuery = (base, q) => { const s = [...q].filter(([, v]) => v).length ? `?${new URLSearchParams([...q].filter(([, v]) => v))}` : ''; history.replaceState(null, '', `#${base}${s}`); };

// ---------- 8. views ----------
async function viewOverview() {
  const my = NAV;
  const head = (me) => pageHeader({ top: true, title: 'Overview', meta: ['Self-hosted workspace', me?.login && esc(me.login), me?.model && esc(me.model)] });
  mount(head() + `<p class="kpi-cap">Last 30 days</p>${skeleton('kpi', 5)}<div class="ov"><div class="ov-l"><section class="sec">${skH('8em')}${skeleton('list', 4)}</section><section class="sec">${skH('7em')}${skeleton('rows', 3, { compact: true })}</section></div>
    <div class="ov-r"><section class="sec">${skH('8em')}${skeleton('spark')}</section><section class="sec">${skH('7em')}${skeleton('side', 4)}</section></div></div>`);
  let s, me, all;
  try { [s, me, all] = await pace(Promise.all([SUM_P, ME_P, allStats()])); } catch (e) { if (my === NAV) mount(head() + loadError('reviews', e)); return; }
  if (my !== NAV) return;
  if (!s.total) return firstUse(head(me) + (me.admin ? noticeBanners(me.notices) : ''));
  const posted = all?.total?.posted || 0, surfaced = all?.total?.surfaced || 0, decisions = all?.decisions || 0;
  const kpi = `<p class="kpi-cap">Last 30 days</p>` + kpiStrip([
    { label: 'Reviews', value: s.last_30, sub: `${num(s.total)} total`, href: '#/reviews' },
    { label: 'Waiting to post', value: s.triage, sub: 'held for a person', href: '#/reviews?status=triage' },
    { label: 'Posted', value: s.posted_30, sub: 'or nothing new to post', href: '#/reviews?status=submitted' },
    { label: 'Verified findings', value: s.verified_30, sub: `${num(s.refuted_30)} refuted` },
    { label: 'Post rate', value: surfaced ? pct(posted / surfaced) : '—', sub: `90 days · ${num(decisions)} ${decisions === 1 ? 'decision' : 'decisions'}`, href: '#/insights' },
  ]);
  // waiting to post, highest risk first, then failed in the last 7 days (the server orders and cuts them)
  const att = s.attention;
  const attRow = (r) => {
    const k = statusKey(r), verb = { progress: 'Continue', triage: 'Review and post', failed: 'View error' }[k];
    const dot = { failed: '<span class="dot red"></span>', progress: '<span class="dot ring accent"></span>' }[k] || '<span class="dot ring"></span>';
    return `<li data-href="#/reviews/${enc(r.id)}"><span class="att-st" title="${esc({ failed: 'Failed', progress: 'Being edited' }[k] || 'Waiting to post')}">${dot}</span>
      <div class="att-b"><a class="t" href="#/reviews/${enc(r.id)}">${esc(r.pr.title || repoOf(r))}</a><span class="sub att-m"><span class="mono">${esc(repoOf(r))} #${r.pr.number}</span><span>${agoHTML(r.created_at)}</span>${r.risk && k !== 'failed' ? riskBadge(r.risk, ' risk') : ''}</span>${k === 'failed' ? `<span class="err-l" title="${esc(r.error || '')}">${esc(errLine(r.error))}</span>` : ''}</div>
      <a class="btn quiet sm" href="#/reviews/${enc(r.id)}">${verb}</a></li>`;
  };
  const attIds = new Set(att.slice(0, 6).map((r) => r.id)), latest = s.latest.filter((r) => !attIds.has(r.id)).slice(0, 5);
  // reviews per day in this browser's time zone (the summary counts them with ?tz=); dates are local, so no Date math
  const days = s.per_day.map((x) => { const [y, mo, d] = x.date.split('-').map(Number); return new Date(y, mo - 1, d); });
  const perDay = s.per_day.map((x) => x.reviews);
  const maxDay = Math.max(1, ...perDay), fmtDay = (d) => d.toLocaleDateString(undefined, { day: 'numeric', month: 'short' });
  const mOK = modelOK(me), cc = (me.provider || 'claudecode') === 'claudecode';
  const setup = !me.error && me.github_ok && mOK ? '' : `<section class="sec"><div class="sec-h"><h2>Setup</h2></div><ul class="setup">
      <li><span class="dot ${me.github_ok ? 'green' : 'red'}"></span><div><b>GitHub</b> ${me.github_ok ? `connected as @${esc(me.login)}` : me.github_source ? `prism’s GitHub App isn’t working: ${me.admin ? '<a href="#/settings?sec=github">check it in Settings → GitHub</a>' : 'ask an admin to check it in Settings → GitHub'}` : `not connected: ${me.admin ? '<a href="#/settings?sec=github">create and install prism’s GitHub App in Settings → GitHub</a>' : 'ask an admin to create and install prism’s GitHub App in Settings → GitHub'}`}</div></li>
      <li><span class="dot ${mOK ? 'green' : 'red'}"></span><div><b>${esc(provLabel(me))}</b> ${mOK ? 'ready' : cc ? 'not found' : `isn’t set up: ${me.admin ? '<a href="#/settings?sec=provider">add its key or host in Settings</a>' : 'ask an admin to finish it in Settings'}`}${mOK || !cc ? '' : '<pre class="code"><code>npm install -g @anthropic-ai/claude-code</code></pre>'}</div></li></ul></section>`;
  mount(head(me) + (me.admin && me.secret_warning ? banner('warning', `<b>Stored secrets can’t be decrypted</b><p>${esc(me.secret_warning)}</p>`) : '') + (me.admin ? noticeBanners(me.notices) : '') + kpi + `<div class="ov"><div class="ov-l">
      <section class="sec"><div class="sec-h"><h2>Needs attention</h2>${s.triage > 6 ? `<a href="#/reviews?status=triage">View all ${s.triage}</a>` : ''}</div>
        ${att.length ? `<ul class="att">${att.slice(0, 6).map(attRow).join('')}</ul>` : emptyState({ icon: 'checkc', title: "You're all caught up", text: 'prism posts reviews by itself. Reviews held for a person, and ones that failed, show up here.' })}</section>
      ${latest.length ? `<section class="sec"><div class="sec-h"><h2>Latest activity</h2><a href="#/reviews">View all</a></div>${reviewTable(latest, { compact: true })}</section>` : ''}
    </div><div class="ov-r">
      <section class="sec"><div class="sec-h"><h2>Reviews per day</h2></div>${s.last_30 && days.length ? `<div class="spark">${perDay.map((n, i) => `<span title="${plural(n, 'review')} · ${fmtDay(days[i])}"${i === perDay.length - 1 ? ' class="today"' : ''} style="--i:${i}"><i style="height:${n ? Math.max(8, Math.round(n / maxDay * 100)) : 0}%"></i></span>`).join('')}</div>
        <div class="spark-x"><span>${fmtDay(days[0])}</span><span>Today</span></div>` : '<p class="muted">No reviews in the last 30 days.</p>'}</section>
      <section class="sec"><div class="sec-h"><h2>Repositories</h2><a href="#/repos">View all</a></div><ul class="repo-l">${s.repos.slice(0, 5).map((x) => `<li><a href="#/repos/${esc(x.repo)}">${ownerAvatar(x.repo)}<span class="mono">${esc(x.repo)}</span><span class="num muted" title="${plural(x.reviews, 'review')}">${x.reviews}</span></a></li>`).join('')}</ul></section>
      <section class="sec" id="ov-adv" hidden></section>
      ${me.admin ? window.prismConnect.overview(me.integrations) : ''}
      ${setup}
    </div></div>`);
  api('/api/advisories', { quiet: true }).then((a) => { // open advisories on the main branches, when there are any
    const el = $('#ov-adv', app), t = a?.total || {}, n = Object.values(t).reduce((x, y) => x + y, 0);
    if (my !== NAV || !el || !n) return;
    el.hidden = false;
    el.innerHTML = `<div class="sec-h"><h2>Security advisories</h2></div><p class="muted">${num(n)} open on main branches${['critical', 'high'].filter((s) => t[s]).map((s) => ` · ${num(t[s])} ${s}`).join('')}</p>
      <ul class="repo-l">${a.repos.slice(0, 5).map((x) => `<li><a href="#/repos/${esc(x.repo)}">${ownerAvatar(x.repo)}<span class="mono">${esc(x.repo)}</span><span class="num muted" title="${esc(Object.entries(x.severity).map(([k, v]) => `${v} ${k}`).join(', '))}">${x.open}</span></a></li>`).join('')}</ul>`;
  }, () => {});
  $$('.att li', app).forEach((li) => (li.onclick = (e) => { if (!e.target.closest('a,button')) location.hash = li.dataset.href; }));
  rowsClickable(app);
}

// The Reviews page's tabs: the server filters and counts them (listTabs/tabMatch in reviews_list.go, the only place
// their rules live); this array holds only their keys and labels.
const STATUS_TABS = [['', 'All'], ['triage', 'Waiting to post'], ['running', 'Running'], ['submitted', 'Posted'], ['failed', 'Failed'], ['closed', 'Closed']];
const reviewsMeta = (s) => [`${num(s.total)} ${s.total === 1 ? 'review' : 'reviews'} across ${num(s.repos.length)} ${s.repos.length === 1 ? 'repository' : 'repositories'}`];
async function viewReviews(m, q) {
  const my = NAV;
  const head = (s) => pageHeader({ top: true, title: 'Reviews', meta: s ? reviewsMeta(s) : [] });
  mount(head() + skeleton('tabs', 6) + skeleton('toolbar') + skeleton('rows', 8));
  let s;
  try { s = await pace(SUM_P); } catch (e) { if (my === NAV) mount(head() + loadError('reviews', e)); return; }
  if (my !== NAV) return;
  if (!s.total) return firstUse(head(s));
  const f = { status: q.get('status') || '', repo: q.get('repo') || '', risk: q.get('risk') || '', q: q.get('q') || '' };
  if (!STATUS_TABS.some(([k]) => k === f.status)) f.status = '';
  const repos = s.repos.map((x) => x.repo).sort((a, b) => a.localeCompare(b));
  if (f.repo && !repos.some((x) => sameRepo(x, f.repo))) repos.push(f.repo);
  mount(head(s) + `<div class="utabs" role="group" aria-label="Status">${STATUS_TABS.map(([k, l]) => `<button type="button" data-st="${k}">${l} <span class="num cnt" data-cnt-st="${k || 'all'}"></span></button>`).join('')}</div>
    <div class="toolbar"><label class="search">${ICON.search}<input type="search" data-search placeholder="Search title, repo, number or author" aria-label="Search reviews"></label>
      <select data-f="repo" aria-label="Repository"><option value="">All repositories</option>${repos.map((x) => `<option>${esc(x)}</option>`).join('')}</select>
      <select data-f="risk" aria-label="Risk"><option value="">Any risk</option><option value="high">High</option><option value="medium">Medium</option><option value="low">Low</option></select>
      <button class="btn quiet" type="button" data-clear>Clear filters</button><span class="tb-n num" aria-live="polite"></span></div><div id="rl">${skeleton('rows', 8)}</div>`);
  const input = $('[data-search]', app), box = $('#rl', app);
  box.dataset.skAt = skAt; // the rows' skeleton carries on from the page's
  input.value = f.q; $('[data-f="repo"]', app).value = repos.find((x) => sameRepo(x, f.repo)) || ''; $('[data-f="risk"]', app).value = f.risk;
  let total = 0, timer = null;
  const count = (n) => { $('.tb-n', app).textContent = `${n.toLocaleString()} of ${total.toLocaleString()}`; };
  const list = pagedReviews(box, f, {
    empty: emptyState({ icon: 'search', title: 'No reviews match these filters', text: 'Try another status or clear the filters.', action: { label: 'Clear filters', attrs: 'data-clear' } }),
    onPage: (page, items) => {
      if (page.counts) {
        for (const [k, n] of Object.entries(page.counts)) { const el = $(`[data-cnt-st="${k}"]`, app); if (el) el.textContent = n.toLocaleString(); }
        total = page.counts[f.status || 'all'] || 0;
      }
      count(items.length);
    },
  });
  const paint = (typed) => {
    setQuery('/reviews', Object.entries(f));
    $$('[data-st]', app).forEach((b) => b.setAttribute('aria-pressed', String(b.dataset.st === f.status)));
    setNav(f.status === 'triage' ? 'triage' : 'reviews');
    $('.toolbar [data-clear]', app).hidden = !(f.status || f.repo || f.risk || f.q);
    const sp = $('.toolbar .search', app);
    if (typed) sp.classList.add('searching'); // a typed search also spins in its field
    list.reload().finally(() => sp.classList.remove('searching'));
  };
  $$('[data-st]', app).forEach((b) => (b.onclick = () => { f.status = b.dataset.st; paint(); }));
  // the search runs on the server, 250 ms after the last keystroke
  input.oninput = () => { clearTimeout(timer); timer = setTimeout(() => { if (my !== NAV) return; const v = input.value.trim(); if (v !== f.q) { f.q = v; paint(true); } }, 250); };
  $$('[data-f]', app).forEach((x) => (x.onchange = () => { f[x.dataset.f] = x.value; paint(); }));
  const clear = (e) => {
    if (!e.target.closest('[data-clear]')) return;
    clearTimeout(timer);
    Object.assign(f, { status: '', repo: '', risk: '', q: '' });
    input.value = ''; $$('[data-f]', app).forEach((x) => (x.value = ''));
    paint();
  };
  $('.toolbar', app).onclick = clear; box.addEventListener('click', clear);
  cleanup = () => clearTimeout(timer);
  paint();
}

async function viewRepos() {
  const my = NAV;
  const sk = skeleton('toolbar') + skeleton('rows', 6, { avatar: true, compact: true });
  mount(pageHeader({ top: true, title: 'Repositories' }) + sk);
  const me = await ME_P;
  if (my !== NAV) return;
  const add = `<a class="btn quiet" href="#/map">Map</a>` + (me.admin ? `<a class="btn" href="#/settings?sec=repos">${ICON.plus}Add repository</a>` : '');
  const head = (n) => pageHeader({ top: true, title: 'Repositories', actions: add, meta: n == null ? [] : [`${num(n)} ${n === 1 ? 'repository' : 'repositories'}`] });
  let sum, learn, cfg;
  try { [sum, learn, cfg] = await pace(Promise.all([SUM_P, api('/api/learnings'), api('/api/repos')])); } catch (e) { if (my === NAV) mount(head() + loadError('repositories', e)); return; }
  if (my !== NAV) return;
  // one row per repository with reviews (the summary's counts), rules or settings; names are case-insensitive
  const g = new Map(), key = (k) => k.toLowerCase();
  for (const x of sum.repos) g.set(key(x.repo), x);
  const L = Object.fromEntries(learn.map((x) => [key(x.repo), x])), C = Object.fromEntries(cfg.map((c) => [key(c.repo), c]));
  const seen = new Set(), names = [];
  // the settings' spelling first (what an admin listed), then the rules', then the reviews' (as someone typed the link)
  for (const k of [...cfg.map((c) => c.repo), ...learn.map((x) => x.repo), ...sum.repos.map((x) => x.repo)]) if (!seen.has(key(k))) { seen.add(key(k)); names.push(k); }
  names.sort((a, b) => (g.get(key(b))?.last_at || '').localeCompare(g.get(key(a))?.last_at || '') || a.localeCompare(b));
  if (!names.length) return mount(head(0) + emptyState({ icon: 'repo', title: 'No repositories yet', text: me.admin ? 'Add a repository to review it automatically, or start a review of any pull request.' : 'Repositories appear here after your first review.', action: me.admin ? { label: 'Add repository', href: '#/settings?sec=repos' } : { label: 'New review', attrs: 'data-new' } }));
  mount(head(names.length) + `<div class="toolbar"><label class="search">${ICON.search}<input type="search" data-search placeholder="Filter repositories" aria-label="Filter repositories"></label></div>
    <table class="tbl repo-t"><thead><tr><th>Repository</th><th class="r">Reviews</th><th class="r">Waiting to post</th><th class="hide-sm">Last review</th><th class="r hide-sm">Rules</th><th class="hide-sm">Post rate, 90 days</th><th class="hide-sm">Automatic</th></tr></thead><tbody>${names.map((k) => {
      const rs = g.get(key(k)) || { reviews: 0, triage: 0, last_at: '' }, t = rs.triage, lk = L[key(k)], ck = C[key(k)];
      return `<tr data-href="#/repos/${esc(k)}" data-repo="${esc(k)}"><td><a class="repo-n" href="#/repos/${esc(k)}">${ownerAvatar(k)}<span class="mono">${esc(k)}</span>${attSlot(k)}</a></td><td class="r mono">${rs.reviews}</td><td class="r mono">${t || '<span class="muted">—</span>'}</td>
        <td class="hide-sm muted">${rs.last_at ? agoHTML(rs.last_at) : '—'}</td><td class="r hide-sm">${lk?.count ? `<a class="mono" href="#/learnings/${esc(k)}">${lk.count}</a>` : '<span class="muted">—</span>'}</td><td class="hide-sm" data-rate>${sb('120px', 'il')}<span class="sr">Loading</span></td><td class="hide-sm">${ck ? `<a href="#/settings?sec=repos&repo=${enc(k)}">${ck.auto_review ? '<span class="dot green lead"></span>On' : 'On demand'}${ck.links?.length ? ` · ${ck.links.length} linked` : ''}</a>` : '<span class="muted">Off</span>'}</td></tr>`;
    }).join('')}</tbody></table>`);
  rowsClickable(app);
  const input = $('[data-search]', app);
  input.oninput = () => { const q = input.value.trim().toLowerCase(); $$('tbody tr', app).forEach((tr) => (tr.hidden = !tr.dataset.repo.toLowerCase().includes(q))); };
  allStats().then((all) => {
    if (my !== NAV) return;
    const by = new Map((all?.by_repo || []).map((s) => [s.repo.toLowerCase(), s]));
    names.forEach((k) => {
      const s = by.get(k.toLowerCase()), td = $(`tr[data-repo="${CSS.escape(k)}"] [data-rate]`, app);
      if (td) td.innerHTML = s?.decisions ? rateCell(s.total.post_rate) : '<span class="muted">—</span>'; // the post rates come after the rows
    });
  });
}

async function viewRepo(repo) {
  const my = NAV;
  const gh = `https://github.com/${repo}`;
  const [own, nm] = repo.split('/');
  const admin = !!(await ME_P)?.admin;
  if (my !== NAV) return;
  const wireDel = () => { const b = $('#rp-del', app); if (b) b.onclick = async () => { try { if (await deleteRepoFlow(repo, b)) location.hash = '#/repos'; } catch (x) { toast(x.message, true); } }; };
  const head = (meta = []) => pageHeader({ title: `<span class="muted">${esc(own)} /</span> ${esc(nm)}`, lead: ownerAvatar(repo, 24), meta, actions: `<a class="btn" href="#/learnings/${esc(repo)}">Edit learnings</a>${admin ? '<button class="btn quiet danger-t" type="button" id="rp-del">Delete…</button>' : ''}` });
  mount(head([sb('22em', 'il')]) + skeleton('kpi', 4) + `<section class="sec">${skH('10em')}${skeleton('lines', 3)}</section><section class="sec">${skH('6em')}${skeleton('rows', 3, { compact: true })}</section>`);
  let sum, stats, lr, ix, cg, adv, fol, listed;
  try { [sum, stats, lr, ix, cg, adv, fol, listed] = await pace(Promise.all([SUM_P, statsFor(repo), api(`/api/learnings/${repoPath(repo)}`).catch(() => null), api(`/api/repos/${repoPath(repo)}/index`).catch(() => null), api(`/api/repos/${repoPath(repo)}/graph`, { quiet: true }).catch(() => null), api(`/api/repos/${repoPath(repo)}/advisories`, { quiet: true }).catch(() => null), api(`/api/repos/${repoPath(repo)}/follows`, { quiet: true }).catch(() => null), api('/api/repos', { quiet: true }).catch(() => [])])); } catch (e) { if (my === NAV) mount(head() + loadError('this repository', e)); return; }
  if (my !== NAV) return;
  const rs = repoSum(sum, repo);
  const rules = (lr?.local || '').split('\n').filter((l) => l.startsWith('- ')).length;
  if (!rs.reviews && !rules && !stats?.decisions && !ix) { mount(head() + emptyState({ icon: 'repo', title: `No data for ${repo}`, text: 'prism has no reviews, decisions or learnings for this repository.', action: { label: 'Back to repositories', href: '#/repos' } })); wireDel(); return; }
  const meta = [`${num(rs.reviews)} ${rs.reviews === 1 ? 'review' : 'reviews'}`, rs.last_at && `last reviewed ${agoHTML(rs.last_at)}`, `<a href="${esc(gh)}" target="_blank" rel="noopener">Open on GitHub ${ICON.external}</a>`];
  const d = stats?.decisions || 0;
  const rlNow = skShown(); // the page's skeleton is on screen: the reviews' rows carry on from it
  // what GitHub said happened to it (hook_repo.go): prism does nothing for it by itself, its data stays
  const ghs = (listed || []).find((r) => r.repo.toLowerCase() === repo.toLowerCase())?.github_state;
  const ghNote = { archived: 'Archived on GitHub: automatic reviews and polling are paused. They start again when it is unarchived.', deleted: 'Deleted on GitHub: prism stopped everything for it and kept its data. An admin removes or keeps it on the <a href="#/problems">Problems</a> page.', moved: 'Renamed on GitHub to a name prism already lists: prism stopped it. An admin decides on the <a href="#/problems">Problems</a> page.' }[ghs];
  const overview = (ghNote ? banner('warning', `<p>${ghNote}</p>`) : '') + kpiStrip([
    { label: 'Reviews', value: rs.reviews },
    { label: 'Waiting to post', value: rs.triage, href: `#/reviews?status=triage&repo=${enc(repo)}` },
    { label: 'Decisions, 90 days', value: d },
    { label: 'Post rate, 90 days', value: d ? pct(stats.total.post_rate) : '—' },
  ]) + (ix ? `<section class="sec" id="ix-sec">${indexSection(repo, ix, admin)}</section>` : '') + (cg ? `<section class="sec" id="cg-sec">${graphSection(repo, cg, admin)}</section>` : '') + (adv ? `<section class="sec" id="adv-sec">${advisorySection(repo, adv, admin)}</section>` : '') + followSection(repo, fol) + `<section class="sec"><div class="sec-h"><h2>Reviews</h2><a href="#/reviews?repo=${enc(repo)}">View in Reviews</a></div><div id="repo-rl">${rs.reviews ? skeleton('rows', 3, { now: rlNow }) : '<p class="muted">No reviews of this repository yet.</p>'}</div></section>
    <section class="sec"><div class="sec-h"><h2>What you post</h2></div>${d ? catTable(stats.categories, true) : '<p class="muted">Nothing posted in the last 90 days. Once prism posts reviews here, this shows what gets posted and what the team does with it.</p>'}</section>
    <section class="sec"><div class="sec-h"><h2>Learnings</h2></div><dl class="dl">
      <div><dt>Your rules</dt><dd>${num(rules)} ${rules === 1 ? 'rule' : 'rules'} · <a href="#/learnings/${esc(repo)}">Edit</a></dd></div>
      <div><dt>Shared with the team</dt><dd>${lr?.shared?.trim() ? `In <span class="mono">${esc(lr.shared_path)}</span>` : 'None'}</dd></div>
      <div><dt>Built into prism</dt><dd>${lr?.team?.trim() ? 'Yes' : 'None'}</dd></div></dl></section>`;
  mount(head(meta) + overview);
  wireDel();
  if ($('#repo-rl .sk', app)) $('#repo-rl', app).dataset.skAt = rlNow ? skAt : performance.now();
  if (rs.reviews) pagedReviews($('#repo-rl', app), { repo }, { noRepo: true, limit: 20, empty: '<p class="muted">No reviews of this repository yet.</p>' }).reload();
  rowsClickable(app);
  if (ix) wireIndex($('#ix-sec', app), repo);
  if (cg) wireGraph($('#cg-sec', app), repo);
  if (adv) wireAdvisories($('#adv-sec', app), repo, admin);
  // the repository chat, in the dock; the index answers only for a listed repository, so ix also says whether it can be asked
  chatDock(repoChatSpec({ repo, admin, listed: !!ix }));
}

// ----- the repository chat -----
// On a repository's page, in the chat dock: anyone signed in asks about the repository's code. prism reads its main
// branch (the one set in Settings → Repositories, else the default branch) read-only (and linked repositories when
// the question is about them) and answers with links to the lines it read. An answer may suggest a review rule; an
// admin sends it to the learnings chat, where it is applied like any other.
const RPC_STARTERS = ['How is this repository structured?', 'Where is authentication handled?', 'What calls the main API?'];
const RPC_REPO = /^[\w.-]+\/[\w.-]+$/, RPC_SHA = /^[0-9a-f]{7,40}$/;
function rpcRead(m) {
  const did = (m.read || []).filter((r) => !r.skipped), skip = (m.read || []).filter((r) => r.skipped);
  if (!did.length && !skip.length) return '';
  const at = (r) => (r.commit && RPC_SHA.test(r.commit) && RPC_REPO.test(r.repo) ? ` at <a class="mono" href="https://github.com/${esc(r.repo)}/tree/${esc(r.commit)}" target="_blank" rel="noopener noreferrer">${esc(r.commit.slice(0, 7))}</a>` : '');
  return chatRead(did.map((r) => `<span class="mono">${esc(r.repo)}</span>${at(r)}`), skip);
}
function rpcMsg(m, repo, admin, st) {
  if (m.role === 'user') return chatMsg(m);
  const cites = m.citations?.length ? `<ul class="chat-src" aria-label="Sources">${m.citations.map((e) => chatEvidence(e, e.repo && e.repo.toLowerCase() !== repo.toLowerCase())).join('')}</ul>` : '';
  const s = m.rule_suggestion, sent = m.rule_sent, ign = m.rule_ignored, k = String(m.id);
  const rule = s && ign && !sent ? `<p class="cc-ign muted">${ICON.x}Suggested rule ignored${ign.by ? ` by ${esc(ign.by)}` : ''}${ign.at ? ` · ${agoHTML(ign.at)}` : ''}</p>` : s ? chatCard({
    k, label: 'Suggested review rule', op: 'Rule', opCls: 'rule', target: 'Suggested review rule', done: !!sent,
    body: `<p class="rpc-rule">${esc(s)}</p>`,
    status: sent ? `<p class="cc-st">${ICON.check}In the learnings chat<span class="muted">${sent.by ? ` · ${esc(sent.by)}` : ''}${sent.at ? ` · ${agoHTML(sent.at)}` : ''} · <a href="#/learnings/${esc(repo)}">Open</a></span></p>` : '',
    note: sent ? '' : admin ? '' : 'An admin can propose it in the learnings chat.',
    err: sent ? '' : st.errs.get(k),
    actions: !sent && admin ? [['rule', 'Add as rule', 'primary'], ['ignore', 'Ignore', 'quiet']] : [],
    aside: 'Proposes it in the learnings chat; nothing changes until it is applied there.',
  }) : '';
  return prismMsg(m, cites + rpcRead(m) + (rule ? `<div class="cc-ps">${rule}</div>` : ''));
}
function repoChatSpec({ repo, admin, listed }) {
  const name = repo.split('/')[1] || repo, base = `/api/repos/${repoPath(repo)}/chat`;
  let named = false;
  return {
    key: `repochat:${repo.toLowerCase()}`, title: `Chat · ${name}`, reads: 'reads its main branch', url: base,
    intro: `Ask anything about the code of <span class="mono">${esc(repo)}</span>. prism reads it read-only (and linked repositories when the question is about them) and answers with links to the lines it read. It can’t change anything.`,
    canSend: listed, attach: false, placeholder: `Ask about the code of ${name}`, starters: RPC_STARTERS,
    readOnly: `Only repositories listed in prism can be asked about. ${admin ? '<a href="#/settings?sec=repos">Add it under Settings → Repositories</a>.' : 'An admin adds them under Settings → Repositories.'}`,
    empty: listed ? 'No questions yet. Start with one of these, or ask your own.' : 'No questions yet.',
    sig: (m) => `${m.id}${m.rule_sent ? 's' : ''}${m.rule_ignored ? 'i' : ''}`,
    msg: (m, ctx) => rpcMsg(m, repo, admin, ctx.st),
    wire: (log, ctx) => { $$('.cc [data-a="ignore"]', log).forEach((b) => (b.onclick = async () => {
      const k = b.closest('.cc').dataset.k;
      ctx.st.errs.delete(k);
      await busy(b, 'Ignoring…', async () => {
        try { const r = await api(`${base}/${enc(k)}/rule/ignore`, { method: 'POST' }); ctx.h.merge([r.message]); }
        catch (x) { ctx.st.errs.set(k, x.message); }
      });
      ctx.render({ focus: k });
    }));
    $$('.cc [data-a="rule"]', log).forEach((b) => (b.onclick = async () => {
      const k = b.closest('.cc').dataset.k;
      ctx.st.errs.delete(k);
      await busy(b, 'Proposing…', async () => {
        try {
          const r = await api(`${base}/${enc(k)}/rule`, { method: 'POST' });
          ctx.h.merge([r.message]);
          toast('Proposed in the learnings chat: apply it there', { action: { label: 'Open', fn: () => { location.hash = r.learnings || `#/learnings/${repo}`; } } });
        } catch (x) { ctx.st.errs.set(k, x.message); }
      });
      ctx.render({ focus: k });
    })); },
    post: (q) => api(base, { method: 'POST', body: { text: q } }),
    // the branch it reads: set in Settings → Repositories, else the repository's default branch (named once prism knows it)
    onLoad: (d) => {
      if (named) return; // once: polls don't ask again
      named = true;
      const key = `repochat:${repo.toLowerCase()}`, says = (b, what) => dockReads(`reads <span class="mono">${esc(b)}</span>, its ${what} branch`);
      if (d.branch) return says(d.branch, 'main');
      dockReads('reads its default branch');
      api('/api/repos', { quiet: true }).then((cs) => { const b = cs.find((x) => sameRepo(x.repo, repo))?.default_branch; if (b && DOCK.key === key) says(b, 'default'); }, () => {});
    },
  };
}

// ----- repository index and map -----
const KIND = { http: 'HTTP', grpc: 'gRPC', event: 'Event', job: 'Job', cli: 'CLI', library: 'Library', db: 'Database', package: 'Package', other: 'Other' };
const IX_OPEN = 15;
function indexSection(repo, { index: x, state }, admin) {
  const running = state?.state === 'running';
  const btn = admin ? `<button class="btn quiet sm" type="button" data-index${running ? ' disabled' : ''}>${running ? '<span class="spin" aria-hidden="true"></span>Indexing…' : x ? 'Re-index' : 'Index now'}</button>` : '';
  const head = `<div class="sec-h"><h2>What lives here</h2>${x ? `<span class="muted">Indexed ${agoHTML(x.indexed_at)}${x.head ? ` at <span class="mono">${esc(x.head.slice(0, 7))}</span>` : ''}</span>` : ''}${btn}</div>`;
  const err = state?.state === 'error' ? `<p class="err">Indexing failed: ${esc(state.error)}</p>` : '';
  const prog = running ? indexProgress(state) : '';
  if (!x) return head + err + (running ? prog : '<p class="muted">Not indexed yet. Indexing reads the default branch with the model and writes down what lives here, its main parts and what it connects to.</p>');
  // every item: the first IX_OPEN in view, the rest folded under "N more" (the index keeps all the model found)
  const list = (a, f) => (a.length ? `<ul class="ix-list">${a.slice(0, IX_OPEN).map(f).join('')}</ul>${a.length > IX_OPEN ? `<details class="howto"><summary>${num(a.length - IX_OPEN)} more</summary><ul class="ix-list">${a.slice(IX_OPEN).map(f).join('')}</ul></details>` : ''}` : '<p class="muted">None found.</p>');
  return head + err + prog + `<div${running ? ' class="ix-stale" title="The last index. It is replaced when indexing finishes."' : ''}><p class="ix-sum">${esc(x.summary)}</p>${x.stack.length ? `<p class="rc-chips">${x.stack.map((t) => `<span class="pill">${esc(t)}</span>`).join('')}</p>` : ''}
    ${x.modules.length ? `<h3 class="ix-h">Modules</h3><div class="map-box">${graphSVG(x.modules.map((m) => ({ id: m.name, label: m.name, sub: m.path, title: m.purpose })), x.modules.flatMap((m) => m.uses.map((u) => ({ from: m.name, to: u, kind: 'uses' }))), 'layers')}</div>
      <details class="howto"><summary>Module details</summary>${list(x.modules, (m) => `<li><b>${esc(m.name)}</b> <span class="mono muted">${esc(m.path)}</span><br>${esc(m.purpose)}</li>`)}</details>` : ''}
    <div class="ix-cols"><div><h3>Exposes</h3>${list(x.exposes, (e) => `<li><span class="pill">${KIND[e.kind] || esc(e.kind)}</span> <span class="mono">${esc(e.name)}</span> <span class="muted mono ix-path">${esc(e.path)}</span></li>`)}</div>
    <div><h3>Calls</h3>${list(x.calls, (c) => `<li><span class="pill">${KIND[c.kind] || esc(c.kind)}</span> <span class="mono">${esc(c.target)}</span>${c.repo ? ` → <a class="mono" href="#/repos/${esc(c.repo)}">${esc(c.repo)}</a>` : ''} <span class="muted mono ix-path">${esc(c.path)}</span>${c.note ? `<span class="muted ix-note">${esc(c.note)}</span>` : ''}</li>`)}</div></div></div>`;
}

// The panel shown while a repository indexes: a page of code being scanned (the animation), the three stages and
// what the model is reading right now. pollIndex refreshes its text in place, so the animation never restarts.
const IX_STEPS = [['graph', 'Build the code graph'], ['checkout', 'Get the code'], ['read', 'Read it'], ['save', 'Write the map']];
function indexProgress(st) {
  let seed = 11;
  const rnd = () => { seed = (seed * 16807) % 2147483647; return seed / 2147483647; };
  const rows = Array.from({ length: 9 }, () => `<i style="margin-left:${Math.floor(rnd() * 4) * 10}px;width:${30 + Math.floor(rnd() * 55)}%"></i>`).join('');
  return `<div class="ixp" role="status" aria-live="polite">
    <div class="ixp-art" aria-hidden="true"><div class="ixp-page">${rows}</div><div class="ixp-page">${rows}</div><span class="ixp-scan"></span></div>
    <div class="ixp-b">
      <ol class="ixp-steps">${IX_STEPS.map(([k, l]) => `<li data-k="${k}">${l}</li>`).join('')}</ol>
      <p class="ixp-now"></p>
      <p class="ixp-meta muted"><span class="ixp-el"></span><span class="ixp-info"></span></p>
    </div></div>`;
}
function paintIndexProgress(sec, st) {
  const box = $('.ixp', sec);
  if (!box || !st) return;
  const at = Math.max(0, IX_STEPS.findIndex(([k]) => k === (st.step || 'checkout')));
  $$('.ixp-steps li', box).forEach((li, i) => { li.className = i < at ? 'done' : i === at ? 'cur' : ''; });
  $('.ixp-now', box).textContent = st.step === 'graph' ? 'Reading every file into the code graph…' : st.step === 'save' ? 'Writing down what lives here and how it connects…'
    : st.activity ? st.activity.replace(/^Read /, 'Reading ').replace(/^Grep /, 'Searching for ').replace(/^Glob /, 'Listing ') : st.step === 'read' ? 'Starting to read the code…' : 'Fetching the default branch…';
  box.dataset.started = st.started || '';
  paintIndexClock(box);
  $('.ixp-info', box).textContent = `${st.tools ? ` · ${st.tools} ${st.tools === 1 ? 'file or search' : 'files and searches'}` : ''} · usually a few minutes`;
}
// paintIndexClock shows the time since indexing started (box.dataset.started, set by paintIndexProgress).
function paintIndexClock(box) {
  const t0 = Date.parse(box.dataset.started || '');
  $('.ixp-el', box).textContent = fmtDur(t0 ? Math.max(0, Date.now() - t0) : 0);
}

function wireIndex(sec, repo) {
  const b = $('[data-index]', sec);
  if (b) b.onclick = () => busy(b, 'Starting…', async () => {
    try {
      await api(`/api/repos/${repoPath(repo)}/index`, { method: 'POST' });
      const ix = await api(`/api/repos/${repoPath(repo)}/index`, { quiet: true }).catch(() => null);
      if (ix && sec.isConnected) { sec.innerHTML = indexSection(repo, ix, true); paintIndexProgress(sec, ix.state); say(`Indexing ${repo}`); }
      pollIndex(sec, repo);
    } catch (x) { toast(x.message, true); }
  });
  if (b?.disabled) pollIndex(sec, repo);
}

function pollIndex(sec, repo) {
  const my = NAV;
  const t = setInterval(async () => {
    if (my !== NAV || !sec.isConnected) return clearInterval(t);
    const ix = await api(`/api/repos/${repoPath(repo)}/index`, { quiet: true }).catch(() => null);
    if (!ix) return;
    if (ix.state?.state === 'running') return paintIndexProgress(sec, ix.state);
    clearInterval(t);
    sec.innerHTML = indexSection(repo, ix, (await ME_P).admin);
    wireIndex(sec, repo);
    if (ix.state?.state !== 'error') { toast(`${repo} indexed`); say(`${repo} indexed`); }
  }, 2000);
  // the first paint and the clock between polls
  api(`/api/repos/${repoPath(repo)}/index`, { quiet: true }).then((ix) => ix?.state?.state === 'running' && paintIndexProgress(sec, ix.state)).catch(() => {});
  const clock = setInterval(() => {
    const box = $('.ixp', sec);
    if (!box || my !== NAV || !sec.isConnected) return clearInterval(clock);
    if (box.dataset.started) paintIndexClock(box);
  }, 1000);
}

// ----- the code graph of a repository -----
// What prism's code graph (no model) holds for the repository: its size, the interfaces it exposes and consumes,
// the last build and why the description was or wasn't refreshed. Admins rebuild it whole.
const IFACE = { http_route: 'Route', http_call: 'HTTP call', grpc_service: 'gRPC', grpc_call: 'gRPC call', graphql: 'GraphQL', graphql_op: 'GraphQL op', topic_pub: 'Publishes', topic_sub: 'Subscribes', package_pub: 'Package', package_import: 'Imports', table: 'Table', config: 'Config' };
function graphSection(repo, g, admin) {
  const st = g.state || {}, run = g.running, built = !!st.built_at;
  const btn = admin ? `<button class="btn quiet sm" type="button" data-cg${run ? ' disabled' : ''}>${run ? '<span class="spin" aria-hidden="true"></span>Building…' : built ? 'Rebuild' : 'Build now'}</button>` : '';
  const head = `<div class="sec-h"><h2>Code graph</h2>${built ? `<span class="muted">Built ${agoHTML(st.built_at)}${st.head ? ` at <span class="mono">${esc(st.head.slice(0, 7))}</span>` : ''}</span>` : ''}${btn}</div>`;
  const err = st.error ? `<p class="err">Last build failed: ${esc(st.error)}</p>` : '';
  const prog = run ? `<p class="st" role="status"><span class="spin" aria-hidden="true"></span>${esc({ checkout: 'Fetching the main branch', read: 'Reading the files', save: 'Saving' }[run.step] || 'Building')}… <span class="muted">${esc(run.reason || '')}</span></p>` : '';
  if (!built) return head + err + prog + (run ? '' : `<p class="muted">Not built yet. The code graph reads the main branch without a model: functions and who calls them, imports, and the routes, calls, topics and packages this repository shares with the others. ${g.on_merge ? 'It is built on the next merge or watcher pass.' : ''}</p>`);
  const url = (p, l) => `https://github.com/${repo}/blob/${st.head}/${p.split('/').map(enc).join('/')}#L${l}`;
  const list = (xs) => (xs.length ? `<ul class="ix-list cg-list">${xs.map((x) => `<li><span class="pill">${esc(IFACE[x.kind] || x.kind)}</span> <span class="mono">${esc(x.key)}</span> <a class="muted mono ix-path" href="${esc(url(x.path, x.line))}" target="_blank" rel="noopener noreferrer">${esc(x.path)}:${x.line}</a>${x.count > 1 ? ` <span class="muted">· ${num(x.count)} places</span>` : ''}</li>`).join('')}</ul>` : '<p class="muted">None found.</p>');
  const mode = { full: 'Read every file', incremental: `Read the ${num(st.changed)} ${st.changed === 1 ? 'file' : 'files'} that changed`, unchanged: 'Nothing changed' }[st.mode] || '';
  return head + err + prog + `<div${run ? ' class="ix-stale"' : ''}>${kpiStrip([
    { label: 'Files', value: st.files }, { label: 'Symbols', value: st.symbols }, { label: 'References', value: st.refs }, { label: 'Interfaces', value: st.ifaces },
  ])}
    ${st.partial ? `<p class="warn">Partial: ${esc(st.partial_note || 'cut short by the size limits')}</p>` : ''}
    <dl class="dl">
      <div><dt>Last build</dt><dd>${esc(mode)}${st.duration_ms ? ` in ${st.duration_ms < 1000 ? `${num(st.duration_ms)} ms` : esc(fmtDur(st.duration_ms))}` : ''}${st.reason ? ` · <span class="muted">${esc(st.reason)}</span>` : ''}</dd></div>
      <div><dt>On merge</dt><dd>${g.on_merge ? 'Updated whenever something merges into the main branch' : '<span class="muted">Not kept up to date on merge (Settings → Repositories)</span>'}</dd></div>
      <div><dt>Description</dt><dd>${st.desc_note ? `${esc(st.desc_note)}${st.desc_at ? ` <span class="muted">· ${agoHTML(st.desc_at)}</span>` : ''}` : '<span class="muted">Not decided yet</span>'}</dd></div>
    </dl>
    <div class="ix-cols"><div><h3>Exposes</h3>${list(g.exposed || [])}</div><div><h3>Consumes</h3>${list(g.consumed || [])}</div></div>
    <p class="hint">Found by reading the code, without a model. Calls are matched to functions by name, so two functions with one name share their callers.</p></div>`;
}
function wireGraph(sec, repo) {
  const b = $('[data-cg]', sec);
  if (b) b.onclick = () => busy(b, 'Starting…', async () => {
    try {
      const g = await api(`/api/repos/${repoPath(repo)}/graph/rebuild`, { method: 'POST' });
      if (sec.isConnected) { sec.innerHTML = graphSection(repo, g, true); say(`Building the code graph of ${repo}`); }
      pollGraph(sec, repo);
    } catch (x) { toast(x.message, true); }
  });
  if (b?.disabled) pollGraph(sec, repo);
}
function pollGraph(sec, repo) {
  const my = NAV;
  const t = setInterval(async () => {
    if (my !== NAV || !sec.isConnected) return clearInterval(t);
    const g = await api(`/api/repos/${repoPath(repo)}/graph`, { quiet: true }).catch(() => null);
    if (!g) return;
    if (g.running) { const p = $('.st', sec); if (p) p.outerHTML = graphSection(repo, g, true).match(/<p class="st"[\s\S]*?<\/p>/)?.[0] || ''; return; }
    clearInterval(t);
    sec.innerHTML = graphSection(repo, g, (await ME_P).admin);
    wireGraph(sec, repo);
    if (!g.state?.error) { toast(`Code graph of ${repo} built`); say(`Code graph of ${repo} built`); }
  }, 2000);
}

// ----- security advisories -----
// Known vulnerabilities in a repository's dependencies, from OSV.dev (advisory*.go): the main branch's open ones on
// its page, checked on every merge and once a day; the scan and the per-repository switches for admins.
const ADV_REACH = { called: 'Vulnerable function called', imported: 'Imported', not_imported: 'Not imported (transitive)', unknown: 'Unknown' };
// the CVE first, as titles do ("CVE-2021-23337 / GHSA-35jh-r3h4-6jhm"), or the advisory's one id
const advLabel = (a) => { const c = a.id?.startsWith('CVE-') ? a.id : (a.aliases || []).find((x) => x.startsWith('CVE-')); return c && c !== a.id ? `${c} / ${a.id}` : a.id || ''; };
const advSev = (s) => `<span class="sev" data-sev="${esc(s === 'critical' ? 'high' : s)}">${esc(cap(s))}</span>`;
function advReach(h) {
  const r = h.reach;
  if (!r) return '<span class="muted">—</span>';
  const where = r.state === 'called' ? (r.calls || []) : r.state === 'imported' ? (r.where || []) : [];
  return `${esc(ADV_REACH[r.state] || r.state)}${where.length ? `<span class="sub mono">${where.slice(0, 3).map(esc).join('<br>')}</span>` : r.note && r.state !== 'not_imported' ? `<span class="sub">${esc(r.note)}</span>` : ''}`;
}
function advRow(x) {
  const a = x.advisory || {};
  return `<tr><td>${advSev(x.severity || a.severity)}</td>
    <td><span class="t mono">${esc(x.package)} ${esc((x.versions || []).join(', '))}</span><span class="sub">${esc(x.ecosystem)} · <span class="mono">${esc(x.path)}</span>${x.direct ? '' : ' · transitive'}</span></td>
    <td><a class="t mono" href="${esc(a.url)}" target="_blank" rel="noopener noreferrer">${esc(advLabel(a))} ${ICON.external}</a><span class="sub">${esc(a.summary || '')}</span>${x.issue_url && /^https:\/\/github\.com\//.test(x.issue_url) ? `<a class="sub" href="${esc(x.issue_url)}" target="_blank" rel="noopener noreferrer">GitHub issue</a>` : ''}</td>
    <td>${a.fixed ? `<span class="mono">${esc(a.fixed)}</span>` : '<span class="muted">No fix yet</span>'}</td>
    <td>${advReach(x)}</td>
    <td class="r">${x.status === 'fixed' && x.fixed_at ? `fixed ${agoHTML(x.fixed_at)}` : agoHTML(x.first_seen)}</td></tr>`;
}
// followSection: what changed in other repositories that this one uses (each must be followed here), what its own
// merges asked others to follow, and what each link's two sides must keep in sync (dreaming's "explain" switch).
// Open and one-sided items first; the rest is folded, never cut.
const FOLLOW_ST = { open: ['Must follow', 'amber'], missed: ['Not followed in 7 days', 'red'], followed: ['Followed', 'green'], resolved: ['No longer used', ''] };
function followRow(f, mine) {
  const [label, cls] = FOLLOW_ST[f.status] || [f.status, ''];
  const keys = (f.keys || []).map((k) => `<li><span class="mono">${esc(k.key)}</span>${k.how === 'removed' ? ' <span class="muted">removed or renamed</span>' : ''} · used at <span class="mono">${esc(k.use_at)}</span></li>`).join('');
  const who = mine ? `<a class="mono" href="#/repos/${esc(f.from)}">${esc(f.from)}</a> #${f.from_pr}` : `<a class="mono" href="#/repos/${esc(f.to)}">${esc(f.to)}</a> uses what #${f.from_pr} changed`;
  return `<li><span class="pill ${cls}">${esc(label)}</span> ${who}${f.to_pr ? ` · followed by #${f.to_pr}` : ''} <span class="muted">${agoHTML(f.merged_at)}</span><ul class="fol-k">${keys}</ul></li>`;
}
function followSection(repo, v) {
  if (!v || (!v.follow?.length && !v.asked?.length && !v.links?.length)) return '';
  const live = (f) => f.status === 'open' || f.status === 'missed';
  const list = (xs, mine) => {
    const now = xs.filter(live), old = xs.filter((f) => !live(f));
    return `${now.length ? `<ul class="fol-l">${now.map((f) => followRow(f, mine)).join('')}</ul>` : ''}${old.length ? `<details><summary>Earlier · ${num(old.length)}</summary><ul class="fol-l">${old.map((f) => followRow(f, mine)).join('')}</ul></details>` : ''}`;
  };
  const links = (v.links || []).map((l) => `<li><span class="mono">${esc(l.from)}</span> → <span class="mono">${esc(l.to)}</span>${l.contract ? `<p>${esc(l.contract)}</p>` : ''}${(l.rules || []).map((r) => `<p class="muted">Rule: ${esc(r)}</p>`).join('')}</li>`).join('');
  return `<section class="sec" id="fol-sec"><div class="sec-h"><h2>Linked repositories</h2></div>
    ${v.follow?.length ? `<h3>Changes to follow here</h3>${list(v.follow, true)}` : ''}
    ${v.asked?.length ? `<h3>Changes others must follow</h3>${list(v.asked, false)}` : ''}
    ${links ? `<h3>What must stay in sync</h3><ul class="fol-l">${links}</ul>` : ''}
    <p class="hint">From pull requests merged into the main branches. Reviews of this repository read what it must follow until it does.</p></section>`;
}
function advisorySection(repo, a, admin) {
  const sc = a.scan, run = a.running, on = a.enabled && a.repo_enabled;
  const btn = admin && on ? `<button class="btn quiet sm" type="button" data-adv-scan${run ? ' disabled' : ''}>${run ? '<span class="spin" aria-hidden="true"></span>Scanning…' : 'Scan now'}</button>` : '';
  const head = `<div class="sec-h"><h2>Security advisories</h2>${sc?.scanned_at ? `<span class="muted">Scanned ${agoHTML(sc.scanned_at)}${sc.head ? ` at <span class="mono">${esc(sc.head.slice(0, 7))}</span>` : ''}</span>` : ''}${btn}</div>`;
  const sw = admin ? `<div class="adv-sw"><label class="chk"><input type="checkbox" data-adv-on${a.repo_enabled ? ' checked' : ''}${a.enabled ? '' : ' disabled'}><span>Check this repository’s dependencies against OSV.dev</span></label>
    <label class="chk"><input type="checkbox" data-adv-issues${a.issues ? ' checked' : ''}${on ? '' : ' disabled'}><span>Open a GitHub issue for each new critical or high advisory</span></label></div>` : '';
  if (!a.enabled) return head + `<p class="muted">Checking dependencies against public advisories is off for every repository${admin ? ' (Settings → Repositories)' : ''}.</p>`;
  if (!a.repo_enabled) return head + `<p class="muted">Checking dependencies against public advisories is off for this repository.</p>` + sw;
  const err = sc?.error ? `<p class="err">Last scan failed: ${esc(sc.error)}</p>` : '';
  const open = a.open || [], fixed = a.fixed || [];
  const count = {};
  open.forEach((x) => { count[x.severity] = (count[x.severity] || 0) + 1; });
  const body = !sc?.scanned_at ? `<p class="muted">Not scanned yet. prism checks the main branch’s dependencies on every merge and once a day; only package names and versions are sent to OSV.dev.</p>`
    : `${kpiStrip([{ label: 'Open', value: open.length }, { label: 'Critical', value: count.critical || 0 }, { label: 'High', value: count.high || 0 }, { label: 'Dependencies checked', value: sc.deps, sub: sc.private ? `${num(sc.private)} private, not sent` : '' }])}
      ${open.length ? `<table class="tbl adv-t"><thead><tr><th>Severity</th><th>Package</th><th>Advisory</th><th>Fixed in</th><th>In your code</th><th class="r">First seen</th></tr></thead><tbody>${open.map(advRow).join('')}</tbody></table>`
        : '<p class="muted">No known vulnerabilities in the main branch’s dependencies.</p>'}
      ${fixed.length ? `<details class="adv-fixed"><summary>Fixed lately · ${num(fixed.length)}</summary><table class="tbl adv-t"><tbody>${fixed.map(advRow).join('')}</tbody></table></details>` : ''}`;
  return head + err + body + sw + `<p class="hint">From OSV.dev (GitHub Advisory Database, Go, PyPA, RustSec and more), read from lockfiles. ${a.slack ? 'New critical and high ones are posted to Slack.' : ''} “In your code” comes from the code graph of the main branch.</p>`;
}
function wireAdvisories(sec, repo, admin) {
  const base = `/api/repos/${repoPath(repo)}/advisories`;
  const redraw = (a) => { if (sec.isConnected) { sec.innerHTML = advisorySection(repo, a, admin); wireAdvisories(sec, repo, admin); } };
  const b = $('[data-adv-scan]', sec);
  if (b && !b.disabled) b.onclick = () => busy(b, 'Starting…', async () => {
    try { redraw(await api(`${base}/scan`, { method: 'POST' })); say(`Scanning the dependencies of ${repo}`); } catch (x) { toast(x.message, true); } // the redraw polls while it runs
  });
  if (b?.disabled) pollAdvisories(sec, repo, admin);
  const on = $('[data-adv-on]', sec), is = $('[data-adv-issues]', sec);
  const save = async (el) => {
    el.disabled = true;
    try { redraw(await api(`${base}/settings`, { method: 'PUT', body: { enabled: on.checked, issues: !!is?.checked } })); toast('Saved'); }
    catch (x) { el.checked = !el.checked; el.disabled = false; toast(x.message, true); }
  };
  if (on) on.onchange = () => save(on);
  if (is) is.onchange = () => save(is);
}
function pollAdvisories(sec, repo, admin) {
  if (sec.advPoll) return; // one poll per section: every redraw while it scans would start another
  const my = NAV;
  const stop = () => { clearInterval(t); sec.advPoll = null; };
  const t = sec.advPoll = setInterval(async () => {
    if (my !== NAV || !sec.isConnected) return stop();
    const a = await api(`/api/repos/${repoPath(repo)}/advisories`, { quiet: true }).catch(() => null);
    if (!a || a.running || sec.advPoll !== t) return;
    stop();
    sec.innerHTML = advisorySection(repo, a, admin);
    wireAdvisories(sec, repo, admin);
    toast(a.scan?.error ? `Scan failed: ${a.scan.error}` : `Dependencies of ${repo} scanned`);
  }, 2000);
}

// graphSVG draws nodes and directed edges. 'circle' places services round a ring; 'layers' puts each node above the
// nodes it uses (longest path), for module maps. Edge kinds (EDGE_KIND): admin (solid), learned (dashed), interface
// and package (dotted), suggested by indexing (faint); any edge still waiting for an admin (status suggested) is
// faint too. Two repositories joined by several edges get parallel lines; an edge with evidence shows its count.
// opts.edges makes every edge a button (data-id, data-from, data-to) with a wide transparent hit stroke;
// opts.handles adds a connector handle (data-handle) on each node's edge to drag a new link from.
const EDGE_KIND = { admin: 'Linked by an admin', learned: 'Learned from reviews', interface: 'Their code meets', package: 'Package dependency', suggested: 'Suggested by indexing' };
const EDGE_KINDS = Object.keys(EDGE_KIND);
function graphSVG(nodes, edges, layout, sel = '', opts = {}) {
  const W = 168, H = 44, ids = new Map(nodes.map((n, i) => [n.id, i]));
  edges = edges.filter((e) => ids.has(e.from) && ids.has(e.to) && e.from !== e.to).map((e) => ({ ...e, kind: EDGE_KIND[e.kind] ? e.kind : 'uses' })); // uses: a module map's plain edge
  // parallel edges: the place of each among the edges joining the same two nodes, either way
  const pair = (e) => [e.from, e.to].sort().join('\n'), group = new Map();
  edges.forEach((e) => { const k = pair(e); group.set(k, [...(group.get(k) || []), e]); });
  let pos, width, height;
  if (layout === 'circle' && nodes.length > 2) {
    const R = Math.max(150, (nodes.length * (W + 24)) / (2 * Math.PI));
    width = height = 2 * R + W + 40;
    pos = nodes.map((_, i) => { const a = (2 * Math.PI * i) / nodes.length - Math.PI / 2; return [width / 2 + R * Math.cos(a) - W / 2, height / 2 + R * Math.sin(a) - H / 2]; });
  } else {
    const level = nodes.map(() => 0);
    for (let k = 0; k < nodes.length; k++) for (const e of edges) { const a = ids.get(e.from), b = ids.get(e.to); if (level[b] < level[a] + 1 && level[a] + 1 < nodes.length) level[b] = level[a] + 1; }
    const rows = [];
    nodes.forEach((_, i) => (rows[level[i]] ||= []).push(i));
    const cols = Math.max(...rows.filter(Boolean).map((r) => r.length));
    width = Math.max(1, cols) * (W + 24) + 24; height = rows.length * (H + 48) + 16;
    pos = [];
    rows.forEach((r, y) => r?.forEach((i, x) => { pos[i] = [24 + x * (W + 24) + ((cols - r.length) * (W + 24)) / 2, 16 + y * (H + 48)]; }));
  }
  const c = (i) => [pos[i][0] + W / 2, pos[i][1] + H / 2];
  const clipTo = ([x1, y1], [x2, y2]) => { const dx = x2 - x1, dy = y2 - y1, t = Math.min(W / 2 / Math.abs(dx || 1e-9), H / 2 / Math.abs(dy || 1e-9)); return [x2 - dx * t, y2 - dy * t]; };
  const line = (e) => {
    let a = c(ids.get(e.from)), b = c(ids.get(e.to));
    const g = group.get(pair(e)), k = g.indexOf(e), off = (k - (g.length - 1) / 2) * 9;
    if (off) { // shift both ends sideways, the same way whichever direction the edge goes
      const [p, q] = e.from < e.to ? [a, b] : [b, a], len = Math.hypot(q[0] - p[0], q[1] - p[1]) || 1, nx = -(q[1] - p[1]) / len * off, ny = (q[0] - p[0]) / len * off;
      a = [a[0] + nx, a[1] + ny]; b = [b[0] + nx, b[1] + ny];
    }
    const [x1, y1] = clipTo(b, a), [x2, y2] = clipTo(a, b);
    const waiting = e.status === 'suggested', cls = `${e.kind}${waiting ? ' sug' : ''}`;
    const what = `${EDGE_KIND[e.kind] || 'uses'}${waiting ? ', waiting for an admin' : ''}${e.count ? `, ${e.count} ${e.count === 1 ? 'place' : 'places'}` : ''}`;
    const tip = `<title>${esc(`${e.from} → ${e.to}${e.note ? `: ${e.note}` : ''} (${what})`)}</title>`;
    const ln = (cl) => `<line class="${cl}" x1="${x1}" y1="${y1}" x2="${x2}" y2="${y2}"${cl === 'ge-hit' ? '' : ` marker-end="url(#arr-${e.kind})"`}/>`;
    const count = e.count > 1 && (e.kind === 'interface' || e.kind === 'package') ? `<text class="gc" x="${(x1 + x2) / 2}" y="${(y1 + y2) / 2 - 4}">${e.count}</text>` : '';
    if (!opts.edges) return `<g class="ge-g">${tip}${ln(`ge ${cls}`)}</g>`;
    const label = `${e.from} to ${e.to}: ${what}${e.note ? `. ${e.note}` : ''}`;
    return `<g class="gew ${cls}" data-id="${esc(String(e.id ?? ''))}" data-from="${esc(e.from)}" data-to="${esc(e.to)}" tabindex="0" role="button" aria-label="${esc(label)}">${tip}${ln('ge-hit')}${ln(`ge ${cls}`)}${count}</g>`;
  };
  const cut = (t, n) => (t.length > n ? t.slice(0, n - 1) + '…' : t);
  const node = (n, i) => `<g class="gn${n.id === sel ? ' sel' : ''}${n.dim ? ' dim' : ''}" data-node="${esc(n.id)}" tabindex="0" role="button" aria-label="${esc(n.label)}" transform="translate(${pos[i][0]},${pos[i][1]})"><title>${esc(n.title || n.label)}</title>
      <rect width="${W}" height="${H}" rx="6"/><text x="10" y="${n.sub ? 18 : 27}" class="gl">${esc(cut(n.label, 22))}</text>${n.sub ? `<text x="10" y="34" class="gs">${esc(cut(n.sub, 26))}</text>` : ''}${opts.handles ? `<g class="gh" data-handle="${esc(n.id)}" transform="translate(${W},${H / 2})" aria-hidden="true"><title>Drag to another repository to link them</title><circle class="gh-hit" r="12"/><circle class="gh-dot" r="5"/></g>` : ''}</g>`;
  const marker = (k) => `<marker id="arr-${k}" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M0,0L10,5L0,10z" class="ga ${k}"/></marker>`;
  return `<svg class="graph${opts.handles ? ' can-link' : ''}" viewBox="0 0 ${width} ${height}" width="${width}" height="${height}" role="${opts.edges ? 'group' : 'img'}" aria-label="Map"><defs>${[...EDGE_KINDS, 'uses'].map(marker).join('')}</defs>${edges.map(line).join('')}${nodes.map(node).join('')}</svg>`;
}

async function viewMap() {
  const my = NAV;
  const head = (meta = []) => pageHeader({ top: true, title: 'Map', meta, actions: `<a class="btn quiet" href="#/repos">Repositories</a>` });
  mount(head([sb('7em', 'il'), sb('5em', 'il')]) + `<div class="map"><div class="map-main">${skeleton('map', 6)}</div><aside class="map-side">${skeleton('lines', 4, { cls: 'sk-mside' })}</aside></div>`);
  let m, me;
  try { me = await ME_P; } catch (e) { if (my === NAV) mount(head() + loadError('the map', e)); return; }
  try { m = await pace(api('/api/map')); } catch (e) { if (my === NAV) mount(head() + loadError('the map', e)); return; }
  if (my !== NAV) return;
  if (!m.nodes.length) return mount(head() + emptyState({ icon: 'repo', title: 'No repositories yet', text: 'Add repositories under Settings to see how your services connect.', action: me.admin ? { label: 'Add a repository', href: '#/settings?sec=repos' } : null }));
  const sug = m.edges.filter((e) => e.status === 'suggested');
  const same = (a, b) => a.toLowerCase() === b.toLowerCase();
  const isLink = (e) => e.kind === 'admin' || e.kind === 'learned'; // what an admin edits here; the rest is found
  // a link works both ways, so a pair counts as linked whichever repository holds it
  const linkOf = (a, b) => m.edges.find((e) => isLink(e) && ((same(e.from, a) && same(e.to, b)) || (same(e.from, b) && same(e.to, a))));
  const NOTE_PH = 'src/api calls match server routes'; // short enough for the side panel's field
  const nodeEl = (id) => $(`#map-g [data-node="${CSS.escape(id)}"]`, app);
  const edgeEl = (e) => $(`#map-g [data-id="${CSS.escape(String(e.id))}"]`, app);
  let sel = '', drag = null, noClick = false;
  const draw = () => {
    const nb = new Set(sel ? m.edges.filter((e) => e.from === sel || e.to === sel).flatMap((e) => [e.from, e.to]) : []);
    const nodes = m.nodes.map((n) => ({ id: n.repo, label: n.repo.split('/')[1], sub: n.repo.split('/')[0], title: n.summary || 'Not indexed yet', dim: sel && n.repo !== sel && !nb.has(n.repo) }));
    $('#map-g', app).innerHTML = graphSVG(nodes, m.edges, 'circle', sel, { edges: true, handles: me.admin });
    $$('#map-g [data-node]', app).forEach((g) => { g.onclick = g.onkeydown = (e) => {
      if (e.type === 'keydown' && e.key !== 'Enter' && e.key !== ' ') return;
      if (e.type === 'click' && noClick) return; // the end of a drag, not a click
      e.preventDefault?.(); sel = sel === g.dataset.node ? '' : g.dataset.node; draw(); side();
      nodeEl(g.dataset.node)?.focus({ preventScroll: true }); // draw() replaced the node, so keep focus on it
    }; });
    $$('#map-g [data-from]', app).forEach((g) => { g.onclick = g.onkeydown = (e) => {
      if (e.type === 'keydown' && e.key !== 'Enter' && e.key !== ' ') return;
      e.preventDefault();
      const r = g.getBoundingClientRect();
      edgePop(+g.dataset.id, e.type === 'click' && e.clientX ? [e.clientX, e.clientY] : [r.left + r.width / 2, r.top + r.height / 2]);
    }; });
    if (me.admin) wireDrag($('#map-g svg', app));
  };

  // useMap redraws from a map the server sent (after saving links here or applying a proposal in the chat).
  const useMap = (next) => {
    m = next; sug.splice(0, sug.length, ...m.edges.filter((e) => e.status === 'suggested'));
    if (sel && !m.nodes.some((n) => n.repo === sel)) sel = '';
    draw(); side();
  };
  // preview shows a chat proposal on the map while its card is hovered or focused: a dashed accent line between the
  // two repositories for a new link, the link itself highlighted for a change or removal. null clears it.
  // svgLine adds a line under the nodes, so it runs between them and never crosses a name.
  const svgLine = (svg, cls, x1, y1, x2, y2) => {
    const l = document.createElementNS('http://www.w3.org/2000/svg', 'line');
    l.setAttribute('class', cls);
    for (const [k, v] of Object.entries({ x1, y1, x2, y2 })) l.setAttribute(k, v);
    svg.insertBefore(l, $('.gn', svg));
    return l;
  };
  const preview = (p) => {
    const svg = $('#map-g svg', app);
    if (!svg) return;
    $$('.g-preview', svg).forEach((l) => l.remove());
    $$('.pv', svg).forEach((g) => g.classList.remove('pv', 'pv-rm'));
    if (!p) return;
    const a = nodeEl(m.nodes.find((n) => same(n.repo, p.from))?.repo || ''), b = nodeEl(m.nodes.find((n) => same(n.repo, p.to))?.repo || '');
    if (!a || !b) return;
    a.classList.add('pv'); b.classList.add('pv');
    if (p.op !== 'add') {
      const e = $$('#map-g .gew.admin, #map-g .gew.learned', app).find((g) => (same(g.dataset.from, p.from) && same(g.dataset.to, p.to)) || (same(g.dataset.from, p.to) && same(g.dataset.to, p.from)));
      if (e) { e.classList.add('pv'); e.classList.toggle('pv-rm', p.op === 'remove'); return; }
    }
    const mid = (g) => { const t = g.transform.baseVal.consolidate()?.matrix, r = $('rect', g); return [(t?.e || 0) + r.width.baseVal.value / 2, (t?.f || 0) + r.height.baseVal.value / 2]; };
    const [x1, y1] = mid(a), [x2, y2] = mid(b);
    svgLine(svg, 'g-preview', x1, y1, x2, y2); // under the nodes, so it runs between them
  };

  // saveLinks changes one repository's links, starting from the latest settings, then redraws from the server's
  // map. On an error the map stays as it was and the server's message is shown.
  const saveLinks = async (repo, edit, done) => {
    try {
      const c = (await api('/api/repos')).find((x) => same(x.repo, repo));
      if (!c) throw new Error(`${repo} is no longer listed`);
      await api(`/api/repos/${repoPath(c.repo)}`, { method: 'PUT', body: { ...c, links: edit(c.links || []) } });
      const next = await refreshing($('#map-g', app), api('/api/map'), 'Redrawing the map…');
      if (my !== NAV) return true;
      useMap(next); toast(done);
      return true;
    } catch (x) { toast(x.message, true); return false; }
  };
  const addLink = (from, to, note) => saveLinks(from, (ls) => [...ls, { repo: to, note }], `Linked ${from} and ${to}`);

  // One small popover for adding a link after a drop and for a link's note. popBack says what gets focus back.
  let popBack = null, popFocus = false;
  const pop = () => $('#map-pop', app);
  const wirePop = () => {
    const p = pop();
    p.addEventListener('beforetoggle', (e) => { if (e.newState === 'closed') popFocus = p.contains(document.activeElement); });
    p.addEventListener('toggle', (e) => {
      if (e.newState !== 'closed') return;
      if (!drag) $('#map-g .g-rubber', app)?.remove();
      const b = popBack; popBack = null;
      if (popFocus) b?.()?.focus({ preventScroll: true });
    });
  };
  const closePop = (focus = true) => {
    const p = pop(), b = popBack;
    popBack = null;
    if (p?.matches(':popover-open')) p.hidePopover();
    if (focus) b?.()?.focus({ preventScroll: true });
  };
  const openPop = (label, html, [x, y], back) => {
    closePop(false);
    const p = pop();
    p.setAttribute('aria-label', label);
    p.innerHTML = html; popBack = back;
    p.style.left = '0px'; p.style.top = '0px';
    p.showPopover();
    const w = p.offsetWidth, h = p.offsetHeight;
    p.style.left = `${Math.max(8, Math.min(innerWidth - w - 8, x - w / 2))}px`;
    p.style.top = `${y + 14 + h > innerHeight - 8 ? Math.max(8, y - h - 14) : y + 14}px`;
    ($('input', p) || $('button', p))?.focus();
    return p;
  };
  const noteField = (v = '', id = 'mp-note') => `<label class="fl" for="${id}">What must stay in sync (optional)</label>
    <input id="${id}" maxlength="500" autocomplete="off" spellcheck="false" placeholder="${esc(NOTE_PH)}" value="${esc(v)}">`;
  const addPop = (from, to, at) => {
    const dup = linkOf(from, to);
    if (dup) return edgePop(dup.id, at, true);
    const p = openPop(`Link ${from} and ${to}`, `<form class="mp" novalidate>
      <p class="mp-t">Link <span class="mono">${esc(from)}</span> and <span class="mono">${esc(to)}</span></p>${noteField()}
      <div class="mp-a"><button class="btn quiet sm" type="button" data-k="x">Cancel</button><button class="btn primary sm" type="submit">Add link</button></div></form>`, at, () => nodeEl(from));
    $('[data-k="x"]', p).onclick = () => closePop();
    $('form', p).onsubmit = async (e) => {
      e.preventDefault();
      const b = $('[type="submit"]', p);
      if (await busy(b, 'Linking…', addLink(from, to, $('#mp-note', p).value.trim()), { lock: [$('[data-k="x"]', p)] })) closePop();
    };
  };
  // edgePop shows a link's note; admins can edit the note or remove the link (learned ones too). An edge the code
  // graph or indexing found shows its evidence instead (evidencePop). dup: the pair was dropped on again, so say it is
  // already linked.
  const edgePop = (id, at, dup) => {
    const e = m.edges.find((x) => x.id === id);
    if (!e) return;
    if (!isLink(e)) return evidencePop(e, at);
    const back = () => edgeEl(e) || nodeEl(e.from);
    const title = `<p class="mp-t"><span class="mono">${esc(e.from)}</span> linked to <span class="mono">${esc(e.to)}</span></p>`;
    const p = openPop(`${e.from} linked to ${e.to}`, `<div class="mp">${dup ? '<p class="mp-x">These repositories are already linked.</p>' : ''}${title}
      ${e.kind === 'learned' ? '<p class="mp-x muted">Learned from reviews</p>' : ''}${e.stale_since ? `<p class="mp-x">${staleBadge(e)} <span class="muted">${esc(e.stale_reason || '')}</span></p>` : ''}
      <p class="mp-n${e.note ? '' : ' muted'}">${e.note ? esc(e.note) : 'No note on what must stay in sync.'}</p>
      ${me.admin ? '<div class="mp-a"><button class="btn quiet sm mp-rm" type="button" data-k="rm">Remove link</button><button class="btn quiet sm" type="button" data-k="edit">Edit note</button></div>' : ''}</div>`, at, back);
    if (!me.admin) return;
    $('[data-k="edit"]', p).focus(); // not the destructive Remove link, which comes first
    $('[data-k="edit"]', p).onclick = () => {
      $('.mp', p).innerHTML = `${title}<form novalidate>${noteField(e.note || '')}
        <div class="mp-a"><button class="btn quiet sm" type="button" data-k="x">Cancel</button><button class="btn primary sm" type="submit">Save</button></div></form>`;
      const inp = $('#mp-note', p);
      inp.focus(); inp.select();
      $('[data-k="x"]', p).onclick = () => closePop();
      $('form', p).onsubmit = async (ev) => {
        ev.preventDefault();
        const b = $('[type="submit"]', p), note = inp.value.trim();
        if (await busy(b, 'Saving…', saveLinks(e.from, (ls) => ls.map((l) => (same(l.repo, e.to) ? { ...l, note } : l)), 'Note saved'), { lock: [$('[data-k="x"]', p)] })) closePop();
      };
    };
    $('[data-k="rm"]', p).onclick = async () => {
      closePop();
      const back2 = m.edges.some((x) => x !== e && isLink(x) && same(x.from, e.to) && same(x.to, e.from));
      if (!(await confirmDlg({ title: 'Remove this link?', text: back2 ? `${e.to} still links back to ${e.from}, so reviews of either keep reading the other.` : `Reviews of ${e.from} and ${e.to} will no longer read each other.`, action: 'Remove link', danger: true }))) return;
      const done = progress(); // confirmed in a dialog: no button left to spin
      if (await saveLinks(e.from, (ls) => ls.filter((l) => !same(l.repo, e.to)), `Removed the link between ${e.from} and ${e.to}`).finally(done)) nodeEl(e.from)?.focus({ preventScroll: true });
    };
  };

  // evidencePop shows where two repositories' code meets ("web: src/api/signup.ts:18 fetch POST /v1/signup → auth:
  // routes/signup.go:42"), each place a link to the line on GitHub at the commit the graph read; admins accept or
  // dismiss a suggestion.
  const short = (r) => r.split('/')[1] || r;
  const lineURL = (repo, at) => {
    const head = m.nodes.find((n) => same(n.repo, repo))?.graph?.head, [p, l] = String(at || '').split(/:(?=\d+$)/);
    return head && p ? `https://github.com/${repo}/blob/${head}/${p.split('/').map(enc).join('/')}${l ? `#L${l}` : ''}` : '';
  };
  const place = (repo, at, sym) => {
    if (!at) return '';
    const u = lineURL(repo, at), t = `${esc(short(repo))}: ${esc(at)}`;
    return `${u ? `<a class="mono" href="${esc(u)}" target="_blank" rel="noopener noreferrer">${t}</a>` : `<span class="mono">${t}</span>`}${sym ? ` <span class="muted">${esc(sym)}</span>` : ''}`;
  };
  const evLine = (e, x) => `<li>${place(e.from, x.from, x.from_symbol)} <span class="pill${x.weak ? ' amber' : ''}">${esc(x.kind)}</span> <span class="mono">${esc(x.key)}</span>${x.detail ? ` <span class="muted">${esc(x.detail)}</span>` : ''}${x.to ? ` → ${place(e.to, x.to, x.to_symbol)}` : ''}${x.to_key ? ` <span class="muted mono">(${esc(x.to_key)})</span>` : ''}</li>`;
  const decide = async (b, id, act) => {
    try {
      const r = await busy(b, act === 'accept' ? 'Accepting…' : 'Dismissing…', api(`/api/edges/${id}/${act}`, { method: 'POST' }));
      if (my !== NAV) return;
      closePop(false); useMap(r.map);
      toast(act === 'accept' ? `Accepted: reviews of ${r.edge.from} and ${r.edge.to} now read each other` : 'Dismissed: it won’t be suggested again');
    } catch (x) { toast(x.message, true); }
  };
  const evidencePop = (e, at) => {
    const waiting = e.status === 'suggested';
    const p = openPop(`${e.from} to ${e.to}`, `<div class="mp mp-wide"><p class="mp-t"><span class="mono">${esc(e.from)}</span> → <span class="mono">${esc(e.to)}</span></p>
      <p class="mp-x muted">${esc(EDGE_KIND[e.kind] || e.kind)}${waiting ? ' · suggested, not read by reviews yet' : ' · reviews read across it'}${e.weak ? ' · weak evidence' : ''}${staleBadge(e)}</p>
      ${e.note ? `<p class="mp-n">${esc(e.note)}</p>` : ''}<div class="mp-ev" aria-busy="true">${skeleton('lines', 3)}</div>
      ${me.admin && waiting ? '<div class="mp-a"><button class="btn quiet sm" type="button" data-k="dismiss">Dismiss</button><button class="btn primary sm" type="button" data-k="accept">Accept</button></div>' : ''}</div>`, at, () => edgeEl(e) || nodeEl(e.from));
    $$('[data-k="accept"], [data-k="dismiss"]', p).forEach((b) => (b.onclick = () => decide(b, e.id, b.dataset.k)));
    api(`/api/edges/${e.id}`, { quiet: true }).then((full) => {
      const box = $('.mp-ev', p);
      if (!box || !p.matches(':popover-open')) return;
      const ev = full.evidence || [];
      box.removeAttribute('aria-busy');
      box.innerHTML = ev.length ? `<ul class="mp-evl">${ev.map((x) => evLine(e, x)).join('')}</ul>${full.evidence_count > ev.length ? `<p class="muted">and ${num(full.evidence_count - ev.length)} more</p>` : ''}`
        : '<p class="muted">No evidence recorded.</p>';
      api(`/api/edges/${e.id}/explain`, { quiet: true }).then((x) => {
        if (!box.isConnected) return;
        const v = x.versions?.[0];
        box.insertAdjacentHTML('beforeend', `${x.contract ? `<p class="mp-n"><b>Must stay in sync</b> (checked by prism): ${esc(x.contract)}</p>` : ''}${(x.rules || []).map((r) => `<p class="mp-n">Rule: ${esc(r)}</p>`).join('')}${me.admin && v ? `<p class="muted">${esc(v.note)} · ${agoHTML(v.at)} <button class="btn quiet sm" type="button" data-k="undo">Undo</button></p>` : ''}`);
        const u = $('[data-k="undo"]', box);
        if (u) u.onclick = async () => {
          try { const r = await busy(u, 'Undoing…', api(`/api/edges/${e.id}/restore`, { method: 'POST' })); if (my !== NAV) return; closePop(false); useMap(r.map); toast('Undone: the link is back as it was'); } catch (y) { toast(y.message, true); }
        };
      }, () => {});
    }, (x) => { const box = $('.mp-ev', p); if (box) box.innerHTML = `<p class="err">${esc(x.message)}</p>`; });
  };

  // Drag to link (admins). It starts from a node's handle, or from the node itself once a mouse or pen has moved a
  // few pixels (on touch that gesture scrolls the map). Points go through the SVG's screen matrix, so scaling and
  // scrolling the map box don't matter; the target is whatever node is under the pointer.
  const toSVG = (svg, x, y) => new DOMPoint(x, y).matrixTransform(svg.getScreenCTM().inverse());
  const nodeAt = (x, y) => document.elementFromPoint(x, y)?.closest?.('#map-g [data-node]') || null;
  const setEnd = (line, p) => { line.setAttribute('x2', p.x); line.setAttribute('y2', p.y); };
  const dragMove = (svg) => {
    const line = $('.g-rubber', svg), t = nodeAt(drag.cx, drag.cy);
    if (line) setEnd(line, toSVG(svg, drag.cx, drag.cy));
    $$('.gn.drop', svg).forEach((g) => g !== t && g.classList.remove('drop', 'dup'));
    if (t && t.dataset.node !== drag.from) { t.classList.add('drop'); t.classList.toggle('dup', !!linkOf(drag.from, t.dataset.node)); }
  };
  const dragKey = (e) => { if (e.key === 'Escape' && drag) { e.preventDefault(); e.stopPropagation(); dragStop($('#map-g svg', app), false); } };
  const dragScroll = () => { const svg = $('#map-g svg', app); if (drag?.on && svg) dragMove(svg); };
  const dragStart = (svg, e) => {
    closePop(false);
    drag.on = noClick = true;
    svg.setPointerCapture(e.pointerId);
    svg.classList.add('linking');
    const src = nodeEl(drag.from), r = $('.gh-dot', src).getBoundingClientRect(), a = toSVG(svg, r.left + r.width / 2, r.top + r.height / 2);
    src.classList.add('src');
    $$('.g-rubber', svg).forEach((l) => l.remove()); // the line kept for a popover that just closed
    svgLine(svg, 'g-rubber', a.x, a.y, a.x, a.y); // under the nodes, so it never crosses a name
    addEventListener('keydown', dragKey, true);
    $('#map-g', app).addEventListener('scroll', dragScroll);
  };
  const dragStop = (svg, keepLine) => {
    removeEventListener('keydown', dragKey, true);
    $('#map-g', app)?.removeEventListener('scroll', dragScroll);
    if (svg) {
      svg.classList.remove('linking');
      $$('.gn.src, .gn.drop', svg).forEach((g) => g.classList.remove('src', 'drop', 'dup'));
      if (!keepLine) $('.g-rubber', svg)?.remove();
      if (svg.hasPointerCapture?.(drag.id)) svg.releasePointerCapture(drag.id);
    }
    drag = null;
  };
  const wireDrag = (svg) => {
    svg.onpointerdown = (e) => {
      noClick = false;
      if (e.button !== 0 || drag) return;
      const h = e.target.closest('[data-handle]'), g = e.target.closest('[data-node]');
      if (!g || (!h && e.pointerType === 'touch')) return;
      drag = { from: g.dataset.node, id: e.pointerId, x: e.clientX, y: e.clientY, cx: e.clientX, cy: e.clientY, on: false };
      if (h) { e.preventDefault(); dragStart(svg, e); }
    };
    svg.onpointermove = (e) => {
      if (!drag || e.pointerId !== drag.id) return;
      drag.cx = e.clientX; drag.cy = e.clientY;
      if (!drag.on) { if (Math.hypot(e.clientX - drag.x, e.clientY - drag.y) < 6) return; dragStart(svg, e); }
      dragMove(svg);
    };
    svg.onpointerup = (e) => {
      if (!drag || e.pointerId !== drag.id) return;
      if (!drag.on) { drag = null; return; } // a plain click: selects the node as before
      const from = drag.from, t = nodeAt(e.clientX, e.clientY), to = t?.dataset.node;
      const ok = to && to !== from;
      if (ok) { const r = $('rect', t).getBoundingClientRect(); setEnd($('.g-rubber', svg), toSVG(svg, r.left + r.width / 2, r.top + r.height / 2)); }
      dragStop(svg, ok);
      if (ok) setTimeout(() => addPop(from, to, [e.clientX, e.clientY]), 0); // after the pointerup, so it isn't light-dismissed
    };
    svg.onpointercancel = (e) => { if (drag && e.pointerId === drag.id) dragStop(svg, false); };
  };

  const graphLine = (n) => {
    const g = n.graph;
    if (!g?.built_at) return `<p class="muted">${g?.error ? `Code graph: ${esc(g.error)}` : 'No code graph yet.'}${g?.on_merge === false ? ' Not kept up to date on merge.' : ''}</p>`;
    return `<dl class="dl cg-mini"><div><dt>Code graph</dt><dd>${num(g.files)} files · ${num(g.symbols)} symbols · ${num(g.ifaces)} interfaces${g.partial ? ' <span class="pill amber">partial</span>' : ''}</dd></div>
      <div><dt>Last graphed</dt><dd>${agoHTML(g.built_at)}${g.head ? ` at <span class="mono">${esc(g.head.slice(0, 7))}</span>` : ''}</dd></div>
      <div><dt>On merge</dt><dd>${g.on_merge ? 'Updated on every merge' : '<span class="muted">Not updated on merge</span>'}</dd></div></dl>`;
  };
  const edgeLi = (e) => {
    const other = e.from === sel ? e.to : e.from, dir = e.from === sel ? '→' : '←';
    const pill = e.status === 'suggested' ? '<span class="pill amber">suggested</span>' : `<span class="pill">${esc({ admin: 'linked', learned: 'learned', interface: 'code', package: 'package', suggested: 'indexing' }[e.kind] || e.kind)}</span>`;
    return `<li>${pill} ${dir} <span class="mono">${esc(other)}</span>${staleBadge(e)}${e.count ? ` <span class="muted">· ${num(e.count)} ${e.count === 1 ? 'place' : 'places'}</span>` : ''}${e.note ? `<br><span class="muted">${esc(e.note)}</span>` : ''}${edgeBtns(e)}</li>`;
  };
  const edgeBtns = (e) => {
    const bs = [];
    if (!isLink(e)) bs.push(`<button class="btn quiet sm" type="button" data-ev="${e.id}">Evidence</button>`);
    if (me.admin && e.status === 'suggested') bs.push(`<button class="btn quiet sm" type="button" data-dec="dismiss" data-id="${e.id}">Dismiss</button><button class="btn quiet sm" type="button" data-dec="accept" data-id="${e.id}">Accept</button>`);
    return bs.length ? `<br><span class="mp-a">${bs.join('')}</span>` : '';
  };
  const side = () => {
    const box = $('#map-side', app);
    if (!sel) { box.innerHTML = `<p class="muted">Select a repository to see what lives there and how it connects.</p>${sug.length ? `<h3>Suggested connections</h3><ul class="ix-list">${sug.map(sugLi).join('')}</ul>` : ''}`; wireSug(box); return; }
    const n = m.nodes.find((x) => x.repo === sel), es = m.edges.filter((e) => e.from === sel || e.to === sel);
    box.innerHTML = `<h3 class="mono">${esc(n.repo)}</h3>
      <p>${n.summary ? esc(n.summary) : `<span class="muted">${n.index?.state === 'running' ? '<span class="spin" aria-hidden="true"></span> Indexing now…' : 'Not indexed yet.'}</span>`}</p>
      ${n.stack?.length ? `<p class="rc-chips">${n.stack.map((t) => `<span class="pill">${esc(t)}</span>`).join('')}</p>` : ''}
      ${graphLine(n)}
      <p><a href="#/repos/${esc(n.repo)}">Modules, routes and the code graph →</a></p>
      <h3>Connections</h3>${es.length ? `<ul class="ix-list">${es.map(edgeLi).join('')}</ul>` : '<p class="muted">None yet.</p>'}
      ${me.admin ? linkForm() : ''}`;
    wireSug(box);
    const f = $('#map-link', box);
    if (f) f.onsubmit = async (e) => {
      e.preventDefault();
      const b = $('[type="submit"]', f), to = $('#ml-to', f).value;
      if (!(await busy(b, 'Linking…', addLink(sel, to, $('#ml-note', f).value.trim())))) return;
      ($('#ml-to', app) || $('#ml-h', app))?.focus();
    };
  };
  // the keyboard and screen-reader way to add a link: no drag needed
  const linkForm = () => {
    const opts = m.nodes.filter((x) => x.repo !== sel && !linkOf(sel, x.repo));
    return `<h3 id="ml-h" tabindex="-1">Link to another repository</h3>${opts.length ? `<form class="ml-f" id="map-link" novalidate>
      <label class="fl" for="ml-to">Repository</label><select id="ml-to">${opts.map((x) => `<option value="${esc(x.repo)}">${esc(x.repo)}</option>`).join('')}</select>
      ${noteField('', 'ml-note')}
      <button class="btn primary sm" type="submit">Add link</button></form>` : '<p class="muted">Every listed repository is already linked to this one.</p>'}`;
  };
  const sugLi = (e) => `<li><span class="pill amber">suggested</span> <span class="mono">${esc(e.from)} → ${esc(e.to)}</span> <span class="muted">${esc(EDGE_KIND[e.kind] || e.kind)}${e.count ? ` · ${num(e.count)} ${e.count === 1 ? 'place' : 'places'}` : ''}</span>${e.note ? `<br><span class="muted">${esc(e.note)}</span>` : ''}${edgeBtns(e)}</li>`;
  const wireSug = (box) => {
    $$('[data-dec]', box).forEach((b) => (b.onclick = () => decide(b, +b.dataset.id, b.dataset.dec)));
    $$('[data-ev]', box).forEach((b) => (b.onclick = () => { const r = b.getBoundingClientRect(); edgePop(+b.dataset.ev, [r.left + r.width / 2, r.bottom]); }));
  };
  const indexed = m.nodes.filter((n) => n.indexed_at).length, graphed = m.nodes.filter((n) => n.graph?.built_at).length;
  mount(head([`${num(m.nodes.length)} ${m.nodes.length === 1 ? 'repository' : 'repositories'}`, `${num(indexed)} indexed`, `${num(graphed)} graphed`, sug.length && `${num(sug.length)} suggested`].filter(Boolean)) + `<div class="map">
    <div class="map-main"><div class="map-box" id="map-g"></div>
    <p class="map-key muted">${EDGE_KINDS.map((k) => `<span><span class="k ${k}"></span>${EDGE_KIND[k]}</span>`).join('')}<span><span class="k interface sug"></span>Waiting for an admin</span></p>
    ${me.admin ? `<p class="map-hint muted">Drag from a repository's handle to another to link them.</p>` : ''}</div>
    <aside class="map-side" id="map-side" aria-label="Details"></aside></div>
    <div id="map-pop" class="map-pop" popover role="dialog"></div>`);
  wirePop(); draw(); side();
  // the map chat, in the dock: hovering or focusing one of its proposals previews it on the map
  chatDock(mapChatSpec({ admin: !!me.admin, onMap: (next) => { if (my === NAV) useMap(next); }, preview }));
  // Chrome ignores touch-action on SVG children, so a touch on a handle would pan the map and cancel the drag.
  // #map-g outlives redraws, so this is added once; touches elsewhere still scroll the map.
  if (me.admin) $('#map-g', app).addEventListener('touchstart', (e) => { if (e.target.closest?.('[data-handle]')) e.preventDefault(); }, { passive: false });
}

// The map chat, in the chat dock beside the Map: an admin explains how the repositories connect or asks; prism reads
// the code and answers, and may propose links. Each proposal is a card with its evidence, an editable note and Apply /
// Dismiss; hovering or focusing a pending card previews it on the map. Everyone sees the conversation; only admins ask.
const MC_STARTERS = ['Find how these repositories connect', 'Explain the existing links'];
const MC_VERB = { add: 'Link', edit: 'Change note on', remove: 'Remove link' };
const MC_PH = 'e.g. “web calls api for sign-up, and auth issues the JWT both check”';
function mcCard(m, p, i, admin, st) {
  const k = `${m.id}:${i}`, pending = p.status === 'pending', edit = admin && pending;
  const field = p.op === 'remove' ? (p.note ? `<p class="mc-n"><span class="muted">Note now:</span> ${esc(p.note)}</p>` : '')
    : `${p.op === 'edit' ? `<p class="mc-n"><span class="muted">Note now:</span> ${p.old ? esc(p.old) : '<span class="muted">none yet</span>'}</p>` : ''}<label class="fl" for="mc-n-${esc(k)}">What must stay in sync</label>
      <input id="mc-n-${esc(k)}" data-note maxlength="500" autocomplete="off" spellcheck="false" value="${esc(st.drafts.get(k) ?? p.note ?? '')}"${edit ? '' : ' readonly'}>`;
  return chatCard({
    k, tab: 0, label: `${MC_VERB[p.op] || p.op} ${p.from} → ${p.to}`, op: MC_VERB[p.op] || p.op, opCls: p.op,
    target: `<span class="mono">${esc(p.from)}</span> → <span class="mono">${esc(p.to)}</span>${p.learned ? ' <span class="pill">learned</span>' : ''}`,
    waiting: pending ? `Waiting for ${admin ? 'you' : 'an admin'}` : '', why: esc(p.why || ''),
    evidence: (p.evidence || []).map((e) => chatEvidence(e, true)).join(''), body: field,
    done: !pending, status: pending ? '' : chatDone(p), err: pending ? st.errs.get(k) : '', // a decided card shows its state, not an old error
    actions: edit ? [['apply', 'Apply', 'primary'], ['dismiss', 'Dismiss']] : [],
  });
}
function mcMsg(m, admin, st) {
  if (m.role === 'user') return chatMsg(m);
  // Apply all takes the new links only: a change or removal is applied card by card, after reading it
  const ps = m.proposals || [], pend = ps.filter((p) => p.status === 'pending' && p.op === 'add').length;
  // what it read, and what it left out on purpose (too large, or the disk too full) and judged by the index alone
  const read = chatRead((m.read || []).filter((r) => !r.skipped).map((r) => `<span class="mono">${esc(r.repo)}</span>`), (m.read || []).filter((r) => r.skipped));
  return prismMsg(m, read + (ps.length ? `<div class="cc-ps">${ps.map((p, i) => mcCard(m, p, i, admin, st)).join('')}${admin && pend > 1 ? `<button class="btn quiet sm cc-all" type="button" data-all="${esc(m.id)}">Add all ${pend} new links</button>` : ''}</div>` : ''));
}
function mapChatSpec({ admin, onMap, preview }) {
  const decide = (ctx, el, action) => {
    const k = el.dataset.k, [mid, i] = k.split(':'), shown = ctx.propOf(k)?.note ?? '', typed = $('[data-note]', el)?.value;
    const note = typed != null && typed !== shown ? typed : null; // only an edit is sent: the server has the proposal's note
    ctx.st.errs.delete(k);
    return busy($(`[data-a="${action}"]`, el), action === 'apply' ? 'Applying…' : 'Dismissing…', async () => {
      try {
        const r = await api(`/api/map/chat/${enc(mid)}/${action}`, { method: 'POST', body: { index: +i, ...(action === 'apply' && note != null ? { note } : {}) } });
        ctx.st.drafts.delete(k);
        if (r?.map) onMap(r.map);
      } catch (x) { ctx.st.errs.set(k, x.message); }
    }, { lock: $$('button', el) });
  };
  return {
    key: 'map', title: 'Map chat', reads: 'reads the listed repositories’ code', url: '/api/map/chat',
    intro: admin ? 'Explain how your repositories connect, or ask. prism reads the code and proposes links; nothing changes until you apply one.' : 'An admin explains here how the repositories connect, and applies the links prism proposes.',
    canSend: admin, attach: false, placeholder: MC_PH, starters: MC_STARTERS,
    readOnly: 'Only admins can ask prism here and apply the links it proposes. You can read the conversation.',
    empty: admin ? 'No conversation yet. Start with one of these, or write your own.' : 'No conversation yet.',
    sig: (m) => `${m.id}:${(m.proposals || []).map((p) => p.status).join('')}`,
    msg: (m, ctx) => mcMsg(m, admin, ctx.st),
    wire: (log, ctx) => {
      $$('.cc', log).forEach((el) => {
        const k = el.dataset.k, p = ctx.propOf(k), inp = $('[data-note]', el);
        if (inp && !inp.readOnly) inp.oninput = () => ctx.st.drafts.set(k, inp.value);
        if (p?.status === 'pending') {
          el.onmouseenter = () => preview(p);
          el.onmouseleave = () => { // back to the focused card's preview, if a pending card has focus
            const f = document.activeElement?.closest?.('.cc'), fp = f && log.contains(f) ? ctx.propOf(f.dataset.k) : null;
            preview(fp?.status === 'pending' ? fp : null);
          };
          // no onfocusin/onfocusout properties exist; wire() only runs on freshly drawn cards, so no listener stacks up
          el.addEventListener('focusin', () => preview(p));
          el.addEventListener('focusout', (e) => { if (!el.contains(e.relatedTarget)) preview(null); });
        }
        $$('[data-a]', el).forEach((b) => (b.onclick = async () => { await decide(ctx, el, b.dataset.a); ctx.reload({ focus: k, id: k.split(':')[0] }); }));
      });
      $$('[data-all]', log).forEach((b) => (b.onclick = async () => {
        const keys = $$('.cc', b.parentElement).map((el) => el.dataset.k);
        await busy(b, 'Adding links…', async () => {
          for (const k of keys) { // only new links still waiting; a card decided meanwhile (its buttons off) is skipped
            const el = $(`.cc[data-k="${CSS.escape(k)}"]`, log), a = el && $('[data-a="apply"]', el), p = ctx.propOf(k);
            if (a && !a.disabled && p?.status === 'pending' && p.op === 'add') await decide(ctx, el, 'apply');
          }
        });
        ctx.reload({ focus: keys[0], id: keys[0]?.split(':')[0] });
      }));
    },
    post: (q) => api('/api/map/chat', { method: 'POST', body: { text: q } }),
    onPaint: () => preview(null), // the card under the pointer is replaced, and no mouseleave comes
    onHide: () => preview(null),
  };
}

// keep: another repository was picked; the page shown stays, dimmed, until the new numbers are in
async function viewInsights(m, q, keep) {
  const my = NAV;
  const sel = q.get('repo') || '';
  const head = (repos = []) => pageHeader({ top: true, title: 'Insights', meta: ['What was posted and what happened to it, last 90 days'],
    actions: repos.length ? `<select id="ins-repo" aria-label="Repository"><option value="">All repositories</option>${repos.map((x) => `<option${x === sel ? ' selected' : ''}>${esc(x)}</option>`).join('')}</select>` : '' });
  if (!keep) mount(head() + skeleton('kpi', 5) + `<section class="sec">${skH('12em')}${skeleton('rows', 6, { compact: true })}</section><section class="sec">${skH('5em')}${skeleton('lines', 2)}</section>`);
  const load = Promise.all([SUM_P, api('/api/learnings')]).then(async ([a, b]) => [a, b, sel ? [await statsFor(sel)] : ((await allStats())?.by_repo || [])]);
  let sum, learn, stats;
  try { [sum, learn, stats] = await (keep ? refreshing($('#ins-body', app), busy($('#ins-repo', app), '', load), `Loading ${sel || 'all repositories'}…`) : pace(load)); } catch (e) { if (my === NAV) mount(head() + loadError('insights', e)); return; }
  if (my !== NAV) return;
  const repos = [];
  for (const k of [...sum.repos.map((x) => x.repo), ...learn.map((x) => x.repo)]) if (!repos.some((x) => sameRepo(x, k))) repos.push(k);
  repos.sort((a, b) => a.localeCompare(b));
  const pick = sel ? [sel] : stats.map((s) => s.repo);
  const { cats, total, decisions } = combine(stats);
  const single = pick.length === 1;
  // the verifier's counts summed per repository by the server (GET /api/summary)
  const rl = sel ? [repoSum(sum, sel)] : sum.repos, tot = (k) => rl.reduce((a, x) => a + (x[k] || 0), 0);
  const v = tot('verified'), u = tot('uncertain'), rf = tot('refuted'), vt = v + u + rf;
  const verifier = vt ? `<section class="sec"><div class="sec-h"><h2>Verifier</h2></div><p>${num(v)} verified, ${num(u)} needed your call, ${num(rf)} refuted before you saw them, across ${num(tot('with_findings'))} reviews</p>
      <div class="stack" aria-hidden="true"><i class="s1" style="width:${v / vt * 100}%"></i><i class="s2" style="width:${u / vt * 100}%"></i><i class="s3" style="width:${rf / vt * 100}%"></i></div>
      <p class="legend"><span><i class="s1"></i>Verified ${num(v)}</span><span><i class="s2"></i>Needs your call ${num(u)}</span><span><i class="s3"></i>Refuted ${num(rf)}</span></p></section>` : '';
  const finish = () => {
    const s = $('#ins-repo', app);
    if (s) s.onchange = () => { setQuery('/insights', [['repo', s.value]]); NAV++; STATS.clear(); viewInsights(null, new URLSearchParams(s.value ? { repo: s.value } : {}), true).then(() => $('#ins-repo', app)?.focus()); };
  };
  if (!decisions) { mount(head(repos) + `<div id="ins-body">${emptyState({ icon: 'chart', title: 'No decisions yet', text: 'Insights appear once prism has posted a review and people have reacted to its comments.', action: { label: 'Go to Waiting to post', href: '#/reviews?status=triage' } })}${verifier}</div>`); return finish(); }
  const demoted = single ? '' : stats.map((s, i) => [pick[i], (s?.categories || []).filter((c) => c.demote)]).filter(([, cs]) => cs.length)
    .map(([k, cs]) => cs.map((c) => `<li>${esc(CAT[c.category] || cap(c.category))} in ${esc(k)}: ${esc(c.demote)}</li>`).join('')).join('');
  mount(head(repos) + '<div id="ins-body">' + kpiStrip([
    { label: 'Decisions', value: decisions },
    { label: 'Posted', value: pct(total.posted / total.surfaced), sub: `${num(total.posted)} of ${num(total.surfaced)}` },
    { label: 'Edited before posting', value: total.posted ? pct(total.edited / total.posted) : '—', sub: `${num(total.edited)} edited` },
    { label: 'Dismissed', value: pct(total.dismissed / total.surfaced), sub: `${num(total.dismissed)} dismissed` },
    { label: 'Fixed after posting', value: total.posted ? pct(total.addressed / total.posted) : '—', sub: `${num(total.addressed)} fixed · ${num(total.disputed)} disputed · ${num(total.ignored)} ignored` },
  ]) + `<section class="sec"><div class="sec-h"><h2>Acceptance by category</h2></div>${catTable(cats, single)}${demoted ? `<div class="note-b"><p>No longer preselected:</p><ul>${demoted}</ul></div>` : ''}</section>
    ${verifier}
    ${single ? '' : `<section class="sec"><div class="sec-h"><h2>By repository</h2></div><table class="tbl ct"><thead><tr><th>Repository</th><th class="r">Decisions</th><th class="r">Posted</th><th class="r hide-sm">Dismissed</th><th class="pr-rate">Post rate</th></tr></thead><tbody>${pick.map((k, i) => [k, stats[i]]).filter(([, s]) => s?.decisions).map(([k, s]) => `<tr data-href="#/repos/${esc(k)}"><td><a class="repo-n" href="#/repos/${esc(k)}">${ownerAvatar(k)}<span class="mono">${esc(k)}</span></a></td><td class="r mono">${s.decisions}</td><td class="r mono">${s.total.posted}</td><td class="r mono hide-sm">${s.total.dismissed}</td><td class="pr-rate">${rateCell(s.total.post_rate)}</td></tr>`).join('')}</tbody></table></section>`}</div>`);
  rowsClickable(app);
  finish();
}

function viewNotFound() {
  mount(pageHeader({ top: true, title: 'Not found' }) + emptyState({ icon: 'search', title: 'Page not found', text: 'This address does not match any page in prism.', action: { label: 'Go to overview', href: '#/' } }));
}

// ----- first-run setup: one focused place for an admin to connect the database, create the admin account, choose who
// signs in, choose the model and check GitHub, and pick the repositories. The Google, Claude-token and GitHub App forms are the
// Settings ones (adminSettings), so there is one implementation of each. The database (when prism started without
// one) and the account come first and can't be skipped. The checks show their own in-progress state (suBusy, suRow
// 'busy'), local to this view. -----
const SETUP_STEPS = { // name in the progress, heading, why
  db: ['Database', 'Connect a database', 'prism keeps reviews, learnings, settings and sign-ins in Postgres 13 or newer, and creates its own tables.'],
  account: ['Account', 'Create your admin account', 'You become prism’s first admin: you can add teammates and change every setting.'],
  signin: ['Sign-in', 'Choose who signs in', 'The link prism printed in the terminal always works on this machine. Add Google when teammates should sign in too.'],
  model: ['Model', 'Choose the model', 'prism is the review harness; the model is yours to choose. Reviews run on Claude Code, the Anthropic API, OpenAI (or a compatible endpoint), Ollama, or any of 100+ providers through a LiteLLM proxy.'],
  github: ['GitHub', 'Connect GitHub', 'prism reads pull requests and posts its reviews as its own GitHub App: create it in a few clicks, install it on your repositories, done.'],
  repos: ['Repositories', 'Choose repositories', 'prism reviews new pull requests in these by itself. Any other pull request can still be reviewed from its link.'],
  done: ['Done', 'prism is ready', 'Here is what is set up. Everything can be changed later in Settings.'],
};
const SETUP_BLURB = { db: 'where prism keeps everything', account: 'you become the admin', signin: 'just you, or your team with Google', model: 'the model reviews run on', github: 'the account prism posts as', repos: 'what prism reviews by itself' };
const SETUP_OPTIONAL = new Set(['signin', 'repos']);
let SETUP_DB_FIRST = null; // prism started without a database: that step comes first (kept for this tab)
let settingsHook = null; // the setup hears when a Settings form it shows saved (adminSettings calls it)
const suSpin = '<span class="su-spin" aria-hidden="true"></span>';
const SU_IC = {
  ok: ic('<path d="M4 8.4 6.6 11 12 5.4"/>'),
  err: ic('<path d="M5.2 5.2l5.6 5.6M10.8 5.2l-5.6 5.6"/>'),
  warn: ic('<path d="M8 4.6v4.2M8 11.3v.1"/>'),
  info: ic('<path d="M8 7.4v4M8 4.8v.1"/>'),
  todo: '',
};
// one result line: ok | err | warn | info | todo | busy, a title, what it means, and anything to do about it
const suRow = (kind, title, sub = '', extra = '', icon = '') => `<div class="su-row" data-kind="${kind}"><span class="su-ri">${icon || (kind === 'busy' ? suSpin : SU_IC[kind])}</span><div class="su-rt"><b>${title}</b>${sub ? `<p>${sub}</p>` : ''}${extra}</div></div>`;
// a button busy with a check: a spinner and an "…ing" label until the returned function puts it back
// (busy underneath: the width is kept, it stays focusable, a quick answer doesn't flash; label() changes what it says)
const suBusy = (b, label) => {
  let end;
  const ctl = {};
  b.classList.add('su-busy');
  busy(b, label, new Promise((r) => (end = r)), { ctl }).catch(() => {});
  return Object.assign(() => { b.classList.remove('su-busy'); end(); }, { label: (t) => ctl.label?.(t) });
};
// a check that answers at once still shows its progress for a moment, so the result doesn't flash
const suSlow = async (p, ms = 450) => { const t = new Promise((r) => setTimeout(r, ms)); try { return await p; } finally { await t; } };
const suCmd = (cmd) => `<div class="su-cmd"><code>${esc(cmd)}</code><button class="btn quiet sm" type="button" data-su-copy="${esc(cmd)}" aria-label="Copy the command">${ICON.copy}<span>Copy</span></button></div>`;
const suOpt = (name, value, title, text, checked) => `<label class="su-opt"><input type="radio" name="${name}" value="${value}"${checked ? ' checked' : ''}><span class="su-ob"><b>${title}</b><span>${text}</span></span></label>`;
const sentence = (s) => { s = cap(String(s || '').trim()); return /[.?!]$/.test(s) ? s : `${s}.`; };
// callHow: how people call prism on GitHub, the App's mention ("" before the App exists)
const callHow = (me) => me.call_word || '@<your GitHub App>';

async function viewSetup(m, q) {
  const my = NAV;
  let me = await ME_P;
  if (my !== NAV) return;
  if (!me.admin) return mount(pageHeader({ top: true, title: 'Setup' }) + emptyState({ icon: 'gear', title: 'Only an admin can run setup', text: 'Setup changes how prism signs people in, reviews and posts. Ask an admin to run it.', action: { label: 'Go to overview', href: '#/' } }));
  if (me.needs_database) sessionStorage.setItem('prism:setup:dbfirst', '1'); // kept over a reload, so the steps keep their order
  if (SETUP_DB_FIRST === null) SETUP_DB_FIRST = !!me.needs_database || sessionStorage.getItem('prism:setup:dbfirst') === '1';
  const KEYS = [...(SETUP_DB_FIRST ? ['db', 'account'] : ['account', 'db']), 'signin', 'model', 'github', 'repos', 'done'];
  const N = KEYS.length - 1; // the steps; Done is the finish
  const idx = (k) => KEYS.indexOf(k);
  // the step that must be done before any other: the database, then the account
  const locked = () => (me.needs_database ? idx('db') : me.needs_account && me.via_token ? idx('account') : -1);
  const first = !me.setup_done;
  let at = locked() >= 0 ? locked() : Math.max(0, idx(q?.get('step')));
  let far = Math.max(at, +sessionStorage.getItem('prism:setup:far') || 0); // the furthest step reached: the progress marks the ones before it
  const root = document.documentElement;
  let stopLogo = () => {};
  root.classList.add('su-focus');
  const onKey = (e) => {
    if (e.key !== 'Enter' || e.isComposing || e.metaKey || e.ctrlKey || e.altKey || e.shiftKey || $('dialog[open]')) return;
    const t = e.target;
    if (t.matches?.('.su-form input')) { e.preventDefault(); t.form.requestSubmit(); return; } // the step's own form: its action
    if (t.closest?.('input, textarea, select, button, a, summary, label, [contenteditable]')) return; // their own Enter
    if (!t.closest?.('#app') && t !== document.body) return;
    e.preventDefault();
    ($('#su-welcome', app)?.hidden === false ? $('#su-go', app) : $('#su-next', app))?.click();
  };
  addEventListener('keydown', onKey);
  let onCopy = null;
  cleanup = () => { root.classList.remove('su-focus'); stopLogo(); removeEventListener('keydown', onKey); app.removeEventListener('click', onCopy); settingsHook = null; };

  const stepLi = (k, i) => `<li><button type="button" data-step="${i}"><span class="su-dot"><span class="su-n">${i + 1}</span>${ICON.check}</span><span class="su-lbl">${SETUP_STEPS[k][0]}</span><span class="sr" data-st></span></button></li>`;
  mount(`<h1 class="sr" tabindex="-1">Set up prism</h1><div class="su">
    <header class="su-top"><span class="su-brand">${ICON.mark}<b>prism</b></span><button class="btn quiet sm" type="button" id="su-skip">${first ? 'Skip setup' : 'Back to Settings'}</button></header>
    <p class="sr" id="su-say" role="status" aria-live="polite"></p>
    <div class="su-col">
      <section class="su-card su-wel" id="su-welcome" aria-labelledby="su-wh" hidden>
        <div class="su-art" aria-hidden="true"></div>
        <div class="su-wb">
          <h2 id="su-wh" tabindex="-1">Welcome to prism</h2>
          <p class="su-lead">prism reviews your team’s pull requests on your own machine, with the model you choose, and learns from what your team merges.</p>
          <p class="su-plan">Setup takes about 3 minutes. The first two steps are required; the rest can wait.</p>
          <ol class="su-wl">${KEYS.slice(0, N).map((k, i) => `<li><span class="su-wn">${i + 1}</span><span><b>${SETUP_STEPS[k][0]}</b><span>${SETUP_BLURB[k]}</span></span></li>`).join('')}</ol>
        </div>
        <footer class="su-foot"><span class="su-sp"></span><button class="btn primary" type="button" id="su-go">Get started</button></footer>
      </section>
      <div id="su-flow" hidden>
        <nav class="su-prog" aria-label="Setup progress">
          <p class="su-count"><span id="su-count"></span><b id="su-cname"></b></p>
          <div class="su-track" aria-hidden="true"><i id="su-fill"></i></div>
          <ol>${KEYS.slice(0, N).map(stepLi).join('')}</ol>
        </nav>
        <section class="su-card" id="su-card">
          ${KEYS.map((k) => `<section class="su-p" data-p="${k}" aria-labelledby="su-h-${k}" hidden>${k === 'done' ? '<div class="su-fin" aria-hidden="true"><svg viewBox="0 0 48 48" width="48" height="48"><circle cx="24" cy="24" r="22"/><path d="M15 24.5l6 6 12-13"/></svg></div>' : ''}<h2 id="su-h-${k}" tabindex="-1">${SETUP_STEPS[k][1]}</h2><p class="su-why">${SETUP_STEPS[k][2]}</p><div class="su-c" id="su-${k}"></div></section>`).join('')}
          <footer class="su-foot"><button class="btn quiet" type="button" id="su-back">Back</button><span class="su-sp"></span><span class="su-optl" id="su-optl">Optional · can be done later in Settings</span><button class="btn quiet" type="button" id="su-home" hidden>Go to overview</button><button class="btn primary" type="button" id="su-next">Continue</button></footer>
        </section>
      </div>
    </div></div>`);
  const say = (t) => { const el = $('#su-say', app); el.textContent = ''; setTimeout(() => { el.textContent = t; }, 50); };
  onCopy = (e) => { const b = e.target.closest('[data-su-copy]'); if (b) copyText(b.dataset.suCopy, 'Copied'); };
  app.addEventListener('click', onCopy);
  const later = 'Available once the database is connected.';
  // reload who is signed in, the gate and the account button
  const refreshMe = async () => { ME_P = loadMe(); me = await ME_P; applyGate(me); paintAcct(me); paintHealth(me); setCrumbs(ROUTES.find((r) => r.re.test('/setup')).crumbs()); };
  // what the footer's main button does on a step that has something to do first (connect, create, add)
  const ACTIONS = {};

  // ---- Database ----
  const pw = Array.from(crypto.getRandomValues(new Uint8Array(14)), (b) => 'abcdefghjkmnpqrstuvwxyz23456789'[b % 31]).join('');
  const dockerCmd = `docker run -d --name prism-db -p 127.0.0.1:5432:5432 -e POSTGRES_USER=prism -e POSTGRES_PASSWORD=${pw} -e POSTGRES_DB=prism -v prism-db:/var/lib/postgresql/data postgres:17`;
  const dockerURL = `postgres://prism:${pw}@127.0.0.1:5432/prism?sslmode=disable`;
  let dbInfo = null;
  const dbOK = (v) => suRow('ok', `Connected to Postgres${v.version ? ` ${esc(v.version)}` : ''}`, `<span class="mono">${esc(String(v.where || '').replace(/^postgres /, ''))}</span> · ${v.from_env ? 'set on the server with <code>PRISM_DATABASE_URL</code>' : v.saved === false ? 'prism couldn’t save the address: start it with <code>-db</code> next time' : 'prism reconnects by itself next time'}`);
  const paintDB = () => {
    const box = $('#su-db', app);
    if (!me.needs_database) {
      box.innerHTML = `<div class="su-checks" role="status" aria-live="polite" id="su-db-live">${dbInfo ? dbOK(dbInfo) : suRow('busy', 'Checking the database…')}</div>
        <p class="hint">To move prism to another database, restart it with <code>-db</code> and the new address.</p>`;
      if (!dbInfo) api('/api/database').then((v) => { dbInfo = v; if (my === NAV) paintDB(); }).catch((x) => { $('#su-db-live', app).innerHTML = suRow('err', 'Couldn’t read the database details', esc(sentence(x.message))); });
      return;
    }
    box.innerHTML = `<form class="su-form" id="f-db" novalidate>
        <label class="fl" for="su-dburl">Database address</label>
        <div class="su-in"><input id="su-dburl" class="mono" type="password" autocomplete="off" spellcheck="false" placeholder="postgres://user:password@host:5432/prism" aria-describedby="su-db-hint"><button class="su-eye" type="button" id="su-dbshow" aria-pressed="false">Show</button></div>
        <p class="hint" id="su-db-hint">Use an empty database and a user that can create tables in it. prism remembers the address in <code>database.json</code>, readable only by you, and never shows it again.</p>
      </form>
      <div class="su-live" role="status" aria-live="polite" id="su-db-live"></div>
      <details class="su-help"><summary>No database yet? Start one on this machine with Docker</summary>
        <div class="su-help-b"><p>This runs Postgres 17, reachable only from this machine, with a password made for you:</p>${suCmd(dockerCmd)}
        <p>Once it’s running, connect to it:</p><div class="su-cmd"><code>${esc(dockerURL)}</code><button class="btn quiet sm" type="button" id="su-dbuse">Use this address</button></div>
        <p class="hint">Starting prism from a terminal? <code>prism -db 'postgres://…'</code> works too.</p></div></details>`;
    const inp = $('#su-dburl', box);
    $('#su-dbshow', box).onclick = (e) => { const on = inp.type === 'password'; inp.type = on ? 'text' : 'password'; e.currentTarget.textContent = on ? 'Hide' : 'Show'; e.currentTarget.setAttribute('aria-pressed', String(on)); };
    $('#su-dbuse', box).onclick = () => { inp.value = dockerURL; inp.focus(); };
    $('#f-db', box).onsubmit = (e) => { e.preventDefault(); connectDB(); };
    inp.oninput = () => inp.removeAttribute('aria-invalid');
  };
  const connectDB = async () => {
    const inp = $('#su-dburl', app), v = inp.value.trim(), live = $('#su-db-live', app);
    if (!/^postgres(ql)?:\/\/./i.test(v)) {
      live.innerHTML = suRow('err', v ? 'That isn’t a Postgres address' : 'Enter the database address', 'It starts with postgres:// or postgresql://, like postgres://user:password@host:5432/prism');
      inp.setAttribute('aria-invalid', 'true'); inp.focus(); return;
    }
    let host = '';
    try { host = new URL(v.replace(/^postgres(ql)?:/i, 'http:')).host; } catch {}
    live.innerHTML = suRow('busy', `Connecting to ${esc(host || 'the database')}…`, 'Signing in and creating prism’s tables');
    const done = suBusy($('#su-next', app), 'Connecting…');
    inp.disabled = true;
    try {
      const r = await suSlow(api('/api/setup/database', { method: 'POST', body: { url: v } }));
      inp.value = '';
      dbInfo = { where: r.storage, version: r.version, saved: r.saved };
      await refreshMe();
      if (my !== NAV) return;
      done(); paintDB(); paintAccount(); loadAdmin(); paintProg(); paintFoot();
      say(`Connected to Postgres ${r.version || ''}`);
      $('#su-next', app).focus();
    } catch (x) {
      done(); inp.disabled = false;
      live.innerHTML = suRow('err', 'Couldn’t connect', esc(sentence(x.message)));
      inp.setAttribute('aria-invalid', 'true'); inp.focus();
    }
  };
  ACTIONS.db = () => (me.needs_database ? { label: 'Connect', run: connectDB } : null);

  // ---- Account ----
  const paintAccount = () => {
    const box = $('#su-account', app);
    if (me.needs_database) { box.innerHTML = suRow('info', 'Connect the database first', 'Your account is kept there.'); return; }
    if (!(me.needs_account && me.via_token)) {
      const u = me.user;
      box.innerHTML = `<div class="su-checks" id="su-acc-live">${u ? suRow('ok', esc(u.name || u.email), `${u.name ? `${esc(u.email)} · ` : ''}${me.admin ? 'Admin' : 'Member'}`) : suRow('ok', 'An admin account exists')}</div>
        ${me.via_token ? '<p class="hint">You’re signed in with the link prism printed in the terminal. Once Google sign-in is on, this email can also sign in with Google from any browser.</p>' : ''}
        <details class="su-help" id="su-team"><summary>Add teammates now</summary><div class="su-help-b">${admBox('accounts', [['form', 1], ['rows', 3, { compact: true }]])}</div></details>`;
      $('#su-team', box).ontoggle = (e) => { if (e.target.open && !e.target.dataset.loaded) { e.target.dataset.loaded = '1'; adminAccounts(); } };
      return;
    }
    box.innerHTML = `<form class="su-form" id="f-you" novalidate>
        <div class="su-2"><div><label class="fl" for="su-name">Your name <span class="muted">(optional)</span></label><input id="su-name" autocomplete="name" maxlength="80" placeholder="Ana Lopez"></div>
        <div><label class="fl" for="su-email">Work email</label><input id="su-email" type="email" autocomplete="email" required placeholder="you@example.com" aria-describedby="su-acc-hint"></div></div>
        <p class="hint" id="su-acc-hint">This email becomes prism’s first admin. For now you’re signed in with the link from the terminal; once Google sign-in is on, this email signs in with Google from any browser.</p>
      </form><div class="su-live" role="status" aria-live="polite" id="su-acc-live"></div>`;
    $('#f-you', box).onsubmit = (e) => { e.preventDefault(); createAccount(); };
  };
  const createAccount = async () => {
    const em = $('#su-email', app), email = em.value.trim(), name = $('#su-name', app).value.trim(), live = $('#su-acc-live', app);
    if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email)) { live.innerHTML = suRow('err', 'Enter your work email', 'Like you@example.com'); em.setAttribute('aria-invalid', 'true'); em.focus(); return; }
    em.removeAttribute('aria-invalid');
    live.innerHTML = '';
    const done = suBusy($('#su-next', app), 'Creating…');
    try {
      await suSlow(api('/api/setup/account', { method: 'POST', body: { name, email } }), 300);
      await refreshMe();
      if (my !== NAV) return;
      done();
      if (me.setup_done) { toast('Account created: you are prism’s admin'); location.hash = '#/'; return; } // an older install: setup was done before accounts
      paintAccount(); loadAdmin(); paintProg(); paintFoot();
      say(`Account created. ${email} is prism’s admin.`);
      $('#su-next', app).focus();
    } catch (x) { done(); live.innerHTML = suRow('err', 'Couldn’t create the account', esc(sentence(x.message))); }
  };
  ACTIONS.account = () => (!me.needs_database && me.needs_account && me.via_token ? { label: 'Create account', run: createAccount } : null);

  // ---- Sign-in: just this machine, or the team with Google (the Settings form) ----
  let google = null; // Google sign-in is on, once the settings are read
  $('#su-signin', app).innerHTML = `<div class="su-opts" role="radiogroup" aria-label="Who signs in">
      ${suOpt('su-who', 'local', 'Just me, on this machine', 'Open prism with the link from the terminal. Nothing to set up.', true)}
      ${suOpt('su-who', 'google', 'My team, with Google', 'Teammates sign in with their Google work accounts. You create a Google OAuth client; it takes about 5 minutes.')}
    </div>
    <div id="su-who-l"></div>
    <div id="su-who-g" hidden>${me.user ? `<p class="hint su-gfor">Once it’s on, <b>${esc(me.user.email)}</b> signs in with Google as an admin.</p>` : ''}${me.needs_database ? `<div id="adm-signin" class="muted">${later}</div>` : admBox('signin', 'form', 3)}</div>`;
  const paintWho = () => {
    const v = $('input[name="su-who"]:checked', app)?.value || 'local';
    $('#su-who-g', app).hidden = v !== 'google';
    const l = $('#su-who-l', app);
    l.hidden = v !== 'local';
    l.innerHTML = v === 'local' && google ? suRow('warn', 'Google sign-in is on', 'Teammates can sign in with Google. Turn it off to keep prism to this machine.', '<button class="btn sm" type="button" id="su-goff">Turn off Google sign-in</button>') : '';
    const off = $('#su-goff', l);
    if (off) off.onclick = () => $('#s-off', app)?.click();
  };
  $$('input[name="su-who"]', app).forEach((r) => (r.onchange = paintWho));
  paintWho();

  // ---- Model: the provider select, that provider’s fields, and a live check ----
  // M.pick: a provider picked and not saved yet; M.v: the settings as last read; M.c: the last check
  const M = { v: null, pick: null, c: null, seq: 0, done: null, dirty: false, saving: false };
  const mAct = () => M.v?.provider?.name || me.provider || 'claudecode';
  const mPick = () => M.pick || mAct();
  $('#su-model', app).innerHTML = `<div class="su-prov" id="su-ddw"></div>
    <div id="su-pf"></div>
    <div class="su-checks" id="su-mc" role="status" aria-live="polite"></div>
    <div class="su-act"><button class="btn sm" type="button" id="su-mc-re">${ICON.refresh}<span>Check again</span></button></div>
    <details class="su-help" id="su-cl-more"><summary>Review with another Claude account, using a token</summary><div class="su-help-b">${me.needs_database ? `<div id="adm-claude" class="muted">${later}</div>` : admBox('claude', 'form', 1)}</div></details>`;
  const paintPF = () => {
    const p = mPick(), v = M.v, P = v?.provider || {}, box = $('#su-pf', app), same = p === mAct();
    $('#su-cl-more', app).hidden = p !== 'claudecode';
    if (p === 'claudecode') { box.innerHTML = ''; return; }
    if (me.needs_database) { box.innerHTML = `<div class="su-checks">${suRow('info', 'Connect the database first', `prism keeps the ${esc(provName(p))} settings there.`)}</div>`; return; }
    const k = P[p] || {};
    const keyF = KEY_ENV[p] ? `<label class="fl" for="su-mk">${esc(provName(p))} key</label>
      <div class="su-in"><input id="su-mk" type="password" autocomplete="new-password" spellcheck="false" placeholder="${k.key_set ? (k.key_source === 'env' ? `Using ${KEY_ENV[p]} from the environment` : 'Saved. Paste a new key to replace it') : 'Paste the key'}"><button class="su-eye" type="button" data-eye aria-pressed="false">Show</button></div>
      <p class="hint">${KEY_HINT[p] || ''} prism keeps it in its database, sends it only to the provider and never shows it again.</p>` : '';
    const url = p === 'openai' ? `<div class="su-2"><div><label class="fl" for="su-mu">Base URL <span class="muted">(optional)</span></label><input id="su-mu" class="mono" spellcheck="false" autocomplete="off" value="${esc(P.openai?.base_url || '')}" placeholder="${esc(P.openai?.base_url_env || 'https://api.openai.com/v1')}"></div>
      <div><label class="fl" for="su-mo">Organization <span class="muted">(optional)</span></label><input id="su-mo" class="mono" spellcheck="false" autocomplete="off" value="${esc(P.openai?.org || '')}" placeholder="org-…"></div></div>
      <p class="hint">A base URL points prism at Azure OpenAI, OpenRouter, vLLM, LM Studio or another OpenAI-compatible endpoint.</p>` : '';
    const lurl = p === 'litellm' ? `<label class="fl" for="su-ml">Proxy URL</label><input id="su-ml" class="mono" spellcheck="false" autocomplete="off" value="${esc(P.litellm?.base_url || '')}" placeholder="${esc(P.litellm?.effective_base_url || 'http://localhost:4000')}">
      <p class="hint">Where your LiteLLM proxy listens. Models are the <span class="mono">model_name</span> entries of its config, and must support function calling.</p>` : '';
    const host = p === 'ollama' ? `<label class="fl" for="su-mh">Ollama host</label><input id="su-mh" class="mono" spellcheck="false" autocomplete="off" value="${esc(P.ollama?.host || '')}" placeholder="${esc(P.ollama?.effective_host || 'http://127.0.0.1:11434')}">
      <p class="hint">This machine by default, or a GPU box on your network.</p>` : '';
    const defs = v ? modelDefs(v, p) : {}, mainV = same ? v?.models?.main || '' : '';
    const mdl = (r, label) => `<div><label class="fl" for="su-m${r}">${label}</label>${mcHTML(`su-m${r}`, label, same ? v?.models?.[r] || '' : '', modelPH(p, r === 'fast' ? mainV || defs.fast : defs.main))}</div>`;
    box.innerHTML = `<form class="su-form" id="f-model" novalidate>${keyF}${url}${lurl}${host}
      <div class="su-2">${mdl('main', 'Main model')}${mdl('fast', 'Fast model')}</div>
      <p class="hint">The main model reviews, chats and indexes; the fast one verifies low-risk findings and writes summaries.${p === 'ollama' || p === 'litellm' ? ' Pick models that can call tools: the reviewer reads the code with them.' : ''}</p></form>`;
    $$('input', box).forEach((i) => (i.oninput = () => { M.dirty = true; paintFoot(); }));
    const mv = () => $('#su-mmain', box).value.trim();
    mcWire($('#su-mmain', box), () => mcSrc(M.v, p, M.c, defs.main));
    mcWire($('#su-mfast', box), () => mcSrc(M.v, p, M.c, mv() || defs.fast));
    $('#su-mmain', box).addEventListener('input', () => { $('#su-mfast', box).placeholder = modelPH(p, mv() || defs.fast); });
    // the models are looked for at the endpoint as it is typed, 600ms after the typing stops
    for (const id of ['#su-mu', '#su-mh', '#su-ml']) $(id, box)?.addEventListener('input', () => { clearTimeout(M.t); M.t = setTimeout(checkM, 600); });
    const eye = $('[data-eye]', box);
    if (eye) eye.onclick = (e) => { const inp = $('#su-mk', box), on = inp.type === 'password'; inp.type = on ? 'text' : 'password'; e.currentTarget.textContent = on ? 'Hide' : 'Show'; e.currentTarget.setAttribute('aria-pressed', String(on)); };
    $('#f-model', box).onsubmit = (e) => { e.preventDefault(); saveModel(); };
  };
  // the check of the picked provider, with its endpoint as typed: a newer one makes an older answer moot (seq)
  const checkM = async () => {
    if (me.needs_database) return;
    const seq = ++M.seq, p = mPick(), box = $('#su-mc', app), tv = (id) => $(id, app)?.value.trim() || '';
    if (!M.done) M.done = suBusy($('#su-mc-re', app), 'Checking…');
    box.innerHTML = suRow('busy', p === 'claudecode' ? 'Looking for Claude Code on this machine…' : p === 'ollama' ? 'Asking the Ollama host for its models…' : p === 'litellm' ? 'Asking the LiteLLM proxy for its models…' : `Asking ${esc(provName(p))} for the models it offers…`);
    const c = await suSlow(checkProvider(p, p === 'claudecode' ? null : { openai_base_url: tv('#su-mu'), ollama_host: tv('#su-mh'), litellm_base_url: tv('#su-ml') }));
    if (my !== NAV || seq !== M.seq) return;
    M.done();
    M.done = null;
    if (mPick() !== p) return; // another provider was picked meanwhile
    M.c = c;
    box.innerHTML = modelRows(c);
    $$('#su-pf .mc-i', app).forEach((i) => i._mc?.());
    if (p === 'claudecode' && c.claude?.logged_in === false) $('#su-cl-more', app).open = true;
    paintFoot();
  };
  // saves the picked provider: its key first (so the switch finds it), then the provider, its endpoint and models
  const saveModel = async () => {
    const p = mPick(), P = M.v?.provider || {}, live = $('#su-mc', app), val = (id, keep = '') => { const el = $(id, app); return el ? el.value.trim() : keep || ''; };
    const key = val('#su-mk');
    if (KEY_ENV[p] && !KEY_OPTIONAL[p] && !key && !P[p]?.key_set) { live.innerHTML = suRow('err', `Paste the ${esc(provName(p))} key`, 'prism needs it to call the API.'); $('#su-mk', app)?.focus(); return; }
    const done = suBusy($('#su-next', app), 'Saving…');
    M.saving = true;
    try {
      if (key) await api('/api/settings/provider-key', { method: 'PUT', body: { provider: p, key } });
      const body = { provider: { name: p, openai_base_url: val('#su-mu', P.openai?.base_url), openai_org: val('#su-mo', P.openai?.org), ollama_host: val('#su-mh', P.ollama?.host), litellm_base_url: val('#su-ml', P.litellm?.base_url), verifier_provider: P.verifier?.provider || '', verifier_model: P.verifier?.model || '' } };
      const m = { main: val('#su-mmain'), fast: val('#su-mfast') };
      if ($('#su-mmain', app) && (p === mAct() || m.main || m.fast)) body.models = m;
      const nv = await api('/api/settings', { method: 'PUT', body });
      adminSettings(nv); // the forms shown here, and settingsHook keeps nv
      M.saving = false; M.dirty = false; M.pick = null;
      await refreshMe();
      if (my !== NAV) return;
      done();
      paintDD();
      paintPF();
      say(`Reviews run on ${provName(p)}`);
      await checkM();
    } catch (x) { M.saving = false; done(); live.innerHTML = suRow('err', 'Couldn’t save', esc(sentence(x.message))); }
  };
  // the provider select: drawn again when the saved provider changes (its dot marks the one in use)
  const paintDD = () => {
    const w = $('#su-ddw', app);
    if (!w || $('.dd-l', w)?.matches(':popover-open')) return;
    const had = w.contains(document.activeElement);
    w.innerHTML = ddHTML('su-dd', 'Model provider', provOpts(provChoices(M.v), mAct()), mPick());
    ddWire($('#su-dd', w), (p) => { M.pick = p === mAct() ? null : p; M.dirty = false; M.c = null; $('#su-mc', app).innerHTML = ''; paintPF(); paintFoot(); checkM(); });
    if (had) $('#su-dd-b', w).focus();
  };
  paintDD();
  $('#su-mc-re', app).onclick = checkM;
  paintPF();
  ACTIONS.model = () => {
    if (me.needs_database) return null;
    if (mPick() !== mAct()) return { label: `Use ${provName(mPick())}`, run: saveModel };
    if (M.dirty) return { label: 'Save and check', run: saveModel };
    return M.c && !modelReady(M.c) ? { label: 'Continue anyway', run: () => show(at + 1) } : null;
  };

  // ---- GitHub: prism's own GitHub App (the steps from Settings → GitHub): create it, install it, done ----
  let ghBusy = false;
  $('#su-github', app).innerHTML = `<div class="su-checks" id="su-gh" role="status" aria-live="polite"></div>
    <div class="su-act"><button class="btn sm" type="button" id="su-gh-re">${ICON.refresh}<span>Check again</span></button></div>
    <div class="su-checks su-quiet">${suRow('info', 'prism never needs admin rights', 'Not on your repositories, not on your organization. The app’s own webhook covers every repository it is installed on; without a public URL, prism checks GitHub every 15 minutes.')}</div>
    <div class="su-help-b" id="su-gh-form">${me.needs_database ? `<div id="adm-github" class="muted">${later}</div>` : admBox('github', 'form', 1)}</div>`;
  const ghRows = () => {
    if (!me.github_ok) return suRow('err', me.github_source ? 'The GitHub App isn’t ready yet' : 'GitHub not connected', me.github_error && me.github_source ? esc(sentence(me.github_error)) : '', '<p>Create prism’s GitHub App and install it on your repositories, below. prism uses only its own app, never this machine’s GitHub login or a token.</p>');
    return suRow('ok', `${esc(me.name || me.login)}${me.name ? ` <span class="muted">@${esc(me.login)}</span>` : ''}`, 'prism’s own GitHub App', '', `${avatar(me.avatar_url, 30)}<span class="su-badge">${SU_IC.ok}</span>`)
      + suRow('ok', `People call prism with ${esc(callHow(me))}`, `In a pull request comment, like <code>${esc(callHow(me))} review</code> or <code>${esc(callHow(me))} where is this used?</code>`);
  };
  const checkGH = async () => {
    if (me.needs_database || ghBusy) return;
    ghBusy = true;
    const box = $('#su-gh', app), done = suBusy($('#su-gh-re', app), 'Checking…');
    box.innerHTML = suRow('busy', 'Asking GitHub who prism is…');
    await suSlow(refreshMe());
    ghBusy = false;
    if (my !== NAV) return;
    done();
    box.innerHTML = ghRows();
    paintFoot();
  };
  $('#su-gh-re', app).onclick = checkGH;
  // the step waits for an installed app GitHub accepts: without one prism can't read a pull request
  ACTIONS.github = () => (me.needs_database || me.github_ok ? null : { label: 'Connect GitHub to continue', disabled: true, run: () => $('#gh-app-pane button', app)?.focus() });

  // ---- Repositories: a searchable checklist of what prism's GitHub identity can read ----
  const R = { list: null, more: false, added: new Set(), pick: new Set(JSON.parse(sessionStorage.getItem('prism:setup:pick') || '[]')), q: '', busy: false };
  const keepPick = () => sessionStorage.setItem('prism:setup:pick', JSON.stringify([...R.pick]));
  $('#su-repos', app).innerHTML = `<div class="su-pick">
      <div class="su-pick-h"><span class="su-sicon">${ICON.search}</span><input type="search" id="su-rq" spellcheck="false" autocomplete="off" placeholder="Search, or type owner/name" aria-label="Search repositories" aria-controls="su-rl"><span class="su-rn muted" id="su-rn" aria-live="polite"></span></div>
      <div class="su-rl" id="su-rl" role="group" aria-label="Repositories"></div>
    </div>
    <div class="su-live" role="status" aria-live="polite" id="su-r-live"></div>
    <fieldset class="su-fs"><legend class="fl">When a review of these finishes</legend><div class="su-opts">
      ${suOpt('su-post', 'hold', 'Hold it for me to post', 'You read the findings in prism and post the ones you agree with.', true)}
      ${suOpt('su-post', 'auto', 'Post verified findings by itself', 'prism comments on the pull request as soon as the review is done.')}
    </div></fieldset>
    <label class="chk"><input type="checkbox" id="su-rix" checked><span>Describe each repository with the model now</span></label>
    <p class="hint su-ixh">Indexing reads the code, a few minutes of model usage each, so prism knows what lives where and how the repositories connect.</p>`;
  const repoRe = /^[\w.-]+\/[\w.-]+$/;
  const drawRepos = () => {
    const box = $('#su-rl', app);
    if (!R.list) return;
    const q = R.q.trim().toLowerCase().replace(/^https?:\/\/github\.com\//, '').replace(/\/$/, '');
    const all = [...R.list, ...[...R.added].filter((a) => !R.list.some((r) => r.repo.toLowerCase() === a)).map((a) => ({ repo: a }))];
    const shown = q ? all.filter((r) => r.repo.toLowerCase().includes(q) || (r.description || '').toLowerCase().includes(q)) : all;
    const typed = repoRe.test(q) && !all.some((r) => r.repo.toLowerCase() === q) ? q : '';
    const extra = [...R.pick].filter((p) => !all.some((r) => r.repo.toLowerCase() === p.toLowerCase()) && p.toLowerCase() !== typed);
    const row = (r) => {
      const added = R.added.has(r.repo.toLowerCase()), on = added || R.pick.has(r.repo);
      return `<label class="su-r${added ? ' added' : ''}"><input type="checkbox" value="${esc(r.repo)}"${on ? ' checked' : ''}${added ? ' disabled' : ''}>${ownerAvatar(r.repo, 20)}<span class="su-rnm"><span class="mono">${esc(r.repo)}</span>${r.description ? `<span class="su-rd">${esc(r.description)}</span>` : ''}</span><span class="su-rm">${added ? '<span class="pill green">Added</span>' : `${r.private ? 'Private' : ''}${r.private && r.pushed_at ? ' · ' : ''}${r.pushed_at ? esc(ago(r.pushed_at)) : ''}`}</span></label>`;
    };
    box.innerHTML = [...[typed, ...extra].filter(Boolean).map((t) => row({ repo: t, description: 'Not in the list: prism checks it with GitHub when it’s added' })), ...shown.map(row)].join('')
      || `<p class="su-empty">${R.list.length ? 'No repository matches. Type owner/name to add one that isn’t listed.' : 'prism’s GitHub account can’t read any repositories yet. Type owner/name to add one.'}</p>`;
    $$('input[type="checkbox"]', box).forEach((c) => (c.onchange = () => { c.checked ? R.pick.add(c.value) : R.pick.delete(c.value); keepPick(); countRepos(); paintFoot(); }));
    countRepos();
  };
  const countRepos = () => { const n = R.pick.size; $('#su-rn', app).textContent = n ? `${n} selected` : R.list ? `${R.list.length}${R.more ? '+' : ''} repositories` : ''; };
  const loadRepos = async () => {
    if (R.list || R.busy || me.needs_database) return;
    R.busy = true;
    const box = $('#su-rl', app);
    box.innerHTML = `<div class="su-pad">${suRow('busy', `Listing the repositories ${me.login ? `<b>${esc(me.login)}</b>` : 'prism'} can read…`)}</div>`;
    try {
      const [gh, rs] = await suSlow(Promise.all([api('/api/setup/github/repos'), api('/api/repos')]));
      R.list = gh.repos; R.more = gh.more;
      R.added = new Set(rs.map((r) => r.repo.toLowerCase()));
    } catch (x) {
      R.busy = false;
      if (my === NAV) box.innerHTML = `<div class="su-pad">${suRow('err', 'Couldn’t list the repositories', esc(sentence(x.message)), '<button class="btn sm" type="button" id="su-rretry">Try again</button>')}</div>`;
      const b = $('#su-rretry', app); if (b) b.onclick = loadRepos;
      return;
    }
    R.busy = false;
    if (my !== NAV) return;
    drawRepos();
  };
  $('#su-rq', app).oninput = (e) => { R.q = e.target.value; drawRepos(); };
  const addRepos = async () => {
    const todo = [...R.pick].filter((r) => !R.added.has(r.toLowerCase())), live = $('#su-r-live', app);
    if (!todo.length) return show(at + 1);
    const hold = $('input[name="su-post"]:checked', app).value === 'hold', index = $('#su-rix', app).checked;
    const done = suBusy($('#su-next', app), `Adding 1 of ${todo.length}…`), ok = [], bad = [];
    live.innerHTML = '';
    for (const [i, r] of todo.entries()) {
      done.label(`Adding ${i + 1} of ${todo.length}…`);
      try {
        const out = await api('/api/repos', { method: 'POST', body: { repo: r, index, hold } });
        R.added = new Set(out.map((x) => x.repo.toLowerCase()));
        R.pick.delete(r); ok.push(r);
      } catch (x) { bad.push([r, x.message]); }
    }
    keepPick();
    if (my !== NAV) return;
    done(); R.q = ''; $('#su-rq', app).value = ''; drawRepos();
    live.innerHTML = (ok.length ? suRow('ok', `${ok.length} ${ok.length === 1 ? 'repository' : 'repositories'} added`, `${ok.map((r) => `<span class="mono">${esc(r)}</span>`).join(', ')}. ${hold ? 'Reviews wait for you to post them.' : 'prism posts verified findings by itself.'}${index ? ' Indexing has started.' : ''}`) : '')
      + bad.map(([r, e]) => suRow('err', `Couldn’t add ${esc(r)}`, esc(sentence(e)))).join('');
    say(ok.length ? `${ok.length} added` : 'Nothing added');
    paintFoot();
    $('#su-next', app).focus();
  };
  ACTIONS.repos = () => { const n = [...R.pick].filter((r) => !R.added.has(r.toLowerCase())).length; return n ? { label: `Add ${n} ${n === 1 ? 'repository' : 'repositories'}`, run: addRepos } : null; };

  // ---- the Settings forms, once there is a database to read them from ----
  let adminLoaded = false, lastV = null;
  const loadAdmin = () => {
    if (me.needs_database || adminLoaded) return;
    adminLoaded = true;
    const boxes = $$('#adm-signin, #adm-claude, #adm-github', app);
    boxes.forEach((el) => { if (!$('.sk', el)) { el.innerHTML = skeleton('form', 1); el.setAttribute('aria-busy', 'true'); } });
    pace(api('/api/settings'), performance.now()).then((v) => { if (my === NAV) adminSettings(v); }).catch((x) => { toast(x.message, true); boxes.forEach((el) => { el.textContent = `Couldn't load this. ${x.message}`; }); })
      .finally(() => boxes.forEach((el) => el.removeAttribute('aria-busy')));
  };
  // a Settings form saved (or the forms were drawn): follow Google sign-in, and check the model or GitHub again when
  // their provider, key, host or token changed
  settingsHook = (v) => {
    if (my !== NAV) { settingsHook = null; return; }
    google = !!v.google.enabled;
    if (lastV && google !== !!lastV.google.enabled) $(`input[name="su-who"][value="${google ? 'google' : 'local'}"]`, app).checked = true;
    if (!lastV) $(`input[name="su-who"][value="${google ? 'google' : 'local'}"]`, app).checked = true;
    paintWho();
    M.v = v;
    const pv = (x) => JSON.stringify([x.provider?.name, x.claude?.source, x.provider?.anthropic?.key_set, x.provider?.openai?.key_set, x.provider?.openai?.base_url, x.provider?.ollama?.host, x.provider?.litellm?.key_set, x.provider?.litellm?.base_url]);
    if (!M.saving && (!lastV || pv(v) !== pv(lastV))) {
      paintDD();
      paintPF();
      if (lastV) { M.c = null; if (KEYS[at] === 'model') checkM(); }
    }
    const ghv = (x) => JSON.stringify([x.github.app?.set, x.github.app?.slug, x.github.app?.installations?.length, x.github.app?.statuses]);
    if (lastV && ghv(v) !== ghv(lastV)) { R.list = null; if (KEYS[at] === 'github') checkGH(); }
    lastV = v;
  };

  // ---- Done ----
  const summary = async () => {
    const box = $('#su-done', app);
    box.innerHTML = `<div class="su-checks">${suRow('busy', 'Checking what is set up…')}</div>`;
    let v, rs;
    let mc = M.c && M.c.provider === mAct() ? M.c : null;
    try { [v, rs, , mc] = await Promise.all([api('/api/settings'), api('/api/repos'), dbInfo ? null : api('/api/database').then((d) => (dbInfo = d)), mc || checkProvider(mAct())]); }
    catch (x) { box.innerHTML = `<div class="su-checks">${suRow('err', 'Couldn’t read the settings', esc(sentence(x.message)))}</div>`; return; }
    if (my !== NAV || KEYS[at] !== 'done') return;
    const change = (k, label = 'Change') => `<button class="lnk su-chg" type="button" data-step="${idx(k)}">${label}<span class="sr"> ${SETUP_STEPS[k][0]}</span></button>`;
    const line = (ok, title, sub, k) => `<li>${suRow(ok ? 'ok' : 'todo', title, sub)}${change(k, ok ? 'Change' : 'Set up')}</li>`;
    const mOK = modelReady(mc), pl = esc(provName(v.provider?.name || mAct())), ccl = mc?.claude;
    const held = rs.filter((r) => r.hold).length;
    box.innerHTML = `<ul class="su-sum">
      ${line(true, `Postgres${dbInfo?.version ? ` ${esc(dbInfo.version)}` : ''}`, `<span class="mono">${esc(String(dbInfo?.where || me.storage || '').replace(/^postgres /, ''))}</span>`, 'db')}
      ${line(!me.needs_account, me.user ? esc(me.user.email) : 'Admin account', 'Admin', 'account')}
      ${line(true, v.google.enabled ? 'Teammates sign in with Google' : 'Just you, on this machine', v.google.enabled ? (v.google.domains.length ? `Accounts on ${esc(v.google.domains.join(', '))}` : 'People you add under Accounts') : 'With the link from the terminal', 'signin')}
      ${line(mOK, !mOK ? `${pl} isn’t ready` : ccl ? `Claude Code${ccl.version ? ` ${esc(ccl.version)}` : ''}` : `${pl} · <span class="mono">${esc(mc.main)}</span>`,
        !mOK ? 'Reviews can’t run until the model provider is set up' : ccl ? (ccl.account ? `Signed in as ${esc(ccl.account)}` : v.claude.source === 'cli' ? 'This machine’s Claude login' : 'The saved Claude token') : mc.fast && mc.fast !== mc.main ? `Fast passes use <span class="mono">${esc(mc.fast)}</span>` : 'Every pass uses this model', 'model')}
      ${line(me.github_ok, me.github_ok ? `Posts as @${esc(me.login)}` : 'GitHub isn’t connected', me.github_ok ? `prism’s own GitHub App · people call it with ${esc(callHow(me))}` : 'prism can’t read pull requests yet', 'github')}
      ${line(rs.length, rs.length ? `${rs.length} ${rs.length === 1 ? 'repository' : 'repositories'}` : 'No repositories yet', rs.length ? (held === rs.length ? 'Reviews wait for you to post them' : held ? `${held} held for you to post, the rest post by themselves` : 'prism posts verified findings by itself') : 'You can still review any pull request from its link', 'repos')}
    </ul>
    <div class="su-nexts">
      <a class="su-nx" href="#/settings" data-fin><b>Open Settings</b><span>GitHub, repositories, the model provider, Slack, who can sign in, and everything from this setup.</span></a>
    </div>
    ${me.licensee ? '' : `<p class="hint su-uc">prism sends anonymous stats once a day (install ID, version, OS, and ranges of active PR authors and private repositories; never names or code). <a href="#/settings?sec=server" data-fin>What is sent</a></p>`}`;
    $$('[data-step]', box).forEach((b) => (b.onclick = () => show(+b.dataset.step)));
    $$('[data-fin]', box).forEach((a) => (a.onclick = (e) => { e.preventDefault(); finish(a.getAttribute('href')); }));
  };
  const finish = async (to = '#/', then) => {
    try { await api('/api/setup', { method: 'PUT', body: { done: true } }); } catch (x) { toast(x.message, true); return; }
    ['far', 'pick', 'dbfirst'].forEach((k) => sessionStorage.removeItem(`prism:setup:${k}`));
    ME_P = loadMe();
    toast('prism is set up');
    if (then) addEventListener('hashchange', () => setTimeout(then), { once: true });
    location.hash = to;
  };
  ACTIONS.done = () => ({ label: 'Start your first review', run: () => finish('#/', () => openNewReview()) });

  // ---- moving between steps ----
  const paintProg = () => {
    const lock = locked();
    $$('.su-prog li button', app).forEach((b, j) => {
      const k = KEYS[j], done = k === 'db' ? !me.needs_database : k === 'account' ? !me.needs_account : j < far && j !== at;
      const st = j === at ? 'current' : done ? 'done' : 'todo';
      b.dataset.state = st;
      b.dataset.done = done ? '1' : ''; // the current step, once done, shows its check too
      j === at ? b.setAttribute('aria-current', 'step') : b.removeAttribute('aria-current');
      b.disabled = lock >= 0 && j !== lock && !(j === at);
      $('[data-st]', b).textContent = st === 'done' ? ', done' : st === 'current' ? ', current step' : '';
    });
    $('#su-fill', app).style.setProperty('--p', String(Math.min(1, at / (N - 1)))); // the line between the first and the last dot
    $('#su-fill', app).style.setProperty('--pp', String(Math.min(1, (at + 1) / N))); // the compact bar on a phone
    $('#su-count', app).textContent = at < N ? `Step ${at + 1} of ${N}` : 'All set';
    $('#su-cname', app).textContent = SETUP_STEPS[KEYS[at]][0];
  };
  const paintFoot = () => {
    const k = KEYS[at], lock = locked(), act = ACTIONS[k]?.(), nx = $('#su-next', app);
    if (nx.classList.contains('su-busy')) return;
    $('#su-back', app).hidden = at === 0 || lock >= 0;
    $('#su-optl', app).hidden = !SETUP_OPTIONAL.has(k);
    $('#su-home', app).hidden = k !== 'done';
    nx.textContent = act ? act.label : 'Continue';
    nx.disabled = !!act?.disabled;
    $('#su-skip', app).hidden = lock >= 0 || k === 'done';
  };
  const show = (i, focus = true) => {
    const lock = locked();
    at = lock >= 0 ? lock : Math.max(0, Math.min(KEYS.length - 1, i));
    far = Math.max(far, at);
    sessionStorage.setItem('prism:setup:far', String(far));
    stopLogo(); stopLogo = () => {};
    $('#su-welcome', app).hidden = true;
    $('#su-flow', app).hidden = false;
    $$('.su-p', app).forEach((p, j) => {
      p.hidden = j !== at;
      if (j === at) { p.classList.remove('su-enter'); void p.offsetWidth; p.classList.add('su-enter'); }
    });
    paintProg(); paintFoot();
    setQuery('/setup', [['step', KEYS[at]]]);
    const k = KEYS[at];
    if (k === 'done') summary();
    if (k === 'model') checkM();
    if (k === 'github') checkGH();
    if (k === 'repos') loadRepos();
    scrollTo(0, 0);
    // a step with a form to fill starts in it; any other at its heading
    if (focus) ((k === 'db' || k === 'account') && ACTIONS[k]() ? $(`#su-${k} input`, app) : $(`#su-h-${k}`, app))?.focus({ preventScroll: true });
  };
  $$('.su-prog [data-step]', app).forEach((b) => (b.onclick = () => show(+b.dataset.step)));
  $('#su-back', app).onclick = () => show(at - 1);
  $('#su-next', app).onclick = () => { const act = ACTIONS[KEYS[at]]?.(); if (act) act.run(); else show(at + 1); };
  $('#su-home', app).onclick = () => finish('#/');
  $('#su-go', app).onclick = () => show(at);
  $('#su-skip', app).onclick = async () => {
    if (!first) { location.hash = '#/settings'; return; }
    if (await confirmDlg({ title: 'Skip setup?', text: 'prism keeps the model provider and GitHub App it has now. You can change everything in Settings.', action: 'Skip setup' })) finish('#/');
  };

  paintDB();
  paintAccount();
  loadAdmin();
  // a first run opens on the welcome; a reload, or setup run again from Settings, goes straight to its step
  if (first && !q?.get('step')) {
    $('#su-welcome', app).hidden = false;
    $('#su-skip', app).hidden = locked() >= 0;
    stopLogo = logo($('.su-art', app));
    $('#su-wh', app).focus({ preventScroll: true });
  } else show(at);
}

// ----- admin: database. prism runs on the team's Postgres, chosen when the server starts. -----
async function adminDatabase() {
  const box = $('#adm-database', app);
  if (!box) return;
  let v;
  try { v = await loadInto(box, api('/api/database'), 'dl', 4); } catch (e) { box.textContent = `Couldn't load the database details. ${e.message}`; return; }
  box.className = 'adm-sec'; box.dataset.ready = '1';
  const n = (x) => (x ?? 0).toLocaleString();
  box.innerHTML = `<p class="st"><span class="dot green"></span>Everything prism keeps is in <b class="mono">${esc(v.where)}</b>${v.version ? `<span class="muted">Postgres ${esc(v.version)}</span>` : ''}</p>
    ${v.size ? `<dl class="dl"><div><dt>Reviews</dt><dd>${n(v.reviews)}</dd></div><div><dt>Decisions</dt><dd>${n(v.decisions)}</dd></div><div><dt>Chat messages</dt><dd>${n(v.messages)}</dd></div><div><dt>Size</dt><dd>${esc(v.size)}</dd></div></dl>` : ''}
    <p class="help">Reviews, findings, decisions, learnings, conversations, settings and sign-in sessions are rows in this database. This machine keeps only git clones, review scratch folders (removed after two weeks unused) and the raw logs of model runs.</p>
    <p class="muted">${v.from_env ? 'Set on the server with <code>PRISM_DATABASE_URL</code>.' : 'Remembered in <code>database.json</code> in prism’s data folder.'} To move to another database, restart prism with <code>-db</code> and the new address.</p>
    ${v.secret_warning ? banner('warning', esc(v.secret_warning)) : ''}
    <p class="muted">Secrets (keys, tokens, the GitHub App’s private key) are stored encrypted with prism’s secret key, from <code>${esc(v.secret_key || '')}</code>. Back it up: without it they have to be entered again.</p>`;
}

// ----- admin: the audit log (GET /api/audit, newest first, a page at a time; GET /api/audit.csv) -----
async function adminAudit() {
  const box = $('#adm-audit', app);
  if (!box) return;
  let v;
  try { v = await loadInto(box, api('/api/audit?limit=25'), 'rows', 4); } catch (e) { box.textContent = `Couldn't load the audit log. ${e.message}`; return; }
  box.className = 'adm-sec'; box.dataset.ready = '1';
  const rows = [...v.entries];
  const row = (x) => `<tr><td>${agoHTML(x.at)}</td><td>${esc(x.actor)}</td><td class="mono">${esc(x.action)}</td><td class="mono">${esc(x.target)}${x.detail?.changed ? `<span class="muted"> · ${esc(x.detail.changed.join(', '))}</span>` : ''}</td></tr>`;
  const draw = (more) => {
    box.innerHTML = rows.length ? `<table class="tbl"><thead><tr><th>When</th><th>Who</th><th>Action</th><th>Target</th></tr></thead><tbody>${rows.map(row).join('')}</tbody></table>
      <div class="adm-row">${more ? '<button class="btn quiet sm" type="button" data-more>Load more</button>' : ''}<button class="btn quiet sm" type="button" data-csv>Export CSV</button></div>` : '<p class="muted">Nothing recorded yet.</p>';
    const m = $('[data-more]', box);
    if (m) m.onclick = async () => {
      try { const n = await busy(m, 'Loading…', api(`/api/audit?limit=50&before=${rows[rows.length - 1].id}`)); rows.push(...n.entries); draw(n.more); } catch (x) { toast(x.message, true); }
    };
    const c = $('[data-csv]', box);
    if (c) c.onclick = async () => {
      try {
        const res = await busy(c, 'Exporting…', fetch('/api/audit.csv', { headers: { 'X-Token': getToken(), 'X-Prism': '1' } }));
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const a = Object.assign(document.createElement('a'), { href: URL.createObjectURL(await res.blob()), download: `prism-audit-${new Date().toISOString().slice(0, 10)}.csv` });
        a.click(); setTimeout(() => URL.revokeObjectURL(a.href), 1000);
      } catch (x) { toast(`Couldn't export the audit log. ${x.message}`, true); }
    };
  };
  draw(v.more);
}

// ----- admin: license (license.go) and anonymous stats (stats.go). There are no license keys. The public build always
// adds the "Reviewed by prism" footer and sends anonymous stats; a company's package (built with main.licensee) does
// neither and says who it is licensed to. The page shows the active PR authors free use is measured by, and (in Server)
// exactly what the stats send. -----
const PRICING = 'https://prismreview.dev/pricing';
// an admin's notices: the free-use reminder and a newer prism. Never a block, only what to know and where to read more.
const noticeBanners = (ws) => (ws || []).map((w) => banner(w.level === 'info' ? 'info' : 'warning', `${esc(w.text)} ${w.url ? `<a href="${esc(w.url)}" target="_blank" rel="noopener noreferrer">${w.level === 'info' ? 'Releases' : 'Pricing'}</a> · ` : ''}<a href="#/settings?sec=license">License</a>`)).join('');
// Settings shows the notices once, at the top (#lic-ban): the license section repaints them from what it loads, so
// they follow a repository added without a reload.
const paintNotices = (ws) => { const el = $('#lic-ban', app); if (el) el.innerHTML = noticeBanners(ws); };
const refreshNotices = () => refreshMe().then((m) => paintNotices(m?.notices), () => {});
// what the anonymous stats send, word for word: Settings, onboarding and the docs say the same
const STATS_TEXT = 'Once a day this prism sends anonymous stats to analytics.prismreview.dev: a random install ID, the prism version, the OS and architecture, and the number of active PR authors and private repositories as ranges (such as 6-10). Never names, repositories, code, emails or settings. It is the only connection prism makes to us; if it is blocked, prism keeps working. The answer tells admins when a newer prism is out.';
async function adminLicense() {
  const box = $('#adm-license', app), sb = $('#adm-stats', app);
  if (!box) return;
  let v;
  try { v = await loadInto(box, api('/api/license'), 'dl', 4); } catch (e) {
    box.textContent = `Couldn't load the license. ${e.message}`;
    if (sb) { sb.removeAttribute('aria-busy'); sb.textContent = `Couldn't load anonymous stats. ${e.message}`; }
    return;
  }
  box.className = 'adm-sec'; box.dataset.ready = '1';
  const when = (s) => (s ? new Date(s).toLocaleString(undefined, { year: 'numeric', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' }) : '');
  const pct = Math.min(100, Math.round((v.authors_30d / v.free_authors) * 100));
  paintNotices(v.warnings);
  box.innerHTML = v.licensee
    ? `<p><span class="pill green">Licensed to ${esc(v.licensee)}</span></p><p class="muted">This build is licensed to ${esc(v.licensee)}: the summaries prism posts carry no footer, and it doesn’t send anonymous stats.</p>
    <dl class="dl"><div><dt>Active PR authors</dt><dd>${v.authors_30d.toLocaleString()} <span class="muted">(private repositories, last 30 days; bots excluded)</span></dd></div>
    <div><dt>Private repositories</dt><dd>${v.private_repos.toLocaleString()}</dd></div>
    <div><dt>Public repositories</dt><dd>${v.public_repos.toLocaleString()}</dd></div></dl>`
    : `<p>${esc(v.free_use)} <a href="${PRICING}" target="_blank" rel="noopener noreferrer">Pricing and contact</a></p>
    <dl class="dl"><div><dt>Active PR authors</dt><dd><span class="bar lic-bar${v.over ? ' over' : pct >= 80 ? ' near' : ''}"><i style="width:${pct}%"></i></span> ${v.authors_30d.toLocaleString()} of ${v.free_authors} <span class="muted">(private repositories, last 30 days; bots excluded; free use)</span></dd></div>
    <div><dt>Private repositories</dt><dd>${v.private_repos.toLocaleString()}</dd></div>
    <div><dt>Public repositories</dt><dd>${v.public_repos.toLocaleString()} <span class="muted">· not counted</span></dd></div></dl>
    <p class="hint">The summaries prism posts end with “Reviewed by prism · free for small teams”. Organizations with a commercial license get their own package without it.</p>`;
  // Settings → Server: anonymous stats, read-only
  if (!sb) return;
  const st = v.stats;
  sb.removeAttribute('aria-busy');
  sb.innerHTML = v.licensee
    ? `<p class="muted">This build is licensed to ${esc(v.licensee)}; it doesn’t send anonymous stats.</p>`
    : `<p class="hint">${esc(STATS_TEXT)}</p>
      <details class="tri-ver"><summary>What the next send carries</summary><pre class="adm-pre">${esc(JSON.stringify(st.payload))}</pre><p class="hint">To <code>${esc(st.url)}</code>, once a day, through <code>HTTPS_PROXY</code> when one is set.</p></details>
      <p class="hint">${st.last_sent ? `Last sent ${esc(when(st.last_sent))}.` : 'Not sent yet: the first send is about two minutes after prism starts.'}${st.update_available ? ` <b>prism ${esc(st.latest)} is available</b> (this is ${esc(st.version)}): <a href="https://github.com/Sumit189/prism/releases" target="_blank" rel="noopener noreferrer">releases</a>.` : ''}</p>`;
}

// ----- integration cards: each integration folds into a card whose header shows its state. Open cards are
// remembered in this browser; ?card=<id> in the address opens one (links from the setup and the overview). -----
const CARDS_KEY = 'prism:icards';
const openCards = () => { try { return new Set(JSON.parse(STORE?.getItem(CARDS_KEY) || '[]')); } catch { return new Set(); } };
const icard = (id, title, body, sw = '') => `${sw ? `<div class="icard-w">` : ''}<details class="icard${sw ? ' has-sw' : ''}" data-card="${id}"${openCards().has(id) || new URLSearchParams(location.hash.split('?')[1] || '').get('card') === id ? ' open' : ''}>
  <summary><span class="icard-t">${esc(title)}</span><span class="icard-st" data-st></span><span class="icard-chev" aria-hidden="true">${ICON.chev}</span></summary>
  <div class="icard-b">${body}</div></details>${sw ? `<span class="icard-sw">${sw}</span></div>` : ''}`;
// The panel inside a card draws its own title and state line; the header takes the state line, and the body drops both.
function wireCards(root) {
  $$('.icard', root).forEach((d) => {
    const body = $('.icard-b', d), st = $('[data-st]', d);
    const sync = () => {
      const line = $('.cx-state, p.st', body);
      st.innerHTML = line ? line.innerHTML : '';
      $$(':scope > div > h3:first-child, :scope > div > .cx-state, :scope > div > p.st:first-of-type', body).forEach((el) => el.classList.add('icard-x'));
      $$('h3', body).forEach((h) => { if (h.textContent.trim() === $('.icard-t', d).textContent.trim()) h.classList.add('icard-x'); });
    };
    new MutationObserver(sync).observe(body, { childList: true, subtree: true });
    sync();
    d.addEventListener('toggle', () => {
      const s = openCards();
      d.open ? s.add(d.dataset.card) : s.delete(d.dataset.card);
      try { STORE?.setItem(CARDS_KEY, JSON.stringify([...s])); } catch { /* private mode */ }
    });
  });
}

// ----- admin: integrations. Secrets are generated by prism and shown once. -----
const secretOnce = (title, secret, extra = '') => `<div class="banner" data-kind="info"><span class="dot"></span><div class="banner-b"><b>${title}</b><p>Copy it now: prism won't show it again.</p><div class="adm-row"><code class="adm-code">${esc(secret)}</code><button class="btn quiet sm" type="button" data-copy="${esc(secret)}">${ICON.copy}Copy</button></div>${extra}</div></div>`;
async function adminIntegrations(once = {}) {
  const box = $('#adm-integrations', app);
  if (!box) return;
  let v;
  try { v = await loadInto(box, api('/api/integrations'), 'form', 3); } catch (e) { box.textContent = `Couldn't load integrations. ${e.message}`; return; }
  const local = !v.public_url, trigRepos = v.trigger_repos || [];
  box.className = 'adm-sec'; box.dataset.ready = '1';
  const pub = $('#adm-pub', app);
  if (pub) { pub.removeAttribute('aria-busy'); pub.innerHTML = `<form class="adm" id="f-pub" novalidate>
      <label class="fl" for="i-pub">Public URL</label><div class="adm-row"><input id="i-pub" spellcheck="false" placeholder="https://prism.example.com" value="${esc(v.public_url)}"><button class="btn" type="submit">Save</button></div>
      <p class="hint">${local ? '<b>Not set.</b> GitHub and Slack can’t reach <code>127.0.0.1</code>. Run prism on a server, or put a tunnel in front of it, and enter that address.' : 'GitHub, Slack and summary-comment links use this address.'}</p><p class="err" role="alert" hidden></p></form>`; }
  box.innerHTML = `<div class="icards">
    ${icard('action', 'GitHub Action', `<div id="adm-action">
    <h3>GitHub Action</h3>
    <p class="st"><span class="dot ${v.trigger_set || trigRepos.length ? 'green' : ''}"></span>${trigRepos.length ? `Tokens for ${trigRepos.length} ${trigRepos.length === 1 ? 'repository' : 'repositories'}` : 'No repository tokens'}${v.trigger_set ? ' · an all-repositories token' : ''}</p>
    ${trigRepos.length || v.trigger_set ? `<ul class="adm-list">${trigRepos.map((r) => `<li><code>${esc(r)}</code> <button class="btn quiet sm" type="button" data-del="trigger-token" data-repo="${esc(r)}">Revoke</button></li>`).join('')}${v.trigger_set ? '<li>All repositories <button class="btn quiet sm" type="button" data-del="trigger-token" data-repo="">Revoke</button></li>' : ''}</ul>` : ''}
    ${once.trigger ? secretOnce(once.repo ? `Trigger token for ${esc(once.repo)}` : 'Trigger token for all repositories', once.trigger, `<p>Add it to ${once.repo ? 'that repository' : 'each repository'} as the secret <code>PRISM_TRIGGER_TOKEN</code>, and the public URL as the variable <code>PRISM_URL</code>.</p>`) : ''}
    <p class="hint">Use this instead of the webhook when a runner can reach prism but GitHub can’t, or to fail a check when prism verifies a high-severity finding. Give each repository its own token: anyone who can push a workflow to a repository can read its secrets, and a repository’s token reviews only that repository. Add this workflow as <code>.github/workflows/prism.yml</code>:</p>
    <pre class="adm-pre">${esc(v.action_yaml)}</pre>
    <div class="adm-f"><button class="btn quiet" type="button" data-copy="${esc(v.action_yaml)}">${ICON.copy}Copy workflow</button><select class="sel" id="i-trig-repo" aria-label="Token for">${(v.repos || []).map((r) => `<option value="${esc(r)}">${esc(r)}</option>`).join('')}<option value="">All repositories</option></select><button class="btn" type="button" data-gen="trigger-token">Generate token</button></div>
    </div>`)}
    ${icard('slack', 'Slack', '<div id="adm-slack"></div>')}
    </div>`;
  const fp = $('#f-pub', app);
  if (fp) fp.onsubmit = async (e) => {
    e.preventDefault();
    try { await busy($('[type="submit"]', fp), 'Saving…', api('/api/settings', { method: 'PUT', body: { base_url: $('#i-pub', fp).value.trim() } })); toast('Public URL saved'); await adminIntegrations(); okMark($('#f-pub [type="submit"]', app)); }
    catch (x) { $('.err', fp).textContent = x.message; $('.err', fp).hidden = false; }
  };
  $$('[data-copy]', box).forEach((b) => (b.onclick = () => copyText(b.dataset.copy, 'Copied')));
  const repoQ = (repo) => (repo ? `?repo=${encodeURIComponent(repo)}` : '');
  $$('[data-gen]', box).forEach((b) => (b.onclick = async () => {
    const k = b.dataset.gen, repo = k === 'trigger-token' ? $('#i-trig-repo', box).value : '';
    const set = repo ? trigRepos.includes(repo) : v.trigger_set;
    if (set && !(await confirmDlg({ title: 'Replace it?', text: 'The old one stops working at once. Update GitHub with the new one.', action: 'Replace', danger: true }))) return;
    try { const r = await busy(b, 'Generating…', api(`/api/integrations/${k}${repoQ(repo)}`, { method: 'POST' })); adminIntegrations({ trigger: r.secret, repo }); } catch (x) { toast(x.message, true); }
  }));
  $$('[data-del]', box).forEach((b) => (b.onclick = async () => {
    if (!(await confirmDlg({ title: 'Turn it off?', text: 'Requests signed with the old secret or token are refused from now on.', action: 'Turn off', danger: true }))) return;
    try { await busy(b, b.dataset.del === 'trigger-token' ? 'Revoking…' : 'Turning off…', api(`/api/integrations/${b.dataset.del}${repoQ(b.dataset.repo)}`, { method: 'DELETE' })); toast('Turned off'); adminIntegrations(); } catch (x) { toast(x.message, true); }
  }));
  wireCards(box);
  if (typeof adminSlack === 'function') adminSlack(v.slack);
}

// ----- admin: dreaming (dream_passes.go). The switches, each with "Also run on every merge" where it has that part
// and Run now (every repository), the money caps, and the report of the switches that run across repositories. -----
async function adminDreaming() {
  const box = $('#adm-dreaming', app);
  if (!box) return;
  let v;
  try { v = await loadInto(box, api('/api/dream/settings'), 'form', 3); } catch (e) { box.textContent = `Couldn't load dreaming. ${e.message}`; return; }
  box.className = 'adm-sec'; box.dataset.ready = '1';
  const two = (n) => String(n).padStart(2, '0');
  const chk = (p, f, label) => `<label class="chk"><input type="checkbox" data-f="${f}"${p[f] ? ' checked' : ''}><span>${label}</span></label>`;
  const row = (p) => `<div class="dsw" role="listitem" data-k="${esc(p.key)}">
    <div class="dsw-r"><label class="tgl"><input type="checkbox" role="switch" data-f="on"${p.on ? ' checked' : ''}><span class="tgl-t" aria-hidden="true"></span><span class="sr">${esc(p.name)}</span></label>
      <div class="dsw-n"><span class="sj-t"><b>${esc(p.name)}</b>${p.model ? '<span class="pill">Uses the model</span>' : ''}${p.per_repo ? '' : '<span class="pill">Across repos</span>'}</span><span class="dsw-d">${esc(p.desc)}</span>
        <div class="dsw-m">${p.has_on_merge ? chk(p, 'on_merge', 'Also run on every merge') : ''}${p.model ? chk(p, 'model_on_merge', p.has_on_merge ? 'Also use the model on every merge' : 'Also run on every merge') : ''}</div></div>
      <button class="btn sm" type="button" data-run${v.running ? ' disabled' : ''}>${ICON.play}<span>Run now</span></button></div>
    ${p.per_repo ? '' : `<details class="dsec"><summary>Last run</summary>${dreamSecHTML(p.section)}</details>`}</div>`;
  box.innerHTML = `<p class="st"><span class="dot ${v.enabled ? 'green' : ''}"></span>${v.enabled ? `On, each night at ${two(v.hour)}:${two(v.minute)} (${esc(v.zone)})` : 'Off: only Run now and nothing on merge'} · <a href="#/schedules?job=dream">Change on the Schedules page</a>${v.running ? ' · <span class="spin" aria-hidden="true"></span> Running for every repository' : ''}</p>
    <div class="dsw-list" role="list" aria-label="Dreaming switches">${v.passes.map(row).join('')}</div>
    <form class="adm" id="f-dream" novalidate>
      <div class="dbud"><label><span class="fl">Budget per repository (USD)</span><input id="d-rb" type="number" min="0.01" step="0.01" value="${esc(v.repo_budget_usd)}"></label>
      <label><span class="fl">Nightly budget (USD)</span><input id="d-nb" type="number" min="0.01" step="0.01" value="${esc(v.night_budget_usd)}"></label>
      <label><span class="fl">Nights before prism retires its own learning</span><input id="d-rn" type="number" min="1" max="365" step="1" value="${esc(v.retire_nights)}"></label></div>
      <p class="hint">Spent tonight: ≈ $${(v.spent_tonight || 0).toFixed(2)}. When a budget runs out, what is left waits for the next night${(v.carry || []).length ? ` (waiting now: ${esc(v.carry.join(', '))})` : ''}.</p>
      <div class="adm-f"><button class="btn" type="submit">Save</button></div><p class="err" role="alert" hidden></p></form>`;
  wireDreamMore(box);
  const put = (body) => api('/api/dream/settings', { method: 'PUT', body });
  $$('.dsw', box).forEach((el) => {
    const k = el.dataset.k, p = v.passes.find((x) => x.key === k);
    $$('[data-f]', el).forEach((c) => (c.onchange = async () => {
      const on = c.checked;
      c.disabled = true;
      try { await put({ passes: { [k]: { [c.dataset.f]: on } } }); toast(`${p.name}: ${c.dataset.f === 'on' ? (on ? 'on' : 'off') : on ? 'also on every merge' : 'not on merge'}`); } catch (x) { c.checked = !on; toast(x.message, true); }
      c.disabled = false;
    }));
    const b = $('[data-run]', el);
    b.onclick = async () => {
      try { await busy(b, 'Starting…', api('/api/dream/run', { method: 'POST', body: { passes: [k] } })); toast(`${p.name}: running for every repository. Each repository’s report is on its Learnings page.`); setTimeout(() => { if (box.isConnected) adminDreaming(); }, 5000); }
      catch (x) { toast(x.message, true); }
    };
  });
  const f = $('#f-dream', box), err = $('.err', f);
  f.onsubmit = async (e) => {
    e.preventDefault();
    err.hidden = true;
    try {
      await busy($('[type="submit"]', f), 'Saving…', put({ repo_budget_usd: +$('#d-rb', f).value, night_budget_usd: +$('#d-nb', f).value, retire_nights: +$('#d-rn', f).value }));
      toast('Dreaming budgets saved');
    } catch (x) { err.textContent = x.message; err.hidden = false; }
  };
}

// Slack's guided setup is in connect.js (window.prismConnect.slack), with app.js's helpers handed over here.
// refreshMe reads /api/me again after a change to GitHub or Slack, and repaints what shows it (the setup has its own).
function refreshMe() { ME_P = loadMe(); return ME_P.then((me) => { paintHealth(me); paintAcct(me); return me; }); }
window.prismUI = { $, $$, esc, api, toast, copyText, busy, confirmDlg, okMark, ICON, ago, agoHTML, banner, avatar, refreshMe };
function adminSlack(v) {
  const box = $('#adm-slack', app);
  if (!box || !v) return;
  window.prismConnect.slack(box, v, () => api('/api/integrations/slack', { quiet: true }).then((nv) => adminSlack(nv)).catch((x) => toast(x.message, true)));
}

// ----- admin: accounts. Admins onboard people by email; a domain user is listed after their first sign-in. -----
const ROLES = [['member', 'Member'], ['admin', 'Admin'], ['blocked', 'Blocked']];
async function adminAccounts() {
  const box = $('#adm-accounts', app);
  if (!box) return;
  let v;
  try { v = await loadInto(box, api('/api/members'), [['form', 1], ['rows', 3, { compact: true }]]); } catch (e) { box.textContent = `Couldn't load accounts. ${e.message}`; return; }
  const me = (await ME_P).user?.email || '';
  const roleSel = (m) => `<select class="sel sm" data-role="${esc(m.email)}" aria-label="Role for ${esc(m.email)}"${m.email === me ? ' disabled title="Ask another admin to change your role"' : ''}>${ROLES.map(([k, l]) => `<option value="${k}"${k === m.role ? ' selected' : ''}>${l}</option>`).join('')}</select>`;
  const src = (m) => m.source === 'domain' ? 'Allowed domain' : m.added_by ? `Added by ${esc(m.added_by)}` : 'Added by an admin';
  box.className = 'adm-sec'; box.dataset.ready = '1';
  box.innerHTML = `${v.sso ? '' : banner('warning', '<b>Google sign-in is off</b><p>People you add here can sign in once an admin turns on Google sign-in below. Until then only the token link from the terminal gets in.</p>')}
    <form class="adm" id="f-acct" novalidate>
      <label class="fl" for="a-em">Add people</label>
      <div class="adm-row"><input id="a-em" autocomplete="off" spellcheck="false" placeholder="ana@example.com, raj@example.com"><select class="sel" id="a-role" aria-label="Role">${ROLES.slice(0, 2).map(([k, l]) => `<option value="${k}">${l}</option>`).join('')}</select><button class="btn" type="submit">Add</button></div>
      <p class="hint">Separate several emails with commas. They sign in with that Google account. Admins can also change these settings.</p>
      <p class="err" role="alert" hidden></p>
    </form>
    <div class="adm-row"><span class="hint">Send new people this link:</span><code class="adm-code">${esc(v.sign_in_url)}</code><button class="btn quiet sm" type="button" id="a-link">${ICON.copy}Copy</button></div>
    ${v.domains.length ? `<p class="hint">Anyone with a Google Workspace account on ${v.domains.map((d) => `<b>@${esc(d)}</b>`).join(', ')} can also sign in. They appear here after their first sign-in. Invite people with a personal Google account by email.</p>` : ''}
    ${v.members.length ? `<table class="tbl"><thead><tr><th>Email</th><th>Role</th><th class="hide-sm">How they got access</th><th class="hide-sm">Last sign-in</th><th></th></tr></thead><tbody>${v.members.map((m) => `<tr><td class="mono">${esc(m.email)}${m.email === me ? ' <span class="muted">(you)</span>' : ''}</td><td>${roleSel(m)}</td><td class="hide-sm muted">${src(m)}</td><td class="hide-sm">${m.last_sign_in ? agoHTML(m.last_sign_in) : '<span class="muted">Never</span>'}</td><td class="r">${m.email === me ? '' : `<button class="btn quiet sm" type="button" data-rm="${esc(m.email)}">Remove</button>`}</td></tr>`).join('')}</tbody></table>` : '<p class="muted">No one added yet.</p>'}`;
  const f = $('#f-acct', box), err = $('.err', f);
  $('#a-link', box).onclick = () => copyText(v.sign_in_url, 'Sign-in link copied');
  f.onsubmit = async (e) => {
    e.preventDefault();
    const emails = $('#a-em', f).value.trim();
    if (!emails) { err.textContent = 'Enter at least one email address.'; err.hidden = false; return; }
    err.hidden = true;
    try { await busy($('[type="submit"]', f), 'Adding…', api('/api/members', { method: 'POST', body: { emails: [emails], role: $('#a-role', f).value } })); toast('Added. Send them the sign-in link'); adminAccounts(); }
    catch (x) { err.textContent = x.message; err.hidden = false; }
  };
  $$('[data-role]', box).forEach((sel) => (sel.onchange = async () => {
    const email = sel.dataset.role;
    if (sel.value === 'blocked' && !(await confirmDlg({ title: `Block ${email}?`, text: 'They are signed out at once and cannot sign in again, even through an allowed domain.', action: 'Block', danger: true }))) { adminAccounts(); return; }
    try { await busy(sel, 'Saving the role…', api(`/api/members/${enc(email)}`, { method: 'PUT', body: { role: sel.value } })); toast('Role saved'); } catch (x) { toast(x.message, true); }
    adminAccounts();
  }));
  $$('[data-rm]', box).forEach((b) => (b.onclick = async () => {
    const email = b.dataset.rm;
    if (!(await confirmDlg({ title: `Remove ${email}?`, text: 'They are signed out at once. If their email domain is allowed, they can still sign in again: block them instead to keep them out.', action: 'Remove', danger: true }))) return;
    try { await busy(b, 'Removing…', api(`/api/members/${enc(email)}`, { method: 'DELETE' })); toast('Removed'); } catch (x) { toast(x.message, true); }
    adminAccounts();
  }));
}

// ----- admin: repositories. Listed repos may be reviewed without a person in the app (webhook, Action, Slack, PR
// comment), keep a summary comment, are watched, and can be linked to each other for cross-repo checks. -----
const REPO_FLAGS = [
  ['auto_review', 'Review automatically', 'When a pull request is opened, reopened, marked ready or pushed to (the GitHub App’s webhook tells prism at once; without one prism polls, or use the Action under Integrations).'],
  ['skip_drafts', 'Skip drafts', 'Automatic reviews wait until a draft is marked ready.'],
  ['on_demand', 'Allow on-demand reviews', 'From a PR comment ({call} review), and from Slack when the switch below is on. prism also answers people with write access who mention its GitHub App in a comment on a pull request ({call} where is this used?). Without a live webhook prism checks for mentions every few minutes.'],
  ['slack', 'Allow reviews from Slack', 'Anyone in the Slack workspace prism is connected to can ask for a review of this repository (@prism review &lt;PR link&gt; or /prism review), and prism posts the result, with the summary and top findings, in their channel. Needs on-demand reviews on. Off by default.'],
  ['push', 'Let prism push changes', 'When someone with write access asks prism to change code in a PR comment ({call} please fix this), prism commits the change and pushes it to the PR branch instead of only proposing it. Needs on-demand reviews on, and prism’s GitHub App with Contents: Read and write. Never on a fork or a protected branch, never in .github/ or CI files, and prism doesn’t run the tests. Code changes need the Claude Code provider. Off by default.'],
  ['sticky', 'Keep a summary comment on the PR', 'One comment, updated in place after every automatic review: risk, counts, top findings and a link.'],
  ['watch', 'Follow up on prism’s comments', 'Answers replies, checks fixes and resolves its own comments when they are fixed or the reply is right. When the team resolves a thread they argued, prism learns from it (security and data lessons wait for an admin).'],
  ['gate', 'Fail the status on high findings', 'prism sets a “prism” status on each pull request. It passes by default; with this on it fails when prism verified a high-severity finding, so branch protection can require it. Using the GitHub Action? Its own check already fails on high findings (FAIL_ON_HIGH): require one of the two, not both.'],
  ['hold', 'Hold comments for a person', 'prism reviews but doesn’t post: someone posts each review from the app. Off: prism posts verified findings by itself.'],
  ['learn_merged', 'Learn from merged pull requests', 'When a pull request merges into the main branch, prism reads the review threads people started and resolved, and posts the points its own review missed in the Learnings chat, with rules for an admin to apply.'],
  ['ask_lessons', 'Ask the PR’s people to confirm lessons on GitHub', 'When prism agrees with a reply and learns something from it, the same comment asks “Remember this for future reviews?”. A 👍 keeps the lesson, a 👎 drops it, a reply corrects it. Who can answer: people who can write to the repository and the pull request’s reviewers. Nothing is used before the pull request merges into the main branch. Lessons prism hasn’t asked about by then are asked at the merge, and unanswered ones wait the days set below, counted from the merge. Lessons about security, data or high-severity bugs still need an admin. With “Hold comments for a person” on, prism asks nothing by itself: after the merge the questions wait on the Learnings page for you to send. Off: lessons are learned at the merge without asking.'],
  ['auto_learn', 'Apply learnings automatically', 'Every proposed change to this repository’s learnings is applied when it is made instead of waiting for an admin: from the learnings chat, merged pull requests, nightly dreaming, people’s replies and lessons nobody answered on GitHub. Each one still shows in the learnings chat, marked “Applied automatically”, with Undo, and every change is in the rules’ history. Changes about security or data, and changes to rules people wrote, still wait unless the next switch is on. Off by default.'],
  ['auto_learn_all', 'Also apply security, data and changes to people’s own rules', 'Needs “Apply learnings automatically”. Off: those changes still wait for an admin in the learnings chat.'],
  ['learn_links', 'Keep learning relationships', 'When reviews keep finding that this repository depends on another repository listed here, prism links them on its own. You can remove any learned link.'],
  ['keep_index', 'Keep the index up to date on merge', 'When something merges into the main branch, prism updates its code graph (only the files that changed, no model) and refreshes the description only when the change is significant: new or removed modules or interfaces, many files changed, or a description over 30 days old.'],
  ['advisories_on', 'Check dependencies for known vulnerabilities', 'Against public advisories (OSV.dev): in reviews, the dependencies a pull request adds or upgrades to; on merge into main and on the daily scan, all of the main branch’s. Only package names and versions are sent, never code. Private packages and the Slack channel are shared settings, below.'],
  ['auto_edges', 'Accept interface links automatically', 'When this repository’s code calls a route, service, topic or package of another listed repository (or the other way round), the link is used by reviews at once instead of waiting on the map for an admin to accept it. Shared table names alone always wait.'],
];
// Repositories: collapsed cards, searchable and paged, so hundreds of repositories stay fast. A card's form is
// built only when it is opened.
const REPO_PAGE = 10;
const repoUI = { q: '', page: 0, open: new Set() };
async function adminRepos(focus) {
  const box = $('#adm-repos', app);
  if (!box) return;
  let rs;
  try { rs = await loadInto(box, api('/api/repos'), [['form', 1], ['rows', 4, { compact: true }]]); } catch (e) { box.textContent = `Couldn't load repositories. ${e.message}`; return; }
  const me = await ME_P.catch(() => ({})); // the call word and whether the GitHub App may set commit statuses
  const linkRow = (l = {}) => `<div class="adm-row rl"${l.learned ? ' data-learned title="Learned from reviews"' : ''}><input class="rl-r" placeholder="owner/name" spellcheck="false" value="${esc(l.repo || '')}" aria-label="Related repository"><input class="rl-n" placeholder="What must stay in sync, e.g. password rules must match lib/password.ts" value="${esc(l.note || '')}" aria-label="What must stay in sync">${l.learned ? '<span class="pill">learned</span>' : ''}${staleBadge(l)}<button class="ib" type="button" data-rl-rm aria-label="Remove link">${ICON.x}</button></div>`;
  // what GitHub said happened to it: prism does nothing for it by itself, its data is kept (hook_repo.go)
  const ghState = { archived: ['Archived on GitHub: paused', 'amber'], deleted: ['Deleted on GitHub: stopped', 'red'], moved: ['Renamed on GitHub: stopped', 'red'] };
  const chips = (r) => [
    ghState[r.github_state] || null,
    r.auto_review ? ['Automatic', 'green'] : r.on_demand ? ['On demand', ''] : ['Off', 'red'],
    r.hold ? ['Held for a person', 'amber'] : null,
    r.push ? ['Pushes changes', 'amber'] : null,
    ...[['sticky', 'Summary'], ['watch', 'Follows up'], ['learn_merged', `Learns from merges into ${r.main_branch || r.default_branch || 'the default branch'}`], ['learn_links', 'Learning'], ['ask_lessons', 'Asks the PR’s people'], ['auto_learn', 'Applies learnings'], ['keep_index', 'Index kept current'], ['auto_edges', 'Auto-links']].filter(([k]) => r[k]).map(([, l]) => [l, '']),
    r.depth ? [cap(r.depth), ''] : null,
    r.links?.length ? [`${r.links.length} linked`, ''] : null,
  ].filter(Boolean).map(([t, c]) => `<span class="pill ${c}">${esc(t)}</span>`).join('');
  // how prism hears from the repository: its webhook while it is live (polling is off then), else polling
  const hookLine = (r) => {
    if (r.webhook_live) return `<span class="rc-hook"><span class="dot green lead"></span>Webhook: receiving · last event ${esc(ago(r.webhook_last_at))}</span>`;
    const poll = `checking GitHub every ${r.watch_minutes || 15} min${r.on_demand ? `, mentions every ${r.mention_poll_minutes || 5} min` : ''}`;
    return `<span class="rc-hook muted"><span class="dot lead"></span>${r.webhook_last_at ? `No webhook event since ${esc(ago(r.webhook_last_at))}` : 'No webhook'}: ${poll}</span>`;
  };
  const form = (r) => `<form class="adm" novalidate>
      ${REPO_FLAGS.map(([k, l, h]) => { const off = k === 'gate' && !me.github_statuses; return `<label class="chk"><input type="checkbox" name="${k}"${(k === 'advisories_on' ? !r.advisories_off : r[k]) ? ' checked' : ''}${off ? ' disabled' : ''}><span>${l}</span>${off ? ' <span class="pill">unavailable</span>' : ''}</label><p class="hint">${off ? 'The GitHub App wasn’t created with commit statuses. Add “Commit statuses: read and write” in the App’s permissions on GitHub, then Check again.' : h.replaceAll('{call}', esc(callHow(me)))}</p>`; }).join('')}
      <label class="fl" for="mb-${esc(r.repo)}">Main branch</label><input class="mb-in" id="mb-${esc(r.repo)}" name="main_branch" spellcheck="false" autocomplete="off" value="${esc(r.main_branch || '')}" placeholder="${esc(r.default_branch ? `${r.default_branch} (the default branch)` : 'The default branch')}">
      <p class="hint">prism learns only from pull requests merged into this branch: lessons from people’s replies wait for the merge, and pull requests closed without merging or merged into another branch teach nothing. Direct pushes aren’t learned from. Empty: the repository’s default branch on GitHub. A change affects only later merges. Reviews still run on pull requests into any branch.</p>
      <label class="fl" for="ad-${esc(r.repo)}">Days to wait for an answer on GitHub</label><input class="ad-in" id="ad-${esc(r.repo)}" name="ask_days" type="number" min="1" max="30" step="1" inputmode="numeric" value="${esc(String(r.ask_days || 7))}">
      <p class="hint">After this many days without a 👍 or 👎, a lesson goes to an admin on the Learnings page (or is applied, with “Apply learnings automatically”).</p>
      <label class="fl">Depth for automatic reviews</label><select class="sel" name="depth">${[['', 'Automatic (quick or standard)'], ['quick', 'Quick'], ['standard', 'Standard']].map(([v, l]) => `<option value="${v}"${(r.depth || '') === v ? ' selected' : ''}>${l}</option>`).join('')}</select>
      <p class="hint">Deep reviews are only started from the app, where you confirm the ${onSub() || isLocal() ? 'usage' : 'cost'}.</p>
      <label class="fl" for="rr-${esc(r.repo)}">What lives here</label><textarea class="rr-in" id="rr-${esc(r.repo)}" name="role" rows="2" maxlength="400" placeholder="Not indexed yet: prism writes this when it indexes the repository.">${esc(r.role || '')}</textarea>
      <p class="hint">${r.role_locked ? 'You wrote this, so prism keeps it: indexing updates the rest of the description, and dreaming asks before replacing it. Clear it to use prism’s description again.' : 'Every review reads this. prism writes it when it indexes; edit it and prism keeps your words.'}</p>
      <div class="ix-line"><button class="btn quiet sm" type="button" data-index>${r.role ? 'Re-index' : 'Index now'}</button><a href="#/repos/${esc(r.repo)}">Details</a></div>
      <label class="fl">Related repositories</label>
      <p class="hint">Services this one must stay in step with. prism checks them out read-only when reviewing either side and flags changes that would make them disagree.</p>
      <div class="rls">${(r.links || []).map(linkRow).join('')}</div>
      <button class="btn quiet sm" type="button" data-rl-add>Add related repository</button>
      <p class="err" role="alert" hidden></p>
      <div class="adm-f"><button class="btn" type="submit">Save</button><button class="btn quiet danger-t" type="button" data-rm>Delete repository…</button></div></form>`;
  const card = (r) => `<details class="rcard" data-repo="${esc(r.repo)}"${repoUI.open.has(r.repo) ? ' open' : ''}>
      <summary><span class="rc-name mono">${esc(r.repo)}</span><span class="rc-chips">${chips(r)}</span>${hookLine(r)}${r.role ? `<span class="rc-role muted">${esc(r.role)}</span>` : ''}</summary>
      <div class="rc-body"></div></details>`;
  const wire = (d, r) => {
    const body = $('.rc-body', d);
    if (body.firstChild) return;
    body.innerHTML = form(r);
    const f = $('form', body), err = $('.err', f), repo = r.repo;
    const wireRm = () => $$('[data-rl-rm]', f).forEach((b) => (b.onclick = () => b.closest('.rl').remove()));
    wireRm();
    if (!r.default_branch) api(`/api/repos/${repoPath(repo)}/default-branch`, { quiet: true }).then((x) => { if (x?.default_branch) f.elements.main_branch.placeholder = `${x.default_branch} (the default branch)`; }).catch(() => {});
    if ($('[data-rl-add]', f)) $('[data-rl-add]', f).onclick = () => { $('.rls', f).insertAdjacentHTML('beforeend', linkRow()); wireRm(); $('.rl:last-child .rl-r', f).focus(); };
    f.onsubmit = async (e) => {
      e.preventDefault();
      const b = Object.fromEntries(REPO_FLAGS.map(([k]) => [k, f.elements[k].checked]));
      b.depth = f.elements.depth.value;
      b.main_branch = f.elements.main_branch.value.trim();
      b.ask_days = Math.min(30, Math.max(1, Math.round(+f.elements.ask_days.value) || 7));
      const role = f.elements.role.value.trim().replace(/\s+/g, ' ');
      if (role !== (r.role || '')) b.role = role; // only a change: an index that finished meanwhile isn't locked by a save
      b.links = $$('.rl', f).map((row) => ({ repo: $('.rl-r', row).value.trim(), note: $('.rl-n', row).value.trim(), learned: row.hasAttribute('data-learned') })).filter((l) => l.repo);
      err.hidden = true;
      try {
        await busy($('[type="submit"]', f), 'Saving…', api(`/api/repos/${repoPath(repo)}`, { method: 'PUT', body: b }), { lock: [$('[data-rm]', f)] });
        toast(`${repo} saved`); await adminRepos(repo);
        okMark($(`.rcard[data-repo="${CSS.escape(repo)}"] [type="submit"]`, app));
      } catch (x) { err.textContent = x.message; err.hidden = false; }
    };
    $('[data-index]', f).onclick = async (e) => {
      const b = e.currentTarget;
      try { await busy(b, 'Starting…', api(`/api/repos/${repoPath(repo)}/index`, { method: 'POST' })); } catch (x) { toast(x.message, true); return; }
      toast(`Indexing ${repo}. It takes a few minutes; the description appears here and on the map.`);
      // the button becomes what is happening, with a way to watch it
      if (b.isConnected) b.outerHTML = `<span class="st"><span class="spin" aria-hidden="true"></span>Indexing… <a href="#/repos/${esc(repo)}">Watch progress</a></span>`;
    };
    $('[data-rm]', f).onclick = async (e) => {
      const b = e.currentTarget;
      try { if (await deleteRepoFlow(repo, b, [$('[type="submit"]', f)])) { repoUI.open.delete(repo); adminRepos(); } } catch (x) { toast(x.message, true); }
    };
  };
  box.className = 'adm-sec'; box.dataset.ready = '1';
  box.innerHTML = `<form class="ra-card" id="f-radd" novalidate><label class="ra-t" for="r-add">Add a repository</label>
      <div class="ra-row"><div class="mc ra"><span class="ra-ic" aria-hidden="true">${ICON.search}</span><input id="r-add" class="mc-i" role="combobox" aria-autocomplete="list" aria-expanded="false" aria-controls="r-add-l" spellcheck="false" autocomplete="off" placeholder="Search your repositories or paste owner/name"><button type="button" class="mc-b" tabindex="-1" aria-label="Show the repositories">${ICON.chev}</button><div class="dd-l mc-l" id="r-add-l" role="listbox" popover="manual" aria-label="Repositories prism can read"></div></div><button class="btn primary" type="submit">Add</button></div>
      <div class="ra-foot"><label class="chk" title="Reads the code with the model (a few minutes of model usage) to describe what lives there and how it connects to your other repositories"><input type="checkbox" id="r-ix" checked><span>Index it now</span></label><span class="muted ra-src">Loading the repositories prism can read…</span></div>
      <p class="err" role="alert" hidden></p></form>
    ${rs.length ? `<div class="rc-bar"><input id="r-q" type="search" spellcheck="false" placeholder="Filter ${rs.length.toLocaleString()} added ${rs.length === 1 ? 'repository' : 'repositories'}" value="${esc(repoUI.q)}" aria-label="Filter added repositories">
      <a class="btn quiet sm" href="#/map">Map</a><button class="btn quiet sm" type="button" id="r-exp">Expand all</button><button class="btn quiet sm" type="button" id="r-col">Collapse all</button></div>
      <div id="r-list"></div><nav class="rc-pg" aria-label="Repository pages"></nav>`
    : '<p class="muted ra-empty">No repositories added yet. Reviews you start in the app work for any repository; add one here to review it automatically, from Slack, or with cross-repo checks.</p>'}
    <h3 class="ra-all">Shared by all repositories</h3>
    <div class="icards">
    ${icard('advisories', 'Security advisories', `<div><p class="st" data-adv-st>Loading…</p>
      <form class="adm adv-set" id="f-adv" novalidate hidden>
      <p class="hint">Each repository has its own switch (its settings above, or its page). Where it’s on: in reviews, the dependencies a pull request adds or upgrades to; on merge into main and on a schedule (below), all of the main branch’s. Only package names and versions are sent to OSV.dev, never code. Off: nothing is sent (air-gapped installs).</p>
      <label class="fl" for="adv-priv">Private packages, never sent</label><textarea id="adv-priv" rows="2" spellcheck="false" placeholder="github.com/prism, @prism/*, com.prism:*"></textarea>
      <p class="hint">Patterns, comma-separated or one a line, like GOPRIVATE. Dependencies from private registries, git or local paths are never sent anyway.</p>
      <label class="fl" for="adv-slack">Slack channel for new critical and high advisories</label><div class="adm-row"><input id="adv-slack" spellcheck="false" placeholder="C0123456789"><button class="btn" type="submit">Save</button><button class="btn quiet" type="button" id="adv-slack-off" hidden>Turn off Slack alerts</button></div>
      <p class="hint adv-slack-h"></p><p class="err" role="alert" hidden></p></form>
      <div class="adm adv-sched" id="adv-sched" hidden></div></div>`,
    )}
    </div>`;
  wireCards(box);
  const fadv = $('#f-adv', box);
  api('/api/advisories/settings', { quiet: true }).then((x) => {
    if (!fadv.isConnected) return;
    $('#adv-priv', fadv).value = (x.private || []).join('\n'); $('#adv-slack', fadv).value = x.slack_channel || '';
    advSt(x.repos_on, x.repos, x.slack_channel);
    $('.adv-slack-h', fadv).textContent = x.slack_ready ? 'Invite prism’s Slack app to the channel. Empty: no Slack message.' : 'Connect Slack in Settings → Integrations first.';
    fadv.hidden = false;
    adminAdvisorySchedule($('#adv-sched', box));
  }, () => {});
  // the card's header: its state, and the switch beside it
  function advSt(on, all, ch) {
    const st = $('[data-adv-st]', box);
    if (st) st.innerHTML = `<span class="dot ${on ? 'green' : ''}"></span>${all ? `On for ${on} of ${all} ${all === 1 ? 'repository' : 'repositories'}` : 'No repositories yet'}${ch ? ' · Slack alerts on' : ''}`;
    const off = $('#adv-slack-off', box);
    if (off) off.hidden = !ch;
  }
  const saveAdv = async (e, what) => {
    e?.preventDefault();
    const err = $('.err', fadv);
    err.hidden = true;
    const body = { private: $('#adv-priv', fadv).value.split('\n'), slack_channel: $('#adv-slack', fadv).value.trim() };
    try {
      const x = await busy($('[type="submit"]', fadv), 'Saving…', api('/api/advisories/settings', { method: 'PUT', body }));
      advSt(x.repos_on, x.repos, x.slack_channel);
      toast(what === 'slack' ? 'Slack alerts for advisories are off' : 'Advisory settings saved');
    } catch (x) { err.textContent = x.message; err.hidden = false; toast(x.message, true); }
  };
  fadv.onsubmit = saveAdv;
  $('#adv-slack-off', box).onclick = () => { $('#adv-slack', fadv).value = ''; saveAdv(null, 'slack'); };
  const fa = $('#f-radd', box);
  const ra = { busy: true, repos: [], added: new Set(rs.map((r) => r.repo.toLowerCase())) }, rai = $('#r-add', fa);
  mcWire(rai, () => ra, raRows);
  rai.addEventListener('input', () => { if (ra.repos.some((r) => r.repo === rai.value)) $('[type="submit"]', fa).focus(); }); // picked from the list
  (RA_CACHE.at > Date.now() - 120000 ? Promise.resolve(RA_CACHE.v) : api('/api/setup/github/repos', { quiet: true }).then((v) => (RA_CACHE.v = v, RA_CACHE.at = Date.now(), v)))
    .then((v) => { Object.assign(ra, { busy: false, repos: v.repos || [], more: v.more, app: v.app }); $('.ra-src', fa).textContent = `${(v.repos || []).length}${v.more ? '+' : ''} available · where the GitHub App is installed`; rai._mc(); },
      (x) => { Object.assign(ra, { busy: false, err: `Couldn’t list the repositories prism can read: ${x.message}` }); rai._mc(); });
  fa.onsubmit = async (e) => {
    e.preventDefault();
    const err = $('.err', fa), v = $('#r-add', fa).value.trim();
    if (!v) { err.textContent = 'Enter a repository.'; err.hidden = false; return; }
    err.hidden = true;
    try { const out = await busy($('[type="submit"]', fa), 'Checking access…', api('/api/repos', { method: 'POST', body: { repo: v, index: $('#r-ix', fa).checked } })); const added = out.find?.((x) => !rs.some((y) => y.repo === x.repo))?.repo; if (added) { repoUI.open.add(added); repoUI.q = ''; } toast('Repository added'); adminRepos(added); refreshNotices(); } catch (x) { err.textContent = x.message; err.hidden = false; }
  };
  if (!rs.length) return;
  const matches = () => { const q = repoUI.q.trim().toLowerCase(); return q ? rs.filter((r) => r.repo.toLowerCase().includes(q) || (r.role || '').toLowerCase().includes(q)) : rs; };
  if (focus) { const i = matches().findIndex((r) => r.repo === focus); if (i < 0) repoUI.q = ''; repoUI.open.add(focus); repoUI.page = Math.floor(Math.max(0, matches().findIndex((r) => r.repo === focus)) / REPO_PAGE); }
  const draw = () => {
    const m = matches(), pages = Math.max(1, Math.ceil(m.length / REPO_PAGE));
    repoUI.page = Math.min(repoUI.page, pages - 1);
    const shown = m.slice(repoUI.page * REPO_PAGE, (repoUI.page + 1) * REPO_PAGE);
    $('#r-list', box).innerHTML = shown.length ? shown.map(card).join('') : '<p class="muted">No repository matches.</p>';
    $$('#r-list .rcard', box).forEach((d) => {
      const r = rs.find((x) => x.repo === d.dataset.repo);
      if (d.open) wire(d, r);
      d.ontoggle = () => { if (d.open) { repoUI.open.add(r.repo); wire(d, r); } else repoUI.open.delete(r.repo); };
    });
    $('.rc-pg', box).innerHTML = pages > 1 ? `<button class="btn quiet sm" type="button" data-pg="-1"${repoUI.page ? '' : ' disabled'}>Previous</button>
      <span class="muted">${num(repoUI.page * REPO_PAGE + 1)}–${num(repoUI.page * REPO_PAGE + shown.length)} of ${num(m.length)}</span>
      <button class="btn quiet sm" type="button" data-pg="1"${repoUI.page < pages - 1 ? '' : ' disabled'}>Next</button>` : '';
    $$('[data-pg]', box).forEach((b) => (b.onclick = () => { repoUI.page += +b.dataset.pg; draw(); $('#r-q', box).scrollIntoView({ block: 'nearest' }); }));
  };
  $('#r-q', box).oninput = (e) => { repoUI.q = e.target.value; repoUI.page = 0; draw(); };
  $('#r-exp', box).onclick = () => $$('#r-list .rcard', box).forEach((d) => (d.open = true));
  $('#r-col', box).onclick = () => $$('#r-list .rcard', box).forEach((d) => (d.open = false));
  draw();
  if (focus) $(`.rcard[data-repo="${CSS.escape(focus)}"]`, box)?.scrollIntoView({ block: 'start' });
}

// ----- model providers: the choices, the live check and its result rows. Settings and setup share them. -----
// [id, name, one line]: the short line is what the provider select shows, whatever the server's longer hint says
const PROVIDERS = [
  ['claudecode', 'Claude Code', 'The claude CLI, with a Claude subscription or Anthropic key'],
  ['anthropic', 'Anthropic API', 'Claude models with an API key, billed per token'],
  ['openai', 'OpenAI', 'GPT, or Azure OpenAI, OpenRouter, vLLM, LM Studio'],
  ['ollama', 'Ollama', 'Open models on your own hardware, no per-token cost'],
  ['litellm', 'LiteLLM', '100+ providers: Gemini, Bedrock, Vertex, Mistral…'],
];
const PROV_HINT = Object.fromEntries(PROVIDERS.map(([id, , h]) => [id, h]));
const provChoices = (v) => (v?.provider?.choices?.length ? v.provider.choices.map((c) => [c.id, c.label, PROV_HINT[c.id] || c.hint]) : PROVIDERS);
// the providers' marks, monochrome in currentColor so they follow the theme. Claude, Anthropic, OpenAI and Ollama are
// Simple Icons 16.40.0 (https://simpleicons.org, CC0 1.0). LiteLLM isn't there: a plain train, after its 🚅 mark.
const pmark = (d) => `<svg viewBox="0 0 24 24" width="20" height="20" fill="currentColor" aria-hidden="true" focusable="false"><path d="${d}"/></svg>`;
const PROV_LOGO = {
  claudecode: pmark('m4.7144 15.9555 4.7174-2.6471.079-.2307-.079-.1275h-.2307l-.7893-.0486-2.6956-.0729-2.3375-.0971-2.2646-.1214-.5707-.1215-.5343-.7042.0546-.3522.4797-.3218.686.0608 1.5179.1032 2.2767.1578 1.6514.0972 2.4468.255h.3886l.0546-.1579-.1336-.0971-.1032-.0972L6.973 9.8356l-2.55-1.6879-1.3356-.9714-.7225-.4918-.3643-.4614-.1578-1.0078.6557-.7225.8803.0607.2246.0607.8925.686 1.9064 1.4754 2.4893 1.8336.3643.3035.1457-.1032.0182-.0728-.164-.2733-1.3539-2.4467-1.445-2.4893-.6435-1.032-.17-.6194c-.0607-.255-.1032-.4674-.1032-.7285L6.287.1335 6.6997 0l.9957.1336.419.3642.6192 1.4147 1.0018 2.2282 1.5543 3.0296.4553.8985.2429.8318.091.255h.1579v-.1457l.1275-1.706.2368-2.0947.2307-2.6957.0789-.7589.3764-.9107.7468-.4918.5828.2793.4797.686-.0668.4433-.2853 1.8517-.5586 2.9021-.3643 1.9429h.2125l.2429-.2429.9835-1.3053 1.6514-2.0643.7286-.8196.85-.9046.5464-.4311h1.0321l.759 1.1293-.34 1.1657-1.0625 1.3478-.8804 1.1414-1.2628 1.7-.7893 1.36.0729.1093.1882-.0183 2.8535-.607 1.5421-.2794 1.8396-.3157.8318.3886.091.3946-.3278.8075-1.967.4857-2.3072.4614-3.4364.8136-.0425.0304.0486.0607 1.5482.1457.6618.0364h1.621l3.0175.2247.7892.522.4736.6376-.079.4857-1.2142.6193-1.6393-.3886-3.825-.9107-1.3113-.3279h-.1822v.1093l1.0929 1.0686 2.0035 1.8092 2.5075 2.3314.1275.5768-.3218.4554-.34-.0486-2.2039-1.6575-.85-.7468-1.9246-1.621h-.1275v.17l.4432.6496 2.3436 3.5214.1214 1.0807-.17.3521-.6071.2125-.6679-.1214-1.3721-1.9246L14.38 17.959l-1.1414-1.9428-.1397.079-.674 7.2552-.3156.3703-.7286.2793-.6071-.4614-.3218-.7468.3218-1.4753.3886-1.9246.3157-1.53.2853-1.9004.17-.6314-.0121-.0425-.1397.0182-1.4328 1.9672-2.1796 2.9446-1.7243 1.8456-.4128.164-.7164-.3704.0667-.6618.4008-.5889 2.386-3.0357 1.4389-1.882.929-1.0868-.0062-.1579h-.0546l-6.3385 4.1164-1.1293.1457-.4857-.4554.0608-.7467.2307-.2429 1.9064-1.3114Z'),
  anthropic: pmark('M17.3041 3.541h-3.6718l6.696 16.918H24Zm-10.6082 0L0 20.459h3.7442l1.3693-3.5527h7.0052l1.3693 3.5528h3.7442L10.5363 3.5409Zm-.3712 10.2232 2.2914-5.9456 2.2914 5.9456Z'),
  openai: pmark('M22.2819 9.8211a5.9847 5.9847 0 0 0-.5157-4.9108 6.0462 6.0462 0 0 0-6.5098-2.9A6.0651 6.0651 0 0 0 4.9807 4.1818a5.9847 5.9847 0 0 0-3.9977 2.9 6.0462 6.0462 0 0 0 .7427 7.0966 5.98 5.98 0 0 0 .511 4.9107 6.051 6.051 0 0 0 6.5146 2.9001A5.9847 5.9847 0 0 0 13.2599 24a6.0557 6.0557 0 0 0 5.7718-4.2058 5.9894 5.9894 0 0 0 3.9977-2.9001 6.0557 6.0557 0 0 0-.7475-7.0729zm-9.022 12.6081a4.4755 4.4755 0 0 1-2.8764-1.0408l.1419-.0804 4.7783-2.7582a.7948.7948 0 0 0 .3927-.6813v-6.7369l2.02 1.1686a.071.071 0 0 1 .038.052v5.5826a4.504 4.504 0 0 1-4.4945 4.4944zm-9.6607-4.1254a4.4708 4.4708 0 0 1-.5346-3.0137l.142.0852 4.783 2.7582a.7712.7712 0 0 0 .7806 0l5.8428-3.3685v2.3324a.0804.0804 0 0 1-.0332.0615L9.74 19.9502a4.4992 4.4992 0 0 1-6.1408-1.6464zM2.3408 7.8956a4.485 4.485 0 0 1 2.3655-1.9728V11.6a.7664.7664 0 0 0 .3879.6765l5.8144 3.3543-2.0201 1.1685a.0757.0757 0 0 1-.071 0l-4.8303-2.7865A4.504 4.504 0 0 1 2.3408 7.872zm16.5963 3.8558L13.1038 8.364 15.1192 7.2a.0757.0757 0 0 1 .071 0l4.8303 2.7913a4.4944 4.4944 0 0 1-.6765 8.1042v-5.6772a.79.79 0 0 0-.407-.667zm2.0107-3.0231l-.142-.0852-4.7735-2.7818a.7759.7759 0 0 0-.7854 0L9.409 9.2297V6.8974a.0662.0662 0 0 1 .0284-.0615l4.8303-2.7866a4.4992 4.4992 0 0 1 6.6802 4.66zM8.3065 12.863l-2.02-1.1638a.0804.0804 0 0 1-.038-.0567V6.0742a4.4992 4.4992 0 0 1 7.3757-3.4537l-.142.0805L8.704 5.459a.7948.7948 0 0 0-.3927.6813zm1.0976-2.3654l2.602-1.4998 2.6069 1.4998v2.9994l-2.5974 1.4997-2.6067-1.4997Z'),
  ollama: pmark('M16.361 10.26a.894.894 0 0 0-.558.47l-.072.148.001.207c0 .193.004.217.059.353.076.193.152.312.291.448.24.238.51.3.872.205a.86.86 0 0 0 .517-.436.752.752 0 0 0 .08-.498c-.064-.453-.33-.782-.724-.897a1.06 1.06 0 0 0-.466 0zm-9.203.005c-.305.096-.533.32-.65.639a1.187 1.187 0 0 0-.06.52c.057.309.31.59.598.667.362.095.632.033.872-.205.14-.136.215-.255.291-.448.055-.136.059-.16.059-.353l.001-.207-.072-.148a.894.894 0 0 0-.565-.472 1.02 1.02 0 0 0-.474.007Zm4.184 2c-.131.071-.223.25-.195.383.031.143.157.288.353.407.105.063.112.072.117.136.004.038-.01.146-.029.243-.02.094-.036.194-.036.222.002.074.07.195.143.253.064.052.076.054.255.059.164.005.198.001.264-.03.169-.082.212-.234.15-.525-.052-.243-.042-.28.087-.355.137-.08.281-.219.324-.314a.365.365 0 0 0-.175-.48.394.394 0 0 0-.181-.033c-.126 0-.207.03-.355.124l-.085.053-.053-.032c-.219-.13-.259-.145-.391-.143a.396.396 0 0 0-.193.032zm.39-2.195c-.373.036-.475.05-.654.086-.291.06-.68.195-.951.328-.94.46-1.589 1.226-1.787 2.114-.04.176-.045.234-.045.53 0 .294.005.357.043.524.264 1.16 1.332 2.017 2.714 2.173.3.033 1.596.033 1.896 0 1.11-.125 2.064-.727 2.493-1.571.114-.226.169-.372.22-.602.039-.167.044-.23.044-.523 0-.297-.005-.355-.045-.531-.288-1.29-1.539-2.304-3.072-2.497a6.873 6.873 0 0 0-.855-.031zm.645.937a3.283 3.283 0 0 1 1.44.514c.223.148.537.458.671.662.166.251.26.508.303.82.02.143.01.251-.043.482-.08.345-.332.705-.672.957a3.115 3.115 0 0 1-.689.348c-.382.122-.632.144-1.525.138-.582-.006-.686-.01-.853-.042-.57-.107-1.022-.334-1.35-.68-.264-.28-.385-.535-.45-.946-.03-.192.025-.509.137-.776.136-.326.488-.73.836-.963.403-.269.934-.46 1.422-.512.187-.02.586-.02.773-.002zm-5.503-11a1.653 1.653 0 0 0-.683.298C5.617.74 5.173 1.666 4.985 2.819c-.07.436-.119 1.04-.119 1.503 0 .544.064 1.24.155 1.721.02.107.031.202.023.208a8.12 8.12 0 0 1-.187.152 5.324 5.324 0 0 0-.949 1.02 5.49 5.49 0 0 0-.94 2.339 6.625 6.625 0 0 0-.023 1.357c.091.78.325 1.438.727 2.04l.13.195-.037.064c-.269.452-.498 1.105-.605 1.732-.084.496-.095.629-.095 1.294 0 .67.009.803.088 1.266.095.555.288 1.143.503 1.534.071.128.243.393.264.407.007.003-.014.067-.046.141a7.405 7.405 0 0 0-.548 1.873c-.062.417-.071.552-.071.991 0 .56.031.832.148 1.279L3.42 24h1.478l-.05-.091c-.297-.552-.325-1.575-.068-2.597.117-.472.25-.819.498-1.296l.148-.29v-.177c0-.165-.003-.184-.057-.293a.915.915 0 0 0-.194-.25 1.74 1.74 0 0 1-.385-.543c-.424-.92-.506-2.286-.208-3.451.124-.486.329-.918.544-1.154a.787.787 0 0 0 .223-.531c0-.195-.07-.355-.224-.522a3.136 3.136 0 0 1-.817-1.729c-.14-.96.114-2.005.69-2.834.563-.814 1.353-1.336 2.237-1.475.199-.033.57-.028.776.01.226.04.367.028.512-.041.179-.085.268-.19.374-.431.093-.215.165-.333.36-.576.234-.29.46-.489.822-.729.413-.27.884-.467 1.352-.561.17-.035.25-.04.569-.04.319 0 .398.005.569.04a4.07 4.07 0 0 1 1.914.997c.117.109.398.457.488.602.034.057.095.177.132.267.105.241.195.346.374.43.14.068.286.082.503.045.343-.058.607-.053.943.016 1.144.23 2.14 1.173 2.581 2.437.385 1.108.276 2.267-.296 3.153-.097.15-.193.27-.333.419-.301.322-.301.722-.001 1.053.493.539.801 1.866.708 3.036-.062.772-.26 1.463-.533 1.854a2.096 2.096 0 0 1-.224.258.916.916 0 0 0-.194.25c-.054.109-.057.128-.057.293v.178l.148.29c.248.476.38.823.498 1.295.253 1.008.231 2.01-.059 2.581a.845.845 0 0 0-.044.098c0 .006.329.009.732.009h.73l.02-.074.036-.134c.019-.076.057-.3.088-.516.029-.217.029-1.016 0-1.258-.11-.875-.295-1.57-.597-2.226-.032-.074-.053-.138-.046-.141.008-.005.057-.074.108-.152.376-.569.607-1.284.724-2.228.031-.26.031-1.378 0-1.628-.083-.645-.182-1.082-.348-1.525a6.083 6.083 0 0 0-.329-.7l-.038-.064.131-.194c.402-.604.636-1.262.727-2.04a6.625 6.625 0 0 0-.024-1.358 5.512 5.512 0 0 0-.939-2.339 5.325 5.325 0 0 0-.95-1.02 8.097 8.097 0 0 1-.186-.152.692.692 0 0 1 .023-.208c.208-1.087.201-2.443-.017-3.503-.19-.924-.535-1.658-.98-2.082-.354-.338-.716-.482-1.15-.455-.996.059-1.8 1.205-2.116 3.01a6.805 6.805 0 0 0-.097.726c0 .036-.007.066-.015.066a.96.96 0 0 1-.149-.078A4.857 4.857 0 0 0 12 3.03c-.832 0-1.687.243-2.456.698a.958.958 0 0 1-.148.078c-.008 0-.015-.03-.015-.066a6.71 6.71 0 0 0-.097-.725C8.997 1.392 8.337.319 7.46.048a2.096 2.096 0 0 0-.585-.041Zm.293 1.402c.248.197.523.759.682 1.388.03.113.06.244.069.292.007.047.026.152.041.233.067.365.098.76.102 1.24l.002.475-.12.175-.118.178h-.278c-.324 0-.646.041-.954.124l-.238.06c-.033.007-.038-.003-.057-.144a8.438 8.438 0 0 1 .016-2.323c.124-.788.413-1.501.696-1.711.067-.05.079-.049.157.013zm9.825-.012c.17.126.358.46.498.888.28.854.36 2.028.212 3.145-.019.14-.024.151-.057.144l-.238-.06a3.693 3.693 0 0 0-.954-.124h-.278l-.119-.178-.119-.175.002-.474c.004-.669.066-1.19.214-1.772.157-.623.434-1.185.68-1.382.078-.062.09-.063.159-.012z'),
  litellm: '<svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false"><path d="M12 2.5c-4.2 0-7 2.6-7 6.6v5.4a3 3 0 0 0 3 3h8a3 3 0 0 0 3-3V9.1c0-4-2.8-6.6-7-6.6Z"/><path d="M5.4 9.8c4.2-1.4 9-1.4 13.2 0M8.6 17.5 6.5 21.5M15.4 17.5l2.1 4M7.6 19.6h8.8"/><circle cx="8.6" cy="13.6" r=".9" fill="currentColor" stroke="none"/><circle cx="15.4" cy="13.6" r=".9" fill="currentColor" stroke="none"/></svg>',
  other: '<svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" aria-hidden="true" focusable="false"><rect x="4" y="4" width="16" height="16" rx="3"/><path d="M9 9h6v6H9z"/></svg>',
};
const provOpts = (choices, act) => choices.map(([id, label, hint]) => ({ id, label, hint, logo: PROV_LOGO[id] || PROV_LOGO.other, dot: id === act ? 'green' : '', note: id === act ? 'in use' : '' }));

// a select with logos: a button that opens a listbox. opts [{id, label, hint, logo, dot, note}]. ddHTML draws it
// (base names its ids, aria says what it picks), ddWire makes it work and calls onPick(id) when the choice changes.
// The model provider is chosen with it, in Settings and in setup.
const ddFace = (o) => `<span class="dd-f"><span class="dd-logo">${o.logo || ''}</span><span class="dd-t"><span class="dd-n"><b>${esc(o.label)}</b>${o.dot ? `<span class="dot ${o.dot}" title="${esc(cap(o.note || ''))}" aria-hidden="true"></span>` : ''}${o.note ? `<span class="sr">, ${esc(o.note)}</span>` : ''}</span><span class="dd-h">${esc(o.hint || '')}</span></span></span>`;
function ddHTML(base, aria, opts, value) {
  const cur = opts.find((o) => o.id === value) || opts[0];
  return `<div class="dd" id="${base}" data-v="${esc(cur.id)}">
    <button type="button" class="dd-b" id="${base}-b" aria-haspopup="listbox" aria-expanded="false" aria-controls="${base}-l" aria-label="${esc(`${aria}: ${cur.label}`)}" data-aria="${esc(aria)}">${ddFace(cur)}${ICON.chev}</button>
    <div class="dd-l" id="${base}-l" role="listbox" popover aria-label="${esc(aria)}">${opts.map((o) => `<div role="option" id="${base}-o-${esc(o.id)}" data-v="${esc(o.id)}" data-l="${esc(o.label)}" aria-selected="${o.id === cur.id}" tabindex="-1">${ddFace(o)}<span class="dd-ck">${ICON.check}</span></div>`).join('')}</div></div>`;
}
// places a listbox popover l under its anchor b, or over it when there is more room above; as wide as b, at least
// 300px. On opening (fit), when it fits neither way, the page scrolls up as far as it can (b stays on screen) to show
// it whole.
function popPlace(b, l, fit) {
  let r = b.getBoundingClientRect();
  const vw = document.documentElement.clientWidth, w = Math.min(Math.max(r.width, 300), vw - 16);
  l.style.width = `${w}px`;
  l.style.maxHeight = '';
  const h = l.offsetHeight;
  const topH = $('.top')?.getBoundingClientRect().bottom || 0; // the sticky bar: the field must stay below it
  if (fit === true && h > innerHeight - r.bottom - 12 && h > r.top - topH - 12) {
    const by = Math.min(h - (innerHeight - r.bottom - 12), document.scrollingElement.scrollHeight - innerHeight - scrollY, r.top - topH - 12);
    if (by > 0) { scrollBy({ top: by, behavior: 'instant' }); r = b.getBoundingClientRect(); }
  }
  const below = innerHeight - r.bottom - 12, above = r.top - topH - 12, up = h > below && above > below;
  const cap = parseFloat(getComputedStyle(l).maxHeight) || Infinity; // a list's own CSS cap, if it has one
  const room = Math.min(cap, Math.max(160, up ? above : below));
  l.style.maxHeight = `${room}px`;
  l.style.left = `${Math.max(8, Math.min(r.left, vw - w - 8)) + scrollX}px`;
  l.style.top = `${(up ? r.top - Math.min(h, room) - 4 : r.bottom + 4) + scrollY}px`;
}
function ddWire(dd, onPick) {
  if (!dd) return;
  const b = $('.dd-b', dd), l = $('.dd-l', dd), opts = () => $$('[role="option"]', l);
  let closedAt = 0, typed = '', typedAt = 0;
  const isOpen = () => l.matches(':popover-open');
  const selIdx = () => opts().findIndex((o) => o.getAttribute('aria-selected') === 'true');
  const place = (fit) => popPlace(b, l, fit);
  // type-ahead: letters typed together match the start of a name; the same letter again (or one that the letters
  // before it don't go on with) goes to the next name starting with it
  const match = (ch, i) => {
    const now = Date.now(), os = opts(), n = os.length, c = ch.toLowerCase();
    typed = now - typedAt < 700 ? typed + c : c;
    typedAt = now;
    const find = (q, start) => { for (let j = 0; j < n; j++) { const o = os[(start + j) % n]; if (o.dataset.l.toLowerCase().startsWith(q)) return o; } return null; };
    const same = [...typed].every((x) => x === c);
    return (!same && find(typed, Math.max(i, 0))) || ((typed = c), find(c, i + 1));
  };
  const show = (o) => { if (!o) return; o.focus({ preventScroll: true }); o.scrollIntoView({ block: 'nearest' }); };
  const open = (to) => {
    if (isOpen()) return;
    l.showPopover();
    place(true);
    b.setAttribute('aria-expanded', 'true');
    addEventListener('resize', place);
    show(to || opts()[Math.max(0, selIdx())]);
  };
  const close = () => { b.focus(); if (isOpen()) l.hidePopover(); };
  l.addEventListener('beforetoggle', (e) => { if (e.newState === 'closed') closedAt = Date.now(); }); // at once: before the click that closed it
  l.addEventListener('toggle', (e) => {
    if (e.newState !== 'closed') return;
    b.setAttribute('aria-expanded', 'false');
    removeEventListener('resize', place);
    const ae = document.activeElement;
    if ((!ae || ae === document.body || l.contains(ae)) && b.isConnected) b.focus(); // Escape, or a click on nothing: back to the button
  });
  const pick = (o) => {
    const v = o.dataset.v, prev = dd.dataset.v;
    opts().forEach((x) => x.setAttribute('aria-selected', String(x === o)));
    $('.dd-f', b).replaceWith($('.dd-f', o).cloneNode(true));
    b.setAttribute('aria-label', `${b.dataset.aria}: ${o.dataset.l}`);
    dd.dataset.v = v;
    close();
    if (v !== prev) onPick(v);
  };
  b.onclick = () => { if (isOpen()) close(); else if (Date.now() - closedAt > 300) open(); }; // the click that just closed it doesn't open it again
  b.onkeydown = (e) => {
    const k = e.key;
    if (e.metaKey || e.ctrlKey || e.altKey) return;
    if (k === 'ArrowDown' || k === 'ArrowUp') { e.preventDefault(); open(); }
    else if (k.length === 1 && k !== ' ') { e.preventDefault(); e.stopPropagation(); open(match(k, selIdx())); } // a letter: type-ahead, not a page shortcut
  };
  l.onkeydown = (e) => {
    const os = opts(), i = os.indexOf(document.activeElement), k = e.key;
    let to = null;
    if (k === 'Tab') { close(); return; } // Tab goes on from the button
    if (e.metaKey || e.ctrlKey || e.altKey) return;
    e.stopPropagation(); // the listbox has the keys: no page shortcut, and Enter doesn't move setup on
    if (k === 'ArrowDown') to = os[Math.min(os.length - 1, i + 1)];
    else if (k === 'ArrowUp') to = os[Math.max(0, i - 1)];
    else if (k === 'Home' || k === 'PageUp') to = os[0];
    else if (k === 'End' || k === 'PageDown') to = os[os.length - 1];
    else if (k === 'Enter' || k === ' ') { e.preventDefault(); if (os[i]) pick(os[i]); return; }
    else if (k === 'Escape') { e.preventDefault(); close(); return; }
    else if (k.length === 1) to = match(k, i);
    else return;
    e.preventDefault();
    show(to);
  };
  l.onclick = (e) => { const o = e.target.closest('[role="option"]'); if (o) pick(o); };
  l.onpointermove = (e) => { const o = e.target.closest('[role="option"]'); if (o && o !== document.activeElement) o.focus({ preventScroll: true }); };
}
// ----- a model field: an input that is also a list of the models (an editable combobox), in Settings and setup. The
// list: the provider's suggestions, then the models its check found on the host or account. "Default" marks what an
// empty field means, and picking it empties the field. Typing filters the list; text that matches nothing is kept
// ("Use …"), since any model id can be typed. mcWire(input, src): src() gives { def, sugg, found, foundLabel }, read
// each time the list is drawn; input._mc() draws it again when the models change while it is open.
const mcHTML = (id, label, value, ph) => `<div class="mc"><input id="${id}" class="mono mc-i" role="combobox" aria-autocomplete="list" aria-expanded="false" aria-controls="${id}-l" spellcheck="false" autocomplete="off" value="${esc(value)}" placeholder="${esc(ph)}"><button type="button" class="mc-b" tabindex="-1" aria-label="Show the models">${ICON.chev}</button><div class="dd-l mc-l" id="${id}-l" role="listbox" popover="manual" aria-label="${esc(label)}"></div></div>`;
// Ollama names "qwen3" and "qwen3:latest" the same model
const sameModel = (a, b) => !!a && !!b && (a === b || `${a}:latest` === b || `${b}:latest` === a);
// what provider p's model fields list: its suggestions (GET /api/settings), what its check c found, and def, what an
// empty field means
const mcSrc = (v, p, c, def) => ({
  def,
  sugg: v?.model_choices_by?.[p] || (p === v?.provider?.name ? v?.model_choices : null) || [],
  found: c?.provider === p ? c.models || [] : [],
  foundLabel: p === 'ollama' ? 'Pulled on this host' : p === 'litellm' ? 'On the proxy' : p === 'claudecode' ? 'Claude Code' : `Listed by ${provName(p)}`,
});
const mcRows = (s, q, cur, lid) => {
  const ql = q.trim().toLowerCase(), hit = (m) => !ql || m.id.toLowerCase().includes(ql) || (m.label || '').toLowerCase().includes(ql);
  const found = s.found || [], sugg = (s.sugg || []).map((m) => ({ ...found.find((f) => sameModel(f.id, m.id)), ...m }));
  const rest = found.filter((f) => !sugg.some((m) => sameModel(f.id, m.id)));
  if (s.def && !sugg.some((m) => sameModel(m.id, s.def)) && !rest.some((m) => sameModel(m.id, s.def))) sugg.unshift({ id: s.def });
  let n = 0;
  const row = (m) => {
    const isDef = sameModel(m.id, s.def), sel = cur ? sameModel(m.id, cur) : isDef, sub = m.hint || m.detail || '';
    const tags = (isDef ? '<span class="mc-tag def">Default</span>' : '') + (m.tools === false ? '<span class="mc-tag warn">Can’t call tools</span>' : m.tools === true ? '<span class="mc-tag">Calls tools</span>' : '');
    return `<div role="option" id="${lid}-${n++}" data-v="${esc(isDef ? '' : m.id)}" aria-selected="${sel}"><span class="dd-t"><span class="dd-n"><b>${esc(m.id)}</b>${m.label && m.label !== m.id ? `<span class="mc-lb">${esc(m.label)}</span>` : ''}${tags}</span>${sub ? `<span class="dd-h">${esc(sub)}</span>` : ''}</span><span class="dd-ck">${ICON.check}</span></div>`;
  };
  const groups = [['Suggested', sugg.filter(hit)], [s.foundLabel, rest.filter(hit)]].filter(([, ms]) => ms.length);
  const named = rest.length > 0 && sugg.length > 0; // a heading only when both kinds are there
  let html = groups.map(([g, ms], k) => (named ? `<div role="group" aria-labelledby="${lid}-g${k}"><div class="mc-g" id="${lid}-g${k}" role="presentation">${esc(g)}</div>${ms.map(row).join('')}</div>` : ms.map(row).join(''))).join('');
  const t = q.trim();
  if (t && ![...sugg, ...rest].some((m) => m.id === t)) html += `<div role="option" id="${lid}-${n++}" data-v="${esc(t)}" aria-selected="${cur === t}"><span class="dd-t"><span class="dd-n">Use <b>${esc(t)}</b></span><span class="dd-h">A model id that isn’t listed</span></span><span class="dd-ck">${ICON.check}</span></div>`;
  return html || `<div class="mc-note">${s.busy ? 'Looking for models…' : 'No models listed. Type a model id.'}</div>`;
};
function mcWire(i, src, rows = mcRows) {
  if (!i) return;
  const w = i.parentElement, l = $('.mc-l', w), tb = $('.mc-b', w);
  let q = '', act = -1, picking = false;
  const isOpen = () => l.matches(':popover-open'), opts = () => $$('[role="option"]', l);
  const re = () => popPlace(w, l);
  const mark = (n) => {
    const os = opts();
    act = n;
    os.forEach((o, k) => o.classList.toggle('act', k === n));
    if (os[n]) { i.setAttribute('aria-activedescendant', os[n].id); os[n].scrollIntoView({ block: 'nearest' }); } else i.removeAttribute('aria-activedescendant');
  };
  const paint = () => { l.innerHTML = rows(src(), q, i.value.trim(), l.id); mark(-1); if (isOpen()) re(); };
  const open = (filter) => {
    q = filter;
    const was = isOpen();
    if (!was) { l.showPopover(); i.setAttribute('aria-expanded', 'true'); addEventListener('resize', re); }
    paint();
    if (!was) popPlace(w, l, true);
  };
  const close = () => { if (isOpen()) l.hidePopover(); i.setAttribute('aria-expanded', 'false'); mark(-1); removeEventListener('resize', re); };
  const pick = (o) => {
    if (o.getAttribute('aria-disabled') === 'true') return;
    i.value = o.dataset.v;
    close();
    picking = true;
    i.dispatchEvent(new Event('input', { bubbles: true })); // the form's own input handlers (unsaved changes)
    picking = false;
  };
  i._mc = () => { if (isOpen()) paint(); };
  i.addEventListener('input', () => { if (!picking && document.activeElement === i) open(i.value); }); // typed, not set by a script
  i.addEventListener('click', () => { if (!isOpen()) open(''); });
  i.addEventListener('blur', close);
  i.addEventListener('keydown', (e) => {
    const k = e.key;
    if (e.metaKey || e.ctrlKey) return;
    if (k === 'ArrowDown' || k === 'ArrowUp') {
      e.preventDefault();
      if (!isOpen()) { open(''); if (e.altKey) return; const os = opts(), s = os.findIndex((o) => o.getAttribute('aria-selected') === 'true'); mark(s >= 0 ? s : k === 'ArrowDown' ? 0 : os.length - 1); return; }
      const n = opts().length;
      mark(k === 'ArrowDown' ? Math.min(n - 1, act + 1) : Math.max(0, act - 1));
    } else if ((k === 'PageUp' || k === 'PageDown') && isOpen()) { e.preventDefault(); mark(k === 'PageUp' ? 0 : opts().length - 1); }
    else if (k === 'Enter' && isOpen()) { e.preventDefault(); e.stopPropagation(); const o = opts()[act]; if (o) pick(o); else close(); } // Enter takes the text as typed
    else if (k === 'Escape' && isOpen()) { e.preventDefault(); e.stopPropagation(); close(); }
    else if (k === 'Tab') close();
  });
  tb.onpointerdown = (e) => e.preventDefault(); // the input keeps the focus
  tb.onclick = () => { if (isOpen()) close(); else { i.focus(); open(''); } };
  l.onpointerdown = (e) => e.preventDefault();
  l.onclick = (e) => { const o = e.target.closest('[role="option"]'); if (o) pick(o); };
  l.onpointermove = (e) => { const o = e.target.closest('[role="option"]'); const n = opts().indexOf(o); if (o && n !== act) mark(n); };
}
// The add-repository picker: the repositories prism's GitHub App is installed on, most recently pushed first, filtered as you type; ones already added are marked and not offered.
const RA_MAX = 60, RA_CACHE = { at: 0, v: null };
const raRows = (s, q, cur, lid) => {
  if (s.busy) return '<div class="mc-note">Loading the repositories prism can read…</div>';
  if (s.err) return `<div class="mc-note">${esc(s.err)}</div>`;
  const ql = q.trim().toLowerCase().replace(/^https?:\/\/github\.com\//, '').replace(/\.git$|\/+$/g, '');
  const hit = (r) => !ql || r.repo.toLowerCase().includes(ql) || (r.description || '').toLowerCase().includes(ql);
  const all = s.repos.filter(hit), shown = all.slice(0, RA_MAX);
  let n = 0;
  const html = shown.map((r) => {
    const added = s.added.has(r.repo.toLowerCase());
    return `<div role="option" id="${lid}-${n++}" data-v="${esc(r.repo)}" aria-selected="false"${added ? ' aria-disabled="true"' : ''}><span class="dd-t"><span class="dd-n"><b>${esc(r.repo)}</b>${r.private ? '<span class="mc-tag">Private</span>' : ''}${added ? '<span class="mc-tag def">Added</span>' : ''}</span>${r.description || r.pushed_at ? `<span class="dd-h">${esc(r.description || '')}${r.description && r.pushed_at ? ' · ' : ''}${r.pushed_at ? `pushed ${esc(ago(r.pushed_at))}` : ''}</span>` : ''}</span></div>`;
  }).join('');
  const more = all.length > RA_MAX ? `<div class="mc-note">${all.length - RA_MAX} more: keep typing to narrow it down.</div>` : '';
  if (html) return html + more;
  return `<div class="mc-note">${ql ? `None of the repositories prism can read match “${esc(q.trim())}”. Is the GitHub App installed on it? You can still add it as owner/name.` : 'prism’s GitHub App isn’t installed on any repositories yet.'}</div>`;
};

// a line under the model fields: what the last look for models found, or why it found nothing
const mcStatus = (d) => {
  const c = d?.c;
  if (d?.busy) return ['busy', `${suSpin}<span>Looking for models…</span>`];
  if (!c || c.provider === 'claudecode') return ['', ''];
  const ms = c.models || [], tools = ms.filter((m) => m.tools === true).length, flagged = ms.some((m) => m.tools != null);
  if (ms.length) return [!c.ok && c.main && c.error ? 'warn' : 'ok', `${ms.length} ${ms.length === 1 ? 'model' : 'models'} found${c.host ? ` on <span class="mono">${esc(c.host)}</span>` : ''}${flagged ? `, ${tools} can call tools` : ''}. Open a model field to pick one.${!c.ok && c.main && c.error ? ` ${esc(sentence(c.error))}` : ''}`];
  if (!c.ok) return ['err', `Couldn’t list the models: ${esc(sentence(c.error || 'no answer'))}`];
  return ['info', c.provider === 'ollama' ? 'No models are pulled on this host yet.' : 'This endpoint doesn’t list its models: type the model ids.'];
};
const paintMcStatus = (el, d) => { if (!el) return; const [k, h] = mcStatus(d); el.dataset.kind = k; el.innerHTML = h; };
const provName = (id) => PROV_LABEL[id] || id;
const MODEL_ROLES = { main: ['Main model', 'Reviews, verifying risky findings, chat, indexing and dreaming.'], fast: ['Fast model', 'Verifying low-risk findings, the explainer, summaries and quick reviews.'] };
const KEY_ENV = { anthropic: 'ANTHROPIC_API_KEY', openai: 'OPENAI_API_KEY', litellm: 'LITELLM_API_KEY' };
// a key these providers can do without (a LiteLLM proxy without auth)
const KEY_OPTIONAL = { litellm: true };
// where each provider's keys come from, for the key hints
const KEY_HINT = { anthropic: 'Create one in the Claude Console under API keys.', openai: 'Create one in the OpenAI dashboard under API keys, or use your endpoint’s key.', litellm: 'The proxy’s master key or a virtual key. Leave it empty if the proxy has no auth.' };
// how runs are paid for with the active provider: local (Ollama), api, or what Claude Code signs in with
const billOf = (v) => ({ ollama: 'local', anthropic: 'api', openai: 'api', litellm: 'api' })[v.provider?.name] || v.claude?.billing || 'subscription';
// what Claude Code's check found (GET /api/setup/claude)
const claudeRows = (c) => {
  if (c.error) return suRow('err', 'Couldn’t check Claude Code', esc(sentence(c.error)));
  if (!c.found) return suRow('err', 'Claude Code isn’t installed on this machine', 'Install it, run <code>claude</code> once to sign in, then check again.', suCmd('npm install -g @anthropic-ai/claude-code'));
  const via = { settings: 'the token saved in prism', env: 'the token in prism’s environment', cli: 'this machine’s Claude login' }[c.source] || '';
  const signed = c.logged_in === true ? suRow('ok', `Signed in${c.account ? ` as ${esc(c.account)}` : ''}`, [c.plan && `${esc(cap(c.plan))} plan`, via && `using ${via}`].filter(Boolean).join(' · '))
    : c.logged_in === false ? suRow('err', 'Claude Code isn’t signed in', 'Run <code>claude</code> in a terminal on this machine and sign in, then check again. Or save a token below.')
    : suRow('warn', 'Couldn’t tell whether Claude Code is signed in', 'This version doesn’t say. Update Claude Code, or start a review to find out.');
  const bill = c.billing === 'api' ? suRow('info', 'Billed per review', 'An Anthropic API key is set where Claude Code runs, so it is used instead of a subscription.')
    : suRow('info', 'Uses your Claude subscription', 'Reviews count against its usage limits. Nothing is billed per review.');
  return suRow('ok', `Claude Code${c.version ? ` ${esc(c.version)}` : ''} is installed`) + signed + bill;
};
const claudeReady = (c) => !!c && c.found && c.logged_in !== false && !c.error;
// a model id is on the list (Ollama names "qwen3" and "qwen3:latest" the same model)
const hasModel = (ms, id) => !id || (ms || []).some((m) => m.id === id || m.id === `${id}:latest` || `${m.id}:latest` === id);
// what GET /api/setup/model found for a provider: reachable, the models, the ones chosen, what to fix
const modelRows = (c) => {
  if (!c) return '';
  const label = esc(c.label || provName(c.provider) || 'the provider'), warns = (skip = []) => (c.warnings || []).filter((w) => !skip.some((id) => w.includes(id) && /pull/i.test(w))).map((w) => suRow('warn', esc(sentence(w)))).join('');
  if (c.provider === 'claudecode' && c.claude) return claudeRows(c.claude) + warns();
  if (!c.ok && !c.models?.length) return suRow('err', `Couldn’t reach ${label}`, esc(sentence(c.error || 'It didn’t answer.')), c.provider === 'ollama' ? `<p>Start Ollama on that host (<code>ollama serve</code>), or check the host address.</p>` : '') + warns();
  const ms = c.models || [], tools = ms.filter((m) => m.tools === true).length, oll = c.provider === 'ollama';
  const missing = oll ? [...new Set([c.main, c.fast])].filter((id) => id && ms.length && !hasModel(ms, id)) : [];
  const list = ms.slice(0, 6).map((m) => `<span class="mono">${esc(m.id)}</span>`).join(', ') + (ms.length > 6 ? ', …' : '');
  return suRow('ok', `Connected to ${label}`, c.host ? `<span class="mono">${esc(c.host)}</span>` : '')
    + (ms.length ? suRow('ok', `${ms.length} ${ms.length === 1 ? 'model' : 'models'} found`, `${list}${oll || (c.provider === 'litellm' && ms.some((m) => m.tools != null)) ? ` · ${tools} can call tools` : ''}`)
      : oll ? suRow('warn', 'No models pulled on this host yet', 'Pull a model that can call tools, then check again.', suCmd('ollama pull qwen3'))
      : suRow('info', 'This endpoint doesn’t list its models', 'Type the model ids below.'))
    + (!c.ok && c.main && c.error ? suRow('err', `Can’t use <span class="mono">${esc(c.main)}</span>`, esc(sentence(c.error))) : '')
    + (c.main ? suRow('info', `Reviews use <span class="mono">${esc(c.main)}</span>`, c.fast ? `Fast passes use <span class="mono">${esc(c.fast)}</span>` : '') : suRow('warn', 'Choose a main model', 'Pick one of the models found for reviews, then save.'))
    + missing.map((id) => suRow('warn', `<span class="mono">${esc(id)}</span> isn’t pulled on this host`, 'Pull it, then check again.', suCmd(`ollama pull ${id}`))).join('')
    + warns(missing)
    + (c.billing === 'local' ? suRow('info', 'No per-run cost', 'Models run on your Ollama host. prism still counts their tokens.')
      : c.provider === 'litellm' ? suRow('info', 'Billed per run by the providers behind the proxy', 'prism takes each run’s cost from the proxy when it reports one (else estimates it), for the monthly budget.')
      : c.billing === 'api' ? suRow('info', 'Billed per run by your provider', 'prism estimates each run’s cost from list prices, for the monthly budget.') : '');
};
// a model check of the saved settings, or (ep) with a base URL or host as typed and not saved yet: POST
// /api/setup/model. A failure is a result, not an exception.
const checkModel = (p, ep) => (ep ? api('/api/setup/model', { method: 'POST', body: { provider: p, ...ep } }) : api(`/api/setup/model${p ? `?provider=${enc(p)}` : ''}`))
  .catch((x) => ({ provider: p, label: provName(p), ok: false, error: x.message }));
// Claude Code's own check (GET /api/setup/claude, today's), or the model check for any other provider
const checkProvider = (p, ep) => (p === 'claudecode'
  ? api('/api/setup/claude').then((cl) => ({ provider: 'claudecode', label: 'Claude Code', ok: claudeReady(cl), claude: cl, models: [] }), (x) => ({ provider: 'claudecode', label: 'Claude Code', ok: false, claude: { error: x.message } }))
  : checkModel(p, ep));
const modelReady = (c) => !!c && (c.provider === 'claudecode' && c.claude ? claudeReady(c.claude) : c.ok && !!c.main);

// ----- admin settings: Google sign-in, the model provider and its keys, GitHub bot. Secrets are write-only: the API
// never returns them. -----
// admSend: save a settings form; by is the button that asked (Save, Turn off, Remove), label what it shows meanwhile,
// after(nv) runs on success before the forms are drawn again
async function admSend(form, path, body, done, by, label = 'Saving…', after) {
  const err = $('.err', form);
  err.hidden = true;
  try {
    const nv = await busy(by || $('[type="submit"]', form), label, api(path, { method: 'PUT', body }), { lock: $$('button', form) });
    after?.(nv); toast(done); adminSettings(nv);
    if (!by) okMark($(`#${form.id} [type="submit"]`, app));
    return nv;
  } catch (e) { err.textContent = e.message; err.hidden = false; return null; }
}

// the Claude token form: where Claude Code is the provider (Settings), and in setup's Claude Code check
function paintClaude(v) {
  const box = $('#adm-claude', app);
  if (!box) return;
  const src = { settings: 'Using the token saved here', env: 'Using CLAUDE_CODE_OAUTH_TOKEN from the environment prism was started with', cli: "No token saved: using Claude Code's own login on this machine" }[v.claude.source];
  box.className = '';
  box.removeAttribute('aria-busy');
  box.innerHTML = `<form class="adm" id="f-claude" novalidate>
    <p class="st"><span class="dot ${v.claude.source === 'cli' ? '' : 'green'}"></span>${esc(src)}</p>
    <p class="hint">${v.claude.billing === 'api' ? 'Billing: an Anthropic API key (ANTHROPIC_API_KEY or a similar setting) is in the environment Claude Code runs with, so it takes precedence over any OAuth token and every run is billed at the cost prism shows.' : 'Billing: a Claude subscription. Nothing is billed per run; the dollar figures prism shows are the CLI\'s list-price estimate of usage.'}</p>
    <label class="fl" for="s-ctok">Claude OAuth token</label><input id="s-ctok" type="password" autocomplete="new-password" spellcheck="false" placeholder="Paste a new token to replace">
    <p class="hint">Run <code>claude setup-token</code> in a terminal on any machine, sign in with the Claude account the team should review with, then paste the token it prints. Reviews use it from the next run. Leave it empty to use the Claude login on this machine.</p>
    <p class="err" role="alert" hidden></p>
    <div class="adm-f"><button class="btn" type="submit">Save token</button>${v.claude.source === 'settings' ? '<button class="btn quiet" type="button" id="s-crm">Remove</button>' : ''}</div></form>`;
  const fc = $('#f-claude', box);
  fc.onsubmit = (e) => { e.preventDefault(); const t = $('#s-ctok', fc).value.trim(); if (!t) { $('.err', fc).textContent = 'Paste a token first.'; $('.err', fc).hidden = false; return; } admSend(fc, '/api/settings/claude-token', { token: t }, 'Claude token saved'); };
  const crm = $('#s-crm', fc);
  if (crm) crm.onclick = async () => { if (await confirmDlg({ title: 'Remove the Claude token?', text: "Reviews then use Claude Code's own login on this machine.", action: 'Remove token', danger: true })) admSend(fc, '/api/settings/claude-token', { token: '' }, 'Claude token removed', crm, 'Removing…'); };
}

// an API key form (Anthropic, OpenAI): write-only, saved in prism's database, or taken from the environment
function keyForm(v, p, id = 'f-pkey') {
  const k = v.provider?.[p] || {}, env = KEY_ENV[p];
  const st = k.key_source === 'settings' ? 'Using the key saved here' : k.key_source === 'env' ? `Using ${env} from the environment prism was started with` : 'No key yet';
  return `<form class="adm" id="${id}" data-p="${p}" novalidate>
    <p class="st"><span class="dot ${k.key_set ? 'green' : 'red'}"></span>${st}</p>
    <label class="fl" for="${id}-k">${esc(provName(p))} key</label><input id="${id}-k" type="password" autocomplete="new-password" spellcheck="false" placeholder="${k.key_set ? 'Paste a new key to replace' : 'Paste the key'}">
    <p class="hint">${KEY_HINT[p] || ''} prism keeps it in its database, sends it only to the provider and never shows it again. A key saved here is used instead of <code>${env}</code>.</p>
    <p class="err" role="alert" hidden></p>
    <div class="adm-f"><button class="btn" type="submit">Save key</button>${k.key_source === 'settings' ? '<button class="btn quiet" type="button" data-rm>Remove</button>' : ''}</div></form>`;
}
function wireKey(form, after) {
  if (!form) return;
  const p = form.dataset.p;
  form.onsubmit = (e) => { e.preventDefault(); const t = $('input', form).value.trim(); if (!t) { $('.err', form).textContent = 'Paste a key first.'; $('.err', form).hidden = false; return; } admSend(form, '/api/settings/provider-key', { provider: p, key: t }, `${provName(p)} key saved`, null, 'Saving…', after); };
  const rm = $('[data-rm]', form);
  if (rm) rm.onclick = async () => { if (await confirmDlg({ title: `Remove the ${provName(p)} key?`, text: `prism then uses ${KEY_ENV[p]} from its environment, if it is set, or can't run on ${provName(p)}.`, action: 'Remove key', danger: true })) admSend(form, '/api/settings/provider-key', { provider: p, key: '' }, `${provName(p)} key removed`, rm, 'Removing…', after); };
}

// Settings → Model provider: which provider, its endpoint, the model for each pass, a second opinion for the
// verifier, and a live check. A provider picked but not saved yet (provPick) survives the forms being drawn again.
// The model fields list the provider's models: pvDisc is the last look for them (the check, with the endpoint as typed),
// pvVer the verifier provider's when it is another one. Both outlive the form being drawn again.
let provPick = null, pvDisc = { key: '', c: null }, pvVer = { key: '', c: null }, pvSeq = 0, pvTimer = 0;
// what an empty model field means for provider p: d.main for the main model; for the fast one the main model as typed
// (the server's rule), else d.fast
const modelDefs = (v, p) => v.model_defaults_by?.[p] || (p === v.provider?.name ? v.model_defaults : null) || {};
const modelPH = (p, def) => (def ? `Default: ${def}` : p === 'ollama' ? 'Pick a pulled model' : p === 'litellm' ? 'A model_name from the proxy' : 'The provider’s default');
function adminProvider(v) {
  const box = $('#adm-provider', app);
  if (!box) return;
  const P = v.provider || {}, act = P.name || 'claudecode', pick = provPick || act, same = pick === act, defs = modelDefs(v, pick);
  const mdl = (k) => {
    const [label, hint] = MODEL_ROLES[k], cur = same ? v.models?.[k] || '' : '';
    return `<label class="fl" for="pv-${k}">${label}</label>${mcHTML(`pv-${k}`, label, cur, modelPH(pick, k === 'fast' ? (same && v.models?.main) || defs.fast : defs.main))}<p class="hint">${hint}</p>`;
  };
  const ep = pick === 'openai' ? `<label class="fl" for="pv-ourl">Base URL <span class="muted">(optional)</span></label><input id="pv-ourl" class="mono" spellcheck="false" autocomplete="off" value="${esc(P.openai?.base_url || '')}" placeholder="${esc(P.openai?.base_url_env || 'https://api.openai.com/v1')}">
      <p class="hint">For Azure OpenAI, OpenRouter, vLLM, LM Studio or another OpenAI-compatible endpoint. Empty: ${P.openai?.base_url_env ? '<code>OPENAI_BASE_URL</code> from the environment' : 'OpenAI'}.</p>
      <label class="fl" for="pv-oorg">Organization <span class="muted">(optional)</span></label><input id="pv-oorg" class="mono" spellcheck="false" autocomplete="off" value="${esc(P.openai?.org || '')}" placeholder="org-…">`
    : pick === 'ollama' ? `<label class="fl" for="pv-ohost">Ollama host</label><input id="pv-ohost" class="mono" spellcheck="false" autocomplete="off" value="${esc(P.ollama?.host || '')}" placeholder="${esc(P.ollama?.effective_host || 'http://127.0.0.1:11434')}">
      <p class="hint">Where Ollama listens: this machine by default, or a GPU box on your network. Empty: <span class="mono">${esc(P.ollama?.effective_host || 'http://127.0.0.1:11434')}</span>. Pick models that can call tools: the reviewer reads the code with them.</p>`
    : pick === 'litellm' ? `<label class="fl" for="pv-lurl">Proxy URL</label><input id="pv-lurl" class="mono" spellcheck="false" autocomplete="off" value="${esc(P.litellm?.base_url || '')}" placeholder="${esc(P.litellm?.effective_base_url || 'http://localhost:4000')}">
      <p class="hint">Your LiteLLM proxy, in front of Gemini, Bedrock, Vertex, Mistral, Groq, DeepSeek and the rest. Empty: ${P.litellm?.base_url_env ? '<code>LITELLM_BASE_URL</code> from the environment' : '<span class="mono">http://localhost:4000</span>'}. Models are its <span class="mono">model_name</span> entries; pick ones that support function calling. Costs come from the proxy when it reports them.</p>` : '';
  const opts = (sel) => provChoices(v).map(([id, l]) => `<option value="${id}"${sel === id ? ' selected' : ''}>${esc(l)}</option>`).join('');
  box.className = '';
  box.removeAttribute('aria-busy');
  box.innerHTML = `<form class="adm" id="f-prov" novalidate>
    <p class="st"><span class="dot green"></span>Reviews run on <b>${esc(provName(act))}</b>${P.source === 'env' ? '<span class="muted">, chosen with <code>PRISM_PROVIDER</code></span>' : ''}</p>
    <div class="pv-dd">${ddHTML('pv-dd', 'Model provider', provOpts(provChoices(v), act), pick)}</div>
    ${ep}${mdl('main')}${mdl('fast')}
    <p class="hint mc-st" id="pv-mst" role="status" aria-live="polite"></p>
    <details class="howto"${P.verifier?.provider ? ' open' : ''}><summary>Second opinion: verify findings with another model</summary>
      <div class="adm pv-ver"><label class="fl" for="pv-vp">Verifier provider</label><select class="sel" id="pv-vp"><option value="">Same as the reviewer</option>${opts(P.verifier?.provider || '')}</select>
      <label class="fl" for="pv-vm">Verifier model</label>${mcHTML('pv-vm', 'Verifier model', P.verifier?.model || '', 'That provider’s main model')}
      <p class="hint">The verifier tries to disprove each finding before it is posted. A model from another family makes different mistakes, so it catches more false positives. That provider needs its own key or host, set by picking it above.</p></div></details>
    <p class="hint">Changing the provider or a model makes the next review of every pull request run fresh instead of reusing earlier verdicts.</p>
    <div class="su-checks" id="pv-check" role="status" aria-live="polite"></div>
    <p class="err" role="alert" hidden></p>
    <div class="adm-f"><button class="btn" type="submit">${same ? 'Save' : `Switch to ${esc(provName(pick))}`}</button><button class="btn quiet" type="button" id="pv-chk">${ICON.refresh}<span>Check and list models</span></button></div></form>
    ${KEY_ENV[pick] ? keyForm(v, pick) : pick === 'claudecode' ? '<div id="adm-claude"></div>' : ''}`;
  const f = $('#f-prov', box);
  ddWire($('#pv-dd', f), (p) => { provPick = p === act ? null : p; adminProvider(v); $('#pv-dd-b', app)?.focus(); });
  const val = (sel, keep) => { const el = $(sel, f); return el ? el.value.trim() : keep || ''; };
  // the endpoint as typed: the models are looked for there before it is saved
  const epOf = () => ({ openai_base_url: val('#pv-ourl'), ollama_host: val('#pv-ohost'), litellm_base_url: val('#pv-lurl') });
  const redraw = () => $$('#f-prov .mc-i', app).forEach((i) => i._mc?.());
  // looks for the picked provider's models: on opening, on a new pick, as the endpoint is typed, after a key is saved.
  // Claude Code's are fixed (its suggestions); its check (the CLI, signed in) runs only when asked (force).
  const discover = async (force) => {
    if (pick === 'claudecode' && !force) return null;
    const ep = epOf(), key = JSON.stringify([pick, ep]);
    if (!force && pvDisc.key === key && (pvDisc.busy || Date.now() - pvDisc.at < 60000)) { paintMcStatus($('#pv-mst', app), pvDisc); return pvDisc.c; }
    const seq = ++pvSeq;
    pvDisc = { key, c: pvDisc.key === key ? pvDisc.c : null, busy: true };
    paintMcStatus($('#pv-mst', app), pvDisc);
    redraw();
    const c = await checkProvider(pick, pick === 'claudecode' ? null : ep);
    if (seq === pvSeq) { pvDisc = { key, c, at: Date.now() }; paintMcStatus($('#pv-mst', app), pvDisc); redraw(); }
    return c;
  };
  const check = async (b) => {
    const out = $('#pv-check', app);
    out.innerHTML = suRow('busy', `Checking ${esc(provName(pick))}…`);
    const c = await (b ? busy(b, 'Checking…', suSlow(discover(true))) : suSlow(discover(true)));
    if (!out.isConnected) return;
    out.innerHTML = modelRows(c);
  };
  $('#pv-chk', f).onclick = (e) => check(e.currentTarget);
  mcWire($('#pv-main', f), () => mcSrc(v, pick, pvDisc.c, defs.main));
  mcWire($('#pv-fast', f), () => mcSrc(v, pick, pvDisc.c, val('#pv-main') || defs.fast));
  $('#pv-main', f).addEventListener('input', () => { $('#pv-fast', f).placeholder = modelPH(pick, val('#pv-main') || defs.fast); });
  // the verifier's list: the reviewer's models when it is the same provider, else that provider's (saved endpoint)
  const vpOf = () => $('#pv-vp', f).value || pick;
  const verDef = (p) => (p === pick ? val('#pv-main') || defs.main : p === act ? v.models?.main || modelDefs(v, p).main : modelDefs(v, p).main);
  const discoverVer = async () => {
    const p = vpOf();
    if (p === pick || p === 'claudecode' || (pvVer.key === p && (pvVer.busy || Date.now() - pvVer.at < 60000))) return;
    pvVer = { key: p, c: null, busy: true };
    const c = await checkProvider(p);
    if (pvVer.key === p) { pvVer = { key: p, c, at: Date.now() }; $('#pv-vm', app)?._mc?.(); }
  };
  mcWire($('#pv-vm', f), () => { const p = vpOf(), d = verDef(p); return mcSrc(v, p, p === pick ? pvDisc.c : pvVer.c, d); });
  $('#pv-vp', f).addEventListener('change', discoverVer);
  for (const id of ['#pv-ourl', '#pv-ohost', '#pv-lurl']) $(id, f)?.addEventListener('input', () => { clearTimeout(pvTimer); pvTimer = setTimeout(() => discover(), 600); });
  f.onsubmit = async (e) => {
    e.preventDefault();
    const body = { provider: { name: pick, openai_base_url: val('#pv-ourl', P.openai?.base_url), openai_org: val('#pv-oorg', P.openai?.org), ollama_host: val('#pv-ohost', P.ollama?.host), litellm_base_url: val('#pv-lurl', P.litellm?.base_url), verifier_provider: $('#pv-vp', f).value, verifier_model: $('#pv-vm', f).value.trim() } };
    const m = { main: val('#pv-main'), fast: val('#pv-fast') };
    if (same || m.main || m.fast) body.models = m;
    const nv = await admSend(f, '/api/settings', body, same ? 'Model provider saved' : `Reviews now run on ${provName(pick)}`, null, 'Saving…', () => { provPick = null; });
    if (!nv) return;
    ME_P = loadMe();
    ME_P.then((me) => { paintHealth(me); paintAcct(me); });
    check();
  };
  wireKey($('#f-pkey', box), () => setTimeout(() => $('#pv-chk', app)?.click()));
  paintClaude(v);
  discover();
  if (P.verifier?.provider) discoverVer();
}

// Settings → Posting and budget: whether prism posts by itself, and the monthly limit on model spend
function adminPosting(v) {
  const box = $('#adm-posting', app);
  if (!box) return;
  const bill = billOf(v), u = v.usage || {}, toks = u.in || u.out ? ` · ${kTok(u.in)} tokens in, ${kTok(u.out)} out` : '';
  const BUDGET = {
    api: ['Monthly budget (USD)', `Spent this month: ≈ $${(v.month_spend || 0).toFixed(2)} (estimate)${toks}`, `Reviews run on ${esc(provName(v.provider?.name))} with an API key, so this is real spend. prism estimates each run’s cost from list prices; your provider’s bill is the exact figure. Every model run counts (reviews, chat, replies, indexing, dreaming). At the budget, automatic reviews, replies on GitHub and dreaming stop until next month, and reviews started here ask first.`],
    subscription: ['Monthly usage limit (USD at list price)', `Used this month: ≈ $${(v.month_spend || 0).toFixed(2)} at list price (an estimate, not a bill)${toks}`, 'Claude Code runs on a Claude subscription here, so nothing is billed per run. This limit, like each review\'s per-run usage limit, is measured with the Claude CLI\'s list-price estimate because dollars are the only unit the CLI accepts; it is not a bill. Every model run counts (reviews, chat, replies, indexing, dreaming). At the limit, automatic reviews, replies on GitHub and dreaming stop until next month, and reviews started here ask first.'],
    local: ['Monthly limit (USD)', `This month: ≈ $${(v.month_spend || 0).toFixed(2)} on other providers${toks}`, 'Ollama runs on your own hardware, so its runs cost nothing and never reach this limit. It still counts runs on providers that bill (a verifier on another provider, or runs before you switched). At the limit, automatic reviews, replies on GitHub and dreaming stop until next month.'],
  }[bill];
  box.className = '';
  box.removeAttribute('aria-busy');
  box.innerHTML = `<form class="adm" id="f-posting" novalidate>
    <label class="chk"><input type="checkbox" id="m-auto"${v.manual_post ? '' : ' checked'}><span>Post reviews automatically</span></label>
    <p class="hint">When a review finishes, prism posts its verified findings on the pull request and follows up on replies. Turn this off to have a person post each review from the app. A repository can also hold its comments on its own card.</p>
    <label class="fl" for="m-budget">${BUDGET[0]}</label>
    <div class="adm-row"><input id="m-budget" type="number" min="0" step="any" inputmode="decimal" placeholder="No limit" value="${v.monthly_budget || ''}" style="max-width:160px"><span class="muted">${BUDGET[1]}</span></div>
    <p class="hint">${BUDGET[2]}</p>
    <label class="fl" for="m-atonce">Reviews at once</label>
    <div class="adm-row"><input id="m-atonce" type="number" min="1" max="8" step="1" inputmode="numeric" value="${v.reviews_at_once || 1}" style="max-width:160px"><span class="muted">The rest wait in a queue</span></div>
    <p class="hint">How many pull requests prism reviews at the same time, across all repositories (1 to 8). More clears a backlog sooner, but uses your model limits, memory and disk faster. With a local model or a Claude subscription, 1 is usually right.</p>
    <p class="err" role="alert" hidden></p><div class="adm-f"><button class="btn" type="submit">Save</button></div></form>`;
  const f = $('#f-posting', box);
  f.onsubmit = (e) => { e.preventDefault(); admSend(f, '/api/settings', { manual_post: !$('#m-auto', f).checked, monthly_budget: Number($('#m-budget', f).value) || 0, reviews_at_once: Number($('#m-atonce', f).value) || 1 }, 'Posting and budget saved'); };
}

function adminSettings(v) {
  adminProvider(v);
  adminPosting(v);
  paintClaude(v);
  const sec = (k) => $(`#adm-${k}`, app);
  const g = v.google, list = (a) => a.join(', ');
  sec('signin').className = '';
  sec('signin').innerHTML = `<form class="adm" id="f-signin" novalidate>
    <p class="st"><span class="dot ${g.enabled ? 'green' : ''}"></span><span>${g.enabled ? 'On: people sign in with Google' : 'Off: only the token link from the terminal gets in'} <a href="/?signin=preview" data-signin-preview>See the sign-in page</a></span></p>
    <p class="hint">In Google Cloud Console, create an OAuth client of type <b>Web application</b> and add this redirect URI:</p>
    <details class="howto"><summary>Step by step</summary><ol>
      <li>Open <a href="https://console.cloud.google.com/apis/credentials" target="_blank" rel="noopener">APIs &amp; Services → Credentials</a> in a project your company owns.</li>
      <li>If asked, configure the consent screen: user type <b>Internal</b> keeps sign-in to your Google Workspace.</li>
      <li><b>Create credentials → OAuth client ID</b>, type <b>Web application</b>. Under <b>Authorized redirect URIs</b>, paste the URI below.</li>
      <li>Copy the client ID and secret into the fields below. Set the public URL first (Settings → Server) if people reach prism by another address.</li>
    </ol></details>
    <div class="adm-row"><code class="adm-code" id="s-redir">${esc(g.redirect_uri)}</code><button class="btn quiet sm" type="button" id="s-redir-c">${ICON.copy}Copy</button></div>
    <label class="fl" for="s-cid">Client ID</label><input id="s-cid" autocomplete="off" spellcheck="false" value="${esc(g.client_id)}">
    <label class="fl" for="s-csec">Client secret</label><input id="s-csec" type="password" autocomplete="new-password" placeholder="${g.client_secret_set ? 'Saved. Enter a new one to replace it' : ''}">
    <label class="fl" for="s-dom">Allowed email domains</label><input id="s-dom" autocomplete="off" spellcheck="false" placeholder="example.com" value="${esc(list(g.domains))}">
    <p class="hint">Comma separated. Anyone with a Google Workspace account on these domains can sign in (personal Google accounts must be invited). Leave empty to let in only the people you add under Accounts.</p>
    ${$('#adm-pub', app) ? `<p class="hint">Public URL: ${v.base_url ? `<code>${esc(v.base_url)}</code>` : 'not set'}. It’s under <a href="#/settings?sec=server">Server</a>, with GitHub and Slack.</p>` : `<label class="fl" for="s-base">Public URL</label><input id="s-base" autocomplete="off" spellcheck="false" placeholder="${esc(g.redirect_uri.replace(/\/auth\/google\/callback$/, ''))}" value="${esc(v.base_url)}">
    <p class="hint">How browsers reach prism. Leave empty when everyone uses this machine.</p>`}
    <p class="err" role="alert" hidden></p>
    <div class="adm-f"><button class="btn" type="submit">Save sign-in settings</button>${g.enabled ? '<button class="btn quiet" type="button" id="s-off">Turn off</button>' : ''}</div></form>`;
  sec('github').className = '';
  // prism's GitHub App: create it, install it on repositories, done (connect.js)
  sec('github').innerHTML = '<div id="gh-app-pane"></div>';
  window.prismConnect.githubApp($('#gh-app-pane', app), v, async (nv) => { adminSettings(nv || await api('/api/settings', { quiet: true })); window.prismUI.refreshMe(); });

  const send = admSend;
  const fs = $('#f-signin', app);
  $('#s-redir-c', app).onclick = () => copyText(g.redirect_uri, 'Redirect URI copied');
  $('[data-signin-preview]', app).onclick = (e) => { e.preventDefault(); location.assign(`/?signin=preview${location.hash}`); };
  fs.onsubmit = (e) => { e.preventDefault(); send(fs, '/api/settings', { google: { client_id: $('#s-cid').value, client_secret: $('#s-csec').value, domains: [$('#s-dom').value] }, ...($('#s-base') ? { base_url: $('#s-base').value } : {}) }, 'Sign-in settings saved'); };
  const off = $('#s-off', app);
  if (off) off.onclick = async () => { if (await confirmDlg({ title: 'Turn off Google sign-in?', text: 'Teammates are signed out and only the token link from the terminal gets in. The client secret is forgotten.', action: 'Turn off', danger: true })) send(fs, '/api/settings', { google: { client_id: '', client_secret: '', domains: [] } }, 'Google sign-in turned off', off, 'Turning off…'); };
  settingsHook?.(v); // the setup follows what these forms save
}

// admBox: an admin section's place, holding the skeleton of what loads into it (loadInto keeps it and paces from it)
const admBox = (k, kind, n) => `<div id="adm-${k}" aria-busy="true">${skeletons(kind, n)}</div>`;
async function viewSettings(m, q) {
  const my = NAV;
  provPick = null;
  const jump = q?.get('sec');
  mount(pageHeader({ top: true, title: 'Settings', meta: ['Shared by everyone using this prism. Appearance and shortcuts are kept in this browser.'] }) + `<div class="set"><nav class="set-nav">${skeleton('lines', 8, { cls: 'sk-snav' })}</nav><div class="set-b">${[1, 2].map(() => `<section class="set-s">${skH('9em')}${sb('60%', 's')}<div class="set-c">${skeleton('form', 2)}</div></section>`).join('')}</div></div>`);
  const me = await pace(ME_P);
  if (my !== NAV) return;
  const seg = (name, opts, val, label) => `<div class="seg" role="radiogroup" aria-label="${label}">${opts.map(([v, l]) => `<label><input type="radio" name="${name}" value="${v}"${v === val ? ' checked' : ''}><span>${l}</span></label>`).join('')}</div>`;
  const conn = (ok, yes, no, code) => `<span class="st"><span class="dot ${ok ? 'green' : 'red'}"></span>${ok ? yes : no}</span>${ok ? '' : `<pre class="code"><code>${code}</code></pre>`}`;
  const depth = pref('depth', 'auto');
  const S = [
    ['you', 'Your account', 'How you are signed in to prism. It is not the GitHub account prism posts as.', `${me.via_token ? `<p>You are signed in ${me.user ? `as <b>${esc(me.user.email)}</b> · admin, ` : ''}with the token link prism printed in the terminal${me.user ? '' : ' · admin'}.</p>` : me.user ? `<p>Signed in with Google as <b>${esc(me.user.email)}</b>${me.admin ? ' · admin' : ''}.</p>` : ''}<p class="muted">Sign out from the menu under your name, at the bottom of the sidebar.</p>`, 'you'],
    ['defaults', 'Review defaults', 'Preselected in the New review dialog.', `<div class="fl">Default depth</div>${seg('sdepth', DEPTHS, depth, 'Default depth')}<p class="hint" id="s-hint">${DEPTHS.find(([v]) => v === depth)[2]}</p>`, 'you'],
    ['appearance', 'Appearance', 'Applies at once in this browser.', `<div class="fl" id="th-l">Theme</div>
      <div class="th-grid" role="radiogroup" aria-labelledby="th-l">${THEMES.map(([v, l, [side, bg, fg, ac]]) => `<label class="th"><input type="radio" name="stheme" value="${v}"${pref('theme', 'system') === v ? ' checked' : ''}>
        <span class="th-sw" style="--sw-fg:${fg};--sw-ac:${ac}${v === 'system' ? ';background:linear-gradient(135deg,#ffffff 50%,#0e1116 50%)' : `;background:${bg}`}"><i style="background:${v === 'system' ? 'transparent' : side}"></i><b></b></span><span>${l}</span></label>`).join('')}</div>
      <div class="fl" id="ac-l">Accent colour</div>
      <div class="ac-row" role="radiogroup" aria-labelledby="ac-l">${ACCENTS.map(([v, l, c]) => `<label class="ac" title="${l}"><input type="radio" name="saccent" value="${v}" aria-label="${l}"${pref('accent', '') === v ? ' checked' : ''}><span style="--sw:${c}"></span></label>`).join('')}</div>
      <div class="fl">Text size</div>${seg('ssize', [['small', 'Small'], ['default', 'Default'], ['large', 'Large']], pref('size', 'default'), 'Text size')}`, 'you'],
    ['keys', 'Keyboard shortcuts', 'Press ? anywhere to see these.', keysTable(), 'you'],
    ...(me.admin ? [
      ['github', 'GitHub', 'prism’s own GitHub App: how prism reads pull requests, posts reviews and hears about new ones. Admins only.', `<p class="muted">${!me.github_source ? 'GitHub isn’t connected: create prism’s GitHub App and install it on your repositories.' : `prism reads pull requests and posts reviews with its own GitHub App${me.login ? `, as @${esc(me.login)}` : ''}. People call it with <b>${esc(callHow(me))}</b> in a pull request comment.`}</p>${admBox('github', 'form', 1)}`, 'ws'],
      ['repos', 'Repositories', 'Repositories prism reviews automatically or on demand, what each one checks, and how they relate to each other. Admins only.', admBox('repos', [['form', 1], ['rows', 4, { compact: true }]]), 'ws'],
      ['provider', 'Model provider', 'The model prism reviews with: Claude Code, the Anthropic API, OpenAI or a compatible endpoint, Ollama, or a LiteLLM proxy, and which model each pass uses. Admins only.', admBox('provider', 'form', 4), 'ws'],
      ['posting', 'Posting and budget', 'Whether prism posts reviews by itself, how many run at once, and a monthly limit on model spend. Admins only.', `<p class="st">Model usage this month: <span data-usage class="muted">${sb('14em', 'il')}</span></p>${admBox('posting', 'form', 2)}`, 'ws'],
      ['integrations', 'Integrations', 'Slack, and the GitHub Action for repositories GitHub can’t deliver webhooks for. Background jobs, such as nightly dreaming, are on the Schedules page. Admins only.', admBox('integrations', 'form', 3), 'ws'],
      ['dreaming', 'Dreaming', 'What prism does each night, and on every merge, to keep its learnings and repository links up to date. Each switch has its own report on the Learnings page. Admins only.', admBox('dreaming', 'form', 3), 'ws'],
      ['people', 'Sign-in and accounts', 'Who can sign in to prism, and how. Admins only.', `<h3>Google sign-in</h3>${admBox('signin', 'form', 3)}<h3>Accounts</h3><p class="muted">Add teammates here, then send them the sign-in link.</p>${admBox('accounts', [['form', 1], ['rows', 3, { compact: true }]])}`, 'ws'],
      ['license', 'License', 'Free use or who this build is licensed to, and the active PR authors free use is measured by. prism never blocks anything for licensing. Admins only.', admBox('license', 'dl', 4), 'ws'],
      ['server', 'Server', 'Where prism is reachable from the internet, anonymous stats, and where it keeps everything. Admins only.', `<div id="adm-pub" aria-busy="true">${skeletons('form', 1)}</div><h3>Anonymous stats</h3><div id="adm-stats" aria-busy="true">${skeletons('dl', 1)}</div><h3>Database</h3>${admBox('database', 'dl', 4)}<h3>Audit log</h3><p class="muted">Who changed settings, repositories, accounts and integrations, and who signed in. Kept for a year; never holds a secret.</p>${admBox('audit', 'rows', 4)}`, 'ws'],
    ] : me.user ? [['admin', 'Sign-in and tokens', 'Managed by an admin.', '<p class="muted">Only admins can change GitHub, repositories, the model provider, integrations and who can sign in.</p>', 'ws']] : []),
    ['about', 'About', 'This prism server, and what it is connected to.', `<dl class="dl"><div><dt>Version</dt><dd><span class="mono">prism ${esc(me.version || '')}</span></dd></div><div><dt>License</dt><dd>${me.licensee ? `<span class="pill green">Licensed to ${esc(me.licensee)}</span>` : `Business Source License 1.1 · free for up to 5 active PR authors on private repositories <a href="${PRICING}" target="_blank" rel="noopener noreferrer">pricing</a>`}${me.admin ? ' · <a href="#/settings?sec=license">usage</a>' : ''}</dd></div><div><dt>GitHub</dt><dd><span class="st"><span class="dot ${me.github_ok ? 'green' : 'red'}"></span>${me.github_ok ? `Connected as @${esc(me.login)}` : me.github_source ? 'prism’s GitHub App isn’t working: check it in Settings → GitHub' : 'Not connected: create and install prism’s GitHub App in Settings → GitHub'}</span></dd></div><div><dt>Model provider</dt><dd>${(me.provider || 'claudecode') === 'claudecode' ? conn(modelOK(me), 'Claude Code found', 'Claude Code not found', 'npm install -g @anthropic-ai/claude-code') : `<span class="st"><span class="dot ${modelOK(me) ? 'green' : 'red'}"></span>${esc(provLabel(me))}${modelOK(me) ? '' : ': not set up yet'}</span>`}</dd></div><div><dt>Model usage</dt><dd data-usage class="muted">${sb('14em', 'il')}</dd></div><div><dt>Model</dt><dd><span class="mono">${esc(me.model || '—')}</span>${me.provider ? `<span class="muted"> · ${esc(provLabel(me))}</span>` : ''}</dd></div><div><dt>Data</dt><dd><span class="mono">${esc(me.storage)}</span></dd></div><div><dt>API base</dt><dd class="mono">${esc(location.host)}</dd></div></dl>`],
  ];
  // Workspace settings (shared by everyone, admins change them), then this browser's own, then About.
  const GRP = { ws: [0, 'Workspace'], you: [1, 'You'], undefined: [2, ''] };
  S.sort((a, b) => GRP[a[4]][0] - GRP[b[4]][0]);
  const navH = (x, i) => (i === 0 || S[i - 1][4] !== x[4]) && GRP[x[4]][1] ? `<div class="set-g">${GRP[x[4]][1]}</div>` : '';
  mount(pageHeader({ top: true, title: 'Settings', meta: ['Workspace settings are shared by everyone using this prism. Yours are kept in this browser.'], actions: me.admin ? '<a class="btn quiet" href="#/setup">Run setup</a>' : '' }) + `<div class="set"><nav class="set-nav" aria-label="Settings sections">${S.map((x, i) => `${navH(x, i)}<button type="button" data-sec="${x[0]}">${x[1]}</button>`).join('')}</nav>
    <div class="set-b"><div id="lic-ban">${me.admin ? noticeBanners(me.notices) : ''}</div>${S.map(([k, t, d, body]) => `<section class="set-s" id="set-${k}"><h2>${t}</h2><p class="muted">${d}</p><div class="set-c">${body}</div></section>`).join('')}</div></div>`);
  $$('[data-sec]', app).forEach((b) => (b.onclick = () => $(`#set-${b.dataset.sec}`).scrollIntoView({ block: 'start' })));
  getUsageAll().then((x) => { if (my !== NAV) return; const t = usageLine(x); $$('[data-usage]', app).forEach((el) => { if (t) { el.textContent = t; el.classList.remove('muted'); } else el.textContent = (x?.provider || me.provider || 'claudecode') === 'claudecode' ? 'Shows after a review runs in this session' : 'No model runs this month yet'; }); });
  if (me.admin) pace(api('/api/settings')).then((v) => { if (my === NAV) { adminSettings(v); $$('#adm-signin, #adm-provider, #adm-posting, #adm-github', app).forEach((b) => b.removeAttribute('aria-busy')); } }).catch((e) => {
    toast(`Couldn't load admin settings. ${e.message}`, true);
    $$('#adm-signin, #adm-provider, #adm-posting, #adm-github', app).forEach((b) => { b.removeAttribute('aria-busy'); b.innerHTML = `<p class="err">Couldn't load this. ${esc(e.message)}</p>`; });
  });
  if (me.admin) { adminAccounts(); adminIntegrations(); adminDreaming(); adminDatabase(); adminLicense(); adminAudit(); adminRepos(q?.get('repo')).then(() => { if (jump === 'repos' && !q?.get('repo') && my === NAV) $('#set-repos')?.scrollIntoView({ block: 'start' }); }); }
  if (jump && jump !== 'repos') $(`#set-${CSS.escape(jump)}`)?.scrollIntoView({ block: 'start' });
  const spy = () => {
    const secs = $$('.set-s', app);
    let cur = secs[0];
    for (const s of secs) if (s.getBoundingClientRect().top <= TOP + 80) cur = s;
    if (innerHeight + scrollY >= document.documentElement.scrollHeight - 2) cur = secs[secs.length - 1];
    $$('[data-sec]', app).forEach((b) => (`set-${b.dataset.sec}` === cur?.id ? b.setAttribute('aria-current', 'true') : b.removeAttribute('aria-current')));
  };
  addEventListener('scroll', spy, { passive: true });
  cleanup = () => removeEventListener('scroll', spy);
  spy();
  $$('input[name="sdepth"]', app).forEach((i) => (i.onchange = () => { setPref('depth', i.value, 'auto'); $('#s-hint').textContent = DEPTHS.find(([v]) => v === i.value)[2]; toast('Default depth saved'); }));
  $$('input[name="stheme"]', app).forEach((i) => (i.onchange = () => applyTheme(i.value, true)));
  $$('input[name="saccent"]', app).forEach((i) => (i.onchange = () => applyAccent(i.value)));
  $$('input[name="ssize"]', app).forEach((i) => (i.onchange = () => applySize(i.value)));
}

// ---------- review ----------
async function viewReview(id, tab) {
  const my = NAV;
  pushRecent(id);
  mount(`<header class="ph">${skeleton('head', 0, { w: '46%', meta: '64%' })}</header>${skeleton('tabs', 3)}${skeleton('card', 4)}${skeleton('card', 3)}`);
  let r;
  try { [r] = await pace(Promise.all([api(`/api/reviews/${enc(id)}`), ME_P])); } // ME_P: the runs tooltip follows the billing mode
  catch (e) { if (my === NAV) { setCrumbs([['Reviews', '#/reviews'], ['Not found']]); mount(pageHeader({ title: 'Review' }) + emptyState({ icon: 'alert', title: "Couldn't load this review", text: esc(e.message), action: { label: 'Back to reviews', href: '#/reviews' } })); } return; }
  if (my !== NAV) return;
  for (const k of ['findings', 'files', 'walkthrough', 'checklist', 'questions']) r[k] ||= [];
  r.stats ||= {};
  setCrumbs([['Reviews', '#/reviews'], [repoOf(r), `#/repos/${repoOf(r)}`, true], [`#${r.pr.number}`, '', true]]);
  document.title = `#${r.pr.number} ${r.pr.title || repoOf(r)} · prism`;
  if (r.status === 'running') return viewRunning(r);
  renderReview(r, tab);
}

function reviewHeader(r, { running } = {}) {
  const p = r.pr, repo = repoOf(r);
  const meta = [`<a href="#/repos/${esc(repo)}" class="mono">${esc(repo)}</a>`];
  if (p.author) meta.push(`${avatar(p.author_avatar, 16)}${esc(p.author)}`);
  if (p.base && p.head_ref) meta.push(`<span class="mono" title="${esc(p.head_ref)} into ${esc(p.base)}">${esc(p.base)} ← ${esc(p.head_ref)}</span>`);
  if (p.author || p.changed_files) meta.push(`<span class="num"><span class="add">+${p.additions}</span> <span class="del">−${p.deletions}</span></span>`, `${num(p.changed_files)} ${p.changed_files === 1 ? 'file' : 'files'}`);
  meta.push(running ? `Started ${agoHTML(r.created_at)}` : `Created ${agoHTML(r.created_at)}`);
  if (r.submitted) meta.push(r.submitted.none ? (r.submitted.url ? `<a href="${esc(r.submitted.url)}" target="_blank" rel="noopener" title="${esc(r.submitted.none)}">Nothing new to post ${agoHTML(r.submitted.at)}</a>` : `<span title="${esc(r.submitted.none)}">Nothing new to post ${agoHTML(r.submitted.at)}</span>`) : `<a href="${esc(r.submitted.url)}" target="_blank" rel="noopener">${r.submitted.auto ? 'Posted by prism' : 'Posted'} ${agoHTML(r.submitted.at)}</a>`);
  return pageHeader({
    title: `<span>${p.title ? esc(p.title) : `${sb('16em', 'il')}<span class="sr">Loading the pull request</span>`}</span> <span class="muted mono">#${p.number}</span>`,
    status: `${statusOf(r)}${prStateLabel(r)}${p.draft && !prClosed(r) ? '<span class="label">Draft</span>' : ''}`,
    meta,
    actions: `${p.url ? `<a class="btn" href="${esc(p.url)}" target="_blank" rel="noopener">Open on GitHub ${ICON.external}</a>` : ''}<button class="ib bordered" type="button" id="rv-more" aria-label="More actions" aria-haspopup="menu" aria-expanded="false">${ICON.more}</button>`,
  });
}
function wireReviewHeader(r) {
  $('#rv-more', app).onclick = (e) => reviewMenu(r, e.currentTarget, () => (location.hash = '#/reviews'), true);
}

const STAGES = ['Fetch PR', 'Review and explain', 'Verify', 'Render'];
const stageIdx = (p) => ({ queued: 0, fetch: 0, review: 1, explain: 1, verify: 2, render: 3, done: 3 }[p] ?? 0);

// One line of a review's progress feed: an agent's activity, or a phase's message; '' for neither.
const eventLine = (e) => {
  const t = esc((e.at || '').slice(11, 19));
  if (e.activity) return `<div><span class="m">${t}</span><span class="m">${esc(e.agent || '')}</span><span>${esc(e.activity)}</span></div>`;
  if (e.message) return `<div class="b"><span class="m">${t}</span><span class="m">${esc(e.phase)}</span><span>${esc(e.message)}</span></div>`;
  return '';
};
// The feed of a finished review, newest page first, with "Show older" (GET /api/reviews/{id}/events as JSON).
function eventLog(el, r) {
  const h = historyOf(`/api/reviews/${enc(r.id)}/events`, 'events', (e) => e.seq);
  const paint = () => {
    const lines = h.items.map(eventLine).join('');
    el.innerHTML = (h.more ? olderBtn('Show older events') : '') + (lines || '<p class="muted">Nothing was recorded.</p>');
    wireOlder(el, h, paint);
  };
  el.innerHTML = skeleton('lines', 5, { now: false });
  el.setAttribute('aria-busy', 'true');
  const t0 = performance.now();
  pace(h.load(), t0).then(() => { paint(); el.scrollTop = el.scrollHeight; }, (e) => { el.innerHTML = `<p class="err">${esc(e.message)}</p>`; }).finally(() => el.removeAttribute('aria-busy'));
}
// What kind of run this is, when it continues an earlier review (a re-check, a resume): said above its stages.
function runMode(r) {
  const c = r.continued, b = r.base_review;
  if (!c || !b) return '';
  const link = `<a href="#/reviews/${enc(b)}">${esc(b)}</a>`;
  return {
    recheck: `Re-checking the findings of review ${link}. Nothing was pushed since, so only the verifier runs.`,
    resume: `Resuming review ${link}. What it finished is kept; only the rest runs.`,
    new_commits: `Continuing from review ${link}. Only what changed since it is reviewed.`,
    rewritten: `Continuing from review ${link} after a rebase or force-push. Only what changed since it is reviewed.`,
    same_head: `Running again from review ${link}.`,
    guidance: `Running again from review ${link}, with your guidance.`,
  }[c.mode] || `Continuing from review ${link}.`;
}
function viewRunning(r) {
  const my = NAV;
  mount(reviewHeader(r, { running: true }) + `<section class="run">
      <div class="run-msg"><span class="spin"></span><span id="pmsg">Starting…</span><span class="num muted" id="pprog"></span><span class="num muted" id="pel"></span><button class="btn sm run-stop" type="button" id="stop">Stop review</button></div>
      <div class="run-bar" aria-hidden="true"><i></i></div>
      <p class="run-mode muted" id="pmode"${runMode(r) ? '' : ' hidden'}>${runMode(r)}</p>
      <div class="stages" id="stages"></div>
      <p class="muted run-hint">Usually takes 1 to 5 minutes. You can leave this page: the review keeps running and shows up in Reviews when it’s done.</p>
      <div class="log" id="log" aria-live="off"></div></section>`);
  wireReviewHeader(r);
  $('#stop').onclick = (e) => stopReview(r, e.currentTarget);
  const logEl = $('#log');
  const t0 = Date.parse(r.created_at), tick = () => { const el = $('#pel'); if (el && t0) el.textContent = `· ${fmtDur(Math.max(0, Date.now() - t0))}`; };
  tick();
  const timer = setInterval(tick, 1000);
  let cur = stageIdx(r.phase);
  const paint = () => {
    $('#stages').innerHTML = STAGES.map((s, i) => i < cur ? `<span>${ICON.check}${s}</span>` : i === cur ? `<span class="now">${s}</span>` : `<span>${s}</span>`).join('<span aria-hidden="true">›</span>');
  };
  paint();
  // the stream starts with the newest 100 events; "Show older" pages back through the rest (by event number)
  const es = sseStream(`/api/reviews/${enc(r.id)}/events?tail=100`);
  const h = historyOf(`/api/reviews/${enc(r.id)}/events`, 'events', (e) => e.seq);
  let finished = false, older = false, moreRead = false;
  const paintLog = () => {
    // the live tail keeps the newest 300 lines, until someone asks for older ones
    if (!older && h.items.length > 300) h.items.splice(0, h.items.length - 300);
    if (!older && h.items[0]?.seq > 1) h.cursor = String(h.items[0].seq);
    logEl.innerHTML = (h.more ? olderBtn('Show older events') : '') + h.items.map(eventLine).join('');
    wireOlder(logEl, { older: async () => { older = true; await h.older(); } }, paintLog);
  };
  const again = (ms) => setTimeout(() => { if (my === NAV) { summaryStale(); route(); } }, ms);
  // a new event after the newest: its line is appended and the oldest dropped past 300, without redrawing the log
  const appendLine = (e) => {
    const html = eventLine(e);
    if (html) logEl.insertAdjacentHTML('beforeend', html);
    if (h.items.length > 300) {
      h.items.splice(0, h.items.length - 300);
      if (h.items[0]?.seq > 1) h.cursor = String(h.items[0].seq);
    }
    const head = $('[data-older]', logEl) ? 1 : 0;
    while (logEl.children.length - head > 300) logEl.children[head].remove();
    if (h.more && !head) paintLog(); // older events are now there to show: the button comes in once
  };
  es.onmessage = (m) => {
    const e = JSON.parse(m.data);
    const last = h.items.at(-1);
    const newest = !older && e.seq && last && e.seq > last.seq && logEl.children.length > 0;
    if (e.seq) h.merge([e]);
    const stick = logEl.scrollTop + logEl.clientHeight >= logEl.scrollHeight - 30;
    if (newest) appendLine(e);
    else paintLog();
    if (stick) logEl.scrollTop = logEl.scrollHeight;
    if (!e.activity) {
      if (e.message) $('#pmsg').textContent = e.message.replace(/\s*\(\d+ tool-call budget\)/, ''); // the budget stays in the log
      if (e.progress) $('#pprog').textContent = `${e.progress.done} of ${e.progress.total}`;
      const was = cur;
      cur = Math.max(cur, stageIdx(e.phase));
      paint();
      if (cur > was) say(`${STAGES[cur]} started`);
      // read again, quietly: the pull request's title once fetched, and how the run continues an earlier review (known
      // after the fetch); the stream says neither
      if ((e.phase === 'fetch' && !r.pr.title) || (e.phase && e.phase !== 'fetch' && e.phase !== 'queued' && !moreRead)) {
        moreRead = e.phase !== 'fetch';
        api(`/api/reviews/${enc(r.id)}`, { quiet: true }).then((x) => {
          r = x;
          const h = $('.ph', app), m = $('#pmode', app);
          if (my !== NAV) return;
          if (h) { h.outerHTML = reviewHeader(r, { running: true }); wireReviewHeader(r); setCrumbs([['Reviews', '#/reviews'], [repoOf(r), `#/repos/${repoOf(r)}`, true], [`#${r.pr.number}`, '', true]]); }
          if (m) { m.innerHTML = runMode(r); m.hidden = !m.innerHTML; }
        }).catch(() => {});
      }
    }
    if (e.phase === 'done' || e.phase === 'error') { finished = true; es.close(); again(400); }
  };
  es.onerror = () => { if (!finished) { finished = true; es.close(); again(1500); } };
  cleanup = () => { finished = true; es.close(); clearInterval(timer); };
}

// sseStream: a server-sent event stream read with fetch, so the token link's token goes in the X-Token header and
// never in the URL, where every proxy's access log would keep it (onboard.go tokenMatches refuses ?t= on /api/). A
// Google session's cookie goes as with any fetch. Set onmessage ({data}) and onerror (once: the stream ended or
// failed) on the returned object, as on an EventSource; close() ends it.
function sseStream(url) {
  const ctl = new AbortController();
  let closed = false;
  const s = { onmessage: null, onerror: null, close() { closed = true; ctl.abort(); } };
  (async () => {
    await TOKEN_READY;
    const t = getToken();
    const res = await fetch(url, { signal: ctl.signal, headers: { Accept: 'text/event-stream', ...(t ? { 'X-Token': t } : {}) } });
    if (!res.ok || !res.body) throw new Error(`HTTP ${res.status}`);
    const rd = res.body.pipeThrough(new TextDecoderStream()).getReader();
    let buf = '';
    for (;;) {
      const { value, done } = await rd.read();
      if (done) break;
      buf += value;
      let m;
      while ((m = /\r?\n\r?\n/.exec(buf))) {
        const block = buf.slice(0, m.index);
        buf = buf.slice(m.index + m[0].length);
        const data = block.split(/\r?\n/).filter((l) => l.startsWith('data:')).map((l) => l.slice(5).replace(/^ /, '')).join('\n');
        if (data && !closed) s.onmessage?.({ data });
      }
    }
    throw new Error('the stream ended');
  })().catch(() => { if (!closed) s.onerror?.(); });
  return s;
}

const STATUS = { verified: 'Verified', uncertain: 'Needs your call', skipped: 'Not verified', pending: 'Verifying', refuted: 'Refuted', withdrawn: 'Withdrawn' };
const SEV = { high: 0, medium: 1, low: 2 }, STA = { verified: 0, uncertain: 1, skipped: 2, pending: 3 };
const OUTCOME = { posted: 'Posted', posted_edited: 'Posted (edited)', addressed: 'Posted · fixed', resolved: 'Posted · resolved', disputed: 'Posted · disputed', conceded: 'Posted · prism agreed it was wrong', ignored: 'Posted · ignored', skipped: 'Skipped', dismissed: 'Dismissed', accepted: 'Accepted as is' };
const lineRange = (f) => (f.start_line && f.start_line !== f.line ? `L${f.start_line}-${f.line}` : `L${f.line}`);
const diffRow = (cls, o, n, sign, s) => `<tr class="${cls}"><td class="ln">${o || ''}</td><td class="ln">${n || ''}</td><td class="sg">${sign}</td><td class="cd">${esc(s) || ' '}</td></tr>`;
const fmtDur = (ms) => { const s = Math.round(ms / 1000); return s >= 60 ? `${Math.floor(s / 60)}m ${String(s % 60).padStart(2, '0')}s` : `${s}s`; };

// A posted comment's conversation on GitHub, as last fetched, and what prism did in it (replied, resolved, learned).
const THREAD_STATE = { open: 'open', resolved: 'resolved', outdated: 'outdated: the code changed' };
const TALK = { fixed: 'prism checked the fix and resolved it', agree: 'prism agreed and resolved it', stand: 'prism explained why it still applies', answer: 'prism answered' };
function convHTML(r, f) {
  const th = r.submitted && f.thread;
  if (!th) return '';
  const tk = f.talk, n = (th.replies || []).length;
  const did = [tk && TALK[tk.verdict], tk?.learned === 'rule' && 'learned a rule from it', tk?.learned === 'proposal' && 'proposed a rule for an admin',
    tk?.learned === 'held' && 'lesson waits for the merge into the main branch', tk?.learned === 'dropped' && 'lesson not learned',
    tk?.learned === 'asked' && 'asked on the PR whether to remember the lesson', tk?.learned === 'confirmed' && 'lesson confirmed, waits for the merge into the main branch',
    tk?.learned === 'asking' && 'asking the PR’s people to confirm the lesson on GitHub', tk?.learned === 'rejected' && 'lesson dropped on GitHub'].filter(Boolean).join(' · ');
  const link = th.url ? `<a href="${esc(th.url)}" target="_blank" rel="noopener">Open on GitHub ${ICON.external}</a>` : '';
  const head = `${n ? `${n} ${n === 1 ? 'reply' : 'replies'}` : 'No replies'} · ${esc(THREAD_STATE[th.state] || th.state)}${did ? ` · <span class="conv-did">${esc(did)}</span>` : ''}`;
  if (!n) return `<div class="conv muted">${head} ${link}</div>`;
  return `<details class="conv"><summary>${head}</summary>
    ${th.replies.map((x) => `<div class="conv-r"><b>${esc(x.by)}</b>${x.prism ? ' <span class="pill">prism</span>' : ''} <span class="muted">${x.at ? agoHTML(x.at) : ''}</span><p>${inline(esc(x.body))}</p></div>`).join('')}
    ${tk?.lesson ? `<p class="muted">Lesson: ${inline(esc(tk.lesson))}</p>` : ''}${link}</details>`;
}

// Whether what this pull request taught is learned: only a merge into the repository's main branch teaches prism.
// The Learnings tab: why lessons were dropped, those waiting for the merge, and what the pull request taught.
function learnedTab(r) {
  const n = prClosed(r) ? 0 : r.held_lessons || 0;
  return `${r.learn_note ? banner('warning', esc(r.learn_note)) : ''}${n ? `<section class="lrn"><h3>Waiting for the merge</h3><p class="help">${plural(n, 'lesson')} from this PR ${n === 1 ? 'waits' : 'wait'} until it merges into <span class="mono">${esc(r.main_branch || 'the main branch')}</span>: prism learns only from pull requests merged into the main branch.</p><div id="rv-held"></div></section>` : ''}<div id="rv-learned" aria-busy="true"><p class="muted">Loading…</p></div>`;
}

// What a pull request taught prism (hook_learned.go): the lessons waiting for its merge, and
// "Learned from this PR" with the others: where each came from, what happened, the rule and its Undo.
const LEARNED_OUT = { rule: ['Added as a rule', 'green'], admin: ['Waiting for an admin', 'amber'], dropped: ['Dropped', ''], removed: ['Removed since', ''], changed: ['Changed a rule', 'green'], held: ['Waits for the merge', ''], asked: ['Asked on the PR', 'amber'], confirmed: ['Confirmed, waits for the merge', 'green'], asking: ['Asking the PR’s people', 'amber'], signal: ['Signal only', ''] };
const learnedLink = (repo, num) => `#/learned/${repoPath(repo)}/${num}`;
// "#12, #40" (another repository's as owner/name#12), each to what that pull request taught
const prRefsHTML = (prs, repo) => prs.map((p) => `<a href="${learnedLink(p.repo, p.number)}">${p.repo.toLowerCase() === String(repo).toLowerCase() ? '' : esc(p.repo)}#${p.number}</a>`).join(', ');
const PR_REF = /github\.com\/([\w.-]+\/[\w.-]+)\/pull\/(\d+)/gi;
const prRefsOf = (s) => [...String(s || '').matchAll(PR_REF)].map((x) => ({ repo: x[1], number: +x[2] }));
function learnedItemHTML(it, d, admin) {
  const [label, cls] = LEARNED_OUT[it.outcome] || [it.outcome, ''];
  const acts = [it.rule_key && `<a href="#/learnings/${repoPath(d.repo)}?rule=${enc(it.rule_key)}">See the rule</a>`,
    it.rule_key && admin && `<button class="btn quiet sm" type="button" data-undo="${esc(it.rule_key)}">Undo</button>`].filter(Boolean).join('');
  const plain = it.outcome === 'held'; // listed under "Waiting for the merge", which says it
  return `<li><div>${plain ? '' : `<span class="pill${cls ? ` ${cls}` : ''}">${esc(label)}</span> `}${inline(esc(it.rule || it.lesson || it.finding || ''))}</div>
    <div class="sub muted">${esc(it.from)}${it.why && !plain ? ` · ${esc(it.why)}` : ''}</div>${acts ? `<div class="lrn-a">${acts}</div>` : ''}</li>`;
}
// learnedInto draws the panel into el; again() reads it again after an Undo
function learnedInto(el, d, admin, again) {
  const items = d.items.filter((it) => !it.waits);
  el.innerHTML = items.length ? `<section class="lrn"><h3>Learned from this PR</h3>${d.into_main ? '' : '<p class="help">This PR hasn’t merged into the main branch: only what was decided already is here.</p>'}<ul class="lrn-l">${items.map((it) => learnedItemHTML(it, d, admin)).join('')}</ul></section>` : '';
  $$('[data-undo]', el).forEach((b) => (b.onclick = async () => {
    if (!(await confirmDlg({ title: 'Undo this rule?', text: 'It is removed from the rules. The Learnings page’s version history can put it back.', action: 'Undo' }))) return;
    try { await busy(b, 'Undoing…', api(`/api/learned/${repoPath(d.repo)}/${d.number}/undo`, { method: 'POST', body: { rule_key: b.dataset.undo } })); toast('Undone: the rule was removed'); again(); }
    catch (x) { toast(x.message, true); }
  }));
}
// On a phone the review's tabs scroll sideways: the open one stays in view, also once its count is drawn.
function tabInView() {
  const nav = $('.tabs nav', app), on = nav && $('[aria-current]', nav);
  if (!on) return;
  const n = nav.getBoundingClientRect(), a = on.getBoundingClientRect();
  if (a.right > n.right) nav.scrollLeft += a.right - n.right; else if (a.left < n.left) nav.scrollLeft -= n.left - a.left;
}
function learnedPanel(r) {
  Promise.all([api(`/api/reviews/${enc(r.id)}/learned`, { quiet: true }), ME_P]).then(([d, me]) => {
    const el = $('#rv-learned', app), heldEl = $('#rv-held', app), tab = $('.tabs a[data-tab="learned"]', app);
    if (!el || current?.id !== r.id) return;
    const held = d.items.filter((it) => it.waits);
    if (heldEl) heldEl.innerHTML = held.length ? `<ul class="lrn-l">${held.map((it) => learnedItemHTML(it, d, false)).join('')}</ul>` : '';
    learnedInto(el, d, me.error ? true : !!me.admin, () => learnedPanel(r));
    el.removeAttribute('aria-busy');
    if (!heldEl && held.length) el.insertAdjacentHTML('beforeend', `<section class="lrn"><h3>Not settled yet</h3><ul class="lrn-l">${held.map((it) => learnedItemHTML(it, d, false)).join('')}</ul></section>`); // merged a moment ago
    if (!el.innerHTML && !heldEl && !r.learn_note) el.innerHTML = LEARNED_NONE();
    if (tab) tab.innerHTML = `Learnings${d.items.length ? ` <span class="num cnt">${num(d.items.length)}</span>` : ''}`;
    tabInView();
  }, (e) => { const el = $('#rv-learned', app); if (el && current?.id === r.id) { el.removeAttribute('aria-busy'); el.innerHTML = loadError('what this pull request taught', e); } });
}
const LEARNED_NONE = () => emptyState({ icon: 'book', title: 'Nothing learned from this PR yet', text: 'Lessons from replies, Bypass notes and the team’s resolved discussions show here once they are decided.' });
// A pull request's lessons on their own: its review page when it has one, else just the panel.
async function viewLearned(repo, num) {
  const my = NAV, head = pageHeader({ title: `What #${num} taught prism`, meta: [`<span class="mono">${esc(repo)}</span>`] });
  let d, me;
  try { [d, me] = await pace(Promise.all([api(`/api/learned/${repoPath(repo)}/${num}`), ME_P])); } catch (e) { if (my === NAV) mount(head + loadError('what this pull request taught', e)); return; }
  if (my !== NAV) return;
  if (d.review_id) { location.replace(`#/reviews/${enc(d.review_id)}/learned`); return; }
  mount(head + '<div class="rv-learn" id="rv-learned"></div>');
  learnedInto($('#rv-learned', app), d, me.error ? true : !!me.admin, () => viewLearned(repo, num));
  if (!$('#rv-learned', app).innerHTML) $('#rv-learned', app).innerHTML = LEARNED_NONE();
}

// ----- Other repositories (xrepo.go): what a review says about each other repository a change reaches -----
const XR_KIND = { breaks: 'Breaks', needs_change: 'Needs a matching change', may_affect: 'May affect' };
const XR_RANK = { breaks: 0, needs_change: 1, may_affect: 2 };
const XR_PILL = { breaks: ' red', needs_change: ' amber' };
// a finding's other repositories; a review stored before `repos` existed names one in `repo`
const xrOf = (f) => (f.repos?.length ? f.repos : f.repo ? [{ repo: f.repo, kind: 'breaks' }] : []);
// path:line in a repository's default branch on GitHub (HEAD is the default branch there)
// no empty, "." or ".." segment: a model's raw path must not point the link at another repository (xrepo.go githubLine)
const ghLine = (repo, p, n) => (RPC_REPO.test(repo || '') && p && n > 0 && !p.split('/').some((x) => !x || x === '.' || x === '..') ? `https://github.com/${repo}/blob/HEAD/${p.split('/').map(encodeURIComponent).join('/')}#L${n}` : '');
const xrWhere = (repo, p, n) => {
  if (!p) return '';
  const url = ghLine(repo, p, n), t = `${esc(p)}:${n}`;
  return url ? `<a class="mono" href="${esc(url)}" target="_blank" rel="noopener noreferrer">${t}</a>` : `<span class="mono">${t}</span>`;
};
// grouped by repository like otherRepos in Go, the most serious first; the page also lists findings not verified yet
function xrGroups(r) {
  const by = new Map();
  const add = (repo, it) => { const k = repo.toLowerCase(); if (!by.has(k)) by.set(k, { repo, items: [] }); by.get(k).items.push(it); };
  for (const f of r.findings || []) if (!['refuted', 'withdrawn', 'skipped'].includes(f.status)) for (const c of xrOf(f)) add(c.repo, { ...c, f });
  for (const h of r.heads_ups || []) {
    if (!by.get(h.repo.toLowerCase())?.items.some((it) => it.f && it.path === h.path && it.line === h.line)) add(h.repo, { kind: 'may_affect', change: h.note, path: h.path, line: h.line, code: h.code, from: h.from });
  }
  const rank = (it) => (XR_RANK[it.kind] ?? 2) * 10 + (it.f ? SEV[it.f.severity] ?? 3 : 3);
  const gs = [...by.values()];
  gs.forEach((g) => g.items.sort((a, b) => rank(a) - rank(b)));
  return gs.sort((a, b) => rank(a.items[0]) - rank(b.items[0]));
}
// the review page's "Other repositories": a card per repository; a long card collapses the rest, nothing is cut
// The one "Other repositories" section: what this change reaches there (xrepo.go), then the same change suggested
// there (samechange.go).
function xrSection(r) {
  const gs = xrGroups(r), SHOW = 5, same = sameChangeHTML(r);
  if (!gs.length && !same) return '';
  const repos = new Set([...gs.map((g) => g.repo), ...(r.same_change || []).filter((s) => !s.dropped).map((s) => s.repo)]);
  const item = (g, it) => {
    const from = it.f ? `<button class="lnk" type="button" data-xr-go="${esc(it.f.id)}">From: ${inline(esc(it.f.title))}</button>${it.f.status !== 'verified' ? ` <span class="muted">(${esc((STATUS[it.f.status] || it.f.status).toLowerCase())})</span>` : ''}`
      : it.from ? `<span class="muted">Changed here: <span class="mono">${esc(it.from)}</span></span>` : '';
    return `<li class="xr-i" data-kind="${esc(it.kind)}"><span class="pill${XR_PILL[it.kind] || ''}">${XR_KIND[it.kind] || esc(it.kind)}</span>${it.f ? ` <span class="sev" data-sev="${esc(it.f.severity)}">${esc(cap(it.f.severity))}</span>` : ''} ${inline(esc(it.change || it.f?.title || ''))} ${xrWhere(g.repo, it.path, it.line)}${it.code ? `<code class="xr-code">${esc(it.code.trim())}</code>` : ''}${from ? `<div class="xr-from">${from}</div>` : ''}</li>`;
  };
  const card = (g) => {
    const ls = g.items.map((it) => item(g, it));
    const more = ls.length > SHOW ? `<details class="xr-more"><summary>${num(ls.length - SHOW)} more</summary><ul>${ls.slice(SHOW).join('')}</ul></details>` : '';
    const name = RPC_REPO.test(g.repo) ? `<a href="https://github.com/${esc(g.repo)}" target="_blank" rel="noopener noreferrer">${esc(g.repo)}</a>` : esc(g.repo);
    return `<section class="xr-card"><h4 class="mono">${name}</h4><ul>${ls.slice(0, SHOW).join('')}</ul>${more}</section>`;
  };
  return `<details class="xr" open><summary>Other repositories <span class="num cnt">${repos.size}</span></summary>
    ${gs.length ? `<p class="muted">This change reaches code in other repositories. Links open each one’s default branch. “May affect” is a heads-up: no break was found.</p>
    <div class="xr-cards">${gs.map(card).join('')}</div>` : ''}${same}</details>`;
}
// on a finding: each other repository it reaches, what to change there and where
const xrFinding = (f) => {
  const cs = xrOf(f);
  return cs.length ? `<div class="xr-f"><h4>Other repositories</h4><ul>${cs.map((c) => `<li><span class="pill${XR_PILL[c.kind] || ''}">${XR_KIND[c.kind] || esc(c.kind)}</span> <span class="mono">${esc(c.repo)}</span>${c.change ? `: ${inline(esc(c.change))}` : ''} ${xrWhere(c.repo, c.path, c.line)}</li>`).join('')}</ul></div>` : '';
};

// How this review continued from an earlier one (rereview.go): its base, what changed, what was carried or re-checked.
function continuedNote(r) {
  const c = r.continued;
  if (!r.base_review || !c) return '';
  const link = `<a href="#/reviews/${enc(r.base_review)}">${esc(r.base_review)}</a>`;
  const at = r.base_head ? `<span class="mono">${esc(r.base_head.slice(0, 7))}</span>` : 'its commit';
  const files = (n) => plural(n || 0, 'file');
  const head = {
    new_commits: `Continued from review ${link}: ${files(c.changed)} changed since ${at}.`,
    rewritten: `Continued from review ${link} after a rebase or force-push: ${files(c.changed)} changed since ${at}.`,
    same_patch: `Copied from review ${link}: the change is the same as at ${at} (a rebase or a merge of the base), so nothing was reviewed again.`,
    same_head: `Continued from review ${link}: no new commits since ${at}.`,
    recheck: `Re-checked the findings of review ${link}: no new commits since ${at}, so only the verifier ran.`,
    resume: `Resumed review ${link}${c.shards ? `: ${plural(c.shards, 'finished review shard')} reused` : ''}${c.changed ? `${c.shards ? ',' : ':'} ${files(c.changed)} reviewed in this run` : ''}.`,
    guidance: r.guided ? (c.changed ? `${files(c.changed)} changed since ${at}.` : '') : `Run again from review ${link} with guidance${c.changed ? `: ${files(c.changed)} changed since ${at}` : ''}.`, // guidedNote says the rest
  }[c.mode] ?? `Continued from review ${link}.`;
  const more = [c.carried && `${plural(c.carried, 'finding')} carried over`, c.new_engine ? 'Findings re-checked with the new model/prompts' : c.rechecked && `${plural(c.rechecked, 'finding')} checked again`].filter(Boolean);
  const dropped = c.dropped?.length ? `<details><summary>${plural(c.dropped.length, 'finding')} no longer in the PR</summary><ul>${c.dropped.map((x) => `<li><span class="mono">${esc(x.path)}</span>: ${inline(esc(x.title))}</li>`).join('')}</ul></details>` : '';
  const text = `${head}${more.length ? ` ${more.join(' · ')}.` : ''}`.trim();
  return text || dropped ? `<div class="rv-learn">${banner('info', `<p>${text}</p>${dropped}`)}</div>` : '';
}

// A review run again from the chat with the team's notes, and the review it was run again from, link each other.
function guidedNote(r) {
  const g = r.guided, out = [];
  if (g) out.push(banner('info', `Run again with guidance from <b>${esc(g.by || 'the team')}</b>${g.from ? `, continuing from <a href="#/reviews/${enc(g.from)}">the earlier review</a>` : ''}. The review and its verifiers read these notes from the team:<blockquote class="guided-q">${esc(g.text)}</blockquote>`));
  if (r.guided_rerun) out.push(banner('info', `This review was run again with guidance from its chat: <a href="#/reviews/${enc(r.guided_rerun)}">open the newer review</a>.`));
  // posting moved on: only the newest review of the pull request posts more, so say why the buttons are gone
  else if (r.stale) out.push(banner('info', `A newer review of this pull request exists, so more comments are posted from there${r.newer ? `: <a href="#/reviews/${enc(r.newer)}">open the newer review</a>` : ''}.`));
  return out.length ? `<div class="rv-learn">${out.join('')}</div>` : '';
}

// What changed on the pull request since this review read it, other than a push (hook_prdesc.go): a new base, which
// offers Review again, and the re-check of the findings that depend on the title or description.
function prChangeNote(r) {
  const c = r.pr_change, out = [];
  if (!c) return '';
  if (c.base_to) out.push(banner('warning', `This review was against <span class="mono">${esc(c.base_from)}</span>. The pull request now targets <span class="mono">${esc(c.base_to)}</span>. <button class="btn sm" type="button" id="rv-base-again">Review again</button>`));
  const d = c.desc;
  if (d?.state === 'waiting') out.push(banner('info', `The title or description changed. ${esc(d.note)}`));
  if (d?.state === 'checked') out.push(banner('info', d.note ? `The title or description changed. ${esc(d.note)}` : `The title or description changed: ${plural(Object.keys(d.done || {}).length, 'finding')} that ${Object.keys(d.done || {}).length === 1 ? 'depends' : 'depend'} on it checked again${d.no_longer ? `, ${d.no_longer} no longer ${d.no_longer === 1 ? 'applies' : 'apply'}` : ''}.`));
  return out.length ? `<div class="rv-learn">${out.join('')}</div>` : '';
}

// followNote: changes in other repositories this one must follow (dreaming's "explain" switch). Read after the page
// is drawn; reviews of an open pull request read the same list.
function followNote(r) {
  if (prClosed(r)) return;
  api(`/api/repos/${repoPath(repoOf(r))}/follows`, { quiet: true }).then((v) => {
    const fs = (v?.follow || []).filter((f) => f.status === 'open' || f.status === 'missed'), el = $('#rv-fol', app);
    if (!fs.length || !el) return;
    const line = (f) => `<li><span class="mono">${esc(f.from)}</span> #${f.from_pr}: ${(f.keys || []).map((k) => `<span class="mono">${esc(k.key)}</span>${k.how === 'removed' ? ' (removed or renamed)' : ''}, used at <span class="mono">${esc(k.use_at)}</span>`).join('; ')}</li>`;
    el.innerHTML = banner('info', `${plural(fs.length, 'change')} in linked repositories ${fs.length === 1 ? 'needs' : 'need'} following here. The review checks this PR against ${fs.length === 1 ? 'it' : 'them'}:<ul class="fol-l">${fs.map(line).join('')}</ul>`);
  }, () => {});
}

// The review page again, after something changed it (a proposal from the chat applied, a sync): read it and draw it
// in place. The panes shown stay, dimmed, while it reads. Resolves true once drawn. The page stays where it was
// scrolled, once its last step is in (it draws after ME_P; scrolling sooner would stop short on a shorter page);
// `showAt` (a switch of view) shows the finding the review is on instead.
async function reloadReview(r, tab = 'findings', label = 'Refreshing…', showAt = false) {
  if (current?.id !== r.id) return false; // left while its caller waited (a slow post): never drawn over another page
  const my = NAV, y = scrollY;
  let x;
  try { x = await refreshing($('#panes', app), api(`/api/reviews/${enc(r.id)}`), label); } catch (e) { toast(e.message, true); return false; }
  if (my !== NAV) return false;
  for (const k of ['findings', 'files', 'walkthrough', 'checklist', 'questions']) x[k] ||= [];
  x.stats ||= {};
  cleanup(); cleanup = () => {}; current = null;
  await renderReview(x, tab, showAt);
  if (my !== NAV) return false;
  if (!showAt) scrollTo(0, y);
  return true;
}

// A paused or retried review left open: prism continues it by itself (recovery.go), so the page looks again and draws
// what changed (continued in another review, a new time to wait for, not continued).
function followPaused(pane, r, redraw) {
  const my = NAV, was = JSON.stringify([r.resumed_by, r.recovery]);
  const t = setInterval(async () => {
    if (my !== NAV || !pane.isConnected) return clearInterval(t);
    if (document.hidden) return;
    const x = await api(`/api/reviews/${enc(r.id)}`, { quiet: true }).catch(() => null);
    if (!x || my !== NAV || !pane.isConnected || JSON.stringify([x.resumed_by, x.recovery]) === was) return;
    clearInterval(t);
    refreshSummary();
    redraw();
  }, FOLLOW_MS);
}
const FOLLOW_MS = 5000;

// the finding each open review was on, so the page drawn again (a sync, the chat, a comment posted) stays there
const REVIEW_AT = new Map();
// ----- same change suggested -----
// Places in other listed repositories that probably need this pull request's change too (samechange.go), under
// "Other repositories": never findings of this pull request. A person posts one in the pull request's conversation or
// bypasses it; both teach prism, and one set aside isn't suggested again.
const SC_KIND = { security: 'Security fix', bug: 'Bug fix', dependency: 'Dependency bump', other: 'Same code' };
function sameChangeHTML(r) {
  const all = r.same_change || [];
  if (!all.length) return '';
  const shown = all.filter((s) => !s.dropped), out = all.filter((s) => s.dropped);
  const open = r.status === 'done' && !r.replay && !r.stale && !prClosed(r);
  const where = (s) => `${s.path}:${s.line}${s.end_line > s.line ? `-${s.end_line}` : ''}`;
  const by = (s) => (s.bypassed?.by ? ` <span class="muted">· ${esc(s.bypassed.by)}${s.bypassed.at ? `, ${agoHTML(s.bypassed.at)}` : ''}</span>` : '');
  const state = (s) => (s.outcome === 'posted' ? `<p class="bp-note"><span class="pill">Posted</span>${s.posted_url ? ` <a href="${esc(s.posted_url)}" target="_blank" rel="noopener noreferrer">View comment</a>` : ''}</p>`
    : s.outcome ? `<p class="bp-note"><span class="pill">${s.outcome === 'accepted' ? 'Accepted' : 'Discarded'}</span> ${s.bypassed?.reason ? inline(esc(s.bypassed.reason), false) : ''}${by(s)}</p>` : '');
  const card = (s) => `<article class="sc" data-sc="${esc(s.id)}">
      <div class="sc-h"><span class="pill">${esc(SC_KIND[s.kind] || 'Same code')}</span><span class="mono">${esc(s.repo)} · ${esc(where(s))}</span>${s.checked ? '' : '<span class="muted">not checked by a model</span>'}</div>
      <h4>${inline(esc(s.title))}</h4>
      <div class="md">${md(s.body || '')}</div>
      ${s.code ? `<pre class="sc-code" title="${esc(s.repo)}, from line ${s.code_at || s.line}"><code>${esc(s.code)}</code></pre>` : ''}
      ${s.change ? `<details><summary>The change in this pull request · <span class="mono">${esc(s.pr_path)}${s.pr_line ? `:${s.pr_line}` : ''}</span></summary><pre class="sc-code"><code>${esc(s.change)}</code></pre></details>` : ''}
      ${s.dropped && s.why ? `<p class="muted">${inline(esc(s.why), false)}</p>` : ''}
      ${state(s)}
      ${open && !s.dropped && !s.outcome ? '<div class="sc-acts"><button class="btn sm" type="button" data-sc-post>Post comment</button><button class="btn sm" type="button" data-sc-bp title="Set this aside and tell prism why: it stops suggesting it">Bypass</button></div><div class="sc-x" hidden></div>' : ''}
    </article>`;
  // part of the one "Other repositories" section (xrSection); a long list stays collapsed: nothing is cut
  return `<details class="sc-sec"${shown.length && shown.length <= 5 ? ' open' : ''}><summary>Same change suggested <span class="num cnt">${shown.length}</span></summary>
      <p class="muted">These repositories don’t depend on this one but have the same code, so the change probably belongs there too. Not counted as findings of this pull request.</p>
      ${shown.map(card).join('')}
      ${out.length ? `<details><summary>Ruled out by the model · ${out.length}</summary>${out.map(card).join('')}</details>` : ''}
    </details>`;
}
function wireSameChange(root, r) {
  const call = (s, body) => api(`/api/reviews/${enc(r.id)}/same/${enc(s.id)}`, { method: 'POST', body });
  $$('[data-sc]', root).forEach((el) => {
    const s = (r.same_change || []).find((x) => x.id === el.dataset.sc);
    const post = $('[data-sc-post]', el), bp = $('[data-sc-bp]', el), box = $('.sc-x', el);
    if (!s || !post) return;
    post.onclick = () => busy(post, 'Posting…', async () => {
      try {
        const res = await call(s, { action: 'post' });
        toast('Comment posted', res.url ? { action: { label: 'View comment', href: res.url } } : {});
        await reloadReview(r, 'findings');
      } catch (e) { toast(e.message, true); }
    });
    bp.onclick = () => drawBypass(box, `sc-${s.id}`, `future reviews of ${repoOf(r)}`, 'that copy is only used in tests', async (kind, note) => {
      // the reason and the note only: the server writes the label, the outcome and the rule
      const res = await call(s, { action: 'bypass', kind, note });
      toast(bypassedToast(res));
      await reloadReview(r, 'findings');
    }, () => { box.hidden = true; box.innerHTML = ''; });
  });
}

// "Bypass": one place to set a finding (or a same-change suggestion) aside, saying why: the reasons are the server's
// (bypassKinds in decisions.go). "prism is wrong" dismisses it; the others accept it as is (right, but fine here).
// The outcome teaches prism what this team waves through; a note typed with it is also saved as a rule (for
// security, data and high-severity findings, an admin confirms it first).
const BYPASS = [['accepted', 'Accepted risk'], ['notours', 'We don’t do this here'], ['na', 'Not applicable'], ['wrong', 'prism is wrong']];
// drawBypass draws the Bypass form in box and calls send(kind, note); what prism remembers it for is about (plain
// text: escaped here), eg an example reason.
function drawBypass(box, idp, about, eg, send, cancel) {
  box.hidden = false;
  box.innerHTML = `<form class="teach"><div class="fl" id="${esc(idp)}-bp-l">Why bypass it? prism remembers this for ${esc(about)}.</div>
    <div class="seg" role="radiogroup" aria-labelledby="${esc(idp)}-bp-l">${BYPASS.map(([v, l], i) => `<label><input type="radio" name="${esc(idp)}-bpk" value="${v}"${i ? '' : ' checked'}><span>${l}</span></label>`).join('')}</div>
    <div class="row"><input autocomplete="off" maxlength="500" aria-label="Reason (optional)" placeholder="Reason (optional), e.g. ${esc(eg)}"><button class="btn sm primary">Bypass</button><button class="lnk" type="button">Cancel</button></div></form>`;
  $('input[type="radio"]', box).focus();
  $('.lnk', box).onclick = cancel;
  $('form', box).onsubmit = (e) => {
    e.preventDefault();
    const note = $('input[aria-label]', box).value.trim(), kind = $('input[type="radio"]:checked', box)?.value || 'accepted';
    busy($('.btn', box), 'Saving…', async () => { try { await send(kind, note); } catch (err) { toast(err.message, true); } });
  };
}
const bypassedToast = (res) => (res.learned === 'proposal' ? 'Bypassed. Your reason goes to an admin before it becomes a rule'
  : res.learned === 'none' ? 'Bypassed. Your reason was too short to become a rule' : res.github ? `Bypassed: ${res.github}` : 'Bypassed. prism will remember it');

// Resolves once the Review tab is drawn (its last step comes in after ME_P).
function renderReview(r, tab, showAt = false) {
  const base = `#/reviews/${enc(r.id)}`, repo = repoOf(r), rid = enc(r.id);
  const failed = r.status === 'error';
  const E = loadEdits(r.id);
  E.sel ??= {}; E.text ??= {}; E.more ??= {}; delete E.tab; delete E.step;
  // nothing left to keep (a posted review, the last tick cleared): the key goes, or keys pile up to the storage cap
  const save = () => {
    const empty = ![E.sel, E.text, E.more].some((o) => Object.keys(o).length) && E.body == null && E.event == null;
    try { if (empty) localStorage.removeItem(editsKey(r.id)); else localStorage.setItem(editsKey(r.id), JSON.stringify(E)); } catch {}
  };
  // mirrors summaryEntry in render.go: these are already written into summary_body (an unconfirmed cross-repo finding is not)
  const inSummary = (f) => (f.status === 'verified' && !f.in_diff) || (f.status === 'uncertain' && f.severity !== 'low' && !f.repo);
  // its comment is on GitHub (posted, and whatever happened to it there since)
  const wasPosted = (f) => /^(posted|addressed|resolved|disputed|ignored|conceded)/.test(f.outcome || '');
  // carried over from a review that posted it: its comment is on GitHub already (the server won't post it again)
  const earlier = (f) => !!f.carried_from && wasPosted(f);
  const canInc = (f) => f.status !== 'refuted' && f.status !== 'withdrawn' && !(!f.in_diff && inSummary(f)) && !earlier(f);
  // found again by this review, but prism's comment from an earlier review is still on the PR
  const ALREADY = 'Already raised on this PR by an earlier prism review.';
  const setAside = (f) => f.outcome === 'dismissed' || f.outcome === 'accepted' || !!f.accepted || !!f.bypassed; // bypassed: dismissed as wrong, or accepted as is
  // after the review was posted (by prism or a person): a finding it left out that a person can still post (/more),
  // from the newest review of the pull request only (an older one's head is behind the code), and never one whose
  // comment is on the pull request already (inc)
  const canMore = (f) => !!r.submitted && !r.stale && canInc(f) && !inc(f) && !setAside(f) && f.status !== 'pending' && !(f.status === 'skipped' && f.verifier_reason === ALREADY) && !prClosed(r);
  // a submitted review opened in a fresh browser reads what was done from outcome (read-only)
  const outInc = (f) => (f.outcome ? wasPosted(f) : undefined);
  // prism posts (or posted, or had nothing to post), or it can't be posted: the page is read-only
  const settledView = !personPosts(r) || prClosed(r);
  // once posted, what is on GitHub is what was posted: a finding prism left out isn't, whatever was preselected, unless
  // prism left it out because its comment was on the pull request already (on_pr, or selected in a settled review).
  // Before that, a person's ticks count only on a review held for a person: prism posts its own selection.
  // A finding a person set aside is never in a post that is still to come (the server leaves it out too).
  const inc = (f) => canInc(f) && (r.submitted ? wasPosted(f) || !!f.on_pr || (!!r.submitted.none && !!f.selected) : !setAside(f) && ((personPosts(r) ? E.sel[f.id] : undefined) ?? outInc(f) ?? f.selected));
  const decided = (f) => E.sel[f.id] !== undefined || !!OUTCOME[f.outcome];
  const text = (f) => E.text[f.id] ?? f.comment;
  const body = () => E.body ?? r.summary_body;
  const included = () => r.findings.filter(inc);
  const byId = Object.fromEntries(r.findings.map((f) => [f.id, f]));
  const live = r.findings.filter((f) => f.status !== 'refuted' && f.status !== 'withdrawn')
    .sort((a, b) => (SEV[a.severity] ?? 3) - (SEV[b.severity] ?? 3) || (STA[a.status] ?? 4) - (STA[b.status] ?? 4) || a.path.localeCompare(b.path) || a.line - b.line);
  const ORDER = { uncertain: 0, pending: 0, verified: 1, skipped: 2 };
  const items = [...live].sort((a, b) => (ORDER[a.status] ?? 3) - (ORDER[b.status] ?? 3) || (SEV[a.severity] ?? 3) - (SEV[b.severity] ?? 3));

  const tabs = [['findings', 'Review', '']];
  if (!(failed && !r.files.length)) tabs.push(['files', 'Files changed', r.files.length]);
  if (!(failed && !r.explainer)) tabs.push(['explainer', 'Explainer', '']);
  tabs.push(['learned', 'Learnings', prClosed(r) ? '' : r.held_lessons || '']); // learnedPanel counts them all once read

  mount(reviewHeader(r) + continuedNote(r) + guidedNote(r) + prChangeNote(r) + '<div class="rv-learn" id="rv-fol"></div>' + `<div class="tabs">
      <nav aria-label="Review sections">${tabs.map(([k, l, n]) => `<a href="${base}/${k}" data-tab="${k}">${l}${n !== '' ? ` <span class="num cnt">${n}</span>` : ''}</a>`).join('')}</nav>
      <div class="tabs-r">${r.submitted ? `<button class="btn sm" type="button" id="gh-sync" aria-label="Sync comments" title="Sync comments: checks replies, resolved conversations and fixes. To review new code, use Review latest code.">${ICON.chat}<span class="lb">Sync comments</span></button>` : ''}<button class="btn sm" type="button" id="rerun" aria-label="Review latest code" title="Review latest code: gets the newest commits and reviews them. Comments already posted are not posted again.">${ICON.refresh}<span class="lb">Review latest code</span></button>${failed || !items.length ? '' : `<button class="prog" type="button" id="prog" title="Go to the submit step"><span id="prog-t"></span><span class="bar" aria-hidden="true"><i id="prog-f"></i></span></button>`}</div>
    </div>
    <div id="panes"></div>`);
  const panesEl = $('#panes', app);
  wireReviewHeader(r);
  followNote(r);
  const rerun = () => openNewReview({ url: r.input_url || r.pr.url, depth: r.depth || r.preset?.name });
  $('#rerun', app).onclick = rerun;
  const again = $('#rv-base-again', app);
  if (again) again.onclick = rerun;
  const sync = $('#gh-sync', app);
  // the page is drawn again with the new outcomes, conversations and check time; the new button says it's done
  if (sync) sync.onclick = () => busy(sync, 'Syncing…', async () => {
    try {
      const x = await api(`/api/reviews/${enc(r.id)}/watch`, { method: 'POST' });
      toast(x.changed ? `${plural(x.changed, 'comment')} updated` : 'Comments are up to date');
      summaryStale();
      const focus = document.activeElement === sync;
      if (await reloadReview(r, curTab)) { const b = $('#gh-sync', app); if (focus) b?.focus(); okMark(b, 'Synced'); }
    } catch (e) { toast(e.message, true); }
  });

  const counts = () => {
    const k = items.filter((f) => !canInc(f) || decided(f)).length;
    if ($('#prog-t')) { $('#prog-t').innerHTML = r.submitted ? (r.submitted.none ? 'Nothing new to post' : r.submitted.auto ? 'Posted by prism' : 'Posted') : !personPosts(r) ? (r.deferred ? 'Waiting' : postStuck(r) ? 'Needs attention' : 'Posting') : `${num(k)} of ${num(items.length)} decided`; $('#prog-f').style.width = `${r.submitted ? 100 : items.length ? k / items.length * 100 : 0}%`; }
  };
  let onSel = null; // the one-page view redraws its last step when a selection changes
  const setInc = (id, v) => { E.sel[id] = v; save(); $$(`input[data-id="${id}"]`).forEach((i) => (i.checked = v)); counts(); onSel?.(); };
  // posts findings left out of a posted review as one more comment review, then shows the review again
  const postMore = async (fs) => {
    let res;
    try { res = await api(`/api/reviews/${rid}/more`, { method: 'POST', body: { comments: fs.map((f) => ({ finding_id: f.id, body: text(f) })) } }); } catch (err) {
      if (err.status === 409) await reloadReview(r, curTab); // the page is behind (on the pull request already, bypassed): its button goes
      throw err;
    }
    fs.forEach((f) => delete E.more[f.id]); save();
    toast(`${plural(res.posted, 'comment')} posted`, { action: { label: 'View comments', href: res.url } });
    summaryStale();
    await reloadReview(r, curTab);
  };
  // what a bypassed finding shows: discarded (never posted), or accepted or withdrawn on the pull request, with why,
  // by whom and what prism did there. A bypass says that itself (said: replied and resolved, or why it didn't reply),
  // so "thread resolved" is added only without one: a thread resolved earlier wasn't resolved by this bypass
  const resolvedNote = (f) => (f.talk?.resolved && !f.bypassed ? ', thread resolved' : '');
  const bypassWhat = (f) => (f.accepted ? `Accepted${resolvedNote(f)}` : f.outcome === 'conceded' ? `Posted, then withdrawn${resolvedNote(f)}`
    : f.outcome === 'dismissed' && f.bypassed?.reason?.startsWith('prism is wrong') ? 'Discarded: prism was wrong' : 'Discarded');
  const bypassNote = (f) => (setAside(f) && (f.bypassed || f.accepted || f.outcome === 'accepted')
    ? `<p class="bp-note"><span class="pill">${bypassWhat(f)}</span> ${f.bypassed?.reason ? inline(esc(f.bypassed.reason), false) : ''}${f.bypassed?.by ? ` <span class="muted">· ${esc(f.bypassed.by)}${f.bypassed.at ? `, ${agoHTML(f.bypassed.at)}` : ''}</span>` : ''}${f.bypassed?.said ? ` <span class="muted">· ${esc(f.bypassed.said)}</span>` : ''}</p>` : '');
  // Bypass is offered only on what is still open: not set aside, and not withdrawn by prism (the server refuses both)
  const bypassable = (f) => !setAside(f) && f.outcome !== 'conceded' && f.status !== 'withdrawn';
  // its comment is on the pull request, from this review or an earlier one (found again, or carried over)
  const onPR = (f) => (wasPosted(f) && f.in_diff) || (f.status === 'skipped' && f.verifier_reason === ALREADY);
  const bypassBtn = (attr) => `<button class="btn" type="button" ${attr} title="Set this aside and tell prism why: it learns what your team accepts">Bypass</button>`;
  // a finding's Bypass: a comment already on the pull request (from this review or an earlier one) gets a reply in its
  // thread, which the server writes from the reason and the note, and then resolves
  const bypassForm = (box, f, idp, done, cancel) => {
    const onGH = onPR(f) && !prClosed(r);
    drawBypass(box, idp, `future reviews of ${repo}${onGH ? ', and replies with it in the comment’s thread, then resolves it' : ''}`,
      'this endpoint is internal, so no rate limit is needed', async (kind, note) => {
        const res = await api(`/api/reviews/${rid}/learn`, { method: 'POST', body: { finding_id: f.id, kind, note } });
        if (res.finding) Object.assign(f, res.finding);
        delete E.more[f.id]; save();
        toast(bypassedToast(res));
        done();
      }, cancel);
  };
  const moreBtn = (f) => `<button class="btn sm" type="button" data-more-one="${esc(f.id)}" title="Post this comment on the pull request now">Post comment</button>`;
  const wireMore = (el, f) => {
    const b = $(`[data-more-one="${CSS.escape(f.id)}"]`, el);
    if (b) b.onclick = () => busy(b, 'Posting…', async () => { try { await postMore([f]); } catch (err) { toast(err.message, true); } });
  };
  let triageGo = null, triageKey = null, drawn = null;
  $('#prog')?.addEventListener('click', () => { if (curTab !== 'findings') location.hash = `${base}/findings`; setTimeout(() => triageGo?.(Infinity), 0); });

  // ----- the comment component -----
  const newSide = (f) => {
    const file = r.files.find((x) => x.path === f.path), from = f.start_line || f.line, out = [];
    for (const h of file?.hunks || []) for (const l of h.lines) if (l.t !== '-' && l.n >= from && l.n <= f.line) out.push(l);
    return out;
  };
  const codeBlock = (f, inl) => {
    const fig = (caption, rows) => `<figure class="cmt-code"><figcaption>${caption}</figcaption><div class="diff-wrap"><table class="diff">${rows}</table></div></figure>`;
    if (f.suggestion && f.in_diff) {
      // show only the lines the suggestion really changes, with 2 lines of context
      const from = f.start_line || f.line, old = newSide(f), neu = f.suggestion.replace(/\n$/, '').split('\n');
      const same = (x, y) => x.trimEnd() === y.trimEnd();
      let p = 0; while (p < old.length && p < neu.length && same(old[p].s, neu[p])) p++;
      let q = 0; while (q < old.length - p && q < neu.length - p && same(old[old.length - 1 - q].s, neu[neu.length - 1 - q])) q++;
      if (p === old.length && p === neu.length) p = q = 0;
      const shift = (neu.length - q - p) - (old.length - q - p);
      const ctx = (ls, k = 0) => ls.map((l) => diffRow('', l.n, l.n + k, ' ', l.s)).join('');
      const rows = ctx(old.slice(Math.max(0, p - 2), p))
        + old.slice(p, old.length - q).map((l) => diffRow('d', l.n, '', '-', l.s)).join('')
        + neu.slice(p, neu.length - q).map((s, i) => diffRow('a', '', from + p + i, '+', s)).join('')
        + ctx(old.slice(old.length - q, old.length - q + 2), shift);
      return fig('Suggested change', rows);
    }
    const ls = inl ? [] : newSide(f).slice(-8);
    return ls.length ? fig('Code', ls.map((l) => diffRow('', l.o, l.n, ' ', l.s)).join('')) : '';
  };
  // The review's chat, in the dock (a finished review only). "Ask about this" opens it with the finding referenced
  // in the composer. Drawn again after an apply, the page keeps the same conversation (the same dock key).
  const chatKey = `review:${r.id}`, nav = NAV, canChat = r.status === 'done';
  if (canChat) ME_P.then((me) => {
    if (nav !== NAV || !app.contains(panesEl)) return; // left, or drawn again meanwhile
    chatDock(reviewChatSpec(r, !!(me.user || me.via_token || me.admin), {
      goFinding: (id) => { const i = items.findIndex((x) => x.id === id); show('findings'); if (i >= 0) setTimeout(() => triageGo?.(i), 0); },
      changed: (p) => { // the findings list follows at once: read the review again and draw it
        if (p?.op === 'edit') delete E.text[p.finding_id];
        if (p?.op === 'withdraw') delete E.sel[p.finding_id];
        save();
        reloadReview(r);
      },
      openFiles: (path, line) => openFiles(path, line),
    }));
  });
  const askAbout = (f) => { if (DOCK.key !== chatKey) return; dockSet(true, false); DOCK.chat.spec.about(f); };
  // labels for what a person did to a finding from the chat
  const chatLabels = (f) => `${f.source === 'chat' ? `<span class="pill" title="${esc(f.added ? `Added by ${f.added.by}: ${f.added.reason || ''}` : 'Added from the review’s chat')}">Added from chat</span>` : ''}${f.edited?.length ? `<span class="pill" title="${esc(f.edited.map((e) => `${e.by || ''}: ${e.reason || ''}`).join('\n'))}">Corrected in chat</span>` : ''}`;

  // what people did on the pull request to prism's own comment for a finding (hook_prism_own.go)
  const byWho = (n) => (n.by ? ` by ${n.by}` : '');
  const prLabels = (f) => `${f.removed ? `<span class="pill" title="prism won’t post it again on this pull request">Removed on the pull request${esc(byWho(f.removed))}</span>` : ''}${f.person_edited ? `<span class="pill" title="${esc(`prism keeps their text: ${f.person_edited.body || ''}`)}">Edited${esc(byWho(f.person_edited))}</span>` : ''}${f.review_dismissed ? `<span class="pill" title="prism won’t post it again on this commit">Review dismissed${esc(byWho(f.review_dismissed))}</span>` : ''}`;

  const cmt = (f, variant) => {
    const inl = variant === 'inline', pre = inl ? 'ci' : 'c', id = esc(f.id);
    const el = document.createElement('article');
    el.className = 'cmt'; el.id = `${pre}-${f.id}`; el.dataset.id = f.id; el.dataset.sev = f.severity; el.dataset.status = f.status;
    el.setAttribute('aria-labelledby', `${pre}-${f.id}-t`);
    const incCtl = earlier(f) ? `<span class="cmt-inc" title="${esc(`Posted by an earlier review (carried over from ${f.carried_from})`)}">Posted earlier</span>`
      : setAside(f) && !wasPosted(f) ? '<span class="cmt-inc">Discarded</span>' : !canInc(f) ? '<span class="cmt-inc">In summary</span>'
      : settledView && onPR(f) && !(r.submitted && wasPosted(f)) ? '<span class="cmt-inc" title="An earlier prism review of this pull request posted it">On the pull request</span>'
      : r.submitted ? (wasPosted(f) ? '<span class="cmt-inc">Posted</span>' : inc(f) ? '<span class="cmt-inc" title="Another prism review of this pull request posted it">On the pull request</span>' : canMore(f) ? `<span class="cmt-inc">${moreBtn(f)}</span>` : '<span class="cmt-inc">Not posted</span>')
      : settledView ? `<span class="cmt-inc">${inc(f) && !prClosed(r) ? (r.deferred ? 'Waiting' : 'Posting') : 'Not posted'}</span>` // read-only: nothing to tick
      : `<label class="cmt-inc"><input type="checkbox" data-id="${id}"${inc(f) ? ' checked' : ''}> ${f.in_diff ? 'Include' : 'Add to summary'}</label>`;
    const long = String(f.body || '').split('\n').length > 12;
    el.innerHTML = `<div class="cmt-label"><span class="sev" data-sev="${esc(f.severity)}">${esc(cap(f.severity))}</span><span class="cat">${esc(CAT[f.category] || cap(f.category))}</span><span class="vs" data-status="${esc(f.status)}">${f.status === 'pending' ? '<span class="spin"></span>' : ''}${esc(STATUS[f.status] || f.status)}</span>${f.advisory?.advisory ? `<a class="pill adv-pill" href="${esc(f.advisory.advisory.url)}" target="_blank" rel="noopener noreferrer" title="From OSV.dev, not from the model: the verifier doesn’t check it">Known vulnerability · ${esc(advLabel(f.advisory.advisory))}${f.advisory.more?.length ? ` +${f.advisory.more.length}` : ''}</a>` : ''}${chatLabels(f)}${prLabels(f)}${f.in_diff ? '' : '<span class="od">Outside diff</span>'}
        ${inl ? `<span class="cmt-loc">Comment on ${lineRange(f)}</span>` : `<a class="cmt-loc mono" href="${base}/files" data-path="${esc(f.path)}" data-line="${f.line}" title="${esc(f.path)}">${esc(f.path.split('/').pop())}:${lineRange(f).slice(1)}</a>`}${incCtl}</div>
      <h3 class="cmt-title" id="${pre}-${id}-t" tabindex="-1">${inline(esc(f.title))}</h3>
      <div class="cmt-body md${long ? ' long' : ''}">${md(f.body)}</div>
      ${long ? '<button class="lnk cmt-more" type="button">Show more</button>' : ''}
      ${xrFinding(f)}
      ${codeBlock(f, inl)}
      <div class="cmt-rows">
        ${f.verifier_reason ? `<details><summary>${f.status === 'uncertain' ? 'Why it needs your call' : 'Verifier reasoning'} <span class="num">${Number(f.confidence || 0).toFixed(2)}</span></summary><div class="md">${md(f.verifier_reason)}</div></details>` : ''}
        <details data-k="edit"><summary>Edit comment<span class="muted edited"></span></summary><div></div></details>
        <button class="lnk cmt-ask" type="button">Ask about this</button>
        <div class="cmt-foot"></div>
      </div>`;
    $('input[data-id]', el)?.addEventListener('change', (e) => setInc(f.id, e.target.checked));
    wireMore(el, f);
    $('.cmt-more', el)?.addEventListener('click', (e) => { $('.cmt-body', el).classList.remove('long'); e.target.remove(); });
    const edited = () => { $('.edited', el).textContent = E.text[f.id] != null ? ' (edited)' : ''; };
    edited();
    const ed = $('[data-k="edit"]', el);
    ed.addEventListener('toggle', () => {
      if (!ed.open) return;
      const box = ed.lastElementChild;
      box.innerHTML = '<div></div><button class="lnk ed-reset" type="button">Reset</button>';
      const ta = editor(box.firstElementChild, text(f), (v) => { E.text[f.id] = v; save(); edited(); }, 200, repo);
      $('.ed-reset', box).onclick = () => { delete E.text[f.id]; save(); ta.value = f.comment; edited(); };
    });
    $('.cmt-ask', el).onclick = () => askAbout(f);
    const foot = $('.cmt-foot', el);
    const footDefault = () => {
      foot.innerHTML = setAside(f) ? bypassNote(f) || '<span class="muted">Discarded</span>' : bypassable(f) ? bypassBtn('data-k="bypass"') : '';
      const bp = $('[data-k="bypass"]', foot);
      if (bp) bp.onclick = () => bypassForm(foot, f, `${pre}-${id}`, () => {
        if (canInc(f) && !r.submitted) setInc(f.id, false);
        if (!wasPosted(f)) $('.cmt-inc', el)?.replaceChildren(Object.assign(document.createElement('span'), { textContent: 'Discarded' }));
        footDefault(); onSel?.();
      }, footDefault);
    };
    footDefault();
    return el;
  };

  const failedView = (pane) => {
    const rc = r.recovery;
    const rcBanner = rc && banner(rc.state === 'needs_attention' ? 'critical' : 'warning', `<b>${esc(recoveryLine(rc))}</b>
        ${rc.state === 'needs_attention' ? `<p>${esc(rc.fix || '')}</p>` : `<p>prism continues it by itself${rc.until ? ` ${untilHTML(rc.until)}` : rc.reason === 'budget' ? ' when the monthly budget allows' : ''}, from where it stopped. Resume starts it now.</p>`}
        ${rc.done ? `<p class="muted">${esc(rc.done)}</p>` : ''}${rc.attempts > 1 ? `<p class="muted">Attempt ${num(rc.attempts)}</p>` : ''}
        <details><summary>Details</summary><p class="muted">${esc(cap(r.error || ''))}</p></details>`);
    // it carried on in another review: nothing to run again, whatever stopped this one
    const contBanner = r.resumed_by && banner('info', `<b>Continued in another review</b><p>This review stopped before it finished, and review <a href="#/reviews/${enc(r.resumed_by)}">${esc(r.resumed_by)}</a> carried on from there.</p>
        ${r.error ? `<details><summary>Details</summary><p class="muted">${esc(cap(r.error))}</p></details>` : ''}`);
    pane.innerHTML = `<div class="tri"><div class="tri-main">${r.resumed_by ? contBanner : rcBanner ? rcBanner : r.stopped ? banner('info', `<b>Review stopped</b><p>${r.error && r.error !== STOPPED_BY_YOU ? `${esc(cap(r.error.replace(/^Stopped: /, '')))}, so prism stopped this review before it finished.` : 'You stopped this review before it finished.'} Run it again to get findings.</p>`) : banner('critical', `<b>Review failed</b><p>${esc(cap(r.error))}</p>
        ${/limit/i.test(r.error || '') ? `<p class="muted">${/5-hour|claude usage/i.test(r.error || '') ? 'Claude usage resets on a rolling window. Run the review again after the reset time.' : 'The model provider’s usage limit was reached. Run the review again once it resets, or raise the limit with your provider.'}</p>` : ''}
        ${r.explain_error && r.explain_error !== r.error ? `<p class="muted">Explainer: ${esc(r.explain_error)}</p>` : ''}`)}
      <div class="rv-acts">${r.resumed_by || r.replaced_by ? '' : '<button class="btn primary" type="button" id="resume" title="Continue where it stopped: what it finished is kept, only the rest runs">Resume</button> '}<button class="btn${r.resumed_by || r.replaced_by ? ' primary' : ''}" type="button" id="retry">Review latest code…</button></div>
      <details class="evlog"><summary>What happened</summary><div class="log" aria-label="The review's progress feed"></div></details></div></div>`;
    $('#retry', pane).onclick = rerun;
    const resume = $('#resume', pane);
    if (resume) resume.onclick = () => busy(resume, 'Resuming…', async () => {
      const go = (confirm) => api(`/api/reviews/${rid}/resume`, { method: 'POST', body: confirm ? { confirm: true } : {} });
      try {
        let res;
        try { res = await go(false); }
        catch (x) {
          if (x.status !== 409 || !/^Confirm/.test(x.message) || !(await confirmDlg({ title: 'Resume anyway?', text: x.message, action: 'Resume' }))) throw x;
          res = await go(true);
        }
        summaryStale();
        toast('Resumed');
        location.hash = `#/reviews/${enc(res.id)}`;
      } catch (x) { toast(x.message, true); }
    }, { lock: [$('#retry', pane)] });
    if (rc && !r.resumed_by) followPaused(pane, r, () => reloadReview(r, curTab));
    const ev = $('.evlog', pane);
    ev.addEventListener('toggle', () => { if (ev.open && !ev.dataset.loaded) { ev.dataset.loaded = '1'; eventLog($('.log', ev), r); } });
  };

  // ----- review tab: one finding at a time, then submit -----
  const triage = (pane) => {
    if (failed) return failedView(pane);
    const refuted = r.findings.filter((f) => f.status === 'refuted' && !wasPosted(f) && !f.on_pr), withdrawn = r.findings.filter((f) => f.status === 'withdrawn');
    // posted (by this review or another), then refuted when the description was edited (hook_prdesc.go): their comments
    // are still on the pull request
    const dropped = r.findings.filter((f) => f.status === 'refuted' && (wasPosted(f) || f.on_pr));
    const riskThen = r.risk_before_edit ? ' at review time' : ''; // judged before that edit
    const N = items.length;
    const listView = N > 0 && pref('rvview', 'steps') === 'list'; // every finding on one page, then the last step
    // a settled review opens on its outcome (whatever was saved in this browser), one held for a person on its first
    // undecided finding
    let at = settledView ? -1 : items.findIndex((f) => canInc(f) && !decided(f));
    if (at < 0) at = N;
    const was = REVIEW_AT.get(r.id); // a redraw (sync, chat, a posted comment) or a switch of view comes back to the same finding
    if (was) { const i = was === '#end' ? N : items.findIndex((f) => f.id === was); if (i >= 0) at = i; }
    const keep = at; // the one-page view shows every finding: its `at` is the last step, and it scrolls to `keep`
    if (listView) at = N;
    const VS = { verified: 'verified by a second pass', uncertain: 'the verifier is unsure', pending: 'still verifying', skipped: 'not verified' };
    const pathCell = (p) => { const i = p.lastIndexOf('/'); return `<a class="wt-path" href="${base}/files" data-path="${esc(p)}">${i >= 0 ? `<span class="d">${esc(p.slice(0, i + 1))}</span>` : ''}<span class="b">${esc(p.slice(i + 1))}</span></a>`; };
    const dur = Object.values(r.timings || {}).reduce((a, x) => a + x, 0) || (r.runs || []).reduce((a, x) => a + (x.duration_ms || 0), 0);
    const runs = r.runs || [], turns = runs.reduce((a, x) => a + (x.turns || 0), 0), lastRL = [...runs].reverse().find((x) => x.rate_limit)?.rate_limit, unread = r.coverage?.unread_files || [];
    const details = [
      ['Depth', r.preset && `${esc(cap(r.preset.name))}${r.preset.reason ? `<span class="muted"> · ${esc(r.preset.reason)}</span>` : ''}`],
      ['Model', r.model && esc(r.model)],
      ['Duration', dur && num(fmtDur(dur))],
      ['Model runs', runs.length && `<span title="${esc(runsTitle(runs))}">${num(runs.length)} ${runs.length === 1 ? 'run' : 'runs'} · ${num(turns)} turns</span>`],
      ['Tokens', runsTokens(runs)],
      ['Subscription', lastRL && `<span title="As Claude Code reported it at the end of this review">${pct(lastRL.five_hour)} of the 5-hour window after this review</span>`],
      ['Usage warning', r.usage_warning && esc(r.usage_warning)],
      ['Head', r.pr.head_sha && mono(r.pr.head_sha.slice(0, 7))],
      ['Unread files', unread.length && `<a href="${base}/files" title="${esc(unread.join('\n'))}">${num(unread.length)} ${unread.length === 1 ? 'file' : 'files'}</a> <span class="muted">not inspected beyond the diff</span>`],
    ].filter(([, v]) => v);
    const rows = (ds) => ds.map(([k, v]) => `<div><dt>${k}</dt><dd>${v}</dd></div>`).join('');
    const dl = details.length ? `<dl class="dl sm">${rows(details)}</dl>` : '';
    const about = `<details class="tri-about"><summary>About this PR${r.risk ? ` ${riskBadge(r.risk, ` risk${riskThen}`)}` : ''}</summary><div class="tri-about-b">
        <div class="md">${md(r.summary || '')}</div>
        ${r.risk_reason ? `<p class="muted">${inline(esc(r.risk_reason))}</p>` : ''}
        ${r.questions.length ? `<h4>Questions for the author</h4><ol class="md">${r.questions.map((q) => `<li>${inline(esc(q))}</li>`).join('')}</ol>` : ''}
        ${r.walkthrough.length ? `<h4>What changed</h4><table class="plain"><tbody>${r.walkthrough.map((w) => `<tr><td>${pathCell(w.path)}</td><td>${inline(esc(w.change))}</td></tr>`).join('')}</tbody></table>` : ''}
        ${r.pr.body ? `<h4>Description by ${esc(r.pr.author || 'the author')}</h4><div class="md">${md(r.pr.body)}</div>` : ''}
        ${dl ? `<div class="about-dl"><h4>Details</h4>${dl}</div>` : ''}
      </div></details>`;
    const sideRows = [r.risk && ['Risk', riskBadge(r.risk, riskThen)], r.pr.author && ['Author', `${avatar(r.pr.author_avatar, 16)} ${esc(r.pr.author)}`], ...details].filter(Boolean);
    const side = sideRows.length ? `<aside class="tri-side" aria-label="Review details"><h3>Details</h3><dl class="dl sm">${rows(sideRows)}</dl></aside>` : '';
    const held = !r.submitted && personPosts(r) && !settledView
      ? banner(r.post_error ? 'warning' : 'info', r.post_error ? `prism couldn’t post this review: ${esc(r.post_error)}. Go through the findings, then post it at the end.` : 'This review waits for you: posting is held for a person on this repository. Choose Post or Skip for each finding, then post it at the end.')
      : '';
    // what people did on the pull request to prism's summary comment and its reviews (hook_prism_own.go)
    const who = (n) => esc(n.by || 'Someone');
    const prOwn = `${r.summary_gone ? banner('info', `${who(r.summary_gone)} deleted prism’s summary comment on the pull request. prism posts a new one when it reviews a new push. ${r.stale ? `A newer review of this pull request posts it${r.newer ? `: <a href="#/reviews/${enc(r.newer)}">open the newer review</a>` : ''}.` : '<button class="btn sm" type="button" data-post-summary>Post summary</button>'}`) : ''}${r.summary_edited && !r.summary_gone ? banner('info', `${who(r.summary_edited)} edited prism’s summary comment. prism’s next update replaces it and says a person edited it.`) : ''}${(r.review_edits || []).map((e) => banner('info', `${who(e)} edited prism’s review on the pull request. prism keeps their text.<details><summary>Their text</summary><div class="md">${md(e.body || '')}</div></details>`)).join('')}`;
    const viewSeg = N ? `<div class="tri-view"><div class="seg" role="radiogroup" aria-label="Show findings">${[['steps', 'One by one', ICON.single], ['list', 'List', ICON.cards]].map(([v, l, i]) => `<label title="${v === 'list' ? 'All findings on one page' : 'One finding at a time'}"><input type="radio" name="rvview" value="${v}"${(listView ? 'list' : 'steps') === v ? ' checked' : ''}><span>${i}${l}</span></label>`).join('')}</div></div>` : '';
    pane.innerHTML = `<div class="tri"><div class="tri-main">${held}${prOwn}${r.usage_warning ? banner('warning', esc(r.usage_warning)) : ''}${viewSeg}${about}${xrSection(r)}${listView ? '<div class="tri-all"></div>' : ''}<div id="tri-step"></div></div>${side}</div>`;
    wireSameChange(pane, r);
    const ps = $('[data-post-summary]', pane);
    if (ps) ps.onclick = async () => {
      ps.disabled = true;
      try { await api(`/api/reviews/${enc(r.id)}/summary`, { method: 'POST', body: {} }); toast('Summary posted'); reloadReview(r); }
      catch (x) { toast(x.message, true); ps.disabled = false; }
    };
    const box = $('#tri-step', pane);
    const top = TOP + 41 + 8; // the step head sits just under the sticky tabs
    // in the one-page view, the finding at the top of the screen ('#end' on the last step; null above the first card)
    const onScreen = () => {
      if (box.getBoundingClientRect().top <= top) return '#end';
      const c = $$('.tri-all > .cmt', pane).find((x) => x.getBoundingClientRect().bottom > top);
      return c && c.getBoundingClientRect().top < innerHeight ? c.dataset.id : null;
    };
    // The other view opens on the finding this one was on. The toggle sits at the top of the page, so in the one-page
    // view the card at the top when it changes is whatever is near the toggle, not the one being read: the place is
    // kept as the person reads instead, from the card they rest on for a moment with the toggle scrolled away
    // (scrolling back up to the toggle passes other cards without stopping on them).
    const view = $('.tri-view', pane);
    const mark = () => { if (listView && box.isConnected && view.getBoundingClientRect().bottom < top) { const id = onScreen(); if (id) REVIEW_AT.set(r.id, id); } };
    if (listView) {
      let rest = 0;
      const onScroll = () => { clearTimeout(rest); if (!box.isConnected) removeEventListener('scroll', onScroll); else rest = setTimeout(mark, 800); };
      addEventListener('scroll', onScroll, { passive: true });
    }
    $$('input[name="rvview"]', pane).forEach((i) => (i.onchange = () => {
      mark();
      setPref('rvview', i.value, 'steps');
      reloadReview(r, 'findings', 'Switching…', true);
    }));
    // the one-page view's cards, drawn again when the review is posted (Include becomes Posted or Post comment)
    const drawCards = () => { if (listView) $('.tri-all', pane).replaceChildren(...items.map((f) => cmt(f, 'list'))); };
    drawCards();
    onSel = listView ? () => submitStep() : null;
    const dotState = (f) => (decided(f) ? (inc(f) ? ' post' : ' skip') : '');
    const dots = () => `<nav class="dots" aria-label="Findings">${items.map((f, i) => `<button type="button" data-go="${i}" class="dot-b${i === at ? ' cur' : ''}${dotState(f)}" aria-label="Finding ${i + 1}: ${esc(f.title)}"></button>`).join('')}<button type="button" data-go="${N}" class="dot-b end${at === N ? ' cur' : ''}" aria-label="${settledView ? 'Outcome' : 'Post'}">${settledView ? 'Outcome' : 'Post'}</button></nav>`;
    // submitStep renders after ME_P, so scroll once it is in
    const toStep = () => scrollTo(0, Math.max(0, box.getBoundingClientRect().top + scrollY - top));
    const go = async (i) => {
      // a card's scroll-margin-top (style.css) already keeps it under the sticky tabs
      if (listView) { const c = items[i] && $(`#c-${CSS.escape(items[i].id)}`, pane); if (c) c.scrollIntoView({ block: 'start' }); else toStep(); return; }
      at = Math.max(0, Math.min(N, i)); await render(); toStep(); };
    triageGo = go;
    $$('[data-xr-go]', pane).forEach((b) => (b.onclick = () => { const i = items.findIndex((x) => x.id === b.dataset.xrGo); if (i >= 0) go(i); }));
    const decide = (f, v) => { setInc(f.id, v); go(at + 1); };
    const kbd = (k) => `<kbd>${k}</kbd>`;

    // why a finding isn't in what this review posts: "In the review summary" only for what summaryEntry really carries
    const leftOut = (f) => (earlier(f) ? 'Posted by an earlier review' : inSummary(f) ? 'In the review summary'
      : onPR(f) ? 'On the pull request already: an earlier review posted this'
      : f.status === 'verified' ? 'Not posted by this review' : 'Not posted: only verified findings are posted');
    const step = (f) => {
      const ok = canInc(f) && !settledView; // choosing what to post is only for a review held for a person
      const pick = ok && !setAside(f); // a finding a person set aside isn't offered: their decision stands
      const state = !pick ? '' : E.sel[f.id] !== undefined ? (inc(f) ? 'Will be posted' : 'Skipped') : OUTCOME[f.outcome] || (inc(f) ? 'Suggested: post' : 'Suggested: skip');
      const pn = `<span class="tri-pn"><button class="ib" type="button" data-go="${at - 1}" aria-label="Previous finding" title="Previous · ←"${at === 0 ? ' disabled' : ''}>${ICON.left}</button><button class="ib" type="button" data-go="${at + 1}" aria-label="${at === N - 1 ? 'Go to the outcome' : 'Next finding'}" title="${at === N - 1 ? 'Go to the outcome' : 'Next'} · →">${ICON.right}</button></span>`;
      box.innerHTML = `<div class="tri-head"><span class="tri-n">Finding ${num(at + 1)} of ${num(N)}</span>${pn}${dots()}</div>
        <article class="tri-card" data-sev="${esc(f.severity)}">
          <div class="tri-label"><span class="sev" data-sev="${esc(f.severity)}">${esc(cap(f.severity))}</span><span>${esc(CAT[f.category] || cap(f.category))}</span><span class="vs" data-status="${esc(f.status)}">${esc(VS[f.status] || f.status)}</span>${chatLabels(f)}${state ? `<span class="tri-state">${state}</span>` : ''}</div>
          <h2 class="tri-title">${inline(esc(f.title))}</h2>
          <p class="tri-loc"><a class="mono" href="${base}/files" data-path="${esc(f.path)}" data-line="${f.line}">${esc(f.path)}:${lineRange(f).slice(1)}</a><a href="${base}/files" data-path="${esc(f.path)}" data-line="${f.line}">Open in diff</a></p>
          ${codeBlock(f, false)}
          <div class="md tri-body">${md(f.body)}</div>
          ${xrFinding(f)}
          ${f.verifier_reason ? `<details class="tri-ver"${f.status === 'uncertain' ? ' open' : ''}><summary>${f.status === 'uncertain' ? 'Why the verifier is unsure' : 'What the verifier checked'}</summary><div class="md">${md(f.verifier_reason)}</div></details>` : ''}
          ${bypassNote(f)}
          <div class="tri-edit" hidden></div>
          <div class="tri-more">${pick ? '<button class="lnk" type="button" data-a="pv">Preview comment</button>' : ''}${canChat ? '<button class="lnk" type="button" data-a="ask">Ask about this</button>' : ''}</div>
          <div class="tri-x" hidden></div>
          ${pick ? `<div class="tri-acts">
              ${bypassBtn('data-a="bypass"')}
              <button class="btn" type="button" data-a="skip"${decided(f) && !inc(f) ? ' aria-pressed="true"' : ''}>Skip</button>
              <button class="btn" type="button" data-a="edit">Edit comment${E.text[f.id] != null ? ' (edited)' : ''}</button>
              <button class="btn primary" type="button" data-a="post"${decided(f) && inc(f) ? ' aria-pressed="true"' : ''}>Post this</button>
              <span class="muted tri-keys">${kbd('←')}${kbd('→')} move ${kbd('P')} post ${kbd('S')} skip ${kbd('E')} edit ${kbd('D')} bypass</span></div>`
            : ok ? `<div class="tri-acts"><p class="muted">Not posted: ${f.outcome === 'accepted' ? 'accepted as is' : 'discarded'}</p><button class="btn primary" type="button" data-a="next">Next</button></div>`
            : earlier(f) ? `<div class="tri-acts"><p class="muted">Posted by an earlier review of this pull request${OUTCOME[f.outcome] && f.outcome !== 'posted' ? ` · ${esc(OUTCOME[f.outcome].replace(/^Posted · /, ''))}` : ''}</p>${bypassable(f) ? bypassBtn('data-a="bypass"') : ''}<button class="btn primary" type="button" data-a="next">Next</button></div>${convHTML(r, f)}`
            : settledView ? `<div class="tri-acts"><p class="muted">${!r.submitted ? (onPR(f) ? leftOut(f) : prClosed(r) ? `Not posted: the pull request was ${esc(r.pr_state)}` : inc(f) ? (postStuck(r) ? 'Not posted: prism’s post needs attention' : 'prism is posting this') : leftOut(f)) : r.submitted.none && inc(f) && !wasPosted(f) ? `Not posted by this review: ${esc(r.submitted.none)}` : inc(f) && !wasPosted(f) ? 'On the pull request already: another prism review of it posted this' : inc(f) ? `Posted${OUTCOME[f.outcome] && f.outcome !== 'posted' ? ` · ${esc(OUTCOME[f.outcome].replace(/^Posted · /, ''))}` : ''}` : prClosed(r) && !earlier(f) && !inSummary(f) && !onPR(f) ? `Not posted: the pull request was ${esc(r.pr_state)}` : leftOut(f)}</p>${canInc(f) && bypassable(f) ? bypassBtn('data-a="bypass"') : ''}${canMore(f) ? moreBtn(f) : ''}<button class="btn primary" type="button" data-a="next">Next</button></div>${convHTML(r, f)}`
            : `<div class="tri-acts"><p class="muted">${f.repo ? 'This reaches other repositories, so it is listed under Other repositories in the review summary.' : 'This is outside the changed lines, so it is added to the review summary automatically.'}</p>${bypassable(f) ? bypassBtn('data-a="bypass"') : ''}<button class="btn primary" type="button" data-a="next">Next</button></div>${convHTML(r, f)}`}
        </article>`;
      const act = (k) => $(`[data-a="${k}"]`, box);
      act('post')?.addEventListener('click', () => decide(f, true));
      act('skip')?.addEventListener('click', () => decide(f, false));
      act('next')?.addEventListener('click', () => go(at + 1));
      wireMore(box, f);
      act('bypass')?.addEventListener('click', () => { const x = $('.tri-x', box); bypassForm(x, f, 'tri', () => (ok ? decide(f, false) : go(at + 1)), () => { x.hidden = true; }); });
      act('edit')?.addEventListener('click', () => {
        const ed = $('.tri-edit', box);
        if (!ed.hidden) { ed.hidden = true; return; }
        ed.hidden = false;
        ed.innerHTML = '<p class="muted">This is the comment that will appear on the line in GitHub.</p><div></div><div class="row"><button class="btn sm" type="button">Save and post</button><button class="lnk" type="button">Reset to original</button></div>';
        const ta = editor(ed.children[1], text(f), (v) => { E.text[f.id] = v; save(); }, 220, repo);
        ta.focus();
        $('.btn', ed).onclick = () => decide(f, true);
        $('.lnk', ed).onclick = () => { delete E.text[f.id]; save(); ta.value = f.comment; };
      });
      act('pv')?.addEventListener('click', async () => {
        const x = $('.tri-x', box);
        x.hidden = false;
        const me = await ME_P;
        x.innerHTML = `<div class="gh-cmt"><div class="gh-cmt-h">${avatar(me.avatar_url, 20)}<b>${esc(me.login || 'you')}</b><span class="muted">commented on ${esc(f.path.split('/').pop())}:${lineRange(f).slice(1)}</span></div><div class="gh-cmt-b markdown-body" aria-busy="true">${skeleton('lines', 3, { now: false })}<span class="sr">Rendering with GitHub</span></div></div>`;
        const t0 = performance.now(), b = $('.gh-cmt-b', x);
        try { const { html } = await pace(api('/api/preview', { method: 'POST', body: { text: text(f), repo } }), t0); b.innerHTML = html; }
        catch { b.innerHTML = md(text(f)); }
        b.removeAttribute('aria-busy');
      });
      act('ask')?.addEventListener('click', () => askAbout(f));
    };

    const submitStep = async () => {
      const still = r.findings.filter((f) => f.status === 'skipped' && f.verifier_reason === ALREADY);
      const post = included(), skipped = items.filter((f) => canInc(f) && !inc(f) && !still.includes(f));
      const me = await ME_P;
      const AFTER = { addressed: ['fixed', 'green'], resolved: ['resolved', ''], disputed: ['disputed', 'amber'], conceded: ['prism agreed', ''], ignored: ['merged unfixed', 'red'] };
      const after = (f) => { const a = r.submitted && AFTER[f.outcome]; return a ? `<span class="pill ${a[1]}" title="${f.outcome === 'disputed' && f.reply ? esc(f.reply) : 'What happened on GitHub after it was posted'}">${a[0]}</span>` : ''; };
      const li = (f) => `<li><div class="li-row"><button class="lnk" type="button" data-go="${items.indexOf(f)}">${inline(esc(f.title))}</button><span class="muted">${esc(f.path.split('/').pop())}:${lineRange(f).slice(1)}</span>${after(f)}${setAside(f) ? `<span class="pill" title="${esc(f.bypassed?.reason || '')}">${f.accepted ? 'Accepted' : wasPosted(f) ? 'Withdrawn' : 'Discarded'}</span>` : ''}${canChat ? `<button class="lnk li-ask" type="button" data-ask="${esc(f.id)}">Ask about this</button>` : ''}</div>${convHTML(r, f)}</li>`;
      const sub = r.submitted, none = sub?.none, closed = !sub && prClosed(r), byPerson = personPosts(r) && !closed;
      // prism's post stopped and waits for a person (a crash loop): nothing is posting until someone presses Retry
      const stuck = !byPerson && !closed && postStuck(r), posting = !sub && !byPerson && !closed && !stuck;
      const who = me.login ? `as ${avatar(me.avatar_url, 16)} <b>${esc(me.login)}</b>` : 'with your gh account';
      const onLines = post.length + (sub ? dropped.filter((f) => wasPosted(f) && !earlier(f)).length : 0);
      const lead = closed ? closedNote(r)
        : stuck ? 'prism stopped while posting this review, so nothing is being posted. It waits for Retry on the Problems page.'
        : r.deferred && !sub ? 'A newer review of this pull request is running. It posts instead; if it doesn’t finish, prism posts this one.'
        : none ? `prism had nothing new to post ${agoHTML(sub.at)}: ${esc(none)}.`
        : `${onLines ? `${plural(onLines, 'comment')} ${sub ? 'posted' : posting ? 'being posted' : 'will be posted'} on the changed lines` : sub ? 'Only the summary was posted' : 'No line comments; only the summary will be posted'}${sub?.auto || posting ? ' by prism' : `, ${who}`}.`;
      box.innerHTML = `<div class="tri-head"><span class="tri-n">${N ? (byPerson ? 'Last step' : `${num(N)} ${N === 1 ? 'finding' : 'findings'}`) : dropped.length ? 'No open findings' : 'No findings'}</span>${N ? dots() : ''}</div>
        <article class="tri-card">
          ${r.post_error && byPerson ? banner('warning', `prism couldn't post this review: ${esc(r.post_error)}. Check it and post it below.`) : ''}
          ${r.recovery && !r.submitted && !r.post_error ? banner(stuck ? 'critical' : 'warning', `<b>Posting: ${esc(recoveryLine(r.recovery))}</b><p>${stuck && r.recovery.fix ? `${esc(r.recovery.fix)} ` : ''}prism reads what is already on the pull request before it posts again, so nothing is posted twice.</p>`) : ''}
          ${r.manual && byPerson && !r.post_error ? banner('info', 'Posting is held for a person (Settings → Models and posting, or this repository’s settings). Check what will be posted, then post it below.') : ''}
          <h2 class="tri-title">${sub ? (none ? 'Nothing new to post' : sub.auto ? 'Posted by prism' : 'Posted') : closed ? `Not posted: the pull request was ${r.pr_state}` : stuck ? 'Not posted: needs attention' : posting ? (r.deferred ? 'Waiting for the newer review' : '<span class="spin"></span> Posting') : 'Post this review'}</h2>
          <p class="muted">${lead}${sub?.url ? ` <a href="${esc(sub.url)}" target="_blank" rel="noopener">View review</a>` : ''}${sub?.more?.length ? ` · Comments posted afterwards: ${sub.more.map((u, i) => `<a href="${esc(u)}" target="_blank" rel="noopener">${i + 1}</a>`).join(', ')}` : ''}</p>
          ${post.length ? `<div class="conv-h"><h4>${none ? 'Already on the pull request' : sub ? 'Posted' : closed || stuck ? 'Not posted' : 'Posting'}</h4>${r.submitted ? `<span class="muted">${r.watched_at ? `Replies and fixes checked ${agoHTML(r.watched_at)}` : 'Replies and fixes not checked yet'}</span>` : ''}</div><ul class="tri-list">${post.map(li).join('')}</ul>` : ''}
          ${still.length ? `<h4>Already commented on earlier</h4><ul class="tri-list">${still.map(li).join('')}</ul>` : ''}
          ${skipped.length && !sub ? `<h4>Skipped</h4><ul class="tri-list muted">${skipped.map(li).join('')}</ul>` : ''}
          ${skipped.length && sub ? `<h4>Not posted</h4>${skipped.some(canMore) ? '<p class="hint">Tick the ones to post now. They go on the pull request as one more review comment each, without a summary.</p>' : ''}<ul class="tri-list">${skipped.map((f) => (canMore(f) ? li(f).replace('<div class="li-row">', () => `<div class="li-row"><input type="checkbox" data-more="${esc(f.id)}" aria-label="Post: ${esc(f.title)}"${E.more[f.id] ? ' checked' : ''}>`) : li(f))).join('')}</ul>` : ''}
          ${withdrawn.length ? `<details class="tri-ver"><summary>${plural(withdrawn.length, 'finding')} withdrawn from the chat, not posted</summary><ul class="tri-list">${withdrawn.map((f) => `<li><s>${inline(esc(f.title))}</s> <span class="muted">${esc(f.path.split('/').pop())}:${lineRange(f).slice(1)}</span>${f.outcome === 'conceded' ? ' <span class="pill">prism agreed on GitHub</span>' : ''}<p class="muted">${esc(f.withdrawn?.by || '')}: ${inline(esc(f.withdrawn?.reason || ''))}</p></li>`).join('')}</ul></details>` : ''}
          ${dropped.length ? `<details class="tri-ver"><summary>${dropped.length} posted, no longer ${dropped.length === 1 ? 'applies' : 'apply'}</summary><ul class="tri-list">${dropped.map((f) => `<li><s>${inline(esc(f.title))}</s> <span class="muted">${esc(f.path.split('/').pop())}:${lineRange(f).slice(1)}</span><p class="muted">${inline(esc(f.verifier_reason || ''))}</p></li>`).join('')}</ul></details>` : ''}
          ${refuted.length ? `<details class="tri-ver"><summary>${refuted.length} disproved by the verifier, not posted</summary><ul class="tri-list">${refuted.map((f) => `<li><s>${inline(esc(f.title))}</s></li>`).join('')}</ul></details>` : ''}
          ${byPerson ? `<h4>Summary comment</h4>
          <div class="ed" id="sum-ed"></div>
          ${me.licensee ? '' : '<p class="hint">prism adds “Reviewed by prism · free for small teams” at the end when it posts.</p>'}
          <button class="lnk" type="button" id="sum-reset"${E.body == null ? ' hidden' : ''}>Reset to generated summary</button>
          <h4>Review type</h4>
          <div class="seg" role="radiogroup" aria-label="Review type">${[['COMMENT', 'Comment'], ...(me.admin ? [['APPROVE', 'Approve'], ['REQUEST_CHANGES', 'Request changes']] : [])].map(([v, l]) => `<label><input type="radio" name="ev" value="${v}"${(E.event || 'COMMENT') === v ? ' checked' : ''}><span>${l}</span></label>`).join('')}</div>` : ''}
          <div class="tri-acts"><button class="btn" type="button" data-go="${N - 1}"${N ? '' : ' hidden'}>← Back</button>${sub && skipped.some(canMore) ? '<button class="btn primary" type="button" id="go-more"></button>' : ''}${byPerson ? '<button class="btn primary" type="button" id="go-sub">Post review</button>' : closed ? `<button class="btn primary" type="button" id="go-sub" disabled aria-describedby="closed-why">Post review</button><span class="sr" id="closed-why">${esc(closedNote(r))}</span>` : ''}</div>
        </article>`;
      if (posting && !r.deferred) { // prism is posting it: look again shortly (bounded), then show what happened
        const my = NAV, tries = (submitStep.tries = (submitStep.tries || 0) + 1);
        if (tries <= 60) setTimeout(async () => { // ~2s, slowing to 15s: a big PR can take a minute to post
          if (my !== NAV || at < N) return;
          let x; try { x = await api(`/api/reviews/${rid}`, { quiet: true }); } catch { return; }
          if (x.submitted) { refreshSummary(); reloadReview(r, curTab); return; } // posted: draw it all again, the cards too
          Object.assign(r, x);
          submitStep();
        }, Math.min(15000, 2000 * 1.15 ** tries));
      }
      const goMore = $('#go-more', box);
      if (goMore) {
        const picked = () => skipped.filter((f) => canMore(f) && E.more[f.id]);
        const label = () => { const n = picked().length; goMore.textContent = n ? `Post ${plural(n, 'comment')}` : 'Post selected comments'; goMore.disabled = !n; };
        label();
        $$('input[data-more]', box).forEach((i) => (i.onchange = () => { if (i.checked) E.more[i.dataset.more] = true; else delete E.more[i.dataset.more]; save(); label(); }));
        goMore.onclick = () => busy(goMore, 'Posting…', async () => { try { await postMore(picked()); } catch (err) { toast(err.message, true); } }, { lock: $$('input[data-more]', box) });
      }
      if (byPerson) {
        const ta = editor($('#sum-ed', box), body(), (v) => { E.body = v; save(); $('#sum-reset').hidden = false; }, 240, repo);
        $('#sum-reset').onclick = () => { delete E.body; save(); ta.value = r.summary_body; $('#sum-reset').hidden = true; };
        $$('input[name="ev"]', box).forEach((i) => (i.onchange = () => { E.event = i.value; save(); }));
      }
      if (byPerson) $('#go-sub').onclick = (e) => busy(e.currentTarget, 'Posting…', async () => {
        try {
          const ev = me.admin ? E.event || r.submitted?.event || 'COMMENT' : 'COMMENT'; // only an admin approves or blocks
          const sent = included();
          const res = await api(`/api/reviews/${rid}/submit`, { method: 'POST', body: { event: ev, body: body(), comments: sent.map((f) => ({ finding_id: f.id, body: text(f) })) } });
          toast('Review posted', { action: { label: 'View review', href: res.url } });
          refreshSummary();
          // the whole page again, as the server has it: the cards lose their Include boxes and offer "Post comment"
          await reloadReview(r, curTab);
          say('Review posted');
        } catch (err) { toast(err.message, true); }
      }, { lock: $$('button:not(#go-sub), textarea, input', box) });
    };

    // only the step view moves through findings: the one-page view keeps the step view's place
    const render = () => { counts(); if (!listView) REVIEW_AT.set(r.id, at >= N ? '#end' : items[at].id); return at >= N ? submitStep() : step(items[at]); };
    box.addEventListener('click', (e) => {
      const q = e.target.closest('[data-ask]');
      if (q) { const f = byId[q.dataset.ask]; if (f) askAbout(f); return; }
      const b = e.target.closest('[data-go]'); if (b && !b.disabled) go(+b.dataset.go);
    });
    triageKey = (e) => {
      if (listView) return false;
      if (e.key === 'ArrowRight') { go(at + 1); return true; }
      if (e.key === 'ArrowLeft') { go(at - 1); return true; }
      const k = { p: 'post', s: 'skip', e: 'edit', d: 'bypass' }[e.key];
      if (k && at < N) { const b = $(`[data-a="${k}"]`, box); if (b) { e.preventDefault(); b.click(); return true; } }
      return false;
    };
    drawn = Promise.resolve(render());
    if (showAt) drawn = drawn.then(() => (listView ? go(keep) : toStep())); // a switch of view: show that finding
  };

  // ----- files tab -----
  let io = null;
  const mqWide = matchMedia('(min-width: 1101px)');
  const STL = { added: 'A', deleted: 'D', renamed: 'R', binary: 'B' };
  // A big diff is built only when it is opened, the way GitHub's "Load diff" does: a file over DIFF_FILE_MAX lines,
  // or any file once DIFF_TOTAL_MAX lines are on the page, starts collapsed with its rows not built yet.
  const DIFF_FILE_MAX = 1500, DIFF_TOTAL_MAX = 5000;
  const diffSize = (f) => (f.hunks || []).reduce((n, h) => n + 1 + h.lines.length, 0);
  const diffEager = (files) => { let total = 0; return files.map((f) => { const n = diffSize(f), ok = n <= DIFF_FILE_MAX && total < DIFF_TOTAL_MAX; if (ok) total += n; return ok; }); };
  const unbuilt = new WeakMap(); // file section -> builds its rows, the first time it opens
  const setCollapsed = (sec, closed) => {
    if (!closed && unbuilt.has(sec)) { const fill = unbuilt.get(sec); unbuilt.delete(sec); fill(); }
    $('.dfile-b', sec).hidden = closed;
    const b = $('.chev', sec);
    b.setAttribute('aria-expanded', String(!closed)); b.setAttribute('aria-label', closed ? 'Expand file' : 'Collapse file');
  };
  const filesTab = (pane) => {
    if (!r.files.length) { pane.innerHTML = emptyState({ icon: 'list', title: 'No file changes', text: 'This review has no diff to show.' }); return; }
    const by = {};
    live.forEach((f) => (by[f.path] ??= []).push(f));
    pane.innerHTML = `<div class="files"><details class="tree-wrap"><summary>Browse files</summary><nav class="tree" aria-label="Files"><input placeholder="Filter files" aria-label="Filter files"><div class="tl"></div></nav></details>
      <div class="stream"></div></div>`;
    const tw = $('.tree-wrap', pane), tl = $('.tl', pane), stream = $('.stream', pane);
    const syncTree = () => { tw.open = mqWide.matches; };
    syncTree(); mqWide.addEventListener('change', syncTree);
    const dirs = new Map();
    r.files.forEach((f) => { const i = f.path.lastIndexOf('/'), d = i < 0 ? '' : f.path.slice(0, i); if (!dirs.has(d)) dirs.set(d, []); dirs.get(d).push(f); });
    let curFile = null;
    const markCur = () => $$('a', tl).forEach((a) => a.setAttribute('aria-current', String(a.dataset.path === curFile)));
    const listTree = (q = '') => {
      q = q.toLowerCase();
      tl.innerHTML = [...dirs].map(([d, fs]) => {
        const m = fs.filter((f) => f.path.toLowerCase().includes(q));
        if (!m.length) return '';
        return (d ? `<div class="dir">${esc(d)}</div>` : '') + m.map((f) => {
          const n = by[f.path] || [], hi = n.some((x) => x.severity === 'high');
          return `<a href="${base}/files" data-path="${esc(f.path)}" title="${esc(f.path)}"${d ? '' : ' class="root"'}><span class="nm">${esc(f.path.slice(d ? d.length + 1 : 0))}</span>${STL[f.status] ? `<span class="stl">${STL[f.status]}</span>` : ''}${n.length ? `<span class="cnt">${hi ? '<i></i>' : ''}${num(n.length)}</span>` : ''}</a>`;
        }).join('');
      }).join('');
      markCur();
    };
    $('input', tw).oninput = (e) => listTree(e.target.value);
    tl.addEventListener('click', () => { if (!mqWide.matches) tw.open = false; });
    listTree();

    const eager = diffEager(r.files);
    r.files.forEach((f, fi) => {
      const fs = by[f.path] || [];
      const sec = document.createElement('section');
      sec.className = 'dfile'; sec.dataset.path = f.path;
      sec.innerHTML = `<div class="dfile-h"><button class="chev" type="button">${ICON.chev}</button><span class="p">${f.old_path ? `${esc(f.old_path)} → ` : ''}${esc(f.path)}</span>${f.status !== 'modified' ? `<span class="muted">${esc(f.status)}</span>` : ''}
        <span class="r">${eager[fi] ? '' : '<span class="lazy">Large diff: open to load</span>'}<span class="mono"><span class="add">+${f.additions}</span> <span class="del">−${f.deletions}</span></span>${fs.length ? `<span>${plural(fs.length, 'comment')}</span>` : ''}</span></div>
        <div class="dfile-b"></div>`;
      unbuilt.set(sec, () => {
        const marked = new Set();
        fs.filter((x) => x.in_diff).forEach((x) => { for (let n = x.start_line || x.line; n <= x.line; n++) marked.add(n); });
        const rows = [];
        for (const h of f.hunks || []) {
          rows.push(`<tr class="h"><td class="ln"></td><td class="ln"></td><td class="sg"></td><td class="cd">${esc(h.header)}</td></tr>`);
          for (const l of h.lines) {
            const c = l.t !== '-' && marked.has(l.n) ? ' c' : '';
            rows.push(`<tr class="${l.t === '+' ? 'a' : l.t === '-' ? 'd' : ''}"${l.n && l.t !== '-' ? ` data-n="${l.n}"` : ''}><td class="ln${c}">${l.o || ''}</td><td class="ln${c}">${l.n || ''}</td><td class="sg">${l.t === ' ' ? ' ' : esc(l.t)}</td><td class="cd">${esc(l.s) || ' '}</td></tr>`);
            if (l.t !== '-') for (const x of fs) if (x.in_diff && x.line === l.n) rows.push(`<tr class="cmt-row" data-note="${esc(x.id)}"><td colspan="4"><div class="cmt-inline"></div></td></tr>`);
          }
        }
        if (f.status === 'binary') rows.push('<tr><td colspan="4" class="cd bin">Binary file not shown.</td></tr>');
        $('.lazy', sec)?.remove();
        const b = $('.dfile-b', sec);
        b.innerHTML = `${fs.some((x) => !x.in_diff) ? '<div class="outside"></div>' : ''}${rows.length ? `<div class="diff-wrap"><table class="diff">${rows.join('')}</table></div>` : ''}`;
        fs.filter((x) => !x.in_diff).forEach((x) => $('.outside', b).append(cmt(x, 'inline')));
        $$('tr.cmt-row', b).forEach((tr) => $('.cmt-inline', tr).append(cmt(byId[tr.dataset.note], 'inline')));
      });
      setCollapsed(sec, !eager[fi]);
      $('.dfile-h', sec).onclick = () => setCollapsed(sec, !$('.dfile-b', sec).hidden);
      stream.append(sec);
    });
    const vis = new Set();
    io = new IntersectionObserver((es) => {
      es.forEach((e) => (e.isIntersecting ? vis.add(e.target) : vis.delete(e.target)));
      const top = $$('.dfile', stream).find((s) => vis.has(s));
      if (top) { curFile = top.dataset.path; markCur(); }
    }, { rootMargin: `-${TOP + 42}px 0px -70% 0px` });
    $$('.dfile', stream).forEach((s) => io.observe(s));
    cleanupFiles = () => { io.disconnect(); mqWide.removeEventListener('change', syncTree); };
  };
  let cleanupFiles = () => {};

  const jump = (path, line) => requestAnimationFrame(() => {
    const sec = $$('.dfile', panes.files || app).find((s) => s.dataset.path === path);
    if (!sec) return;
    setCollapsed(sec, false);
    const tr = line && $(`tr[data-n="${line}"]`, sec);
    (tr || sec).scrollIntoView({ block: tr ? 'center' : 'start' });
    flash(tr || $('.dfile-h', sec));
  });
  const openFiles = (path, line) => {
    show('files');
    if (location.hash !== `${base}/files`) location.hash = `${base}/files`;
    jump(path, line);
  };

  // ----- tabs (each pane is built once, then shown/hidden) -----
  const panes = Object.create(null), build = { findings: triage, files: filesTab, explainer: (p) => explainerTab(p, r) };
  let curTab = null;
  const show = (t) => {
    if (!tabs.some(([k]) => k === t)) t = 'findings';
    if (t === curTab) return;
    curTab = t;
    $$('.tabs nav a').forEach((a) => (a.dataset.tab === t ? a.setAttribute('aria-current', 'page') : a.removeAttribute('aria-current')));
    tabInView();
    Object.values(panes).forEach((p) => (p.hidden = true));
    if (!panes[t]) { panes[t] = document.createElement('div'); panes[t].className = `pane pane-${t}`; $('#panes').append(panes[t]); build[t](panes[t]); }
    panes[t].hidden = false;
    const tabsTop = $('.tabs').getBoundingClientRect().top + scrollY - TOP;
    if (scrollY > tabsTop) scrollTo(0, tabsTop);
  };
  $('#panes').addEventListener('click', (e) => {
    if (e.target.closest('a[data-rvchat]')) { e.preventDefault(); if (DOCK.key === chatKey) dockSet(true); return; }
    const a = e.target.closest('a[data-path]');
    if (!a) return;
    e.preventDefault();
    openFiles(a.dataset.path, +a.dataset.line || 0);
  });

  const keys = (e) => {
    const ae = document.activeElement;
    if (/INPUT|TEXTAREA|SELECT/.test(ae?.tagName) || ae?.closest('.canvas, #menu') || $('#menu').matches(':popover-open') || e.metaKey || e.ctrlKey || e.altKey || $('dialog[open]')) return;
    if (curTab === 'findings' && triageKey && triageKey(e)) return;
    const i = '1234'.indexOf(e.key);
    if (e.key.length === 1 && i >= 0 && tabs[i]) { location.hash = `${base}/${tabs[i][0]}`; return; }
    if (e.key === 'j' || e.key === 'k') {
      const ts = $$('.cmt-title', panes[curTab]).filter((t) => t.offsetParent);
      if (!ts.length) return;
      const at = ts.indexOf(ae);
      const nx = ts[at < 0 ? (e.key === 'j' ? 0 : ts.length - 1) : Math.max(0, Math.min(ts.length - 1, at + (e.key === 'j' ? 1 : -1)))];
      const c = nx.closest('.cmt');
      nx.focus({ preventScroll: true }); c.scrollIntoView({ block: 'center' }); flash(c);
      return;
    }
    const card = ae?.closest?.('.cmt');
    if (!card) return;
    if (e.key === 'x') { const cb = $('input[data-id]', card); if (cb) { cb.checked = !cb.checked; cb.dispatchEvent(new Event('change')); flash(card); } }
    else if (e.key === 'e') { const d = $('details[data-k="edit"]', card); if (d) { e.preventDefault(); d.open = true; setTimeout(() => $('textarea', d)?.focus(), 0); } }
    else if (e.key === 'a') { const f = byId[card.dataset.id]; if (f) { e.preventDefault(); askAbout(f); } }
    else if (e.key === 'd') { const b = $('.cmt-foot [data-k="bypass"]', card); if (b) { e.preventDefault(); b.click(); } }
  };
  addEventListener('keydown', keys);
  current = { id: r.id, show };
  cleanup = () => { removeEventListener('keydown', keys); cleanupFiles(); };
  // drawn before it is opened: its count shows on the tab
  panes.learned = document.createElement('div');
  panes.learned.className = 'pane pane-learned'; panes.learned.hidden = true; panes.learned.innerHTML = learnedTab(r);
  panesEl.append(panes.learned);
  learnedPanel(r);
  show(tab || 'findings');
  counts();
  return drawn;
}

// Write / Preview editor. Preview is GitHub's own renderer, so it matches what gets posted.
function editor(el, value, onInput, height = 150, repo = '') {
  el.innerHTML = `<div class="ed-tabs"><button type="button" aria-pressed="true">Write</button><button type="button" aria-pressed="false">Preview</button></div><textarea style="height:${height}px" aria-label="Markdown"></textarea><div class="ed-pv md" hidden></div>`;
  const [w, p] = $$('.ed-tabs button', el), ta = $('textarea', el), pv = $('.ed-pv', el);
  ta.value = value;
  ta.oninput = () => onInput(ta.value);
  w.onclick = () => { w.setAttribute('aria-pressed', 'true'); p.setAttribute('aria-pressed', 'false'); ta.hidden = false; pv.hidden = true; };
  p.onclick = async () => {
    p.setAttribute('aria-pressed', 'true'); w.setAttribute('aria-pressed', 'false'); ta.hidden = true; pv.hidden = false;
    pv.style.minHeight = `${height}px`;
    pv.innerHTML = `${skeleton('lines', 3, { now: false })}<span class="sr">Rendering with GitHub</span>`; // GitHub's own renderer
    pv.setAttribute('aria-busy', 'true');
    try { const { html } = await pace(api('/api/preview', { method: 'POST', body: { text: ta.value, repo } }), performance.now()); pv.innerHTML = html; }
    catch { pv.innerHTML = md(ta.value); }
    pv.removeAttribute('aria-busy');
  };
  return ta;
}

// ---------- explainer ----------
// The review's conversation lives in the chat dock: the Explainer links to it.
const chatLink = (r) => `<p class="ex-chat"><a href="#/reviews/${enc(r.id)}/findings" data-rvchat>Discuss this review in the chat</a></p>`;

// The review's chat, in the chat dock beside the review: one conversation per review (thread review:<id>). A person
// asks about the review or tells prism where it is wrong; "Ask about this" on a finding puts it in the composer.
// prism reads the code again and its answer may carry proposals: withdraw or correct a finding, add one it missed, or
// run the review again with the team's notes. Each is a card with its evidence, editable text where it has any, and
// Apply / Dismiss for whoever may post the review (anyone signed in); nothing changes until then.
const RVC_VERB = { withdraw: 'Withdraw', edit: 'Correct', add: 'Add finding', rerun: 'Run again with guidance' };
const RVC_STARTERS = ['Which findings are you least sure about?', 'What did the review assume about this code?', 'What could this break?'];
const RVC_PH = 'Ask about this review, or tell prism what it got wrong';
const rvChatUI = {}; // review id -> { focus, about }: the card to focus when the page is drawn again after an apply, the finding asked about
function rvcFields(p, k, edit, st) {
  const v = (n, cur) => esc(st.drafts.get(`${k}:${n}`) ?? cur ?? '');
  const ro = edit ? '' : ' readonly', dis = edit ? '' : ' disabled';
  const id = (n) => `rvc-${esc(k.replace(':', '-'))}-${n}`;
  if (p.op === 'rerun') return `<label class="fl" for="${id('g')}">Notes for the next review</label><textarea id="${id('g')}" data-f="guidance" rows="3" maxlength="1500"${ro}>${v('guidance', p.guidance)}</textarea>`;
  if (p.op === 'withdraw') return '';
  const was = p.was || {}, sel = (n, opts, cur) => `<select id="${id(n)}" data-f="${n}"${dis}>${opts.map((o) => `<option value="${o}"${o === (st.drafts.get(`${k}:${n}`) ?? cur) ? ' selected' : ''}>${esc(CAT[o] || cap(o))}</option>`).join('')}</select>`;
  return `<label class="fl" for="${id('t')}">Title</label><input id="${id('t')}" data-f="title" maxlength="200" autocomplete="off" value="${v('title', p.title || was.title)}"${ro}>
    <div class="rvc-row"><span><label class="fl" for="${id('severity')}">Severity</label>${sel('severity', ['high', 'medium', 'low'], p.severity || was.severity)}</span>
    <span><label class="fl" for="${id('category')}">Category</label>${sel('category', Object.keys(CAT), p.category || was.category)}</span></div>
    <label class="fl" for="${id('b')}">Comment</label><textarea id="${id('b')}" data-f="body" rows="4" maxlength="4000"${ro}>${v('body', p.body || was.body)}</textarea>`;
}
function rvcCard(m, p, i, can, st, r) {
  const k = `${m.id}:${i}`, pending = p.status === 'pending', edit = can && pending;
  const f = r.findings.find((x) => x.id === p.finding_id);
  const target = p.op === 'rerun' ? '' : p.op === 'add' ? `<span class="mono">${esc(p.path)}:${p.line}${p.end_line ? `-${p.end_line}` : ''}</span>`
    : `<button class="lnk" type="button" data-find="${esc(p.finding_id)}">${inline(esc(f?.title || p.was?.title || p.finding_id))}</button>`;
  const what = p.op === 'withdraw' ? (p.posted ? 'prism replies in its GitHub thread that it was wrong, resolves the thread, and the finding leaves the review.' : 'The finding leaves the review and is never posted.')
    : p.op === 'edit' ? (p.posted ? 'prism edits its posted comment.' : 'The finding’s text changes before it is posted.')
    : p.op === 'add' ? 'A verified finding, posted with the review.' : 'A new review of this pull request at its latest commit, continuing from this one: every finding is verified again with these notes.';
  const res = p.result && p.op === 'rerun' ? ` · <a href="#/reviews/${enc(p.result)}">open the new review</a>` : '';
  const learned = { held: 'lesson waits for the merge into the main branch', rule: 'learned a rule', proposal: 'proposed a rule for an admin', dropped: 'lesson not learned', asked: 'asked on the PR whether to remember the lesson', confirmed: 'lesson confirmed, waits for the merge into the main branch', asking: 'asking the PR’s people to confirm the lesson on GitHub', rejected: 'lesson dropped on GitHub' }[p.learned];
  return chatCard({
    k, label: `${RVC_VERB[p.op] || p.op}${f ? `: ${f.title}` : ''}`, op: RVC_VERB[p.op] || p.op, opCls: p.op, target,
    waiting: pending ? (can ? 'Waiting for you' : 'Waiting for someone who can post this review') : '', why: esc(p.why || ''),
    evidence: (p.evidence || []).map((e) => `<li><a class="mono" href="#/reviews/${enc(r.id)}/files" data-path="${esc(e.path)}" data-line="${e.line}">${esc(e.path)}:${e.line}</a></li>`).join(''),
    body: pending ? rvcFields(p, k, edit, st) : '', note: pending ? what : '',
    done: !pending, status: pending ? '' : chatDone(p, res) + (p.note ? `<p class="muted">${esc(p.note)}</p>` : '') + (learned ? `<p class="muted">${esc(cap(learned))}</p>` : ''),
    err: pending ? st.errs.get(k) : '', actions: edit ? [['apply', 'Apply', 'primary'], ['dismiss', 'Dismiss']] : [],
  });
}
function rvcMsg(m, can, st, r) {
  if (m.role === 'user') {
    const f = m.finding_id && r.findings.find((x) => x.id === m.finding_id);
    const about = m.finding_id ? `<p class="rvc-ref">About <button class="lnk" type="button" data-find="${esc(m.finding_id)}">${inline(esc(f?.title || m.finding_id))}</button></p>` : '';
    return chatMsg(m).replace('<div class="chat-b">', `<div class="chat-b">${about}`);
  }
  const ps = m.proposals || [];
  return prismMsg(m, ps.length ? `<div class="cc-ps">${ps.map((p, i) => rvcCard(m, p, i, can, st, r)).join('')}</div>` : '');
}
// reviewChatSpec is the review's chat for the dock (chatDock). about(finding) puts the finding in the composer.
function reviewChatSpec(r, can, { goFinding, changed, openFiles }) {
  const rid = enc(r.id), ui = (rvChatUI[r.id] ??= {}), focus = ui.focus;
  ui.focus = null;
  const setAbout = (f) => {
    ui.about = f;
    const el = $('.dock-about', DOCK.el);
    if (!el) return;
    el.hidden = !f;
    el.innerHTML = f ? `<span class="muted">About</span> <b>${inline(esc(f.title))}</b> <span class="muted mono">${esc(f.path.split('/').pop())}:${lineRange(f).slice(1)}</span><button class="ib" type="button" aria-label="Not about this finding">${ICON.x}</button>` : '';
    if (f) $('button', el).onclick = () => { setAbout(null); DOCK.chat?.focus(); };
  };
  const decide = async (ctx, el, action, confirm = false) => {
    const k = el.dataset.k, [mid, i] = k.split(':'), p = ctx.propOf(k);
    const edits = {};
    // only what the person changed: the server has the proposal's own text (a big echo can be refused by a firewall)
    const was = { ...(p?.was || {}), ...Object.fromEntries(Object.entries(p || {}).filter(([, v]) => v)) };
    if (action === 'apply') $$('[data-f]', el).forEach((inp) => { if (inp.value !== (was[inp.dataset.f] ?? '')) edits[inp.dataset.f] = inp.value; });
    ctx.st.errs.delete(k);
    const end = busyFor($(`[data-a="${action}"]`, el), action === 'apply' ? (p?.op === 'rerun' ? 'Starting…' : 'Applying…') : 'Dismissing…', { lock: $$('button', el) });
    try {
      await api(`/api/reviews/${rid}/chat/${enc(mid)}/${action}`, { method: 'POST', body: { index: +i, ...(Object.keys(edits).length ? { edits } : {}), ...(confirm ? { confirm } : {}) } });
      [...ctx.st.drafts.keys()].filter((x) => x.startsWith(`${k}:`)).forEach((x) => ctx.st.drafts.delete(x));
      await ctx.h.one(mid).finally(end);
      ui.focus = k;
      if (action === 'apply') {
        if (p?.op === 'rerun') toast('Running the review again with your notes', { action: { label: 'Open', href: `#/reviews/${enc(ctx.propOf(k)?.result || '')}` } });
        else toast({ withdraw: 'Finding withdrawn', edit: 'Finding corrected', add: 'Finding added' }[p?.op] || 'Applied');
        changed(p); // the page is drawn again with the review as it is now, and the dock follows (same key)
        return;
      }
      ui.focus = null;
      ctx.render({ focus: k });
    } catch (x) {
      end();
      if (/^Confirm to continue/.test(x.message) && !confirm && await confirmDlg({ title: 'Run the review again?', text: x.message.replace(/^Confirm to continue: /, ''), action: 'Run again' })) return decide(ctx, el, action, true);
      ctx.st.errs.set(k, x.message);
      ctx.render({ focus: k });
    }
  };
  return {
    key: `review:${r.id}`, title: 'Chat about this review', url: `/api/reviews/${rid}/chat`,
    reads: `reads the pull request${r.pr.head_sha ? ` at <span class="mono">${esc(r.pr.head_sha.slice(0, 7))}</span>` : ''}`,
    intro: 'Tell prism where the review is wrong or what it assumed, or ask about a finding. It reads the code again and may propose to withdraw or correct a finding, add one it missed, or run the review again with your notes. Nothing changes until someone who can post this review applies it. Everyone who opens this review sees the conversation.',
    canSend: can, attach: true, placeholder: RVC_PH, starters: RVC_STARTERS, sync: true, focus,
    readOnly: 'Sign in to ask prism about this review.',
    empty: 'No messages yet. Ask a question, use “Ask about this” on a finding, or start with one of these.',
    foot: '<div class="dock-about" hidden></div>',
    sig: (m) => `${m.id}:${(m.proposals || []).map((p) => p.status).join('')}`,
    msg: (m, ctx) => rvcMsg(m, ctx.can, ctx.st, r),
    wire: (log, ctx) => {
      $$('[data-find]', log).forEach((b) => (b.onclick = () => goFinding(b.dataset.find)));
      $$('a[data-path]', log).forEach((a) => (a.onclick = (e) => { e.preventDefault(); openFiles(a.dataset.path, +a.dataset.line || 0); }));
      $$('.cc', log).forEach((el) => {
        const k = el.dataset.k;
        $$('[data-f]', el).forEach((inp) => { if (!inp.readOnly && !inp.disabled) inp.oninput = inp.onchange = () => ctx.st.drafts.set(`${k}:${inp.dataset.f}`, inp.value); });
        $$('[data-a]', el).forEach((b) => (b.onclick = () => decide(ctx, el, b.dataset.a)));
      });
    },
    draft: () => (ui.about ? { finding_id: ui.about.id } : {}),
    post: (q, attachments) => api(`/api/reviews/${rid}/chat`, { method: 'POST', body: { message: q, attachments, ...(ui.about ? { finding_id: ui.about.id } : {}) } }),
    sent: () => setAbout(null),
    mounted: () => setAbout(ui.about || null),
    about: (f) => { setAbout(f); DOCK.chat?.focus(); },
  };
}

// ---------- the chat dock ----------
// One chat sidebar for every page that has a chat: a review, a repository, the map and the learnings. A page claims it
// with chatDock(spec) once it is drawn: that adds a Chat button at the end of the page header's actions and fills the
// dock with the page's conversation (chatPanel). The button or C opens and closes it; Escape inside it closes it.
// Wide screens keep the page beside it (the content area shrinks); narrow ones show it as a full-height sheet over the
// page. Whether it is open and how wide it is are one preference for every page (prism:chat, prism:chatW); the width
// follows a drag of its left edge, or the arrow keys on that edge.
const DOCK_MIN = 320, DOCK_MAX = 760, DOCK_W = 420, DOCK_STEP = 24;
const DOCK = { el: null, key: '', chat: null, nav: -1, w: DOCK_W };
const dockPref = () => pref('chat', 'closed') === 'open';
// beside the page (wide screens) at most what leaves the page 440px, within DOCK_MIN..DOCK_MAX; a sheet over the
// page (narrow screens) is at most the screen's width (style.css)
const dockWide = matchMedia('(min-width: 1100px)');
const dockMax = () => (dockWide.matches ? Math.max(DOCK_MIN, Math.min(DOCK_MAX, document.documentElement.clientWidth - ($('#side')?.offsetWidth || 0) - 440)) : DOCK_MAX);
function dockWidth(w, save) {
  DOCK.w = Math.round(Math.min(dockMax(), Math.max(DOCK_MIN, +w || DOCK_W)));
  document.documentElement.style.setProperty('--dock-w', `${DOCK.w}px`);
  const g = $('.dock-grip', DOCK.el);
  g.setAttribute('aria-valuenow', DOCK.w); g.setAttribute('aria-valuemax', dockMax());
  if (save) setPref('chatW', String(DOCK.w), String(DOCK_W));
}
function dockInit() {
  const el = DOCK.el = document.createElement('aside');
  el.className = 'dock'; el.id = 'dock'; el.hidden = true;
  el.setAttribute('aria-labelledby', 'dock-t');
  el.innerHTML = `<div class="dock-grip" role="separator" tabindex="0" aria-orientation="vertical" aria-label="Chat width" aria-valuemin="${DOCK_MIN}" title="Drag to resize the chat (or use ← →)"></div>
    <header class="dock-h"><div class="dock-ht"><h2 id="dock-t" tabindex="-1">Chat</h2><p class="dock-sub"><span class="dock-reads"></span><span class="dock-n"></span></p></div>
      <button class="ib" type="button" data-dock-x aria-label="Close the chat" title="Close the chat · Esc">${ICON.x}</button></header>
    <div class="dock-body"></div><div class="sr" aria-live="polite" id="dock-live"></div>`;
  $('.shell').append(el);
  const scrim = Object.assign(document.createElement('div'), { className: 'dock-scrim' });
  scrim.onclick = () => dockSet(false);
  document.body.append(scrim);
  $('[data-dock-x]', el).onclick = () => dockSet(false);
  el.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || e.defaultPrevented || $('dialog[open]') || $('#menu').matches(':popover-open')) return;
    e.preventDefault(); dockSet(false);
  });
  const grip = $('.dock-grip', el);
  grip.onpointerdown = (e) => {
    if (e.button !== 0) return;
    e.preventDefault();
    grip.setPointerCapture(e.pointerId);
    el.classList.add('resizing');
    const move = (ev) => dockWidth(document.documentElement.clientWidth - ev.clientX);
    const up = () => { grip.removeEventListener('pointermove', move); el.classList.remove('resizing'); dockWidth(DOCK.w, true); };
    grip.addEventListener('pointermove', move);
    grip.addEventListener('pointerup', up, { once: true });
    grip.addEventListener('pointercancel', up, { once: true });
  };
  grip.onkeydown = (e) => {
    const w = { ArrowLeft: DOCK.w + DOCK_STEP, ArrowRight: DOCK.w - DOCK_STEP, Home: DOCK_MIN, End: dockMax() }[e.key];
    if (w == null) return;
    e.preventDefault(); dockWidth(w, true);
  };
  dockWidth(pref('chatW', DOCK_W));
  addEventListener('resize', () => dockWidth(pref('chatW', DOCK_W))); // the width chosen, as far as the window allows
}
const dockBtn = () => $('#chat-tog', app);
// The Chat button: the last of the page header's actions, the same spot on every page with a chat.
function dockButton() {
  const ph = $('.ph', app);
  if (!ph || dockBtn()) return;
  let acts = $('.ph-acts', ph);
  if (!acts) {
    let row = $('.ph-row', ph);
    if (!row) { row = document.createElement('div'); row.className = 'ph-row'; ph.append(row); }
    acts = document.createElement('div'); acts.className = 'ph-acts'; row.append(acts);
  }
  acts.insertAdjacentHTML('beforeend', `<button class="btn" type="button" id="chat-tog" aria-controls="dock" aria-expanded="false" aria-keyshortcuts="C" title="Chat · C">${ICON.chat}Chat</button>`);
  dockBtn().onclick = () => dockSet(DOCK.el.hidden);
}
// dockShow draws the dock as the preference says, for the chat claimed (none: hidden); focus moves into the composer
// when it opens, and back to the Chat button when it closes.
function dockShow(focus) {
  const el = DOCK.el, on = !!DOCK.chat && dockPref(), was = !el.hidden, inside = el.contains(document.activeElement);
  el.hidden = !on;
  document.documentElement.classList.toggle('dock-on', on);
  dockBtn()?.setAttribute('aria-expanded', String(on));
  if (on) { DOCK.chat.shown(); if (focus) DOCK.chat.focus(); }
  else if (was) { DOCK.chat?.hidden(); if (focus || inside) dockBtn()?.focus(); }
}
function dockSet(open, focus = true) {
  setPref('chat', open ? 'open' : 'closed', 'closed');
  dockShow(focus);
}
const dockReads = (html) => { $('.dock-reads', DOCK.el).innerHTML = html; };
// chatDock: the page's chat goes into the dock (the same key again, e.g. a review drawn again, keeps the conversation
// and updates what it shows). Returns the panel: load(opt), take(answer), focus(), spec.
function chatDock(spec) {
  DOCK.nav = NAV;
  dockButton();
  if (DOCK.key !== spec.key || !DOCK.chat) {
    DOCK.chat?.destroy();
    DOCK.key = spec.key;
    $('#dock-t', DOCK.el).textContent = spec.title;
    dockReads(spec.reads || '');
    $('.dock-n', DOCK.el).textContent = '';
    DOCK.chat = chatPanel($('.dock-body', DOCK.el), spec);
  } else DOCK.chat.update(spec);
  dockShow(false);
  dockBadge();
  return DOCK.chat;
}
// dockLeave: the page that claimed the dock is gone. keep holds the room (a skeleton of messages) while the next page,
// which has a chat, draws, so the layout doesn't jump; that page claims it or route() lets it go.
function dockLeave(keep) {
  DOCK.chat?.destroy();
  DOCK.chat = null; DOCK.key = '';
  $('.dock-body', DOCK.el).innerHTML = keep ? skeleton('chat', 4, { now: false }) : '';
  DOCK.skAt = performance.now();
  $('#dock-t', DOCK.el).textContent = 'Chat';
  dockReads(''); dockCount(0);
  if (!keep || DOCK.el.hidden) dockShow(false);
}
const dockCount = (n, more) => { $('.dock-n', DOCK.el).textContent = n ? ` · ${n}${more ? '+' : ''} ${n === 1 && !more ? 'message' : 'messages'}` : ''; };

// ----- what waits for you, and what's new (GET /api/attention, attention.go) -----
// ATT is {chats: {thread: {waiting, unread, read, ids, repo}}, repos, learnings, total, unread}: waiting is what this
// person has to decide (it clears when the item is decided, wherever), unread is prism's messages since they last
// opened that chat (kept per person on the server). One request, read with the banner's polling, on a page change,
// when a chat's messages change and after opening a chat (POST /api/attention/read answers with it).
let ATT = null, ATT_AT = 0;
function refreshAttention(force) {
  if (SIGNIN || GATED || (!force && Date.now() - ATT_AT < 10000)) return;
  ATT_AT = Date.now();
  api('/api/attention', { quiet: true }).then(paintAttention, () => {});
}
const attOf = (thread) => ATT?.chats?.[thread] || { waiting: 0, unread: 0 };
// a repository's count: its learnings chat and lesson asks (learn), or everything of it
const attRepo = (repo, learn) => { const k = String(repo).toLowerCase(); return learn ? attOf(`repo:${k}`).waiting + attOf(`asks:${k}`).waiting : ATT?.repos?.[k] || 0; };
// the placeholder a list row carries; paintAttention fills it
const attSlot = (repo, learn) => `<span class="att-n num" data-att-repo="${esc(repo)}"${learn ? ' data-att="learn"' : ''} hidden></span>`;
function paintAttention(a) {
  if (a && !a.error) ATT = a;
  if (!ATT) return;
  const lc = $('[data-cnt="learnings"]');
  if (lc) { lc.textContent = ATT.learnings || ''; lc.classList.toggle('att', !!ATT.learnings); lc.title = ATT.learnings ? `${plural(ATT.learnings, 'item')} waiting for you` : ''; }
  $$('[data-att-repo]').forEach((el) => {
    const n = attRepo(el.dataset.attRepo, el.dataset.att === 'learn');
    el.textContent = n || ''; el.hidden = !n; el.title = n ? `${plural(n, 'item')} waiting for you` : '';
  });
  attTitle();
  dockBadge();
  DOCK.chat?.att();
}
// the tab's title starts with (N) while anything waits for you; pages set their titles as before
function attTitle() {
  const n = ATT?.total || 0, t = document.title.replace(/^\(\d+\) /, ''), want = n ? `(${n}) ${t}` : t;
  if (document.title !== want) document.title = want;
}
new MutationObserver(() => attTitle()).observe($('title'), { childList: true });
// the Chat button's badge: the number waiting for you in this page's chat, or a small dot when only something is new
function dockBadge() {
  const b = dockBtn();
  if (!b) return;
  const a = DOCK.chat ? attOf(DOCK.chat.thread) : { waiting: 0, unread: 0 };
  let el = $('.chat-badge', b);
  if (!a.waiting && !a.unread) { el?.remove(); b.removeAttribute('aria-label'); return; }
  if (!el) { el = document.createElement('span'); el.setAttribute('aria-hidden', 'true'); b.append(el); }
  el.className = `chat-badge${a.waiting ? ' n num' : ''}`;
  el.textContent = a.waiting || '';
  b.setAttribute('aria-label', a.waiting ? `Chat, ${a.waiting} waiting for you` : 'Chat, new messages');
}
// a chat was seen up to message id: the server records it and answers with the counts as they are now
const attRead = (thread, id) => api('/api/attention/read', { method: 'POST', body: { chat: thread, id: String(id) }, quiet: true }).then(paintAttention, () => {});
// tagMsg marks a message's element with its id and role, for the New divider and the Waiting for you pill
const tagMsg = (html, m) => (m.id == null ? html : html.replace(/^\s*<[a-z]+/i, (x) => `${x} data-mid="${esc(String(m.id))}" data-role="${esc(m.role || '')}"`));

// chatPanel draws one conversation into the dock and keeps it current. spec:
//   key, title, reads (html), url (the history), intro (html, above the first message), empty (text)
//   canSend, readOnly (html shown instead of the composer), attach (files allowed), placeholder, starters ([text] or
//   [{label, fill}]: fill goes in the composer instead of being sent)
//   sig(m): what in a message changes its drawing; msg(m, ctx): its html; wire(log, ctx): its buttons
//   post(text, attachments, ctx): the answer of a send, a page of the history with running while prism works
//   sync: post waits for the answer (the review's chat), so the question and "Reading…" show meanwhile
//   onLoad(page), onPaint(), onHide(), foot (html above the composer), mounted(), sent(), draft(): the question's extra fields
// ctx: st (drafts and errors by card key), h (the history), can, render(opt), reload(opt), propOf(key).
// render(opt): force redraws and scrolls to the end; keep holds the reader's place; focus (a card's key) redraws
// where the reader is and focuses that card, or the next one waiting; hold leaves the scrolling to the caller.
// chatTail: how many drawn messages stay as they are when the only change is new messages at the end (an answer came
// in, a poll brought more), so a long conversation isn't drawn again, with every message's markdown, for each one;
// -1 when the log must be drawn again. drawn and now are each message's sig, with the paging state first.
const chatTail = (drawn, now) => drawn.length > 1 && now.length > drawn.length && drawn.every((s, i) => s === now[i]) ? drawn.length - 1 : -1;
function chatPanel(body, spec) {
  let S = spec, alive = true, started = false, loaded = false, paused = false, running = null, sending = null;
  let sig = '', drawn = [], timer = null, tick = null, sendErr = '', pollErr = '', lastId = 0, c = null;
  let newAfter, readSent = 0, catching = false; // where the New divider goes (fixed when the chat opens), the newest id marked read, and a read of what came in meanwhile
  const st = { drafts: new Map(), errs: new Map() }, h = historyOf(S.url);
  body.innerHTML = `<div class="dock-log" role="region" aria-label="Messages" tabindex="0" aria-busy="true">${skeleton('chat', 4, { now: !!$('.sk', body) && performance.now() - DOCK.skAt > WAIT })}</div>
    <div class="dock-f">${S.foot || ''}<div class="chat-starters"></div>${S.canSend ? composer(S.placeholder, S.attach) : `<p class="help dock-ro">${S.readOnly || ''}</p>`}</div>`;
  const log = $('.dock-log', body), starters = $('.chat-starters', body);
  const ctx = {
    st, h, get can() { return !!S.canSend; },
    render: (o) => render(o), reload: (o) => load(o),
    // a card's key is "message id:index", or the message id when a message has one proposal
    propOf: (k) => { const [mid, i] = String(k).split(':'), m = h.items.find((x) => String(x.id) === mid); return i == null ? m?.proposal : m?.proposals?.[+i]; },
  };
  const temp = (html) => { const t = document.createElement('template'); t.innerHTML = html; [...t.content.children].forEach((x) => x.setAttribute('data-tmp', '')); log.append(t.content); };
  const announce = () => {
    const fresh = h.items.filter((m) => Number(m.id) > lastId);
    if (loaded && lastId) { const m = fresh.filter((x) => x.role !== 'user').at(-1); if (m) $('#dock-live').textContent = `prism: ${(m.error || m.text || 'answered').slice(0, 300)}`; }
    for (const m of fresh) lastId = Math.max(lastId, Number(m.id) || 0);
  };
  // attMark draws what waits for you (a pill on the message, and Jump to waiting while it is above what you see) and
  // the New divider, and marks the chat read while it is on screen; true when it asked the server (which answers
  // with fresh counts)
  const thread = () => S.thread || S.key;
  const attMark = () => {
    if (!alive || !loaded) return false;
    const a = attOf(thread());
    if (newAfter === undefined && ATT) newAfter = a.unread ? Number(a.read) || 0 : 0;
    $$('.chat-new, .chat-wait, .chat-jump', log).forEach((x) => x.remove());
    const fresh = newAfter && $$('[data-mid]', log).find((x) => x.dataset.role !== 'user' && Number(x.dataset.mid) > newAfter);
    if (fresh) fresh.insertAdjacentHTML('beforebegin', '<div class="chat-new" role="separator" aria-label="New messages"><span>New</span></div>');
    const waits = (a.ids || []).map((id) => $(`[data-mid="${CSS.escape(String(id))}"]`, log)).filter(Boolean);
    waits.forEach((el) => $('.chat-w', el)?.insertAdjacentHTML('beforeend', ' <span class="pill accent chat-wait">Waiting for you</span>'));
    if (waits.length) {
      log.insertAdjacentHTML('afterbegin', '<button class="chat-jump" type="button" hidden>Jump to waiting</button>');
      $('.chat-jump', log).onclick = () => { waits[0].scrollIntoView({ block: 'start' }); ($('[data-a="apply"]:not(:disabled)', waits[0]) || $('.cc', waits[0]))?.focus({ preventScroll: true }); };
    }
    jumpCheck();
    const top = Math.max(0, ...h.items.map((m) => Number(m.id) || 0));
    // the chat polls only while prism answers here: when the counts say something newer than what's drawn came in
    // meanwhile (another person's question, prism's answer to it), read it (?after=)
    const behind = (a.unread && Number(a.read) >= top) || (a.ids || []).some((id) => Number(id) > top);
    if (behind && !running && !catching && !DOCK.el.hidden && !document.hidden && body.isConnected) { catching = true; load().finally(() => { catching = false; }); }
    if (newAfter === undefined || top <= readSent || DOCK.el.hidden || document.hidden || !body.isConnected) return false;
    readSent = top;
    attRead(thread(), top);
    return true;
  };
  const jumpCheck = () => {
    const j = $('.chat-jump', log), w = $('.chat-wait', log)?.closest('[data-mid]');
    if (j && w) j.hidden = w.getBoundingClientRect().bottom > log.getBoundingClientRect().top + j.offsetHeight;
  };
  log.addEventListener('scroll', jumpCheck, { passive: true });
  const render = ({ force, keep, focus, hold } = {}) => {
    if (!alive || !loaded) return;
    const now = [`${h.cursor}|${h.more}`, ...h.items.map(S.sig)], s2 = now.join(',');
    const atEnd = log.scrollHeight - log.scrollTop - log.clientHeight < 80, fromEnd = log.scrollHeight - log.scrollTop, top = log.scrollTop;
    if (force || keep || focus || hold || s2 !== sig) {
      const changed = sig && s2 !== sig;
      const kept = force || keep || focus || hold ? -1 : chatTail(drawn, now);
      sig = s2; drawn = now;
      S.onPaint?.();
      h.items.forEach((m) => (m.proposals || []).forEach((p, i) => { if (p.status !== 'pending') st.errs.delete(`${m.id}:${i}`); }));
      if (kept >= 0) { // only the new messages are drawn, before the live answer, and only their buttons wired
        const t = document.createElement('template');
        t.innerHTML = h.items.slice(kept).map((m) => tagMsg(S.msg(m, ctx), m)).join('');
        const fresh = [...t.content.children];
        log.insertBefore(t.content, $('[data-tmp]', log));
        const within = (q) => fresh.flatMap((x) => [...(x.matches(q) ? [x] : []), ...x.querySelectorAll(q)]);
        S.wire?.({ querySelectorAll: within, querySelector: (q) => within(q)[0] || null, contains: (x) => log.contains(x) }, ctx);
      } else {
        log.innerHTML = (h.more ? olderBtn() : S.intro ? `<p class="help dock-intro">${S.intro}</p>` : '')
          + (h.items.length ? h.items.map((m) => tagMsg(S.msg(m, ctx), m)).join('') : `<p class="muted chat-empty">${S.empty || 'No messages yet.'}</p>`);
        wireOlder(log, h, () => render({ hold: true }));
        S.wire?.(log, ctx);
      }
      if (!attMark() && changed) refreshAttention(true); // a decision, or a new message: the counts follow
    }
    // The live answer stays the same element between polls and changes in place: re-inserting it every second
    // replayed its fade-in, and the answer and its steps flashed while prism worked.
    const keepLive = $('.chat-live[data-tmp]', log);
    $$('[data-tmp]', log).forEach((x) => { if (x !== keepLive) x.remove(); });
    const run = running || sending?.run;
    if (sending || run) $('.chat-empty', log)?.remove();
    if (sending) temp(S.msg(sending.msg, ctx));
    if (run) liveInto(keepLive, chatLive(run), temp, log);
    else keepLive?.remove();
    if (pollErr || sendErr) temp(`<p class="err dock-err" role="alert">${esc(sendErr || pollErr)}</p>`);
    const sts = S.canSend && !h.items.length && !run ? S.starters || [] : [];
    starters.innerHTML = sts.map((s, i) => `<button class="chip" type="button" data-s="${i}">${esc(s.label || s)}</button>`).join('');
    $$('button', starters).forEach((b) => (b.onclick = () => {
      const s = sts[+b.dataset.s];
      if (!s.fill) return c?.send(s.label || s);
      c.input.value = s.fill; c.input.dispatchEvent(new Event('input')); c.input.focus(); c.input.setSelectionRange(s.fill.length, s.fill.length);
    }));
    if (c) { // one answer at a time: the composer waits while prism works
      const was = c.input.disabled;
      c.input.disabled = !!run;
      c.input.placeholder = run ? 'prism is answering…' : S.placeholder;
      c.input.dispatchEvent(new Event('input'));
      if (run) $('.cmp-send', body).disabled = true; // the input event let it follow the text
      // focus left with the disabled composer when the message went; give it back once the answer is in
      if (was && !run && !DOCK.el.hidden && (!document.activeElement || document.activeElement === document.body)) c.input.focus();
    }
    if (hold) { /* wireOlder keeps the reader's place */ } else if (keep) log.scrollTop = log.scrollHeight - fromEnd;
    else if (focus) {
      log.scrollTop = top;
      const card = $(`.cc[data-k="${CSS.escape(focus)}"]`, log), all = $$('.cc', log);
      const next = card && all.slice(all.indexOf(card)).map((x) => $('[data-a="apply"]:not(:disabled)', x)).find(Boolean);
      (next || card)?.scrollIntoView({ block: 'nearest' });
      (next || card)?.focus({ preventScroll: true });
    } else if (force || atEnd) log.scrollTop = log.scrollHeight;
    jumpCheck();
    dockCount(h.items.length, h.more);
    announce();
    clearTimeout(timer);
    if (running) timer = setTimeout(() => { if (!alive) return; if (DOCK.el.hidden) paused = true; else load(); }, 1500);
    clearInterval(tick);
    if (run) tick = setInterval(() => { const s = $('[data-tmp] .chat-secs', log); if (s) s.textContent = `${secsSince(run.since)} s`; }, 1000);
  };
  // the first load reads the newest page; polling asks only for what came after the newest kept (?after=); after a
  // decision on a card its message is read again (opt.id); opt.fresh starts again from the newest page
  const load = async (opt = {}) => {
    started = true;
    clearTimeout(timer);
    let d;
    try {
      if (!loaded) d = await pace(h.load(), performance.now()); // the first: its skeleton doesn't flash
      else if (!h.items.length || opt.fresh) d = await h.load();
      else { d = await h.newer(); if (opt.id) await h.one(opt.id); }
    } catch (e) {
      if (!alive) return;
      // a failed poll keeps the conversation, says so, and tries again; only a first load has nothing to keep
      if (!loaded) { log.innerHTML = `<p class="err dock-err" role="alert">${esc(e.message)}</p>`; log.removeAttribute('aria-busy'); }
      else { pollErr = `Couldn’t refresh (${e.message}). Trying again…`; render(); }
      timer = setTimeout(() => { if (alive) load(opt); }, 3000);
      return;
    }
    if (!alive) return;
    pollErr = '';
    running = d.running || null;
    S.onLoad?.(d, ctx);
    log.removeAttribute('aria-busy');
    const first = !loaded;
    loaded = true;
    render(first ? { ...opt, force: !opt.focus } : opt);
  };
  const take = (d) => { started = loaded = true; h.take(d); running = d.running || null; render({ force: true }); };
  if (S.canSend) c = wireComposer(body, async (q, attachments, files) => {
    sendErr = '';
    if (S.sync) { sending = { msg: { role: 'user', by: 'you', text: q, files, ...(S.draft?.() || {}) }, run: { since: new Date().toISOString(), steps: [] } }; render({ force: true }); }
    try {
      const d = await S.post(q, attachments, ctx);
      if (!alive) return;
      sending = null;
      S.sent?.();
      take(d);
    } catch (x) {
      if (!alive) return false;
      sending = null; sendErr = x.message;
      render({ force: true });
      return false;
    }
  }, { attach: S.attach });
  S.mounted?.();
  return {
    get spec() { return S; },
    get thread() { return thread(); },
    load, take,
    att: attMark,
    shown() { if (!started || paused || loaded) { paused = false; load(); } attMark(); }, // reopened: what came in meanwhile
    hidden() { S.onHide?.(); },
    focus() { (c && !c.input.disabled ? c.input : $('#dock-t', DOCK.el)).focus(); },
    update(s2) { S = s2; if (S.reads) dockReads(S.reads); if (loaded) render(S.focus ? { focus: S.focus } : { keep: true }); },
    destroy() { alive = false; clearTimeout(timer); clearInterval(tick); S.onHide?.(); },
  };
}
const secsSince = (iso) => Math.max(0, Math.round((Date.now() - Date.parse(iso)) / 1000));

// chatCard is the proposal card every chat fills with its own content: o = { k (its key), label (for screen readers),
// op and opCls (the pill), target (html after it), waiting (the amber pill), why (html), evidence (html <li>s), body
// (the chat's own fields), note, done, status (html: applied or dismissed, by whom, when), err, actions
// ([[data-a, label, 'primary' | '']]), aside (a note beside the buttons), tab (tabindex: 0 when the card itself acts) }
function chatCard(o) {
  return `<div class="cc${o.cls ? ` ${o.cls}` : ''}${o.done ? ' done' : ''}" data-k="${esc(o.k)}" tabindex="${o.tab ?? -1}" role="group" aria-label="${esc(o.label || o.op)}">
    <p class="cc-h">${o.op ? `<span class="cc-op ${esc(o.opCls || '')}">${esc(o.op)}</span>` : ''}${o.target ? ` ${o.target}` : ''}${o.waiting ? `<span class="pill amber">${esc(o.waiting)}</span>` : ''}</p>
    ${o.why ? `<p class="help">${o.why}</p>` : ''}${o.evidence ? `<ul class="cc-ev" aria-label="Evidence">${o.evidence}</ul>` : ''}
    ${o.body || ''}${o.note ? `<p class="muted cc-note">${o.note}</p>` : ''}${o.status || ''}
    <p class="err cc-err" role="alert"${o.err ? '' : ' hidden'}>${esc(o.err || '')}</p>
    ${o.actions?.length ? `<div class="cc-a">${o.actions.map(([a, l, kind]) => `<button class="btn ${kind || 'quiet'} sm" type="button" data-a="${esc(a)}">${esc(l)}</button>`).join('')}${o.aside ? `<span class="muted">${o.aside}</span>` : ''}</div>` : ''}</div>`;
}
// a decided card's state: Applied (or Dismissed, Discarded) · by · when, then extra
const chatDone = (p, extra = '', label = '') => `<p class="cc-st">${p.status === 'applied' ? ICON.check : ''}${label || (p.status === 'applied' ? 'Applied' : esc(cap(p.status || 'dismissed')))}<span class="muted">${p.by ? ` · ${esc(p.by)}` : ''}${p.at ? ` · ${agoHTML(p.at)}` : ''}${extra}</span></p>`;
// a line of code prism cites: repo:path:line, linked on GitHub when it can be
function chatEvidence(e, withRepo) {
  const t = `${withRepo && e.repo ? `${e.repo}:` : ''}${e.path}${e.line ? `:${e.line}` : ''}`;
  return `<li>${/^https:\/\/github\.com\//.test(e.url || '') ? `<a class="mono" href="${esc(e.url)}" target="_blank" rel="noopener noreferrer">${esc(t)}</a>` : `<span class="mono">${esc(t)}</span>`}${e.unchecked ? ' <span class="muted">(from the index, not checked)</span>' : ''}</li>`;
}
// what prism checked out for an answer (html per repository), and what it left out and why
const chatRead = (did, skip) => (did.length || skip.length ? `<p class="chat-read muted">${did.length ? `Read the code of ${did.join(', ')}` : 'Read no code'}${skip.length ? ` · Left out: ${skip.map((r) => `<span class="mono">${esc(r.repo)}</span> (${esc(r.skipped)})`).join(', ')}` : ''}</p>` : '');

// ----- the chat pieces every chat shares: messages, what prism did, the composer -----
function chatMsg(m) {
  if (m.role === 'user') {
    const files = (m.files || []).length ? `<div class="chat-files">${m.files.map((f) => `<span class="chat-file">${esc(f)}</span>`).join('')}</div>` : '';
    const text = m.text && m.text !== '(see the attached files)' ? `<div class="chat-t"><p>${esc(m.text).replace(/\n/g, '<br>')}</p></div>` : '';
    return `<div class="chat-m me"><div class="chat-b">${m.by || m.at ? `<div class="chat-w">${esc(m.by || 'you')}${m.at ? ` · ${agoHTML(m.at)}` : ''}</div>` : ''}${files}${text}</div></div>`;
  }
  return prismMsg(m);
}
// prismMsg is one of prism's chat bubbles: the header (after "prism · when"), how it got there, the answer or the
// error, then what the chat adds below it (sources, proposals).
function prismMsg(m, extra = '', head = '') {
  return `<div class="chat-m pr"><span class="chat-av" aria-hidden="true">${ICON.mark}</span><div class="chat-b"><div class="chat-w">prism${m.at ? ` · ${agoHTML(m.at)}` : ''}${head}</div>
    ${chatThought(m)}<div class="chat-t md">${m.error ? `<p class="err">${esc(m.error)}</p>` : md(m.text || '')}</div>${extra}</div></div>`;
}
// what prism read and thought on the way to an answer: folded under "Thought for …", open while it works
function chatSteps(steps, live) {
  return `<ol class="chat-steps">${steps.map((s) => `<li class="${s.k === 'think' ? 'step-th' : 'step-rd'}">${s.k === 'think' ? esc(s.t) : `<span>${esc(s.t)}</span>`}</li>`).join('')}${live ? '<li class="step-rd now"><span class="typing"><i></i><i></i><i></i></span></li>' : ''}</ol>`;
}
function chatThought(m) {
  if (!m.steps?.length) return '';
  const reads = m.steps.filter((s) => s.k !== 'think').length;
  return `<details class="chat-think"><summary>Thought for ${fmtDur(Math.max(1, m.secs || 0) * 1000)}${reads ? ` · ${plural(reads, 'step')}` : ''}</summary>${chatSteps(m.steps)}</details>`;
}
// liveInto updates the live answer in place: its heading, then its steps, keeping the step lines already shown
// (only new ones fade in). A live answer that isn't the log's last element any more is moved to the end.
function liveInto(el, html, temp, log) {
  if (!el?.isConnected) return temp(html);
  const t = document.createElement('template');
  t.innerHTML = html;
  const nu = t.content.firstElementChild;
  const w = $('.chat-w', el), nw = $('.chat-w', nu);
  if (w && nw && w.innerHTML !== nw.innerHTML) w.innerHTML = nw.innerHTML;
  const ol = $('.chat-steps', el), nol = $('.chat-steps', nu);
  if (ol && nol) {
    const isNow = (li) => li.classList.contains('now'); // the working dots: always last, kept as they are
    const nowEl = [...ol.children].find(isNow), cur = [...ol.children].filter((li) => !isNow(li));
    const nextNow = [...nol.children].find(isNow), next = [...nol.children].filter((li) => !isNow(li));
    let same = 0; // the steps shown keep their element; the list scrolls (the last 12), so match from the end
    const key = (li) => `${li.className}|${li.textContent}`;
    const off = cur.findIndex((li, i) => cur.slice(i).every((x, j) => next[j] && key(x) === key(next[j])));
    if (off >= 0) { cur.slice(0, off).forEach((li) => li.remove()); same = cur.length - off; }
    else cur.forEach((li) => li.remove());
    next.slice(same).forEach((li) => (nowEl ? ol.insertBefore(li, nowEl) : ol.append(li)));
    if (nextNow && !nowEl) ol.append(nextNow);
    else if (!nextNow) nowEl?.remove();
  }
  if (el !== log.lastElementChild) log.append(el);
}
// the answer being worked on: Reading (or Thinking) · N s, and its latest steps
function chatLive(run) {
  const steps = run.steps || [], last = [...steps].reverse().find((s) => s.k === 'think');
  return `<div class="chat-m pr chat-live"><span class="chat-av" aria-hidden="true">${ICON.mark}</span><div class="chat-b"><div class="chat-w">prism · <span class="chat-shim">${last ? 'Thinking' : 'Reading'}</span> <span class="muted chat-secs">${secsSince(run.since)} s</span></div>
    <details class="chat-think" open><summary>What prism is doing</summary>${chatSteps(steps.slice(-12), true)}</details></div></div>`;
}
// The composer: one rounded pill with + (attach files, images or text, where the chat takes them) on the left and
// send on the right. It grows with the text; attachments show as cards inside it, above the text. Pasting an image
// attaches it, pasting a long text attaches it as a file, and files can be dropped on it.
const ATT_MAX = 5, ATT_BYTES = 4 << 20, ATT_TOTAL = 6 << 20, PASTE_AS_FILE = 2500;
function composer(placeholder, attach) {
  return `<form class="cmp"><div class="cmp-atts" hidden></div>
    <div class="cmp-row">${attach ? `<button class="cmp-add" type="button" aria-label="Attach files, images or text" title="Attach images, PDFs or text files up to 4 MB" aria-haspopup="menu">${ICON.plus}</button>` : ''}
    <textarea rows="1" maxlength="4000" placeholder="${esc(placeholder)}" aria-label="Message"></textarea>
    <button class="cmp-send" type="submit" aria-label="Send" title="Send" disabled>${ICON.send}</button></div>
    ${attach ? '<input type="file" multiple hidden accept="image/png,image/jpeg,image/gif,image/webp,application/pdf,text/*,.log,.json,.yaml,.yml,.md,.csv,.sql,.js,.ts,.tsx,.jsx,.go,.py,.rb,.java,.kt,.rs,.c,.h,.cpp,.cs,.php,.sh,.toml,.xml,.html,.css,.diff,.patch">' : ''}
    <p class="cmp-hint"><kbd>Enter</kbd> to send, <kbd>Shift</kbd> <kbd>Enter</kbd> for a new line</p></form>`;
}
const b64bytes = (u8) => { let s = ''; for (let i = 0; i < u8.length; i += 0x8000) s += String.fromCharCode(...u8.subarray(i, i + 0x8000)); return btoa(s); };
const fmtSize = (n) => (n < 1024 ? `${n} B` : n < 1 << 20 ? `${Math.round(n / 1024)} KB` : `${(n / (1 << 20)).toFixed(1)} MB`);
function textDlg() {
  const d = $('#confirmdlg');
  d.innerHTML = `<form method="dialog" class="dlg-b"><h2 class="dlg-t">Add text</h2><p class="dlg-x muted">A log, a stack trace or notes. The model reads it as an attached file.</p>
    <textarea class="dlg-ta" rows="10" spellcheck="false" aria-label="Text to attach"></textarea>
    <div class="dlg-f"><button class="btn quiet" value="no">Cancel</button><button class="btn primary" value="yes">Attach</button></div></form>`;
  d.returnValue = '';
  d.showModal();
  $('textarea', d).focus();
  return new Promise((res) => d.addEventListener('close', () => res(d.returnValue === 'yes' ? $('textarea', d).value : ''), { once: true }));
}
// wireComposer: onSend(text, attachments) returns false when it failed, which puts the question and files back.
// attach: false for a chat that takes text only (nothing pasted or dropped becomes a file).
function wireComposer(box, onSend, { attach = true } = {}) {
  const form = $('form.cmp', box), input = $('textarea', form), btn = $('.cmp-send', form), attsEl = $('.cmp-atts', form), picker = $('input[type=file]', form);
  let busy = false, atts = [];
  const fit = () => { input.style.height = 'auto'; input.style.height = `${Math.min(input.scrollHeight, 200)}px`; form.classList.toggle('tall', input.scrollHeight > 34 || atts.length > 0); btn.disabled = busy || (!input.value.trim() && !atts.length); };
  const paint = () => {
    attsEl.hidden = !atts.length;
    attsEl.innerHTML = atts.map((a, i) => `<div class="ca${a.url ? ' img' : ''}" title="${esc(a.name)} · ${fmtSize(a.size)}">${a.url ? `<img src="${a.url}" alt="">` : `<span class="ca-ic">${esc((a.name.split('.').pop() || 'txt').slice(0, 4).toUpperCase())}</span><span class="ca-n"><b>${esc(a.name)}</b><small>${fmtSize(a.size)}</small></span>`}<button type="button" class="ca-x" data-i="${i}" aria-label="Remove ${esc(a.name)}">${ICON.x}</button></div>`).join('');
    $$('.ca-x', attsEl).forEach((x) => (x.onclick = () => { const [gone] = atts.splice(+x.dataset.i, 1); if (gone.url) URL.revokeObjectURL(gone.url); paint(); input.focus(); }));
    fit();
  };
  const add = async (files) => {
    for (const f of files) {
      if (atts.length >= ATT_MAX) { toast(`Attach at most ${ATT_MAX} files`, true); break; }
      if (f.size > ATT_BYTES) { toast(`${f.name} is over 4 MB`, true); continue; }
      if (atts.reduce((n, a) => n + a.size, 0) + f.size > ATT_TOTAL) { toast('Attachments are limited to 6 MB in all', true); break; }
      const data = b64bytes(new Uint8Array(await f.arrayBuffer()));
      atts.push({ name: f.name || 'pasted', size: f.size, data, url: /^image\/(png|jpeg|gif|webp)$/.test(f.type) ? URL.createObjectURL(f) : '' });
    }
    paint();
  };
  const addText = (t, name = 'pasted-text.txt') => add([new File([t], name, { type: 'text/plain' })]);
  const send = async (q) => {
    q = q.trim();
    if ((!q && !atts.length) || busy) return;
    const mine = atts;
    busy = true; form.classList.add('busy'); input.value = ''; atts = []; paint();
    try { if ((await onSend(q, mine.map(({ name, data }) => ({ name, data })), mine.map((a) => a.name))) === false) { if (!input.value) input.value = q; atts = mine; paint(); } else mine.forEach((a) => a.url && URL.revokeObjectURL(a.url)); }
    finally { busy = false; form.classList.remove('busy'); fit(); input.focus(); }
  };
  if (attach) {
    $('.cmp-add', form).onclick = (e) => menu(e.currentTarget, [
      { label: 'Upload files or images', fn: () => picker.click() },
      { label: 'Add text', fn: async () => { const t = await textDlg(); if (t.trim()) addText(t, 'text.txt'); input.focus(); } },
    ], true, true);
    picker.onchange = () => { add([...picker.files]); picker.value = ''; };
  }
  input.oninput = fit;
  input.onkeydown = (e) => { if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); send(input.value); } };
  input.onpaste = (e) => {
    if (!attach) return;
    const files = [...(e.clipboardData?.files || [])];
    if (files.length) { e.preventDefault(); add(files.map((f, i) => (f.name && f.name !== 'image.png' ? f : new File([f], `pasted-image-${i + 1}.${(f.type.split('/')[1] || 'png')}`, { type: f.type })))); return; }
    const t = e.clipboardData?.getData('text/plain') || '';
    if (t.length > PASTE_AS_FILE) { e.preventDefault(); addText(t); toast('Long text attached as a file'); }
  };
  form.ondragover = (e) => { if (attach && [...e.dataTransfer.types].includes('Files')) { e.preventDefault(); form.classList.add('drop'); } };
  form.ondragleave = (e) => { if (!form.contains(e.relatedTarget)) form.classList.remove('drop'); };
  form.ondrop = (e) => { e.preventDefault(); form.classList.remove('drop'); if (attach) add([...e.dataTransfer.files]); };
  form.onsubmit = (e) => { e.preventDefault(); send(input.value); };
  form.onclick = (e) => { if (e.target === form || e.target.classList.contains('cmp-row')) input.focus(); };
  return { input, send };
}

// seqSVG draws a Mermaid sequence diagram (the subset the server keeps): participants with lifelines, messages in
// order (dashed for returns, a loop for calls to itself), notes, and alt/opt/loop boxes. Rows appear one after
// another, so the diagram plays the flow once; Replay draws it again.
function seqSVG(src) {
  const parts = [], byId = {}, rows = [];
  const part = (id, label) => { if (!byId[id]) { byId[id] = { id, label: label || id }; parts.push(byId[id]); } else if (label) byId[id].label = label; return byId[id]; };
  for (const raw of src.split('\n').slice(1)) {
    const l = raw.trim();
    let m;
    if ((m = l.match(/^(?:participant|actor)\s+(\w+)(?:\s+as\s+(.+))?$/))) part(m[1], m[2]);
    else if ((m = l.match(/^(\w+)\s*(-->>|->>|--x|-x|-->|->|--\)|-\))\s*[+-]?(\w+)\s*:\s*(.*)$/))) { part(m[1]); part(m[3]); rows.push({ t: 'msg', from: m[1], to: m[3], dashed: m[2].startsWith('--'), text: m[4] }); }
    else if ((m = l.match(/^Note\s+(over|left of|right of)\s+(\w+)(?:,(\w+))?\s*:\s*(.+)$/i))) { part(m[2]); if (m[3]) part(m[3]); rows.push({ t: 'note', a: m[2], b: m[3] || m[2], side: m[1], text: m[4] }); }
    else if ((m = l.match(/^(alt|opt|loop|par|critical|break)\b\s*(.*)$/))) rows.push({ t: 'open', kind: m[1], text: m[2] });
    else if ((m = l.match(/^(else|and|option)\b\s*(.*)$/))) rows.push({ t: 'else', text: m[2] });
    else if (l === 'end') rows.push({ t: 'end' });
  }
  if (!parts.length) return '<p class="muted">This diagram couldn’t be drawn.</p>';
  measureCtx ||= document.createElement('canvas').getContext('2d');
  measureCtx.font = `12.5px ${getComputedStyle(document.body).fontFamily}`;
  const tw = (t) => Math.ceil(measureCtx.measureText(t).width);
  // columns: wide enough for each header and for the labels of messages between neighbours
  const idx = Object.fromEntries(parts.map((p, i) => [p.id, i]));
  const gap = parts.map(() => 150);
  for (const r of rows) if (r.t === 'msg') { const a = idx[r.from], b = idx[r.to], lo = Math.min(a, b), hi = Math.max(a, b); if (hi > lo) { const need = (tw(r.text) + 40) / (hi - lo); for (let i = lo; i < hi; i++) gap[i] = Math.max(gap[i], need); } else gap[a] = Math.max(gap[a], tw(r.text) + 70); }
  parts.forEach((p, i) => { p.w = Math.max(96, tw(p.label) + 28); if (i) gap[i - 1] = Math.max(gap[i - 1], (parts[i - 1].w + p.w) / 2 + 24); });
  let x = 24 + parts[0].w / 2;
  parts.forEach((p, i) => { p.x = x; x += gap[i] || 0; });
  const W = parts[parts.length - 1].x + parts[parts.length - 1].w / 2 + 24, HEAD = 40;
  let y = HEAD + 26, n = 0, body = '';
  const stack = [], row = (html) => { body += `<g class="sq-r" style="--i:${n++}">${html}</g>`; };
  const wrapEsc = (t) => esc(t);
  for (const r of rows) {
    if (r.t === 'msg') {
      const a = byId[r.from], b = byId[r.to], self = a === b;
      const cls = `sq-m${r.dashed ? ' ret' : ''}`;
      if (self) {
        row(`<path class="${cls}" d="M${a.x} ${y} h34 v22 h-30" marker-end="url(#sq-ah)"/><text class="sq-t" x="${a.x + 42}" y="${y + 15}">${wrapEsc(r.text)}</text>`);
        y += 44;
      } else {
        const dir = b.x > a.x ? 1 : -1;
        row(`<line class="${cls}" x1="${a.x}" y1="${y}" x2="${b.x - dir * 5}" y2="${y}" marker-end="url(#sq-ah)"${r.dashed ? '' : ' pathLength="1"'}/><text class="sq-t${r.dashed ? ' ret' : ''}" x="${(a.x + b.x) / 2}" y="${y - 7}" text-anchor="middle">${wrapEsc(r.text)}</text>`);
        y += 40;
      }
    } else if (r.t === 'note') {
      const a = byId[r.a], b = byId[r.b], kind = /^(new|added)\b/i.test(r.text) ? ' new' : /^(changed|modified)\b/i.test(r.text) ? ' chg' : '';
      let x0 = Math.min(a.x, b.x) - 50, x1 = Math.max(a.x, b.x) + 50;
      const w = Math.max(x1 - x0, tw(r.text) + 20);
      if (r.side === 'left of') { x1 = a.x - 10; x0 = x1 - w; } else if (r.side === 'right of') { x0 = a.x + 10; x1 = x0 + w; } else { const c = (x0 + x1) / 2; x0 = c - w / 2; x1 = c + w / 2; }
      row(`<rect class="sq-n${kind}" x="${x0}" y="${y - 12}" width="${x1 - x0}" height="26" rx="5"/><text class="sq-nt${kind}" x="${(x0 + x1) / 2}" y="${y + 5}" text-anchor="middle">${wrapEsc(r.text)}</text>`);
      y += 40;
    } else if (r.t === 'open') {
      stack.push({ kind: r.kind, text: r.text, y0: y - 14, elses: [], n: n++ });
      y += 22;
    } else if (r.t === 'else' && stack.length) {
      stack[stack.length - 1].elses.push({ y: y - 8, text: r.text });
      y += 22;
    } else if (r.t === 'end' && stack.length) {
      const blk = stack.pop(), d = stack.length * 8, x0 = 10 + d, x1 = W - 10 - d, y1 = y - 10;
      const tag = `${blk.kind}`, tagW = tw(tag) + 14;
      body = `<g class="sq-r sq-blk" style="--i:${blk.n}"><rect class="sq-b" x="${x0}" y="${blk.y0}" width="${x1 - x0}" height="${y1 - blk.y0}" rx="6"/>
        <path class="sq-bt" d="M${x0} ${blk.y0 + 6} a6 6 0 0 1 6 -6 h${tagW - 6} v14 l-6 6 h-${tagW}z"/><text class="sq-btt" x="${x0 + 7}" y="${blk.y0 + 14}">${esc(tag)}</text>
        ${blk.text ? `<text class="sq-bl" x="${x0 + tagW + 8}" y="${blk.y0 + 14}">[${esc(blk.text)}]</text>` : ''}
        ${blk.elses.map((e) => `<line class="sq-be" x1="${x0}" y1="${e.y}" x2="${x1}" y2="${e.y}"/><text class="sq-bl" x="${x0 + 8}" y="${e.y + 14}">[${esc(e.text || 'else')}]</text>`).join('')}</g>` + body;
      y += 8;
    }
  }
  const H = y + 6;
  const heads = parts.map((p) => `<line class="sq-life" x1="${p.x}" y1="${HEAD}" x2="${p.x}" y2="${H - 4}"/><rect class="sq-h" x="${p.x - p.w / 2}" y="4" width="${p.w}" height="${HEAD - 8}" rx="6"/><text class="sq-ht" x="${p.x}" y="${HEAD / 2 + 4}" text-anchor="middle">${esc(p.label)}</text>`).join('');
  return `<svg class="seq" viewBox="0 0 ${W} ${H}" width="${W}" height="${H}" role="img" aria-label="Sequence diagram with ${parts.length} participants">
    <defs><marker id="sq-ah" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M0 0 10 5 0 10z" class="sq-ahp"/></marker></defs>
    ${heads}${body}</svg>`;
}

// While "Generate explainer" runs: a diagram drawing itself, the elapsed time, and a poll that swaps in the
// explainer (or the error) when it's done.
function explainProgress() {
  return `<div class="exg" role="status" aria-live="polite"><svg class="exg-art" viewBox="0 0 220 90" aria-hidden="true">
      <rect class="exg-n" x="6" y="8" width="60" height="24" rx="5" style="--i:0"/><rect class="exg-n" x="80" y="33" width="60" height="24" rx="5" style="--i:1"/>
      <rect class="exg-n" x="154" y="8" width="60" height="24" rx="5" style="--i:2"/><rect class="exg-n" x="154" y="58" width="60" height="24" rx="5" style="--i:3"/>
      <path class="exg-e" d="M66 20 C74 20 72 45 80 45" pathLength="1" style="--i:0"/><path class="exg-e" d="M140 45 C148 45 146 20 154 20" pathLength="1" style="--i:1"/>
      <path class="exg-e" d="M140 45 C148 45 146 70 154 70" pathLength="1" style="--i:2"/></svg>
    <div><h2>Generating the explainer</h2><p class="muted">The model is reading the diff and the code around it to draw what changed and how it runs. <span class="num" data-el></span></p></div></div>`;
}
function pollExplainer(pane, r) {
  const my = NAV, t0 = Date.now();
  let tick = 0;
  const t = setInterval(async () => {
    if (my !== NAV || !pane.isConnected) return clearInterval(t);
    const el = $('[data-el]', pane);
    if (el) el.textContent = fmtDur(Date.now() - t0);
    if (++tick % 3) return; // the clock ticks every second, the review is fetched every third
    const x = await api(`/api/reviews/${enc(r.id)}`, { quiet: true }).catch(() => null);
    if (!x || x.explaining) return;
    clearInterval(t);
    Object.assign(r, { explainer: x.explainer, explain_error: x.explain_error, explaining: false, summary_body: x.summary_body });
    if (x.explainer) toast('Explainer ready');
    else toast(`The explainer failed: ${x.explain_error || 'unknown error'}`, true);
    explainerTab(pane, r);
  }, 1000);
}

function explainerTab(pane, r) {
  const ex = r.explainer;
  if (!ex) {
    const can = r.status === 'done';
    pane.innerHTML = (r.explaining ? explainProgress() : emptyState({ icon: 'book', title: 'No explainer for this review',
      text: `${r.explain_error ? `<span title="${esc(r.explain_error)}">The model couldn’t write the explainer last time.</span>` : 'This review has no explainer.'} ${can ? 'Generate one to get a diagram of what changed and how the code runs after it, here and in the summary if it hasn’t been posted yet. It takes a minute or two.' : ''}`,
      action: can ? { label: r.explain_error ? 'Try again' : 'Generate explainer', attrs: 'data-gen-explain' } : null })) + (can ? chatLink(r) : '');
    const gen = $('[data-gen-explain]', pane);
    if (gen) gen.onclick = () => busy(gen, 'Starting…', async () => {
      try { await api(`/api/reviews/${enc(r.id)}/explain`, { method: 'POST' }); r.explaining = true; r.explain_error = ''; explainerTab(pane, r); say('Writing the explainer'); }
      catch (x) { toast(x.message, true); }
    });
    if (r.explaining) pollExplainer(pane, r);
    return;
  }
  const lenses = ex.lenses || [];
  const seq = ex.sequence ? `<section class="seq-sec"><div class="sec-h"><h2>How it runs after this change</h2><span class="muted">Who calls whom, in order. Highlighted notes mark what this pull request adds or changes.</span><button class="btn quiet sm" type="button" data-replay>Replay</button></div>
    <div class="seq-box" tabindex="0" aria-label="Sequence diagram"></div>
    <details class="howto"><summary>Mermaid source</summary><div class="seq-src"><pre><code>${esc(ex.sequence)}</code></pre><button class="btn quiet sm" type="button" data-copy>${ICON.copy}Copy</button></div></details></section>` : '';
  // Post diagrams: the diagrams back on the pull request (a deleted note, a review from before them); from the
  // newest review only, as the server checks too (hook_prism_own.go)
  const canPost = r.status === 'done' && !r.replay && !prClosed(r) && (lenses.length || ex.sequence);
  const postBar = !canPost ? '' : r.stale
    ? `<p class="muted">A newer review of this pull request posts its diagrams${r.newer ? `: <a href="#/reviews/${enc(r.newer)}">open the newer review</a>` : ''}.</p>`
    : `<div class="ex-post"><button class="btn sm" type="button" data-post-diagrams>Post diagrams</button> <span class="muted">Puts these diagrams on the pull request again, ${r.trigger ? 'in prism’s summary comment when it has one' : 'in a comment of their own'}.</span></div>`;
  pane.innerHTML = `<div class="ex">${postBar}<div class="md">${md(ex.story)}</div>
    ${lenses.length ? `<h2 class="ex-h">What changed</h2>${lenses.length > 1 ? `<div class="lenses" role="group" aria-label="Lenses">${lenses.map((l, i) => `<button type="button" data-l="${i}" aria-pressed="false">${esc(l.title)}</button>`).join('')}</div>` : ''}
    <p class="ldesc"></p>
    <div class="ex-bar">
      <div class="btn-group" role="group" aria-label="Mode">${['diff', 'before', 'after', 'steps'].map((m) => `<button class="btn sm" type="button" data-m="${m}" aria-pressed="false">${cap(m)}</button>`).join('')}</div>
      <div class="flts" role="group" aria-label="Filter by status"></div>
      <select class="sel" aria-label="Filter by kind"></select>
      <div class="zoom"><button class="btn sm icon-btn" type="button" data-z="-" aria-label="Zoom out">−</button><button class="btn sm" type="button" data-z="fit" aria-label="Fit graph">Fit</button><button class="btn sm icon-btn" type="button" data-z="+" aria-label="Zoom in">+</button></div>
    </div>
    <div class="steps" hidden></div>
    <div class="ex-stage"><div class="canvas" tabindex="0" aria-label="Graph. Drag to pan, Cmd or Ctrl and scroll to zoom."></div><aside class="insp" aria-live="polite"></aside></div>` : ''}${seq}${r.status === 'done' ? chatLink(r) : ''}</div>`;
  const pd = $('[data-post-diagrams]', pane);
  if (pd) pd.onclick = () => busy(pd, 'Posting…', async () => {
    try {
      const out = await api(`/api/reviews/${enc(r.id)}/diagrams`, { method: 'POST', body: {} });
      toast('Diagrams posted', out?.url ? { action: { label: 'View comment', href: out.url } } : {});
    } catch (x) { toast(x.message, true); }
  });
  if (seq) {
    const box = $('.seq-box', pane), draw = () => { box.innerHTML = seqSVG(ex.sequence); };
    draw();
    $('[data-replay]', pane).onclick = draw;
    $('[data-copy]', pane).onclick = () => copyText(ex.sequence, 'Mermaid source copied');
  }
  if (!lenses.length) return;
  const lensBtns = $$('.lenses button', pane);
  const pick = (i) => { lensBtns.forEach((b, j) => b.setAttribute('aria-pressed', String(j === i))); drawLens(pane, lenses[i]); };
  lensBtns.forEach((b) => (b.onclick = () => pick(+b.dataset.l)));
  pick(0);
}

let measureCtx = null;
function drawLens(pane, lens) {
  $('.ldesc', pane).textContent = lens.description || '';
  const canvas = $('.canvas', pane), insp = $('.insp', pane), stepsEl = $('.steps', pane);
  const nodes = lens.nodes || [], steps = lens.steps || [];
  const ids = new Set(nodes.map((n) => n.id));
  const edges = (lens.edges || []).filter((e) => ids.has(e.from) && ids.has(e.to));
  const byId = Object.fromEntries(nodes.map((n) => [n.id, n]));
  const W = 260;

  // node cards first, so dagre gets their real height
  const world = document.createElement('div');
  world.className = 'world';
  world.innerHTML = nodes.map((n) => `<div class="node ${esc(n.status)}" data-id="${esc(n.id)}" tabindex="0" role="button" aria-label="${esc(n.label)}, ${esc(n.kind)}, ${esc(n.status)}">
      <div class="k"><span>${esc(n.kind)} · ${esc(n.status)}</span>${n.verdict ? `<b>${esc(n.verdict)}</b>` : ''}</div>
      <div class="lb" title="${esc(n.label)}">${esc(n.label)}</div>
      ${n.detail ? `<div class="dt">${esc(n.detail)}</div>` : ''}
      ${(n.changes || []).slice(0, 2).map((c) => `<div class="ch" title="${esc(c.field)}: ${esc(c.before || '')} → ${esc(c.after || '')}">${esc(c.field)}: ${c.before ? `<s>${esc(c.before)}</s> ` : ''}${esc(c.after || '')}</div>`).join('')}</div>`).join('');
  canvas.innerHTML = '';
  canvas.append(world);
  const nodeEls = $$('.node', world);
  const hs = Object.fromEntries(nodeEls.map((el) => [el.dataset.id, el.offsetHeight]));
  measureCtx ||= document.createElement('canvas').getContext('2d');
  measureCtx.font = `13px ${getComputedStyle(document.body).fontFamily}`;
  const lw = (t) => Math.ceil(measureCtx.measureText(t).width) + 8;

  const groups = [...new Set(nodes.map((n) => n.group).filter(Boolean))];
  const layout = (rankdir) => {
    const g = new dagre.graphlib.Graph({ compound: true, multigraph: true });
    g.setGraph({ rankdir, nodesep: 32, ranksep: 64, marginx: 32, marginy: 32 });
    g.setDefaultEdgeLabel(() => ({}));
    groups.forEach((gr) => g.setNode(`grp:${gr}`, {}));
    nodes.forEach((n) => { g.setNode(n.id, { width: W, height: hs[n.id] || 60 }); if (n.group) g.setParent(n.id, `grp:${n.group}`); });
    edges.forEach((e, i) => g.setEdge(e.from, e.to, e.label ? { width: lw(e.label), height: 20, labelpos: 'c' } : { width: 0, height: 0 }, `e${i}`));
    dagre.layout(g);
    return g;
  };
  const fitScale = (gw, gh) => Math.min(canvas.clientWidth / gw, canvas.clientHeight / gh);
  const lr = layout('LR'), tb = layout('TB');
  const g = fitScale(lr.graph().width, lr.graph().height) >= fitScale(tb.graph().width, tb.graph().height) ? lr : tb;
  const gw = g.graph().width, gh = g.graph().height;
  world.style.width = `${gw}px`; world.style.height = `${gh}px`;
  nodeEls.forEach((el) => { const b = g.node(el.dataset.id); el.style.left = `${b.x - W / 2}px`; el.style.top = `${b.y - b.height / 2}px`; });

  const mk = { unchanged: 'n', modified: 'n', added: 'a', removed: 'r' };
  let svg = `<svg width="${gw}" height="${gh}" xmlns="http://www.w3.org/2000/svg" aria-hidden="true"><defs>${['n', 'a', 'r'].map((k) => `<marker id="ar-${k}" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M0 0 10 5 0 10z" class="mk-${k}"/></marker>`).join('')}</defs>`;
  edges.forEach((e, i) => {
    const ed = g.edge({ v: e.from, w: e.to, name: `e${i}` });
    if (!ed) return;
    const pts = ed.points, key = esc(`${e.from}->${e.to}`);
    let d = `M${pts[0].x},${pts[0].y}`;
    for (let k = 1; k < pts.length - 1; k++) { const p = pts[k], q = pts[k + 1]; d += ` Q${p.x},${p.y} ${(p.x + q.x) / 2},${(p.y + q.y) / 2}`; }
    d += ` L${pts[pts.length - 1].x},${pts[pts.length - 1].y}`;
    svg += `<path class="edge ${esc(e.status)}" data-e="${key}" d="${d}" marker-end="url(#ar-${mk[e.status] || 'n'})"/>`;
    if (e.label && ed.x != null) { const w = lw(e.label); svg += `<g class="elabel" data-e="${key}"><rect x="${ed.x - w / 2}" y="${ed.y - 10}" width="${w}" height="20" rx="4"/><text x="${ed.x}" y="${ed.y}" text-anchor="middle" dominant-baseline="central">${esc(e.label)}</text></g>`; }
  });
  svg += '</svg>';
  world.insertAdjacentHTML('afterbegin', svg + groups.map((gr) => { const b = g.node(`grp:${gr}`); return b ? `<div class="grp" style="left:${b.x - b.width / 2}px;top:${b.y - b.height / 2}px;width:${b.width}px;height:${b.height}px"><span>${esc(gr)}</span></div>` : ''; }).join(''));

  // filters
  const statusCount = (s) => nodes.filter((n) => n.status === s).length;
  const flts = new Set();
  let kind = '';
  $('.flts', pane).innerHTML = ['added', 'removed', 'modified'].filter(statusCount).map((s) => `<button class="flt" type="button" data-fs="${s}" aria-pressed="false"><span class="sw ${s}"></span>${s} ${num(statusCount(s))}</button>`).join('');
  const kinds = [...new Set(nodes.map((n) => n.kind))];
  const sel = $('.sel', pane);
  sel.innerHTML = '<option value="">All kinds</option>' + kinds.map((k) => { const ks = nodes.filter((n) => n.kind === k), ch = ks.filter((n) => n.status !== 'unchanged').length; return `<option value="${esc(k)}">${esc(k)} (${ks.length}${ch ? `, ${ch} changed` : ''})</option>`; }).join('');
  sel.onchange = () => { kind = sel.value; paint(); };
  $$('.flt', pane).forEach((b) => (b.onclick = () => { const s = b.dataset.fs; flts.has(s) ? flts.delete(s) : flts.add(s); b.setAttribute('aria-pressed', String(flts.has(s))); paint(); }));

  // pan / zoom: scale 1 so text is real 13px; Fit is explicit
  let s = 1, tx = 0, ty = 0;
  const apply = () => { world.style.transform = `translate(${tx}px,${ty}px) scale(${s})`; };
  const changed = nodes.filter((n) => n.status !== 'unchanged').map((n) => g.node(n.id)).filter(Boolean);
  // whole graph if it fits; else start at the first changed rank along the flow, centred on it
  const flowX = g === lr;
  const view0 = () => {
    const cw = canvas.clientWidth, ch = canvas.clientHeight;
    s = 1;
    if ((gw <= cw && gh <= ch) || !changed.length) { tx = (cw - gw) / 2; ty = (ch - gh) / 2; return apply(); }
    const lo = (b) => (flowX ? b.x - b.width / 2 : b.y - b.height / 2), mid = (b) => (flowX ? b.y : b.x);
    const m0 = Math.min(...changed.map(lo)) - 24;
    const band = changed.filter((b) => lo(b) < m0 + 24 + 40); // the first changed rank
    const c = band.reduce((a, b) => a + mid(b), 0) / band.length;
    const clamp = (v, size, view) => (size <= view ? (view - size) / 2 : Math.min(0, Math.max(view - size, v)));
    if (flowX) { tx = clamp(-m0, gw, cw); ty = clamp(ch / 2 - c, gh, ch); }
    else { ty = clamp(-m0, gh, ch); tx = clamp(cw / 2 - c, gw, cw); }
    apply();
  };
  const fit = () => {
    const cw = canvas.clientWidth, ch = canvas.clientHeight;
    s = Math.min(1, Math.max(0.4, fitScale(gw, gh)));
    tx = (cw - gw * s) / 2; ty = (ch - gh * s) / 2; apply();
  };
  const zoomAt = (k, cx, cy) => { const ns = Math.min(2, Math.max(0.4, s * k)); tx = cx - (cx - tx) * ns / s; ty = cy - (cy - ty) * ns / s; s = ns; apply(); };
  view0();
  canvas.onwheel = (e) => {
    if (!e.ctrlKey && !e.metaKey) return; // plain scroll scrolls the page
    e.preventDefault();
    const rc = canvas.getBoundingClientRect();
    zoomAt(Math.exp(-e.deltaY * 0.01), e.clientX - rc.left, e.clientY - rc.top);
  };
  let drag = null;
  canvas.onpointerdown = (e) => { if (e.target.closest('.node')) return; drag = { x: e.clientX - tx, y: e.clientY - ty }; canvas.classList.add('drag'); canvas.setPointerCapture(e.pointerId); };
  canvas.onpointermove = (e) => { if (drag) { tx = e.clientX - drag.x; ty = e.clientY - drag.y; apply(); } };
  canvas.onpointerup = canvas.onpointercancel = () => { drag = null; canvas.classList.remove('drag'); };
  $$('[data-z]', pane).forEach((b) => (b.onclick = () => (b.dataset.z === 'fit' ? fit() : zoomAt(b.dataset.z === '+' ? 1.2 : 1 / 1.2, canvas.clientWidth / 2, canvas.clientHeight / 2))));
  canvas.onkeydown = (e) => {
    if (e.target !== canvas && e.key !== 'Escape') { if ((e.key === 'Enter' || e.key === ' ') && e.target.closest('.node')) { e.preventDefault(); inspect(e.target.closest('.node').dataset.id); } return; }
    if (e.key === '+' || e.key === '=') zoomAt(1.2, canvas.clientWidth / 2, canvas.clientHeight / 2);
    else if (e.key === '-') zoomAt(1 / 1.2, canvas.clientWidth / 2, canvas.clientHeight / 2);
    else if (e.key === '0') view0();
    else if (e.key === 'Escape' && selId) inspect(selId);
  };

  // modes + selection
  let mode = 'diff', step = 0, selId = null;
  const stepOf = {};
  steps.forEach((st, i) => { (st.nodes || []).forEach((id) => (stepOf[id] = i)); (st.edges || []).forEach((id) => (stepOf['e:' + id] = i)); });
  const edgeEls = $$('[data-e]', world), grpEls = $$('.grp', world);
  const edgeStatus = Object.fromEntries(edges.map((e) => [`${e.from}->${e.to}`, e.status]));
  const visible = (status, key) => {
    if (mode === 'before') return status !== 'added';
    if (mode === 'after') return status !== 'removed';
    if (mode === 'steps') { const k = stepOf[key]; return k === undefined || k <= step ? status !== 'removed' : status !== 'added'; }
    return true;
  };
  const paint = () => {
    const related = selId ? new Set([selId, ...edges.filter((e) => e.from === selId || e.to === selId).flatMap((e) => [e.from, e.to])]) : null;
    const filtering = flts.size || kind;
    nodeEls.forEach((el) => {
      const n = byId[el.dataset.id];
      el.classList.toggle('ghost', !visible(n.status, n.id));
      const off = (flts.size && !flts.has(n.status)) || (kind && n.kind !== kind);
      el.classList.toggle('dim', !!(off || (related && !related.has(n.id))));
      el.classList.toggle('sel', selId === n.id);
      el.classList.toggle('now', mode === 'steps' && stepOf[n.id] === step);
      const plain = mode === 'before' || mode === 'after' || (mode === 'steps' && stepOf[n.id] !== step);
      el.classList.toggle('added', n.status === 'added' && !plain);
      el.classList.toggle('removed', n.status === 'removed' && !plain);
    });
    edgeEls.forEach((el) => {
      const k = el.dataset.e, st = edgeStatus[k] || 'unchanged', [a, b] = k.split('->');
      el.classList.toggle('ghost', !visible(st, 'e:' + k) || !visible(byId[a]?.status, a) || !visible(byId[b]?.status, b));
      el.classList.toggle('dim', !!(related && !(a === selId || b === selId)) || !!filtering);
    });
    grpEls.forEach((el) => el.classList.toggle('dim', !!filtering));
    stepsEl.hidden = mode !== 'steps' || !steps.length;
    if (!stepsEl.hidden) {
      stepsEl.innerHTML = `<span class="num muted">Step ${step + 1} of ${steps.length}</span><span class="cap">${esc(steps[step].caption)}</span><button class="btn sm" type="button" data-s="-1"${step === 0 ? ' disabled' : ''}>Previous</button><button class="btn sm" type="button" data-s="1"${step === steps.length - 1 ? ' disabled' : ''}>Next</button>`;
      $$('[data-s]', stepsEl).forEach((b) => (b.onclick = () => { step = Math.max(0, Math.min(steps.length - 1, step + +b.dataset.s)); paint(); }));
    }
  };
  const modeBtns = $$('[data-m]', pane);
  const setMode = (m) => { mode = m; step = 0; modeBtns.forEach((b) => b.setAttribute('aria-pressed', String(b.dataset.m === m))); paint(); };
  modeBtns.forEach((b) => (b.onclick = () => setMode(b.dataset.m)));

  const empty = '<p class="muted">Select a node to see what changed.</p>';
  const inspect = (id, keep) => {
    selId = selId === id && !keep ? null : id;
    paint();
    if (!selId) { insp.innerHTML = empty; return; }
    const n = byId[selId];
    const uses = edges.filter((e) => e.from === selId), usedBy = edges.filter((e) => e.to === selId);
    const list = (es, k) => `<ul>${es.map((e) => `<li><button class="lnk" type="button" data-sel="${esc(e[k])}">${esc(byId[e[k]]?.label)}</button></li>`).join('')}</ul>`;
    insp.innerHTML = `<div class="muted">${esc(n.kind)} · ${esc(n.status)}</div>
      <div class="lb">${esc(n.label)}</div>
      ${n.verdict ? `<div class="vd">${esc(n.verdict)}</div>` : ''}
      ${n.detail ? `<p>${esc(n.detail)}</p>` : ''}
      ${(n.changes || []).length ? `<div><h4>Changes</h4><table class="plain"><thead><tr><th>Field</th><th>Before</th><th>After</th></tr></thead><tbody>${n.changes.map((c) => `<tr><td>${esc(c.field)}</td><td>${c.before ? `<s>${esc(c.before)}</s>` : ''}</td><td>${esc(c.after || '')}</td></tr>`).join('')}</tbody></table></div>` : ''}
      ${usedBy.length ? `<div><h4>Used by</h4>${list(usedBy, 'from')}</div>` : ''}
      ${uses.length ? `<div><h4>Uses</h4>${list(uses, 'to')}</div>` : ''}
      ${(n.refs || []).length ? `<div class="refs">${n.refs.map((rf) => `<a href="#" data-path="${esc(rf.path)}" data-line="${rf.line}">${esc(rf.path)}:${rf.line}</a>`).join('')}</div>` : ''}`;
    $$('[data-sel]', insp).forEach((b) => (b.onclick = () => inspect(b.dataset.sel, true)));
  };
  insp.innerHTML = empty;
  nodeEls.forEach((el) => (el.onclick = () => inspect(el.dataset.id)));
  setMode('diff');
}

// ---------- learnings (per repo) ----------
async function viewLearnings(repo) {
  const my = NAV;
  const head = pageHeader({ top: true, title: 'Learnings', meta: ['Rules prism follows when it reviews each repository'] });
  // the rules' panel: its heading, the rules box and the shared file below
  const lpSk = (now) => skeleton('head', 0, { w: '40%', meta: false, now }) + skeleton('lines', 1, { now }) + `<div class="sk${now ? ' sk-now' : ''} sk-lp" aria-hidden="true">${sb('100%', 'in ta')}</div>` + skeleton('lines', 3, { now });
  mount(head + `<div class="learn"><nav class="l-list">${skeleton('side', 4)}</nav><div class="lp">${lpSk(false)}</div></div>`);
  const meNow = await ME_P, ME_ADMIN = meNow.error ? true : !!meNow.admin; // unknown: let the server's 403 decide
  let list;
  try { list = await pace(api('/api/learnings')); } catch (e) { if (my === NAV) mount(head + loadError('learnings', e)); return; }
  if (my !== NAV) return;
  if (!list.length && !repo) return mount(head + emptyState({ icon: 'book', title: 'No learnings yet', text: 'Learnings are created when you dismiss a finding and tell prism why, or you can write rules here after your first review.' }));
  if (!repo) repo = (list.find((x) => x.count) || list[0]).repo;
  const known = list.find((x) => sameRepo(x.repo, repo)); // names are case-insensitive: the list's spelling
  if (known) repo = known.repo;
  else list.push({ repo, count: 0 }); // named in the link (a repository chat's rule): show it even with no rules yet
  mount(head + `<div class="learn"><nav class="l-list" aria-label="Repositories">${list.map((x) => `<a href="#/learnings/${esc(x.repo)}"${x.repo === repo ? ' aria-current="page"' : ''}><span class="mono">${esc(x.repo)}${attSlot(x.repo, true)}</span><span class="sub">${x.count ? `${num(x.count)} ${x.count === 1 ? 'rule' : 'rules'}` : 'No rules'}${x.updated ? ` · updated ${agoHTML(x.updated)}` : ''}</span></a>`).join('')}
      <select aria-label="Repository">${list.map((x) => `<option value="${esc(x.repo)}"${x.repo === repo ? ' selected' : ''}>${esc(x.repo)} (${x.count || 0})</option>`).join('')}</select></nav>
    <div class="lp" id="lp" aria-busy="true">${lpSk(true)}</div></div>`);
  $('.l-list select').onchange = (e) => { location.hash = `#/learnings/${e.target.value}`; };
  let d;
  try { d = await loadInto($('#lp'), api(`/api/learnings/${repoPath(repo)}`)); }
  catch (e) { if (my === NAV) $('#lp').innerHTML = loadError(`the rules of ${repo}`, e); return; }
  if (my !== NAV) return;
  setCrumbs([['Learnings', '#/learnings'], [d.repo, '', true]]);
  document.title = `${d.repo} · Learnings · prism`;
  $('#lp').innerHTML = `<div class="lp-h"><h2><span class="muted">${esc(d.repo.split('/')[0])} /</span> ${esc(d.repo.split('/')[1] || '')}</h2>${ME_ADMIN ? '<button class="btn primary" id="lsave" disabled>Save</button>' : ''}</div>
    <section id="lasks" hidden aria-live="polite"></section>
    <section id="lrules"><div class="lp-sh"><h3>Your rules <span class="muted" id="lcount"></span></h3>${ME_ADMIN ? '<button class="btn sm" type="button" id="limp-open">Import from file</button><input type="file" id="limp-file" multiple hidden accept=".md,.markdown,.txt">' : ''}</div>
      <p class="help">One rule per line. Every review and verifier of this repo follows them.${ME_ADMIN ? ' To bring in guidelines your team already wrote, import the files or drop them here.' : ''}</p>
      ${ME_ADMIN ? '' : '<p class="help">Only an admin can edit these. Teach prism with “Bypass” on a finding.</p>'}
      ${ME_ADMIN ? '<div class="limp" id="limp" hidden></div><p class="help limp-edit" id="ledit-imp" hidden></p><p class="help limp-edit" id="lstale" role="status" hidden></p>' : ''}
      <textarea id="ltext"${ME_ADMIN ? '' : ' readonly'} aria-label="Rules for ${esc(d.repo)}" placeholder="No rules yet. Example: - Do not flag missing await on logger.info calls: they are synchronous."></textarea>
      <p class="help">Stored in the database (${esc(d.local_path)}).</p><div id="lvers"></div><div id="lsrc"></div></section>
    <section><h3>Shared with the team</h3>
      <p class="help">Read from <code>${esc(d.shared_path)}</code> on the base branch. Commit that file to share rules with everyone who uses prism.</p>
      ${d.shared ? `<div class="md shared">${md(d.shared)}</div>` : '<p class="muted">This repo has no shared learnings file yet.</p>'}</section>
    <section id="ldream" hidden></section>
    <section id="lsec" hidden></section>
    ${d.team ? `<section><details><summary>Team learnings</summary><p class="help">Built into prism, plus what admins kept from “Share learnings across repos”. Every repository’s reviews read them.</p><div class="md" id="lteam-md">${md(d.team)}</div><div id="lteam-auto"></div><div id="lteam-hist"></div></details></section>` : ''}`;
  // Undo and Restore live in the team History (each sends the version it shows, so a change that landed meanwhile is
  // never the one undone); after one, the team text above is read again too
  const teamHist = () => ruleHistory($('#lteam-hist'), { url: '/api/learnings/team', admin: ME_ADMIN, my, team: true, done: async () => {
    teamHist();
    const t = await api(`/api/learnings/${repoPath(repo)}`, { quiet: true }).catch(() => null), box = $('#lteam-md');
    if (t && box && my === NAV) box.innerHTML = md(t.team || '');
  } });
  if ($('#lteam-hist')) { teamHist(); teamAuto($('#lteam-auto'), ME_ADMIN); }
  secFacts(repo, my);
  // the rules that name the pull requests they came from ("from #12, #40"); ?rule= opens the list at one
  const sources = (srcs = []) => {
    const box = $('#lsrc'), want = lastQ.get('rule');
    if (!box) return;
    box.innerHTML = srcs.length ? `<details class="lsrc"${want ? ' open' : ''}><summary>Where rules came from <span class="muted">${plural(srcs.length, 'rule')} from pull requests</span></summary><ul class="lrn-l">${srcs.map((s) => `<li data-rule="${esc(s.key)}"><div>${inline(esc(s.rule))}</div><div class="sub muted">from ${prRefsHTML(s.prs, d.repo)}</div></li>`).join('')}</ul></details>` : '';
    const li = want && $$('[data-rule]', box).find((x) => x.dataset.rule === want);
    if (!li) return;
    // the rules box, the asks and the history above it are still filling in and push it down: keep it in view while
    // they grow, until they settle or the person scrolls
    const go = () => li.isConnected && li.scrollIntoView({ block: 'center' }), ro = new ResizeObserver(go);
    const stop = () => { ro.disconnect(); ['wheel', 'touchmove', 'keydown', 'mousedown'].forEach((t) => removeEventListener(t, stop)); };
    ['wheel', 'touchmove', 'keydown', 'mousedown'].forEach((t) => addEventListener(t, stop, { passive: true }));
    ro.observe($('#lp')); setTimeout(stop, 3000); go(); flash(li);
  };
  sources(d.sources);
  const ta = $('#ltext'), btn = $('#lsave') || document.createElement('button');
  let saved = d.local || '', base = d.base; // base: what a hand save edited, so the server refuses one over newer rules
  ta.value = saved;
  // count rules the way the server does (rulesList): "- " lines, not headings or prose
  const ruleCount = (t) => t.split('\n').filter((l) => /^-\s+\S/.test(l.trim())).length;
  const sync = () => {
    ta.rows = Math.max(6, ta.value.split('\n').length + 2);
    ta.style.height = 'auto'; ta.style.height = `${Math.max(ta.offsetHeight, ta.scrollHeight + 2)}px`; // wrapped lines too
    const n = ruleCount(ta.value);
    $('#lcount').textContent = plural(n, 'rule');
    btn.disabled = ta.value === saved;
  };
  sync();
  ta.oninput = sync;
  // editing an import before applying it: Save applies the import with this text (checked, backed up, recorded)
  let importEdit = null;
  const setImportEdit = (x) => {
    importEdit = x;
    const el = $('#ledit-imp');
    if (!el) return;
    el.hidden = !x;
    el.innerHTML = x ? `Editing the proposal “${esc(x.label)}”. Save applies it. <button class="lnk" type="button">Cancel</button>` : '';
    if (x) $('button', el).onclick = () => { setImportEdit(null); ta.value = saved; sync(); };
  };
  // Save keeps its place and says it's done; the text box can't change under the save
  const doSave = async () => {
    if (btn.disabled || btn.getAttribute('aria-busy') === 'true') return;
    ta.readOnly = true;
    try {
      await busy(btn, importEdit ? 'Applying…' : 'Saving…', async () => {
        if (importEdit) { // the document only when the admin changed it ("" = as proposed: the server has it)
          await api(`/api/learnings/${repoPath(repo)}/chat/${enc(importEdit.id)}`, { method: 'POST', body: { action: 'apply', doc: ta.value === importEdit.doc ? '' : ta.value } });
          setImportEdit(null); saved = ta.value; toast('Applied: the next review follows the new rules');
          chat.load({ fresh: true }); versions();
        } else { const res = await api(`/api/learnings/${repoPath(repo)}`, { method: 'PUT', body: { local: ta.value, base } }); if (typeof res.local === 'string') ta.value = res.local; saved = ta.value; base = res.base; const st = $('#lstale'); if (st) st.hidden = true; toast('Learnings saved'); }
      }, { done: 'Saved' });
    }
    catch (e) { toast(e.message, true); }
    ta.readOnly = false;
    sync();
  };
  btn.onclick = doSave;
  ta.onkeydown = (e) => { if ((e.metaKey || e.ctrlKey) && e.key === 's') { e.preventDefault(); doSave(); } };
  // the rules on the server, into the text box: never over unsaved typing (an apply in the chat or a panel beside it, an
  // Undo, a restore). Then the text and its old base stay, so a Save is refused over the newer rules, and Reload, after
  // asking, shows them.
  const showRules = (t) => {
    setImportEdit(null);
    saved = t.local || ''; base = t.base; ta.value = saved; sync();
    const el = $('#lstale');
    if (el) { el.hidden = true; el.innerHTML = ''; }
  };
  const staleNote = () => {
    const el = $('#lstale');
    if (!el) return;
    el.hidden = false;
    el.innerHTML = 'The rules changed while you were editing: Reload to see them. <button class="lnk" type="button">Reload</button>';
    $('button', el).onclick = async () => {
      if (!(await confirmDlg({ title: 'Discard your edits?', text: 'Reload replaces the text you haven’t saved with the rules as they are now.', action: 'Reload', danger: true }))) return;
      try { showRules(await api(`/api/learnings/${repoPath(repo)}`)); } catch (e) { toast(e.message, true); }
    };
  };
  const reloadRules = async () => {
    const t = await api(`/api/learnings/${repoPath(repo)}`);
    if (ta.value !== saved) staleNote(); else showRules(t);
    sources(t.sources);
    const sub = $('.l-list [aria-current] .sub'), n = ruleCount(t.local || '');
    if (sub) sub.innerHTML = n ? `${num(n)} ${n === 1 ? 'rule' : 'rules'} · updated just now` : 'No rules';
    versions();
    dreamPanel(repo, my, reloadRules); // its Undo names the newest version, which a keep in the chat just changed
  };
  // History: every change to the rules, newest first, a page at a time (ruleHistory).
  const versions = () => ruleHistory($('#lvers'), { url: `/api/learnings/${repoPath(repo)}`, repo, admin: ME_ADMIN, my,
    done: async () => { await refreshing($('#lrules'), reloadRules()); dreamPanel(repo, my, reloadRules); chat.load({ fresh: true }); } });
  // Import from file: .md, .markdown or .txt, picked or dropped on the rules, with the composer's limits.
  const imp = $('#limp'), picker = $('#limp-file');
  let impFiles = [], impInstr = '', impLast = null, impBusy = false, impNote = '', impOffer = false; // impOffer: show Append as is
  const resetImp = () => { impFiles = []; impInstr = ''; impNote = ''; impOffer = false; paintImp(); };
  const paintImp = () => {
    if (!imp) return;
    imp.hidden = !impFiles.length;
    imp.innerHTML = !impFiles.length ? '' : `<b>Import rules from ${impFiles.length === 1 ? 'a file' : `${impFiles.length} files`}</b>
      <ul class="limp-files">${impFiles.map((f, i) => `<li><span class="mono">${esc(f.name)}</span> <span class="muted">${fmtSize(f.size)}</span><button class="ib sm" type="button" data-x="${i}" aria-label="Remove ${esc(f.name)}">${ICON.x}</button></li>`).join('')}</ul>
      <input type="text" class="limp-i" maxlength="500" placeholder="Optional instruction, e.g. “Only take the security section”" aria-label="Instruction for the import" value="${esc(impInstr)}">
      <div class="row"><button class="btn primary sm" type="button" data-go>Import</button>${impOffer ? '<button class="btn sm" type="button" data-asis>Append as is</button>' : ''}<button class="btn quiet sm" type="button" data-cancel>Cancel</button></div>
      <p class="help">${impNote ? esc(impNote) : 'prism reads the files and proposes your rules with them folded in, in the chat (it opens beside the rules). Nothing changes until you apply it.'}</p>`;
    $('.limp-i', imp)?.addEventListener('input', (e) => { impInstr = e.target.value; });
    $$('[data-x]', imp).forEach((b) => (b.onclick = () => { impFiles.splice(+b.dataset.x, 1); paintImp(); }));
    const cancel = $('[data-cancel]', imp), go = $('[data-go]', imp), ai = $('[data-asis]', imp);
    if (cancel) cancel.onclick = resetImp;
    if (go) go.onclick = () => sendImp(false);
    if (ai) ai.onclick = () => sendImp(true);
  };
  const addImp = async (files) => {
    for (const f of files) {
      if (!/\.(md|markdown|txt)$/i.test(f.name)) { toast(`${f.name}: import .md, .markdown or .txt files`, true); continue; }
      if (impFiles.length >= ATT_MAX) { toast(`Import at most ${ATT_MAX} files at once`, true); break; }
      if (f.size > ATT_BYTES) { toast(`${f.name} is over 4 MB`, true); continue; }
      if (impFiles.reduce((n, a) => n + a.size, 0) + f.size > ATT_TOTAL) { toast('Files are limited to 6 MB in all', true); break; }
      impFiles.push({ name: f.name, size: f.size, data: b64bytes(new Uint8Array(await f.arrayBuffer())) });
    }
    paintImp();
    $('.limp-i', imp)?.focus();
  };
  const sendImp = async (asIs, from = null) => {
    const files = from?.files || impFiles, instruction = from ? from.instruction : impInstr.trim();
    if (!files.length || impBusy) return;
    impBusy = true;
    const by = imp && $(asIs ? '[data-asis]' : '[data-go]', imp);
    const end = by ? busyFor(by, asIs ? 'Appending…' : 'Sending the files…', { lock: $$('button, input', imp), elapsed: true }) : progress();
    try {
      const d2 = await api(`/api/learnings/${repoPath(repo)}/import`, { method: 'POST', body: { attachments: files.map(({ name, data }) => ({ name, data })), instruction, as_is: asIs } });
      impLast = { files, instruction };
      if (!from) resetImp();
      chat.take(d2);
      dockSet(true, false); // the answer comes in the chat: open it beside the rules
    } catch (x) {
      toast(x.message, true);
      if (!from && x.status === 429) { impNote = x.message; impOffer = true; paintImp(); }
    } finally { impBusy = false; end(); }
  };
  if (imp) {
    $('#limp-open').onclick = () => picker.click();
    picker.onchange = () => { addImp([...picker.files]); picker.value = ''; };
    const zone = $('#lrules'), hasFiles = (e) => [...(e.dataTransfer?.types || [])].includes('Files');
    zone.ondragover = (e) => { if (hasFiles(e)) { e.preventDefault(); zone.classList.add('drop'); } };
    zone.ondragleave = (e) => { if (!zone.contains(e.relatedTarget)) zone.classList.remove('drop'); };
    zone.ondrop = (e) => { if (!hasFiles(e)) return; e.preventDefault(); zone.classList.remove('drop'); addImp([...e.dataTransfer.files]); };
  }
  const hooks = {
    // "Edit before applying": the proposed document goes into the editor; Save applies it.
    editDoc: (id, x) => { setImportEdit({ id, label: x.label, doc: x.doc }); ta.value = x.doc; sync(); ta.focus(); ta.scrollIntoView({ behavior: 'smooth', block: 'center' }); },
    // the fallback when the model couldn't do the import: the same files, appended as they are (still a proposal)
    appendAsIs: () => {
      if (impLast) return sendImp(true, impLast);
      toast('Choose the files again, then use Append as is', true);
      impOffer = true; picker?.click();
    },
  };
  // the learnings chat, in the dock (import proposals come there too)
  const chat = chatDock(learnChatSpec(repo, ME_ADMIN, reloadRules, hooks));
  versions();
  dreamPanel(repo, my, reloadRules);
  asksPanel(repo, my, reloadRules);
}

// The history of a learnings document (a repository's rules, or the team's with o.team): every change, newest first,
// with when, who, where it came from, its pull requests and its added and removed lines. An admin restores any
// version (a new version: nothing is deleted) or undoes the newest change. Pages come with "Show older".
async function ruleHistory(box, o) {
  if (!box) return;
  let vs, next;
  try { ({ versions: vs, next_cursor: next } = await api(`${o.url}/versions`, { quiet: true })); } catch { return; }
  if (o.my !== NAV || !box.isConnected) return;
  const prs = (v) => (v.prs || []).map((n) => (o.repo ? ` <a href="https://github.com/${esc(o.repo)}/pull/${n}" target="_blank" rel="noopener noreferrer">#${n}</a>` : ` #${n}`)).join('');
  const item = (v, i) => `<li class="lv" data-v="${v.id}"><div><b>${esc(v.note || v.source_label)}</b>${v.auto ? ' <span class="pill">Applied automatically</span>' : ''}${v.undone ? ' <span class="pill">Undone</span>' : ''}</div>
    <p class="sub">${esc(v.source_label)} · ${esc(v.by)} · ${agoHTML(v.at)}${prs(v)}</p>
    <details data-diff><summary>Changes</summary>${v.whole ? (v.before === v.after ? '<p class="muted">No change.</p>' : '') : '<p class="muted">Saved before prism kept whole versions: only the rules before it are known.</p>'}</details>
    ${o.admin ? `<div class="row">${i === 0 && !v.undone && v.source !== 'restore' ? '<button class="btn quiet sm" type="button" data-undo>Undo</button>' : ''}${v.whole && i > 0 ? '<button class="btn quiet sm" type="button" data-restore>Restore this version</button>' : ''}</div>` : ''}</li>`;
  const moreBtn = () => (next ? '<li class="older-row"><button class="btn quiet sm" type="button" data-vmore>Show older changes</button></li>' : '');
  const title = () => `History · ${num(vs.length)}${next ? '+' : ''} ${vs.length === 1 && !next ? 'change' : 'changes'}`;
  box.innerHTML = vs.length ? `<details class="lvers"><summary>${title()}</summary><ul>${vs.map(item).join('')}${moreBtn()}</ul></details>` : '';
  // a version's line diff is worked out when its Changes is first opened: a closed History costs no diffs. The box is
  // drawn again on every reload: one listener per box, reading the list it shows now (box._vs)
  box._vs = vs;
  if (!box._diffs) {
    box._diffs = true;
    box.addEventListener('toggle', (e) => {
      const d = e.target;
      if (!d.matches?.('details[data-diff]') || !d.open || d.dataset.done) return;
      d.dataset.done = '1';
      const v = (box._vs || []).find((x) => String(x.id) === d.closest('li')?.dataset.v);
      if (v?.whole && v.before !== v.after) d.insertAdjacentHTML('beforeend', diffHTML(v.before, v.after));
    }, true);
  }
  const wire = () => {
    const b = $('[data-vmore]', box);
    if (b) b.onclick = async () => {
      let d;
      try { d = await busy(b, 'Loading older…', api(`${o.url}/versions?before=${enc(next)}`)); } catch (x) { toast(x.message, true); return; }
      const at = vs.length;
      vs = vs.concat(d.versions); next = d.next_cursor; box._vs = vs;
      b.closest('li').outerHTML = d.versions.map((v, i) => item(v, at + i)).join('') + moreBtn();
      $('summary', box).innerHTML = title();
      wire();
      ($('[data-vmore]', box) || $('summary', box))?.focus();
    };
    $$('[data-undo], [data-restore]', box).forEach((u) => (u.onclick = async () => {
      const v = vs.find((x) => String(x.id) === u.closest('li').dataset.v), undo = u.hasAttribute('data-undo');
      const ok = await confirmDlg(undo
        ? { title: `Undo “${v.note || v.source_label}”?`, text: `${o.team ? 'The team’s learnings go' : 'The rules go'} back to how they were before it. It is saved as a new change, so you can restore it again.`, action: 'Undo' }
        : { title: 'Restore this version?', text: `${o.team ? 'The team’s learnings become' : 'The rules become'} what they were after this change. Changes made since are replaced, and kept in the history.`, action: 'Restore' });
      if (!ok) return;
      try {
        await busy(u, 'Restoring…', api(`${o.url}/restore`, { method: 'POST', body: undo ? { version: v.id } : { id: v.id, to: 'after' } }));
        toast('Restored');
        await o.done?.();
      } catch (x) { toast(x.message, true); }
    }));
  };
  wire();
}
// The team's "Apply learnings automatically" switches, on the Learnings page.
async function teamAuto(box, admin) {
  if (!box) return;
  let a;
  try { a = await api('/api/learnings/team/auto', { quiet: true }); } catch { return; }
  if (!box.isConnected) return;
  const ro = admin ? '' : ' disabled';
  box.innerHTML = `<label class="chk"><input type="checkbox" data-ta="on"${a.on ? ' checked' : ''}${ro}><span>Apply learnings automatically</span></label>
    <p class="hint">Suggestions that change the team’s learnings (“Share learnings across repos”) are applied when they are made, and shown in the learnings chat with Undo.</p>
    <label class="chk"><input type="checkbox" data-ta="all"${a.all ? ' checked' : ''}${ro}><span>Also apply security, data and changes to people’s own rules</span></label>
    <p class="hint">Needs the switch above. Off: those still wait for an admin.</p>`;
  if (admin) $$('[data-ta]', box).forEach((c) => (c.onchange = async () => {
    const body = { on: $('[data-ta="on"]', box).checked, all: $('[data-ta="all"]', box).checked };
    try { await api('/api/learnings/team/auto', { method: 'PUT', body }); toast('Saved'); } catch (x) { toast(x.message, true); c.checked = !c.checked; }
  }));
}

// The learnings chat, in the chat dock beside the Learnings page: tell prism what it missed, ask about a rule, have it
// tidy them. Its answer shows what it read and thought; proposed rule changes wait for an admin, who can untick or
// reword each before applying them. An import from file is answered here too, as a proposal with its line diff.
const LC_STARTERS = [{ label: 'Report something prism missed', fill: 'In #' }, { label: 'Find rules that overlap or contradict' }, { label: 'Explain these rules in plain words' }];
const LC_OP = { add: 'Add', edit: 'Edit', remove: 'Remove', repoint: 'Repoint link', unlink: 'Remove link', role: 'Repository summary', catalog: 'Security helper',
  'explain-contract': 'Link contract', 'explain-stale': 'Stop reading link', 'explain-link': 'New link', 'explain-rule': 'Cross-repo rule', share_move: 'Move to team learnings', share_conflict: 'Conflicting learnings' };
// An import's proposal (learnimport.go): what happened to each part of the files, then the rules as a line diff.
const IMP_KIND = [['conflict', 'Conflicts with a current rule: you decide'], ['removed', 'Removed'], ['added', 'Added'], ['merged', 'Merged into a current rule'], ['appended', 'Appended as is'], ['duplicate', 'Skipped: already a rule'], ['not_rule', 'Skipped: not a review rule'], ['refused', 'Not done']];
function lineDiff(a, b) {
  const AA = a ? a.replace(/\n$/, '').split('\n') : [], BB = b ? b.replace(/\n$/, '').split('\n') : [];
  // the lines both share at the start and the end are left out of the table: a small edit to a long document costs
  // about the size of the edit
  let pre = 0, suf = 0;
  while (pre < AA.length && pre < BB.length && AA[pre] === BB[pre]) pre++;
  while (suf < AA.length - pre && suf < BB.length - pre && AA[AA.length - 1 - suf] === BB[BB.length - 1 - suf]) suf++;
  const A = AA.slice(pre, AA.length - suf), B = BB.slice(pre, BB.length - suf), n = A.length, m = B.length, W = m + 1;
  if (n * m > 4e6) return null;
  const L = new Uint32Array((n + 1) * W);
  for (let i = n - 1; i >= 0; i--) for (let j = m - 1; j >= 0; j--) L[i * W + j] = A[i] === B[j] ? L[(i + 1) * W + j + 1] + 1 : Math.max(L[(i + 1) * W + j], L[i * W + j + 1]);
  const out = AA.slice(0, pre).map((t) => [' ', t]);
  let i = 0, j = 0;
  while (i < n && j < m) {
    if (A[i] === B[j]) { out.push([' ', A[i++]]); j++; } else if (L[(i + 1) * W + j] >= L[i * W + j + 1]) out.push(['-', A[i++]]); else out.push(['+', B[j++]]);
  }
  while (i < n) out.push(['-', A[i++]]);
  while (j < m) out.push(['+', B[j++]]);
  for (const t of AA.slice(AA.length - suf)) out.push([' ', t]);
  return out;
}
function diffHTML(a, b) {
  const d = lineDiff(a, b);
  if (!d) return `<pre class="adm-pre">${esc(b)}</pre>`;
  const row = ([k, t]) => `<div class="ld${k === '+' ? ' add' : k === '-' ? ' del' : ''}"><span aria-hidden="true">${k}</span>${k === '+' ? '<span class="sr">Added: </span>' : k === '-' ? '<span class="sr">Removed: </span>' : ''}${esc(t) || ' '}</div>`;
  const rows = [];
  for (let k = 0; k < d.length;) {
    if (d[k][0] !== ' ') { rows.push(row(d[k++])); continue; }
    let e = k;
    while (e < d.length && d[e][0] === ' ') e++;
    const run = d.slice(k, e), head = k ? 2 : 0, tail = e < d.length ? 2 : 0;
    if (run.length > head + tail + 2) rows.push(...run.slice(0, head).map(row), `<div class="ld skip">… ${(run.length - head - tail).toLocaleString()} unchanged lines …</div>`, ...run.slice(run.length - tail).map(row));
    else rows.push(...run.map(row));
    k = e;
  }
  return `<div class="ldiff" role="region" aria-label="Changes to the rules">${rows.join('')}</div>`;
}
function lcImport(m, p, admin, st) {
  const im = p.import, notes = im.notes || [], k = String(m.id), pending = p.status === 'pending';
  const base = { k, label: `Import: ${im.label}`, op: 'Import', opCls: 'import', target: esc(im.label) };
  if (!pending) return chatCard({ ...base, done: true, status: chatDone({ ...p, status: p.status === 'applied' ? 'applied' : 'dismissed' }, `${im.edited ? ' · edited before applying' : ''}${im.undone ? ` · undone ${agoHTML(im.undone)}` : ''}`) });
  const note = (x) => `<li>${x.text ? `<span>${esc(x.text)}</span>` : ''}${x.rule ? `<p class="lc-old">${x.kind === 'conflict' ? 'Current rule: ' : ''}${esc(x.rule)}</p>` : ''}<span class="sub">${esc([x.file, x.section].filter(Boolean).join(' › '))}${x.why ? ` · ${esc(x.why)}` : ''}</span></li>`;
  const groups = IMP_KIND.map(([kk, label]) => [kk, label, notes.filter((x) => x.kind === kk)]).filter((g) => g[2].length);
  const same = im.doc === im.before;
  return chatCard({
    ...base, cls: 'imp', waiting: `Waiting for ${admin ? 'you' : 'an admin'}`,
    body: `${(im.clipped || []).map((c) => `<p class="help warn">${esc(c)}</p>`).join('')}${im.warning ? `<p class="help warn">${esc(im.warning)}</p>` : ''}
    ${groups.map(([kk, label, xs]) => `<details class="imp-g ${kk}"${kk === 'conflict' || kk === 'removed' || kk === 'added' || kk === 'merged' ? ' open' : ''}><summary>${esc(label)} · ${num(xs.length)}</summary><ul>${xs.map(note).join('')}</ul></details>`).join('')}
    ${same ? '<p class="help">The rules would not change.</p>' : `<details class="imp-g" open><summary>Your rules after this import</summary>${diffHTML(im.before, im.doc)}</details>`}`,
    note: admin ? '' : 'An admin reviews and applies this.', err: st.errs.get(k),
    actions: admin ? [...(same ? [] : [['apply', 'Apply', 'primary'], ['edit', 'Edit before applying', '']]), ['discard', 'Dismiss']] : [],
    aside: 'Nothing changes until you apply.',
  });
}
// Security helpers an admin kept from "Learn security helpers" (dream_security.go): reviews use only these; an admin
// takes one back and reviews stop using it at once. Every one is listed: a long list stays collapsed.
const FACT_KIND = { sanitizer: 'Cleans data', sink: 'Risky call', data_class: 'Sensitive data', allow: 'Allowed', not_sensitive: 'Not sensitive' };
async function secFacts(repo, my) {
  const box = $('#lsec');
  let c;
  try { c = await api(`/api/dream/${repoPath(repo)}/catalog`, { quiet: true }); } catch { return; }
  const me = await ME_P, ME_ADMIN = me.error ? true : !!me.admin; // as viewLearnings decides it (its own is out of reach here)
  if (my !== NAV || !box?.isConnected) return;
  const kept = (c.confirmed || []).filter((f) => f.status !== 'removed');
  box.hidden = !kept.length;
  if (!kept.length) return;
  const where = (f) => (f.evidence?.[0] ? ` <span class="mono muted">${esc(f.evidence[0].path)}:${f.evidence[0].line}</span>` : '');
  box.innerHTML = `<details${kept.length <= 10 ? ' open' : ''}><summary>Security helpers prism learned · ${num(kept.length)}</summary>
    <p class="help">Kept by an admin from “Learn security helpers”. Reviews use them when they follow data to risky calls.</p>
    <ul class="lvers">${kept.map((f) => `<li><span class="pill">${esc(FACT_KIND[f.kind] || cap(f.kind))}</span> <span class="mono">${esc(f.name)}</span>${f.object ? ` → <span class="mono">${esc(f.object)}</span>` : ''}${where(f)}${f.attrs?.note ? ` <span class="muted">· ${esc(f.attrs.note)}</span>` : ''}${ME_ADMIN ? ` <button class="btn quiet sm" type="button" data-fact="${esc(f.id)}">Take back</button>` : ''}</li>`).join('')}</ul></details>`;
  $$('[data-fact]', box).forEach((b) => (b.onclick = async () => {
    if (!(await confirmDlg({ title: 'Take this back?', text: 'Reviews stop using it at once. prism won’t suggest it again.', action: 'Take back' }))) return;
    try { await busy(b, 'Taking back…', api(`/api/dream/${repoPath(repo)}/catalog/${enc(b.dataset.fact)}/remove`, { method: 'POST' })); toast('Taken back'); secFacts(repo, my); }
    catch (x) { toast(x.message, true); }
  }));
}

// Nightly dreaming's message (dream_passes.go): every item is kept (as written, or reworded) or discarded on its own.
// Open items come a page at a time ("Show more"); decided ones fold away below them.
const DREAM_NAMES = { links: 'Check repo links', summaries: 'Refresh repo summaries', retire: 'Retire outdated learnings', tidy: 'Clean up learnings', explain: 'Explain repo links', habits: 'Learn new team habits', security: 'Learn security helpers', share: 'Share learnings across repos' };
const DREAM_ITEMS = 20;
function lcDreamItems(m, p, admin, st) {
  const k = String(m.id), all = (p.changes || []).map((c, i) => [c, i]);
  const open = all.filter(([c]) => !c.status || c.status === 'pending'), done = all.filter(([c]) => c.status && c.status !== 'pending');
  const shown = st.drafts.get(`${k}:page`) || DREAM_ITEMS, rw = (i) => st.drafts.has(`${k}:${i}`);
  const item = ([c, i]) => `<div class="lc-ch ${esc(c.op)}"><div>
      <span class="cc-op ${esc(c.op)}">${esc(LC_OP[c.op] || cap(c.op))}</span>${c.pass ? ` <span class="pill">${esc(DREAM_NAMES[c.pass] || c.pass)}</span>` : ''}
      ${c.old ? `<p class="lc-old">${esc(c.old)}</p>` : ''}
      ${c.op === 'remove' ? '' : rw(i) ? `<textarea rows="2" data-t="${i}" aria-label="Reworded">${esc(st.drafts.get(`${k}:${i}`))}</textarea>` : `<p>${esc(c.text)}</p>`}
      ${c.why ? `<p class="help">${inline(esc(c.why), false)}</p>` : ''}${(c.proof || []).length ? `<p>${dreamProof(c.proof)}</p>` : ''}
      ${admin ? `<div class="cc-a"><button class="btn primary sm" type="button" data-keep="${i}">${rw(i) ? 'Keep reworded' : 'Keep'}</button>${c.op === 'remove' || rw(i) ? '' : `<button class="btn quiet sm" type="button" data-rw="${i}">Reword</button>`}<button class="btn quiet sm" type="button" data-drop="${i}">Discard</button></div>` : ''}</div></div>`;
  const decided = ([c]) => `<li><span class="cc-op ${esc(c.op)}">${esc(LC_OP[c.op] || cap(c.op))}</span> ${esc(c.op === 'remove' ? c.old : c.text)} <span class="muted">· ${c.status === 'kept' ? 'kept' : c.status === 'undone' ? 'kept, then undone' : 'discarded'}${c.by ? ` by ${esc(c.by)}` : ''}${c.at ? ` · ${agoHTML(c.at)}` : ''}</span></li>`;
  return chatCard({
    k, label: 'Nightly dreaming', op: 'Dreaming', opCls: 'edit', target: plural(all.length, 'item'), done: !open.length,
    waiting: open.length ? `${open.length} waiting for ${admin ? 'you' : 'an admin'}` : '',
    status: (open.length ? '' : chatDone(p, '', m.auto ? 'Applied automatically' : p.status === 'applied' ? `Kept ${plural((p.kept || []).length, 'item')}` : 'Discarded')) + lcAuto(m, admin),
    body: `${open.slice(0, shown).map(item).join('')}${open.length > shown ? `<button class="btn quiet sm" type="button" data-dpage>Show more (${num(open.length - shown)} left)</button>` : ''}
      ${done.length ? `<details class="lc-kept"><summary>Decided · ${num(done.length)}</summary><ul>${done.map(decided).join('')}</ul></details>` : ''}`,
    note: admin ? '' : 'An admin keeps or discards each one.', err: st.errs.get(k),
    actions: admin && open.length ? [['discard', `Discard the ${open.length === 1 ? 'open one' : `${open.length} open`}`]] : [], aside: 'Nothing changes until you keep it.',
  });
}
// the pull requests a proposal's rules will name ("from #12"), each to what it taught
const lcFrom = (p) => { const rs = prRefsOf(p.from); return rs.length ? `<p class="help">From ${prRefsHTML(rs, rs[0].repo)}</p>` : ''; };
// lcAuto is a proposal applied automatically ("Apply learnings automatically"): Undo puts the rules back as they were
// before it; one that couldn't be applied says why and waits like any other.
function lcAuto(m, admin) {
  const a = m.auto;
  if (!a) return '';
  if (a.failed && m.proposal?.status === 'pending') return `<p class="help warn">Couldn’t apply this automatically (${esc(a.failed)}): it waits for ${admin ? 'you' : 'an admin'}.</p>`;
  if (a.undone) return `<p class="cc-st muted">Undone${a.undone_by ? ` by ${esc(a.undone_by)}` : ''} · ${agoHTML(a.undone)}</p>`;
  return admin ? `<div class="cc-a"><button class="btn quiet sm" type="button" data-undo-auto>Undo</button><span class="muted">Puts the rules back as they were before this change.</span></div>` : '';
}
function lcProposal(m, admin, st) {
  const p = m.proposal;
  if (!p) return '';
  if (p.import) return lcImport(m, p, admin, st);
  if (p.per_item) return lcDreamItems(m, p, admin, st);
  if (m.auto && p.status === 'applied') {
    const kept = p.kept || [];
    return chatCard({
      k: String(m.id), label: 'Applied automatically', op: 'Rules', opCls: 'edit', target: plural(kept.length, 'change'), done: true,
      status: chatDone(p, '', `Applied automatically${p.eval_case ? ' with a regression case' : ''}`) + lcAuto(m, admin),
      body: `<ul class="lc-kept">${kept.map((c) => `<li><span class="cc-op ${esc(c.op)}">${LC_OP[c.op]}</span> ${esc(c.op === 'remove' ? c.old : c.text)}</li>`).join('')}</ul>`,
    });
  }
  const g = p.regression, where = g ? `${g.path}:${g.start_line && g.start_line < g.end_line ? `${g.start_line}-` : ''}${g.end_line}` : '';
  const k = String(m.id), n = (p.changes || []).length + (g ? 1 : 0);
  if (p.status !== 'pending') {
    const kept = p.kept || [];
    return chatCard({
      k, label: 'Proposed rule changes', op: 'Rules', opCls: 'edit', target: plural(n, 'proposed change'), done: true,
      status: chatDone(p, '', p.status === 'applied' ? `Applied${kept.length ? ` ${plural(kept.length, 'change')}` : ''}${p.eval_case ? ' and a regression case' : ''}` : 'Discarded'),
      body: lcFrom(p) + (kept.length ? `<ul class="lc-kept">${kept.map((c) => `<li><span class="cc-op ${esc(c.op)}">${LC_OP[c.op]}</span> ${esc(c.op === 'remove' ? c.old : c.text)}</li>`).join('')}</ul>` : ''),
    });
  }
  const ro = admin ? '' : ' disabled';
  return chatCard({
    k, label: 'Proposed rule changes', op: 'Rules', opCls: 'edit', target: plural(n, 'proposed change'), waiting: `Waiting for ${admin ? 'you' : 'an admin'}`,
    body: `${lcFrom(p)}${(p.changes || []).map((c, i) => `<div class="lc-ch ${esc(c.op)}"><label class="chk"><input type="checkbox" data-i="${i}" checked${ro}><span class="sr">Keep this change</span></label><div>
      <span class="cc-op ${esc(c.op)}">${LC_OP[c.op]}</span>${c.old ? `<p class="lc-old">${esc(c.old)}</p>` : ''}
      ${c.op === 'remove' ? '' : `<textarea rows="2" data-t="${i}" aria-label="Rule"${admin ? '' : ' readonly'}>${esc(st.drafts.get(`${k}:${i}`) ?? c.text)}</textarea>`}
      ${c.why ? `<p class="help">${inline(esc(c.why), false)}</p>` : ''}</div></div>`).join('')}
    ${g ? `<label class="chk lc-eval"><input type="checkbox" data-eval checked${ro}><span>Add a regression case: replaying prism’s review of #${g.pr} must find something at <span class="mono">${esc(where)}</span></span></label>` : ''}`,
    note: (admin ? '' : 'An admin reviews and applies these.') + lcAuto(m, admin), err: st.errs.get(k),
    actions: admin ? [['apply', 'Apply', 'primary'], ['discard', 'Discard']] : [], aside: 'Nothing changes until you apply.',
  });
}
function lcMsg(m, admin, st) {
  if (m.role === 'user') return chatMsg(m);
  const from = m.source === 'dream' ? ' · <span class="pill">Nightly dreaming</span>' : m.source === 'merged' ? ` · <span class="pill">From merged #${m.pr}</span>` : m.source === 'reply' ? ` · <span class="pill">From a reply on #${m.pr}</span>` : m.source === 'repochat' ? ' · <span class="pill">From the repository chat</span>' : m.source === 'ask' ? ` · <span class="pill">Asked on #${m.pr}</span>` : m.source === 'import' ? ` · <span class="pill">${esc(`Imported from ${(m.files || []).join(', ')}`)}</span>` : '';
  const asIs = m.error && m.source === 'import' && admin ? '<div class="cc-a"><button class="btn sm" type="button" data-asis>Append as is</button><span class="muted">Adds the files’ text under “Imported from” headings, as a proposal you confirm.</span></div>' : '';
  const prop = lcProposal(m, admin, st);
  return prismMsg(m, asIs + (prop ? `<div class="cc-ps">${prop}</div>` : ''), from);
}
// keptChange is one kept change of a proposal for the confirm route: its index, and its text only when the admin
// edited it (compared as the server cleans it, whitespace folded). The server has the proposal's text; sending it
// back made big requests that a firewall in front of prism could refuse (a WAF's body-size or code-in-body rules).
const foldWS = (t) => String(t ?? '').trim().split(/\s+/).filter(Boolean).join(' ');
function keptChange(el, p, i) {
  const t = $(`[data-t="${i}"]`, el);
  return t && foldWS(t.value) !== foldWS(p.changes[i]?.text) ? { i, text: t.value } : { i };
}
// learnChatSpec is the repository's learnings chat for the dock. reloadRules reads the rules again after an apply;
// hooks.editDoc puts an import's document in the editor, hooks.appendAsIs imports the same files as they are.
function learnChatSpec(repo, admin, reloadRules, hooks = {}) {
  return {
    key: `learn:${repo.toLowerCase()}`, thread: `repo:${repo.toLowerCase()}`, title: `Learnings chat · ${repo}`, reads: 'reads the rules, and the code and pull requests you name', url: `/api/learnings/${repoPath(repo)}/chat`,
    intro: `Tell prism what a review missed and in which pull request, paste a reviewer’s comment, ask why a rule exists or ask it to tidy the rules. It reads the code, shows what it’s thinking and proposes changes. Nothing changes until ${admin ? 'you apply them' : 'an admin applies them'}, unless “Apply learnings automatically” is on for this repository. When a pull request merges, prism also posts here the points from resolved review threads that its review missed.`,
    canSend: true, attach: true, placeholder: 'What did prism miss? e.g. “In #42, deleting a missing user still said ok”', starters: LC_STARTERS,
    empty: 'No conversation yet. Start with one of these, or write your own.',
    sig: (m) => `${m.id}:${m.proposal?.status || ''}${m.proposal?.import?.undone ? ':u' : ''}${m.auto?.undone ? ':x' : ''}${m.proposal?.per_item ? `:${(m.proposal.changes || []).map((c) => c.status || '').join('')}` : ''}`,
    msg: (m, ctx) => lcMsg(m, admin, ctx.st),
    wire: (log, ctx) => {
      $$('[data-asis]', log).forEach((b) => (b.onclick = () => hooks.appendAsIs?.()));
      $$('.cc', log).forEach((el) => {
        const k = el.dataset.k, p = ctx.propOf(k), btn = $('[data-a="apply"]', el), isImp = !!p?.import;
        const undo = $('[data-undo-auto]', el);
        if (undo) undo.onclick = async () => {
          if (!(await confirmDlg({ title: 'Undo this change?', text: 'Only this change is taken back: the rules it added go and the rules it removed come back. Changes made since stay.', action: 'Undo' }))) return;
          try { await busy(undo, 'Undoing…', api(`/api/learnings/${repoPath(repo)}/chat/${enc(k)}/undo`, { method: 'POST' })); toast('Undone'); await reloadRules(); }
          catch (x) { toast(x.message, true); return; }
          ctx.reload({ id: k, focus: k });
        };
        if (p?.status !== 'pending') return;
        if (p.per_item) { // nightly dreaming: one item at a time
          const decide = async (b, body, label, kept) => {
            ctx.st.errs.delete(k);
            const end = busyFor(b, label, { lock: $$('button', el) });
            try {
              await api(`/api/learnings/${repoPath(repo)}/chat/${enc(k)}`, { method: 'POST', body }).finally(end);
              toast(kept ? 'Kept: the next review follows it' : 'Discarded');
              if (kept) await reloadRules();
            } catch (x) { ctx.st.errs.set(k, x.message); ctx.render({ focus: k }); return; }
            ctx.reload({ id: k, focus: k });
          };
          $$('[data-keep]', el).forEach((b) => (b.onclick = () => { const i = +b.dataset.keep; decide(b, { action: 'apply', changes: [keptChange(el, p, i)] }, 'Keeping…', true); }));
          $$('[data-drop]', el).forEach((b) => (b.onclick = () => decide(b, { action: 'apply', changes: [{ i: +b.dataset.drop, discard: true }] }, 'Discarding…', false)));
          $$('[data-rw]', el).forEach((b) => (b.onclick = () => { const i = +b.dataset.rw; ctx.st.drafts.set(`${k}:${i}`, p.changes[i].text || ''); ctx.render({ focus: k }); }));
          $$('textarea', el).forEach((t) => (t.oninput = () => ctx.st.drafts.set(`${k}:${t.dataset.t}`, t.value)));
          const more = $('[data-dpage]', el);
          if (more) more.onclick = () => { ctx.st.drafts.set(`${k}:page`, (ctx.st.drafts.get(`${k}:page`) || DREAM_ITEMS) + DREAM_ITEMS); ctx.render({ focus: k }); };
          const all = $('[data-a="discard"]', el);
          if (all) all.onclick = () => decide(all, { action: 'discard' }, 'Discarding…', false);
          return;
        }
        const count = () => { if (isImp) return; const n = $$('[data-i]', el).filter((c) => c.checked).length + ($('[data-eval]', el)?.checked ? 1 : 0); if (btn) { btn.disabled = !n; btn.textContent = n ? `Apply ${plural(n, 'change')}` : 'Apply'; } };
        $$('input[type=checkbox]', el).forEach((c) => (c.onchange = count));
        $$('textarea', el).forEach((t) => { const fit = () => { t.style.height = 'auto'; t.style.height = `${t.scrollHeight + 2}px`; }; fit(); t.oninput = () => { fit(); ctx.st.drafts.set(`${k}:${t.dataset.t}`, t.value); }; });
        count();
        $$('[data-a]', el).forEach((b) => (b.onclick = async () => {
          const action = b.dataset.a, body = { action };
          if (action === 'edit') { hooks.editDoc?.(k, p.import); return; }
          if (action === 'apply' && !isImp) {
            body.changes = $$('[data-i]', el).filter((c) => c.checked).map((c) => keptChange(el, p, +c.dataset.i));
            body.eval = !!$('[data-eval]', el)?.checked;
          }
          ctx.st.errs.delete(k);
          const end = busyFor(b, action === 'apply' ? 'Applying…' : isImp ? 'Dismissing…' : 'Discarding…', { lock: $$('button', el) });
          try {
            await api(`/api/learnings/${repoPath(repo)}/chat/${enc(k)}`, { method: 'POST', body }).finally(end);
            toast(action === 'apply' ? 'Applied: the next review follows the new rules' : isImp ? 'Dismissed' : 'Discarded');
            if (action === 'apply') await reloadRules();
          } catch (x) { ctx.st.errs.set(k, x.message); ctx.render({ focus: k }); return; }
          ctx.reload({ id: k, focus: k });
        }));
      });
    },
    post: (q, attachments) => api(`/api/learnings/${repoPath(repo)}/chat`, { method: 'POST', body: { message: q, attachments } }),
  };
}

// Dreaming's report, shared by Settings → Dreaming and the Learnings page: one switch's section (what it did, with
// the proof Go checked, what Go refused, what it cost). Long lists show a page and "Show all": nothing is cut.
const DREAM_TRIG = { nightly: 'at night', merge: 'on merge', admin: 'run now' }, DREAM_PAGE = 10;
const dreamProof = (ps) => (ps || []).map((x) => `<span class="pill mono dproof">${esc(x)}</span>`).join(' ');
const dreamCounts = (c) => Object.entries(c || {}).map(([k, n]) => `<span class="pill">${esc(k)} ${num(n)}</span>`).join(' ');
function dreamSecHTML(s) {
  if (!s) return '<p class="muted">Not run yet.</p>';
  const items = s.items || [], refused = s.refused || [];
  return `<p class="dsec-h muted">${agoHTML(s.at)} · ${esc(DREAM_TRIG[s.trigger] || s.trigger)}${s.dry ? ' · preview, nothing changed' : ''}${s.by && s.trigger !== 'nightly' ? ` · ${esc(s.by)}` : ''} · ≈ $${(s.cost_usd || 0).toFixed(2)}${s.undone ? ` · undone ${agoHTML(s.undone)}` : ''}</p>
    ${s.summary ? `<p>${esc(s.summary)}</p>` : ''}${s.error ? `<p class="err">${esc(s.error)}</p>` : ''}${s.carried ? `<p class="hint">Stopped early: ${esc(s.carried)}.</p>` : ''}
    ${Object.keys(s.counts || {}).length ? `<p class="dcounts">${dreamCounts(s.counts)}</p>` : ''}
    ${items.length ? `<ul class="dops">${items.map((x, i) => `<li${i >= DREAM_PAGE ? ' hidden' : ''}><span class="pill">${esc(x.kind)}</span> ${esc(x.text)} ${dreamProof(x.proof)}</li>`).join('')}</ul>${items.length > DREAM_PAGE ? `<button class="btn quiet sm" type="button" data-dmore>Show all ${num(items.length)}</button>` : ''}` : ''}
    ${refused.length ? `<details><summary>Refused by prism’s checks · ${num(refused.length)}</summary><ul class="dops">${refused.map((r) => `<li class="muted">${esc(r.what)}<br><span class="sub">${esc(r.why)}</span></li>`).join('')}</ul></details>` : ''}`;
}
const wireDreamMore = (box) => $$('[data-dmore]', box).forEach((b) => (b.onclick = () => { $$('li[hidden]', b.previousElementSibling).forEach((l) => (l.hidden = false)); b.remove(); }));

// Dreaming on the Learnings page: each switch's last run for this repository, what ran on merges since the night,
// tidy's preview an admin can apply or discard, Run now per switch, and Undo, which names what it restores.
async function dreamPanel(repo, my, reload) {
  const box = $('#ldream'), me = await ME_P;
  if (!box) return;
  let d;
  try { d = await api(`/api/dream/${repoPath(repo)}`, { quiet: true }); } catch { return; } // the panel appears when it has something to show
  // Undo restores the newest backup, whatever made it: the button says which (dreaming or an import)
  const vs = (await api(`/api/learnings/${repoPath(repo)}/versions?limit=1`, { quiet: true }).catch(() => null))?.versions || [];
  if (my !== NAV) return;
  const note = vs[0]?.note || '', undo = note.startsWith('Dreaming') ? 'dreaming' : note.startsWith('Imported from') ? 'import' : '';
  const ps = (d.passes || []).filter((p) => p.per_repo), since = d.since_night || [], pend = d.pending;
  if (!ps.some((p) => p.section) && !pend && !since.length && !me.admin) return;
  const opLine = (o) => `<li class="${o.applied ? '' : 'muted'}"><b>${esc(o.op)}</b> ${esc((o.ids || []).join(', '))} ${o.text ? `→ “${esc(o.text)}”` : ''}<br><span class="sub">${esc(o.reason || '')}${o.rejected ? ` · <b>refused:</b> ${esc(o.rejected)}` : ''}</span></li>`;
  const changed = pend ? (pend.ops || []).filter((o) => o.op !== 'KEEP') : [];
  box.hidden = false;
  box.innerHTML = `<h3>Dreaming</h3>
    <p class="help">Each night prism runs the dreaming switches that are on for this repository (Settings → Dreaming). It changes only what its checks prove; changes to a rule a person wrote, or about security, wait for an admin in the learnings chat.</p>
    ${pend ? `<div class="dsec"><p><b>Clean up learnings: a preview, not applied yet.</b> ${esc(pend.rejected ? `Refused: ${pend.rejected}.` : pend.summary || '')}</p>
      ${changed.length ? `<details open><summary>${plural(changed.length, 'proposed change')} · ${num(pend.evidence)} decisions considered</summary><ul class="dops">${changed.map(opLine).join('')}</ul></details>` : ''}
      <details><summary>Rules after this change</summary><pre class="adm-pre">${esc(pend.after)}</pre></details>
      ${me.admin ? '<div class="row"><button class="btn primary sm" data-d="apply">Apply</button><button class="btn quiet sm" data-d="discard">Discard</button></div>' : ''}</div>` : ''}
    <div class="dpass-list">${ps.map((p) => `<details class="dpass" data-k="${esc(p.key)}"><summary><b>${esc(p.name)}</b>${p.on ? '' : ' <span class="pill">Off</span>'} <span class="muted">· ${p.section ? `${agoHTML(p.section.at)}${(p.section.items || []).length ? ` · ${plural(p.section.items.length, 'item')}` : ''}${p.section.error ? ' · failed' : ''}` : 'not run yet'}</span></summary>
      ${dreamSecHTML(p.section)}
      ${p.key === 'tidy' && p.section?.tidy && (p.section.tidy.ops || []).some((o) => o.op !== 'KEEP') ? `<details><summary>Operations</summary><ul class="dops">${p.section.tidy.ops.filter((o) => o.op !== 'KEEP').map(opLine).join('')}</ul></details>` : ''}
      ${me.admin ? `<div class="row"><button class="btn sm" type="button" data-run="${esc(p.key)}">${ICON.play}<span>Run now</span></button>${p.key === 'tidy' && !pend ? '<button class="btn quiet sm" type="button" data-d="preview">Preview</button>' : ''}</div>` : ''}</details>`).join('')}</div>
    ${since.length ? `<details class="dpass"><summary><b>Since last night</b> <span class="muted">· ${plural(since.length, 'run')} on merge</span></summary>${since.slice().reverse().map((s) => `<div class="dsec"><b>${esc(s.name)}</b>${dreamSecHTML(s)}</div>`).join('')}</details>` : ''}
    ${me.admin && undo ? `<div class="row"><button class="btn quiet sm" data-d="restore">Undo ${undo}</button></div>` : ''}`;
  wireDreamMore(box);
  const run = async (b, a, body) => {
    if (a === 'restore' && !(await confirmDlg({ title: `Undo the last ${undo}?`, text: `The rules go back to how they were before “${note}”. Edits made since are lost.`, action: 'Undo' }))) return;
    // a run is a model call of a minute or two: a strip under the buttons shows it working, with the time so far
    let stop = () => {};
    if (body) { const w = document.createElement('div'); w.className = 'dream-live'; b.closest('.row').after(w); stop = live(w, { title: 'Dreaming', hint: 'usually a minute or two' }); say('Dreaming. This usually takes a minute or two.'); }
    try {
      await busy(b, { run: 'Running…', preview: 'Dreaming…', apply: 'Applying…', discard: 'Discarding…', restore: 'Restoring…' }[a], async () => {
        if (body) await api(`/api/dream/${repoPath(repo)}`, { method: 'POST', body });
        else await api(`/api/dream/${repoPath(repo)}/${a}`, { method: 'POST', ...(a === 'restore' ? { body: { version: vs[0]?.id } } : {}) }); // Undo restores the version it named
        toast({ run: 'Done', apply: 'Applied', discard: 'Discarded', restore: 'Restored', preview: 'Preview ready' }[a]);
        if (a !== 'discard' && a !== 'preview') await refreshing($('#lrules'), reload());
      }, { lock: $$('[data-d], [data-run]', box), elapsed: !!body });
    } catch (x) { toast(x.message, true); }
    stop();
    dreamPanel(repo, my, reload);
  };
  $$('[data-d]', box).forEach((b) => (b.onclick = () => run(b, b.dataset.d, b.dataset.d === 'preview' ? { passes: ['tidy'], dry: true } : null)));
  $$('[data-run]', box).forEach((b) => (b.onclick = () => run(b, 'run', { passes: [b.dataset.run] })));
}

// Lessons the PR's people are asked to confirm on GitHub, in prism's reply or at the merge (asks.go): open questions
// with what people said so far, those confirmed that wait for the merge, and those decided in the last 30 days. Admins can send a held question, skip asking, or decide.
async function asksPanel(repo, my, reload) {
  const box = $('#lasks'), me = await ME_P;
  if (!box) return;
  let d;
  try { d = await api(`/api/learnings/${repoPath(repo)}/asks`, { quiet: true }); } catch { return; } // the panel appears when it has something to show
  if (my !== NAV || !box.isConnected) return;
  if (!d.open.length && !d.recent.length) { box.hidden = true; return; }
  const admin = !!me.admin;
  const STATE = {
    queued: ['Not sent: posting is held for a person', 'amber'], posting: ['Posting to GitHub…', ''], asking: ['Waiting for an answer', ''],
    admin: ['Needs your decision', 'red'], waiting: ['Confirmed: used once the PR merges', 'green'], confirmed: ['Kept', 'green'], rejected: ['Dropped', ''], skipped: ['Learned without asking', ''],
  };
  const who = (l) => `<span class="mono">${esc(l)}</span>`;
  const evLine = (e, a) => {
    const at = e.at ? ` <span class="muted">· ${agoHTML(e.at)}</span>` : '';
    const link = (t) => (e.url ? `<a href="${esc(e.url)}" target="_blank" rel="noopener">${t}</a>` : t);
    const no = e.eligible ? '' : ` <span class="pill">didn’t count${e.note ? `: ${esc(e.note)}` : ''}</span>`;
    const read = { up: 'keep', down: 'drop', change: 'a correction', pending: 'not read yet', none: 'not about the lesson', unread: 'couldn’t be read' }[e.vote];
    switch (e.kind) {
      case 'asked': return `<li>${link(esc(e.text || 'Asked on GitHub'))}${e.note ? ` · mentioned ${esc(e.note)}` : a.early ? '' : ' · nobody mentioned'}${at}</li>`;
      case 'reworded': return `<li>The lesson changed, so prism asks again: “${esc((e.text || '').slice(0, 300))}”${at}</li>`;
      case 'reaction': return `<li>${e.vote === 'up' ? '👍' : '👎'} by ${who(e.by)}${no}${at}</li>`;
      case 'comment': return `<li>${who(e.by)} ${link('replied')}: “${esc((e.text || '').slice(0, 300))}”${read && e.eligible ? ` <span class="muted">(${read})</span>` : ''}${no}${at}</li>`;
      case 'update': return `<li>${link('prism posted the corrected lesson')}${at}</li>`;
      case 'timeout': return `<li>${esc(e.note || 'No answer in time')}${at}</li>`;
      case 'admin': return `<li>${esc(e.by || 'An admin')}: ${esc(e.vote)}${at}</li>`;
    }
    return '';
  };
  const votes = (a) => `${a.up.length ? `👍 ${a.up.map(who).join(', ')}` : '👍 —'} · ${a.down.length ? `👎 ${a.down.map(who).join(', ')}` : '👎 —'}${a.ignored ? ` · <span class="muted">${plural(a.ignored, 'answer')} didn’t count</span>` : ''}`;
  const item = (a, open) => {
    const [label, tone] = a.state === 'rejected' && (a.outcome === 'closed' || a.outcome === 'gone') ? ['Not learned', ''] : a.state === 'waiting' && a.needs_admin ? ['Confirmed: an admin adds it once the PR merges', 'amber'] : a.state === 'waiting' && a.outcome === 'skipped' ? ['Not asked: used once the PR merges', ''] : a.state === 'asking' && a.before_merge ? ['Asked on the PR, which hasn’t merged yet', ''] : STATE[a.state] || [a.state, ''];
    const left = a.state === 'asking' && a.days_left != null ? ` · ${plural(a.days_left, 'day')} left` : '';
    const btns = !admin ? '' : open ? [a.state === 'queued' && '<button class="btn primary sm" data-a="send">Send now</button>', (a.state === 'queued' || a.state === 'posting') && '<button class="btn quiet sm" data-a="skip" title="Don’t ask on GitHub: learn it as before">Skip asking</button>',
      !(a.state === 'waiting' && a.outcome === 'admin_keep') && '<button class="btn sm" data-a="keep">Keep</button>', '<button class="btn quiet sm" data-a="drop">Drop</button>'].filter(Boolean).join('')
      : a.state === 'rejected' && !a.never_merged ? '<button class="btn quiet sm" data-a="keep">Restore</button>' : '';
    const evs = (a.events || []).map((e) => evLine(e, a)).filter(Boolean);
    return `<li class="ask" data-id="${a.id}">
      <p class="ask-l">“${esc(a.lesson)}”${a.original && a.original !== a.lesson ? ` <span class="muted">(was “${esc(a.original)}”)</span>` : ''}</p>
      <p class="ask-m sub"><span class="pill ${tone}">${esc(label)}${esc(left)}</span> <a href="${esc(a.pr_url)}" target="_blank" rel="noopener">#${a.number}${a.pr_title ? ` ${esc(a.pr_title)}` : ''}</a>${a.url ? ` · <a href="${esc(a.update?.url || a.url)}" target="_blank" rel="noopener">${a.top_id ? 'the thread' : `lesson ${a.item} in the conversation`}</a>` : ''}${a.asked?.length ? ` · asked ${a.asked.map(who).join(', ')}` : ''}</p>
      ${a.state === 'queued' || a.state === 'posting' ? '' : `<p class="ask-m sub">${votes(a)}</p>`}
      ${a.note ? `<p class="ask-m sub">${esc(a.note)}</p>` : ''}
      ${evs.length ? `<details class="conv"><summary>On GitHub · ${plural(evs.length, 'event')}</summary><ul class="ask-ev">${evs.join('')}</ul></details>` : ''}
      ${btns ? `<div class="row">${btns}</div>` : ''}</li>`;
  };
  box.hidden = false;
  box.innerHTML = `<h3>Waiting for the PR’s people <span class="muted">${num(d.open.length)}</span></h3>
    <p class="help">${d.held ? 'Posting is held for this repository, so prism’s replies carry no question: after the merge its questions wait here for you to send. On GitHub' : 'prism asks on GitHub, in its own reply, whether to remember what it learned:'} a 👍 keeps a lesson, a 👎 drops it, a reply corrects it. People who can write to the repository and the pull request’s reviewers can answer. Nothing is used before the pull request merges into the main branch; ${d.held ? 'a question you send is open' : 'what wasn’t asked by then is asked at the merge'}${d.ask_days ? d.held ? ` for ${plural(d.ask_days, 'day')}, then ${d.auto_apply ? 'prism applies the lesson' : 'the lesson waits for you here'}` : `, and ${plural(d.ask_days, 'day')} after the merge without an answer ${d.auto_apply ? 'prism applies it' : 'it waits for you here'}` : ''}.${d.listed && !d.ask_lessons ? ' Asking is off for this repository (Settings → Repositories).' : ''}</p>
    ${d.open.length ? `<ul class="asks">${d.open.map((a) => item(a, true)).join('')}</ul>` : '<p class="muted">Nothing is waiting.</p>'}
    ${d.recent.length ? `<details class="conv"><summary>Decided in the last 30 days · ${num(d.recent.length)}</summary><ul class="asks">${d.recent.map((a) => item(a, false)).join('')}</ul></details>` : ''}`;
  $$('[data-a]', box).forEach((b) => (b.onclick = async () => {
    const li = b.closest('[data-id]'), act = b.dataset.a;
    if (act === 'drop' && !(await confirmDlg({ title: 'Drop this lesson?', text: 'prism won’t learn it. It stays in the history here, where you can restore it.', action: 'Drop' }))) return;
    try {
      const a = await busy(b, { send: 'Sending…', skip: 'Learning…', keep: 'Keeping…', drop: 'Dropping…' }[act], api(`/api/learnings/${repoPath(repo)}/asks/${li.dataset.id}`, { method: 'POST', body: { action: act } }), { lock: $$('button', li) });
      toast({ send: 'Asked on the pull request', skip: a.needs_admin ? 'Not asked: an admin adds it once the PR merges' : a.state === 'waiting' ? 'Not asked: used once the PR merges' : 'Learned without asking', keep: a.state === 'waiting' ? 'Kept: used once the PR merges' : 'Kept: the next review follows it', drop: 'Dropped' }[act]);
      if (act === 'keep' || act === 'skip') await refreshing($('#lrules'), reload());
    } catch (x) { toast(x.message, true); }
    asksPanel(repo, my, reload);
  }));
}

// ---------- problems ----------
// The Problems page (recovery.go, admins): what is paused and until when, what prism retries by itself (its next
// attempt, the attempts so far, the last error) and what needs a person, with Retry, Resume now and Dismiss. Needs
// attention comes first. Every item is listed: a long list shows its first PROB_PAGE and a button for the rest.
const PROB_PAGE = 50;
const PROB_ST = { needs_attention: ['red', 'Needs attention'], retrying: ['accent', 'Retrying'], paused: ['', 'Paused'] };
const WORK_KIND = { review: 'Review', post: 'Posting a review', press: 'Posting a review', webhook: 'GitHub delivery', job: 'Background job', decisions: 'Saving decisions', thread: 'Reply in a thread', mention: 'Answering a question', asks: 'Lesson questions', repo: 'Repository', poll: 'Checking for edits' };
async function viewProblems() {
  const my = NAV;
  const head = (meta = []) => pageHeader({ top: true, title: 'Problems', meta });
  mount(head() + skeleton('rows', 6, { compact: true }));
  let data;
  try { data = await pace(api('/api/problems')); } catch (e) { if (my === NAV) mount(head() + loadError('the problems', e)); return; }
  if (my !== NAV) return;
  const items = data.items || [], pauses = data.pauses || [];
  const att = items.filter((w) => w.status === 'needs_attention').length;
  const row = (w) => {
    const [dot, st] = PROB_ST[w.status] || ['', esc(w.status)];
    const act = w.status === 'paused' ? 'Resume now' : 'Retry';
    const next = w.next_at ? `${w.status === 'paused' ? 'Continues' : 'Next try'} ${untilHTML(w.next_at)}` : w.reason === 'budget' ? 'Continues when the budget allows' : '';
    const title = w.link ? `<a class="t" href="${esc(w.link)}">${esc(w.title || w.target)}</a>` : `<span class="t">${esc(w.title || w.target)}</span>`;
    return `<li class="pb" data-id="${esc(w.id)}"><div class="pb-b">
      <span class="sub"><span class="st"><span class="dot${dot ? ` ${dot}` : ''}"></span><span>${st}</span></span><span>${esc(WORK_KIND[w.kind] || w.kind)}</span>${w.attempts ? `<span>Attempt ${num(w.attempts)}</span>` : ''}${next ? `<span>${next}</span>` : ''}<span>${agoHTML(w.updated_at)}</span></span>
      ${title}
      ${w.message ? `<p>${esc(w.message)}.${w.fix ? ` <span class="muted">${esc(w.fix)}</span>` : ''}</p>` : ''}
      ${w.detail ? `<details><summary>Details</summary><p class="mono muted">${esc(w.detail)}</p></details>` : ''}</div>
      <div class="pb-acts">${w.reason === 'repo_deleted' ? '<button class="btn" type="button" data-pact="remove">Remove</button><button class="btn" type="button" data-pact="keep">Keep</button>'
        : `<button class="btn" type="button" data-pact="retry">${act}</button><button class="btn" type="button" data-pact="dismiss">Dismiss</button>`}</div></li>`;
  };
  const meta = [`${plural(att, 'item')} need${att === 1 ? 's' : ''} attention`, `${plural(items.length - att, 'item')} waiting`, '<a href="#/schedules">Schedules</a>'];
  const list = (n) => `<ul class="pb-list" aria-label="Problems">${items.slice(0, n).map(row).join('')}</ul>${items.length > n ? `<button class="btn" type="button" id="pb-more">Show all ${num(items.length)}</button>` : ''}`;
  mount(head(meta) + `<div id="pb-pauses">${pauses.map((p) => banner('warning', `<b>Paused: ${esc(p.label)}</b>${p.until ? `<p>prism continues by itself ${untilHTML(p.until)}.</p>` : ''}${p.scope ? `<p><button class="btn" type="button" data-scope="${esc(p.scope)}">Resume now</button></p>` : ''}`)).join('')}</div>`
    + (items.length ? `<div id="pb-box">${list(PROB_PAGE)}</div>` : emptyState({ icon: 'check', title: 'Nothing needs attention', text: 'prism retries what fails by itself. Anything it can’t fix, or that keeps failing, shows here.' })));
  // Resume now on a pause: the admin says the limit is gone; one still in force pauses again at the first call
  $('#pb-pauses', app).onclick = (e) => {
    const b = e.target.closest('[data-scope]');
    if (!b) return;
    busy(b, 'Resuming…', api(`/api/problems/pauses/${enc(b.dataset.scope)}/clear`, { method: 'POST' }))
      .then(() => { toast('Resumed'); refreshMe(); route(); }, (x) => toast(x.message, true));
  };
  const box = $('#pb-box', app);
  if (!box) return;
  box.onclick = async (e) => {
    if (e.target.closest('#pb-more')) { box.innerHTML = list(items.length); return; }
    const b = e.target.closest('[data-pact]'), li = b?.closest('.pb');
    if (!li) return;
    const what = b.dataset.pact, w = items.find((x) => x.id === li.dataset.id) || {};
    const name = w.title || w.target || 'this item';
    // Remove deletes a repository's settings, Dismiss drops the work for good: both ask first
    if (what === 'remove' && !(await confirmDlg({ title: `Remove ${name} from prism?`, text: 'Its settings and links are deleted; its reviews stay.', action: 'Remove', danger: true }))) return;
    if (what === 'dismiss' && !(await confirmDlg({ title: 'Dismiss this item?', text: `prism stops retrying “${name}”. It isn’t done again unless it happens again.`, action: 'Dismiss', danger: true }))) return;
    const [doing, done] = { retry: ['Starting…', 'Started again'], remove: ['Removing…', 'Removed from prism'], keep: ['Keeping…', 'Kept'] }[what] || ['Dismissing…', 'Dismissed'];
    busy(b, doing, api(`/api/problems/${enc(li.dataset.id)}/${what}`, { method: 'POST' }))
      .then(() => {
        toast(done); refreshMe();
        // the list stays as it is (Show all, where it was scrolled to): the one item changes
        if (what === 'retry') { $('.pb-acts', li).innerHTML = `<span class="muted">${done}</span>`; return; }
        const i = items.indexOf(w);
        if (i >= 0) items.splice(i, 1);
        li.remove();
      }, (x) => toast(x.message, true));
  };
}

// ---------- schedules ----------
// The Schedules page (scheduler.go): every background job, when it runs, its last and next run and Run now. An admin
// turns a job on or off and edits its schedule in place (jobEditor, also under Settings → Repositories for the
// advisory scan); members see the same page read-only. It polls every 10 seconds while it is open.
const SCHED_POLL = 10000, JOB_RUNS = 20;
const DOW_NAMES = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'];
const OUT_DOT = { ok: 'green', error: 'red', skipped: 'amber', running: 'accent' };
const OUT_L = { ok: 'OK', error: 'Failed', skipped: 'Skipped', running: 'Running' };
const PRESET = { // id: [label, hint, icon]
  off: ['Off', 'Doesn’t run on its own. Run now still works.', 'off'],
  every: ['Every N minutes', 'From the start of one run to the next', 'every'],
  hourly: ['Hourly', 'At a minute past every hour', 'clock'],
  daily: ['Daily at…', 'Once a day, at a time', 'clock'],
  weekly: ['Weekly on…', 'Once a week, on a day, at a time', 'cal'],
  cron: ['Custom cron', 'Five fields: minute hour day month weekday', 'code'],
};
const PRESET_FIELDS = { off: [], every: ['every'], hourly: ['minute'], daily: ['time', 'tz'], weekly: ['day', 'time', 'tz'], cron: ['cron', 'tz'] };
const inTime = (iso) => {
  const s = (new Date(iso) - Date.now()) / 1000;
  if (s <= 5) return 'now';
  if (s < 60) return 'in under a minute';
  if (s < 3600) return `in ${Math.round(s / 60)} min`;
  if (s < 86400) return `in ${Math.round(s / 3600)} h`;
  return `in ${plural(Math.round(s / 86400), 'day')}`;
};
const untilHTML = (iso) => `<time datetime="${esc(iso)}" title="${esc(new Date(iso).toLocaleString())}">${esc(inTime(iso)).replace(/\d+/g, '<span class="num">$&</span>')}</time>`;
const isIANA = (z) => /^[A-Za-z_]+(\/[A-Za-z0-9_+-]+)*$/.test(z || '');
// a time as the job's zone shows it (its IANA name), else this browser's
const fmtIn = (iso, zone) => {
  const o = { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' };
  try { return new Date(iso).toLocaleString(undefined, isIANA(zone) ? { ...o, timeZone: zone } : o); } catch { return new Date(iso).toLocaleString(undefined, o); }
};
const durText = (ms) => (ms < 1000 ? `${ms} ms` : fmtDur(ms));
const pad2 = (n) => String(n).padStart(2, '0');
const DOW_KEYS = ['sun', 'mon', 'tue', 'wed', 'thu', 'fri', 'sat'];
// cronPreset: which editor preset a cron expression is, and its parts (the server's cronPreset, for the form)
function cronPreset(c) {
  const f = String(c || '').trim().split(/\s+/), n = (x, hi) => /^\d{1,2}$/.test(x) && +x <= hi;
  if (f.length !== 5) return { p: 'cron' };
  const [m, h, dom, mon, dow] = f;
  if (n(m, 59) && h === '*' && dom === '*' && mon === '*' && dow === '*') return { p: 'hourly', m: +m };
  if (n(m, 59) && n(h, 23) && dom === '*' && mon === '*') {
    if (dow === '*') return { p: 'daily', m: +m, h: +h };
    const d = /^[0-7]$/.test(dow) ? +dow % 7 : DOW_KEYS.indexOf(dow.toLowerCase());
    if (d >= 0) return { p: 'weekly', m: +m, h: +h, d };
  }
  return { p: 'cron' };
}
// the IANA zones, once, for the time zone field's suggestions
function tzList() {
  if ($('#tz-list')) return;
  let zs = [];
  try { zs = Intl.supportedValuesOf('timeZone'); } catch { /* older browsers: no suggestions */ }
  const dl = Object.assign(document.createElement('datalist'), { id: 'tz-list' });
  dl.innerHTML = ['UTC', ...zs.filter((z) => z !== 'UTC')].map((z) => `<option value="${esc(z)}"></option>`).join('');
  document.body.append(dl);
}

// jobEditor: a job's schedule as a form: when (a preset), its fields, the time zone, and a check of the next runs.
function jobEditor(j, zone) {
  const presets = [...(j.locked ? [] : ['off']), ...(j.presets || [])];
  const P = cronPreset(j.cron), id = esc(j.id);
  let cur = !j.enabled ? 'off' : j.kind === 'interval' ? 'every' : P.p;
  if (!presets.includes(cur)) cur = presets.includes('cron') ? 'cron' : presets[presets.length - 1];
  const hm = `${pad2(P.h ?? 3)}:${pad2(P.m ?? 0)}`;
  return `<form class="adm sj-ed" novalidate data-job="${id}">
    <div class="fl" id="sje-${id}-l">When it runs</div>
    ${ddHTML(`sje-${id}`, `When ${j.title} runs`, presets.map((p) => ({ id: p, label: PRESET[p][0], hint: p === 'off' && j.kind === 'event' ? 'It doesn’t run on merge' : PRESET[p][1], logo: ICON[PRESET[p][2]] })), cur)}
    <div class="sj-f" data-f="every"><label class="fl" for="sje-${id}-every">Minutes between runs</label><input id="sje-${id}-every" type="number" inputmode="numeric" min="${j.min_every || 1}" max="${j.max_every || 1440}" step="1" value="${j.every || j.min_every || 15}"><p class="hint">${j.min_every || 1} to ${j.max_every || 1440} minutes.</p></div>
    <div class="sj-f" data-f="minute"><label class="fl" for="sje-${id}-min">Minute past the hour</label><input id="sje-${id}-min" type="number" inputmode="numeric" min="0" max="59" step="1" value="${P.m ?? 0}"></div>
    <div class="sj-f" data-f="day"><label class="fl" for="sje-${id}-day">Day</label><select id="sje-${id}-day">${DOW_NAMES.map((d, i) => `<option value="${i}"${i === (P.d ?? 1) ? ' selected' : ''}>${d}</option>`).join('')}</select></div>
    <div class="sj-f" data-f="time"><label class="fl" for="sje-${id}-time">Time</label><input id="sje-${id}-time" type="time" step="60" value="${hm}"></div>
    <div class="sj-f" data-f="cron"><label class="fl" for="sje-${id}-cron">Cron expression</label><input id="sje-${id}-cron" class="mono" spellcheck="false" autocomplete="off" placeholder="0 3 * * *" value="${esc(j.cron || '')}">
      <p class="hint">minute hour day-of-month month day-of-week: <code>*</code>, lists <code>1,15</code>, ranges <code>1-5</code>, steps <code>*/15</code>, names <code>MON</code> <code>JAN</code>, and <code>@daily</code>. When both day fields are set, either one matches.</p></div>
    <div class="sj-f" data-f="tz"><label class="fl" for="sje-${id}-tz">Time zone</label><input id="sje-${id}-tz" list="tz-list" spellcheck="false" autocomplete="off" placeholder="The server’s: ${esc(zone)}" value="${esc(j.tz || '')}">
      <p class="hint">An IANA name such as Europe/Berlin. Empty: the server’s, <span class="mono">${esc(zone)}</span>. A time skipped when clocks go forward runs right after the change; one that happens twice runs once.</p></div>
    <p class="sj-prev" aria-live="polite"></p>
    <p class="err" role="alert" hidden></p>
    <div class="adm-f"><button class="btn primary" type="submit">Save</button>${j.custom ? '<button class="btn quiet" type="button" data-reset>Reset to default</button>' : ''}</div>
    <p class="hint">Default: ${esc(j.default)}.</p></form>`;
}
// wireJobEditor: the form saves (PUT /api/schedules/{id}) and checks what it would save as it changes
function wireJobEditor(form, j, zone, onSaved) {
  if (!form) return;
  tzList();
  const id = j.id, dd = $('.dd', form), err = $('.err', form), prev = $('.sj-prev', form), f = (k) => $(`#sje-${CSS.escape(id)}-${k}`, form);
  let preset = dd.dataset.v, seq = 0, timer = 0;
  const show = () => $$('.sj-f', form).forEach((x) => (x.hidden = !PRESET_FIELDS[preset].includes(x.dataset.f)));
  const hm = () => { const [h, m] = (f('time').value || '03:00').split(':'); return [+h || 0, +m || 0]; };
  const cron = () => {
    const [h, m] = hm();
    return { hourly: `${+f('min').value || 0} * * * *`, daily: `${m} ${h} * * *`, weekly: `${m} ${h} * * ${f('day').value}`, cron: f('cron').value.trim() }[preset];
  };
  const body = () => {
    if (preset === 'off') return { enabled: false };
    if (preset === 'every') return { enabled: true, every: +f('every').value };
    return { enabled: true, cron: cron(), tz: f('tz').value.trim() };
  };
  const note = (html, bad) => { prev.innerHTML = html; prev.classList.toggle('bad', !!bad); };
  const check = () => {
    clearTimeout(timer);
    const mine = ++seq;
    if (preset === 'off') return note(j.kind === 'event' ? 'Off: it doesn’t run when something merges.' : 'Off: it doesn’t run on its own. Run now still works.');
    if (preset === 'every') {
      const n = +f('every').value;
      return n >= j.min_every && n <= j.max_every && Number.isInteger(n) ? note(`Every ${n} minutes, from the start of one run to the next.`) : note(`Every ${j.min_every} to ${j.max_every} minutes.`, true);
    }
    if (preset === 'cron' && !cron()) return note('Type five fields, for example <code>0 3 * * *</code>.', true);
    timer = setTimeout(async () => {
      try {
        const x = await api(`/api/schedules/${enc(id)}/preview?${new URLSearchParams({ cron: cron(), tz: f('tz').value.trim() })}`, { quiet: true });
        if (mine === seq) note(`<b>${esc(x.when)}</b><span class="sj-nx">Next runs: ${(x.next_runs || []).map((t) => `<span>${esc(fmtIn(t, x.zone))}</span>`).join('')}</span>`);
      } catch (e) { if (mine === seq) note(esc(cap(e.message)), true); }
    }, 250);
  };
  ddWire(dd, (v) => { preset = v; show(); check(); err.hidden = true; });
  form.oninput = () => { err.hidden = true; check(); };
  const save = async (btn, b, label) => {
    err.hidden = true;
    try {
      const v = await busy(btn, label, api(`/api/schedules/${enc(id)}`, { method: 'PUT', body: b }), { done: 'Saved', lock: $$('button', form) });
      toast(`${j.title}: ${!v.enabled ? 'off' : v.when}`);
      onSaved?.(v);
    } catch (x) { err.textContent = cap(x.message); err.hidden = false; }
  };
  form.onsubmit = (e) => { e.preventDefault(); save($('[type="submit"]', form), body(), 'Saving…'); };
  const rs = $('[data-reset]', form);
  if (rs) rs.onclick = () => save(rs, { reset: true }, 'Resetting…');
  show(); check();
}

// a job's row: its parts, painted again by the poll
const jobWhen = (j) => `<span class="sj-l">Runs</span>${j.enabled ? esc(j.when) : `<span class="muted">Off</span><span class="sj-was muted"> · ${esc(j.when)}</span>`}`;
const runMsg = (r) => {
  const m = esc(r.message || (r.outcome === 'ok' ? 'Done' : ''));
  return r.link && r.link.startsWith('#/') ? `<a href="${esc(r.link)}">${m || 'Open'}</a>` : m;
};
function jobLast(j) {
  const lab = '<span class="sj-l">Last run</span>';
  if (j.running) return `${lab}<span class="sj-st"><span class="spin" aria-hidden="true"></span><span>Running since ${agoHTML(j.running.start)}</span></span>`;
  if (j.inflight) return `${lab}<span class="sj-st"><span class="spin" aria-hidden="true"></span><span>${j.inflight === 1 ? 'Running' : `${j.inflight} running`}</span></span>`;
  const r = j.last;
  if (!r) return `${lab}<span class="muted">Never</span>`;
  return `${lab}<span class="sj-st"><span class="dot ${OUT_DOT[r.outcome] || ''}" aria-hidden="true"></span><span><span class="sr">${OUT_L[r.outcome] || esc(r.outcome)}, </span>${agoHTML(r.end || r.start)}${r.message || r.link ? `<span class="sj-m" title="${esc(r.message || '')}"> · ${runMsg(r)}</span>` : ''}</span></span>`;
}
const jobNext = (j) => `<span class="sj-l">Next</span>${j.kind === 'event' ? `<span class="muted">${j.enabled ? 'On merge' : '—'}</span>` : j.running ? '<span class="muted">After this run</span>' : j.next ? untilHTML(j.next) : '<span class="muted">—</span>'}`;
const jobSwitch = (j, admin) => {
  const why = j.locked ? `Always on: ${j.locked}` : admin ? '' : 'Only an admin can change this';
  return `<label class="tgl"${why ? ` title="${esc(cap(why))}"` : ''}><input type="checkbox" role="switch" data-on${j.enabled ? ' checked' : ''}${j.locked || !admin ? ' disabled' : ''}><span class="tgl-t" aria-hidden="true"></span><span class="sr">${esc(j.title)}: ${j.enabled ? 'on' : 'off'}${why ? `. ${esc(why)}` : ''}</span></label>`;
};
const jobRun = (j, admin) => (admin && j.can_run ? `<button class="btn sm" type="button" data-run${j.running ? ' disabled' : ''}>${ICON.play}<span>Run now</span></button>` : '');
const jobRow = (j, admin) => `<div class="sj" role="listitem" data-id="${esc(j.id)}">
  <div class="sj-r">
    <button class="ib sj-x" type="button" aria-expanded="false" aria-controls="sjb-${esc(j.id)}" aria-label="${esc(`Details of ${j.title}`)}">${ICON.right}</button>
    <div class="sj-n"><span class="sj-t"><b>${esc(j.title)}</b>${j.locked ? `<span class="pill" title="${esc(cap(j.locked))}">${ICON.lock}Always on</span>` : ''}${j.note ? `<span class="pill amber" title="${esc(j.note)}">Paused</span>` : ''}</span><span class="sj-d" title="${esc(j.description)}">${esc(j.description)}</span></div>
    <div class="sj-w" data-c="when">${jobWhen(j)}</div>
    <div class="sj-last" data-c="last">${jobLast(j)}</div>
    <div class="sj-next" data-c="next">${jobNext(j)}</div>
    <div class="sj-on">${jobSwitch(j, admin)}</div>
    <div class="sj-run">${jobRun(j, admin)}</div>
  </div>
  <div class="sj-b" id="sjb-${esc(j.id)}" hidden></div></div>`;
const jobRunsHTML = (runs) => (runs.length ? `<table class="tbl sj-rt"><thead><tr><th>Started</th><th>Result</th><th class="r hide-sm">Took</th><th class="hide-sm">Why</th><th>Details</th></tr></thead><tbody>${runs.map((r) => `<tr>
    <td>${agoHTML(r.start)}</td><td><span class="st"><span class="dot ${OUT_DOT[r.outcome] || ''}" aria-hidden="true"></span>${OUT_L[r.outcome] || esc(r.outcome)}</span></td>
    <td class="r hide-sm mono">${r.end ? esc(durText(r.duration_ms || 0)) : '—'}</td><td class="hide-sm muted">${esc(r.by || '')}</td><td class="sj-msg">${runMsg(r)}</td></tr>`).join('')}</tbody></table>`
  : '<p class="muted">No runs yet.</p>');

async function viewSchedules(m, q) {
  const my = NAV, want = q?.get('job') || '';
  const head = (meta = []) => pageHeader({ top: true, title: 'Schedules', meta });
  mount(head() + skeleton('rows', 9, { compact: true }));
  let data;
  try { data = await pace(api('/api/schedules')); } catch (e) { if (my === NAV) mount(head() + loadError('the schedules', e)); return; }
  if (my !== NAV) return;
  const admin = !!data.admin, zone = data.server_zone, jobs = new Map(data.jobs.map((j) => [j.id, j]));
  const meta = () => [`${num(jobs.size)} background jobs`, `Server time zone ${mono(zone)}`, admin ? '<a href="#/problems">Problems</a>' : 'Read only: an admin changes these'];
  mount(head(meta()) + `<div class="sj-list" role="list" aria-label="Background jobs">
    <div class="sj-hd" aria-hidden="true"><span></span><span>Job</span><span>Runs</span><span>Last run</span><span>Next</span><span>On</span><span></span></div>
    ${data.jobs.map((j) => jobRow(j, admin)).join('')}</div>`);
  const rowOf = (id) => $(`.sj[data-id="${CSS.escape(id)}"]`, app);
  const paint = (j) => {
    const r = rowOf(j.id);
    if (!r) return;
    $('[data-c="when"]', r).innerHTML = jobWhen(j);
    $('[data-c="last"]', r).innerHTML = jobLast(j);
    $('[data-c="next"]', r).innerHTML = jobNext(j);
    const sw = $('[data-on]', r);
    if (sw && !sw.dataset.busy) sw.checked = j.enabled;
    const run = $('[data-run]', r);
    if (run && run.getAttribute('aria-busy') !== 'true') run.disabled = !!j.running;
  };
  const loadRuns = (j, box) => loadInto(box, api(`/api/schedules/${enc(j.id)}/runs`, { quiet: true }), 'rows', 3, { compact: true, head: false })
    .then((x) => { if (box.isConnected) { box.innerHTML = jobRunsHTML(x.runs || []); box.dataset.ready = '1'; box.dataset.last = j.last?.start || ''; } })
    .catch((e) => { if (box.isConnected) box.innerHTML = `<p class="err">Couldn't load the runs. ${esc(e.message)}</p>`; });
  const fill = (j) => {
    const b = $(`#sjb-${CSS.escape(j.id)}`, app);
    const edit = admin && (j.presets || []).length > 0;
    b.innerHTML = `${j.note ? banner('warning', esc(j.note)) : ''}<p class="sj-desc">${esc(j.description)}</p>
      ${j.locked ? `<p class="hint sj-lock">${ICON.lock}<span>Always on: ${esc(j.locked)}.</span></p>` : ''}
      ${edit ? jobEditor(j, zone) : j.kind === 'event' ? `<p class="hint">Runs when something merges into a repository’s main branch${admin && !j.locked ? '; the switch above turns it off' : ''}.</p>`
      : `<p class="hint">${esc(j.enabled ? j.when : 'Off')}.${j.custom ? ` Default: ${esc(j.default)}.` : ''}${j.next_runs?.length ? ` Next runs: ${j.next_runs.map((t) => esc(fmtIn(t, j.zone))).join(' · ')}.` : ''}</p>`}
      <h3 class="sj-h3">Last ${JOB_RUNS} runs</h3><div class="sj-runs"></div>`;
    if (edit) wireJobEditor($('.sj-ed', b), j, zone, (v) => { jobs.set(v.id, v); paint(v); fill(v); });
    loadRuns(j, $('.sj-runs', b));
  };
  const setOpen = (row, open) => {
    const b = $('.sj-b', row), x = $('.sj-x', row), j = jobs.get(row.dataset.id);
    x.setAttribute('aria-expanded', String(open)); row.classList.toggle('open', open);
    b.hidden = !open;
    if (open) fill(j); else b.innerHTML = '';
  };
  $$('.sj', app).forEach((row) => {
    const j = () => jobs.get(row.dataset.id);
    $('.sj-x', row).onclick = () => setOpen(row, row.classList.contains('open') ? false : true);
    $('.sj-n', row).onclick = () => setOpen(row, !row.classList.contains('open'));
    const sw = $('[data-on]', row);
    sw.onchange = async () => {
      const on = sw.checked;
      sw.dataset.busy = '1';
      try {
        const v = await api(`/api/schedules/${enc(row.dataset.id)}`, { method: 'PUT', body: { enabled: on } });
        jobs.set(v.id, v); paint(v);
        if (row.classList.contains('open')) fill(v);
        toast(`${v.title} ${on ? `on: ${v.when}` : 'off'}`);
      } catch (e) { sw.checked = !on; toast(e.message, true); }
      delete sw.dataset.busy;
    };
    const run = $('[data-run]', row);
    if (run) run.onclick = async () => {
      try {
        const v = await busy(run, 'Starting…', api(`/api/schedules/${enc(row.dataset.id)}/run`, { method: 'POST' }));
        jobs.set(v.id, v); paint(v);
        toast(`${v.title}: started`);
        setTimeout(refresh, 2000);
      } catch (e) { toast(e.message, true); paint(j()); }
    };
  });
  // the poll: rows are painted again in place (an open editor is left alone); an open row's runs reload when a
  // run ended or started since
  const refresh = async () => {
    if (my !== NAV || document.hidden) return;
    const x = await api('/api/schedules', { quiet: true }).catch(() => null);
    if (!x || my !== NAV) return;
    for (const v of x.jobs) {
      jobs.set(v.id, v); paint(v);
      const row = rowOf(v.id), box = row?.classList.contains('open') && $('.sj-runs', row);
      const key = v.running?.start || v.last?.start || '';
      if (box && box.dataset.ready && box.dataset.last !== key) { box.dataset.last = key; loadRuns(v, box); }
    }
  };
  const timer = setInterval(refresh, SCHED_POLL);
  cleanup = () => clearInterval(timer);
  if (want && rowOf(want)) { setOpen(rowOf(want), true); rowOf(want).scrollIntoView({ block: 'start' }); }
}

// Settings → Repositories: the advisory scan's two switches (on merge, on a schedule), with the Schedules page's editor
async function adminAdvisorySchedule(box) {
  if (!box) return;
  const x = await api('/api/schedules', { quiet: true }).catch(() => null);
  const scan = x?.jobs.find((j) => j.id === 'advisory-scan'), merge = x?.jobs.find((j) => j.id === 'advisory-merge');
  if (!box.isConnected || !scan || !merge) return;
  const draw = (scanJ, mergeJ) => {
    box.innerHTML = `<label class="chk"><input type="checkbox" id="adv-merge"${mergeJ.enabled ? ' checked' : ''}><span>Scan on merge into main</span></label>
      <p class="hint">Every merge into a repository’s main branch scans its dependencies.</p>
      <div class="fl">Scheduled scan</div>${jobEditor(scanJ, x.server_zone)}
      <p class="hint"><a href="#/schedules?job=advisory-scan">See all schedules</a>${scanJ.last ? ` · last scan ${agoHTML(scanJ.last.start)}` : ''}${scanJ.enabled && scanJ.next ? ` · next ${untilHTML(scanJ.next)}` : ''}</p>`;
    wireJobEditor($('.sj-ed', box), scanJ, x.server_zone, (v) => draw(v, mergeJ));
    const cb = $('#adv-merge', box);
    cb.onchange = async () => {
      const on = cb.checked;
      cb.disabled = true;
      try { const v = await api('/api/schedules/advisory-merge', { method: 'PUT', body: { enabled: on } }); mergeJ = v; toast(on ? 'Every merge into main is scanned' : 'Merges are no longer scanned: only the schedule'); }
      catch (e) { cb.checked = !on; toast(e.message, true); }
      cb.disabled = false;
    };
  };
  draw(scan, merge);
  box.hidden = false;
}

// ---------- 9. global keys ----------
let gAt = 0;
addEventListener('keydown', (e) => {
  if (SIGNIN || GATED || document.documentElement.classList.contains('su-focus')) return; // sign-in, setup: no shortcuts to other pages (Enter continues)
  const k = e.key;
  if ((e.metaKey || e.ctrlKey) && !e.altKey && k.toLowerCase() === 'k') { e.preventDefault(); e.stopImmediatePropagation(); if (!$('dialog[open]:not(#palette)')) openPalette(); return; }
  if (e.metaKey || e.ctrlKey || e.altKey || $('dialog[open]') || (k !== 'Escape' && $('#menu').matches(':popover-open'))) return;
  if (k === 'Escape' && document.documentElement.classList.contains('drawer-open')) { closeDrawer(); return; }
  const ae = document.activeElement;
  if (ae?.matches?.('input, textarea, select, [contenteditable], [contenteditable] *')) return;
  let act = null;
  if (gAt && Date.now() - gAt < 1000) {
    gAt = 0;
    const to = CHORDS[k.toLowerCase()];
    if (to) act = () => (location.hash = to);
  }
  if (!act) {
    if (k === 'g' || k === 'G') { gAt = Date.now(); act = () => {}; }
    else if (k === 'n' || k === 'N') act = () => openNewReview();
    else if (k === '/' && $('[data-search]', app)) act = () => $('[data-search]', app).focus();
    else if (k === '[') act = toggleSide;
    else if ((k === 'c' || k === 'C') && DOCK.chat) act = () => dockSet(DOCK.el.hidden);
    else if (k === '?') act = openKeys;
  }
  if (act) { e.preventDefault(); e.stopImmediatePropagation(); act(); }
}, true);

// ---------- start ----------
document.addEventListener('click', (e) => {
  if (e.target.closest('[data-new]')) openNewReview();
  else if (e.target.closest('[data-retry]')) route();
});
narrow.addEventListener('change', closeDrawer);
renderShell();
dockInit();
initMenu();
initDialogs();
// The first page waits for /api/me: with no database or no admin account yet, onboarding is the only page.
mount(skeleton('head', 0) + skeleton('lines', 4));
ME_P.then((me) => {
  if (SIGNIN) return; // turned away: the sign-in screen is the page, and nothing behind it loads
  applyGate(me);
  // first run: an admin landing on the overview goes to setup until it is finished or skipped
  if (!GATED && me.admin && me.setup_done === false && ['', '#', '#/'].includes(location.hash)) history.replaceState(null, '', '#/setup');
  route();
});
}
