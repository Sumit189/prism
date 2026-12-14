package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// depsLine is a parsed dependency as the table below spells it: "eco name@version", "!" for private, "~" approximate.
func depsLine(d Dep) string {
	s := d.Eco + " " + d.Name + "@" + d.Version
	if d.Private != "" {
		s += " !"
	}
	if d.Approx {
		s += " ~"
	}
	return s
}

func TestParseLockfilesPerEcosystem(t *testing.T) {
	private := []string{"github.com/acme", "com.acme:*", "acme/*"}
	cases := map[string][]string{
		"go.mod": {"Go golang.org/x/net@0.7.0", "Go github.com/acme/internal@1.2.0 !", "Go example.com/local@0.0.0 !", "Go golang.org/x/text@0.3.7",
			"Go stdlib@1.22.0 ~", "Go toolchain@1.22.0 ~"},
		".github/workflows/ci.yml": {"GitHub Actions actions/checkout@4 ~", "GitHub Actions tj-actions/changed-files@45.0.7", "GitHub Actions actions/setup-go@5.0.1",
			"GitHub Actions github/codeql-action@3.24.0", "GitHub Actions docker/login-action@3.2.0", "GitHub Actions acme/private-action@1.2.3 !",
			"GitHub Actions org/shared@2.1.0"},
		"action.yml": {"GitHub Actions actions/cache@3.3.1"},
		"package-lock.json": {"npm @acme/secret@2.0.0 !", "npm qs@6.5.2", "npm gitdep@git+ssh://git@github.com/acme/gitdep.git#abc !",
			"npm lodash@4.17.20"},
		"yarn.lock":                {"npm @babel/core@7.12.3", "npm minimist@1.2.5", "npm private-pkg@1.0.0 !"},
		"pnpm-lock.yaml":           {"npm axios@0.21.0", "npm @types/node@20.1.0", "npm secret@1.0.0 !"},
		"requirements.txt":         {"PyPI requests@2.19.0", "PyPI Django@3.2.1"},
		"requirements-private.txt": {"PyPI requests@2.19.0 !"},
		"poetry.lock":              {"PyPI urllib3@1.26.4", "PyPI acme-internal@0.1.0 !"},
		"uv.lock":                  {"PyPI jinja2@2.11.2", "PyPI gitpkg@1.0.0 !"},
		"Pipfile.lock":             {"PyPI acme-lib@1.0 !", "PyPI pyyaml@5.3"},
		"pom.xml":                  {"Maven org.apache.logging.log4j:log4j-core@2.14.1", "Maven com.acme:secret@1.0 !"},
		"gradle.lockfile":          {"Maven org.springframework:spring-core@5.3.0"},
		"Cargo.lock":               {"crates.io smallvec@1.6.0", "crates.io gitcrate@0.2.0 !"},
		"Gemfile.lock":             {"RubyGems gitgem@0.1.0 !", "RubyGems nokogiri@1.13.0", "RubyGems rack@2.2.3", "RubyGems acme-gem@1.0.0 !"},
		"composer.lock":            {"Packagist guzzlehttp/guzzle@7.4.0", "Packagist acme/private@1.0.0 !"},
		"packages.lock.json":       {"NuGet Newtonsoft.Json@12.0.1", "NuGet System.Text.Encodings.Web@4.5.0"},
		"app.csproj":               {"NuGet Newtonsoft.Json@12.0.1"},
		"package.json":             {"npm lodash@4.17.20 ~", "npm react@18.2.0"},
	}
	for name, want := range cases {
		b, err := os.ReadFile(filepath.Join("testdata", "advisories", name))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, d := range parseDepFile(name, b, private) {
			got = append(got, depsLine(d))
			if d.Line <= 0 && name != "requirements-private.txt" {
				t.Errorf("%s: %s has no line", name, depsLine(d))
			}
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s:\n got  %v\n want %v", name, got, want)
		}
	}
	// a replace by another module queries that module at its version; a local replacement is private
	gm := parseDepFile("go.mod", []byte("module x\nrequire github.com/old/lib v1.0.0\nreplace github.com/old/lib => github.com/new/lib v1.5.0\n"), nil)
	if len(gm) != 1 || gm[0].Name != "github.com/new/lib" || gm[0].Version != "1.5.0" || !gm[0].Direct {
		t.Errorf("replace: %+v", gm)
	}
	// pnpm: only what follows the name says where a package comes from; "git" in a name is not a git dependency
	pn := parseDepFile("pnpm-lock.yaml", []byte("packages:\n\n  hosted-git-info@2.8.9:\n    resolution: {integrity: sha512-a}\n\n"+
		"  /simple-git@3.19.0:\n    resolution: {integrity: sha512-b}\n\n  mylib@1.0.0(git+https://x):\n    resolution: {integrity: sha512-c}\n"), nil)
	var pnl []string
	for _, d := range pn {
		pnl = append(pnl, depsLine(d))
	}
	if want := []string{"npm hosted-git-info@2.8.9", "npm simple-git@3.19.0", "npm mylib@1.0.0 !"}; !slices.Equal(pnl, want) {
		t.Errorf("pnpm names with git: %v, want %v", pnl, want)
	}
	// yarn: an npm alias is the package it names; a yarn berry workspace is the project itself, not a dependency
	yl := parseDepFile("yarn.lock", []byte("\"str-old@npm:string-width@^4.2.0\":\n  version \"4.2.3\"\n  resolution: \"string-width@npm:4.2.3\"\n\n"+
		"\"@x/y@npm:@scope/real@^1.0.0\":\n  version \"1.0.0\"\n\n"+
		"\"my-app@workspace:.\":\n  version: 0.0.0-use.local\n  resolution: \"my-app@workspace:.\"\n"), nil)
	var yll []string
	for _, d := range yl {
		yll = append(yll, depsLine(d))
	}
	if want := []string{"npm string-width@4.2.3", "npm @scope/real@1.0.0"}; !slices.Equal(yll, want) {
		t.Errorf("yarn aliases and workspaces: %v, want %v", yll, want)
	}
	// a lockfile's line points at its entry
	b, _ := os.ReadFile(filepath.Join("testdata", "advisories", "package-lock.json"))
	for _, d := range parseDepFile("package-lock.json", b, nil) {
		if d.Name == "lodash" && !strings.Contains(strings.Split(string(b), "\n")[d.Line-1], "node_modules/lodash") {
			t.Errorf("lodash line %d", d.Line)
		}
	}
}

