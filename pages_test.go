package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

type msgPage struct {
	Messages   []map[string]any `json:"messages"`
	Events     []map[string]any `json:"events"`
	Versions   []map[string]any `json:"versions"`
	NextCursor string           `json:"next_cursor"`
	Running    any              `json:"running"`
}

func getHist(t *testing.T, h http.Handler, path string) msgPage {
	t.Helper()
	w := do(t, h, "GET", path, "", tok)
	if w.Code != 200 {
		t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
	}
	var p msgPage
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func idsOf(xs []map[string]any, key string) []int {
	out := []int{}
	for _, x := range xs {
		switch v := x[key].(type) {
		case string:
			n, _ := strconv.Atoi(v)
			out = append(out, n)
		case float64:
			out = append(out, int(v))
		}
	}
	return out
}

func span(from, to int) []int {
	out := []int{}
	for i := from; i <= to; i++ {
		out = append(out, i)
	}
	return out
}

func eqInts(a, b []int) bool { return fmt.Sprint(a) == fmt.Sprint(b) }

// checkHistory pages a history of n items numbered from first: the newest page, older pages by ?before= until
// next_cursor is empty, newer ones by ?after=, the limits clamped, and before with after refused.
func checkHistory(t *testing.T, h http.Handler, path, list, key string, first, n, def int) {
	t.Helper()
	get := func(q string) msgPage {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		return getHist(t, h, path+sep+q)
	}
	items := func(p msgPage) []map[string]any {
		return map[string][]map[string]any{"messages": p.Messages, "events": p.Events}[list]
	}
	last := first + n - 1
	p := get("")
	if got := idsOf(items(p), key); !eqInts(got, span(last-def+1, last)) {
		t.Fatalf("%s newest page: %v", path, got)
	}
	// older pages, oldest first within each, until the start; nothing twice, nothing skipped
	var all []int
	all = append(idsOf(items(p), key), all...)
	for cur := p.NextCursor; cur != ""; {
		q := get("limit=30&before=" + cur)
		all = append(idsOf(items(q), key), all...)
		cur = q.NextCursor
	}
	if !eqInts(all, span(first, last)) {
		t.Fatalf("%s paged back: %v", path, all)
	}
	// newer than an id (polling), oldest first, and a cursor when more remain
	if got := idsOf(items(get(fmt.Sprintf("after=%d", last-3))), key); !eqInts(got, span(last-2, last)) {
		t.Fatalf("%s after: %v", path, got)
	}
	q := get(fmt.Sprintf("after=%d&limit=2", first))
	if got := idsOf(items(q), key); !eqInts(got, span(first+1, first+2)) || q.NextCursor != strconv.Itoa(first+2) {
		t.Fatalf("%s after with more: %v %q", path, got, q.NextCursor)
	}
	// one item read again (the UI's historyOf.one): before=id+1&limit=1 is that item, the first one too, where
	// after=id-1 would be after=0, which reads the newest page
	if got := idsOf(items(get(fmt.Sprintf("before=%d&limit=1", first+1))), key); !eqInts(got, []int{first}) {
		t.Fatalf("%s one item again: %v", path, got)
	}
	if got := get(fmt.Sprintf("after=%d", last)); len(items(got)) != 0 || got.NextCursor != "" {
		t.Fatalf("%s after the newest: %+v", path, got)
	}
	for lim, want := range map[string]int{"0": 1, "-3": 1, "5000": min(100, n), "x": def} {
		if got := len(items(get("limit=" + lim))); got != want {
			t.Errorf("%s limit=%s: %d items, want %d", path, lim, got, want)
		}
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for _, bad := range []string{"before=1&after=2", "before=x", "after=-1"} {
		if w := do(t, h, "GET", path+sep+bad, "", tok); w.Code != 400 {
			t.Errorf("%s %s: %d", path, bad, w.Code)
		}
	}
}

func addMessages(t *testing.T, thread string, n int, mk func(i int) any) int {
	t.Helper()
	first := 0
	for i := range n {
		id, err := addMessage(thread, mk(i))
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = int(id)
		}
	}
	return first
}

// Every chat pages newest first, with ?before= for older messages and ?after= for new ones.
func TestHistoryPages(t *testing.T) {
	h := authServer(t)
	rv := &Review{ID: "hist1", Status: "done", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 1}}
	putReview(t, rv)
	first := addMessages(t, "review:hist1", 130, func(i int) any { return ChatMsg{Role: "user", Text: fmt.Sprint("m", i)} })
	checkHistory(t, h, "/api/reviews/hist1/chat", "messages", "id", first, 130, chatPage)

	first = addMessages(t, learnThread("acme", "api"), 75, func(i int) any { return LearnMsg{Role: "user", Text: fmt.Sprint("l", i)} })
	checkHistory(t, h, "/api/learnings/acme/api/chat", "messages", "id", first, 75, learnChatPage)

	first = addMessages(t, mapThread, 61, func(i int) any { return MapMsg{Role: "user", Text: fmt.Sprint("x", i)} })
	checkHistory(t, h, "/api/map/chat", "messages", "id", first, 61, mapChatPage)

	// a review's progress feed, by event number from 1
	for i := range 250 {
		rv.emit(Event{Phase: "review", Message: fmt.Sprint("e", i)})
	}
	checkHistory(t, h, "/api/reviews/hist1/events", "events", "seq", 1, 250, maxPage)
}

