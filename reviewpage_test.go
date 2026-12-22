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
		uiLines(t, js, "  const onPR = (f) =>", "  const onPR = (f) =>") +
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
ok(lo(f('d', { carried_from: 'old', outcome: 'posted' })) === 'Posted by an earlier review', 'carried over');
ok(lo(f('e', { status: 'skipped' })) === 'Not posted: only verified findings are posted', 'skipped');
// found again: its comment is on the pull request from an earlier review, so it is never "Not posted"
const again = f('g', { status: 'skipped', verifier_reason: 'Already raised on this PR by an earlier prism review.' });
ok(lo(again) === 'On the pull request already: an earlier review posted this', 'found again: ' + lo(again));
`
	runNode(t, script)
	// the one-page view's card says it too, before the label a finding left out gets
	cmt := uiLines(t, js, "    const incCtl = ", "Add to summary'}</label>`;")
	if a, b := strings.Index(cmt, ": settledView && onPR(f) && !(r.submitted && wasPosted(f)) ?"), strings.Index(cmt, "Not posted"); a < 0 || a > b {
		t.Error("the card of a finding found again says Not posted")
	}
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
let NAV = 1, cleanup = () => {}, current = { id: 'r1' }, log = [];
const app = {}, scrollY = 900, enc = encodeURIComponent, $ = () => null, toast = (m) => log.push('toast ' + m);
const refreshing = (el, p) => p, api = async () => ({ id: 'r1' });
const scrollTo = (x, y) => log.push('scroll ' + y);
function renderReview(x, tab, showAt) { log.push('render'); current = { id: x.id }; return new Promise((res) => setTimeout(() => { log.push('drawn'); res(); }, 5)); }
` + fn + `
(async () => {
  await reloadReview({ id: 'r1' });
  if (log.join() !== 'render,drawn,scroll 900') { console.log('redraw:', log.join()); process.exit(1); }
  log = [];
  await reloadReview({ id: 'r1' }, 'findings', 'Switching…', true);
  if (log.join() !== 'render,drawn') { console.log('switch:', log.join()); process.exit(1); }
  // the person opened another page while a comment was being posted: the review isn't drawn over it
  for (const c of [null, { id: 'r2' }]) {
    log = []; current = c;
    if (await reloadReview({ id: 'r1' }) || log.length) { console.log('left:', log.join()); process.exit(1); }
  }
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

// What the pull request taught is a tab of its own, not a card above the tabs, and its link opens it.
func TestUILearningsTab(t *testing.T) {
	js := readUI(t, "app.js")
	head := uiLines(t, js, "  mount(reviewHeader(r) + continuedNote(r)", "  mount(reviewHeader(r) + continuedNote(r)")
	if strings.Contains(head, "learn") && strings.Contains(head, "rv-learned") {
		t.Error("the lessons are drawn above the tabs")
	}
	for _, want := range []string{"tabs.push(['learned', 'Learnings',", "panes.learned.innerHTML = learnedTab(r);", "(findings|files|explainer|learned)", "'1234'.indexOf(e.key)", "? `<button class=\"btn sm\" type=\"button\" id=\"gh-sync\""} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js is missing %q", want)
		}
	}
}

// The Repositories table fits a narrow window (a sidebar beside it at 900 wide): the post rate loses its bar, not its
// number, and the headings may wrap, so no column is pushed off the page.
func TestUIRepositoriesTableFitsNarrowWindows(t *testing.T) {
	if !strings.Contains(readUI(t, "app.js"), `<table class="tbl repo-t"><thead><tr><th>Repository</th>`) {
		t.Error("app.js: the Repositories table lacks its repo-t class")
	}
	css := readUI(t, "style.css")
	i := strings.Index(css, ".repo-t th { white-space: normal; }")
	if i < 0 || !strings.Contains(css[i:], ".repo-t .rate .bar { display: none; }") {
		t.Fatal("style.css: the Repositories table doesn't shrink on a narrow page")
	}
	if at := strings.LastIndex(css[:i], "@container (max-width: 860px) {"); at < 0 || strings.Contains(css[at:i], "\n}") {
		t.Error("style.css: the Repositories table should shrink by the page's width (@container), not always")
	}
}

