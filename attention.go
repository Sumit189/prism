package main

// What waits for a person, and what they haven't read yet, across prism's chats: the Chat button's badge, the counts
// on the Learnings entry and on repository rows, and "(N)" in the tab title. Two separate things:
//
//   - waiting: something this person has to decide. For admins, everything only an admin decides: a pending rule
//     proposal in a learnings chat (a person's question, a merged PR's lessons, a maintainer's reply, nightly
//     dreaming's items, team learnings moves, links), a link proposal in the map chat, a repository chat's rule
//     suggestion nobody sent or ignored, a lesson asked on GitHub that waits for an admin (lesson_asks queued or
//     admin) and a link the index suggested (repo_edges suggested). For everyone, admins too, what prism proposed in a
//     review's chat in answer to their own question. It is read from the items themselves, so it clears the moment
//     the item is decided, wherever that happens.
//   - unread: prism's messages in a chat newer than the last one the person saw there (chat_reads, kept in the
//     database so it follows them across browsers). Only chats the person opened before count: a review chat they
//     never looked at isn't "unread".
//
// GET /api/attention answers both in one query; POST /api/attention/read records that a chat was seen.

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// attentionPending finds the messages that hold something to decide. The partial index messages_pending (storage.go)
// has the same text, so the query reads only those rows.
const attentionPending = `(body->'proposal'->>'status' = 'pending' OR body @> '{"proposals":[{"status":"pending"}]}' OR (body ? 'rule_suggestion' AND NOT body ?| array['rule_sent','rule_ignored']))`

// chatAttention is one chat's (or, for "asks:<repo>" and "links", one page's) count for a person.
type chatAttention struct {
	Waiting int      `json:"waiting"`
	Unread  int      `json:"unread"`
	Read    int64    `json:"read,omitempty"` // the newest message they had seen, when something is unread: where "New" goes
	IDs     []string `json:"ids,omitempty"`  // the messages waiting for them
	Repo    string   `json:"repo,omitempty"`
}

type attentionView struct {
	Chats     map[string]*chatAttention `json:"chats"`     // by thread: repo:<o/n>, repochat:<o/n>, review:<id>, map; asks:<o/n>, links
	Repos     map[string]int            `json:"repos"`     // waiting per repository (lower case), every chat and the lesson asks
	Learnings int                       `json:"learnings"` // waiting in the learnings chats and lesson asks: the Learnings entry
	Total     int                       `json:"total"`     // everything waiting for the person: the tab title
	Unread    int                       `json:"unread"`    // chats with something unread
}

// attentionOf is what waits for person (an email; for the token link the first-run account's, or "token link": requester) and what they haven't read.
func attentionOf(person string, admin bool) (attentionView, error) {
	v := attentionView{Chats: map[string]*chatAttention{}, Repos: map[string]int{}}
	chat := func(k string) *chatAttention {
		if v.Chats[k] == nil {
			v.Chats[k] = &chatAttention{}
		}
		return v.Chats[k]
	}
	// One statement: the pending messages (with the repository of a review's chat, and who asked the question a
	// review chat's answer answers), the unread counts of the chats the person opened, and, for admins, the lesson
	// asks and suggested links that wait for them.
	q := `WITH pend AS (SELECT thread, id, body FROM messages WHERE ` + attentionPending + ` AND ($2 OR thread LIKE 'review:%'))
	SELECT 'w', p.thread, p.id, p.body, coalesce(lower(r.repo), ''),
		coalesce((SELECT u.body->>'by' FROM messages u WHERE u.thread = p.thread AND u.id < p.id AND u.body->>'role' = 'user' ORDER BY u.id DESC LIMIT 1), '')
	FROM pend p LEFT JOIN reviews r ON p.thread LIKE 'review:%' AND r.id = substr(p.thread, 8)
	UNION ALL
	SELECT 'u', c.thread, c.last_id, to_jsonb(count(m.id)), '', '' FROM chat_reads c
		LEFT JOIN messages m ON m.thread = c.thread AND m.id > c.last_id AND m.body->>'role' = 'prism'
		WHERE c.person = $1 GROUP BY c.thread, c.last_id
	UNION ALL
	SELECT 'a', 'asks:' || repo, 0, to_jsonb(count(*)), repo, '' FROM lesson_asks WHERE $2 AND state IN ('queued', 'admin') GROUP BY repo
	UNION ALL
	SELECT 'l', 'links', 0, to_jsonb(count(*)), '', '' FROM repo_edges WHERE $2 AND status = 'suggested' HAVING count(*) > 0
	ORDER BY 2, 3` // a chat's waiting messages oldest first
	err := dbRows(q, []any{person, admin}, func(r pgx.Rows) error {
		var kind, thread, repo, asker string
		var id int64
		var body []byte
		if err := r.Scan(&kind, &thread, &id, &body, &repo, &asker); err != nil {
			return err
		}
		switch kind {
		case "w":
			review := strings.HasPrefix(thread, "review:")
			if review && asker != person { // a review chat's proposals wait for the person who asked
				return nil
			}
			n := waitingItems(body)
			if n == 0 {
				return nil
			}
			c := chat(thread)
			c.Waiting += n
			c.IDs = append(c.IDs, strconv.FormatInt(id, 10))
			if !review {
				repo = threadRepo(thread)
			}
			c.Repo = repo
		case "u":
			var n int
			json.Unmarshal(body, &n)
			if n > 0 {
				c := chat(thread)
				c.Unread, c.Read = n, id
				c.Repo = threadRepo(thread)
			}
		default: // lesson asks and suggested links: counts, on the Learnings page and the Map
			var n int
			json.Unmarshal(body, &n)
			c := chat(thread)
			c.Waiting, c.Repo = n, repo
		}
		return nil
	})
	for k, c := range v.Chats {
		v.Total += c.Waiting
		if c.Unread > 0 {
			v.Unread++
		}
		if c.Repo != "" && c.Waiting > 0 {
			v.Repos[c.Repo] += c.Waiting
		}
		if strings.HasPrefix(k, "repo:") || strings.HasPrefix(k, "asks:") {
			v.Learnings += c.Waiting
		}
	}
	return v, err
}

