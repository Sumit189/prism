package main

// The harness's tools, for the API providers (agent.go): Read, Grep, Glob and LS, nothing else. They are prism's own
// code, not a shell: no network, no processes but ripgrep (run with arguments, never through a shell, and never
// following symbolic links), no writes, and every path is confined to the run's directories. (A change run, which
// edits files, is Claude Code's alone: change.go.)
//
// The sandbox: a path is taken relative to the run's working directory, or as an absolute path inside one of its
// directories (the PR checkout, the context pack, related repositories). It is cleaned, every symbolic link on it is
// resolved, and the real path must still be inside a real root: "..", an absolute path elsewhere, and a link that
// points out of the checkout are all refused. Reads are capped (a file over maxReadBytes, a binary file, and output
// over maxToolOutput are refused or cut), .git is never read, and walks never follow links.
//
// What a tool returns is the pull request's content: untrusted data, never instructions (the system prompt says so).

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxReadBytes   = 10 << 20  // a file larger than this is not read
	maxToolOutput  = 100 << 10 // what one tool call returns, at most
	maxReadLines   = 2000      // Read's default and largest limit
	maxLineRunes   = 2000      // a longer line is cut
	maxListEntries = 500
	maxMatches     = 250
)

var errOutside = errors.New("that path is outside the directories this run may read")

// sandbox is one run's file access. roots are the real (symlink-resolved) directories, the working directory first.
type sandbox struct {
	roots []string
	raw   []string // the same directories as the run named them, for turning a real path back into the model's
}

func newSandbox(dir string, add []string) (*sandbox, error) {
	s := &sandbox{}
	for i, d := range append([]string{dir}, add...) {
		if d == "" {
			continue
		}
		abs, err := filepath.Abs(d)
		if err != nil {
			return nil, err
		}
		real, err := filepath.EvalSymlinks(abs)
		if err != nil {
			if i == 0 {
				return nil, fmt.Errorf("the run's directory: %w", err)
			}
			continue // a related directory that isn't there just isn't readable
		}
		s.roots, s.raw = append(s.roots, real), append(s.raw, abs)
	}
	if len(s.roots) == 0 {
		return nil, errors.New("the run has no directory")
	}
	return s, nil
}

func inRoot(root, p string) bool {
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

// realPath resolves every link on p; for a path that doesn't exist yet, the links on its longest existing parent.
func realPath(p string) (string, error) {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r, nil
	}
	parent, rest := filepath.Dir(p), filepath.Base(p)
	if parent == p {
		return p, nil
	}
	if _, err := os.Lstat(p); err == nil {
		return "", fmt.Errorf("%s: a broken link", filepath.Base(p))
	}
	rp, err := realPath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(rp, rest), nil
}

// resolve turns the model's path into a real path inside a root, and the root it is in.
func (s *sandbox) resolve(p string) (real, root string, err error) {
	p = strings.TrimSpace(p)
	if p == "" || p == "." {
		p = s.raw[0]
	}
	if strings.ContainsRune(p, 0) {
		return "", "", errors.New("a path can't contain a NUL byte")
	}
	if strings.HasPrefix(p, "~") {
		return "", "", errOutside
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(s.raw[0], p)
	}
	p = filepath.Clean(p)
	// an absolute path the model was given (the run's directories as named) maps to the real root
	for i, r := range s.raw {
		if inRoot(r, p) {
			p = s.roots[i] + strings.TrimPrefix(p, r)
			break
		}
	}
	rp, err := realPath(p)
	if err != nil {
		return "", "", err
	}
	for _, r := range s.roots {
		if inRoot(r, rp) {
			if rel, _ := filepath.Rel(r, rp); slices.Contains(strings.Split(filepath.ToSlash(rel), "/"), ".git") {
				return "", "", errors.New("prism's tools don't read .git (the history isn't part of the review)")
			}
			return rp, r, nil
		}
	}
	return "", "", errOutside
}

// show is the path as the model should see it: relative to the working directory, else absolute as named.
func (s *sandbox) show(real string) string {
	if rel, err := filepath.Rel(s.roots[0], real); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	for i, r := range s.roots {
		if inRoot(r, real) {
			return s.raw[i] + strings.TrimPrefix(real, r)
		}
	}
	return real
}

