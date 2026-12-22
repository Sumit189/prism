package main

// Confirming lessons on GitHub, the GitHub side (asks.go has the rules): what prism posts and edits, how it reads
// the answers (the webhook's comments, and a pass for reactions, which have no webhook event), and the commands
// people type. Every call uses the documented token: replies and comments need Pull requests and Issues write
// (prism has them to post reviews), reactions and comment lists need read, and who may decide is
// GET repos/{o}/{n}/collaborators/{login}/permission (canWrite), which needs only Metadata read, then the pull
// request's reviewers (askEligible).

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- GitHub calls (variables so tests may count them; by default they go to ghAPIBase) ----

// askReply posts a reply in a review thread (top is the thread's first comment). id is 0 when GitHub accepted it but
// its answer was lost: the marker finds the comment on the next pass. (The posting itself: own.go.)
var askReply = func(owner, name string, num int, top int64, body string) (int64, string, error) {
	out, err := postThreadReply(owner, name, num, top, body)
	return out.ID, out.HTMLURL, err
}

// askComment posts a comment in the pull request's conversation.
var askComment = func(owner, name string, num int, body string) (int64, string, error) {
	out, err := postConversationComment(owner, name, num, body)
	return out.ID, out.HTMLURL, err
}

// askEdit changes the text of one of prism's own questions.
var askEdit = func(owner, name, kind string, id int64, body string) error {
	return editCommentText(owner, name, kind, id, body)
}

// askGHComment is a comment as GitHub's REST lists and webhooks have it.
type askGHComment struct {
	ID          int64      `json:"id"`
	Body        string     `json:"body"`
	HTMLURL     string     `json:"html_url"`
	CreatedAt   string     `json:"created_at"`
	UpdatedAt   string     `json:"updated_at"`
	InReplyTo   int64      `json:"in_reply_to_id"`
	Association string     `json:"author_association"`
	User        ghHookUser `json:"user"`
}

// at is when it says what it says now, by GitHub's clock.
func (c *askGHComment) at() string { return cmp.Or(c.UpdatedAt, c.CreatedAt) }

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

// askWho is who decides a lesson (askEligible), as the questions say it.
const askWho = "People who can write to this repository and this pull request’s reviewers"

// unansweredWords is what happens to a lesson nobody answers about (askTimeouts), for "If nobody answers ..., %s".
func unansweredWords(a *lessonAsk) string {
	if on, _ := autoLearn(a.owner(), a.name()); on && !a.needsAdminToo() {
		return "prism keeps it"
	}
	return "an admin decides"
}

