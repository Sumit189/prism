package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeClaudeOnPath puts an executable named claude on PATH, so checkClaude finds one; claudeProbe answers for it.
func fakeClaudeOnPath(t *testing.T, probe func(args ...string) ([]byte, error)) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	old := claudeProbe
	claudeProbe = func(_ context.Context, args ...string) ([]byte, error) { return probe(args...) }
	t.Cleanup(func() { claudeProbe = old })
}

// The Claude step's check: found, the version, and whether the CLI is signed in, as `claude auth status` says.
func TestSetupClaudeCheck(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	fakeClaudeOnPath(t, func(args ...string) ([]byte, error) {
		switch strings.Join(args, " ") {
		case "--version":
			return []byte("2.1.345 (Claude Code)\n"), nil
		case "auth status --json":
			return []byte(`{"loggedIn": true, "authMethod": "claude.ai", "email": "ana@acme.test", "subscriptionType": "team"}`), nil
		}
		return nil, fmt.Errorf("unexpected %v", args)
	})
	c := jsonOf(t, do(t, h, "GET", "/api/setup/claude", "", tok))
	if c["found"] != true || c["version"] != "2.1.345" || c["logged_in"] != true || c["method"] != "claude.ai" || c["account"] != "ana@acme.test" || c["plan"] != "team" || c["source"] != "cli" {
		t.Fatalf("signed in: %v", c)
	}

	// signed out: the CLI exits non-zero and still prints its status
	fakeClaudeOnPath(t, func(args ...string) ([]byte, error) {
		if args[0] == "--version" {
			return []byte("2.1.345 (Claude Code)"), nil
		}
		return []byte(`{"loggedIn": false}`), fmt.Errorf("exit status 1")
	})
	if c := jsonOf(t, do(t, h, "GET", "/api/setup/claude", "", tok)); c["found"] != true || c["logged_in"] != false {
		t.Fatalf("signed out: %v", c)
	}
	// an older CLI without `auth status`: unknown, not "signed out"
	fakeClaudeOnPath(t, func(args ...string) ([]byte, error) {
		if args[0] == "--version" {
			return []byte("1.0.3 (Claude Code)"), nil
		}
		return []byte("error: unknown command 'auth'"), fmt.Errorf("exit status 1")
	})
	if c := jsonOf(t, do(t, h, "GET", "/api/setup/claude", "", tok)); c["found"] != true || c["version"] != "1.0.3" || c["logged_in"] != nil {
		t.Fatalf("older CLI: %v", c)
	}
	// not installed
	t.Setenv("PATH", t.TempDir())
	if c := jsonOf(t, do(t, h, "GET", "/api/setup/claude", "", tok)); c["found"] != false || c["version"] != nil {
		t.Fatalf("not installed: %v", c)
	}
}

// Without a GitHub App prism isn't connected to GitHub, whatever tokens the environment holds: it never reads
// GH_TOKEN, GITHUB_TOKEN or PRISM_GITHUB_TOKEN, asks GitHub nothing, and says to create and install its App.
func TestNoAppNotConnected(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	oldC, oldT := githubConnected, appTokenFor
	githubConnected, appTokenFor = appConnected, installTokenFor // the real ones, not the suite's stand-in
	t.Cleanup(func() { githubConnected, appTokenFor = oldC, oldT })
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		w.Write([]byte(`{"login":"ana"}`))
	}))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old })
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "PRISM_GITHUB_TOKEN"} {
		t.Setenv(k, "ghp_ambient_never_used")
	}

	if githubConnected() || !githubOff() || callWord() != "" {
		t.Fatal("connected without an App")
	}
	if _, err := newGH().tokenFor("repos/acme/api/pulls", nil); !isNoGitHub(err) {
		t.Errorf("a token without an App: %v", err)
	}
	if err := newGH().do("GET", "repos/acme/api/pulls", nil, nil); !isNoGitHub(err) {
		t.Errorf("a request without an App: %v", err)
	}
	if env := strings.Join(gitAuthEnvNow(), "\n"); strings.Contains(env, "extraheader") || strings.Contains(env, "ambient") {
		t.Errorf("git credentials without an App: %s", env)
	}
	me := jsonOf(t, do(t, h, "GET", "/api/me", "", tok))
	if me["github_ok"] != false || me["github_source"] != "" || me["call_word"] != "" || !strings.Contains(fmt.Sprint(me["github_error"]), "create and install prism's GitHub App") {
		t.Fatalf("me: %v", me)
	}
	for _, p := range []string{"/api/setup/github", "/api/setup/github/repos"} {
		if w := do(t, h, "GET", p, "", tok); w.Code != 412 || !strings.Contains(w.Body.String(), "GitHub App") {
			t.Errorf("%s: %d %s", p, w.Code, w.Body)
		}
	}
	// the token routes are gone
	for _, p := range []string{"/api/settings/github-token", "/api/settings/github-account", "/api/settings/github-mode"} {
		if w := do(t, h, "PUT", p, `{"token":"ghp_x","mode":"token"}`, tok); w.Code == 200 {
			t.Errorf("%s still answers", p)
		}
	}
	if asked != 0 {
		t.Errorf("asked GitHub %d times without an App", asked)
	}
	if b := do(t, h, "GET", "/api/me", "", tok).Body.String(); strings.Contains(b, "ambient") {
		t.Error("/api/me shows an environment token")
	}
}