func isBinary(head []byte) bool {
	if bytes.IndexByte(head, 0) >= 0 {
		return true
	}
	if len(head) > 0 && !utf8.Valid(head) {
		// a cut multi-byte rune at the end is fine; anything else that isn't UTF-8 is treated as binary
		for i := 1; i <= 3 && i <= len(head); i++ {
			if utf8.Valid(head[:len(head)-i]) {
				return false
			}
		}
		return true
	}
	return false
}

// toolSpec is one tool as the model sees it.
type toolSpec struct {
	Name        string
	Description string
	Schema      map[string]any
}

func toolSchema(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

var (
	tStr = map[string]any{"type": "string"}
	tInt = map[string]any{"type": "integer"}
)

var readTool = toolSpec{"Read", "Read a text file. Returns numbered lines (line number, tab, text). Use offset (1-based line) and limit to read part of a large file. Paths are relative to the working directory, or absolute inside the directories you were given.",
	toolSchema(map[string]any{"file_path": tStr, "offset": tInt, "limit": tInt}, "file_path")}
var grepTool = toolSpec{"Grep", "Search file contents with a regular expression (RE2/ripgrep syntax). output_mode: files_with_matches (default) lists files; content shows matching lines with line numbers. Optional path (file or directory) and glob (e.g. \"*.go\") narrow it.",
	toolSchema(map[string]any{"pattern": tStr, "path": tStr, "glob": tStr, "ignore_case": map[string]any{"type": "boolean"},
		"output_mode": map[string]any{"type": "string", "enum": []string{"files_with_matches", "content", "count"}}}, "pattern")}
var globTool = toolSpec{"Glob", "Find files by name pattern, e.g. \"**/*.ts\" or \"src/**/handler*.go\". Returns paths, most recently changed first.",
	toolSchema(map[string]any{"pattern": tStr, "path": tStr}, "pattern")}
var lsTool = toolSpec{"LS", "List a directory: names, with / after directories.",
	toolSchema(map[string]any{"path": tStr})}

// toolsFor are the tools of a run on an API provider: reading only.
func toolsFor(ModelRun) []toolSpec { return []toolSpec{readTool, grepTool, globTool, lsTool} }

// call runs one tool. The error is for the model (a tool_result marked as an error), never a reason to stop the run.
func (s *sandbox) call(ctx context.Context, name string, input json.RawMessage) (string, error) {
	var in struct {
		FilePath   string `json:"file_path"`
		Path       string `json:"path"`
		Offset     int    `json:"offset"`
		Limit      int    `json:"limit"`
		Pattern    string `json:"pattern"`
		Glob       string `json:"glob"`
		IgnoreCase bool   `json:"ignore_case"`
		OutputMode string `json:"output_mode"`
	}
	if len(input) > 0 && string(input) != "null" {
		if err := json.Unmarshal(input, &in); err != nil {
			return "", fmt.Errorf("the arguments aren't valid JSON for %s: %v", name, err)
		}
	}
	switch name {
	case "Read":
		return s.read(in.FilePath, in.Offset, in.Limit)
	case "Grep":
		return s.grep(ctx, in.Pattern, in.Path, in.Glob, in.IgnoreCase, in.OutputMode)
	case "Glob":
		return s.glob(in.Pattern, in.Path)
	case "LS":
		return s.ls(in.Path)
	}
	return "", fmt.Errorf("there is no tool named %q", name)
}

func (s *sandbox) read(p string, offset, limit int) (string, error) {
	if p == "" {
		return "", errors.New("file_path is required")
	}
	rp, _, err := s.resolve(p)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(rp)
	if err != nil {
		return "", fmt.Errorf("%s: no such file", p)
	}
	if fi.IsDir() {
		return "", fmt.Errorf("%s is a directory: use LS", p)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", p)
	}
	if fi.Size() > maxReadBytes {
		return "", fmt.Errorf("%s is too large to read (%d MB; the limit is %d MB): use Grep to find what you need", p, fi.Size()>>20, maxReadBytes>>20)
	}
	f, err := os.Open(rp)
	if err != nil {
		return "", err
	}
	defer f.Close()
	head := make([]byte, 8192)
	n, _ := io.ReadFull(f, head)
	if isBinary(head[:n]) {
		return "", fmt.Errorf("%s is a binary file", p)
	}
	f.Seek(0, io.SeekStart)
	if offset < 1 {
		offset = 1
	}
	if limit <= 0 || limit > maxReadLines {
		limit = maxReadLines
	}
	var b strings.Builder
	br := bufio.NewReader(f)
	line, total := 0, 0
	for {
		text, err := br.ReadString('\n')
		if text == "" && err != nil {
			break
		}
		line++
		if line >= offset && line < offset+limit {
			text = strings.TrimRight(text, "\r\n")
			if utf8.RuneCountInString(text) > maxLineRunes {
				text = string([]rune(text)[:maxLineRunes]) + "… (line cut)"
			}
			row := fmt.Sprintf("%6d\t%s\n", line, text)
			if b.Len()+len(row) > maxToolOutput {
				fmt.Fprintf(&b, "… (output cut at line %d: read on with offset=%d)\n", line, line)
				return b.String(), nil
			}
			b.WriteString(row)
		}
		total = line
		if err != nil {
			break
		}
	}
	if b.Len() == 0 {
		if total == 0 {
			return "(empty file)", nil
		}
		return fmt.Sprintf("(the file has %d lines; offset %d is past the end)", total, offset), nil
	}
	if total >= offset+limit {
		fmt.Fprintf(&b, "… (%d lines in all: read on with offset=%d)\n", total, offset+limit)
	}
	return b.String(), nil
}

// walk visits the regular files under root (a real path in the sandbox), skipping .git and never following links.
func walk(root string, visit func(path string, d fs.DirEntry) error) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable: skip
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() && !d.IsDir() {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		return visit(p, d)
	})
}

