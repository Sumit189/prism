package main

// The role lock. A repository's role (RepoCfg.Role: the one line every review reads as "what lives here") is written
// by indexing, from the index's summary. A role a person wrote is theirs: indexing, its refresh on merge and
// dreaming's "Refresh repo summaries" update the rest of the description but keep it, and dreaming asks an admin
// before replacing it (the "role" item in the learnings chat).
//
// A role counts as written by a person when an admin typed it in Settings → Repositories (handRole), or when it
// differs from the summary of the index that wrote it last (edited some other way): that is noticed the next time
// an index is saved, and the lock is stored then.

import (
	"fmt"
	"log"
	"strings"
)

// roleEdit is what a PUT of a repository's settings does to its role.
type roleEdit struct {
	text   string
	locked bool
}

// handRole reads the role an admin sent with a repository's settings: nil when absent or unchanged; a new text is
// locked; an empty one goes back to the index's summary (prism's words), unlocked.
func handRole(owner, name string, typed *string) *roleEdit {
	if typed == nil {
		return nil
	}
	t := clipRunes(strings.Join(strings.Fields(*typed), " "), 400)
	c, ok := repoConfig(owner, name)
	if !ok || t == c.Role {
		return nil
	}
	if t == "" {
		e := &roleEdit{}
		if ix := loadIndex(owner, name); ix != nil {
			e.text = ix.Summary
		}
		return e
	}
	return &roleEdit{text: t, locked: true}
}

// roleLocked: c's role was written by a person. prev is the index saved before this one (nil: none).
func roleLocked(c RepoCfg, prev *RepoIndex) bool {
	if c.RoleLocked {
		return true
	}
	return c.Role != "" && (prev == nil || c.Role != prev.Summary)
}

// setIndexRole makes a new index's summary the repository's role, unless a person wrote the role: then the role
// stays, the lock is stored (a hand edit noticed now), and the kept role is returned.
func setIndexRole(full string, prev *RepoIndex, summary string) (kept string) {
	if err := updateSettings(func(s *Settings) {
		for i := range s.Repos {
			c := &s.Repos[i]
			if !strings.EqualFold(c.Repo, full) {
				continue
			}
			if roleLocked(*c, prev) {
				c.RoleLocked, kept = true, c.Role
				continue
			}
			c.Role = summary
		}
	}); err != nil {
		log.Printf("index %s: saving the repository's role: %v", full, err)
	}
	return kept
}

// applyRoleItem applies an admin's kept "role" item: the role becomes the item's text. Kept as prism wrote it, prism
// keeps it current from then on; reworded, it is the admin's and stays locked. A role that changed since prism asked
// is refused.
func applyRoleItem(owner, name string, c RuleChange, by string) error {
	text := clipRunes(strings.Join(strings.Fields(c.Text), " "), 400)
	if text == "" {
		return codeErr{400, "a summary can't be empty"}
	}
	full, found, moved := owner+"/"+name, false, false
	err := updateSettings(func(s *Settings) {
		for i := range s.Repos {
			r := &s.Repos[i]
			if !strings.EqualFold(r.Repo, full) {
				continue
			}
			found = true
			if r.Role != c.Old {
				moved = true
				return
			}
			r.Role, r.RoleLocked = text, text != c.Data["summary"]
		}
	})
	switch {
	case err != nil:
		return err
	case !found:
		return codeErr{404, full + " is not added"}
	case moved:
		return codeErr{409, fmt.Sprintf("the summary of %s changed since prism asked; nothing was changed", full)}
	}
	return nil
}

func init() { registerDreamApply("role", applyRoleItem) }
