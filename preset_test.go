package main

import (
	"fmt"
	"testing"
)

func diffFile(path string, adds int) *DiffFile {
	h := Hunk{Header: "@@ -1 +1 @@"}
	for i := 1; i <= adds; i++ {
		h.Lines = append(h.Lines, DiffLine{T: "+", N: i, S: "x"})
	}
	return &DiffFile{Path: path, Status: "modified", Additions: adds, Hunks: []Hunk{h}}
}

func TestChoosePreset(t *testing.T) {
	tiny := []*DiffFile{diffFile("api/services/A.js", 10)}
	if p, _, _ := choosePreset("", tiny, nil, nil); p.Name != "quick" {
		t.Errorf("tiny diff -> %s", p.Name)
	}
	if p, why, _ := choosePreset("", []*DiffFile{diffFile("api/policies/isAdmin.js", 3)}, nil, nil); p.Name != "standard" {
		t.Errorf("sensitive path -> %s (%s)", p.Name, why)
	}
	if p, _, _ := choosePreset("", tiny, nil, map[string]bool{"api/services/A.js": true}); p.Name != "standard" {
		t.Error("a sensitive model file must not go quick")
	}
	if p, _, _ := choosePreset("", tiny, []Lead{{Score: 7.5, Label: "SENSITIVE", SinkKind: "log"}}, nil); p.Name != "standard" {
		t.Error("a strong lead must block quick")
	}
	if p, _, _ := choosePreset("", tiny, []Lead{{Score: 1.2}}, nil); p.Name != "quick" {
		t.Error("a weak lead must not block quick")
	}
	if p, _, _ := choosePreset("deep", tiny, nil, nil); p.Name != "deep" {
		t.Error("requested deep is honoured")
	}
	if _, _, err := choosePreset("ultra", tiny, nil, nil); err == nil {
		t.Error("unknown depth accepted")
	}
	var big []*DiffFile
	for i := 0; i < 60; i++ {
		big = append(big, diffFile(fmt.Sprintf("api/d%d/f%d.js", i%5, i), 40))
	}
	p, _, _ := choosePreset("", big, nil, nil)
	if p.Name != "standard" {
		t.Errorf("router never picks deep, got %s", p.Name)
	}
	if p.turnsFor(big) != 60 || presets["standard"].turnsFor(tiny) != 36 || presets["quick"].turnsFor(big) != 15 {
		t.Error("turn budget scaling")
	}
	if presets["standard"].verifyModel(&Finding{Severity: "medium", Category: "bug"}) != "" ||
		presets["standard"].verifyModel(&Finding{Severity: "low", Category: "bug"}) != fastTier ||
		presets["standard"].verifyModel(&Finding{Severity: "high", Category: "maintainability"}) != fastTier ||
		presets["standard"].verifyModel(&Finding{Severity: "low", Category: "convention", Flow: &Flow{}}) != "" ||
		presets["quick"].verifyModel(&Finding{Severity: "high", Category: "security"}) != fastTier {
		t.Error("verifier tiering")
	}
	if !presets["standard"].secondVote("high") || presets["standard"].secondVote("medium") || !presets["deep"].secondVote("medium") || presets["quick"].secondVote("high") {
		t.Error("second vote scope")
	}
}

func TestShard(t *testing.T) {
	small := []*DiffFile{diffFile("a/x.js", 10), diffFile("b/y.js", 10)}
	if s := shard(small, 3); len(s) != 1 {
		t.Errorf("small PR sharded into %d", len(s))
	}
	// A monolith: everything under api/, so shards split one level deeper. 45 files > 40.
	var big []*DiffFile
	for i := 0; i < 45; i++ {
		big = append(big, diffFile(fmt.Sprintf("api/%s/f%d.js", []string{"controllers", "services", "models", "policies"}[i%4], i), 30))
	}
	s := shard(big, 3)
	if len(s) != 3 {
		t.Fatalf("got %d shards", len(s))
	}
	seen := map[string]int{}
	total := 0
	for i, sh := range s {
		total += len(sh)
		for _, f := range sh {
			seen[f.Path[:len("api/xx")]] |= 1 << i
		}
		if len(sh) == 0 {
			t.Errorf("empty shard %d", i)
		}
	}
	if total != 45 {
		t.Errorf("files lost: %d", total)
	}
	for dir, mask := range seen {
		if mask&(mask-1) != 0 {
			t.Errorf("directory %s split across shards", dir)
		}
	}
	if s := shard(big, 0); len(s) != 1 {
		t.Error("maxShards 0 must not shard")
	}
}
