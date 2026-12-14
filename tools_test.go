package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sandboxFixture: a checkout with a file, a nested dir, a secret outside it, and links pointing out.
func sandboxFixture(t *testing.T) (root, outside string) {
	t.Helper()
	base := t.TempDir()
	root, outside = filepath.Join(base, "repo"), filepath.Join(base, "outside")
	for _, d := range []string{root, outside, filepath.Join(root, "src"), filepath.Join(root, ".git"), filepath.Join(root, ".github", "workflows")} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(root, "src", "a.go"), []byte("package a\n\nfunc Secret() string { return \"x\" }\n// TODO fix\n"), 0o644)
	os.WriteFile(filepath.Join(root, "README.md"), []byte("hello\n"), 0o644)
	os.WriteFile(filepath.Join(root, ".git", "config"), []byte("[core]\nTODO in git\n"), 0o644)
	os.WriteFile(filepath.Join(root, ".github", "workflows", "ci.yml"), []byte("on: push\n"), 0o644)
	os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("TOPSECRET TODO\n"), 0o644)
	os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "link-out.txt"))
	os.Symlink(outside, filepath.Join(root, "dir-out"))
	os.Symlink("src/a.go", filepath.Join(root, "link-in.go"))
	return root, outside
}

func callTool(t *testing.T, s *sandbox, name string, in map[string]any) (string, error) {
	t.Helper()
	b, _ := json.Marshal(in)
	return s.call(context.Background(), name, b)
}

// The read tools never leave the run's directories: .., absolute paths elsewhere, and links out are refused.
func TestSandboxEscapes(t *testing.T) {
	root, outside := sandboxFixture(t)
	s, err := newSandbox(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../outside/secret.txt", filepath.Join(outside, "secret.txt"), "link-out.txt", "dir-out/secret.txt",
		"src/../../outside/secret.txt", "/etc/passwd", "~/.ssh/id_rsa", root + "/../outside/secret.txt"} {
		out, err := callTool(t, s, "Read", map[string]any{"file_path": p})
		if err == nil || strings.Contains(out, "TOPSECRET") {
			t.Errorf("Read %s: escaped (%q, %v)", p, out, err)
		}
	}
	for _, tool := range []string{"Grep", "Glob", "LS"} {
		for _, p := range []string{"..", outside, "dir-out"} {
			in := map[string]any{"path": p, "pattern": "TODO"}
			if tool == "Glob" {
				in["pattern"] = "**/*"
			}
			out, err := callTool(t, s, tool, in)
			if err == nil || strings.Contains(out, "secret") {
				t.Errorf("%s in %s: escaped (%q, %v)", tool, p, out, err)
			}
		}
	}
	// a search of the whole checkout doesn't follow the links out, and skips .git
	for _, rg := range []bool{true, false} {
		if !rg {
			old := rgPath
			rgPath = func() string { return "" }
			t.Cleanup(func() { rgPath = old })
		}
		out, err := callTool(t, s, "Grep", map[string]any{"pattern": "TODO", "output_mode": "content"})
		if err != nil || strings.Contains(out, "TOPSECRET") || strings.Contains(out, "git") || !strings.Contains(out, "src/a.go:4:// TODO fix") {
			t.Errorf("grep (rg=%v): %q %v", rg, out, err)
		}
	}
	if out, _ := callTool(t, s, "Glob", map[string]any{"pattern": "**/*.txt"}); strings.Contains(out, "secret") {
		t.Errorf("glob followed a link out: %q", out)
	}
	// a link inside the checkout to a file inside it is fine; an absolute path inside the root is fine
	if out, err := callTool(t, s, "Read", map[string]any{"file_path": "link-in.go"}); err != nil || !strings.Contains(out, "package a") {
		t.Errorf("link inside: %q %v", out, err)
	}
	if out, err := callTool(t, s, "Read", map[string]any{"file_path": filepath.Join(root, "src", "a.go"), "offset": 3, "limit": 1}); err != nil || !strings.Contains(out, "     3\tfunc Secret()") || strings.Contains(out, "package") {
		t.Errorf("read offset: %q %v", out, err)
	}
	if out, _ := callTool(t, s, "LS", map[string]any{}); !strings.Contains(out, "src/") || !strings.Contains(out, "dir-out (link)") {
		t.Errorf("ls: %q", out)
	}
	if out, _ := callTool(t, s, "Glob", map[string]any{"pattern": "src/*.go"}); strings.TrimSpace(out) != "src/a.go" {
		t.Errorf("glob: %q", out)
	}
	// there are no write tools, and .git is never read
	if _, err := callTool(t, s, "Write", map[string]any{"file_path": "x.txt", "content": "x"}); err == nil {
		t.Error("a run wrote")
	}
	for _, p := range []string{".git/config", filepath.Join(root, ".git", "config"), "src/../.git/config"} {
		if out, err := callTool(t, s, "Read", map[string]any{"file_path": p}); err == nil || strings.Contains(out, "core") {
			t.Errorf("read %s: %q", p, out)
		}
	}
	if _, err := callTool(t, s, "LS", map[string]any{"path": ".git"}); err == nil {
		t.Error("listed .git")
	}
	if _, err := callTool(t, s, "Bash", map[string]any{"command": "id"}); err == nil {
		t.Error("an unknown tool ran")
	}
}

