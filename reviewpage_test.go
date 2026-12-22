package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The review page (ui/app.js) has no test runner, so these tests cut its logic out of app.js and run it with node,
// the way TestUIFilesTabBuildsBigDiffsLazily does.

func readUI(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("ui/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// uiLines returns app.js from the start of the line holding `from` to the end of the line holding `to` (after it).
func uiLines(t *testing.T, js, from, to string) string {
	t.Helper()
	i := strings.Index(js, from)
	if i < 0 {
		t.Fatalf("%q not found in app.js", from)
	}
	i = strings.LastIndexByte(js[:i], '\n') + 1
	j := strings.Index(js[i:], to)
	if j < 0 {
		t.Fatalf("%q not found after %q in app.js", to, from)
	}
	j += i + len(to)
	if k := strings.IndexByte(js[j:], '\n'); k >= 0 {
		j += k + 1
	}
	return js[i:j]
}

func runNode(t *testing.T, script string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// Where the review tab opens and what it labels: a settled review opens on its outcome even after edits were saved
// in this browser; the one-page view never overwrites the step view's place; prism's own posting ignores ticks left
// in the browser; and "In the review summary" is said only of findings the summary really carries.
func TestUIReviewPagePlaceAndLabels(t *testing.T) {
	js := readUI(t, "app.js")
	script := uiLines(t, js, "const personPosts = (r) =>", "const prClosed = (r) =>") +
		"const OUTCOME = { posted: 'Posted', skipped: 'Skipped' };\n" +
		"function page(r, E, REVIEW_AT, listView) {\n" +
		uiLines(t, js, "  const inSummary = (f) =>", "  const decided = (f) =>") +
		"  const items = r.findings, N = items.length;\n" +
		uiLines(t, js, "    let at = settledView ? -1 :", "    if (listView) at = N;") +
		uiLines(t, js, "    const leftOut = (f) =>", "'Not posted: only verified findings are posted');") +
		"  const counts = () => {}, submitStep = () => 'end', step = (f) => f.id;\n" +
		uiLines(t, js, "    const render = () => {", "    const render = () => {") +
		"  return { at, keep, N, inc, leftOut, render };\n}\n" + `
const ok = (c, m) => { if (!c) { console.log(m); process.exit(1); } };
const f = (id, o = {}) => ({ id, status: 'verified', in_diff: true, severity: 'medium', ...o });
const fs = () => [f('f1', { outcome: 'posted', selected: true }), f('f2', { selected: true }), f('f3')];

// prism posted f1 and left f2 out; a person saved edits here before (E exists): it still opens on the outcome
let p = page({ id: 'r', status: 'done', submitted: { auto: true }, findings: fs() }, { sel: {} }, new Map(), false);
ok(p.at === p.N, 'a settled review should open on its outcome, at ' + p.at);

// held for a person: the first undecided finding
p = page({ id: 'r', status: 'done', manual: true, findings: fs() }, { sel: { f1: true } }, new Map(), false);
ok(p.at === 1, 'a held review should open on its first undecided finding, at ' + p.at);

// the one-page view shows the last step but keeps (and never overwrites) the step view's finding
const at = new Map([['r', 'f2']]);
p = page({ id: 'r', status: 'done', manual: true, findings: fs() }, { sel: {} }, at, true);
ok(p.at === p.N && p.keep === 1, 'the one-page view should keep finding 2, keep ' + p.keep);
p.render();
ok(at.get('r') === 'f2', 'the one-page view wrote ' + at.get('r') + ' over the step view’s place');
p = page({ id: 'r', status: 'done', manual: true, findings: fs() }, { sel: {} }, at, false);
ok(p.at === 1, 'the step view should come back to finding 2, at ' + p.at);
p.render();
ok(at.get('r') === 'f2', 'the step view should remember its finding');

// prism posts its own selection: a tick left in this browser doesn't change what the page says it posts
const auto = { id: 'r', status: 'done', findings: fs() };
ok(page(auto, { sel: { f2: false } }, new Map(), true).inc(auto.findings[1]), 'prism posting: the browser tick should not count');
const held = { id: 'r', status: 'done', manual: true, findings: fs() };
ok(!page(held, { sel: { f2: false } }, new Map(), true).inc(held.findings[1]), 'held for a person: the tick should count');

// "In the review summary" only for what summaryEntry carries
const lo = page(auto, { sel: {} }, new Map(), false).leftOut;
ok(lo(f('a')) === 'Not posted by this review', 'verified in the diff: ' + lo(f('a')));
ok(lo(f('b', { in_diff: false })) === 'In the review summary', 'verified outside the diff: ' + lo(f('b', { in_diff: false })));
ok(lo(f('c', { status: 'uncertain' })) === 'In the review summary', 'uncertain medium');
ok(lo(f('d', { carried_from: 'old', outcome: 'posted' })) === 'Posted on GitHub by an earlier review', 'carried over');
ok(lo(f('e', { status: 'skipped' })) === 'Not posted: only verified findings are posted', 'skipped');
`
	runNode(t, script)
}

// A redraw (a sync, a posted comment) puts the page back where it was only once the last step is drawn: that step
// comes in after ME_P, and scrolling sooner stops short on the shorter page. A switch of view doesn't restore it.
func TestUIReloadReviewScrollsAfterTheLastStep(t *testing.T) {
	js := readUI(t, "app.js")
	i := strings.Index(js, "async function reloadReview(")
	if i < 0 {
		t.Fatal("reloadReview not found in app.js")
	}
	fn := js[i : i+strings.Index(js[i:], "\n}\n")+3]
	script := `
let NAV = 1, cleanup = () => {}, current = null, log = [];
const app = {}, scrollY = 900, enc = encodeURIComponent, $ = () => null, toast = (m) => log.push('toast ' + m);
const refreshing = (el, p) => p, api = async () => ({ id: 'r1' });
const scrollTo = (x, y) => log.push('scroll ' + y);
function renderReview(x, tab, showAt) { log.push('render'); return new Promise((res) => setTimeout(() => { log.push('drawn'); res(); }, 5)); }
` + fn + `
(async () => {
  await reloadReview({ id: 'r1' });
  if (log.join() !== 'render,drawn,scroll 900') { console.log('redraw:', log.join()); process.exit(1); }
  log = [];
  await reloadReview({ id: 'r1' }, 'findings', 'Switching…', true);
  if (log.join() !== 'render,drawn') { console.log('switch:', log.join()); process.exit(1); }
})();
`
	runNode(t, script)
}

// In the one-page view a finding's card is scrolled to with its own scroll-margin-top (the sticky tabs), once:
// adding the header offset again left it ~100px too low.
func TestUIOnePageGoScrollsOnce(t *testing.T) {
	js := readUI(t, "app.js")
	if css := readUI(t, "style.css"); !strings.Contains(css, ".cmt, .tri-card { scroll-margin-top: calc(var(--top) + 48px); }") {
		t.Fatal("style.css: .cmt should keep its scroll-margin-top under the sticky tabs")
	}
	script := `
const TOP = 48, log = [], N = 2, listView = true, items = [{ id: 'f1' }, { id: 'f2' }], pane = {}, CSS = { escape: (s) => s };
const box = { getBoundingClientRect: () => ({ top: 2000 }) }, scrollY = 0;
const $ = (sel) => (sel === '#c-f2' ? { scrollIntoView: (o) => log.push('card ' + o.block) } : null);
const scrollTo = (x, y) => log.push('to ' + y), scrollBy = () => log.push('by'), render = async () => {};
let at = N;
const top = TOP + 41 + 8;
` + uiLines(t, js, "    const toStep = () =>", "await render(); toStep(); };") + `
(async () => {
  await go(1); await go(N);
  if (log.join() !== 'card start,to ' + (2000 - top)) { console.log(log.join()); process.exit(1); }
})();
`
	runNode(t, script)
}

// The wiring the node tests can't reach: D opens Bypass (on a card and on a step) and the shortcuts say so; a
// read-only review's cards have no Include box; and posting draws the one-page cards again.
func TestUIReviewPageWiring(t *testing.T) {
	js := readUI(t, "app.js")
	for _, want := range []string{
		`else if (e.key === 'd') { const b = $('.cmt-foot [data-k="bypass"]', card);`, // the card's Bypass button
		`bypassBtn('data-k="bypass"')`,
		`d: 'bypass' }[e.key]`, // the step view
		`[['D'], 'Bypass']`, `[['D'], 'Bypass it']`,
		"await reloadReview(r, curTab);\n          say('Review posted');",         // a person posted: drawn again as the server has it
		"if (x.submitted) { refreshSummary(); reloadReview(r, curTab); return; }", // prism finished posting
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js is missing %q", want)
		}
	}
	if strings.Contains(js, "'.cmt-foot .lnk'") || strings.Contains(js, "[['D'], 'Dismiss']") {
		t.Error("D still points at the old Dismiss link")
	}
	cmt := uiLines(t, js, "    const incCtl = ", "Add to summary'}</label>`;")
	if s, c := strings.Index(cmt, ": settledView ?"), strings.Index(cmt, `<input type="checkbox"`); s < 0 || s > c {
		t.Error("a read-only (settled) review's cards should get a label before the Include checkbox")
	}
}

// A bypass note says what this bypass did on the pull request: a thread prism resolved earlier (its own concession)
// isn't credited to the bypass, and a merged pull request's "didn't reply" text stays visible. A comment prism already
// withdrew is not offered Bypass.
func TestUIBypassNoteSaysWhatTheBypassDid(t *testing.T) {
	js := readUI(t, "app.js")
	script := uiLines(t, js, "const esc = (s) =>", "const esc = (s) =>") +
		"const inline = (s) => s, agoHTML = () => 'now';\n" +
		uiLines(t, js, "  const setAside = (f) =>", "  const setAside = (f) =>") +
		uiLines(t, js, "  const resolvedNote = (f) =>", "  const bypassable = (f) =>") + `
const ok = (c, m) => { if (!c) { console.log(m); process.exit(1); } };
const said = 'the pull request was merged, so prism didn’t reply on it';
// accepted on a merged pull request whose thread prism resolved earlier
let f = { outcome: 'posted', accepted: true, talk: { resolved: true }, bypassed: { reason: 'Accepted risk: fine', by: 'Adam Admin', said } };
let n = bypassNote(f);
ok(!n.includes('thread resolved'), 'an earlier resolve is credited to the bypass: ' + n);
ok(n.includes('didn’t reply'), 'the merged pull request note is hidden: ' + n);
// the bypass itself replied and resolved: said once, no second "thread resolved"
f.bypassed.said = 'prism replied in the comment’s thread and resolved it';
n = bypassNote(f);
ok(n.includes('replied in the comment’s thread and resolved it') && !n.includes('thread resolved ·') && !n.includes('Accepted, thread resolved'), 'resolved by the bypass: ' + n);
// withdrawn from the chat (no bypass) with its thread resolved: still says so
ok(bypassWhat({ outcome: 'conceded', talk: { resolved: true } }) === 'Posted, then withdrawn, thread resolved', 'chat withdraw');
// Bypass is offered on open findings only
ok(bypassable({ outcome: 'posted' }), 'a posted finding can be bypassed');
ok(!bypassable({ outcome: 'conceded' }), 'a withdrawn comment must not offer Bypass');
ok(!bypassable({ outcome: 'posted', accepted: true }), 'a set-aside finding must not offer Bypass');
`
	runNode(t, script)
}

// The banner follows the server without a reload: a page change reads /api/me again (not twice within 10 s), and a
// pause schedules a read just after its end, which clears it.
func TestUIHealthBannerFollowsTheServer(t *testing.T) {
	js := readUI(t, "app.js")
	script := uiLines(t, js, "const esc = (s) =>", "const esc = (s) =>") +
		uiLines(t, js, "const plural = (n, w) =>", "const plural = (n, w) =>") +
		uiLines(t, js, "const cap = (s) =>", "const cap = (s) =>") + `
const modelOK = () => true, provLabel = () => 'Claude Code', SIGNIN = false;
const h = { hidden: true, href: '', innerHTML: '', title: '' }, $ = () => h;
const timers = []; let calls = 0, answer = {};
const setTimeout = (f, ms) => { timers.push({ f, ms }); return timers.length; }, clearTimeout = () => {}, setInterval = () => {};
const document = { hidden: false, addEventListener: () => {} };
const api = () => { calls++; return Promise.resolve(answer); };
` + uiLines(t, js, "function paintHealth(me) {", "document.addEventListener('visibilitychange'") + `
const ok = (c, m) => { if (!c) { console.log(m); process.exit(1); } };
const tick = () => new Promise((r) => setImmediate(r));
(async () => {
  refreshHealth(); // right after the page loaded: /api/me was just read
  ok(calls === 0, 'read twice at load');
  answer = { github_ok: true, admin: true, problems: { paused: 'Anthropic API usage limit reached', until: new Date(Date.now() + 45000).toISOString() } };
  HEALTH_AT = 0; refreshHealth(); await tick(); // a page change later on
  ok(calls === 1 && !h.hidden && h.innerHTML.includes('Paused: Anthropic API usage limit reached'), 'the pause did not show: ' + h.innerHTML);
  refreshHealth(); await tick();
  ok(calls === 1, 'read again within 10 s of a page change');
  const end = timers[timers.length - 1];
  ok(end && end.ms > 45000 && end.ms < 50000, 'no read scheduled after the pause: ' + JSON.stringify(end));
  answer = { github_ok: true, admin: true, problems: {} };
  end.f(); await tick();
  ok(calls === 2 && h.hidden, 'the pause did not clear after its end: ' + h.innerHTML);
})();
`
	runNode(t, script)
}

// A review continued in another one isn't Failed, and a finished review whose post needs a person isn't Posting.
func TestUIStatusOfContinuedAndStuckReviews(t *testing.T) {
	js := readUI(t, "app.js")
	script := uiLines(t, js, "const personPosts = (r) =>", "const postStuck = (r) =>") +
		uiLines(t, js, "const recoveryKey = (rc) =>", "const statusKey = (r) =>") + `
const editsKey = (id) => 'e:' + id, localStorage = { getItem: () => null };
const ok = (c, m) => { if (!c) { console.log(m); process.exit(1); } };
ok(statusKey({ status: 'error', resumed_by: 'r2' }) === 'continued', 'a continued review shows as ' + statusKey({ status: 'error', resumed_by: 'r2' }));
ok(statusKey({ status: 'error' }) === 'failed', 'a failed review');
const stuck = { status: 'done', recovery: { state: 'needs_attention', reason: 'crash_loop' } };
ok(statusKey(stuck) === 'attention' && postStuck(stuck), 'a post that needs a person shows as ' + statusKey(stuck));
ok(!postStuck({ status: 'done', recovery: { state: 'retrying' } }), 'a retried post is still posting');
ok(statusKey({ status: 'done' }) === 'posting', 'a finished review prism is posting');
`
	runNode(t, script)
}
