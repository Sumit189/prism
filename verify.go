package main

// Verification: one independent Claude run per finding that survived the gates, with a lens and the
// reachability rules for its category, run by review() after the review pass(es).

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// verifyAll runs one independent verifier per finding (3 at a time). The first starts alone and the rest wait for its
// first event, so they can read the shared prompt prefix from cache instead of each writing it. Every verdict is
// checkpointed to review.json and verdicts.json.
func (r *Review) verifyAll(ctx context.Context, fs []*Finding, env GateEnv, base map[string]string, verdicts map[string][]Verdict) {
	r.emit(Event{Phase: "verify", Message: fmt.Sprintf("Verifying %d %s", len(fs), plural(len(fs), "finding", "findings")), Progress: &Progress{0, len(fs)}})
	saveVerdicts := func() {
		b, _ := json.MarshalIndent(verdicts, "", " ")
		os.WriteFile(filepath.Join(r.dir(), "verdicts.json"), b, privFile)
	}
	if len(fs) == 0 {
		if len(verdicts) > 0 {
			saveVerdicts()
		}
		return
	}
	var vmu sync.Mutex
	var savedAt time.Time                    // the review is checkpointed at most every verifySaveEvery, and once at the end
	vctx, stopAll := context.WithCancel(ctx) // a usage limit stops the remaining verifiers instead of failing each one
	defer stopAll()
	done := 0
	sem := make(chan struct{}, 3)
	first := make(chan struct{})
	var once sync.Once
	var wg sync.WaitGroup
	for i, f := range fs {
		if i == 1 {
			select {
			case <-first:
			case <-vctx.Done():
			}
		}
		if vctx.Err() != nil {
			if ctx.Err() == nil { // stopped by a usage limit: say so on the findings that were never sent
				for _, rest := range fs[i:] {
					r.mu.Lock()
					rest.Status, rest.VerifierReason = "uncertain", usageLimitNote
					r.mu.Unlock()
				}
			}
			break
		}
		wg.Add(1)
		go func(i int, f *Finding) {
			defer wg.Done()
			started := func() {}
			if i == 0 {
				started = func() { once.Do(func() { close(first) }) }
				defer started() // a verifier that fails before any event must not block the others
			}
			sem <- struct{}{}
			defer func() { <-sem }()
			if vctx.Err() != nil { // stopped while queued: no phantom run, no misleading "could not start claude"
				if ctx.Err() == nil {
					r.mu.Lock()
					f.Status, f.VerifierReason = "uncertain", usageLimitNote
					r.mu.Unlock()
				}
				return
			}
			votes := []Verdict{r.verifyOne(vctx, f, env, base, "", started)}
			if stopsEverything(votes[0].ErrorClass) {
				stopAll()
			}
			r.mu.Lock()
			trial := *f
			r.mu.Unlock()
			applyVerdict(&trial, votes, env)
			if env.Preset.secondVote(f.Severity) && votes[0].Error == "" && (trial.Status == "uncertain" || (trial.Confidence >= 0.4 && trial.Confidence <= 0.7)) {
				votes = append(votes, r.verifyOne(vctx, f, env, base, "REACHABILITY", nil))
				if stopsEverything(votes[1].ErrorClass) {
					stopAll()
				}
			}
			r.mu.Lock()
			applyVerdict(f, votes, env)
			status, title := f.Status, f.Title
			r.mu.Unlock()
			vmu.Lock()
			verdicts[verdictKey(f)] = votes
			done++
			n := done
			saveVerdicts() // every verdict: a resumed run skips what is in it
			if time.Since(savedAt) >= verifySaveEvery {
				r.save() // the review's checkpoint: not a write of the whole review per verdict
				savedAt = time.Now()
			}
			vmu.Unlock()
			r.emit(Event{Phase: "verify", Message: fmt.Sprintf("%s %s: %s", f.ID, status, title), Progress: &Progress{n, len(fs)}})
		}(i, f)
	}
	wg.Wait()
	r.save()
}

// verifySaveEvery is how often verifyAll checkpoints the review while it verifies.
const verifySaveEvery = 30 * time.Second

var lenses = map[string]string{
	"":             "Lens: DEFENSES. Look hardest for the guard, check or mitigation that would stop this failure.",
	"REACHABILITY": "Lens: REACHABILITY. Look hardest at whether a realistic input or caller reaches this line.",
}

// reachRules define the verifier's `reachable` check per kind of finding.
var reachRules = map[string]string{
	"default":         "the changed line runs on a realistic path (a real caller, request or job reaches it).",
	"confidentiality": "the sensitive value reaches the sink on a realistic path (a real caller, request or job), past every guard and redactor.",
	"flow":            "untrusted input (a request, webhook, queue message, LLM output or file) reaches the line.",
	"security":        "for a personal-data or secret leak: the sensitive value reaches the sink on a realistic path. For injection, auth or ownership: input an untrusted caller controls (request, webhook, queue message, LLM output, file) reaches the line.",
}

// publicSurface: a new or changed public entry point is reached through its own parameters. Without it, a confirmed
// SQL injection in a freshly exported function waits for "a caller", which usually lands in the next PR.
const publicSurface = " A function this PR adds or changes that is part of its module's public surface (exported, " +
	"registered as a route, handler or job, or a public method) is reached through its own parameters: callers pass " +
	"real input there. Give the export or registration line as the ref. A private helper nothing calls is not reached."