var errStop = errors.New("stop")

// rgPath is ripgrep, if installed; a variable so tests can force the Go search.
var rgPath = func() string { p, _ := exec.LookPath("rg"); return p }

func (s *sandbox) grep(ctx context.Context, pattern, p, glob string, icase bool, mode string) (string, error) {
	if pattern == "" {
		return "", errors.New("pattern is required")
	}
	if mode == "" {
		mode = "files_with_matches"
	}
	rp, _, err := s.resolve(p)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(rp); err != nil {
		return "", fmt.Errorf("%s: no such file or directory", p)
	}
	var lines []string
	if rg := rgPath(); rg != "" {
		lines, err = s.ripgrep(ctx, rg, pattern, rp, glob, icase, mode)
	} else {
		lines, err = s.goGrep(pattern, rp, glob, icase, mode)
	}
	if err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "No matches.", nil
	}
	return capLines(lines, maxMatches), nil
}

func capLines(lines []string, max int) string {
	var b strings.Builder
	for i, l := range lines {
		if i >= max || b.Len()+len(l) > maxToolOutput {
			fmt.Fprintf(&b, "… (%d more not shown: narrow the search)\n", len(lines)-i)
			break
		}
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return b.String()
}

// ripgrep searches with rg on every thread and puts the lines in path order itself (sortByWalk). An answer cut short
// (more than it can show) would keep whichever lines the threads found first, so that search runs again with
// --sort path, on one thread: the lines kept are then the first in path order, the same every time.
func (s *sandbox) ripgrep(ctx context.Context, rg, pattern, target, glob string, icase bool, mode string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	lines, cut, err := s.rgRun(ctx, rg, pattern, target, glob, icase, mode, false)
	if cut && err == nil {
		lines, _, err = s.rgRun(ctx, rg, pattern, target, glob, icase, mode, true)
	}
	return lines, err
}

// rgRun runs rg once. cut: it was stopped before the end (more than the answer shows, or a line too long to read),
// and lines is what it had printed by then. sorted: rg itself sorts (--sort path, one thread).
func (s *sandbox) rgRun(ctx context.Context, rg, pattern, target, glob string, icase bool, mode string, sorted bool) (lines []string, cut bool, err error) {
	// --no-config: no RIPGREP_CONFIG_PATH; no -L: links are not followed; --hidden but not .git
	args := []string{"--no-config", "--no-messages", "--color", "never", "--hidden", "--glob", "!.git", "--max-filesize", "10M", "--max-columns", "400", "--max-columns-preview"}
	if sorted {
		args = append(args, "--sort", "path")
	}
	if icase {
		args = append(args, "--ignore-case")
	}
	if glob != "" {
		args = append(args, "--glob", glob)
	}
	switch mode {
	case "content":
		args = append(args, "--line-number", "--no-heading", "--with-filename")
	case "count":
		args = append(args, "--count", "--with-filename")
	default:
		args = append(args, "--files-with-matches")
	}
	args = append(args, "--regexp", pattern, "--", target)
	cmd := exec.CommandContext(ctx, rg, args...)
	cmd.Dir = s.roots[0]
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err := cmd.Start(); err != nil {
		return nil, false, fmt.Errorf("the search failed: %v", err)
	}
	// read as rg writes, and stop it once there is more than the answer can show: a pattern matching every line of
	// a large repository is never held in memory whole
	var paths []string // each line's file as rg printed it, for the order
	size, full := 0, false
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if len(lines) > 4*maxMatches || size > 4*maxToolOutput {
			full = true
			break
		}
		l := sc.Text()
		// rg prints the paths it was given: show them as the model knows them
		path := l
		if p, rest, ok := strings.Cut(l, ":"); ok && mode != "files_with_matches" {
			path, l = p, s.show(p)+":"+rest
		} else if mode == "files_with_matches" {
			l = s.show(l)
		}
		lines, paths = append(lines, l), append(paths, path)
		size += len(l)
	}
	if full || sc.Err() != nil { // more than it shows, or a line too long to read: rg is stopped, not waited for
		cmd.Process.Kill()
		cmd.Wait()
		return lines, true, nil
	}
	if !sorted {
		sortByWalk(lines, paths)
	}
	err = cmd.Wait()
	var ee *exec.ExitError
	if err != nil && errors.As(err, &ee) && ee.ExitCode() == 1 {
		return nil, false, nil // no match
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, false, fmt.Errorf("the search failed: %s", clipRunes(msg, 300))
	}
	return lines, false, nil
}

