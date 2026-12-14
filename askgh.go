package main

// Confirming lessons on GitHub, the GitHub side (asks.go has the rules): what prism posts and edits, how it reads
// the answers (the webhook's comments, and a pass for reactions, which have no webhook event), and the commands
// people type. Every call uses the documented token: replies and comments need Pull requests and Issues write
// (prism has them to post reviews), reactions and comment lists need read, and who may decide is
// GET repos/{o}/{n}/collaborators/{login}/permission (canWrite), which needs only Metadata read.

import (
	"fmt"
	"log"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ---- GitHub calls (variables so tests may count them; by default they go to ghAPIBase) ----

type ghPosted struct {
	ID      int64  `json:"id"`
	HTMLURL string `json:"html_url"`
}

// askReply posts a reply in a review thread (top is the thread's first comment). id is 0 when GitHub accepted it but
// its answer was lost: the marker finds the comment on the next pass.
var askReply = func(owner, name string, num int, top int64, body string) (int64, string, error) {
	gh := newGH()
	var out ghPosted
	err := gh.write("POST", fmt.Sprintf("repos/%s/%s/pulls/%d/comments/%d/replies", owner, name, num, top), map[string]any{"body": body}, &out)
	if err == nil && out.ID != 0 {
		notePosted(kindReviewComment, out.ID)
	}
	return out.ID, out.HTMLURL, err
}

// askComment posts a comment in the pull request's conversation.
var askComment = func(owner, name string, num int, body string) (int64, string, error) {
	gh := newGH()
	var out ghPosted
	err := gh.write("POST", fmt.Sprintf("repos/%s/%s/issues/%d/comments", owner, name, num), map[string]any{"body": body}, &out)
	if err == nil && out.ID != 0 {
		notePosted(kindIssueComment, out.ID)
	}
	return out.ID, out.HTMLURL, err
}

// askEdit changes the text of one of prism's own questions.
var askEdit = func(owner, name, kind string, id int64, body string) error {
	path := fmt.Sprintf("repos/%s/%s/issues/comments/%d", owner, name, id)
	if kind == kindReviewComment {
		path = fmt.Sprintf("repos/%s/%s/pulls/comments/%d", owner, name, id)
	}
	return newGH().write("PATCH", path, map[string]any{"body": body}, nil)
}

// askGHComment is a comment as GitHub's REST lists and webhooks have it.
type askGHComment struct {
	ID          int64      `json:"id"`
	Body        string     `json:"body"`
	HTMLURL     string     `json:"html_url"`
	CreatedAt   string     `json:"created_at"`
	InReplyTo   int64      `json:"in_reply_to_id"`
	Association string     `json:"author_association"`
	User        ghHookUser `json:"user"`
}

type askGHReaction struct {
	ID        int64      `json:"id"`
	Content   string     `json:"content"` // +1 | -1 | laugh | ...
	CreatedAt string     `json:"created_at"`
	User      ghHookUser `json:"user"`
}

// ---- what prism posts ----

func askMarker(key string) string { return fmt.Sprintf("<!-- prism:ask key=%s -->", key) }

func quoteBlock(s string) string { return "> " + safeText(cleanLesson(s)) }

func mentionsOf(logins []string) string {
	var b strings.Builder
	for _, l := range logins {
		if ghLogin.MatchString(l) && !isBot(l) {
			b.WriteString("@" + l + " ")
		}
	}
	return b.String()
}

func dayWord(d int) string {
	if d == 1 {
		return "1 day"
	}
	return fmt.Sprintf("%d days", d)
}

// askThreadBody is the question in a lesson's own thread. mention is who it pings (only when it is first posted).
func askThreadBody(a *lessonAsk, mention []string) string {
	var b strings.Builder
	switch {
	case a.State == askAsking || a.State == askPosting || a.State == askQueued:
		b.WriteString("Merged. Before prism remembers this for future reviews of this repository:\n\n")
		b.WriteString(quoteBlock(a.Lesson) + "\n\n")
		if a.Update != nil {
			on := "on the update below"
			if a.Update.URL != "" {
				on = fmt.Sprintf("[on the update](%s)", a.Update.URL)
			}
			fmt.Fprintf(&b, "Updated after %s’s correction (it said %s). React 👍 %s to keep it as updated, or 👎 to drop it.\n\n", safeText(a.Update.By), quoteInline(a.Original), on)
		} else {
			fmt.Fprintf(&b, "%sReact 👍 to keep it, 👎 to drop it, or reply with a correction (for example “only in `billing/legacy`”). If nobody answers in %s, an admin decides.\n\n", mentionsOf(mention), dayWord(a.Days))
			cw := callWord()
			fmt.Fprintf(&b, "<sub>Only people with write access decide. You can also reply `%s keep`, `%s drop` or `%s change: <the rule as it should read>`.</sub>\n\n", cw, cw, cw)
		}
	default:
		b.WriteString("Merged. prism asked the people on this pull request about this lesson before remembering it:\n\n")
		b.WriteString(quoteBlock(a.Lesson) + "\n\n")
		b.WriteString(askStatusLine(a) + "\n\n")
	}
	b.WriteString(askMarker(a.Key))
	return b.String()
}

// askStatusLine says how an ask was settled, in its question once it is.
func askStatusLine(a *lessonAsk) string {
	who := safeText(a.DecidedBy)
	switch {
	case a.State == askAdmin && a.Outcome == "conflict":
		return "**An admin will decide:** people disagreed."
	case a.State == askAdmin && a.Outcome == "timeout":
		return fmt.Sprintf("**An admin will decide:** nobody answered in %s.", dayWord(a.Days))
	case a.State == askAdmin:
		return "**An admin will decide.**"
	case a.State == askConfirmed && a.Outcome == "admin_keep":
		return "**Kept** by an admin. prism follows it in future reviews of this repository."
	case a.State == askConfirmed && a.Outcome == "auto":
		return fmt.Sprintf("**Kept:** nobody answered in %s, so prism applied it.", dayWord(a.Days))
	case a.State == askConfirmed && a.Learned == "proposal":
		return fmt.Sprintf("**Confirmed** by %s. It is about security, data or a high-severity check, so an admin adds it to the rules.", who)
	case a.State == askConfirmed:
		return fmt.Sprintf("**Kept:** confirmed by %s. prism follows it in future reviews of this repository.", who)
	case a.State == askRejected && a.Outcome == "admin_drop":
		return "**Dropped** by an admin."
	case a.State == askRejected:
		return fmt.Sprintf("**Dropped:** %s asked prism not to learn it.", who)
	}
	return "**Learned** without asking."
}

// askSourceText is where a lesson in the PR comment came from.
func askSourceText(a *lessonAsk) string {
	switch {
	case a.ThreadURL != "":
		return fmt.Sprintf("[from this thread](%s)", a.ThreadURL)
	case a.Path != "":
		return "from prism’s comment on `" + strings.ReplaceAll(a.Path, "`", "") + "`"
	}
	return "from prism’s review"
}

// askListBody is the one comment in the pull request's conversation for the lessons without a thread of their own.
func askListBody(as []*lessonAsk, mention []string) string {
	slices.SortFunc(as, func(x, y *lessonAsk) int { return x.Item - y.Item })
	open := slices.ContainsFunc(as, func(a *lessonAsk) bool { return a.State == askAsking || a.State == askPosting })
	var b strings.Builder
	if open {
		b.WriteString("Merged. Before prism remembers what it learned from this pull request for future reviews of this repository:\n\n")
	} else {
		b.WriteString("Merged. prism asked the people on this pull request about what it learned from it:\n\n")
	}
	days := defaultAskDays
	for _, a := range as {
		days = a.Days
		fmt.Fprintf(&b, "%d. %s (%s)", a.Item, quoteInline(a.Lesson), askSourceText(a))
		if (a.State != askAsking && a.State != askPosting) || a.Update != nil {
			b.WriteString(" — **" + askStateWords(a) + "**")
		}
		b.WriteString("\n")
	}
	if open {
		b.WriteString("\n" + mentionsOf(mention))
		if len(as) == 1 {
			fmt.Fprintf(&b, "React 👍 to keep it, 👎 to drop it, or reply `%d: <a correction>`.", as[0].Item)
		} else {
			fmt.Fprintf(&b, "React 👍 to keep all of them or 👎 to drop all of them, or reply per lesson: `keep %d`, `drop %d`, or `%d: <a correction>`.", as[0].Item, as[0].Item, as[0].Item)
		}
		fmt.Fprintf(&b, " If nobody answers in %s, an admin decides.\n\n<sub>Only people with write access decide.</sub>\n", dayWord(days))
	}
	b.WriteString("\n" + askMarker(as[0].Key))
	return b.String()
}

// updateBody is prism's update after a correction: a 👍 on it keeps the lesson as updated.
func updateBody(a *lessonAsk) string {
	lead := "Updated"
	if a.TopID == 0 {
		lead = fmt.Sprintf("Updated lesson %d", a.Item)
	}
	return fmt.Sprintf("%s after %s’s correction:\n\n%s\n\nReact 👍 to this comment to keep it as updated, or 👎 to drop it.\n\n%s",
		lead, safeText(a.Update.By), quoteBlock(a.Lesson), askMarker(a.Update.Key))
}

// ---- posting ----

// postAsks posts a pull request's questions that aren't on GitHub yet: one reply in each lesson's own thread, one
// comment in the conversation for the rest. A question posted before a restart is found by its marker, not posted
// again. What fails is tried again by the next pass.
func postAsks(o, n string, num int) {
	askMu.Lock()
	defer askMu.Unlock()
	asks := loadAsks(`repo = $1 AND number = $2 AND state = 'posting'`, repoKey(o, n), num)
	if len(asks) == 0 {
		return
	}
	me := prismLogin()
	if me == "" { // it couldn't tell its own comments from people's
		log.Printf("asking about %s/%s#%d's lessons: prism's GitHub login can't be read right now; the next pass tries again", o, n, num)
		return
	}
	pt, err := fetchThreads(o, n, num)
	if err != nil {
		log.Printf("asking about %s/%s#%d's lessons: reading its threads: %v; the next pass tries again", o, n, num, err)
		return
	}
	threads := prismThreads(pt.Threads, me)
	mentioned, usedTop, items := map[string]bool{}, map[int64]bool{}, 0
	for _, x := range loadAsks(`repo = $1 AND number = $2`, repoKey(o, n), num) {
		if x.State == askPosting {
			continue
		}
		for _, l := range x.Asked {
			mentioned[strings.ToLower(l)] = true
		}
		if x.TopID != 0 {
			usedTop[x.TopID] = true
		}
		items = max(items, x.Item)
	}
	author := ""
	if rv := getReview(asks[0].ReviewID); rv != nil {
		author = rv.PR.Author
	}
	if author == "" {
		if pr, err := fetchPR(o, n, num); err == nil {
			author = pr.User.Login
		}
	}
	now := pollClock().UTC()
	start := func(a *lessonAsk) {
		a.State, a.AskedAt, a.DueAt = askAsking, now.Format(time.RFC3339), now.AddDate(0, 0, a.Days).Format(time.RFC3339)
	}
	var list []*lessonAsk
	for _, a := range asks {
		t, ok := threads[a.FP]
		if ok && a.ThreadURL == "" {
			a.ThreadURL = t.Comments.Nodes[0].URL
		}
		if !ok || a.Item != 0 || a.FP == "" || (a.TopID == 0 && usedTop[t.Comments.Nodes[0].DatabaseID]) {
			a.TopID = 0
			list = append(list, a)
			continue
		}
		a.TopID = t.Comments.Nodes[0].DatabaseID
		usedTop[a.TopID] = true
		if c := markedIn(t.Comments.Nodes, a.Key, me); c != nil { // posted before a restart
			a.CommentID, a.URL = c.DatabaseID, c.URL
		} else {
			people := askPeople(o, n, me, author, []*ghThread{&t}, mentioned)
			id, link, err := askReply(o, n, num, a.TopID, askThreadBody(a, people))
			if err != nil {
				log.Printf("asking about a lesson of %s/%s#%d in its thread: %v", o, n, num, err)
				saveAskLogged(a)
				continue
			}
			a.Asked = people
			if id == 0 { // GitHub took it; its marker finds it next time
				saveAskLogged(a)
				continue
			}
			a.CommentID, a.URL = id, link
		}
		start(a)
		a.addEvent(askEvent{Key: "asked", Kind: "asked", Text: "Asked in the thread", URL: a.URL, Eligible: true, Note: strings.Join(a.Asked, ", ")})
		saveAskLogged(a)
	}
	if len(list) == 0 {
		return
	}
	for _, a := range list {
		if a.Item == 0 {
			items++
			a.Item = items
		}
		a.Key = list[0].Key // one comment, one marker
	}
	if c := markedComment(o, n, num, list[0].Key, me, list[0].CreatedAt); c != nil {
		for _, a := range list {
			a.CommentID, a.URL = c.ID, c.HTMLURL
		}
	} else {
		var ts []*ghThread
		for _, a := range list {
			if t, ok := threads[a.FP]; ok {
				ts = append(ts, &t)
			}
		}
		people := askPeople(o, n, me, author, ts, mentioned)
		id, link, err := askComment(o, n, num, askListBody(list, people))
		for _, a := range list {
			a.Asked = people
		}
		if err != nil || id == 0 {
			if err != nil {
				log.Printf("asking about %s/%s#%d's lessons in its conversation: %v", o, n, num, err)
			}
			for _, a := range list {
				saveAskLogged(a)
			}
			return
		}
		for _, a := range list {
			a.CommentID, a.URL = id, link
		}
	}
	for _, a := range list {
		start(a)
		a.addEvent(askEvent{Key: "asked", Kind: "asked", Text: fmt.Sprintf("Asked in the pull request's conversation (lesson %d)", a.Item), URL: a.URL, Eligible: true, Note: strings.Join(a.Asked, ", ")})
		saveAskLogged(a)
	}
}

// askPeople is who a question mentions: the PR's author and the people who argued in the threads, once each across
// the round (mentioned), only people who can decide (askWriter), never bots or prism's own account, at most
// maxAskMentions.
func askPeople(o, n, me, author string, threads []*ghThread, mentioned map[string]bool) []string {
	cands := []string{author}
	for _, t := range threads {
		for i, c := range t.Comments.Nodes {
			if i == 0 || isPrismComment(kindReviewComment, c.DatabaseID, c.Author.Login, c.Body, me) {
				continue
			}
			cands = append(cands, c.Author.Login)
		}
		if t.ResolvedBy != nil {
			cands = append(cands, t.ResolvedBy.Login)
		}
	}
	out := []string{}
	for _, l := range cands {
		k := strings.ToLower(l)
		if !ghLogin.MatchString(l) || isBot(l) || sameLogin(l, me) || mentioned[k] {
			continue
		}
		if w, err := askWriter(o, n, l); err != nil || !w {
			continue
		}
		mentioned[k] = true
		out = append(out, l)
		if len(out) >= maxAskMentions {
			break
		}
	}
	return out
}

// markedIn finds prism's comment carrying the marker key among thread comments.
func markedIn(cs []ghThreadComment, key, me string) *ghThreadComment {
	m := askMarker(key)
	for i := range cs {
		c := &cs[i]
		if strings.Contains(c.Body, m) && isPrismComment(kindReviewComment, c.DatabaseID, c.Author.Login, c.Body, me) {
			return c
		}
	}
	return nil
}

// markedComment finds prism's comment carrying the marker key in the pull request's conversation, since a time.
func markedComment(o, n string, num int, key, me, since string) *askGHComment {
	var cs []askGHComment
	path := fmt.Sprintf("repos/%s/%s/issues/%d/comments?per_page=100", o, n, num)
	if t, err := time.Parse(time.RFC3339, since); err == nil {
		path += "&since=" + url.QueryEscape(t.Add(-time.Minute).UTC().Format(time.RFC3339))
	}
	if err := newGH().do("GET", path, nil, &cs); err != nil {
		log.Printf("looking for prism's question on %s/%s#%d: %v", o, n, num, err)
		return nil
	}
	m := askMarker(key)
	for i := range cs {
		c := &cs[i]
		if strings.Contains(c.Body, m) && isPrismComment(kindIssueComment, c.ID, c.User.Login, c.Body, me) {
			return c
		}
	}
	return nil
}

// refreshQuestion edits prism's question to show where its lessons stand. Called without askMu.
func refreshQuestion(a *lessonAsk) {
	if a.CommentID == 0 {
		return
	}
	o, n := a.owner(), a.name()
	askMu.Lock()
	items := loadAsks(`repo = $1 AND number = $2 AND comment_id = $3`, repoKey(o, n), a.Number, a.CommentID)
	askMu.Unlock()
	if len(items) == 0 {
		return
	}
	body := askListBody(items, nil)
	if a.TopID != 0 {
		body = askThreadBody(items[0], nil) // as it is now: an update may have been posted since
	}
	if err := askEdit(o, n, a.commentKind(), a.CommentID, body); err != nil {
		log.Printf("updating prism's question on %s#%d: %v", a.Repo, a.Number, err)
	}
}

// tellAdmin says, once per ask, that an admin will settle it. Lessons asked in one conversation comment that went
// to an admin together (a vote on that comment counts for each) are told in one comment.
func tellAdmin(x *lessonAsk) {
	askMu.Lock()
	a := getAsk(x.ID)
	if a == nil || a.Told {
		askMu.Unlock()
		return
	}
	items := []int{a.Item}
	a.Told = true
	saveAskLogged(a)
	if a.TopID == 0 && a.CommentID != 0 {
		for _, o := range loadAsks(`repo = $1 AND number = $2 AND comment_id = $3`, repoKey(a.owner(), a.name()), a.Number, a.CommentID) {
			if o.ID != a.ID && o.TopID == 0 && o.State == askAdmin && !o.Told {
				o.Told = true
				saveAskLogged(o)
				items = append(items, o.Item)
			}
		}
	}
	askMu.Unlock()
	text := "Thanks — an admin will settle this."
	if a.TopID == 0 {
		slices.Sort(items)
		var ns []string
		for _, k := range items {
			ns = append(ns, strconv.Itoa(k))
		}
		text = fmt.Sprintf("Thanks — an admin will settle lesson %s.", ns[0])
		if len(ns) > 1 {
			text = fmt.Sprintf("Thanks — an admin will settle lessons %s and %s.", strings.Join(ns[:len(ns)-1], ", "), ns[len(ns)-1])
		}
	}
	body := text + "\n\n" + askMarker(hashID(fmt.Sprintf("asktell|%d", a.ID))[:12])
	var err error
	if a.TopID != 0 {
		_, _, err = askReply(a.owner(), a.name(), a.Number, a.TopID, body)
	} else {
		_, _, err = askComment(a.owner(), a.name(), a.Number, body)
	}
	if err != nil {
		log.Printf("telling %s#%d that an admin will settle a lesson: %v", a.Repo, a.Number, err)
	}
}

// postUpdate posts the update of a corrected lesson, once (its marker is looked for first).
func postUpdate(id int64) {
	askMu.Lock()
	defer askMu.Unlock()
	a := getAsk(id)
	if a == nil || a.Update == nil || a.Update.ID != 0 || a.State != askAsking {
		return
	}
	o, n := a.owner(), a.name()
	me := prismLogin()
	if me == "" {
		return
	}
	var cid int64
	var link string
	if a.TopID != 0 {
		if pt, err := fetchThreads(o, n, a.Number); err == nil {
			for _, t := range pt.Threads {
				if len(t.Comments.Nodes) > 0 && t.Comments.Nodes[0].DatabaseID == a.TopID {
					if c := markedIn(t.Comments.Nodes, a.Update.Key, me); c != nil {
						cid, link = c.DatabaseID, c.URL
					}
				}
			}
		} else {
			log.Printf("updating a lesson on %s#%d: %v", a.Repo, a.Number, err)
			return
		}
	} else if c := markedComment(o, n, a.Number, a.Update.Key, me, a.Update.At); c != nil {
		cid, link = c.ID, c.HTMLURL
	}
	if cid == 0 {
		var err error
		if a.TopID != 0 {
			cid, link, err = askReply(o, n, a.Number, a.TopID, updateBody(a))
		} else {
			cid, link, err = askComment(o, n, a.Number, updateBody(a))
		}
		if err != nil || cid == 0 {
			if err != nil {
				log.Printf("updating a lesson on %s#%d: %v", a.Repo, a.Number, err)
			}
			return
		}
	}
	a.Update.ID, a.Update.URL = cid, link
	a.addEvent(askEvent{Key: fmt.Sprintf("update:%d", cid), Kind: "update", By: a.Update.By, Text: a.Lesson, URL: link, Eligible: true, Note: "prism posted the corrected lesson"})
	saveAskLogged(a)
}

// ---- who may decide ----

type writerEntry struct {
	ok bool
	at time.Time
}

var askWriters = newRecent[string, writerEntry](2000)

// askWriter: login can push to the repository (canWrite: GitHub's permission API, which needs only Metadata read),
// remembered for an hour. An error (GitHub couldn't say) is not remembered: the next read asks again.
func askWriter(o, n, login string) (bool, error) {
	if !ghLogin.MatchString(login) || isBot(login) {
		return false, nil
	}
	k := repoKey(o, n) + "|" + strings.ToLower(login)
	if e, ok := askWriters.get(k); ok && pollClock().Sub(e.at) < time.Hour {
		return e.ok, nil
	}
	w, err := canWrite(o, n, login)
	if err != nil {
		return false, err
	}
	askWriters.put(k, writerEntry{w, pollClock()})
	return w, nil
}

// assocMayWrite: a comment's author_association that may belong to someone with write access. OWNER, MEMBER and
// COLLABORATOR may (the permission API then decides: MEMBER and COLLABORATOR include read-only people); CONTRIBUTOR,
// FIRST_TIME_CONTRIBUTOR, FIRST_TIMER, MANNEQUIN and NONE never do. Empty (unknown): the permission API decides.
func assocMayWrite(assoc string) bool {
	switch strings.ToUpper(assoc) {
	case "", "OWNER", "MEMBER", "COLLABORATOR":
		return true
	}
	return false
}

// askEligible says whether a person's reply or reaction counts, and why not. An error: GitHub couldn't say whether
// they can write, so nothing is decided about it (the caller records nothing and reads it again later).
func askEligible(o, n, login, typ, assoc string) (bool, string, error) {
	switch {
	case typ == "Bot" || isBot(login):
		return false, "a bot", nil
	case !assocMayWrite(assoc):
		return false, "no write access (" + strings.ToLower(assoc) + ")", nil
	}
	w, err := askWriter(o, n, login)
	switch {
	case err != nil:
		return false, "", err
	case !w:
		return false, "no write access", nil
	}
	return true, "", nil
}

// ---- reading answers ----

// askCmd is what a reply says about a lesson.
type askCmd struct {
	Item int    // the lesson's number in the PR comment; 0: the one asked in the thread, or all of them
	Vote string // up | down | change (Text is the rule as it should read) | fix (Text is a correction for the model)
	Text string
}

var (
	askWordRe = regexp.MustCompile(`(?i)^(keep|drop|change)\b(?:\s+(?:all|them|it|this|everything))?(?:\s*(?:lesson\s*)?#?(\d{1,2})\b)?\s*(?:(?::|->|=>|\bto\b)\s*(.*)|[.!]*)$`)
	askItemRe = regexp.MustCompile(`^(\d{1,2})\s*:\s*(\S.*)$`)
)

// askText is a reply without HTML comments and quoted lines (people quote prism's question).
func askText(body string) string {
	var keep []string
	for _, l := range strings.Split(stripComments(body), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), ">") {
			keep = append(keep, l)
		}
	}
	return strings.TrimSpace(strings.Join(keep, "\n"))
}

