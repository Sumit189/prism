package main

// Security advisories, part one: which dependencies a repository has, at which exact versions, read from its
// lockfiles (and from manifests where an ecosystem has none). No model, no network. Lockfiles are preferred: they say
// the version that is installed; a package.json range is read only when no npm lockfile covers it, as the lowest
// version the range allows, and marked approximate.
//
// Privacy: a dependency resolved from somewhere other than the ecosystem's public registry (a private npm registry,
// a git or path dependency, a Go module replaced by a local path, a gem from a private source...) is marked Private
// with the reason, and never sent to OSV.dev; so is any package matching the admin's private patterns
// (Settings.AdvisoryPrivate, GOPRIVATE-style) or the server's own GOPRIVATE, and any Go module under
// github.com/<account> for an account prism's GitHub App is installed on (its modules are likely private).

import (
	"bufio"
	"encoding/json"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Dep is one dependency at one version, where it was read.
type Dep struct {
	Eco     string `json:"ecosystem"` // OSV's spelling: Go, npm, PyPI, Maven, crates.io, RubyGems, Packagist, NuGet, GitHub Actions
	Name    string `json:"name"`
	Version string `json:"version"`
	Path    string `json:"path"`
	Line    int    `json:"line,omitempty"`
	Direct  bool   `json:"direct,omitempty"`  // declared by the project itself (a manifest, or a top-level lockfile entry)
	Approx  bool   `json:"approx,omitempty"`  // the lowest version a range allows (a manifest, go.mod's go line), or a moving tag (v4)
	Private string `json:"private,omitempty"` // why it is never sent to OSV.dev ("" = a public registry's package)
}

func (d Dep) key() string { return d.Eco + "|" + d.Name + "|" + d.Version }

// pkgID is the package without its version, as advisories are kept per repository: "npm:lodash".
func (d Dep) pkgID() string { return d.Eco + ":" + d.Name }

// depParser reads one kind of file. lock: it gives exact versions (the manifest of the same ecosystem beside it, or
// above it, is then not read).
type depParser struct {
	eco   string
	lock  bool
	parse func(p string, src []byte) []Dep
}

// depFileParser says which parser reads the file at path p; ok false when it isn't a dependency file.
func depFileParser(p string) (depParser, bool) {
	base := path.Base(p)
	switch {
	case base == "go.mod":
		return depParser{"Go", true, parseGoMod}, true
	case base == "package-lock.json" || base == "npm-shrinkwrap.json":
		return depParser{"npm", true, parsePackageLock}, true
	case base == "yarn.lock":
		return depParser{"npm", true, parseYarnLock}, true
	case base == "pnpm-lock.yaml":
		return depParser{"npm", true, parsePnpmLock}, true
	case base == "package.json":
		return depParser{"npm", false, parsePackageJSON}, true
	case strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt"):
		return depParser{"PyPI", true, parseRequirements}, true
	case base == "poetry.lock":
		return depParser{"PyPI", true, parsePoetryLock}, true
	case base == "uv.lock":
		return depParser{"PyPI", true, parseUvLock}, true
	case base == "Pipfile.lock":
		return depParser{"PyPI", true, parsePipfileLock}, true
	case base == "pom.xml":
		return depParser{"Maven", true, parsePom}, true
	case base == "gradle.lockfile" || strings.HasSuffix(base, ".lockfile") && strings.Contains(p, "gradle"):
		return depParser{"Maven", true, parseGradleLock}, true
	case base == "Cargo.lock":
		return depParser{"crates.io", true, parseCargoLock}, true
	case base == "Gemfile.lock":
		return depParser{"RubyGems", true, parseGemfileLock}, true
	case base == "composer.lock":
		return depParser{"Packagist", true, parseComposerLock}, true
	case base == "packages.lock.json":
		return depParser{"NuGet", true, parseNugetLock}, true
	case strings.HasSuffix(base, ".csproj") || strings.HasSuffix(base, ".fsproj") || strings.HasSuffix(base, ".vbproj"):
		return depParser{"NuGet", false, parseCsproj}, true
	case (strings.HasPrefix(p, ".github/workflows/") && path.Dir(p) == ".github/workflows" || base == "action.yml" || base == "action.yaml") &&
		(strings.HasSuffix(base, ".yml") || strings.HasSuffix(base, ".yaml")):
		return depParser{"GitHub Actions", true, parseWorkflow}, true
	}
	return depParser{}, false
}

// depSkipDir: folders whose dependency files are someone else's (vendored code, installed packages) or test data.
func depSkipDir(p string) bool {
	for _, seg := range strings.Split(path.Dir(p), "/") {
		switch seg {
		case "node_modules", "vendor", "third_party", "testdata", "fixtures", "__fixtures__", ".git", "bower_components", "site-packages", ".venv", "venv":
			return true
		}
	}
	return false
}

// manifestCovered: a manifest (package.json, *.csproj) whose versions a lockfile of the same ecosystem says exactly,
// in its folder or a folder above it (npm, yarn and pnpm workspaces keep one lockfile at the root). files is every
// dependency file of the tree.
func manifestCovered(p string, eco string, files []string) bool {
	dir := path.Dir(p)
	for _, f := range files {
		fp, ok := depFileParser(f)
		if !ok || !fp.lock || fp.eco != eco {
			continue
		}
		fd := path.Dir(f)
		if fd == dir || fd == "." || strings.HasPrefix(dir+"/", fd+"/") {
			if eco == "NuGet" && fd != dir { // packages.lock.json is per project
				continue
			}
			return true
		}
	}
	return false
}

// parseDepFile reads one dependency file, marks what must stay private, and drops what it can't name exactly.
func parseDepFile(p string, src []byte, private []string) []Dep {
	fp, ok := depFileParser(p)
	if !ok || len(src) > 32<<20 {
		return nil
	}
	var out []Dep
	for _, d := range fp.parse(p, src) {
		d.Name, d.Version = strings.TrimSpace(d.Name), strings.TrimSpace(d.Version)
		if d.Name == "" || d.Version == "" {
			continue
		}
		d.Eco, d.Path = fp.eco, p
		if d.Private == "" && privatePackage(d.Eco, d.Name, private) {
			d.Private = "matches a private package pattern"
		}
		out = append(out, d)
	}
	return out
}

// lineIndex finds the line a needle is first on, from a starting offset; it keeps looking forward, so repeated
// names in a lockfile land on their own entries. It counts lines as it moves (never from the start again), and all
// its searching together reads at most a few times the text: a lockfile of one huge line can't make it quadratic. A
// needle it can't afford to look for has no line (0).
type lineIndex struct {
	text     string
	at, line int // the cursor, and the newlines before it
	budget   int // bytes it may still scan
	started  bool
}

func (li *lineIndex) find(needle string) int {
	if needle == "" {
		return 0
	}
	if !li.started {
		li.budget, li.started = 4*len(li.text)+1<<16, true
	}
	if li.budget <= 0 {
		return 0
	}
	rest := li.text[li.at:]
	if i := strings.Index(rest, needle); i >= 0 {
		li.budget -= i + len(needle)
		li.line += strings.Count(rest[:i], "\n")
		li.at += i
		return li.line + 1
	}
	li.budget -= len(rest)
	// out of order (an entry before the cursor): looked for from the start while the budget lasts
	if li.budget < 2*li.at {
		return 0
	}
	li.budget -= 2 * li.at // the search, and counting the lines before what it finds
	if j := strings.Index(li.text[:min(len(li.text), li.at+len(needle)-1)], needle); j >= 0 {
		return strings.Count(li.text[:j], "\n") + 1
	}
	return 0
}

// ----- private packages and registries -----

// privatePatterns are the admin's patterns, the server's GOPRIVATE (comma-separated globs), and github.com/<account>
// for each account the GitHub App is installed on: the team's own Go modules are never named to OSV.dev.
func privatePatterns() []string {
	ps := slices.Clone(getSettings().AdvisoryPrivate)
	for _, p := range strings.Split(os.Getenv("GOPRIVATE"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			ps = append(ps, p)
		}
	}
	for _, in := range appInstallations() {
		if a := strings.TrimSpace(in.Account); a != "" && safeSegment(a) {
			ps = append(ps, "github.com/"+a)
		}
	}
	return ps
}

// privatePackage: name matches one of the patterns. For Go, GOPRIVATE's own rule: a glob matches the module path's
// leading elements ("github.com/prism" and "*.corp.example.com" cover everything under them). Elsewhere a glob over
// the whole name, where * matches anything ("@prism/*", "com.prism:*", "prism-*").
func privatePackage(eco, name string, patterns []string) bool {
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if eco == "Go" { // case ignored: GitHub's account names are, and a wider match only keeps more private
			elems := strings.Split(strings.ToLower(name), "/")
			p = strings.ToLower(strings.TrimSuffix(p, "/"))
			n := len(strings.Split(p, "/"))
			if n <= len(elems) {
				if ok, _ := path.Match(p, strings.Join(elems[:n], "/")); ok {
					return true
				}
			}
			continue
		}
		if globAll(strings.ToLower(p), strings.ToLower(name)) {
			return true
		}
	}
	return false
}

