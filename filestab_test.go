package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The Files changed tab builds a big diff only when it is opened: a file over DIFF_FILE_MAX lines, and every file
// once DIFF_TOTAL_MAX lines are on the page, starts collapsed, so a PR near the 100k-line limit doesn't freeze the
// tab. The UI has no test runner, so this runs app.js's plan with node and checks the rows are built lazily.
func TestUIFilesTabBuildsBigDiffsLazily(t *testing.T) {
	b, err := os.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	i := strings.Index(js, "  const DIFF_FILE_MAX = ")
	j := strings.Index(js, "  const unbuilt = new WeakMap()")
	if i < 0 || j < i {
		t.Fatal("the diff plan (DIFF_FILE_MAX .. diffEager) not found in app.js")
	}
	plan := js[i:j]
	f := strings.Index(js, "  const filesTab = ")
	if f < 0 {
		t.Fatal("filesTab not found")
	}
	tab := js[f : f+strings.Index(js[f:], "\n  };\n")]
	if !strings.Contains(tab, "unbuilt.set(sec, () => {") || !strings.Contains(tab, "setCollapsed(sec, !eager[fi])") ||
		strings.Contains(tab, "setCollapsed(sec, false)") {
		t.Error("filesTab should build each file's rows in the function setCollapsed runs when it first opens")
	}
	if !strings.Contains(js, "if (!closed && unbuilt.has(sec))") {
		t.Error("setCollapsed should build a file's rows the first time it opens")
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := plan + `
const file = (n) => ({ hunks: [{ lines: Array(n - 1).fill({}) }] }); // a hunk header plus n-1 lines
const cases = [
  [[file(10), file(20)], [true, true]],
  [[file(1500), file(1501), file(10)], [true, false, true]],              // one file too big alone
  [[file(1500), file(1500), file(1500), file(1000), file(10)], [true, true, true, true, false]], // the page is full
  [[{ hunks: null }, { status: 'binary' }], [true, true]],
  [Array(200).fill(0).map(() => file(500)).concat([file(1)]), Array(10).fill(true).concat(Array(191).fill(false))],
];
for (const [files, want] of cases) {
  const got = diffEager(files);
  if (JSON.stringify(got) !== JSON.stringify(want)) { console.log('got', JSON.stringify(got), 'want', JSON.stringify(want)); process.exit(1); }
}
`
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("diffEager: %v\n%s", err, out)
	}
}
