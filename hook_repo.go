package main

// Repository events (ev-repo-poll). Their routes run for repositories that aren't listed too (anyRepo): after a
// rename or transfer the payload names the new owner/name, and the listed one is the old name
// (changes.repository.name.from, changes.owner.from). Each handler checks e.Listed, or finds the old name, itself.
//
//   - archived: prism stops automatic work and polling for the repository (its data is kept) and its page says so;
//     unarchived: back on. The router ignores every other event of a stopped repository (repoStopped).
//   - deleted: everything stops, the data is kept, and an admin decides on the Problems page: Remove (it leaves
//     Settings → Repositories) or Keep (it was restored on GitHub: prism works for it again).
//   - renamed / transferred: its settings, rules, links, reviews and pending work move to the new name, in one
//     transaction with the settings (moveRepo). When the new name is listed already, the old listing stops and an
//     admin decides instead.
//   - privatized / publicized: recorded, and the privacy checks for cross-repo code (relatedForAudience, through
//     repoMetaOf) use the new visibility at once.
//
// Each change is recorded in the audit log, by "GitHub". A redelivery, or the second webhook (repository and
// organization), finds the change made already and does nothing: these handlers compare the state, not delivery ids.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// repoStopped says why prism does nothing by itself for a listed repository: GitHub archived or deleted it, or
// renamed it to a name prism lists already. "" when it works as usual. Its data is kept either way.
func repoStopped(c RepoCfg) string {
	switch c.GitHubState {
	case "archived":
		return "is archived on GitHub"
	case "deleted":
		return "was deleted on GitHub"
	case "moved":
		return "was renamed on GitHub to a name prism already lists"
	}
	return ""
}

// setGitHubState keeps what GitHub said happened to a listed repository (RepoCfg.GitHubState).
func setGitHubState(full, state string) error {
	return updateSettings(func(s *Settings) {
		for i := range s.Repos {
			if strings.EqualFold(s.Repos[i].Repo, full) {
				s.Repos[i].GitHubState = state
			}
		}
	})
}

// noteRepoEvent records what GitHub said in the audit log, with who did it on GitHub.
func noteRepoEvent(e *hookEvent, target string, detail map[string]any) {
	if detail == nil {
		detail = map[string]any{}
	}
	if by := e.H.Sender.Login; by != "" {
		detail["by"] = by
	}
	audit("GitHub", "repository."+e.Action, target, detail)
}

func notListed(e *hookEvent) (int, string) {
	return 200, e.Owner + "/" + e.Name + " is not enabled in prism: ignored"
}

// hookRepoArchived: repository "archived" or "unarchived".
func hookRepoArchived(e *hookEvent) (int, string) {
	if !e.Listed {
		return notListed(e)
	}
	c, want := e.Cfg, ""
	if e.Action == "archived" {
		want = "archived"
	}
	switch {
	case c.GitHubState != "" && c.GitHubState != "archived": // deleted or moved: an admin decides that first
		return 200, "ignored: " + c.Repo + " " + repoStopped(c)
	case c.GitHubState == want:
		return 200, c.Repo + ": " + e.Action + " already"
	}
	if err := setGitHubState(c.Repo, want); err != nil {
		return 500, "saving " + c.Repo + ": " + err.Error() // the delivery is retried (recovery.go)
	}
	noteRepoEvent(e, c.Repo, nil)
	if want == "" {
		return 200, c.Repo + " is no longer archived: automatic reviews and polling are back on"
	}
	return 200, c.Repo + " is archived on GitHub: automatic reviews and polling stop (its data is kept)"
}