// askThreadBody is the question in a lesson's own thread. mention is who it pings (only when it is first posted).
func askThreadBody(a *lessonAsk, mention []string) string {
	if a.Early { // under prism's answer, in the same comment (asks_early.go)
		return askReplyBody(a)
	}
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
			fmt.Fprintf(&b, "%sReact 👍 to keep it, 👎 to drop it, or reply with a correction (for example “only in `billing/legacy`”). If nobody answers in %s, %s.\n\n", mentionsOf(mention), dayWord(a.Days), unansweredWords(a))
			cw := callWord()
			fmt.Fprintf(&b, "<sub>%s decide. You can also reply `%s keep`, `%s drop` or `%s change: <the rule as it should read>`.</sub>\n\n", askWho, cw, cw, cw)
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
	case a.State == askWaiting:
		s := fmt.Sprintf("**Yes:** confirmed by %s.", who)
		if a.Outcome == "admin_keep" {
			s = "**Yes:** kept by an admin."
		} else if a.Outcome == "skipped" { // DecidedBy is an admin's email: never on GitHub
			s = "**Yes:** an admin chose not to ask."
		}
		if a.needsAdminToo() {
			return s + fmt.Sprintf(" It could switch off a check that protects users, so once this pull request merges into %s an admin adds it to the rules.", mainBranchCode(a))
		}
		return s + fmt.Sprintf(" prism follows it in future reviews once this pull request merges into %s.", mainBranchCode(a))
	case a.State == askConfirmed && a.Outcome == "admin_keep":
		return "**Kept** by an admin. prism follows it in future reviews of this repository."
	case a.State == askConfirmed && a.Outcome == "auto" && a.proposalWaits():
		return fmt.Sprintf("**An admin will decide:** nobody answered in %s, and it could switch off a check that protects users, so it isn't applied without one.", dayWord(a.Days))
	case a.State == askConfirmed && a.Outcome == "auto":
		return fmt.Sprintf("**Kept:** nobody answered in %s, so prism applied it.", dayWord(a.Days))
	case a.State == askConfirmed && a.proposalWaits():
		return fmt.Sprintf("**Confirmed** by %s. It could switch off a check that protects users, so an admin adds it to the rules.", who)
	case a.State == askConfirmed:
		return fmt.Sprintf("**Kept:** confirmed by %s. prism follows it in future reviews of this repository.", who)
	case a.State == askRejected && (a.Outcome == "closed" || a.Outcome == "gone"):
		return "**Not learned:** " + safeText(a.whyNot()) + "."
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
	days, unanswered := defaultAskDays, "prism keeps it"
	for _, a := range as {
		days = a.Days
		if w := unansweredWords(a); w != unanswered { // one that waits for an admin: said for all, the careful way
			unanswered = "an admin decides"
		}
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
		fmt.Fprintf(&b, " If nobody answers in %s, %s.\n\n<sub>%s decide.</sub>\n", dayWord(days), unanswered, askWho)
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
// again. A failure is the recovery policy's (recovery.go, "asks" work): retried with backoff, or shown in Problems.
func postAsks(o, n string, num int) {
	t := fmt.Sprintf("%s/%s#%d", o, n, num)
	workEnded("asks", t, "Lesson questions on "+t, postAsksErr(o, n, num))
}

func postAsksErr(o, n string, num int) (failed error) {
	lk := askLock(o, n, num)
	lk.Lock()
	defer lk.Unlock()
	asks := loadAsks(`repo = $1 AND number = $2 AND state = 'posting'`, repoKey(o, n), num)
	if len(asks) == 0 {
		return nil
	}
	me := prismLogin()
	if me == "" { // it couldn't tell its own comments from people's
		return fmt.Errorf("prism's GitHub login can't be read right now: %s", loginProblem())
	}
	pt, err := fetchThreads(o, n, num)
	if err != nil {
		return fmt.Errorf("reading the pull request's threads: %w", err)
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
		if a.waitsMerge() { // its days count from the merge
			a.State, a.AskedAt = askAsking, now.Format(time.RFC3339)
			setTalkLearned(a.ReviewID, a.FP, "asked")
			return
		}
		a.State, a.AskedAt, a.DueAt = askAsking, now.Format(time.RFC3339), now.AddDate(0, 0, a.Days).Format(time.RFC3339)
	}
	var list []*lessonAsk
	for _, a := range asks {
		t, ok := threads[a.FP]
		if ok && a.ThreadURL == "" {
			a.ThreadURL = t.Comments.Nodes[0].URL
		}
		if a.waitsMerge() && !ok {
			continue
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
			if a.Answer != "" && !a.Early { // prism's own reply had carried it after all: it stays that comment
				a.Early, a.MergedAt = true, now.Format(time.RFC3339)
			}
		} else if a.waitsMerge() && !(a.Team && a.mayPostTeam(pt.State, t, me)) { // the job that answers posts it, or the merge asks: only looked for here
			continue
		} else {
			var people []string
			if !a.waitsMerge() { // the people are still there before the merge
				people = askPeople(o, n, num, me, author, []*ghThread{&t}, mentioned)
			}
			id, link, err := askReply(o, n, num, a.TopID, askThreadBody(a, people))
			if err != nil {
				failed = cmp.Or(failed, fmt.Errorf("asking in a lesson's thread: %w", err))
				saveAskLogged(a)
				continue
			}
			a.Asked = people
			if id == 0 { // GitHub took it; its marker finds it next time
				saveAskLogged(a)
				continue
			}
			a.CommentID, a.URL, a.Reword = id, link, false // posted as it reads now
		}
		start(a)
		a.addEvent(askEvent{Key: "asked", Kind: "asked", Text: "Asked in the thread", URL: a.URL, Eligible: true, Note: strings.Join(a.Asked, ", ")})
		saveAskLogged(a)
	}
	if len(list) == 0 {
		return failed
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
		people := askPeople(o, n, num, me, author, ts, mentioned)
		id, link, err := askComment(o, n, num, askListBody(list, people))
		for _, a := range list {
			a.Asked = people
		}
		if err != nil || id == 0 { // id 0: GitHub took it; its marker finds it next time
			for _, a := range list {
				saveAskLogged(a)
			}
			if err != nil {
				return cmp.Or(failed, fmt.Errorf("asking in the pull request's conversation: %w", err))
			}
			return failed
		}
		for _, a := range list {
			a.CommentID, a.URL, a.Reword = id, link, false
		}
	}
	for _, a := range list {
		start(a)
		a.addEvent(askEvent{Key: "asked", Kind: "asked", Text: fmt.Sprintf("Asked in the pull request's conversation (lesson %d)", a.Item), URL: a.URL, Eligible: true, Note: strings.Join(a.Asked, ", ")})
		saveAskLogged(a)
	}
	return failed
}

// askPeople is who a question mentions: the PR's author and the people who argued in the threads, once each across
// the round (mentioned), only people who can decide (askEligible), never bots or prism's own account, at most
// maxAskMentions.
func askPeople(o, n string, num int, me, author string, threads []*ghThread, mentioned map[string]bool) []string {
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
		if ok, _, err := askEligible(o, n, num, l, "", ""); err != nil || !ok {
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

// refreshQuestion edits prism's question to show where its lessons stand. Called without its askLock.
func refreshQuestion(a *lessonAsk) {
	if a.CommentID == 0 {
		return
	}
	o, n := a.owner(), a.name()
	lk := askLock(o, n, a.Number)
	lk.Lock()
	items := loadAsks(`repo = $1 AND number = $2 AND comment_id = $3`, repoKey(o, n), a.Number, a.CommentID)
	lk.Unlock()
	if len(items) == 0 {
		return
	}
	body := askListBody(items, nil)
	if a.TopID != 0 {
		body = askThreadBody(items[0], nil) // as it is now: an update may have been posted since
	}
	edit := askEdit
	if a.Early { // it holds prism's answer too: a person's edit of it stays, and a failure is retried
		edit = editOwnComment
	}
	if err := edit(o, n, a.commentKind(), a.CommentID, body); err != nil {
		log.Printf("updating prism's question on %s#%d: %v", a.Repo, a.Number, err)
	}
}

// tellAdmin says, once per ask, that an admin will settle it. Lessons asked in one conversation comment that went
// to an admin together (a vote on that comment counts for each) are told in one comment.
func tellAdmin(x *lessonAsk) {
	lk := askLock(x.owner(), x.name(), x.Number)
	lk.Lock()
	a := getAsk(x.ID)
	if a == nil || a.Told {
		lk.Unlock()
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
	lk.Unlock()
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
	workEnded("asks", fmt.Sprintf("update %d", id), "Updated lesson question", postUpdateErr(id))
}

func postUpdateErr(id int64) error {
	a, lk := lockAsk(id)
	if a == nil {
		return nil
	}
	defer lk.Unlock()
	if a.Update == nil || a.Update.ID != 0 || a.State != askAsking {
		return nil
	}
	o, n := a.owner(), a.name()
	me := prismLogin()
	if me == "" {
		return fmt.Errorf("prism's GitHub login can't be read right now: %s", loginProblem())
	}
	var cid int64
	var link string
	if a.TopID != 0 {
		pt, err := fetchThreads(o, n, a.Number)
		if err != nil {
			return fmt.Errorf("reading the pull request's threads: %w", err)
		}
		for _, t := range pt.Threads {
			if len(t.Comments.Nodes) > 0 && t.Comments.Nodes[0].DatabaseID == a.TopID {
				if c := markedIn(t.Comments.Nodes, a.Update.Key, me); c != nil {
					cid, link = c.DatabaseID, c.URL
				}
			}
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
		if err != nil {
			return fmt.Errorf("posting the updated lesson: %w", err)
		}
		if cid == 0 { // GitHub took it; its marker finds it next time
			return nil
		}
	}
	a.Update.ID, a.Update.URL = cid, link
	a.addEvent(askEvent{Key: fmt.Sprintf("update:%d", cid), Kind: "update", By: a.Update.By, Text: a.Lesson, URL: link, Eligible: true, Note: "prism posted the corrected lesson"})
	saveAskLogged(a)
	return nil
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

// askWriterSays: a person (not a bot) who can write to the repository, and why not. An error: GitHub couldn't say.
func askWriterSays(o, n, login, typ, assoc string) (bool, string, error) {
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

// askEligible is who decides about a lesson, for every kind of answer (a reaction, keep or drop, a correction) and
// for who a question mentions: people who can write to the repository, and the people reviewing this pull request
// (askReviewer), whose word on what prism should remember from it is worth as much. Read when the answer is, never
// remembered with the question. It says why someone doesn't count; an error is GitHub not saying, and then nothing is
// decided (the caller records nothing and reads the answer again later). Only for lessons: commands, changes and
// whose reply teaches a lesson stay with canWrite. Called with the pull request's askLock held (it guards the
// reviewers remembered).
func askEligible(o, n string, num int, login, typ, assoc string) (bool, string, error) {
	ok, why, err := askWriterSays(o, n, login, typ, assoc)
	if ok || err != nil || typ == "Bot" || !ghLogin.MatchString(login) || isBot(login) {
		return ok, why, err
	}
	r, err := askReviewer(o, n, num, login)
	switch {
	case ghRefused(err): // it won't say later either
		return false, why + "; GitHub doesn't tell prism who reviews this pull request", nil
	case err != nil:
		return false, "", err
	case !r:
		return false, why + ", not a reviewer", nil
	}
	return true, "", nil
}

// ghRefused: GitHub answered that prism may not read this, or that it isn't there: asking again won't help.
func ghRefused(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && (ae.Status == 403 || ae.Status == 404 || ae.Status == 410) && classifyErr(err).Class == classPermanent
}

// prReviewers is who reviews a pull request, as GitHub last said.
type prReviewers struct {
	at       time.Time
	author   string
	private  bool
	asked    map[string]bool   // requested reviewers now (lower case)
	teams    []string          // requested teams now (slugs)
	reviewed map[string]string // who submitted a review -> their author_association
	// Submitting a review takes a person (or their team) off the requested ones. was and wasTeams are who was requested
	// before, read (events) only when it decides something: a review on a public repository by someone GitHub doesn't
	// call a member.
	events   bool
	was      map[string]bool
	wasTeams []string
	inTeam   map[string]bool // "<team slug>/<login>"
}

const (
	reviewersFor   = 5 * time.Minute  // a yes read from what prism remembers
	reviewersAgain = 30 * time.Second // a no is read again after this: they may have been asked, or reviewed, just now
)

var askReviewers = newRecent[string, *prReviewers](500)

// askReviewer: login reviews the pull request: requested as a reviewer (themselves, or through a team when GitHub lets
// prism read its members), or they submitted a review. Anyone can submit a review on a public repository, so there it
// counts only from someone GitHub calls a member or collaborator, or who had been requested. Never the pull request's
// author. Remembered for a few minutes per pull request, so strangers' answers cost next to nothing.
func askReviewer(o, n string, num int, login string) (bool, error) {
	k := fmt.Sprintf("%s#%d", repoKey(o, n), num)
	login = strings.ToLower(login)
	now := pollClock()
	if r, ok := askReviewers.get(k); ok && now.Sub(r.at) < reviewersFor {
		if yes, err := r.has(o, n, num, login); err != nil || yes || now.Sub(r.at) < reviewersAgain {
			return yes, err
		}
	}
	r, err := readReviewers(o, n, num)
	if err != nil {
		return false, err
	}
	r.at = now
	askReviewers.put(k, r)
	return r.has(o, n, num, login)
}

type ghTeam struct {
	Slug string `json:"slug"`
}

// readReviewers reads them with conditional requests: read again and again while someone who doesn't count has reacted,
// they mostly cost no rate limit.
func readReviewers(o, n string, num int) (*prReviewers, error) {
	gh := newGH()
	r := &prReviewers{asked: map[string]bool{}, reviewed: map[string]string{}, was: map[string]bool{}, inTeam: map[string]bool{}}
	var pr struct {
		User  ghHookUser   `json:"user"`
		Asked []ghHookUser `json:"requested_reviewers"`
		Teams []ghTeam     `json:"requested_teams"`
		Base  struct {
			Repo struct {
				Private bool `json:"private"`
			} `json:"repo"`
		} `json:"base"`
	}
	if _, err := gh.getCond(fmt.Sprintf("repos/%s/%s/pulls/%d", o, n, num), &pr); err != nil {
		return nil, err
	}
	r.author, r.private = strings.ToLower(pr.User.Login), pr.Base.Repo.Private // absent: taken as public, the strict way
	for _, u := range pr.Asked {
		r.asked[strings.ToLower(u.Login)] = true
	}
	for _, t := range pr.Teams {
		r.teams = append(r.teams, t.Slug)
	}
	for page := 1; page <= 10; page++ {
		var rs []struct {
			User        ghHookUser `json:"user"`
			State       string     `json:"state"`
			Association string     `json:"author_association"`
		}
		if _, err := gh.getCond(fmt.Sprintf("repos/%s/%s/pulls/%d/reviews?per_page=100&page=%d", o, n, num, page), &rs); err != nil {
			return nil, err
		}
		for _, x := range rs {
			if l := strings.ToLower(x.User.Login); l != "" && x.State != "PENDING" { // the last one: as GitHub calls them now
				r.reviewed[l] = strings.ToUpper(x.Association)
			}
		}
		if len(rs) < 100 {
			break
		}
	}
	return r, nil
}

func (r *prReviewers) has(o, n string, num int, login string) (bool, error) {
	if login == r.author { // their own pull request: they decide only with write access, which was asked first
		return false, nil
	}
	if r.asked[login] {
		return true, nil
	}
	assoc, reviewed := r.reviewed[login]
	if reviewed && (r.private || assoc == "OWNER" || assoc == "MEMBER" || assoc == "COLLABORATOR") {
		return true, nil
	}
	if ok, err := r.inAnyTeam(o, r.teams, login); ok || err != nil {
		return ok, err
	}
	if !reviewed {
		return false, nil
	}
	if err := r.readRequested(o, n, num); err != nil {
		return false, err
	}
	if r.was[login] {
		return true, nil
	}
	return r.inAnyTeam(o, r.wasTeams, login)
}

// readRequested reads who was requested over the pull request's life (and not taken off again by a person).
func (r *prReviewers) readRequested(o, n string, num int) error {
	if r.events {
		return nil
	}
	teams := map[string]bool{}
	for page := 1; page <= 10; page++ {
		var es []struct {
			Event string     `json:"event"`
			User  ghHookUser `json:"requested_reviewer"`
			Team  ghTeam     `json:"requested_team"`
		}
		if err := newGH().do("GET", fmt.Sprintf("repos/%s/%s/issues/%d/events?per_page=100&page=%d", o, n, num, page), nil, &es); err != nil {
			return err
		}
		for _, e := range es {
			if on := e.Event == "review_requested"; on || e.Event == "review_request_removed" {
				if e.User.Login != "" {
					r.was[strings.ToLower(e.User.Login)] = on
				}
				if e.Team.Slug != "" {
					teams[e.Team.Slug] = on
				}
			}
		}
		if len(es) < 100 {
			break
		}
	}
	for t, on := range teams {
		if on {
			r.wasTeams = append(r.wasTeams, t)
		}
	}
	r.events = true
	return nil
}

// inAnyTeam: login is an active member of one of the owner's teams. Reading a team needs the App's Members permission,
// which prism doesn't ask for: without it GitHub refuses, and that is a no (they count once they are requested by
// name, or have submitted a review, as above).
func (r *prReviewers) inAnyTeam(o string, teams []string, login string) (bool, error) {
	for _, t := range teams {
		k := t + "/" + login
		in, known := r.inTeam[k]
		if !known {
			var m struct {
				State string `json:"state"`
			}
			err := (&GH{app: true, owner: o}).do("GET", fmt.Sprintf("orgs/%s/teams/%s/memberships/%s", o, url.PathEscape(t), login), nil, &m)
			if err != nil && !ghRefused(err) {
				return false, err
			}
			in = err == nil && m.State == "active"
			r.inTeam[k] = in
		}
		if in {
			return true, nil
		}
	}
	return false, nil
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
		Association: h.Comment.AuthorAssociation, User: h.Comment.User, CreatedAt: h.Comment.CreatedAt, UpdatedAt: h.Comment.UpdatedAt}
	ok, msg, retry := handleAskComment(owner, name, num, kind, c)
	if !ok {
		return 0, "", false
	}
	if retry { // GitHub couldn't say whether its author can write, nothing recorded: the event is handled again (503)
		return 503, msg, true // a pass reads only PRs with open questions, so "@<app> lessons" would be lost otherwise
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
	// Most comments are on pull requests prism never asked about: those are told apart without askLock, which posting a
	// question holds while it talks to GitHub, so a webhook burst doesn't queue behind it. A question's row exists
	// before it is posted, so a comment that could answer one still takes the lock.
	var asked bool
	if dbScan(`SELECT EXISTS (SELECT 1 FROM lesson_asks WHERE repo = $1 AND number = $2)`, []any{repoKey(o, n), num}, &asked); !asked {
		return false, "", false
	}
	lk := askLock(o, n, num)
	lk.Lock()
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
		lk.Unlock()
		return false, "", false
	}
	if !slices.ContainsFunc(slices.Collect(maps.Values(targets)), (*lessonAsk).takesAnswers) {
		lk.Unlock()
		if slices.ContainsFunc(cmds, func(c askCmd) bool { return c.Vote != "fix" }) {
			return true, "lesson answer ignored: already decided", false
		}
		return false, "", false // a reply after the decision: the conversation carries on as usual
	}
	login := c.User.Login
	me := prismLogin()
	if me == "" || isPrismComment(kind, c.ID, login, c.Body, me) {
		lk.Unlock()
		return true, "lesson answer ignored: prism's own comment, or prism's login can't be read right now", false
	}
	eligible, why, err := askEligible(o, n, num, login, c.User.Type, c.Association)
	if err != nil {
		lk.Unlock()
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
			if !a.takesAnswers() {
				continue
			}
			key := fmt.Sprintf("c:%s:%d", kind, c.ID)
			if kind == kindIssueComment {
				key += fmt.Sprintf(":%d", a.Item)
			}
			e := askEvent{Key: key, Kind: "comment", By: login, ID: c.ID, URL: c.HTMLURL, Text: clipRunes(cmp1(cmd.Text, askText(c.Body)), 1500),
				Vote: cmd.Vote, Eligible: eligible, Note: why, At: c.at()} // GitHub's time, to order it with reactions
			if eligible && cmd.Vote == "fix" {
				e.Vote = "pending"
			}
			if !eligible && cmd.Vote == "fix" {
				e.Vote = "none"
			}
			old := a.oldAnswer(c.at())
			if old { // it answered what the question said before the lesson changed
				e.Eligible, e.Note = false, "about the earlier wording"
				if cmd.Vote == "fix" {
					e.Vote = "none"
				}
			}
			if !a.addEvent(e) {
				continue // the webhook and the pass both brought it
			}
			changed[a.ID] = a
			if !eligible || old {
				continue
			}
			switch cmd.Vote {
			case "change": // the rule as it should read, from someone who may decide: kept as they wrote it
				a.Lesson = cleanLesson(cmd.Text)
				effs = append(effs, a.takeUpdate()...)
				for i := range a.Events { // a correction not read yet was to the wording this replaces
					if x := &a.Events[i]; x.Vote == "pending" && x.ID < c.ID {
						x.Vote, x.Eligible, x.Note = "none", false, "about the earlier wording"
					}
				}
				if err := a.confirm("changed", login); err != nil {
					log.Printf("lesson ask %d: %v", a.ID, err)
					continue
				}
				saveAskLogged(a)
				effs = append(effs, askEffect{edit: a})
			case "fix":
				if a.State == askWaiting { // confirmed for the merge, and now corrected: open again while that is read
					a.undecide()
				}
				fixes = append(fixes, fix{a.ID, key})
			}
		}
	}
	for _, a := range changed {
		saveAskLogged(a)
		effs = append(effs, a.evaluate()...)
	}
	lk.Unlock()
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
	// a command to prism, not an answer about a lesson: people with write access only
	if ok, why, err := askWriterSays(o, n, login, c.User.Type, c.Association); err != nil {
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
	lk := askLock(o, n, num)
	lk.Lock()
	asks := loadAsks(`repo = $1 AND number = $2 AND `+askReadsReactions, repoKey(o, n), num)
	since := ""
	for _, a := range loadAsks(`repo = $1 AND number = $2 AND body->>'asked_at' <> ''`, repoKey(o, n), num) {
		if since == "" || a.AskedAt < since {
			since = a.AskedAt
		}
	}
	lk.Unlock()
	if len(asks) == 0 || since == "" || !pollEarly(asks) {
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
	// before the merge every question is in a thread: the conversation holds no answers yet
	if slices.ContainsFunc(asks, func(a *lessonAsk) bool { return !a.waitsMerge() }) {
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
	}
	readReactions(o, n, num) // as things are after the replies
}

// reactionLocks: one read of a pull request's reactions at a time (the pass, the merge). A list read earlier and
// recorded later would look like people taking their reactions back.
var reactionLocks [64]sync.Mutex

// readReactions reads the reactions on each question of a pull request that an answer can still change: open ones, a
// yes that waits for the merge, and until then what a reaction decided (it may be taken back). ok is false when some
// couldn't be read now (a later read may).
func readReactions(o, n string, num int) (ok bool) {
	if paused, _ := pollPaused(); paused {
		return false
	}
	rl := prLock(reactionLocks[:], o, n, num)
	rl.Lock()
	defer rl.Unlock()
	ok = true
	gh, lk := newGH(), askLock(o, n, num)
	lk.Lock()
	cur, uncounted := map[int64]string{}, map[int64]bool{}
	for _, a := range loadAsks(`repo = $1 AND number = $2 AND `+askReadsReactions, repoKey(o, n), num) {
		if id := a.current(); id != 0 {
			cur[id] = a.commentKind()
			// someone whose reaction didn't count may have been asked to review since: GitHub's list is the same then
			// (a 304), so it is gone through again
			uncounted[id] = uncounted[id] || slices.ContainsFunc(a.Events, func(e askEvent) bool {
				return !e.Eligible && !isBot(e.By) && strings.HasPrefix(e.Key, fmt.Sprintf("rx:%d:", id))
			})
		}
	}
	lk.Unlock()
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
			var ae *APIError
			if a := askOnComment(o, n, num, id); a != nil && errors.As(err, &ae) && ae.Status == 404 {
				if a.takesAnswers() && !a.votedYes() { // a yes given before the comment was deleted stands
					unask(a.ID) // someone deleted the comment: the merge asks about the lesson, as if it never was
				}
				continue
			}
			ok = ok && ghRefused(err) // it won't say later either
			log.Printf("reactions on %s/%s#%d: %v", o, n, num, err)
			continue
		}
		if (changed || uncounted[id]) && recordReactions(o, n, num, id, rs) {
			gh.forgetCond(path) // some reactions couldn't be read now: the next pass reads them all again
			ok = false
		}
	}
	return ok
}

// reactionKey is a reaction's key as an event.
func reactionKey(on int64, r askGHReaction) string {
	return fmt.Sprintf("rx:%d:%s:%s", on, strings.ToLower(r.User.Login), r.Content)
}

// recordReactions records 👍 and 👎 on a question (on) as votes of each ask it is the current question of, and those
// recorded before that are gone from rs, GitHub's whole list as read just now, as taken back. prism's
// own account never counts: a reaction carries no marker to tell a person on a shared account from prism. retry: a
// reaction was left unrecorded because GitHub couldn't say whether its author can write.
func recordReactions(o, n string, num int, on int64, rs []askGHReaction) (retry bool) {
	me := prismLogin()
	if me == "" {
		return true
	}
	lk := askLock(o, n, num)
	lk.Lock()
	var effs []askEffect
	for _, a := range loadAsks(`repo = $1 AND number = $2 AND `+askReadsReactions, repoKey(o, n), num) {
		if a.current() != on || (a.Reword && a.Update == nil) {
			continue
		}
		added := a.takeBack(on, rs)
		switch {
		case !a.takesAnswers(): // decided: only a reaction taken back opens it again
			if !added || !a.reopen() {
				continue
			}
		case added && a.State == askWaiting: // it may be what confirmed it: the votes left decide
			a.undecide()
		}
		back := added
		for _, r := range rs {
			vote := map[string]string{"+1": "up", "-1": "down"}[r.Content]
			login := r.User.Login
			if vote == "" || login == "" {
				continue
			}
			if a.Update == nil && a.WordedAt != "" && a.oldAnswer(r.CreatedAt) {
				continue // to the earlier wording of this comment
			}
			key := reactionKey(on, r)
			had := a.event(key)
			if had != nil && had.Eligible {
				continue
			}
			ok, why := false, "prism's own account"
			if !sameLogin(login, me) {
				var err error
				if ok, why, err = askEligible(o, n, num, login, r.User.Type, ""); err != nil {
					log.Printf("a reaction by %s on %s/%s#%d: %v", login, o, n, num, err)
					retry = true
					continue
				}
			}
			if had != nil { // it didn't count before: it does once its author became a reviewer
				if !ok {
					continue
				}
				a.Events = slices.DeleteFunc(a.Events, func(e askEvent) bool { return e.Key == key })
			}
			a.addEvent(askEvent{Key: key, Kind: "reaction", By: login, Vote: vote, On: on, At: r.CreatedAt, Eligible: ok, Note: why})
			added = true
		}
		if added {
			saveAskLogged(a)
			if back {
				effs = append(effs, askEffect{edit: a})
			}
			effs = append(effs, a.evaluate()...)
		}
	}
	lk.Unlock()
	runEffects(effs)
	return retry
}