func TestPrivatePackagePatterns(t *testing.T) {
	cases := []struct {
		eco, name, pat string
		want           bool
	}{
		{"Go", "github.com/acme/lib/v2", "github.com/acme", true},
		{"Go", "github.com/acmex/lib", "github.com/acme", false},
		{"Go", "git.corp.example.com/x/y", "*.corp.example.com", true},
		{"Go", "golang.org/x/net", "github.com/*", false},
		{"npm", "@acme/ui", "@acme/*", true},
		{"npm", "@acmeco/ui", "@acme/*", false},
		{"Maven", "com.acme:core", "com.acme:*", true},
		{"PyPI", "Acme-Tools", "acme-*", true},
	}
	for _, c := range cases {
		if got := privatePackage(c.eco, c.name, []string{c.pat}); got != c.want {
			t.Errorf("%s %s ~ %s = %v", c.eco, c.name, c.pat, got)
		}
	}
	t.Setenv("GOPRIVATE", "corp.example.com")
	if ps := privatePatterns(); !slices.Contains(ps, "corp.example.com") {
		t.Errorf("GOPRIVATE not read: %v", ps)
	}
}

// A Go module under an account the GitHub App is installed on is private by default: never sent to OSV.dev.
func TestInstalledAccountsGoModulesPrivate(t *testing.T) {
	testHome(t)
	updateSettings(func(s *Settings) {
		s.GitHubApp.Installations = []ghInstallation{{ID: 1, Account: "Acme"}, {ID: 2, Account: "gone", Suspended: true}}
	})
	ps := privatePatterns()
	for name, want := range map[string]bool{
		"github.com/acme/billing/v2": true, "github.com/Acme/lib": true, "github.com/acmex/lib": false,
		"github.com/gone/lib": false, "golang.org/x/net": false,
	} {
		if got := privatePackage("Go", name, ps); got != want {
			t.Errorf("%s private = %v, want %v (patterns %v)", name, got, want, ps)
		}
	}
	src := []byte("module example.com/app\n\ngo 1.22\n\nrequire (\n\tgithub.com/acme/billing v1.2.0\n\tgolang.org/x/net v0.30.0\n)\n")
	deps := parseDepFile("go.mod", src, ps)
	if len(deps) < 2 {
		t.Fatalf("go.mod deps: %+v", deps)
	}
	for _, d := range deps {
		if (d.Name == "github.com/acme/billing") != (d.Private != "") {
			t.Errorf("%s private %q", d.Name, d.Private)
		}
	}
}