// repoAttention is what a "repo" work row keeps: what happened, and for a move the two names.
type repoAttention struct {
	Op   string `json:"op"` // deleted | move
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

// needsDecision puts a repository on the Problems page for an admin (once: a redelivery finds it there already).
func needsDecision(key, title string, body repoAttention, err attentionErr) {
	if w, ok := getWork(workID("repo", key)); ok && w.Status == "needs_attention" {
		return
	}
	workSet("repo", key, title, "running", body)
	workFailed("repo", key, title, err)
}

// repoGoneCheck is the watcher's pass's check that GitHub still answers for a listed repository. A 404 for the
// repository itself (deleted while no repository event reached prism, renamed away, or the App no longer installed on
// it) needs an admin: a "repo" row in Problems, once, whose Retry asks again; once GitHub answers, the row is done.
// false when it is gone: the rest of the pass would only fail the same way.
func repoGoneCheck(owner, name string) bool {
	key, err := repoKey(owner, name), repoGoneErr(owner, name)
	w, had := getWork(workID("repo", key))
	var b repoAttention
	if had {
		json.Unmarshal(w.body, &b)
	}
	if err == nil {
		if had && b.Op == "gone" && w.Status != "done" {
			workDone("repo", key)
		}
		return true
	}
	if !had || w.Status != "needs_attention" {
		title := owner + "/" + name + " can't be found on GitHub"
		workSet("repo", key, title, "running", repoAttention{Op: "gone"})
		workFailed("repo", key, title, err)
	}
	return false
}

// hookRepoDeleted: repository "deleted".
func hookRepoDeleted(e *hookEvent) (int, string) {
	if !e.Listed {
		return notListed(e)
	}
	c := e.Cfg
	if c.GitHubState != "deleted" {
		if err := setGitHubState(c.Repo, "deleted"); err != nil {
			return 500, "saving " + c.Repo + ": " + err.Error()
		}
		noteRepoEvent(e, c.Repo, nil)
	}
	why := c.Repo + " was deleted on GitHub"
	needsDecision(repoKey(e.Owner, e.Name), why, repoAttention{Op: "deleted"}, attentionErr{"repo_deleted", why})
	return 200, why + ": prism stopped everything for it and kept its data; an admin removes or keeps it (Problems)"
}

// movedFrom is the old owner/name of a renamed or transferred repository, from the payload ("" when it says none).
func movedFrom(e *hookEvent) string {
	ch := e.H.Changes
	switch {
	case ch == nil:
	case ch.Repository != nil && ch.Repository.Name != nil && ch.Repository.Name.From != "":
		return e.Owner + "/" + ch.Repository.Name.From
	case ch.Owner != nil && ch.Owner.From.Organization != nil && ch.Owner.From.Organization.Login != "":
		return ch.Owner.From.Organization.Login + "/" + e.Name
	case ch.Owner != nil && ch.Owner.From.User != nil && ch.Owner.From.User.Login != "":
		return ch.Owner.From.User.Login + "/" + e.Name
	}
	return ""
}

// hookRepoMoved: repository "renamed" or "transferred".
func hookRepoMoved(e *hookEvent) (int, string) {
	to := e.H.Repository.FullName
	from := movedFrom(e)
	if from == "" {
		return 200, "no old name in the payload: ignored"
	}
	fo, fn, _ := strings.Cut(from, "/")
	old, listed := repoConfig(fo, fn)
	switch {
	case !listed && e.Listed: // moved already (a redelivery, the other webhook)
		return 200, to + " is listed under its new name already"
	case !listed:
		return 200, from + " is not enabled in prism: ignored"
	}
	code, msg := moveListed(old.Repo, to)
	if code == 200 {
		noteRepoEvent(e, to, map[string]any{"from": old.Repo})
	}
	return code, msg
}

// moveListed moves a listed repository to its new name, or says why it couldn't: the new name is listed already
// (needs attention; the old listing stops), or a failure recovery.go retries.
func moveListed(from, to string) (int, string) {
	key := strings.ToLower(from)
	title := from + " was renamed on GitHub to " + to
	body := repoAttention{Op: "move", From: from, To: to}
	err := moveRepo(from, to)
	var ae attentionErr
	switch {
	case err == nil:
		workDone("repo", key)
		return 200, "moved " + from + " to " + to + ": its settings, rules, links, reviews and pending work"
	case errors.As(err, &ae):
		if serr := setGitHubState(from, "moved"); serr != nil { // two listings of one repository would review it twice
			log.Printf("stopping %s: %v", from, serr)
		}
		needsDecision(key, title, body, ae)
		return 200, ae.why + ": an admin decides (Problems)"
	}
	workSet("repo", key, title, "running", body)
	workFailed("repo", key, title, err)
	return 202, "moving " + from + " to " + to + " failed, prism tries again: " + err.Error()
}

// moveRepo renames a listed repository from one owner/name to another: its settings, and every row prism keeps
// about it (repoTables, reviews, its learnings chat, links, cross-repo rules and follow-ups, handled comments and
// pending work), in one transaction. The new name being listed already is an attentionErr.
func moveRepo(from, to string) error {
	ok, nk := strings.ToLower(from), strings.ToLower(to)
	taken := false
	err := updateSettingsWith(func(s *Settings) {
		taken = ok != nk && slices.ContainsFunc(s.Repos, func(c RepoCfg) bool { return strings.EqualFold(c.Repo, to) })
		if taken {
			return
		}
		for i := range s.Repos {
			if strings.EqualFold(s.Repos[i].Repo, from) {
				s.Repos[i].Repo = to
				if s.Repos[i].GitHubState == "moved" { // stopped while its new name was taken: on again (archived stays)
					s.Repos[i].GitHubState = ""
				}
			}
		}
		if h, had := s.TriggerRepos[ok]; had && ok != nk { // its Action trigger token follows it
			delete(s.TriggerRepos, ok)
			s.TriggerRepos[nk] = h
		}
	}, func(ctx context.Context, tx pgx.Tx) error {
		if taken {
			return attentionErr{"repo_taken", from + " was renamed on GitHub to " + to + ", which prism already lists"}
		}
		if ok == nk { // only the spelling changed: the rows are keyed in lower case
			return nil
		}
		return moveRepoRows(ctx, tx, ok, to)
	})
	if err != nil {
		return err
	}
	forgetStats() // its decisions carry the new name now
	// what is in memory follows: a review saved from memory later writes the new name, not the old
	no, nn, _ := strings.Cut(to, "/")
	for _, rv := range cachedReviews() {
		rv.mu.Lock()
		moved := repoKey(rv.PR.Owner, rv.PR.Repo) == ok
		if moved {
			rv.PR.Owner, rv.PR.Repo = no, nn
		}
		rv.mu.Unlock()
		if moved {
			rv.save()
		}
	}
	if v, had := repoMetas.Load(ok); had {
		repoMetas.Store(nk, v)
	}
	return nil
}

// moveRepoRows moves the rows of oldKey (lower case) to the new owner/name, inside tx.
func moveRepoRows(ctx context.Context, tx pgx.Tx, oldKey, to string) error {
	nk := strings.ToLower(to)
	no, nn, _ := strings.Cut(to, "/")
	type stmt struct {
		q    string
		args []any
	}
	var stmts []stmt
	for _, t := range repoTables {
		stmts = append(stmts, stmt{`UPDATE ` + t + ` SET repo = $2 WHERE lower(repo) = $1`, []any{oldKey, nk}})
	}
	// pending work names the repository in its target ("example/api", "example/api#7", "learn-merged example/api#7",
	// "example/api issue_comment 12"); reviews, posts and threads name a review, deliveries an id, and this repository's
	// own "repo" row stays where its Retry finds it
	re := `(^| )` + regexp.QuoteMeta(oldKey) + `(?=$|[ #])`
	stmts = append(stmts,
		stmt{`UPDATE reviews SET repo = $2, repo_name = $3,
			doc = jsonb_set(jsonb_set(doc, '{pr,owner}', to_jsonb($4::text)), '{pr,repo}', to_jsonb($5::text)),
			card = jsonb_set(jsonb_set(card, '{pr,owner}', to_jsonb($4::text)), '{pr,repo}', to_jsonb($5::text))
			WHERE lower(repo) = $1`, []any{oldKey, nk, to, no, nn}},
		// its learnings chat and repository chat, and who read how far in them (attention.go)
		stmt{`UPDATE messages SET thread = split_part(thread, ':', 1) || ':' || $2 WHERE thread IN ('repo:' || $1, 'repochat:' || $1)`, []any{oldKey, nk}},
		stmt{`UPDATE chat_reads SET thread = split_part(thread, ':', 1) || ':' || $2 WHERE thread IN ('repo:' || $1, 'repochat:' || $1)`, []any{oldKey, nk}},
		stmt{`UPDATE repo_edges SET from_repo = $2, updated_at = now() WHERE lower(from_repo) = $1`, []any{oldKey, to}},
		stmt{`UPDATE repo_edges SET to_repo = $2, updated_at = now() WHERE lower(to_repo) = $1`, []any{oldKey, to}},
		stmt{`UPDATE edge_rules SET from_repo = $2 WHERE lower(from_repo) = $1`, []any{oldKey, to}},
		stmt{`UPDATE edge_rules SET to_repo = $2 WHERE lower(to_repo) = $1`, []any{oldKey, to}},
		stmt{`UPDATE edge_cochanges SET from_repo = $2 WHERE lower(from_repo) = $1`, []any{oldKey, to}}, // what a linked repository must follow
		stmt{`UPDATE edge_cochanges SET to_repo = $2 WHERE lower(to_repo) = $1`, []any{oldKey, to}},
		stmt{`UPDATE handled_comments SET key = replace(key, ':' || $1 || ':', ':' || $2 || ':') WHERE strpos(key, ':' || $1 || ':') > 0`, []any{oldKey, nk}},
		stmt{`UPDATE work SET target = regexp_replace(target, $1, $2, 'i'), id = kind || ':' || regexp_replace(target, $1, $2, 'i'),
			body = CASE WHEN kind = 'edit' THEN body || jsonb_build_object('owner', $3::text, 'name', $4::text) ELSE body END, updated_at = now()
			WHERE status <> 'done' AND kind NOT IN ('repo', 'webhook', 'review', 'post', 'thread') AND target ~* $1`, []any{re, `\1` + nk, no, nn}},
	)
	for _, s := range stmts {
		if _, err := tx.Exec(ctx, s.q, s.args...); err != nil {
			return fmt.Errorf("moving %s to %s (%s): %w", oldKey, nk, strings.Fields(s.q)[1], err)
		}
	}
	return nil
}

// retryRepo is a "repo" row's Retry (recovery.go): a move is tried again; a deleted repository waits for an admin's
// Remove or Keep; one GitHub answered 404 for (repoGoneCheck) is asked about again.
func retryRepo(w Work) error {
	var b repoAttention
	json.Unmarshal(w.body, &b)
	o, n, _ := strings.Cut(w.Target, "/")
	c, listed := repoConfig(o, n)
	switch {
	case !listed: // removed meanwhile: nothing left to decide
		return nil
	case b.Op == "move":
		moveListed(c.Repo, b.To)
		return errLater // moveListed recorded how it ended: done, needs attention, or retried
	case c.GitHubState == "deleted":
		return attentionErr{"repo_deleted", c.Repo + " was deleted on GitHub"}
	case b.Op == "gone": // asked now, not the cached answer, which the next pass then reads
		defaultBranches.Lock()
		delete(defaultBranches.m, repoKey(o, n))
		defaultBranches.Unlock()
		return repoGoneErr(o, n)
	}
	return nil
}

// hookRepoVisibility: repository "privatized" or "publicized".
func hookRepoVisibility(e *hookEvent) (int, string) {
	private := e.Action == "privatized"
	vis := visibilityWord(private)
	full := e.H.Repository.FullName
	// what prism remembers of the repository (related.go) says the new visibility at once: a repository made
	// private is no longer read into a public pull request's review, even one that isn't listed but linked
	if v, ok := repoMetas.Load(strings.ToLower(full)); ok {
		seen := v.(metaSeen)
		seen.m.Private = private
		repoMetas.Store(strings.ToLower(full), seen)
	}
	if !e.Listed {
		return 200, full + " is " + vis + " now (not listed in prism)"
	}
	if e.Cfg.Visibility == vis {
		return 200, e.Cfg.Repo + " is " + vis + " already"
	}
	noteVisibility(e.Owner, e.Name, vis)
	noteRepoEvent(e, e.Cfg.Repo, map[string]any{"visibility": vis})
	return 200, e.Cfg.Repo + " is " + vis + " now"
}

// repoEventRoutes: an admin's decision on a repository GitHub deleted (the Problems page).
func repoEventRoutes(api registrar) {
	// Remove: it leaves Settings → Repositories; its data is kept (Delete repository… there deletes it)
	api("POST /api/problems/{id}/remove", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) { return repoDecide(r, false) }))
	// Keep: it stays listed and prism works for it again (it was restored on GitHub)
	api("POST /api/problems/{id}/keep", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) { return repoDecide(r, true) }))
}

func repoDecide(r *http.Request, keep bool) (any, error) {
	wk, ok := getWork(r.PathValue("id"))
	if !ok || wk.Kind != "repo" || wk.Status == "done" {
		return nil, codeErr{404, "no such problem"}
	}
	o, n, _ := strings.Cut(wk.Target, "/")
	c, listed := repoConfig(o, n)
	var err error
	switch {
	case !listed:
	case keep:
		err = setGitHubState(c.Repo, "")
	default:
		err = updateSettings(func(s *Settings) {
			s.Repos = slices.DeleteFunc(s.Repos, func(x RepoCfg) bool { return strings.EqualFold(x.Repo, c.Repo) })
		})
	}
	if err != nil {
		return nil, err
	}
	workDone("repo", wk.Target)
	noteAudit(r, cmp.Or(c.Repo, wk.Target))
	return map[string]bool{"ok": true}, nil
}