// parseAskLine reads one line as a command: "keep", "drop 2", "@<app> keep", "@<app> change: <text>", and in the
// PR comment (list) "2: <correction>".
func parseAskLine(line string, list bool) (askCmd, bool) {
	l := strings.TrimSpace(line)
	if sp := triggerSpans(l); len(sp) > 0 && sp[0][0] == 0 {
		l = strings.TrimLeft(l[sp[0][1]:], " \t,:")
	}
	switch l {
	case "👍", "+1", ":+1:", ":thumbsup:":
		return askCmd{Vote: "up"}, true
	case "👎", "-1", ":-1:", ":thumbsdown:":
		return askCmd{Vote: "down"}, true
	}
	if list {
		if m := askItemRe.FindStringSubmatch(l); m != nil {
			k, _ := strconv.Atoi(m[1])
			return askCmd{Item: k, Vote: "fix", Text: strings.TrimSpace(m[2])}, true
		}
	}
	m := askWordRe.FindStringSubmatch(l)
	if m == nil {
		return askCmd{}, false
	}
	k, _ := strconv.Atoi(m[2])
	tail := strings.TrimSpace(m[3])
	switch strings.ToLower(m[1]) {
	case "keep", "drop":
		if tail != "" { // "keep it to billing only", "drop it to a warning": a correction, not a plain vote
			return askCmd{Item: k, Vote: "fix", Text: l}, true
		}
		if strings.EqualFold(m[1], "keep") {
			return askCmd{Item: k, Vote: "up"}, true
		}
		return askCmd{Item: k, Vote: "down"}, true
	}
	if t := strings.TrimSpace(strings.TrimPrefix(tail, ":")); t != "" { // "change to: x"
		return askCmd{Item: k, Vote: "change", Text: t}, true
	}
	return askCmd{}, false
}