// The outcome step of a posted review has one sticky bar: with a second one below it, "Post selected comments" stayed
// behind "← Back" until the end of the card.
func TestUIOutcomeStepHasOneActionBar(t *testing.T) {
	js := readUI(t, "app.js")
	step := uiLines(t, js, "    const submitStep = async () => {", "        </article>`;")
	if n := strings.Count(step, `class="tri-acts"`); n != 1 {
		t.Errorf("the outcome step has %d sticky bars, want 1", n)
	}
	if bar := step[strings.LastIndex(step, `class="tri-acts"`):]; !strings.Contains(bar, `id="go-more"`) || !strings.Contains(bar, "← Back") {
		t.Error("Back and Post selected comments should share the bar")
	}
}

// Post comment refused because the page is behind (the comment is on the pull request already, a teammate bypassed the
// finding): the review is drawn again, so the button goes. Another failure keeps the page, to press again.
func TestUIPostCommentRefusedRedrawsTheReview(t *testing.T) {
	script := `
let status = 409, drawn = 0;
const api = async () => { throw Object.assign(new Error('refused'), { status }); };
const reloadReview = async () => { drawn++; return true; };
const E = { more: { f1: true } }, rid = 'r1', r = { id: 'r1' }, curTab = 'findings';
const text = () => 'body', save = () => {}, toast = () => {}, plural = () => '', summaryStale = () => {};
` + uiLines(t, readUI(t, "app.js"), "  const postMore = async (fs) => {", "\n  };") + `
const ok = (c, m) => { if (!c) { console.log(m); process.exit(1); } };
(async () => {
  let said = '';
  await postMore([{ id: 'f1' }]).catch((e) => (said = e.message));
  ok(said === 'refused' && drawn === 1, 'a 409 should redraw and still say why: ' + said + ' ' + drawn);
  status = 502; said = '';
  await postMore([{ id: 'f1' }]).catch((e) => (said = e.message));
  ok(said === 'refused' && drawn === 1, 'a failed post should keep the page: ' + said + ' ' + drawn);
})();
`
	runNode(t, script)
}

// Post diagrams says where they go: prism's summary comment only for a review prism started (wantsSticky), and a
// comment of their own for one a person started.
func TestUIPostDiagramsHintSaysWhere(t *testing.T) {
	script := "const bar = (r) => { const canPost = true;\n" +
		uiLines(t, readUI(t, "app.js"), "  const postBar = !canPost ? '' : r.stale", "data-post-diagrams>") + `
return postBar; };
const ok = (c, m) => { if (!c) { console.log(m); process.exit(1); } };
const hand = bar({}), auto = bar({ trigger: { source: 'github' } });
ok(!hand.includes('summary comment') && hand.includes('in a comment of their own'), 'started by hand: ' + hand);
ok(auto.includes('in prism’s summary comment when it has one'), 'started by prism: ' + auto);
`
	runNode(t, script)
}

