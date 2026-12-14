package main

import (
	"strings"
	"testing"
	"time"
)

func TestLearnLinks(t *testing.T) {
	h, _, _ := hookEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	for _, r := range []string{"acme/web", "acme/auth"} {
		if w := do(t, h, "POST", "/api/repos", `{"repo":"`+r+`"}`, tok); w.Code != 200 && w.Code != 409 {
			t.Fatalf("add %s: %d %s", r, w.Code, w.Body)
		}
	}
	review := func(n int, repo string) *Review {
		return &Review{ID: "lk" + string(rune('0'+n)), Status: "done", PR: PRInfo{Owner: "acme", Repo: "web", Number: n},
			Findings: []*Finding{{Status: "verified", Repo: repo}, {Status: "refuted", Repo: "acme/api"}}}
	}
	merge := func(n int, base string) { prStateNow("acme", "web", n, "merged", base, time.Time{}) }
	links := func() []RepoLink { return linksOf("acme/web") }
	learnLinks(review(1, "acme/auth"))
	learnLinks(review(1, "acme/auth")) // the same PR twice is one piece of evidence
	merge(1, "main")
	if len(links()) != 0 {
		t.Fatalf("linked on one PR: %+v", links())
	}
	learnLinks(review(2, "evil/other")) // not listed: never linked
	merge(2, "main")
	// evidence of an open PR is held; of one closed without merging, or merged into another branch, never counts
	learnLinks(review(3, "acme/auth"))
	learnLinks(review(4, "acme/auth"))
	if len(links()) != 0 {
		t.Fatalf("an open PR's evidence counted: %+v", links())
	}
	prStateNow("acme", "web", 3, "closed", "main", time.Time{})
	merge(4, "release/1.2")
	learnLinks(review(5, "acme/auth")) // reviewed after it closed: not evidence either
	prStateNow("acme", "web", 5, "closed", "main", time.Time{})
	learnLinks(review(5, "acme/auth"))
	if len(links()) != 0 {
		t.Fatalf("a closed or other-branch PR counted: %+v", links())
	}
	learnLinks(review(6, "acme/auth"))
	merge(6, "main") // credited at the merge
	c := links()
	if len(c) != 1 || c[0].Repo != "acme/auth" || !c[0].Learned || !strings.Contains(c[0].Note, "acme/web#1, acme/web#6") {
		t.Fatalf("links: %+v", c)
	}
	merge(7, "main")
	learnLinks(review(7, "acme/auth")) // already merged into main: counted at once
	learnLinks(review(8, "acme/auth"))
	merge(8, "main")
	if len(links()) != 1 {
		t.Fatalf("linked twice: %+v", links())
	}
}