// askCommands reads a reply: in a lesson's thread, a command on any line, else the whole reply is a correction for
// the model; in the conversation, the commands on its lines (anything else isn't about the lessons).
func askCommands(body string, list bool) []askCmd {
	text := askText(body)
	var out []askCmd
	for _, l := range strings.Split(text, "\n") {
		if c, ok := parseAskLine(l, list); ok {
			if !list {
				c.Item = 0
				return []askCmd{c}
			}
			out = append(out, c)
		}
	}
	if !list && text != "" {
		if len(triggerSpans(proseOf(text))) > 0 {
			return nil // a question to prism ("@<app> where is this used?"): a mention, not about the lesson
		}
		return []askCmd{{Vote: "fix", Text: clipRunes(text, 1500)}}
	}
	return out
}

func isLessonsCmd(body string) bool {
	c := callRegexps()
	return c != nil && c.lessons.MatchString(proseOf(stripComments(body)))
}

// askHook is the webhook's entry for comments on a pull request with open questions, and "@<app> lessons". ok is
// false when the comment isn't about lessons: the caller carries on (a review command, a mention, the watcher).
func askHook(event string, h ghHook, owner, name string) (int, string, bool) {
	if h.Action != "created" || h.Comment == nil {
		return 0, "", false
	}
	kind, num := kindIssueComment, 0
	switch {
	case event == "issue_comment" && h.Issue != nil && h.Issue.PullRequest != nil:
		num = h.Issue.Number
	case event == "pull_request_review_comment" && h.PullRequest != nil:
		kind, num = kindReviewComment, h.PullRequest.Number
	default:
		return 0, "", false
	}
	c := askGHComment{ID: h.Comment.ID, Body: h.Comment.Body, HTMLURL: h.Comment.HTMLURL, InReplyTo: h.Comment.InReplyTo,
		Association: h.Comment.AuthorAssociation, User: h.Comment.User}
	ok, msg, _ := handleAskComment(owner, name, num, kind, c) // not read now: the next pass reads it again
	if !ok {
		return 0, "", false
	}
	return 200, msg, true
}

