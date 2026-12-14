package main

// Pages: how lists that grow are read a page at a time.
//
//   - The review list pages by keyset, newest first: an opaque cursor holds the (created_at, id) of the last row
//     served, and the next page is the rows strictly older than it (reviews_list.go). New reviews arriving between
//     pages never shift what comes next, so a page never repeats or skips a review.
//   - Histories (chat messages, a review's progress feed) are read newest first: no cursor is the newest page,
//     ?before=<id> the page older than that id, and ?after=<id> what came after it (oldest first, what a page
//     polling for new messages asks). Each page is returned oldest first, the order it is read in, with
//     next_cursor: the id to pass back in the same parameter for the next page, "" when there is none.
//   - Rule versions are a list, newest first: no cursor is the newest page, ?before=<id> the page older than that
//     id; ?after is refused. Each page is returned newest first, and next_cursor is the oldest id served, "" when
//     there is none (learnimport.go).
//
// Every ?limit= is clamped to 1..maxPage.

import (
	"net/http"
	"strconv"
)

const maxPage = 100

// pageLimit is ?limit=, clamped to 1..maxPage; def when it is absent or not a number.
func pageLimit(r *http.Request, def int) int { return clampLimit(r.URL.Query().Get("limit"), def) }

// clampLimit is the number s, clamped to 1..maxPage; def when s is not a number.
func clampLimit(s string, def int) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		n = def
	}
	return min(max(n, 1), maxPage)
}

// histPage asks for one page of a history: the newest Limit items, or the Limit before the id Before, or the Limit
// after the id After.
type histPage struct {
	Before, After int64
	Limit         int
}

// histPageOf reads ?before, ?after and ?limit. Ids are positive; giving both before and after is a 400.
func histPageOf(r *http.Request, def int) (histPage, error) {
	p := histPage{Limit: pageLimit(r, def)}
	for k, dst := range map[string]*int64{"before": &p.Before, "after": &p.After} {
		v := r.URL.Query().Get(k)
		if v == "" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return p, codeErr{400, k + " must be an id from next_cursor or an item"}
		}
		*dst = n
	}
	if p.Before > 0 && p.After > 0 {
		return p, codeErr{400, "give before or after, not both"}
	}
	return p, nil
}

// pageOfIDs trims a page read with one row too many (limit+1, to learn whether there is more) and returns the
// cursor for the next page. ids are the rows' ids, oldest first. Read newest first (no after), the extra row is the
// oldest one and the cursor is the oldest id kept; read after an id, the extra row is the newest one and the cursor
// is the newest id kept.
func pageOfIDs[T any](items []T, ids []int64, p histPage) ([]T, string) {
	if len(items) <= p.Limit {
		return items, ""
	}
	if p.After > 0 {
		return items[:p.Limit], strconv.FormatInt(ids[p.Limit-1], 10)
	}
	k := len(items) - p.Limit
	return items[k:], strconv.FormatInt(ids[k], 10)
}