// globAll matches s against a pattern where * is any run of characters (slashes included) and ? one character.
func globAll(p, s string) bool {
	re := "^" + strings.NewReplacer(`\*`, ".*", `\?`, ".").Replace(regexp.QuoteMeta(p)) + "$"
	m, err := regexp.MatchString(re, s)
	return err == nil && m
}

var publicHosts = map[string]bool{
	"registry.npmjs.org": true, "registry.yarnpkg.com": true, "registry.npmjs.com": true,
	"pypi.org": true, "files.pythonhosted.org": true, "pypi.python.org": true,
	"rubygems.org": true, "index.rubygems.org": true,
	"packagist.org": true, "repo.packagist.org": true,
	"api.nuget.org": true, "www.nuget.org": true,
}

// publicURL: u is served by the ecosystem's public registry.
func publicURL(u string) bool {
	x, err := url.Parse(strings.TrimSpace(u))
	return err == nil && x.Scheme == "https" && publicHosts[strings.ToLower(x.Hostname())]
}

// ----- Go -----

var (
	goDirectiveRe = regexp.MustCompile(`^(go|toolchain)\s+(?:go)?(\d+\.\d+(?:\.\d+)?(?:rc\d+)?)\s*(?://.*)?$`)
	goReqLineRe   = regexp.MustCompile(`^\s*(\S+)\s+(v\S+)(\s*//\s*indirect)?`)
	goReplaceRe   = regexp.MustCompile(`^\s*(\S+)(?:\s+v\S+)?\s+=>\s+(\S+)(?:\s+(v\S+))?`)
)

