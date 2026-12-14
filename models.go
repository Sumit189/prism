package main

// Models: an admin picks, for the active provider, the main model (the deep passes: review, verify of risky
// findings, ask, indexing, dreaming) and the fast model (explainer, quick reviews, verifying low-risk findings).
// Presets name the tier ("" main, fastTier fast), never a model, so changing a model in Settings changes every pass
// that uses it. provider.go has each provider's defaults.

import (
	"regexp"
)

const fastTier = "fast"

type ModelCfg struct {
	Main string `json:"main,omitempty"` // "" = the provider's default (for Claude Code the -model flag, opus by default)
	Fast string `json:"fast,omitempty"` // "" = the provider's default (sonnet for Claude Code)
}

// ModelChoices are offered in Settings for Claude Code; any other Claude model id can be typed in.
var ModelChoices = []map[string]string{
	{"id": "opus", "label": "Opus (latest)", "hint": "Most capable. The default for the main passes."},
	{"id": "sonnet", "label": "Sonnet (latest)", "hint": "Fast and strong. The default for the fast passes."},
	{"id": "haiku", "label": "Haiku (latest)", "hint": "Fastest and cheapest. Fine for the fast passes on small PRs."},
}

// modelIDRe accepts the ids every provider uses: Claude aliases and ids, OpenAI ids, OpenRouter's vendor/model and
// Ollama's name:tag.
var modelIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+\[\]-]{0,127}$`)

func validModel(m string) bool { return m == "" || modelIDRe.MatchString(m) }

func mainModel() string { return modelsFor(activeProvider()).Main }

// resolveModel turns a preset's tier into the active provider's model.
func resolveModel(m string) string { return resolveModelFor(activeProvider(), m) }