// A description edit can refute findings that were posted: their comments are still on the pull request, so the
// outcome step counts them as posted and lists them apart from what the verifier disproved before posting. The risk
// was judged against the old text, and says so.
func TestUIPostedFindingsRefutedLater(t *testing.T) {
	js := readUI(t, "app.js")
	script := uiLines(t, js, "const esc = (s) =>", "const esc = (s) =>") + uiLines(t, js, "const plural = (n, w) =>", "const plural = (n, w) =>") + `
const inline = (s) => s, lineRange = () => 'L1', who = '', none = undefined, closed = false, stuck = false, posting = false, post = [];
const why = 'Re-checked after the title or description was edited: the text no longer says so';
const step = (all, sub, edited) => {
  const r = { risk_before_edit: edited, findings: all, submitted: sub }, prClosed = () => false, closedNote = () => '', agoHTML = () => '';
` + uiLines(t, js, "  const wasPosted = (f) =>", "  const earlier = (f) =>") +
		uiLines(t, js, "    const refuted = r.findings.filter(", "    const refuted = r.findings.filter(") +
		uiLines(t, js, "    const dropped = r.findings.filter(", "    const riskThen = ") +
		uiLines(t, js, "      const onLines = ", "      const onLines = ") +
		uiLines(t, js, "      const lead = closed ?", "`, ${who}`}.`;") +
		"  return { lead, riskThen, html: `" + uiLines(t, js, "          ${dropped.length ?", "disproved by the verifier, not posted") + "` };\n};\n" + `
const ok = (c, m) => { if (!c) { console.log(m); process.exit(1); } };
const f = (id, o) => ({ id, title: 'T' + id, path: 'a.go', status: 'refuted', ...o });
const auto = { auto: true };
let s = step([f(1, { outcome: 'posted', verifier_reason: why }), f(2, { outcome: 'posted', verifier_reason: why }), f(3, {})], auto, true);
ok(s.lead === '2 comments posted on the changed lines by prism.', 'posted, then refuted: ' + s.lead);
ok(s.html.includes('2 posted, no longer apply') && s.html.includes('1 disproved by the verifier, not posted'), s.html);
ok(s.riskThen === ' at review time', 'the risk should say when it was judged: ' + s.riskThen);
s = step([f(3, {})], auto);
ok(s.lead === 'Only the summary was posted by prism.' && !s.html.includes('no longer appl') && s.riskThen === '', 'never posted: ' + s.lead + s.html);
// carried over: an earlier review posted it, so this one doesn't count it
s = step([f(4, { outcome: 'posted', carried_from: 'old', verifier_reason: why })], auto);
ok(s.lead === 'Only the summary was posted by prism.' && s.html.includes('1 posted, no longer applies'), 'carried over: ' + s.lead + s.html);
// left out of this post because another review's comment for it was there: on the pull request, but not from this one
s = step([f(5, { on_pr: true, verifier_reason: why })], auto);
// a later review carries the refuted finding, but judged its own risk against the new text
ok(s.riskThen === '', 'a risk judged after the edit: ' + s.riskThen);
ok(s.lead === 'Only the summary was posted by prism.' && s.html.includes('1 posted, no longer applies') && !s.html.includes('not posted'), 'posted by another review: ' + s.lead + s.html);
`
	runNode(t, script)
}

// A review that never posted (the pull request closed first) can hold a finding whose comment is on the pull request
// from an earlier one: its card and its step say so, never that prism is posting it.
func TestUIUnpostedReviewFindingOnThePR(t *testing.T) {
	js := readUI(t, "app.js")
	line := uiLines(t, js, `            : settledView ? `, `data-a="next">Next`)
	i, j := strings.Index(line, "${!r.submitted ?"), strings.Index(line, "}</p>")
	if i < 0 || j < i {
		t.Fatal("the step's line on where the finding is not found in app.js")
	}
	script := `
const esc = (s) => s, OUTCOME = {}, inSummary = () => false, earlier = () => false, setAside = () => false, canInc = () => true, canMore = () => false;
const postStuck = () => false, prClosed = (r) => !!r.pr_state, wasPosted = (f) => f.outcome === 'posted', inc = (f) => wasPosted(f) || !!f.selected;
const ALREADY = 'x', settledView = true, id = 'f1', moreBtn = () => '';
` + uiLines(t, js, "  const onPR = (f) =>", "  const onPR = (f) =>") +
		uiLines(t, js, "    const leftOut = (f) =>", "'Not posted: only verified findings are posted');") +
		"const step = (r, f) => `" + line[i:j+1] + "`;\nconst card = (r, f) => {\n" +
		uiLines(t, js, "    const incCtl = ", "Add to summary'}</label>`;") + `  return incCtl; };
const ok = (c, m) => { if (!c) { console.log(m); process.exit(1); } };
const on = { status: 'verified', in_diff: true, outcome: 'posted' }, off = { status: 'verified', in_diff: true, selected: true };
for (const r of [{ pr_state: 'closed' }, {}]) {
  ok(step(r, on) === 'On the pull request already: an earlier review posted this', 'step: ' + step(r, on));
  ok(card(r, on).includes('>On the pull request<'), 'card: ' + card(r, on));
}
ok(step({ pr_state: 'closed' }, off) === 'Not posted: the pull request was closed' && step({}, off) === 'prism is posting this', 'not on it: ' + step({}, off));
ok(card({ submitted: {} }, on).includes('>Posted<'), 'posted by this review: ' + card({ submitted: {} }, on));
`
	runNode(t, script)
}