// parseGoMod: every require (a go.mod since Go 1.17 lists the whole build list), with replace directives applied: a
// module replaced by a local folder is private, one replaced by another module is that module at its version.
func parseGoMod(p string, src []byte) []Dep {
	type req struct {
		name, ver string
		line      int
		indirect  bool
	}
	var reqs []req
	repl := map[string][3]string{} // old module -> new module, version, local path
	var goVer, toolVer string      // the go and toolchain directives
	goLine, toolLine := 0, 0
	block := ""
	sc := bufio.NewScanner(strings.NewReader(string(src)))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		l := sc.Text()
		t := strings.TrimSpace(l)
		switch {
		case block != "" && t == ")":
			block = ""
			continue
		case strings.HasPrefix(t, "require ("), strings.HasPrefix(t, "require("):
			block = "require"
			continue
		case strings.HasPrefix(t, "replace ("), strings.HasPrefix(t, "replace("):
			block = "replace"
			continue
		}
		if block == "" {
			if m := goDirectiveRe.FindStringSubmatch(t); m != nil {
				if m[1] == "go" {
					goVer, goLine = m[2], n
				} else {
					toolVer, toolLine = m[2], n
				}
				continue
			}
		}
		kind := block
		if kind == "" {
			if k, rest, ok := strings.Cut(t, " "); ok && (k == "require" || k == "replace") {
				kind, l = k, rest
			} else {
				continue
			}
		}
		switch kind {
		case "require":
			if m := goReqLineRe.FindStringSubmatch(l); m != nil {
				reqs = append(reqs, req{m[1], m[2], n, m[3] != ""})
			}
		case "replace":
			if m := goReplaceRe.FindStringSubmatch(l); m != nil {
				if strings.HasPrefix(m[2], ".") || strings.HasPrefix(m[2], "/") {
					repl[m[1]] = [3]string{"", "", m[2]}
				} else {
					repl[m[1]] = [3]string{m[2], m[3], ""}
				}
			}
		}
	}
	var out []Dep
	for _, r := range reqs {
		d := Dep{Name: r.name, Version: strings.TrimPrefix(r.ver, "v"), Line: r.line, Direct: !r.indirect}
		if rp, ok := repl[r.name]; ok {
			if rp[2] != "" {
				d.Private = "replaced by the local path " + rp[2]
			} else if rp[0] != "" {
				d.Name = rp[0]
				if rp[1] != "" {
					d.Version = strings.TrimPrefix(rp[1], "v")
				}
			}
		}
		out = append(out, d)
	}
	// the standard library and the go command: what the toolchain line asks for, else the go line's minimum (a newer
	// toolchain may build it: approximate). OSV's Go database files them as the modules "stdlib" and "toolchain".
	if v, line, approx := goToolchainVersion(goVer, toolVer, goLine, toolLine); v != "" {
		out = append(out, Dep{Name: "stdlib", Version: v, Line: line, Direct: true, Approx: approx},
			Dep{Name: "toolchain", Version: v, Line: line, Direct: true, Approx: approx})
	}
	return out
}

// goToolchainVersion: the Go version go.mod builds with, in OSV's spelling (go1.22.1 is 1.22.1; 1.21rc2 is
// 1.21.0-rc.2; a bare 1.20 is 1.20.0). The toolchain line wins; the go line is only the minimum.
func goToolchainVersion(goVer, toolVer string, goLine, toolLine int) (string, int, bool) {
	v, line, approx := toolVer, toolLine, false
	if v == "" {
		v, line, approx = goVer, goLine, true
	}
	if v == "" {
		return "", 0, false
	}
	rc := ""
	if i := strings.Index(v, "rc"); i > 0 {
		v, rc = v[:i], "-rc."+v[i+2:]
	}
	if strings.Count(v, ".") == 1 {
		v += ".0"
		approx = true
	}
	return v + rc, line, approx
}

