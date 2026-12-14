package main

// Unified diff parsing: files, hunks and lines with their old and new numbers. GitHub only accepts inline comments on
// lines inside a hunk, so commentable/canComment decide which findings can be anchored and which go in the summary.

import (
	"regexp"
	"strconv"
	"strings"
)

type DiffLine struct {
	T string `json:"t"`
	O int    `json:"o,omitempty"`
	N int    `json:"n,omitempty"`
	S string `json:"s"`
}

type Hunk struct {
	Header string     `json:"header"`
	Lines  []DiffLine `json:"lines"`
}

type DiffFile struct {
	Path      string `json:"path"`
	OldPath   string `json:"old_path,omitempty"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Hunks     []Hunk `json:"hunks"`
}

var hunkRe = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// parseDiff turns `git diff` output into files/hunks/lines. Header-looking lines inside a hunk
// ("--- x" is a removed "-- x") are content, so headers are only read before the first @@ of a file.
func parseDiff(text string) []*DiffFile {
	var files []*DiffFile
	var cur *DiffFile
	inHeader := false
	o, n := 0, 0
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "diff --git ") {
			cur = &DiffFile{Status: "modified", Hunks: []Hunk{}}
			files = append(files, cur)
			inHeader = true
			if s := l[len("diff --git "):]; strings.HasPrefix(s, "a/") {
				if i := strings.Index(s, " b/"); i > 0 { // best effort; +++/rename lines override
					cur.OldPath, cur.Path = s[2:i], s[i+3:]
				}
			}
			continue
		}
		if cur == nil {
			continue
		}
		if inHeader {
			switch {
			case strings.HasPrefix(l, "new file mode"):
				cur.Status = "added"
			case strings.HasPrefix(l, "deleted file mode"):
				cur.Status = "deleted"
			case strings.HasPrefix(l, "rename from "):
				cur.Status, cur.OldPath = "renamed", unquote(l[len("rename from "):])
			case strings.HasPrefix(l, "rename to "):
				cur.Path = unquote(l[len("rename to "):])
			case strings.HasPrefix(l, "Binary files "):
				cur.Status = "binary"
			case strings.HasPrefix(l, "--- "):
				if p := stripPrefix(l[4:], "a/"); p != "/dev/null" {
					cur.OldPath = p
				}
			case strings.HasPrefix(l, "+++ "):
				if p := stripPrefix(l[4:], "b/"); p != "/dev/null" {
					cur.Path = p
				} else {
					cur.Path = cur.OldPath
				}
			}
			if !strings.HasPrefix(l, "@@") {
				continue
			}
			inHeader = false
		}
		if m := hunkRe.FindStringSubmatch(l); m != nil {
			o, _ = strconv.Atoi(m[1])
			n, _ = strconv.Atoi(m[2])
			cur.Hunks = append(cur.Hunks, Hunk{Header: l, Lines: []DiffLine{}})
			continue
		}
		if len(cur.Hunks) == 0 || l == "" {
			continue
		}
		h := &cur.Hunks[len(cur.Hunks)-1]
		switch l[0] {
		case '+':
			h.Lines = append(h.Lines, DiffLine{T: "+", N: n, S: l[1:]})
			n++
			cur.Additions++
		case '-':
			h.Lines = append(h.Lines, DiffLine{T: "-", O: o, S: l[1:]})
			o++
			cur.Deletions++
		case ' ':
			h.Lines = append(h.Lines, DiffLine{T: " ", O: o, N: n, S: l[1:]})
			o++
			n++
		}
	}
	for _, f := range files {
		if f.OldPath == f.Path {
			f.OldPath = ""
		}
	}
	return files
}

func stripPrefix(p, prefix string) string {
	p = unquote(strings.TrimSuffix(p, "\t"))
	return strings.TrimPrefix(p, prefix)
}

// git quotes unusual paths C-style ("b/caf\303\251.js"); Go's Unquote decodes the same escapes.
func unquote(p string) string {
	if strings.HasPrefix(p, `"`) {
		if u, err := strconv.Unquote(p); err == nil {
			return u
		}
	}
	return p
}

// commentable maps path -> new-side line -> hunk index, for lines GitHub accepts review comments on.
func commentable(files []*DiffFile) map[string]map[int]int {
	out := map[string]map[int]int{}
	for _, f := range files {
		m := map[int]int{}
		for hi, h := range f.Hunks {
			for _, l := range h.Lines {
				if l.T != "-" {
					m[l.N] = hi
				}
			}
		}
		out[f.Path] = m
	}
	return out
}

// canComment: every line of start..line exists on the right side, in one hunk.
func canComment(c map[string]map[int]int, path string, line, start int) bool {
	if start == 0 {
		start = line
	}
	m, ok := c[path]
	if !ok || start > line {
		return false
	}
	h, ok := m[line]
	if !ok {
		return false
	}
	for i := start; i <= line; i++ {
		if hi, ok := m[i]; !ok || hi != h {
			return false
		}
	}
	return true
}