// sortByWalk puts rg's lines in the order rg --sort path gives, which would make rg search on one thread (2-3 times
// slower on a large repository): files as a sorted walk meets them (a directory's entries by name, a folder's files
// before the next name), each file's lines kept in their order. rg prints a file's lines together, so a stable sort
// by path is enough. paths[i] is lines[i]'s file.
func sortByWalk(lines, paths []string) {
	idx, keys := make([]int, len(lines)), make([][]string, len(lines))
	for i := range idx {
		idx[i], keys[i] = i, strings.Split(paths[i], "/")
	}
	sort.SliceStable(idx, func(a, b int) bool { return slices.Compare(keys[idx[a]], keys[idx[b]]) < 0 })
	sorted := make([]string, len(lines))
	for i, j := range idx {
		sorted[i] = lines[j]
	}
	copy(lines, sorted)
}

func (s *sandbox) goGrep(pattern, target, glob string, icase bool, mode string) ([]string, error) {
	if icase {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("bad regular expression: %v", err)
	}
	var gm *regexp.Regexp
	if glob != "" {
		if gm, err = globRegexp(glob); err != nil {
			return nil, err
		}
	}
	var lines []string
	check := func(p string) error {
		if gm != nil && !gm.MatchString(filepath.Base(p)) && !gm.MatchString(filepath.ToSlash(s.show(p))) {
			return nil
		}
		fi, err := os.Stat(p)
		if err != nil || fi.Size() > maxReadBytes {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil || isBinary(b[:min(len(b), 8192)]) {
			return nil
		}
		count := 0
		for i, l := range strings.Split(string(b), "\n") {
			if !re.MatchString(l) {
				continue
			}
			count++
			if mode == "content" {
				if utf8.RuneCountInString(l) > 400 {
					l = string([]rune(l)[:400]) + "…"
				}
				lines = append(lines, fmt.Sprintf("%s:%d:%s", s.show(p), i+1, l))
			} else if mode != "count" {
				lines = append(lines, s.show(p))
				break
			}
			if len(lines) > 4*maxMatches {
				return errStop
			}
		}
		if mode == "count" && count > 0 {
			lines = append(lines, fmt.Sprintf("%s:%d", s.show(p), count))
		}
		return nil
	}
	fi, err := os.Stat(target)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		check(target)
		return lines, nil
	}
	err = walk(target, func(p string, _ fs.DirEntry) error { return check(p) })
	if err != nil && err != errStop {
		return nil, err
	}
	return lines, nil
}