// ----- GitHub Actions -----

var (
	actionUsesRe = regexp.MustCompile(`^\s*(?:-\s+)?uses:\s*['"]?([^@\s'"#]+)@([^\s'"#]+)['"]?\s*(?:#\s*(.*))?$`)
	actionVerRe  = regexp.MustCompile(`^v?(\d+(?:\.\d+){0,3})$`)
	actionTagRe  = regexp.MustCompile(`\bv?(\d+(?:\.\d+){1,3})\b`)
)

// parseWorkflow reads the actions a workflow or a composite action uses: "uses: owner/repo[/path]@ref". The version
// is the tag (v4.1.2); a moving major or minor tag (v4) is approximate; a commit SHA pin counts only with the
// version Dependabot and Renovate write after it ("@<sha> # v4.1.1"). Local actions (./x) and docker:// are skipped.
func parseWorkflow(p string, src []byte) []Dep {
	var out []Dep
	for i, l := range strings.Split(string(src), "\n") {
		m := actionUsesRe.FindStringSubmatch(l)
		if m == nil || strings.HasPrefix(m[1], ".") || strings.Contains(m[1], "://") {
			continue
		}
		parts := strings.Split(m[1], "/")
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			continue
		}
		d := Dep{Name: strings.ToLower(parts[0] + "/" + parts[1]), Line: i + 1, Direct: true} // GitHub's names ignore case
		if v := actionVerRe.FindStringSubmatch(m[2]); v != nil {
			d.Version, d.Approx = v[1], strings.Count(v[1], ".") < 2
		} else if c := actionTagRe.FindStringSubmatch(m[3]); c != nil && len(m[2]) >= 40 {
			d.Version = c[1]
		} else {
			continue // a branch, or a bare commit SHA: no version to check
		}
		out = append(out, d)
	}
	return out
}

// ----- npm -----

// npmVersionPrivate: a version that names a source instead of a registry version.
func npmVersionPrivate(v string) string {
	for _, p := range []string{"file:", "link:", "git", "github:", "http:", "https:", "workspace:", "portal:", "patch:"} {
		if strings.HasPrefix(v, p) {
			return "not from a registry (" + p + ")"
		}
	}
	return ""
}

func npmResolvedPrivate(resolved string) string {
	if resolved == "" {
		return ""
	}
	if why := npmVersionPrivate(resolved); why != "" && !strings.HasPrefix(resolved, "https:") {
		return why
	}
	if !publicURL(resolved) {
		return "resolved from a registry other than npm's public one"
	}
	return ""
}

func parsePackageLock(p string, src []byte) []Dep {
	var lf struct {
		Packages map[string]struct {
			Version  string `json:"version"`
			Resolved string `json:"resolved"`
			Link     bool   `json:"link"`
			Name     string `json:"name"`
		} `json:"packages"`
		Dependencies map[string]json.RawMessage `json:"dependencies"`
	}
	if json.Unmarshal(src, &lf) != nil {
		return nil
	}
	li := &lineIndex{text: string(src)}
	var out []Dep
	if len(lf.Packages) > 0 {
		for _, k := range sortedKeys(lf.Packages) {
			e := lf.Packages[k]
			i := strings.LastIndex(k, "node_modules/")
			if i < 0 || e.Link {
				continue // the root project, or a workspace folder
			}
			name := k[i+len("node_modules/"):]
			if e.Name != "" {
				name = e.Name
			}
			d := Dep{Name: name, Version: e.Version, Line: li.find(`"` + k + `"`), Direct: strings.Count(k, "node_modules/") == 1}
			if why := npmVersionPrivate(e.Version); why != "" {
				d.Private = why
			} else {
				d.Private = npmResolvedPrivate(e.Resolved)
			}
			out = append(out, d)
		}
		return out
	}
	// lockfile v1: nested dependencies
	var walk func(m map[string]json.RawMessage, top bool)
	walk = func(m map[string]json.RawMessage, top bool) {
		for _, name := range sortedKeys(m) {
			var e struct {
				Version      string                     `json:"version"`
				Resolved     string                     `json:"resolved"`
				Dependencies map[string]json.RawMessage `json:"dependencies"`
			}
			if json.Unmarshal(m[name], &e) != nil {
				continue
			}
			d := Dep{Name: name, Version: e.Version, Line: li.find(`"` + name + `": {`), Direct: top}
			if why := npmVersionPrivate(e.Version); why != "" {
				d.Private = why
			} else {
				d.Private = npmResolvedPrivate(e.Resolved)
			}
			out = append(out, d)
			walk(e.Dependencies, false)
		}
	}
	walk(lf.Dependencies, true)
	return out
}