func TestManifestCoveredByLockfile(t *testing.T) {
	files := []string{"package.json", "package-lock.json", "web/package.json", "api/app.csproj", "svc/app.csproj", "svc/packages.lock.json", "tools/pom.xml"}
	for p, want := range map[string]bool{"package.json": true, "web/package.json": true, "api/app.csproj": false, "svc/app.csproj": true} {
		fp, _ := depFileParser(p)
		if got := manifestCovered(p, fp.eco, files); got != want {
			t.Errorf("%s covered = %v", p, got)
		}
	}
	if depSkipDir("web/node_modules/x/package.json") == false || depSkipDir("web/package.json") {
		t.Error("node_modules must be skipped, the project's own folders not")
	}
}

func TestCVSSAndSeverity(t *testing.T) {
	for vec, want := range map[string]float64{
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H": 9.8,
		"CVSS:3.1/AV:N/AC:H/PR:N/UI:N/S:U/C:H/I:H/A:H": 8.1,
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:C/C:H/I:H/A:H": 10,
		"CVSS:3.1/AV:N/AC:H/PR:N/UI:N/S:U/C:N/I:N/A:H": 5.9,
		"CVSS:3.1/AV:N/AC:L/PR:L/UI:N/S:C/C:L/I:L/A:N": 6.4,
		"CVSS:3.0/AV:L/AC:L/PR:N/UI:R/S:U/C:N/I:N/A:N": 0,
	} {
		if got, ok := cvss3Score(vec); !ok || got != want {
			t.Errorf("%s = %v (%v), want %v", vec, got, ok, want)
		}
	}
	if _, ok := cvss3Score("CVSS:4.0/AV:N/AC:L/AT:N"); ok {
		t.Error("a CVSS 4 vector is not scored by the 3.x formula")
	}
	rec := func(js string) *OSVVuln { return mustVuln(t, js) }
	if s, sc, rated := severityOf([]*OSVVuln{rec(`{"id":"GHSA-1","database_specific":{"severity":"MODERATE"},"severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}]}`)}); s != "medium" || sc != 9.8 || !rated {
		t.Errorf("GitHub's rating wins: %s %v", s, sc)
	}
	if s, _, _ := severityOf([]*OSVVuln{rec(`{"id":"X-1","severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}]}`)}); s != "critical" {
		t.Errorf("CVSS 9.8 = %s", s)
	}
	if s, _, _ := severityOf([]*OSVVuln{rec(`{"id":"RUSTSEC-1","affected":[{"package":{"ecosystem":"crates.io","name":"x"},"ecosystem_specific":{"severity":"high"}}]}`)}); s != "high" {
		t.Errorf("an ecosystem's own rating: %s", s)
	}
	if s, _, rated := severityOf([]*OSVVuln{rec(`{"id":"GO-2023-1"}`)}); s != "medium" || rated {
		t.Errorf("unrated: %s %v", s, rated)
	}
	if prismSeverity("critical") != "high" || prismSeverity("low") != "low" {
		t.Error("prism's findings have no critical")
	}
}

func TestVersionsAndFixes(t *testing.T) {
	for _, c := range [][3]string{{"4.17.20", "4.17.21", "<"}, {"1.0.0-rc1", "1.0.0", "<"}, {"v1.2.10", "1.2.9", ">"}, {"2.0", "2.0.0", "="}, {"0.7.0", "0.17.0", "<"}, {"1.13.0", "1.13.0.rc1", ">"}} {
		got := cmpVersion(c[0], c[1])
		want := map[string]int{"<": -1, "=": 0, ">": 1}[c[2]]
		if got != want {
			t.Errorf("cmp(%s, %s) = %d", c[0], c[1], got)
		}
	}
	v := mustVuln(t, `{"id":"GHSA-x","affected":[{"package":{"ecosystem":"npm","name":"lodash"},"ranges":[
		{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"4.17.19"},{"introduced":"4.17.20"},{"fixed":"4.17.21"}]}]}]}`)
	fix, text := fixFor("4.17.20", v.Affected[0].Ranges)
	if fix != "4.17.21" || text != ">= 4.17.20, < 4.17.21" {
		t.Errorf("fix %q range %q", fix, text)
	}
	fix, text = fixFor("4.17.10", v.Affected[0].Ranges)
	if fix != "4.17.19" || text != "< 4.17.19" {
		t.Errorf("first range: fix %q range %q", fix, text)
	}
}

