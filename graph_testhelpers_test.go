package main

import "testing"

// testLinks gives a repository exactly these admin and learned links (repo_edges), as Settings would.
func testLinks(t *testing.T, from string, links ...RepoLink) {
	t.Helper()
	if links == nil {
		links = []RepoLink{}
	}
	if err := setLinks(from, links, "test"); err != nil {
		t.Fatal(err)
	}
	for _, l := range links { // setLinks adds as an admin's: a learned one is marked so
		if l.Learned {
			if err := dbExec(`UPDATE repo_edges SET kind = 'learned' WHERE lower(from_repo) = lower($1) AND lower(to_repo) = lower($2) AND kind = 'admin'`, from, l.Repo); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// linksCfg is a repository's links, shaped like the RepoCfg that held them before repo_edges.
func linksCfg(owner, name string) (struct{ Links []RepoLink }, bool) {
	return struct{ Links []RepoLink }{linksOf(owner + "/" + name)}, true
}