// npmSpecName is the package name in "name@range" or "@scope/name@range".
func npmSpecName(spec string) string {
	spec = strings.Trim(strings.TrimSpace(spec), `"'`)
	if i := strings.LastIndex(spec, "@"); i > 0 {
		return spec[:i]
	}
	return spec
}

func parseYarnLock(p string, src []byte) []Dep {
	var out []Dep
	var cur *Dep
	flush := func() {
		if cur != nil && cur.Version != "" {
			out = append(out, *cur)
		}
		cur = nil
	}
	sc := bufio.NewScanner(strings.NewReader(string(src)))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		l := sc.Text()
		if strings.TrimSpace(l) == "" || strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		if !strings.HasPrefix(l, " ") { // an entry's header: "lodash@^4.17.0, lodash@^4.17.15":
			flush()
			h := strings.TrimSuffix(strings.TrimSpace(l), ":")
			if strings.HasPrefix(h, "__metadata") {
				continue
			}
			first, _, _ := strings.Cut(h, ",")
			spec := strings.Trim(strings.TrimSpace(first), `"`)
			cur = &Dep{Name: npmSpecName(spec), Line: n}
			if _, rng, ok := strings.Cut(strings.TrimPrefix(spec, "@"), "@"); ok {
				if strings.HasPrefix(rng, "workspace:") { // yarn berry: a workspace is the project itself
					cur = nil
					continue
				}
				if real, ok := strings.CutPrefix(rng, "npm:"); ok && strings.Contains(strings.TrimPrefix(real, "@"), "@") {
					// an alias, "x@npm:real@^1": the package is real
					cur.Name, rng = npmSpecName(real), real[strings.LastIndex(real, "@")+1:]
				}
				if why := npmVersionPrivate(strings.TrimPrefix(rng, "npm:")); why != "" {
					cur.Private = why
				}
			}
			continue
		}
		if cur == nil {
			continue
		}
		t := strings.TrimSpace(l)
		k, v, _ := strings.Cut(t, " ")
		k = strings.TrimSuffix(k, ":")
		v = strings.Trim(strings.TrimSpace(v), `"`)
		switch k {
		case "version":
			if strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "    ") {
				cur.Version = v
			}
		case "resolved":
			if cur.Private == "" {
				cur.Private = npmResolvedPrivate(v)
			}
		case "resolution": // yarn berry: "lodash@npm:4.17.21", or a workspace, patch, file, git source
			_, src, ok := strings.Cut(strings.TrimPrefix(v, "@"), "@")
			if ok && strings.HasPrefix(src, "workspace:") {
				cur = nil // the project itself
				continue
			}
			if ok && !strings.HasPrefix(src, "npm:") && cur.Private == "" {
				cur.Private = "not from a registry (" + strings.SplitN(src, ":", 2)[0] + ")"
			}
		}
	}
	flush()
	return out
}

var pnpmKeyRe = regexp.MustCompile(`^  ['"]?/?((?:@[^/@'"]+/)?[^/@'"(]+)[/@]([^/@'"(_:]+)`)

func parsePnpmLock(p string, src []byte) []Dep {
	var out []Dep
	in := false
	var cur *Dep
	flush := func() {
		if cur != nil {
			out = append(out, *cur)
		}
		cur = nil
	}
	sc := bufio.NewScanner(strings.NewReader(string(src)))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		l := sc.Text()
		if !strings.HasPrefix(l, " ") && strings.TrimSpace(l) != "" {
			flush()
			in = strings.TrimSpace(l) == "packages:"
			continue
		}
		if !in {
			continue
		}
		if strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "   ") {
			flush()
			key := strings.TrimSuffix(strings.TrimSpace(l), ":")
			m := pnpmKeyRe.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			cur = &Dep{Name: m[1], Version: m[2], Line: n}
			_, spec, _ := strings.Cut(key, m[1]) // what follows the name: hosted-git-info and simple-git are from npm
			for _, bad := range []string{"file:", "link:", "git", "http:", "https:", "tarball"} {
				if strings.Contains(spec, bad) {
					cur.Private = "not from a registry (" + strings.TrimSuffix(bad, ":") + ")"
				}
			}
			continue
		}
		if cur != nil && strings.Contains(l, "tarball:") {
			_, rest, _ := strings.Cut(l, "tarball:")
			u := strings.Trim(strings.TrimSpace(strings.TrimRight(strings.TrimSpace(rest), "}")), `'"`)
			if !publicURL(u) {
				cur.Private = "resolved from a tarball outside npm's public registry"
			}
		}
	}
	flush()
	return out
}