// A chat open in the dock reads what came in meanwhile: one message again by ?before=id+1 (the first message too),
// a read of newer messages when the counts say something newer than what's drawn came in, and again when the dock
// is opened once more. The UI has no test runner, so this reads app.js.
func TestUIChatReadsWhatCameIn(t *testing.T) {
	b, err := os.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{
		"h.one = async (id) => { const d = await get(q({ before: Number(id) + 1, limit: 1 }));",
		"const behind = (a.unread && Number(a.read) >= top) || (a.ids || []).some((id) => Number(id) > top);",
		"shown() { if (!started || paused || loaded) { paused = false; load(); }",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}

// Rule versions page newest first by ?before=.
func TestRuleVersionPages(t *testing.T) {
	h := authServer(t)
	for i := range 45 {
		if _, err := changeRules("acme/api", ruleMeta{Note: fmt.Sprint("v", i)}, func(string) (string, error) { return fmt.Sprint("- rule ", i), nil }); err != nil {
			t.Fatal(err)
		}
	}
	p := getHist(t, h, "/api/learnings/acme/api/versions")
	if len(p.Versions) != versionPage || p.Versions[0]["note"] != "v44" || p.NextCursor == "" {
		t.Fatalf("newest: %d %v %q", len(p.Versions), p.Versions[0], p.NextCursor)
	}
	notes := []string{}
	for cur := ""; ; {
		q := getHist(t, h, "/api/learnings/acme/api/versions?limit=7&before="+cur)
		for _, v := range q.Versions {
			notes = append(notes, v["note"].(string))
		}
		if cur = q.NextCursor; cur == "" {
			break
		}
	}
	if len(notes) != 45 || notes[0] != "v44" || notes[44] != "v0" {
		t.Fatalf("paged: %v", notes)
	}
	if w := do(t, h, "GET", "/api/learnings/acme/api/versions?after=3", "", tok); w.Code != 400 {
		t.Fatalf("after: %d", w.Code)
	}
}

// The event stream starts with the newest ?tail= events, each with its number, and carries new ones as they come.
func TestEventStreamTail(t *testing.T) {
	h := authServer(t)
	rv := &Review{ID: "sse1", Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 2}}
	putReview(t, rv)
	for i := range 150 {
		rv.emit(Event{Phase: "review", Message: fmt.Sprint("e", i)})
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// the token in a URL is refused on /api/ (proxies log URLs): the stream takes it in the header, as the UI sends it
	if res, err := http.Get(srv.URL + "/api/reviews/sse1/events?t=tok&tail=5"); err != nil || res.StatusCode < 400 {
		t.Fatalf("a token in the URL was accepted: %v %v", err, res.StatusCode)
	} else {
		res.Body.Close()
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/reviews/sse1/events?tail=5", nil)
	req.Header.Set("X-Token", "tok")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.Header.Get("Content-Encoding") != "" || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream headers: %v", res.Header)
	}
	sc := bufio.NewScanner(res.Body)
	var seqs []int
	for sc.Scan() && len(seqs) < 6 {
		if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			var e SeqEvent
			json.Unmarshal([]byte(d), &e)
			seqs = append(seqs, e.Seq)
			if len(seqs) == 5 {
				go rv.emit(Event{Phase: "verify", Message: "live"})
			}
		}
	}
	if !eqInts(seqs, span(146, 151)) {
		t.Fatalf("stream: %v", seqs)
	}
}