func (r *Review) verifyOne(ctx context.Context, f *Finding, env GateEnv, base map[string]string, lens string, started func()) Verdict {
	r.mu.Lock()
	// Plain text, not json.Marshal: HTML escaping turns `=>` into `=\u003e`, and the verifier judges suggestion_ok on it.
	var fb strings.Builder
	fmt.Fprintf(&fb, "title: %s\nlocation: %s:%s\nseverity: %s\ncategory: %s\n", f.Title, f.Path, lineRange(f), f.Severity, f.Category)
	if f.Repo != "" {
		fmt.Fprintf(&fb, "repo: %s\n", f.Repo)
	}
	fmt.Fprintf(&fb, "\n%s\n", strings.TrimSpace(f.Body))
	if f.Suggestion != "" {
		fmt.Fprintf(&fb, "\nSuggested replacement for lines %s:\n%s\n", lineRange(f), strings.Join(fenced("", strings.TrimRight(f.Suggestion, "\n")), "\n"))
	}
	if f.Flow != nil {
		enc := json.NewEncoder(&fb)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", " ")
		fb.WriteString("\nflow:\n")
		enc.Encode(f.Flow)
	}
	ev := ""
	for _, e := range f.Evidence {
		ev += fmt.Sprintf("- %s:%d%s `%s`\n", e.Path, e.Line, map[bool]string{true: " (base side, removed by this PR)", false: ""}[e.Side == "base"], e.Code)
	}
	vars := maps.Clone(base)
	vars["finding"] = strings.TrimRight(fb.String(), "\n")
	vars["hunk"] = hunkContext(env.Read(f.Path), f.Line, 20, env.Added[f.Path])
	vars["evidence"] = orNone(ev)
	vars["gate_notes"] = orNone(f.gateNote)
	vars["lens"] = lenses[lens]
	vars["flow_checklist"] = ""
	if f.Flow != nil {
		vars["flow_checklist"] = flowChecklist
	}
	reach := reachRules["default"]
	switch {
	case f.Flow != nil && f.Flow.Family == "confidentiality":
		reach = reachRules["confidentiality"]
	case f.Flow != nil:
		reach = reachRules["flow"]
	case f.Category == "security": // a personal-data leak has no attacker: judging it by the injection rule would make it unverifiable
		reach = reachRules["security"]
	}
	vars["reachable_rule"] = reach + publicSurface
	// Repo instructions and the catalog are ~42k chars that a bug, data or reliability verifier doesn't use; dropping
	// them cuts its prompt from ~12k to ~2.5k tokens. Convention-like findings need the rule they cite, and security
	// verifiers keep the team's house rules (the costliest miss).
	if !noiseCats[f.Category] && f.Category != "security" {
		vars["instructions"] = "(not needed for this finding)"
	}
	if f.Flow == nil && f.Category != "security" {
		vars["catalog"] = "(not needed for this finding)"
	}
	id := f.ID
	if lens != "" {
		id += "-" + strings.ToLower(lens)
	}
	r.mu.Unlock()
	var v Verdict
	vProv, vModel := verifierRoute(env.Preset.verifyModel(f)) // a second opinion may run on another provider
	st := &RunStats{Pass: "verify", FindingID: id, Model: resolveModelFor(cmpOr(vProv, activeProvider()), vModel)}
	err := runModel(ctx, ModelRun{Prompt: withTeamNotes(fill(prompt("verify.md"), vars), vars), Schema: verdictSchema, Dir: env.Tree, AddDirs: append([]string{base["ctx"]}, relatedDirsOf(env)...),
		Provider: vProv, Model: vModel, Effort: env.Preset.VerifyEffort, MaxTurns: 15, MaxBudgetUSD: env.Preset.VerifyBudget, Timeout: 10 * time.Minute,
		Log: filepath.Join(r.dir(), "run-verify-"+id+".jsonl"), Started: started, Stats: st,
		Activity: func(a string) { r.emit(Event{Phase: "verify", Agent: "verify " + f.ID, Activity: a}) }}, &v)
	r.addRun(st, err)
	if err != nil {
		v = Verdict{Error: err.Error(), ErrorClass: errClass(err)}
	}
	v.Lens = lens
	return v
}

// hunkContext is the warm start: the code ±n lines around the anchor, "+" marking lines this PR added.
func hunkContext(lines []string, line, n int, added map[int]bool) string {
	if len(lines) == 0 {
		return "(file not in the checkout)"
	}
	var b strings.Builder
	for i := max(1, line-n); i <= min(len(lines), line+n); i++ {
		mark := " "
		if added[i] {
			mark = "+"
		}
		l := lines[i-1]
		if len(l) > 300 { // a minified or generated line must not flood the prompt
			l = strings.ToValidUTF8(l[:300], "") + "…"
		}
		fmt.Fprintf(&b, "%5d%s %s\n", i, mark, l)
	}
	return b.String()
}

const flowChecklist = `## Data-flow checklist (this finding claims a source -> sink path)

For each consecutive pair (source -> hop1 -> ... -> sink):
  a. Does the value actually move? Same variable, argument position, return, property, closure. A variable re-assigned from something else breaks the chain.
  b. Is the branch feasible together with the previous ones? Watch for mutually exclusive conditions and early returns.
  c. Is there a check, redactor, type conversion (Number(), Boolean(), .length, hashing) or field pick between them? Compare against the catalog's sanitizers and what they cover. A string redactor does nothing for an object.
Then:
  d. Source: is the data really the claimed class (real personal or sensitive data, not an id or enum)? Read the model or field definition.
  e. Sink: does it really leave the trust boundary? Log level enabled in prod, transport destination, third-party vs internal host, a catalog allow entry.
  f. Does the PR change cause the flow (a new hop, a new sink, a removed sanitizer)?
A broken edge means reachable is "no". Fill ` + "`flow`" + `: broken_at = index of the first broken step (-1 if none), wrong_end = which end the claim or the catalog got wrong, catalog_note = what the catalog should say.
`