var npmExactRe = regexp.MustCompile(`^(=|v)?(\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?)$`)
var npmLowRe = regexp.MustCompile(`^(\^|~|>=)\s*(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)$`)

// parsePackageJSON is the fallback when no npm lockfile covers the folder: exact pins, and ^, ~ and >= ranges as the
// lowest version they allow (marked approximate).
func parsePackageJSON(p string, src []byte) []Dep {
	var pj map[string]json.RawMessage
	if json.Unmarshal(src, &pj) != nil {
		return nil
	}
	li := &lineIndex{text: string(src)}
	var out []Dep
	for _, sec := range []string{"dependencies", "devDependencies", "optionalDependencies"} {
		var m map[string]string
		if json.Unmarshal(pj[sec], &m) != nil {
			continue
		}
		for _, name := range sortedKeys(m) {
			v := strings.TrimSpace(m[name])
			d := Dep{Name: name, Line: li.find(`"` + name + `"`), Direct: true}
			switch {
			case npmVersionPrivate(v) != "" || strings.HasPrefix(v, "npm:"):
				continue
			case npmExactRe.MatchString(v):
				d.Version = npmExactRe.FindStringSubmatch(v)[2]
			case npmLowRe.MatchString(v):
				d.Version, d.Approx = npmLowRe.FindStringSubmatch(v)[2], true
			default:
				continue
			}
			out = append(out, d)
		}
	}
	return out
}

// ----- PyPI -----

var reqPinRe = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)\s*(?:\[[^\]]*\])?\s*===?\s*([A-Za-z0-9][A-Za-z0-9.+!_-]*)\s*(?:;.*)?$`)

// parseRequirements reads exact pins (name==1.2.3). An --index-url other than PyPI's makes the whole file private;
// editable, URL and path requirements are skipped.
func parseRequirements(p string, src []byte) []Dep {
	var out []Dep
	private := ""
	sc := bufio.NewScanner(strings.NewReader(string(src)))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		l := sc.Text()
		if i := strings.Index(l, " #"); i >= 0 {
			l = l[:i]
		}
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if strings.HasPrefix(l, "-") {
			f := strings.Fields(strings.ReplaceAll(l, "=", " "))
			if len(f) >= 2 && (f[0] == "--index-url" || f[0] == "-i") {
				u := strings.TrimRight(f[1], "/")
				if !publicURL(u) {
					private = "installed from a package index other than PyPI (" + f[0] + ")"
				}
			}
			continue
		}
		if strings.Contains(l, "://") || strings.Contains(l, " @ ") || strings.HasPrefix(l, ".") || strings.HasPrefix(l, "/") {
			continue
		}
		if m := reqPinRe.FindStringSubmatch(l); m != nil {
			out = append(out, Dep{Name: m[1], Version: m[2], Line: n, Direct: true})
		}
	}
	for i := range out {
		out[i].Private = private
	}
	return out
}

// tomlBlocks splits a TOML lockfile into its [[package]] blocks, each with its first line number.
func tomlBlocks(src []byte, header string) []struct {
	line int
	body string
} {
	var out []struct {
		line int
		body string
	}
	lines := strings.Split(string(src), "\n")
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != header {
			continue
		}
		j := i + 1
		for j < len(lines) && strings.TrimSpace(lines[j]) != header {
			j++
		}
		out = append(out, struct {
			line int
			body string
		}{i + 1, strings.Join(lines[i+1:j], "\n")})
		i = j - 1
	}
	return out
}

var (
	tomlStrRe  = func(k string) *regexp.Regexp { return regexp.MustCompile(`(?m)^` + k + `\s*=\s*["']([^"']*)["']`) }
	tomlName   = tomlStrRe("name")
	tomlVer    = tomlStrRe("version")
	tomlSource = regexp.MustCompile(`(?m)^source\s*=\s*(.+)$`)
	srcTypeRe  = tomlStrRe("type")
	srcURLRe   = tomlStrRe("url")
)

func tomlGet(re *regexp.Regexp, body string) string {
	if m := re.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

func parsePoetryLock(p string, src []byte) []Dep {
	var out []Dep
	for _, b := range tomlBlocks(src, "[[package]]") {
		d := Dep{Name: tomlGet(tomlName, b.body), Version: tomlGet(tomlVer, b.body), Line: b.line + 1}
		if i := strings.Index(b.body, "[package.source]"); i >= 0 {
			s := b.body[i:]
			typ, u := tomlGet(srcTypeRe, s), tomlGet(srcURLRe, s)
			if typ != "legacy" || !publicURL(u) {
				d.Private = "installed from a " + orDash(typ) + " source"
			}
		}
		out = append(out, d)
	}
	return out
}

func parseUvLock(p string, src []byte) []Dep {
	var out []Dep
	for _, b := range tomlBlocks(src, "[[package]]") {
		d := Dep{Name: tomlGet(tomlName, b.body), Version: tomlGet(tomlVer, b.body), Line: b.line + 1}
		s := tomlGet(tomlSource, b.body)
		switch {
		case strings.Contains(s, "editable") || strings.Contains(s, "virtual"):
			continue // the project itself
		case strings.Contains(s, "registry"):
			u := s[strings.Index(s, "registry"):]
			if q := strings.Index(u, `"`); q >= 0 {
				u = u[q+1:]
				if e := strings.Index(u, `"`); e >= 0 {
					u = u[:e]
				}
			}
			if !publicURL(u) {
				d.Private = "installed from a package index other than PyPI"
			}
		default:
			d.Private = "not from a registry (git, path or URL source)"
		}
		out = append(out, d)
	}
	return out
}

