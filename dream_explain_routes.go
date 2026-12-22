package main

// The "explain" switch on the pages: what a repository must follow and the pairs it merged with others (its
// repository page and review page), what a link's two sides must keep in sync (the map), and Undo for a link change.

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// explainLinkView is a link of the repository with what dreaming wrote about it.
type explainLinkView struct {
	ID       int64    `json:"id"`
	From     string   `json:"from"`
	To       string   `json:"to"`
	Kind     string   `json:"kind"`
	Status   string   `json:"status"`
	Contract string   `json:"contract,omitempty"`
	Rules    []string `json:"rules,omitempty"`
}

type edgeVersionView struct {
	ID    int64     `json:"id"`
	Note  string    `json:"note"`
	Actor string    `json:"actor"`
	At    time.Time `json:"at"`
}

func edgeVersions(id int64) []edgeVersionView {
	out := []edgeVersionView{}
	dbRows(`SELECT id, note, actor, at FROM edge_versions WHERE edge_id = $1 ORDER BY id DESC`, []any{id}, func(r pgx.Rows) error {
		var v edgeVersionView
		err := r.Scan(&v.ID, &v.Note, &v.Actor, &v.At)
		out = append(out, v)
		return err
	})
	return out
}

// explainRepoView: what the repository must follow (first), what it asked others to follow, the pairs, and its
// links' contract notes and cross-repo rules. Every row: the page pages long lists.
func explainRepoView(repo string) map[string]any {
	lr := strings.ToLower(repo)
	rows := cochangesWhere(`lower(to_repo) = $1 OR lower(from_repo) = $1`, lr)
	rank := map[string]int{"open": 0, "missed": 1, "followed": 2, "resolved": 3}
	follow, asked := []explainFollow{}, []explainFollow{}
	for i := len(rows) - 1; i >= 0; i-- { // newest first
		if strings.EqualFold(rows[i].To, repo) {
			follow = append(follow, rows[i])
		} else {
			asked = append(asked, rows[i])
		}
	}
	for _, l := range [][]explainFollow{follow, asked} {
		slices.SortStableFunc(l, func(a, b explainFollow) int { return rank[a.Status] - rank[b.Status] })
	}
	links := []explainLinkView{}
	dbRows(`SELECT id, from_repo, to_repo, kind, status, contract FROM repo_edges WHERE (lower(from_repo) = $1 OR lower(to_repo) = $1) AND status <> 'dismissed' ORDER BY id`,
		[]any{lr}, func(r pgx.Rows) error {
			var l explainLinkView
			if err := r.Scan(&l.ID, &l.From, &l.To, &l.Kind, &l.Status, &l.Contract); err != nil {
				return err
			}
			other := l.To
			if strings.EqualFold(other, repo) {
				other = l.From
			}
			if rs := edgeRulesOf(repo, other); len(rs) > 0 {
				l.Rules = rs
			}
			if l.Contract != "" || len(l.Rules) > 0 {
				links = append(links, l)
			}
			return nil
		})
	return map[string]any{"follow": follow, "asked": asked, "links": links}
}

func dreamExplainRoutes(api registrar) {
	api("GET /api/repos/{owner}/{name}/follows", func(w http.ResponseWriter, r *http.Request) (any, error) {
		c, ok := repoConfig(r.PathValue("owner"), r.PathValue("name"))
		if !ok {
			return nil, codeErr{404, "not a listed repository"}
		}
		return explainRepoView(c.Repo), nil
	})
	edgeID := func(r *http.Request) (int64, error) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			return 0, codeErr{400, "bad edge id"}
		}
		return id, nil
	}
	// what both sides of a link must keep in sync, and its saved versions (newest first: Undo restores the first)
	api("GET /api/edges/{id}/explain", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := edgeID(r)
		if err != nil {
			return nil, err
		}
		var contract string
		if err := dbScan(`SELECT contract FROM repo_edges WHERE id = $1`, []any{id}, &contract); err != nil && !noRows(err) {
			return nil, err
		}
		e, ok := edgeByID(id)
		rules := []string{}
		if ok {
			rules = edgeRulesOf(e.From, e.To)
		}
		return map[string]any{"contract": contract, "rules": rules, "versions": edgeVersions(id)}, nil
	})
	api("POST /api/edges/{id}/restore", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := edgeID(r)
		if err != nil {
			return nil, err
		}
		if err := restoreEdge(id); err != nil {
			return nil, err
		}
		e, _ := edgeByID(id)
		return map[string]any{"edge": e, "map": repoMap()}, nil
	}))
}
