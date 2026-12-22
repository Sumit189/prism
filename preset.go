package main

// Review depth presets (quick, standard, deep): the models, efforts, turn and budget caps each one uses, how a
// review picks one, when to ask before starting (deep, or high Claude usage), and how a deep review of a large PR is
// split into shards. No preset counts findings to verify: every finding past the gates is verified, and the monthly
// budget is what stops the verifiers (verify.go; the rest waits for the resume).

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Preset is one depth setting. Deep never starts unless the user asks for it; the router picks quick or standard.
type Preset struct {
	Name          string
	ReviewModel   string // "" = the main model, fastTier = the fast model (models.go)
	ReviewEffort  string
	Turns         int // stated in the prompt; --max-turns is 2x (the CLI counts turns differently from num_turns)
	ReviewBudget  float64
	ExplainModel  string // "-" = no explainer
	ExplainEffort string
	ExplainBudget float64
	ExplainTurns  int // the explainer's turns: a quick review's small diff needs few
	VerifyEffort  string
	VerifyBudget  float64
	InlineLeads   int
	SecondVote    string // "" | "high" | "high,medium"
	MaxShards     int    // deep only
	tiered        bool   // standard: Opus only for findings that need it
	verifyAll     string // quick: sonnet everywhere; deep: opus everywhere
}

var presets = map[string]Preset{
	"quick": {Name: "quick", ReviewModel: fastTier, ReviewEffort: "low", Turns: 15, ReviewBudget: 1.5, ExplainModel: fastTier,
		ExplainEffort: "low", ExplainBudget: 1, ExplainTurns: 8, VerifyEffort: "low", VerifyBudget: 0.5, InlineLeads: 3, verifyAll: fastTier},
	"standard": {Name: "standard", ReviewEffort: "high", Turns: 35, ReviewBudget: 8, ExplainModel: fastTier, ExplainEffort: "medium",
		ExplainBudget: 1.5, ExplainTurns: 25, VerifyEffort: "medium", VerifyBudget: 1, InlineLeads: 3, SecondVote: "high", tiered: true},
	"deep": {Name: "deep", ReviewEffort: "high", Turns: 50, ReviewBudget: 12, ExplainModel: "", ExplainEffort: "high",
		ExplainBudget: 3, ExplainTurns: 25, VerifyEffort: "high", VerifyBudget: 1.5, InlineLeads: 8, SecondVote: "high,medium", MaxShards: 3},
}

// turnsFor scales standard's budget with PR size: 35 + 1 per changed file, capped at 60.
func (p Preset) turnsFor(files []*DiffFile) int {
	if p.Name == "standard" {
		return min(35+len(files), 60)
	}
	return p.Turns
}

// verifyModel: Opus where a miss is expensive (medium+ bug/security/data/reliability, every flow finding), Sonnet for the rest.
func (p Preset) verifyModel(f *Finding) string {
	if p.verifyAll != "" {
		return p.verifyAll
	}
	if !p.tiered {
		return ""
	}
	if f.Flow != nil || (f.Severity != "low" && strings.Contains(" bug security data reliability ", " "+f.Category+" ")) {
		return ""
	}
	return fastTier
}

func (p Preset) secondVote(sev string) bool {
	return p.SecondVote != "" && strings.Contains(","+p.SecondVote+",", ","+sev+",")
}

var sensitivePath = regexp.MustCompile(`(?i)(^|/)config/policies|(^|/)api/policies/|(^|/)[^/]*auth[^/]*/|(^|/)migrations?/|(^|/)config/log|(^|/)package\.json$|(^|/)\.github/workflows/`)

// choosePreset is the deterministic router. It only chooses between quick and standard: deep is explicit.
// sensitiveModels are model files with SENSITIVE-class fields from the catalog; they count as sensitive paths.
func choosePreset(requested string, files []*DiffFile, leads []Lead, sensitiveModels map[string]bool) (Preset, string, error) {
	if requested != "" {
		p, ok := presets[requested]
		if !ok {
			return Preset{}, "", fmt.Errorf("unknown depth %q (quick, standard or deep)", requested)
		}
		return p, "requested", nil
	}
	lines, hunks := 0, 0
	for _, f := range files {
		lines += f.Additions + f.Deletions
		hunks += len(f.Hunks)
		if f.Status == "binary" { // never downgrade what can't be classified
			return presets["standard"], "binary file in the diff", nil
		}
		if sensitivePath.MatchString(f.Path) || sensitiveModels[f.Path] {
			return presets["standard"], "sensitive path " + f.Path, nil
		}
	}
	for _, l := range leads {
		if l.Score >= 3 {
			return presets["standard"], fmt.Sprintf("sensitive-data lead (%s -> %s)", l.Label, l.SinkKind), nil
		}
	}
	if lines <= 60 && len(files) <= 4 && hunks <= 6 {
		return presets["quick"], fmt.Sprintf("small change: %d lines, %d files, %d hunks", lines, len(files), hunks), nil
	}
	return presets["standard"], fmt.Sprintf("%d lines, %d files", lines, len(files)), nil
}

// needsConfirm: deep always asks, and so does any review when the Claude subscription window is nearly used up.
func needsConfirm(depth string, rl *RateLimit) string {
	if depth == "deep" {
		return "deep reviews use about 2-3x the model usage of a standard review, more on very large PRs"
	}
	if rl != nil && (rl.FiveHour >= 0.8 || rl.SevenDay >= 0.9) {
		return fmt.Sprintf("your Claude usage is high (5-hour %.0f%%, 7-day %.0f%%)", rl.FiveHour*100, rl.SevenDay*100)
	}
	return ""
}

func usageWarning(rl *RateLimit) string {
	if rl == nil || rl.Status == "allowed" || rl.Status == "" {
		return ""
	}
	return fmt.Sprintf("Claude usage %s: 5-hour %.0f%%, 7-day %.0f%%", strings.ReplaceAll(rl.Status, "_", " "), rl.FiveHour*100, rl.SevenDay*100)
}

// shard splits a large PR for deep only: above 1,500 changed lines or 40 files, files are grouped by top
// directory into at most maxShards balanced groups. Standard never shards (3x cost where limits bite).
func shard(files []*DiffFile, maxShards int) [][]*DiffFile {
	lines := 0
	for _, f := range files {
		lines += f.Additions + f.Deletions
	}
	if maxShards < 2 || (lines <= 1500 && len(files) <= 40) {
		return [][]*DiffFile{files}
	}
	// Group by top directory; go one level deeper while that gives too few groups (a monolith keeps everything under api/).
	var groups map[string][]*DiffFile
	var size map[string]int
	for depth := 1; depth <= 3; depth++ {
		groups, size = map[string][]*DiffFile{}, map[string]int{}
		for _, f := range files {
			parts := strings.Split(f.Path, "/")
			top := strings.Join(parts[:min(depth, max(len(parts)-1, 1))], "/")
			groups[top] = append(groups[top], f)
			size[top] += f.Additions + f.Deletions + 1
		}
		if len(groups) >= maxShards {
			break
		}
	}
	keys := slices.Collect(maps.Keys(groups))
	sort.Slice(keys, func(i, j int) bool {
		return size[keys[i]] > size[keys[j]] || (size[keys[i]] == size[keys[j]] && keys[i] < keys[j])
	})
	n := min(maxShards, len(keys))
	out := make([][]*DiffFile, n)
	load := make([]int, n)
	for _, k := range keys { // largest group first into the lightest shard
		best := 0
		for i := range load {
			if load[i] < load[best] {
				best = i
			}
		}
		out[best] = append(out[best], groups[k]...)
		load[best] += size[k]
	}
	return out
}