func parsePipfileLock(p string, src []byte) []Dep {
	var lf struct {
		Meta struct {
			Sources []struct {
				Name string `json:"name"`
				URL  string `json:"url"`
			} `json:"sources"`
		} `json:"_meta"`
		Default map[string]map[string]any `json:"default"`
		Develop map[string]map[string]any `json:"develop"`
	}
	if json.Unmarshal(src, &lf) != nil {
		return nil
	}
	public := map[string]bool{}
	for _, s := range lf.Meta.Sources {
		public[s.Name] = publicURL(strings.TrimRight(s.URL, "/"))
	}
	li := &lineIndex{text: string(src)}
	var out []Dep
	for _, sec := range []map[string]map[string]any{lf.Default, lf.Develop} {
		for _, name := range sortedKeys(sec) {
			e := sec[name]
			v, _ := e["version"].(string)
			d := Dep{Name: name, Version: strings.TrimLeft(v, "="), Line: li.find(`"` + name + `": {`), Direct: true}
			idx, _ := e["index"].(string)
			switch {
			case e["git"] != nil || e["path"] != nil || e["file"] != nil || e["editable"] != nil:
				d.Private = "not from a registry (git, path or file)"
			case idx != "" && !public[idx]:
				d.Private = "installed from the package index " + idx
			}
			out = append(out, d)
		}
	}
	return out
}

// ----- Maven -----

var (
	pomPropsRe   = regexp.MustCompile(`(?s)<properties>(.*?)</properties>`)
	pomPropRe    = regexp.MustCompile(`<([\w.-]+)>\s*([^<\s]+)\s*</[\w.-]+>`)
	pomVersionRe = regexp.MustCompile(`<version>\s*([^<\s]+)\s*</version>`)
	pomVarRe     = regexp.MustCompile(`\$\{([\w.-]+)\}`)
)

// parsePom reads dependencies with an explicit version (a property in the same pom is resolved); ranges and
// versions inherited from a parent or a BOM are not.
func parsePom(p string, src []byte) []Dep {
	text := string(src)
	props := map[string]string{}
	if m := pomPropsRe.FindStringSubmatch(text); m != nil {
		for _, pm := range pomPropRe.FindAllStringSubmatch(m[1], -1) {
			props[pm[1]] = pm[2]
		}
	}
	head := text
	if i := strings.Index(text, "<dependencies>"); i >= 0 {
		head = text[:i]
	}
	if i := strings.Index(head, "</parent>"); i >= 0 {
		head = head[i:]
	}
	if m := pomVersionRe.FindStringSubmatch(head); m != nil {
		props["project.version"] = m[1]
	}
	var out []Dep
	for _, d := range pomDepRe.FindAllStringSubmatchIndex(text, -1) {
		body := text[d[2]:d[3]]
		g, a, v := pomGroupRe.FindStringSubmatch(body), pomArtRe.FindStringSubmatch(body), pomVersionRe.FindStringSubmatch(body)
		if g == nil || a == nil || v == nil {
			continue
		}
		ver := pomVarRe.ReplaceAllStringFunc(v[1], func(s string) string {
			if x, ok := props[s[2:len(s)-1]]; ok {
				return x
			}
			return s
		})
		if strings.ContainsAny(ver, "$[](),") {
			continue
		}
		out = append(out, Dep{Name: g[1] + ":" + a[1], Version: ver, Line: strings.Count(text[:d[0]], "\n") + 1, Direct: true})
	}
	return out
}

func parseGradleLock(p string, src []byte) []Dep {
	var out []Dep
	for i, l := range strings.Split(string(src), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "empty=") {
			continue
		}
		coord, _, _ := strings.Cut(l, "=")
		parts := strings.Split(coord, ":")
		if len(parts) != 3 {
			continue
		}
		out = append(out, Dep{Name: parts[0] + ":" + parts[1], Version: parts[2], Line: i + 1})
	}
	return out
}

// ----- crates.io, RubyGems, Packagist, NuGet -----