// A page left open on a paused review looks again until prism continues it, then draws it once; it stops when the
// page is left.
func TestUIPausedReviewIsFollowed(t *testing.T) {
	js := readUI(t, "app.js")
	script := `
let NAV = 1, drawn = 0, sums = 0, tick, cleared = 0, now = { recovery: { state: 'paused', until: 'a' } };
const enc = encodeURIComponent, document = { hidden: false }, pane = { isConnected: true };
const setInterval = (f) => { tick = f; return 1; }, clearInterval = () => { cleared++; };
const api = async () => now, refreshSummary = () => { sums++; };
` + uiLines(t, js, "function followPaused(", "const FOLLOW_MS = 5000;") + `
const ok = (c, m) => { if (!c) { console.log(m); process.exit(1); } };
(async () => {
  const r = { id: 'r1', recovery: { state: 'paused', until: 'a' } };
  followPaused(pane, r, () => { drawn++; });
  await tick();
  ok(!drawn && !cleared, 'drawn again while still paused');
  now = { resumed_by: 'r2' };
  await tick();
  ok(drawn === 1 && sums === 1 && cleared === 1, 'not drawn once when it continued');
  followPaused(pane, r, () => { drawn++; });
  NAV++;
  await tick();
  ok(drawn === 1 && cleared === 2, 'still looking after the page was left');
})();
`
	runNode(t, script)
	if !strings.Contains(js, "if (rc && !r.resumed_by) followPaused(pane, r, () => reloadReview(r, curTab));") {
		t.Error("the paused view doesn't follow the review")
	}
}

// A review that carried on in another one says so, and never that it failed or to run it again; a failed one still does.
func TestUIContinuedReviewIsNotFailed(t *testing.T) {
	js := readUI(t, "app.js")
	script := `
const esc = (s) => String(s), enc = esc, cap = esc, num = esc, untilHTML = esc, STOPPED_BY_YOU = 'x', rerun = null, curTab = 'findings';
const recoveryLine = (rc) => 'Paused: ' + rc.message, banner = (k, h) => '[' + k + ']' + h, followed = [];
const followPaused = (p, r) => followed.push(r.id), reloadReview = () => {}, $ = (s) => (s === '#resume' ? null : { addEventListener() {} });
const draw = (r) => { const rid = r.id;
` + uiLines(t, js, "  const failedView = (pane) => {", "\n  };") + `
  const pane = {}; failedView(pane); return pane.innerHTML; };
const ok = (c, m) => { if (!c) { console.log(m); process.exit(1); } };
const limit = 'Claude usage limit reached: 5-hour limit';
for (const recovery of [undefined, { state: 'paused', message: 'limit' }]) {
  const h = draw({ id: 'a', error: limit, resumed_by: 'b', recovery });
  ok(h.includes('[info]<b>Continued in another review') && h.includes('#/reviews/b'), 'not said to have continued: ' + h);
  ok(!/Review failed|Run the review again|Paused|id="resume"/.test(h), 'still says it failed: ' + h);
}
ok(draw({ id: 'c', error: limit }).includes('Review failed'), 'a failed review');
ok(!followed.length, 'followed for nothing');
ok(draw({ id: 'd', error: limit, recovery: { state: 'paused', message: 'limit' } }).includes('Paused') && followed.join() === 'd', 'a paused review');
`
	runNode(t, script)
}
