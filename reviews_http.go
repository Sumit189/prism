package main

// The review endpoints: start, list, read, follow (SSE), stop, delete, post on GitHub, check GitHub for what happened
// to posted comments, and teach. Questions about a finding go to the review's chat (talk.go, rvchat.go). Registered
// from apiRoutes (server.go) through the same api wrapper as every other area.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func reviewRoutes(api registrar) {
	api("POST /api/reviews", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			URL     string `json:"url"`
			Depth   string `json:"depth"`   // "" (router picks quick or standard) | quick | standard | deep
			Confirm bool   `json:"confirm"` // required for deep and when usage is high
			Fresh   bool   `json:"fresh"`   // review from scratch, even with no new commits
			Recheck bool   `json:"recheck"` // re-check the findings of the last review (or of base) only
			Base    string `json:"base"`    // the review to continue from (optional)
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		o := reviewOpts{URL: in.URL, Depth: in.Depth, Confirm: in.Confirm, Run: RunOptions{Fresh: in.Fresh, RecheckOnly: in.Recheck}}
		if in.Base != "" {
			if o.Run.Base = getReview(in.Base); o.Run.Base == nil {
				return nil, codeErr{404, "no review " + in.Base}
			}
		}
		return startRunReply(w, o)
	})

	// Resume a failed or stopped review: a new review that runs only what it didn't finish.
	api("POST /api/reviews/{id}/resume", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, err := find(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Confirm bool `json:"confirm"`
		}
		if r.ContentLength != 0 {
			if err := decode(r, &in); err != nil {
				return nil, err
			}
		}
		nr, err := resumeReview(rv, in.Confirm, nil)
		if errors.As(err, new(confirmErr)) {
			writeJSON(w, 409, map[string]any{"error": err.Error(), "confirm": true})
			return nil, nil
		}
		if err != nil {
			var ce codeErr
			if errors.As(err, &ce) {
				return nil, err
			}
			return nil, codeErr{400, err.Error()}
		}
		return map[string]string{"id": nr.ID, "base_review": rv.ID}, nil
	})

	listRoutes(api) // GET /api/reviews (the list) and GET /api/summary: reviews_list.go

	// One review, with its pull request's state; a state older than two minutes is read again in the background.
	api("GET /api/reviews/{id}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, err := find(r)
		if err != nil {
			return nil, err
		}
		rv.mu.Lock()
		owner, name, num, replay := rv.PR.Owner, rv.PR.Repo, rv.PR.Number, rv.Replay
		rv.mu.Unlock()
		st := loadPRState(owner, name, num)
		if !replay {
			prStateRefresh(owner, name, num, st)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(withFields(rv.snapshot(), reviewPRFields(owner, name, num, st)))
		return nil, nil
	})

	api("POST /api/reviews/{id}/stop", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, err := find(r)
		if err != nil {
			return nil, err
		}
		if err := rv.stop(); err != nil {
			return nil, codeErr{409, err.Error()}
		}
		return map[string]bool{"ok": true}, nil
	})

	api("DELETE /api/reviews/{id}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, err := find(r)
		if err != nil {
			return nil, err
		}
		if err := rv.remove(); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	})

	// The review's progress feed. An EventSource (Accept: text/event-stream) gets the newest ?tail= events (default
	// and at most maxPage), then the new ones as they come, until the review ends; any other request gets a page of it
	// as JSON, {events, next_cursor}, read by ?before= / ?after= event numbers (pages.go).
	api("GET /api/reviews/{id}/events", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, err := find(r)
		if err != nil {
			return nil, err
		}
		if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			p, err := histPageOf(r, maxPage)
			if err != nil {
				return nil, err
			}
			evs, next := rv.eventPage(p)
			return map[string]any{"events": evs, "next_cursor": next}, nil
		}
		fl, ok := w.(http.Flusher)
		if !ok {
			return nil, fmt.Errorf("streaming unsupported")
		}
		tail := clampLimit(r.URL.Query().Get("tail"), maxPage)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		backlog, ch, unsub := rv.subscribe(tail)
		defer unsub()
		send := func(e SeqEvent) bool {
			b, _ := json.Marshal(e)
			fmt.Fprintf(w, "id: %d\ndata: %s\n\n", e.Seq, b)
			fl.Flush()
			return e.Phase == "done" || e.Phase == "error"
		}
		for _, e := range backlog {
			if send(e) {
				return nil, nil
			}
		}
		rv.mu.Lock()
		finished := rv.Status != "running"
		rv.mu.Unlock()
		if finished { // loaded from disk without a terminal event
			send(SeqEvent{Event: Event{At: time.Now().Format(time.RFC3339), Phase: map[bool]string{true: "error", false: "done"}[rv.Status == "error"], Message: rv.Error}})
			return nil, nil
		}
		ping := time.NewTicker(20 * time.Second)
		defer ping.Stop()
		for {
			select {
			case e := <-ch:
				if send(e) {
					return nil, nil
				}
			case <-ping.C:
				fmt.Fprint(w, ": ping\n\n")
				fl.Flush()
			case <-r.Context().Done():
				return nil, nil
			}
		}
	})

	api("POST /api/reviews/{id}/submit", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, err := find(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Event    string `json:"event"`
			Body     string `json:"body"`
			Comments []struct {
				FindingID string `json:"finding_id"`
				Body      string `json:"body"`
			} `json:"comments"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if !mayPost(whoFrom(r)) { // the rule applying a chat proposal follows too (rvchat.go)
			return nil, codeErr{403, "sign in to post a review"}
		}
		if in.Event != "COMMENT" && in.Event != "APPROVE" && in.Event != "REQUEST_CHANGES" {
			return nil, codeErr{400, "event must be COMMENT, APPROVE or REQUEST_CHANGES"}
		}
		// prism posts as its GitHub token's account, never as the member: an approval (or a block) under that
		// account could stand in for a second reviewer in branch protection, so only an admin may choose one.
		if in.Event != "COMMENT" && !whoFrom(r).Admin {
			return nil, codeErr{403, "only an admin can approve or request changes; post it as a comment"}
		}
		noteAudit(r, "", "pr", fmt.Sprintf("%s/%s#%d", rv.PR.Owner, rv.PR.Repo, rv.PR.Number), "event", in.Event, "comments", len(in.Comments))
		bodies := map[string]string{}
		for _, c := range in.Comments {
			bodies[c.FindingID] = c.Body
		}
		url, err := submitReview(rv, in.Event, in.Body, bodies, false)
		if err != nil {
			return nil, err
		}
		return map[string]string{"url": url}, nil
	})

	api("POST /api/reviews/{id}/learn", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, err := find(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Text      string `json:"text"`
			FindingID string `json:"finding_id"` // optional: also records the finding as dismissed
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		text := strings.TrimSpace(in.Text)
		if text == "" && in.FindingID == "" {
			return nil, codeErr{400, "empty learning"}
		}
		out := map[string]any{"ok": true}
		var f *Finding
		if in.FindingID != "" {
			proposed, err := recordDismiss(rv, in.FindingID, text)
			if err != nil {
				return nil, err
			}
			if proposed != "" {
				out["proposed"] = proposed
			}
			rv.mu.Lock()
			for _, x := range rv.Findings {
				if x.ID == in.FindingID {
					c := *x
					f = &c
				}
			}
			rv.mu.Unlock()
		}
		if text == "" {
			return out, nil
		}
		return out, addLearning(rv.PR.Owner, rv.PR.Repo, text, rv.PR.URL, f)
	})
	// Check GitHub now: refreshes what happened to this PR's posted comments without waiting for the poll.
	api("POST /api/reviews/{id}/watch", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv := getReview(r.PathValue("id"))
		if rv == nil {
			return nil, codeErr{404, "no such review"}
		}
		rv.mu.Lock()
		owner, name, num := rv.PR.Owner, rv.PR.Repo, rv.PR.Number
		rv.mu.Unlock()
		n, err := watchPRWith(owner, name, num, true)
		if err != nil {
			return nil, codeErr{502, "couldn't read the pull request's conversations from GitHub: " + err.Error()}
		}
		rv.mu.Lock()
		at := rv.WatchedAt
		rv.mu.Unlock()
		return map[string]any{"changed": n, "watched_at": at}, nil
	})
}

// startRunReply starts a run and answers for the API: {id}, 409 {error} to confirm, or 409 {error, base_review,
// base_head, no_new_commits: true} when the PR has no new commits since its last review.
func startRunReply(w http.ResponseWriter, o reviewOpts) (any, error) {
	rv, err := startRun(o)
	var nn noNewCommits
	if errors.As(err, &nn) {
		writeJSON(w, 409, map[string]any{"error": nn.Error(), "no_new_commits": true, "base_review": nn.base.ID, "base_head": reviewHead(nn.base)})
		return nil, nil
	}
	if errors.As(err, new(confirmErr)) { // "Start anyway" overrides only this: every other refusal stands
		writeJSON(w, 409, map[string]any{"error": err.Error(), "confirm": true})
		return nil, nil
	}
	var ce codeErr
	if errors.As(err, &ce) {
		return nil, err
	}
	if err != nil {
		return nil, codeErr{400, err.Error()}
	}
	return map[string]string{"id": rv.ID}, nil
}

// withFields adds fields to a JSON object.
func withFields(obj []byte, fields map[string]any) []byte {
	extra, _ := json.Marshal(fields)
	if len(obj) < 2 || obj[len(obj)-1] != '}' || len(extra) <= 2 {
		return obj
	}
	out := append([]byte(nil), obj[:len(obj)-1]...)
	if len(obj) > 2 {
		out = append(out, ',')
	}
	return append(append(out, extra[1:len(extra)-1]...), '}')
}

func find(r *http.Request) (*Review, error) {
	if rv := getReview(r.PathValue("id")); rv != nil {
		return rv, nil
	}
	return nil, codeErr{404, "review not found"}
}