// JSON over gzipMin is gzipped for a client that accepts it, small JSON and clients that don't are not; a GET has a
// weak ETag, and If-None-Match with it is a 304 until the answer changes.
func TestGzipAndETag(t *testing.T) {
	h := authServer(t)
	seedReviews(t, 40, 3, time.Now())
	get := func(path string, hdr map[string]string) *httptest.ResponseRecorder {
		all := map[string]string{"X-Token": "tok"}
		for k, v := range hdr {
			all[k] = v
		}
		return do(t, h, "GET", path, "", all)
	}
	plain := get("/api/reviews", nil)
	if plain.Header().Get("Content-Encoding") != "" || plain.Body.Len() < gzipMin {
		t.Fatalf("plain: %v %d", plain.Header(), plain.Body.Len())
	}
	z := get("/api/reviews", map[string]string{"Accept-Encoding": "br, gzip;q=0.8"})
	if z.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(z.Header().Get("Vary"), "Accept-Encoding") || z.Header().Get("Content-Length") != "" {
		t.Fatalf("gzip headers: %v", z.Header())
	}
	zr, err := gzip.NewReader(bytes.NewReader(z.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(zr)
	if !bytes.Equal(body, plain.Body.Bytes()) || z.Body.Len() >= plain.Body.Len()/2 {
		t.Fatalf("gzip body: %d bytes from %d", z.Body.Len(), plain.Body.Len())
	}
	if w := get("/api/reviews", map[string]string{"Accept-Encoding": "gzip;q=0"}); w.Header().Get("Content-Encoding") != "" {
		t.Fatal("gzip;q=0 was gzipped")
	}
	if w := get("/api/usage", map[string]string{"Accept-Encoding": "gzip"}); w.Header().Get("Content-Encoding") != "" || w.Body.Len() >= gzipMin {
		t.Fatalf("small answer gzipped: %v", w.Header())
	}
	// ETag and 304
	etag := plain.Header().Get("ETag")
	if !strings.HasPrefix(etag, `W/"`) || z.Header().Get("ETag") != etag || plain.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("etag: %q %q %q", etag, z.Header().Get("ETag"), plain.Header().Get("Cache-Control"))
	}
	for _, inm := range []string{etag, strings.TrimPrefix(etag, "W/"), `"other", ` + etag, "*"} {
		w := get("/api/reviews", map[string]string{"If-None-Match": inm, "Accept-Encoding": "gzip"})
		if w.Code != 304 || w.Body.Len() != 0 || w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("If-None-Match %s: %d %d %v", inm, w.Code, w.Body.Len(), w.Header())
		}
	}
	for _, path := range []string{"/api/summary?tz=UTC", "/api/stats"} {
		a := get(path, nil)
		if b := get(path, map[string]string{"If-None-Match": a.Header().Get("ETag")}); a.Header().Get("ETag") == "" || b.Code != 304 {
			t.Fatalf("%s: %q %d", path, a.Header().Get("ETag"), b.Code)
		}
	}
	rv := seedReview(9999, 3, time.Now().Add(time.Minute), false) // the list changes: the old ETag no longer matches
	rv.save()
	if w := get("/api/reviews", map[string]string{"If-None-Match": etag}); w.Code != 200 || w.Header().Get("ETag") == etag {
		t.Fatalf("after a change: %d %q", w.Code, w.Header().Get("ETag"))
	}
	// a POST has no ETag; an error is not cached
	if w := do(t, h, "POST", "/api/reviews/nope/stop", "", tok); w.Header().Get("ETag") != "" {
		t.Fatal("an error has an ETag")
	}
	// the static UI is gzipped too, never twice, and a range request is served as it is
	js := do(t, h, "GET", "/app.js", "", map[string]string{"Accept-Encoding": "gzip"})
	if js.Header().Get("Content-Encoding") != "gzip" || js.Code != 200 {
		t.Fatalf("app.js: %d %v", js.Code, js.Header())
	}
	if _, err := gzip.NewReader(bytes.NewReader(js.Body.Bytes())); err != nil {
		t.Fatal(err)
	}
	if w := do(t, h, "GET", "/app.js", "", map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=0-9"}); w.Code != 206 || w.Header().Get("Content-Encoding") != "" || w.Body.Len() != 10 {
		t.Fatalf("range: %d %v %d", w.Code, w.Header(), w.Body.Len())
	}
	pre := compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(bytes.Repeat([]byte("x"), 4000))
	}))
	if w := do(t, pre, "GET", "/", "", map[string]string{"Accept-Encoding": "gzip"}); w.Body.Len() != 4000 {
		t.Fatalf("compressed twice: %d bytes", w.Body.Len())
	}
}
