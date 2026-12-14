package main

import (
	"strings"
	"testing"
)

// The index is bounded, matches calls only to listed repositories, and suggests links no one added yet.
func TestIndexCleanAndMap(t *testing.T) {
	authServer(t)
	updateSettings(func(s *Settings) {
		s.Repos = []RepoCfg{{Repo: "acme/web"}, {Repo: "acme/auth"}, {Repo: "acme/billing"}}
	})
	testLinks(t, "acme/billing", RepoLink{Repo: "acme/web"})
	raw := RepoIndex{
		Summary: "  Web front end.  ",
		Stack:   []string{"TypeScript", "TypeScript", "React"},
		Modules: []IndexModule{{Name: "pages", Path: "src/pages", Uses: []string{"api", "pages", "ghost"}}, {Name: "api", Path: "src/api"}, {Name: "pages"}},
		Calls: []IndexCall{
			{Target: "AUTH_URL", Kind: "http", Repo: "ACME/auth", Note: "signup shape"},
			{Target: "https://evil.example", Kind: "http", Repo: "evil/repo"},
			{Target: "self", Kind: "http", Repo: "acme/web"},
			{Target: "BILLING_URL", Kind: "http", Repo: "acme/billing"},
		},
	}
	ix := cleanIndex(raw, "acme/web")
	if ix.Summary != "Web front end." || len(ix.Stack) != 2 || len(ix.Modules) != 2 || strings.Join(ix.Modules[0].Uses, ",") != "api" {
		t.Fatalf("clean: %+v", ix)
	}
	if ix.Calls[0].Repo != "acme/auth" || ix.Calls[1].Repo != "" || ix.Calls[2].Repo != "" {
		t.Fatalf("calls matched outside the listed repositories: %+v", ix.Calls)
	}
	putRepoJSON(repoKey("acme", "web"), "index", ix)
	syncSuggestedEdges("acme/web", ix)
	m := repoMap()
	var sug []string
	for _, e := range m.Edges {
		if e.Kind == "suggested" {
			sug = append(sug, e.From+">"+e.To)
		}
	}
	// billing is already linked to web (a link works both ways), so only auth is suggested
	if strings.Join(sug, ",") != "acme/web>acme/auth" || len(m.Nodes) != 3 {
		t.Fatalf("map: %+v", m)
	}
}