// waitingItems counts what one pending message asks: each open item of a per-item proposal (nightly dreaming), one
// for any other proposal or for a rule suggestion, and each pending proposal of a review or map chat answer.
func waitingItems(body []byte) int {
	var m struct {
		Proposal *struct {
			Status  string `json:"status"`
			PerItem bool   `json:"per_item"`
			Changes []struct {
				Status string `json:"status"`
			} `json:"changes"`
		} `json:"proposal"`
		Proposals []struct {
			Status string `json:"status"`
		} `json:"proposals"`
		RuleSuggestion string          `json:"rule_suggestion"`
		RuleSent       json.RawMessage `json:"rule_sent"`
		RuleIgnored    json.RawMessage `json:"rule_ignored"`
	}
	if json.Unmarshal(body, &m) != nil {
		return 0
	}
	n := 0
	if p := m.Proposal; p != nil && p.Status == "pending" {
		if !p.PerItem {
			n++
		}
		for _, c := range p.Changes {
			if p.PerItem && (c.Status == "" || c.Status == "pending") {
				n++
			}
		}
	}
	for _, p := range m.Proposals {
		if p.Status == "pending" {
			n++
		}
	}
	if m.RuleSuggestion != "" && m.RuleSent == nil && m.RuleIgnored == nil {
		n++
	}
	return n
}

// threadRepo is the repository a learnings or repository chat belongs to ("" for the others).
func threadRepo(thread string) string {
	for _, p := range []string{"repo:", "repochat:"} {
		if s, ok := strings.CutPrefix(thread, p); ok {
			return s
		}
	}
	return ""
}

// attentionThread checks a chat key from the page and spells it as its messages thread; "" when it names no chat.
func attentionThread(k string) string {
	if k == mapThread {
		return k
	}
	if len(k) > 300 {
		return ""
	}
	for _, p := range []string{"repo:", "repochat:"} {
		if s, ok := strings.CutPrefix(k, p); ok {
			if o, n, ok := strings.Cut(s, "/"); ok && o != "" && n != "" {
				return p + repoKey(o, n)
			}
		}
	}
	if s, ok := strings.CutPrefix(k, "review:"); ok && s != "" {
		return k
	}
	return ""
}

// markChatRead records that person saw the chat up to message id (0: its newest message). It never goes back, and a
// number past the chat's newest message counts as the newest.
func markChatRead(person, thread string, id int64) error {
	return dbExec(`INSERT INTO chat_reads (person, thread, last_id)
		VALUES ($1, $2, (SELECT coalesce(max(id), 0) FROM messages WHERE thread = $2 AND ($3::bigint <= 0 OR id <= $3::bigint)))
		ON CONFLICT (person, thread) DO UPDATE SET last_id = GREATEST(chat_reads.last_id, EXCLUDED.last_id), at = now()`, person, thread, id)
}

func attentionRoutes(api registrar) {
	api("GET /api/attention", func(w http.ResponseWriter, r *http.Request) (any, error) {
		return attentionOf(requester(r), whoFrom(r).Admin)
	})
	// Opening a chat (and new messages while it is open) marks it seen; the answer is the counts as they are now.
	api("POST /api/attention/read", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Chat string `json:"chat"`
			ID   string `json:"id"` // a message id, as the chats serve them; empty: the chat's newest
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		thread := attentionThread(in.Chat)
		if thread == "" {
			return nil, codeErr{400, "chat must be repo:<owner/name>, repochat:<owner/name>, review:<id> or map"}
		}
		id := int64(0)
		if in.ID != "" {
			var err error
			if id, err = strconv.ParseInt(in.ID, 10, 64); err != nil {
				return nil, codeErr{400, "id must be a message id"}
			}
		}
		if err := markChatRead(requester(r), thread, id); err != nil {
			return nil, err
		}
		return attentionOf(requester(r), whoFrom(r).Admin)
	})
}