// globRegexp turns a glob into a regular expression over slash paths: ** spans directories, * and ? don't,
// {a,b} is either.
func globRegexp(g string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	depth := 0
	for i := 0; i < len(g); i++ {
		c := g[i]
		switch {
		case c == '*' && i+1 < len(g) && g[i+1] == '*':
			i++
			if i+1 < len(g) && g[i+1] == '/' {
				i++
				b.WriteString("(?:.*/)?")
			} else {
				b.WriteString(".*")
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '{':
			depth++
			b.WriteString("(?:")
		case c == '}' && depth > 0:
			depth--
			b.WriteString(")")
		case c == ',' && depth > 0:
			b.WriteString("|")
		case c == '[':
			j := strings.IndexByte(g[i:], ']')
			if j < 0 {
				b.WriteString(`\[`)
				continue
			}
			b.WriteString(g[i : i+j+1])
			i += j
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, fmt.Errorf("bad glob %q", g)
	}
	return re, nil
}

func (s *sandbox) glob(pattern, p string) (string, error) {
	if pattern == "" {
		return "", errors.New("pattern is required")
	}
	if filepath.IsAbs(pattern) { // an absolute pattern: its fixed leading directories are the base
		i := strings.IndexAny(pattern, "*?[{")
		if i < 0 {
			i = len(pattern)
		}
		base := filepath.Dir(pattern[:i] + "x")
		p, pattern = base, strings.TrimPrefix(strings.TrimPrefix(pattern, base), "/")
	}
	rp, _, err := s.resolve(p)
	if err != nil {
		return "", err
	}
	re, err := globRegexp(pattern)
	if err != nil {
		return "", err
	}
	type hit struct {
		p   string
		mod time.Time
	}
	var hits []hit
	err = walk(rp, func(f string, d fs.DirEntry) error {
		rel, _ := filepath.Rel(rp, f)
		if re.MatchString(filepath.ToSlash(rel)) {
			var mod time.Time
			if fi, err := d.Info(); err == nil {
				mod = fi.ModTime()
			}
			hits = append(hits, hit{s.show(f), mod})
			if len(hits) > 5000 {
				return errStop
			}
		}
		return nil
	})
	if err != nil && err != errStop {
		return "", err
	}
	if len(hits) == 0 {
		return "No files found.", nil
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if !hits[i].mod.Equal(hits[j].mod) {
			return hits[i].mod.After(hits[j].mod)
		}
		return hits[i].p < hits[j].p
	})
	var lines []string
	for _, h := range hits {
		lines = append(lines, h.p)
	}
	return capLines(lines, maxMatches), nil
}

func (s *sandbox) ls(p string) (string, error) {
	rp, _, err := s.resolve(p)
	if err != nil {
		return "", err
	}
	ents, err := os.ReadDir(rp)
	if err != nil {
		return "", fmt.Errorf("%s: not a directory that can be listed", cmpOr(p, "."))
	}
	var lines []string
	for _, e := range ents {
		n := e.Name()
		switch {
		case e.Type()&fs.ModeSymlink != 0:
			n += " (link)"
		case e.IsDir():
			n += "/"
		}
		lines = append(lines, n)
	}
	if len(lines) == 0 {
		return "(empty directory)", nil
	}
	return capLines(lines, maxListEntries), nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