// Huge and binary files are refused, long output is cut.
func TestSandboxLimits(t *testing.T) {
	root, _ := sandboxFixture(t)
	big := make([]byte, maxReadBytes+1)
	for i := range big {
		big[i] = 'a'
	}
	os.WriteFile(filepath.Join(root, "huge.txt"), big, 0o644)
	os.WriteFile(filepath.Join(root, "img.png"), []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), 0o644)
	var many strings.Builder
	for i := 0; i < 5000; i++ {
		many.WriteString("line of text that is long enough to add up quickly when repeated many many times\n")
	}
	os.WriteFile(filepath.Join(root, "long.txt"), []byte(many.String()), 0o644)
	s, _ := newSandbox(root, nil)
	if _, err := callTool(t, s, "Read", map[string]any{"file_path": "huge.txt"}); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("huge: %v", err)
	}
	if _, err := callTool(t, s, "Read", map[string]any{"file_path": "img.png"}); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Errorf("binary: %v", err)
	}
	out, err := callTool(t, s, "Read", map[string]any{"file_path": "long.txt"})
	if err != nil || len(out) > maxToolOutput+200 || !strings.Contains(out, "offset=") {
		t.Errorf("long read: %d bytes, %v", len(out), err)
	}
	if _, err := callTool(t, s, "Read", map[string]any{"file_path": "src"}); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Errorf("dir: %v", err)
	}
	// a search matching every line: read until there is more than it shows, then stopped; still says there is more
	if rgPath() != "" {
		lines, err := s.ripgrep(context.Background(), rgPath(), "line", filepath.Join(root, "long.txt"), "", false, "content")
		if err != nil || len(lines) > 4*maxMatches+1 || len(lines) < maxMatches {
			t.Errorf("rg stopped at %d lines, %v", len(lines), err)
		}
	}
	if out, err := callTool(t, s, "Grep", map[string]any{"pattern": "line", "path": "long.txt", "output_mode": "content"}); err != nil || len(out) > maxToolOutput+200 || !strings.Contains(out, "more not shown") {
		t.Errorf("long grep: %d bytes, %v", len(out), err)
	}
}

func TestGlobRegexp(t *testing.T) {
	for _, c := range []struct {
		g, p string
		ok   bool
	}{{"**/*.go", "a/b/c.go", true}, {"**/*.go", "c.go", true}, {"*.go", "a/c.go", false}, {"src/{a,b}.ts", "src/b.ts", true}, {"x?.md", "xy.md", true}} {
		re, err := globRegexp(c.g)
		if err != nil || re.MatchString(c.p) != c.ok {
			t.Errorf("%s ~ %s: want %v (%v)", c.g, c.p, c.ok, err)
		}
	}
}

// rg searches on all threads and prism puts its lines in the order rg --sort path would (a sorted walk: a folder's
// files before a name that sorts after the folder's, each file's lines in order).
func TestRipgrepOrder(t *testing.T) {
	rg := rgPath()
	if rg == "" {
		t.Skip("no ripgrep")
	}
	dir := t.TempDir()
	for _, p := range []string{"a/x.go", "a.go", "a-b/x.go", "B/x.go", "b.go", "a/b/c.go", "a/b.go", "a/b-c.go", "a/b/d/e.go", "Z.go", "_u/x.go", "a.b/x.go", "a0/x.go"} {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		os.WriteFile(filepath.Join(dir, p), []byte("x\nTODO one\ny\nTODO two\n"), 0o644)
	}
	s, err := newSandbox(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"B/x.go", "Z.go", "_u/x.go", "a/b/c.go", "a/b/d/e.go", "a/b-c.go", "a/b.go", "a/x.go", "a-b/x.go", "a.b/x.go", "a.go", "a0/x.go", "b.go"}
	for range 3 { // the threads finish in a different order each time
		got, err := s.ripgrep(context.Background(), rg, "TODO", s.roots[0], "", false, "files_with_matches")
		if err != nil || strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("files: %v %v", got, err)
		}
		lines, _ := s.ripgrep(context.Background(), rg, "TODO", s.roots[0], "", false, "content")
		if len(lines) != 2*len(want) || lines[0] != "B/x.go:2:TODO one" || lines[1] != "B/x.go:4:TODO two" || lines[len(lines)-1] != "b.go:4:TODO two" {
			t.Fatalf("lines: %v", lines)
		}
	}
	// an answer cut short keeps the first lines in path order, the same every time
	big := t.TempDir()
	for i := range 400 {
		os.WriteFile(filepath.Join(big, fmt.Sprintf("f%03d.go", i)), []byte("TODO a\nTODO b\nTODO c\n"), 0o644)
	}
	sb, err := newSandbox(big, nil)
	if err != nil {
		t.Fatal(err)
	}
	var first string
	for range 5 {
		lines, err := sb.ripgrep(context.Background(), rg, "TODO", sb.roots[0], "", false, "content")
		if err != nil || len(lines) != 4*maxMatches+1 || lines[0] != "f000.go:1:TODO a" || lines[len(lines)-1] != fmt.Sprintf("f%03d.go:%d:TODO %c", 4*maxMatches/3, 4*maxMatches%3+1, 'a'+4*maxMatches%3) {
			t.Fatalf("cut short: %d lines, %v, first %q last %q", len(lines), err, lines[0], lines[len(lines)-1])
		}
		if got := strings.Join(lines, "\n"); first == "" {
			first = got
		} else if got != first {
			t.Fatal("a search cut short answered differently")
		}
	}
}