func parseCargoLock(p string, src []byte) []Dep {
	var out []Dep
	for _, b := range tomlBlocks(src, "[[package]]") {
		s := strings.Trim(tomlGet(tomlSource, b.body), `"' `)
		d := Dep{Name: tomlGet(tomlName, b.body), Version: tomlGet(tomlVer, b.body), Line: b.line + 1}
		switch {
		case s == "":
			continue // a crate of this workspace
		case s == "registry+https://github.com/rust-lang/crates.io-index" || s == "sparse+https://index.crates.io/":
		default:
			d.Private = "not from crates.io (" + strings.SplitN(s, "+", 2)[0] + ")"
		}
		out = append(out, d)
	}
	return out
}

var gemSpecRe = regexp.MustCompile(`^    ([A-Za-z0-9][\w.-]*) \(([^)]+)\)\s*$`)

func parseGemfileLock(p string, src []byte) []Dep {
	var out []Dep
	section, remote := "", ""
	for i, l := range strings.Split(string(src), "\n") {
		if l != "" && !strings.HasPrefix(l, " ") {
			section, remote = strings.TrimSpace(l), ""
			continue
		}
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "remote:") && strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "   ") {
			remote = strings.TrimSpace(strings.TrimPrefix(t, "remote:"))
			continue
		}
		m := gemSpecRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		ver, _, _ := strings.Cut(m[2], "-") // "1.13.0-x86_64-linux": the platform goes
		d := Dep{Name: m[1], Version: ver, Line: i + 1}
		switch {
		case section == "GEM" && publicURL(strings.TrimRight(remote, "/")):
		case section == "GEM":
			d.Private = "from a gem source other than rubygems.org"
		case section == "GIT" || section == "PATH":
			d.Private = "not from a registry (" + strings.ToLower(section) + ")"
		default:
			continue
		}
		out = append(out, d)
	}
	return out
}

func parseComposerLock(p string, src []byte) []Dep {
	type pkg struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Dist    struct {
			Type string `json:"type"`
		} `json:"dist"`
		Notify string `json:"notification-url"`
	}
	var lf struct {
		Packages    []pkg `json:"packages"`
		PackagesDev []pkg `json:"packages-dev"`
	}
	if json.Unmarshal(src, &lf) != nil {
		return nil
	}
	li := &lineIndex{text: string(src)}
	var out []Dep
	for _, x := range append(lf.Packages, lf.PackagesDev...) {
		d := Dep{Name: x.Name, Version: strings.TrimPrefix(x.Version, "v"), Line: li.find(`"name": "` + x.Name + `"`)}
		switch {
		case x.Dist.Type == "path":
			d.Private = "not from a registry (path)"
		case !publicURL(strings.TrimRight(strings.TrimSuffix(strings.TrimRight(x.Notify, "/"), "/downloads"), "/")):
			d.Private = "not installed from packagist.org"
		}
		if strings.HasPrefix(x.Version, "dev-") {
			continue
		}
		out = append(out, d)
	}
	return out
}

func parseNugetLock(p string, src []byte) []Dep {
	var lf struct {
		Dependencies map[string]map[string]struct {
			Type     string `json:"type"`
			Resolved string `json:"resolved"`
		} `json:"dependencies"`
	}
	if json.Unmarshal(src, &lf) != nil {
		return nil
	}
	li := &lineIndex{text: string(src)}
	seen := map[string]bool{}
	var out []Dep
	for _, fw := range sortedKeys(lf.Dependencies) {
		for _, name := range sortedKeys(lf.Dependencies[fw]) {
			e := lf.Dependencies[fw][name]
			if e.Type == "Project" || seen[name+"@"+e.Resolved] {
				continue
			}
			seen[name+"@"+e.Resolved] = true
			out = append(out, Dep{Name: name, Version: e.Resolved, Line: li.find(`"` + name + `": {`), Direct: e.Type == "Direct"})
		}
	}
	return out
}

var csprojPkgRe = regexp.MustCompile(`<PackageReference\s+Include\s*=\s*"([\w.-]+)"\s+Version\s*=\s*"([^"]+)"`)
var nugetExactRe = regexp.MustCompile(`^\[?(\d+(?:\.\d+){1,3}(?:-[0-9A-Za-z.-]+)?)\]?$`)

func parseCsproj(p string, src []byte) []Dep {
	text := string(src)
	var out []Dep
	for _, m := range csprojPkgRe.FindAllStringSubmatchIndex(text, -1) {
		v := text[m[4]:m[5]]
		if !nugetExactRe.MatchString(v) {
			continue
		}
		out = append(out, Dep{Name: text[m[2]:m[3]], Version: nugetExactRe.FindStringSubmatch(v)[1], Line: strings.Count(text[:m[0]], "\n") + 1, Direct: true})
	}
	return out
}