// handleAskComment reads one comment on a pull request with open questions (from the webhook or the pass). handled
// is false when it isn't about the lessons; retry: it is, but couldn't be read now (GitHub couldn't say whether its
// author can write), and nothing was recorded.
func handleAskComment(o, n string, num int, kind string, c askGHComment) (handled bool, msg string, retry bool) {
	if isLessonsCmd(c.Body) {
		return lessonsCommand(o, n, num, kind, c)
	}
	askMu.Lock()
	// every ask of the pull request, decided ones too: a command about a lesson already decided is answered by
	// nothing, rather than taken for a question to prism
	asks := loadAsks(`repo = $1 AND number = $2 AND state NOT IN ('queued', 'posting')`, repoKey(o, n), num)
	var targets map[int]*lessonAsk // by item (0: the thread's)
	var cmds []askCmd
	if kind == kindReviewComment {
		for _, a := range asks {
			if a.TopID != 0 && a.TopID == c.InReplyTo && c.ID > a.CommentID {
				targets = map[int]*lessonAsk{0: a}
			}
		}
		if targets != nil {
			cmds = askCommands(c.Body, false)
		}
	} else {
		for _, a := range asks {
			if a.TopID == 0 && a.CommentID != 0 && c.ID > a.CommentID {
				if targets == nil {
					targets = map[int]*lessonAsk{}
				}
				targets[a.Item] = a
			}
		}
		if targets != nil {
			cmds = askCommands(c.Body, true)
		}
	}
	if len(cmds) == 0 {
		askMu.Unlock()
		return false, "", false
	}
	if !slices.ContainsFunc(slices.Collect(maps.Values(targets)), func(a *lessonAsk) bool { return a.State == askAsking }) {
		askMu.Unlock()
		if slices.ContainsFunc(cmds, func(c askCmd) bool { return c.Vote != "fix" }) {
			return true, "lesson answer ignored: already decided", false
		}
		return false, "", false // a reply after the decision: the conversation carries on as usual
	}
	login := c.User.Login
	me := prismLogin()
	if me == "" || isPrismComment(kind, c.ID, login, c.Body, me) {
		askMu.Unlock()
		return true, "lesson answer ignored: prism's own comment, or prism's login can't be read right now", false
	}
	eligible, why, err := askEligible(o, n, login, c.User.Type, c.Association)
	if err != nil {
		askMu.Unlock()
		return true, "lesson answer by " + login + " not read yet: " + err.Error(), true
	}
	var effs []askEffect
	type fix struct {
		id  int64
		key string
	}
	var fixes []fix
	changed := map[int64]*lessonAsk{}
	for _, cmd := range cmds {
		var to []*lessonAsk
		switch {
		case kind == kindReviewComment:
			to = []*lessonAsk{targets[0]}
		case cmd.Item != 0:
			if a := targets[cmd.Item]; a != nil {
				to = []*lessonAsk{a}
			}
		case cmd.Vote == "up" || cmd.Vote == "down" || len(targets) == 1:
			for _, a := range targets {
				to = append(to, a)
			}
		}
		for _, a := range to {
			if a.State != askAsking {
				continue
			}
			key := fmt.Sprintf("c:%s:%d", kind, c.ID)
			if kind == kindIssueComment {
				key += fmt.Sprintf(":%d", a.Item)
			}
			e := askEvent{Key: key, Kind: "comment", By: login, ID: c.ID, URL: c.HTMLURL, Text: clipRunes(cmp1(cmd.Text, askText(c.Body)), 1500),
				Vote: cmd.Vote, Eligible: eligible, Note: why}
			if eligible && cmd.Vote == "fix" {
				e.Vote = "pending"
			}
			if !eligible && cmd.Vote == "fix" {
				e.Vote = "none"
			}
			if !a.addEvent(e) {
				continue // the webhook and the pass both brought it
			}
			changed[a.ID] = a
			if !eligible {
				continue
			}
			switch cmd.Vote {
			case "change": // the rule as it should read, from someone who may decide: kept as they wrote it
				a.Lesson = cleanLesson(cmd.Text)
				if err := a.confirm("changed", login); err != nil {
					log.Printf("lesson ask %d: %v", a.ID, err)
					continue
				}
				saveAskLogged(a)
				effs = append(effs, askEffect{edit: a})
			case "fix":
				fixes = append(fixes, fix{a.ID, key})
			}
		}
	}
	for _, a := range changed {
		saveAskLogged(a)
		effs = append(effs, a.evaluate()...)
	}
	askMu.Unlock()
	runEffects(effs)
	for _, f := range fixes {
		askAsync(func() { fixAsk(f.id, f.key) })
	}
	if !eligible {
		return true, fmt.Sprintf("lesson answer by %s not counted: %s", login, why), false
	}
	return true, fmt.Sprintf("lesson answer by %s recorded", login), false
}