func TestGroupAdvisoriesJoinsAliases(t *testing.T) {
	d := Dep{Eco: "Go", Name: "golang.org/x/net", Version: "0.7.0"}
	g := groupAdvisories(d, []*OSVVuln{
		mustVuln(t, `{"id":"GO-2023-1571","aliases":["CVE-2022-41723","GHSA-vvpx-j8f3-3w6h"],"summary":"Denial of service via crafted HTTP/2 stream","affected":[{"package":{"ecosystem":"Go","name":"golang.org/x/net"},
			"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"0.7.0"}]}],"ecosystem_specific":{"imports":[{"path":"golang.org/x/net/http2","symbols":["Server.ServeConn"]}]}}]}`),
		mustVuln(t, `{"id":"GHSA-vvpx-j8f3-3w6h","aliases":["CVE-2022-41723"],"summary":"Uncontrolled Resource Consumption","database_specific":{"severity":"HIGH"},
			"affected":[{"package":{"ecosystem":"Go","name":"golang.org/x/net"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"0.7.0"}]}]}]}`),
		mustVuln(t, `{"id":"GO-2024-2","summary":"Another","affected":[{"package":{"ecosystem":"Go","name":"golang.org/x/net"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"0.23.0"}]}]}]}`),
	})
	if len(g) != 2 {
		t.Fatalf("groups: %d", len(g))
	}
	a := g[0]
	if a.ID != "GHSA-vvpx-j8f3-3w6h" || a.Severity != "high" || !slices.Contains(a.Aliases, "GO-2023-1571") || !slices.Contains(a.Aliases, "CVE-2022-41723") ||
		len(a.Imports) != 1 || a.Imports[0].Path != "golang.org/x/net/http2" || a.Link != "https://github.com/advisories/GHSA-vvpx-j8f3-3w6h" {
		t.Errorf("joined advisory: %+v", a)
	}
	if g[1].ID != "GO-2024-2" || g[1].Fixed != "0.23.0" || g[1].Rated {
		t.Errorf("second: %+v", g[1])
	}
}

func TestAdvisoriesCommand(t *testing.T) {
	testHome(t)
	useTestApp(t, "prism-bot")
	for body, want := range map[string]bool{"@prism-bot advisories": true, "hey @prism-bot, advisories?": true, "@prism-bot vulnerabilities please": true,
		"@prism-bot review": false, "`@prism-bot advisories`": false, "> @prism-bot advisories": false, "page@prism-bot advisories": false} {
		if got := advisoriesCommand(body); got != want {
			t.Errorf("%q = %v", body, got)
		}
	}
}

func TestGoToolchainAndActionsFiles(t *testing.T) {
	for _, c := range []struct {
		src, want string
		line      int
	}{
		{"module x\n\ngo 1.22.1\n\ntoolchain go1.23.4\n", "1.23.4 exact", 5},
		{"module x\ngo 1.21.3\n", "1.21.3 approx", 2},
		{"module x\ngo 1.21rc2\n", "1.21.0-rc.2 approx", 2},
		{"module x\n", "", 0},
	} {
		var got string
		var line int
		for _, d := range parseDepFile("go.mod", []byte(c.src), nil) {
			if d.Name == "stdlib" {
				got, line = d.Version+map[bool]string{true: " approx", false: " exact"}[d.Approx], d.Line
			}
		}
		if got != c.want || line != c.line {
			t.Errorf("%q: %q at %d, want %q at %d", c.src, got, line, c.want, c.line)
		}
	}
	for p, want := range map[string]bool{".github/workflows/ci.yml": true, ".github/workflows/x/ci.yml": false, "action.yaml": true, "sub/action.yml": true,
		"ci.yml": false, ".github/dependabot.yml": false} {
		if fp, ok := depFileParser(p); ok != want || ok && fp.eco != "GitHub Actions" {
			t.Errorf("%s: %v %+v", p, ok, fp)
		}
	}
}