func cmp1(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// lessonsCommand answers "@<app> lessons" with what prism learned from the pull request: people with write access
// only, each comment once (the webhook and the passes share the mention key).
func lessonsCommand(o, n string, num int, kind string, c askGHComment) (bool, string, bool) {
	if _, listed := repoConfig(o, n); !listed {
		return false, "", false
	}
	me := prismLogin()
	login := c.User.Login
	switch {
	case me == "":
		return true, "lessons not answered: prism's GitHub login can't be read right now", false
	case isPrismComment(kind, c.ID, login, c.Body, me):
		return true, "ignored: prism's own comment", false
	}
	if ok, why, err := askEligible(o, n, login, c.User.Type, c.Association); err != nil {
		return true, "lessons not answered yet: " + err.Error(), true
	} else if !ok {
		return true, "lessons ignored: " + login + ": " + why, false
	}
	if !firstTimeKept(mentionKeyOf(o, n, c.ID)) {
		return true, "lessons already answered", false
	}
	noteMention(c.ID, true) // the conversation worker leaves it to this answer
	j := mentionJob{Owner: o, Name: n, Num: num, Event: "issue_comment", CommentID: c.ID, URL: c.HTMLURL, Body: c.Body, By: login}
	if kind == kindReviewComment {
		j.Event, j.TopID = "pull_request_review_comment", cmpID(c.InReplyTo, c.ID)
	}
	if err := postMentionReply(j, lessonsReply(o, n, num)); err != nil {
		log.Printf("lessons on %s/%s#%d: %v", o, n, num, err)
		return true, "lessons: " + err.Error(), false
	}
	return true, "listed what prism learned from the pull request", false
}

func cmpID(a, b int64) int64 {
	if a != 0 {
		return a
	}
	return b
}

// pollAsks reads a pull request with open questions: new replies (in the lessons' threads and the conversation) and
// the reactions on each question, all with conditional requests (a 304 costs no rate limit).
func pollAsks(o, n string, num int) {
	askMu.Lock()
	asks := loadAsks(`repo = $1 AND number = $2 AND state = 'asking'`, repoKey(o, n), num)
	since := ""
	for _, a := range loadAsks(`repo = $1 AND number = $2 AND body->>'asked_at' <> ''`, repoKey(o, n), num) {
		if since == "" || a.AskedAt < since {
			since = a.AskedAt
		}
	}
	askMu.Unlock()
	if len(asks) == 0 || since == "" {
		return
	}
	if t, err := time.Parse(time.RFC3339, since); err == nil {
		since = t.Add(-time.Minute).UTC().Format(time.RFC3339) // fixed for the round: the ETag stays valid
	}
	gh := newGH()
	threaded := slices.ContainsFunc(asks, func(a *lessonAsk) bool { return a.TopID != 0 })
	// a comment that couldn't be read now (retry) makes the next pass read its page again, not take GitHub's 304
	if threaded {
		var cs []askGHComment
		path := fmt.Sprintf("repos/%s/%s/pulls/%d/comments?since=%s&per_page=100", o, n, num, url.QueryEscape(since))
		changed, err := gh.getCond(path, &cs)
		if err != nil {
			log.Printf("lesson answers on %s/%s#%d: %v", o, n, num, err)
		} else if changed {
			again := false
			for _, c := range cs {
				if c.InReplyTo != 0 {
					_, _, retry := handleAskComment(o, n, num, kindReviewComment, c)
					again = again || retry
				}
			}
			if again {
				gh.forgetCond(path)
			}
		}
	}
	var cs []askGHComment
	path := fmt.Sprintf("repos/%s/%s/issues/%d/comments?since=%s&per_page=100", o, n, num, url.QueryEscape(since))
	changed, err := gh.getCond(path, &cs)
	if err != nil {
		log.Printf("lesson answers on %s/%s#%d: %v", o, n, num, err)
	} else if changed {
		again := false
		for _, c := range cs {
			_, _, retry := handleAskComment(o, n, num, kindIssueComment, c)
			again = again || retry
		}
		if again {
			gh.forgetCond(path)
		}
	}
	// reactions on each question still open, as things are after the replies
	askMu.Lock()
	cur := map[int64]string{}
	for _, a := range loadAsks(`repo = $1 AND number = $2 AND state = 'asking'`, repoKey(o, n), num) {
		if id := a.current(); id != 0 {
			cur[id] = a.commentKind()
		}
	}
	askMu.Unlock()
	ids := make([]int64, 0, len(cur))
	for id := range cur {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		kind := "issues"
		if cur[id] == kindReviewComment {
			kind = "pulls"
		}
		var rs []askGHReaction
		path := fmt.Sprintf("repos/%s/%s/%s/comments/%d/reactions?per_page=100", o, n, kind, id)
		changed, err := gh.getCond(path, &rs)
		if err != nil {
			log.Printf("reactions on %s/%s#%d: %v", o, n, num, err)
			continue
		}
		if changed && recordReactions(o, n, num, id, rs) {
			gh.forgetCond(path) // some reactions couldn't be read now: the next pass reads them all again
		}
	}
}

// recordReactions records 👍 and 👎 on a question (on) as votes of each ask it is the current question of. prism's
// own account never counts: a reaction carries no marker to tell a person on a shared account from prism. retry: a
// reaction was left unrecorded because GitHub couldn't say whether its author can write.
func recordReactions(o, n string, num int, on int64, rs []askGHReaction) (retry bool) {
	me := prismLogin()
	if me == "" {
		return true
	}
	askMu.Lock()
	var effs []askEffect
	for _, a := range loadAsks(`repo = $1 AND number = $2 AND state = 'asking'`, repoKey(o, n), num) {
		if a.current() != on {
			continue
		}
		added := false
		for _, r := range rs {
			vote := map[string]string{"+1": "up", "-1": "down"}[r.Content]
			login := r.User.Login
			if vote == "" || login == "" {
				continue
			}
			key := fmt.Sprintf("rx:%d:%s:%s", on, strings.ToLower(login), r.Content)
			if a.hasEvent(key) {
				continue
			}
			ok, why := false, "prism's own account"
			if !sameLogin(login, me) {
				var err error
				if ok, why, err = askEligible(o, n, login, r.User.Type, ""); err != nil {
					log.Printf("a reaction by %s on %s/%s#%d: %v", login, o, n, num, err)
					retry = true
					continue
				}
			}
			a.addEvent(askEvent{Key: key, Kind: "reaction", By: login, Vote: vote, On: on, At: r.CreatedAt, Eligible: ok, Note: why})
			added = true
		}
		if added {
			saveAskLogged(a)
			effs = append(effs, a.evaluate()...)
		}
	}
	askMu.Unlock()
	runEffects(effs)
	return retry
}
