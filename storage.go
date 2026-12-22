package main

// Storage: everything prism keeps lives in one Postgres database. The schema below is the whole data model; it is
// created on start (CREATE … IF NOT EXISTS), so a new database needs nothing but a user that can create tables.
//
// The machine running prism keeps only caches it can rebuild: git clones, a running review's scratch folder and
// Claude's raw logs (for debugging).
//
// Conventions:
//   - repo columns hold "owner/name" in lower case (GitHub names are case-insensitive), from repoKey;
//   - what prism reads and writes whole is one jsonb or text value (a review, the settings, a repository's rules);
//     what it filters, pages or appends to is rows with indexed columns.
//
// The database's own address can't live in the database: it comes from PRISM_DATABASE_URL, or from
// <data>/database.json (0600), which `prism -db <url>` writes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const schemaSQL = `
-- Small documents read and written whole: settings, the Claude token, dreaming's and link learning's state.
CREATE TABLE IF NOT EXISTS config (
  key        text PRIMARY KEY,
  value      jsonb NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- Google sign-in sessions. id is the SHA-256 of the cookie, so the table never holds a usable cookie.
CREATE TABLE IF NOT EXISTS sessions (
  id         text PRIMARY KEY,
  email      text NOT NULL,
  name       text NOT NULL DEFAULT '',
  picture    text NOT NULL DEFAULT '',
  expires_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_expires ON sessions (expires_at);

-- A review: doc is the whole review (findings, walkthrough, explainer…); card is the few fields a list row shows.
-- The columns between them are copies of the review's fields that the list filters, searches, counts and sums in
-- SQL (reviews_list.go), written with the card on every save: repo_name is "owner/name" as GitHub spells it, held is
-- posting waits for a person (held by an admin, or prism's own post failed), and verified/uncertain/refuted are the
-- verifier's counts. search is what the list's search box matches, lower case.
CREATE TABLE IF NOT EXISTS reviews (
  id           text PRIMARY KEY,
  repo         text NOT NULL,
  number       integer NOT NULL,
  status       text NOT NULL,
  created_at   timestamptz NOT NULL,
  submitted    boolean NOT NULL DEFAULT false,
  replay       boolean NOT NULL DEFAULT false,
  repo_name    text NOT NULL DEFAULT '',
  title        text NOT NULL DEFAULT '',
  author       text NOT NULL DEFAULT '',
  risk         text NOT NULL DEFAULT '',
  held         boolean NOT NULL DEFAULT false,
  stopped      boolean NOT NULL DEFAULT false,
  submitted_at timestamptz,
  verified     integer NOT NULL DEFAULT 0,
  uncertain    integer NOT NULL DEFAULT 0,
  refuted      integer NOT NULL DEFAULT 0,
  search       text GENERATED ALWAYS AS (lower(title || ' ' || repo || ' #' || number::text || ' ' || author)) STORED,
  card         jsonb NOT NULL,
  doc          jsonb NOT NULL,
  updated_at   timestamptz NOT NULL DEFAULT now()
);
-- The list pages newest first by (created_at, id), all of it or one repository; the tabs that hold a few reviews
-- among many (waiting to post, running, failed) have partial indexes so a page of them doesn't walk every review.
CREATE INDEX IF NOT EXISTS reviews_newest ON reviews (created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS reviews_repo_newest ON reviews (repo, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS reviews_pr ON reviews (repo, number, created_at DESC);
CREATE INDEX IF NOT EXISTS reviews_held ON reviews (created_at DESC, id DESC) WHERE status = 'done' AND NOT submitted AND held;
CREATE INDEX IF NOT EXISTS reviews_running ON reviews (created_at DESC, id DESC) WHERE status = 'running';
CREATE INDEX IF NOT EXISTS reviews_failed ON reviews (created_at DESC, id DESC) WHERE status = 'error';
-- What the watcher follows (submitted, watch.go) and the pull request poll checks (unposted or running, prstate.go),
-- newest first, so a round reads only the window it asks for; and the active PR authors the license counts
-- (license.go), with the bot check on the review's doc done when the row is written rather than on every count.
CREATE INDEX IF NOT EXISTS reviews_watch ON reviews (created_at) WHERE submitted AND NOT replay;
CREATE INDEX IF NOT EXISTS reviews_unposted ON reviews (created_at) WHERE NOT replay AND (status = 'running' OR (status = 'done' AND NOT submitted));
CREATE INDEX IF NOT EXISTS reviews_authors ON reviews (created_at) INCLUDE (repo, author)
  WHERE author <> '' AND NOT coalesce((doc->'pr'->>'author_bot')::boolean, false);

-- A review's progress feed, appended as it runs.
CREATE TABLE IF NOT EXISTS review_events (
  id        bigserial PRIMARY KEY,
  review_id text NOT NULL REFERENCES reviews (id) ON DELETE CASCADE,
  body      jsonb NOT NULL
);
CREATE INDEX IF NOT EXISTS review_events_review ON review_events (review_id, id);

-- A review's files (pr.diff, shards.json, raw-review.json, verdicts.json…), stored as the pipeline writes them (checkpoint),
-- for resuming, answering questions and eval.
CREATE TABLE IF NOT EXISTS review_files (
  review_id text NOT NULL REFERENCES reviews (id) ON DELETE CASCADE,
  name      text NOT NULL,
  body      bytea NOT NULL,
  PRIMARY KEY (review_id, name)
);

-- Chat messages. thread is "review:<id>" (chat on a review) or "repo:<owner/name>" (the learnings chat).
CREATE TABLE IF NOT EXISTS messages (
  id     bigserial PRIMARY KEY,
  thread text NOT NULL,
  at     timestamptz NOT NULL DEFAULT now(),
  body   jsonb NOT NULL
);
CREATE INDEX IF NOT EXISTS messages_thread ON messages (thread, id);
-- The few messages that wait for a person (attention.go attentionPending, the same text): a pending proposal, or a
-- repository chat's rule suggestion nobody sent or ignored yet. Keeps GET /api/attention cheap however long the chats.
-- A pull request's proposals in a learnings chat (the review page's "Learned from this PR", hook_learned.go, the same
-- expressions): without it every view decodes the repository's whole chat.
CREATE INDEX IF NOT EXISTS messages_pr ON messages (thread, ((body->>'pr'))) WHERE body ? 'proposal';
CREATE INDEX IF NOT EXISTS messages_pending ON messages (thread, id) WHERE (body->'proposal'->>'status' = 'pending' OR body @> '{"proposals":[{"status":"pending"}]}' OR (body ? 'rule_suggestion' AND NOT body ?| array['rule_sent','rule_ignored']));

-- The newest message of a chat (a messages thread) each person has seen, so the Chat button can say what's new to
-- them on any browser (attention.go). person is the email the chats name people by (for the token link the first-run account's, or "token link": requester).
CREATE TABLE IF NOT EXISTS chat_reads (
  person  text NOT NULL,
  thread  text NOT NULL,
  last_id bigint NOT NULL,
  at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (person, thread)
);

-- What happened to each finding: posted, edited, skipped, dismissed, addressed, disputed… Insights, category
-- priors and dreaming read a repository's recent rows.
CREATE TABLE IF NOT EXISTS decisions (
  id   bigserial PRIMARY KEY,
  repo text NOT NULL,
  at   timestamptz NOT NULL,
  body jsonb NOT NULL
);
CREATE INDEX IF NOT EXISTS decisions_repo ON decisions (repo, at);
CREATE INDEX IF NOT EXISTS decisions_at ON decisions (at);
-- A pull request's decisions ("Learned from this PR", hook_learned.go, the same expression): decisions are never
-- pruned, so without it every review page view reads and decodes all of a repository's.
CREATE INDEX IF NOT EXISTS decisions_pr ON decisions (repo, ((body->>'pr')));

-- A repository's documents: rules (markdown, one rule per "- " line), archive (retired rules), index (what
-- indexing found), dream_last and dream_pending (dream reports).
CREATE TABLE IF NOT EXISTS repo_docs (
  repo       text NOT NULL,
  kind       text NOT NULL,
  body       text NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (repo, kind)
);

-- Every change to a repository's rules (repo "*": the team's learnings), one row per change, written in the same
-- transaction as the change (learnversions.go): body is the rules before it, after the rules after it (NULL on rows
-- from before after was kept). note is a short summary ("Dreaming", "Imported from a.md"); who is a person or
-- "prism"; source what made it (manual, chat, lesson, bypass, merge, ask, dream:<switch>, import, shared, restore);
-- prs the pull requests it came from; auto: applied automatically ("Apply learnings automatically"); batch groups the
-- versions one automatic apply made, so its Undo finds them; undid is the version an Undo took back. Never pruned.
CREATE TABLE IF NOT EXISTS rule_versions (
  id     bigserial PRIMARY KEY,
  repo   text NOT NULL,
  at     timestamptz NOT NULL DEFAULT now(),
  body   text NOT NULL,
  after  text,
  note   text NOT NULL DEFAULT '',
  who    text NOT NULL DEFAULT '',
  source text NOT NULL DEFAULT '',
  prs    integer[] NOT NULL DEFAULT '{}',
  auto   boolean NOT NULL DEFAULT false,
  batch  text NOT NULL DEFAULT '',
  undid  bigint
);
-- A database from 1.0 has rule_versions with only (id, repo, at, body, note): the columns since are added here, before
-- the index below reads batch.
ALTER TABLE rule_versions
  ADD COLUMN IF NOT EXISTS after  text,
  ADD COLUMN IF NOT EXISTS who    text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS source text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS prs    integer[] NOT NULL DEFAULT '{}',
  ADD COLUMN IF NOT EXISTS auto   boolean NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS batch  text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS undid  bigint;
CREATE INDEX IF NOT EXISTS rule_versions_repo ON rule_versions (repo, id);
CREATE INDEX IF NOT EXISTS rule_versions_batch ON rule_versions (batch) WHERE batch <> '';

-- Pull requests prism reviewed: whether each is open, merged or closed (prstate.go), and when its merge was learned
-- from. state is '' until prism learns it; closed_at is set while it is merged or closed (the watcher stops there),
-- merged_at once it merged; checked_at is when the state was last read (a webhook, the poll, a page or a post).
-- base_ref is the branch it targets, as last seen. settled_at is set once it merged or closed and prism decided
-- whether to learn from it (mainbranch.go): into_main when it merged into the repository's main branch of the time;
-- otherwise learn_note says why its lessons weren't learned. A reopen clears the three. learned_at is when prism
-- claimed reading the merge (merged.go); learn_claimed stays set while that read runs, so a read a restart cut off is
-- claimed again after 15 minutes.
CREATE TABLE IF NOT EXISTS pull_requests (
  repo       text NOT NULL,
  number     integer NOT NULL,
  state      text NOT NULL DEFAULT '',
  closed_at  timestamptz,
  merged_at  timestamptz,
  checked_at timestamptz,
  learned_at timestamptz,
  learn_claimed timestamptz,
  base_ref   text NOT NULL DEFAULT '',
  settled_at timestamptz,
  into_main  boolean,
  learn_note text NOT NULL DEFAULT '',
  PRIMARY KEY (repo, number)
);

-- What a pull request taught, held until it merges into the main branch (mainbranch.go): kind 'lesson' (a lesson
-- from a person's reply or resolution on prism's comment) or 'links' (a review's cross-repo evidence). status is
-- held, learned (note: what it became, rule or proposal) or dropped (note: why). key dedupes per pull request.
CREATE TABLE IF NOT EXISTS held_learning (
  id         bigserial PRIMARY KEY,
  repo       text NOT NULL,
  number     integer NOT NULL,
  kind       text NOT NULL,
  key        text NOT NULL,
  body       jsonb NOT NULL,
  status     text NOT NULL DEFAULT 'held',
  note       text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  settled_at timestamptz,
  UNIQUE (repo, number, key)
);

-- Lessons the PR's people are asked to confirm on GitHub, in prism's reply or at the merge (asks.go): one row per held lesson asked
-- about (held_id, its held_learning row). state is queued (posting is held: an admin sends it), posting, asking,
-- admin (an admin decides), waiting (confirmed, learned at the merge), confirmed, rejected or skipped. comment_id is prism's question on GitHub (0 until it is
-- posted); due_at is when an unanswered question goes to an admin. body is the rest (askState): the lesson as asked
-- now, who was asked, and the conversation on GitHub (votes, replies, corrections) for the Learnings page.
CREATE TABLE IF NOT EXISTS lesson_asks (
  id         bigserial PRIMARY KEY,
  held_id    bigint NOT NULL UNIQUE,
  repo       text NOT NULL,
  number     integer NOT NULL,
  state      text NOT NULL,
  comment_id bigint NOT NULL DEFAULT 0,
  due_at     timestamptz,
  body       jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  settled_at timestamptz
);
CREATE INDEX IF NOT EXISTS lesson_asks_repo ON lesson_asks (repo, state, number);

-- Webhook liveness (poll.go): when a correctly signed GitHub webhook delivery last named each repository. repo is
-- "owner/name", or "owner/*" for an organization's webhook (its ping names no repository), which counts for every
-- repository of that owner. Written at most once a minute per row.
CREATE TABLE IF NOT EXISTS webhook_seen (
  repo    text PRIMARY KEY,
  last_at timestamptz NOT NULL
);

-- The mention poll's cursor per repository (poll.go): comments created before cursor_at are never asked about
-- again. Set to the time of the first poll, so prism never answers comments from before it started looking.
CREATE TABLE IF NOT EXISTS mention_poll (
  repo      text PRIMARY KEY,
  cursor_at timestamptz NOT NULL
);

-- Comments prism already acted on as a request (a @<app> mention, a review command), by the key the webhook and the
-- poll share ("mention:owner/name:<id>", "review:owner/name:<id>"), so a restart never answers one again. Pruned
-- after 30 days, except review commands (one is never started again however late it is edited).
CREATE TABLE IF NOT EXISTS handled_comments (
  key text PRIMARY KEY,
  at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS handled_comments_at ON handled_comments (at);

-- Each change to a comment, review, thread or pull request the event router (hookevents.go) acted on, so a redelivery,
-- the second webhook (repository and organization) or the poll finding the same change acts once. kind is a comment
-- kind (issue_comment, review_comment, review), "thread", "pull_request" or "repository"; object is the comment's or
-- review's id, the thread's node id, or "owner/name#number"; version is the comment's updated_at for an edit,
-- "deleted", or another word for the action (hookVersion). repo is only for reading. Pruned after 30 days, except
-- prism_edited and summary_edited: a person's edit of prism's comment holds for as long as the pull request is open.
CREATE TABLE IF NOT EXISTS hook_handled (
  kind    text NOT NULL,
  object  text NOT NULL,
  version text NOT NULL,
  repo    text NOT NULL DEFAULT '',
  at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (kind, object, version)
);
CREATE INDEX IF NOT EXISTS hook_handled_at ON hook_handled (at);

-- prism's answer to each question asked of it on a pull request (mention.go), recorded as it is posted, so an edited
-- or deleted question updates its answer in place (hook_mentions_edit.go). kind is the answer's comment kind
-- (issue_comment in the conversation, review_comment in a review thread); question is the id of the comment that
-- asked, or of the review whose body asked; answer is prism's comment. Pruned after 30 days with handled_comments.
CREATE TABLE IF NOT EXISTS mention_answers (
  repo     text NOT NULL,
  number   integer NOT NULL,
  kind     text NOT NULL,
  question bigint NOT NULL,
  answer   bigint NOT NULL,
  at       timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (repo, number, kind, question)
);
CREATE INDEX IF NOT EXISTS mention_answers_at ON mention_answers (at);

-- Without a webhook, the poll finds edited and deleted comments itself (hook_repo_poll.go). change_poll is each
-- repository's cursor: comments updated after cursor_at are read again (GitHub's since=) and edits go through the
-- event router. poll_comments are the comments of the pull requests prism follows, as the poll last listed them: one
-- no longer listed was deleted. kind is issue_comment or review_comment; author and reply_to are what a deletion's
-- event carries (GitHub can't say any more once it is gone).
CREATE TABLE IF NOT EXISTS change_poll (
  repo      text PRIMARY KEY,
  cursor_at timestamptz NOT NULL
);
CREATE TABLE IF NOT EXISTS poll_comments (
  repo     text NOT NULL,
  number   integer NOT NULL,
  kind     text NOT NULL,
  id       bigint NOT NULL,
  author   text NOT NULL DEFAULT '',
  reply_to bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (kind, id)
);
CREATE INDEX IF NOT EXISTS poll_comments_pr ON poll_comments (repo, number);

-- Model spend per month, for the monthly budget: USD estimated at list price (the Claude CLI's figure, or prism's
-- price table for the APIs; 0 on Ollama), tokens in and out, and the number of runs.
CREATE TABLE IF NOT EXISTS spend (
  month      text PRIMARY KEY,
  usd        double precision NOT NULL DEFAULT 0,
  tokens_in  bigint NOT NULL DEFAULT 0,
  tokens_out bigint NOT NULL DEFAULT 0,
  runs       integer NOT NULL DEFAULT 0
);

-- The code graph (graph.go): every listed repository's main branch, parsed without a model. One row per file read
-- (sha is its blob, so an unchanged file is never read again), per symbol it defines (id is "path#Name" or
-- "path#Type.Method"), per reference it makes (a call or use by name, or an import with what the code wrote in
-- spec and the file or directory it resolved to in to_name, "" when it didn't), and per interface it exposes or
-- consumes (graph_iface.go has the kinds; key is normalized, e.g. "POST /v1/signup"). from_symbol and symbol are
-- a symbol's id, '' at file level. All of a repository's rows are replaced or patched per file by one build.
CREATE TABLE IF NOT EXISTS code_files (
  repo      text NOT NULL,
  path      text NOT NULL,
  lang      text NOT NULL,
  sha       text NOT NULL,
  bytes     integer NOT NULL DEFAULT 0,
  parsed_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (repo, path)
);
CREATE TABLE IF NOT EXISTS code_symbols (
  repo     text NOT NULL,
  id       text NOT NULL,
  path     text NOT NULL,
  name     text NOT NULL,
  kind     text NOT NULL,
  exported boolean NOT NULL DEFAULT false,
  line     integer NOT NULL,
  end_line integer NOT NULL,
  PRIMARY KEY (repo, id)
);
CREATE INDEX IF NOT EXISTS code_symbols_name ON code_symbols (repo, name);
CREATE INDEX IF NOT EXISTS code_symbols_path ON code_symbols (repo, path);
CREATE TABLE IF NOT EXISTS code_refs (
  id          bigserial PRIMARY KEY,
  repo        text NOT NULL,
  path        text NOT NULL,
  line        integer NOT NULL,
  from_symbol text NOT NULL DEFAULT '',
  to_name     text NOT NULL,
  kind        text NOT NULL,
  spec        text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS code_refs_to ON code_refs (repo, to_name, kind);
CREATE INDEX IF NOT EXISTS code_refs_path ON code_refs (repo, path);
CREATE INDEX IF NOT EXISTS code_refs_from ON code_refs (repo, from_symbol);
CREATE INDEX IF NOT EXISTS code_refs_import ON code_refs (repo) WHERE kind = 'import';
CREATE TABLE IF NOT EXISTS code_ifaces (
  id     bigserial PRIMARY KEY,
  repo   text NOT NULL,
  kind   text NOT NULL,
  key    text NOT NULL,
  path   text NOT NULL,
  line   integer NOT NULL,
  symbol text NOT NULL DEFAULT '',
  detail text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS code_ifaces_key ON code_ifaces (kind, key);
CREATE INDEX IF NOT EXISTS code_ifaces_repo ON code_ifaces (repo, kind, key);
CREATE INDEX IF NOT EXISTS code_ifaces_path ON code_ifaces (repo, path);

-- One row per repository with a code graph: the main-branch commit it describes (head), what the last build did and why
-- (reason: "merge of #12", "push to main", "safety check", "rebuilt by …"), and what happened to the model-written
-- description after it (desc_note: refreshed and why, or skipped and why; desc_refreshed_at: the last automatic
-- refresh). A failed build keeps the graph it had and records error. partial: limits left files out (note says which).
CREATE TABLE IF NOT EXISTS graph_state (
  repo              text PRIMARY KEY,
  head              text NOT NULL DEFAULT '',
  branch            text NOT NULL DEFAULT '',
  version           integer NOT NULL DEFAULT 0,
  built_at          timestamptz,
  files             integer NOT NULL DEFAULT 0,
  symbols           integer NOT NULL DEFAULT 0,
  refs              integer NOT NULL DEFAULT 0,
  ifaces            integer NOT NULL DEFAULT 0,
  duration_ms       integer NOT NULL DEFAULT 0,
  mode              text NOT NULL DEFAULT '',
  changed           integer NOT NULL DEFAULT 0,
  partial           boolean NOT NULL DEFAULT false,
  partial_note      text NOT NULL DEFAULT '',
  reason            text NOT NULL DEFAULT '',
  error             text NOT NULL DEFAULT '',
  error_at          timestamptz,
  desc_note         text NOT NULL DEFAULT '',
  desc_at           timestamptz,
  desc_refreshed_at timestamptz
);

-- How repositories are connected (graph_edges.go): a directed edge from the repository that depends to the one it
-- depends on. kind: admin (an admin linked them), learned (reviews kept finding it), interface (their code meets: an
-- HTTP call and the route it reaches, a gRPC client and its service, a topic's publisher and subscriber, a shared
-- table), package (one imports what the other publishes), suggested (the model-written index thinks so). status:
-- active (reviews read across it), suggested (waits for an admin) or dismissed (an admin said no; matching never
-- brings it back). evidence is [{from, to, key, kind, weak}], at most 40, with evidence_count all of it; strength
-- ranks what a review reads. Repositories are spelled as GitHub does; one edge per pair and kind, any case.
-- stale_nights, stale_since and stale_reason are dreaming's flag (the "links" switch, dream_passes.go FlagLink): how
-- many nights the link's code no longer matched (or its other repository was renamed or removed), since when, and
-- why. A flag never removes a link; an admin does.
CREATE TABLE IF NOT EXISTS repo_edges (
  id             bigserial PRIMARY KEY,
  from_repo      text NOT NULL,
  to_repo        text NOT NULL,
  kind           text NOT NULL,
  status         text NOT NULL,
  note           text NOT NULL DEFAULT '',
  evidence       jsonb NOT NULL DEFAULT '[]',
  evidence_count integer NOT NULL DEFAULT 0,
  strength       integer NOT NULL DEFAULT 0,
  created_by     text NOT NULL DEFAULT '',
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  contract       text NOT NULL DEFAULT '',
  stale_nights   integer NOT NULL DEFAULT 0,
  stale_since    timestamptz,
  stale_reason   text NOT NULL DEFAULT ''
);
-- A database from 1.0 has repo_edges without the contract and the stale flag.
ALTER TABLE repo_edges
  ADD COLUMN IF NOT EXISTS contract     text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS stale_nights integer NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS stale_since  timestamptz,
  ADD COLUMN IF NOT EXISTS stale_reason text NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS repo_edges_pair ON repo_edges (lower(from_repo), lower(to_repo), kind);
CREATE INDEX IF NOT EXISTS repo_edges_to ON repo_edges (lower(to_repo));

-- What a link between two repositories carries, for reviews to read with it (relatedOf -> renderRelated).
-- repo_edges.contract (above) is the link's contract note: what passes between the two sides ("web posts
-- {email, password} to auth's POST /v1/signup and reads {token}"); note stays the admin's own "what must stay in sync".
-- edge_rules are the pair's cross-repo rules, one per row: when from_repo changes as the rule says, to_repo needs the
-- matching change ("adding a required field to the signup payload here needs the same field in example/web's signup
-- form"). source is who kept it: admin (typed or approved by an admin), dream (dreaming's "Explain repo links", once
-- an admin approved it). Model output alone never writes either: it goes through an admin proposal first.
CREATE TABLE IF NOT EXISTS edge_rules (
  id         bigserial PRIMARY KEY,
  from_repo  text NOT NULL,
  to_repo    text NOT NULL,
  rule       text NOT NULL,
  source     text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS edge_rules_from ON edge_rules (lower(from_repo));
CREATE INDEX IF NOT EXISTS edge_rules_to ON edge_rules (lower(to_repo));

-- Security advisories (advisory*.go). osv_queries: OSV.dev's answer for one package at one version (the ids and
-- modified times of the advisories affecting it), reused for 6 hours. advisories: one OSV record per id, fetched
-- again when OSV reports a newer modified time. repo_advisories: the advisories affecting a repository's main
-- branch, one row per advisory and package (package is "<ecosystem>:<name>"), open until a scan no longer finds it
-- (then fixed, with fixed_at); hit is what the page shows (versions, where, fix, reach); notified_at and issue_url
-- make the Slack message and the GitHub issue happen once. advisory_scans: the last scan of each repository.
CREATE TABLE IF NOT EXISTS osv_queries (
  ecosystem  text NOT NULL,
  name       text NOT NULL,
  version    text NOT NULL,
  vulns      jsonb NOT NULL DEFAULT '[]',
  fetched_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (ecosystem, name, version)
);
CREATE TABLE IF NOT EXISTS advisories (
  id         text PRIMARY KEY,
  modified   text NOT NULL DEFAULT '',
  doc        jsonb NOT NULL,
  fetched_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS repo_advisories (
  repo        text NOT NULL,
  advisory_id text NOT NULL,
  package     text NOT NULL,
  severity    text NOT NULL DEFAULT '',
  hit         jsonb NOT NULL,
  head        text NOT NULL DEFAULT '',
  status      text NOT NULL DEFAULT 'open',
  first_seen  timestamptz NOT NULL DEFAULT now(),
  last_seen   timestamptz NOT NULL DEFAULT now(),
  fixed_at    timestamptz,
  notified_at timestamptz,
  issue_url   text NOT NULL DEFAULT '',
  PRIMARY KEY (repo, advisory_id, package)
);
CREATE INDEX IF NOT EXISTS repo_advisories_open ON repo_advisories (repo) WHERE status = 'open';
CREATE TABLE IF NOT EXISTS advisory_scans (
  repo        text PRIMARY KEY,
  head        text NOT NULL DEFAULT '',
  scanned_at  timestamptz,
  deps        integer NOT NULL DEFAULT 0,
  private     integer NOT NULL DEFAULT 0,
  found       integer NOT NULL DEFAULT 0,
  reason      text NOT NULL DEFAULT '',
  error       text NOT NULL DEFAULT '',
  error_at    timestamptz,
  duration_ms integer NOT NULL DEFAULT 0
);

-- Schedules (scheduler.go): one row per background job an admin changed or that has run. enabled, every_min and
-- cron NULL: the job's defaults (tz '' is the server's zone); runs: its last 20 runs, newest first.
CREATE TABLE IF NOT EXISTS schedules (
  job       text PRIMARY KEY,
  enabled   boolean,
  every_min integer,
  cron      text,
  tz        text NOT NULL DEFAULT '',
  runs      jsonb NOT NULL DEFAULT '[]'
);

-- Background work and its recovery (recovery.go): one row per unit of work, id "kind:target" (review:<id>,
-- post:<review id>, press:<review id>, webhook:<delivery id>, job:<job> [<what it worked on>]). status is queued, running, paused,
-- retrying, needs_attention or done; attempts counts failures in a row, crashes the times prism stopped while it ran;
-- next_at is when it is tried again (NULL: when a person, or the budget, says so); failing_since starts the 24 hours
-- after which a transient failure needs attention; class and reason are the last failure's (classifyErr), detail its
-- text for admins; checkpoint points at what a retry continues from; body is what a retry needs (a webhook
-- delivery until it is processed, a post's or a press's intent, a thread reply's answer). Finished rows are pruned after 30 days.
CREATE TABLE IF NOT EXISTS work (
  id            text PRIMARY KEY,
  kind          text NOT NULL,
  target        text NOT NULL,
  title         text NOT NULL DEFAULT '',
  status        text NOT NULL,
  attempts      integer NOT NULL DEFAULT 0,
  crashes       integer NOT NULL DEFAULT 0,
  next_at       timestamptz,
  failing_since timestamptz,
  class         text NOT NULL DEFAULT '',
  reason        text NOT NULL DEFAULT '',
  detail        text NOT NULL DEFAULT '',
  checkpoint    text NOT NULL DEFAULT '',
  body          jsonb NOT NULL DEFAULT '{}',
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS work_open ON work (next_at) WHERE status <> 'done';
CREATE INDEX IF NOT EXISTS work_done ON work (updated_at) WHERE status = 'done';
-- The banner's count of what needs attention or waits (problemsBrief, read with every /api/me) and Problems' list.
CREATE INDEX IF NOT EXISTS work_problems ON work (status) WHERE status IN ('needs_attention', 'paused', 'retrying');

-- The audit log (audit.go): who changed what. actor is an email or "token link"; action is e.g.
-- "settings.update"; target is what it was done to (a repository, an email, a review); detail never holds a secret.
-- Kept for a year (the cleanup job).
CREATE TABLE IF NOT EXISTS audit_log (
  id     bigserial PRIMARY KEY,
  at     timestamptz NOT NULL DEFAULT now(),
  actor  text NOT NULL,
  action text NOT NULL,
  target text NOT NULL DEFAULT '',
  detail jsonb NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS audit_log_at ON audit_log (at);

-- Regression cases for prism eval, added from the learnings chat.
CREATE TABLE IF NOT EXISTS eval_cases (
  name       text PRIMARY KEY,
  body       jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
`

var dbPool atomic.Pointer[pgxpool.Pool]

// pool is the database. It is nil only while prism waits for one (onboard.go), when no route that reads it is served.
func pool() *pgxpool.Pool { return dbPool.Load() }

var dbWhere atomic.Value // "postgres db.example.com/prism", for people

// dbVersion is the server's version, e.g. "17.5", read when prism connects; onboarding shows it.
var dbVersion atomic.Value

// openDB connects, creates the tables, and makes this the database prism uses.
func openDB(ctx context.Context, dsn string) error {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("the database address doesn't parse: %w", err)
	}
	cfg.MaxConns = 16
	cfg.ConnConfig.ConnectTimeout = 10 * time.Second
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	if err := p.Ping(ctx); err != nil {
		p.Close()
		return fmt.Errorf("%s", pgMessage(err))
	}
	for _, s := range append([]string{schemaSQL}, dreamSchemas...) { // then what dreaming's switches add (registerDreamSchema)
		if _, err := p.Exec(ctx, s); err != nil {
			p.Close()
			return fmt.Errorf("creating prism's tables: %w", err)
		}
	}
	where := "postgres " + cfg.ConnConfig.Host
	if cfg.ConnConfig.Port != 5432 {
		where += fmt.Sprintf(":%d", cfg.ConnConfig.Port)
	}
	dbWhere.Store(where + "/" + cfg.ConnConfig.Database)
	var ver string
	if p.QueryRow(ctx, "SHOW server_version").Scan(&ver) == nil {
		ver, _, _ = strings.Cut(strings.TrimSpace(ver), " ") // "17.5 (Debian 17.5-1.pgdg120+1)"
	}
	dbVersion.Store(ver)
	if old := dbPool.Swap(p); old != nil {
		old.Close()
	}
	return nil
}

func dbCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Second)
}

// dbQueries counts the statements the helpers below send, so tests can tell one query from one per row.
var dbQueries atomic.Int64

func dbExec(sql string, args ...any) error {
	dbQueries.Add(1)
	ctx, cancel := dbCtx()
	defer cancel()
	_, err := pool().Exec(ctx, sql, args...)
	return err
}

// dbScan reads one row; pgx.ErrNoRows when there is none.
func dbScan(sql string, args []any, dest ...any) error {
	dbQueries.Add(1)
	ctx, cancel := dbCtx()
	defer cancel()
	return pool().QueryRow(ctx, sql, args...).Scan(dest...)
}

// dbRows calls f for each row of the query.
func dbRows(sql string, args []any, f func(pgx.Rows) error) error {
	dbQueries.Add(1)
	ctx, cancel := dbCtx()
	defer cancel()
	rows, err := pool().Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := f(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// dbJSONs decodes a query's single jsonb column into a slice.
func dbJSONs[T any](sql string, args ...any) ([]T, error) {
	out := []T{}
	err := dbRows(sql, args, func(r pgx.Rows) error {
		var b []byte
		if err := r.Scan(&b); err != nil {
			return err
		}
		var v T
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		out = append(out, v)
		return nil
	})
	return out, err
}

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// jsonText is v as JSON for a jsonb parameter.
func jsonText(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// ---- config: small documents by key ----

// getConfig decodes the document into v; false when there is none (or it can't be read).
func getConfig(key string, v any) bool {
	var b []byte
	if err := dbScan(`SELECT value FROM config WHERE key = $1`, []any{key}, &b); err != nil {
		return false
	}
	return json.Unmarshal(b, v) == nil && openConfig(key, v)
}

// putConfig stores the document; secrets in it are encrypted on the way (sealConfig, secrets.go), and what that
// changes about the stored secrets is noted only once the write succeeded.
func putConfig(key string, v any) error { return putConfigWith(key, v, nil) }

// txWrites are more writes to make in the same transaction as another (putConfigWith).
type txWrites = func(context.Context, pgx.Tx) error

// putConfigWith is putConfig with more writes (with) in the same transaction: both are kept, or neither.
func putConfigWith(key string, v any, with txWrites) error {
	v, commit, err := sealConfig(key, v)
	if err != nil {
		return err
	}
	s, err := jsonText(v)
	if err != nil {
		return err
	}
	const q = `INSERT INTO config (key, value, updated_at) VALUES ($1, $2, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`
	if with == nil {
		err = dbExec(q, key, s)
	} else {
		ctx, cancel := dbCtx()
		defer cancel()
		err = pgx.BeginFunc(ctx, pool(), func(tx pgx.Tx) error {
			if err := with(ctx, tx); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, q, key, s)
			return err
		})
	}
	if err != nil {
		return err
	}
	if commit != nil {
		commit()
	}
	return nil
}

func deleteConfig(key string) error {
	if err := dbExec(`DELETE FROM config WHERE key = $1`, key); err != nil {
		return err
	}
	forgetUnreadableConfig(key)
	return nil
}

// ---- a repository's documents ----

// repoKey is how a repository is stored: "owner/name" in lower case.
func repoKey(o, n string) string { return strings.ToLower(o + "/" + n) }

// repoDoc returns the document and when it changed; "" when there is none.
func repoDoc(repo, kind string) (string, time.Time) {
	var body string
	var at time.Time
	if err := dbScan(`SELECT body, updated_at FROM repo_docs WHERE repo = $1 AND kind = $2`, []any{strings.ToLower(repo), kind}, &body, &at); err != nil {
		return "", time.Time{}
	}
	return body, at
}

func putRepoDoc(repo, kind, body string) error {
	return dbExec(`INSERT INTO repo_docs (repo, kind, body, updated_at) VALUES ($1, $2, $3, now())
		ON CONFLICT (repo, kind) DO UPDATE SET body = EXCLUDED.body, updated_at = now()`, strings.ToLower(repo), kind, body)
}

// appendRepoDoc adds text to the end of the document in one statement, so appends never race.
func appendRepoDoc(repo, kind, text string) error {
	return dbExec(`INSERT INTO repo_docs (repo, kind, body, updated_at) VALUES ($1, $2, $3, now())
		ON CONFLICT (repo, kind) DO UPDATE SET body = repo_docs.body || EXCLUDED.body, updated_at = now()`, strings.ToLower(repo), kind, text)
}

func deleteRepoDoc(repo, kind string) error {
	return dbExec(`DELETE FROM repo_docs WHERE repo = $1 AND kind = $2`, strings.ToLower(repo), kind)
}

func getRepoJSON(repo, kind string, v any) bool {
	s, _ := repoDoc(repo, kind)
	return s != "" && json.Unmarshal([]byte(s), v) == nil
}

func putRepoJSON(repo, kind string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return putRepoDoc(repo, kind, string(b))
}

// ---- files an admin writes by hand ----

// adminFiles are files an admin edits by hand in the data folder: the price overrides (prices.go) and the local seed
// of security facts (taint.go). prism keeps a copy of each in the database (config "file:<name>") whenever it reads a
// changed one, and puts a missing one back at start-up (restoreAdminFiles), so a lost disk doesn't lose them. The file
// stays the place to edit them; to clear one, empty it (deleting it brings the stored copy back at the next start).
var adminFiles = []string{"prices.json", "system/system.md"}

var adminSeen struct {
	sync.Mutex
	mod map[string]time.Time // path -> the modification time last stored
}

// readAdminFile reads one of adminFiles (nil when it isn't there) and stores it when it changed since prism last did.
func readAdminFile(name string) []byte {
	p := filepath.Join(dataDir(), filepath.FromSlash(name))
	fi, err := os.Stat(p)
	if err != nil {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	adminSeen.Lock()
	defer adminSeen.Unlock()
	if adminSeen.mod == nil {
		adminSeen.mod = map[string]time.Time{}
	}
	if !fi.ModTime().Equal(adminSeen.mod[p]) {
		if err := putConfig("file:"+name, string(b)); err != nil {
			log.Printf("storing %s in the database: %v", tilde(p), err)
		} else {
			adminSeen.mod[p] = fi.ModTime()
		}
	}
	return b
}

// restoreAdminFiles writes back, at start-up, each of adminFiles that is missing on disk and stored in the database
// (a new machine, a lost disk).
func restoreAdminFiles() {
	for _, name := range adminFiles {
		p := filepath.Join(dataDir(), filepath.FromSlash(name))
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		var body string
		if !getConfig("file:"+name, &body) {
			continue
		}
		os.MkdirAll(filepath.Dir(p), privDir)
		if err := os.WriteFile(p, []byte(body), privFile); err != nil {
			log.Printf("restoring %s: %v", tilde(p), err)
			continue
		}
		log.Printf("restored %s from the database", tilde(p))
	}
}

// ---- connecting ----

// databaseFile is one of the two files that stay on local disk (with secret.key, secrets.go): it holds the address of
// the database, so it can't be kept in it. Losing it means passing -db (or PRISM_DATABASE_URL) again.
func databaseFile() string { return filepath.Join(dataDir(), "database.json") }

// databaseURL: the environment wins, then what `prism -db` saved.
func databaseURL() string {
	if u := os.Getenv("PRISM_DATABASE_URL"); u != "" {
		return u
	}
	var f struct {
		URL string `json:"url"`
	}
	if b, err := os.ReadFile(databaseFile()); err == nil {
		json.Unmarshal(b, &f)
	}
	return f.URL
}

// saveDatabaseURL remembers the address for the next start, written atomically and 0600: it holds the password.
func saveDatabaseURL(u string) error {
	b, _ := json.Marshal(map[string]string{"url": u})
	p := databaseFile()
	os.MkdirAll(filepath.Dir(p), privDir)
	if err := os.WriteFile(p+".tmp", b, privFile); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

const noDatabaseHelp = `prism keeps its data in Postgres (13 or newer) and has no database yet. Open the link below to
connect one in the browser, or restart with:

  prism -db 'postgres://USER:PASSWORD@HOST:5432/DATABASE'

Either way the address is remembered in %s (or set PRISM_DATABASE_URL). The database can be empty: prism
creates its tables. For one on this machine: docker run -d --name prism-db -p 127.0.0.1:5432:5432 \
  -e POSTGRES_USER=prism -e POSTGRES_PASSWORD=choose-one -v prism-db:/var/lib/postgresql/data postgres:17

`

// pgMessage: the server's reason without echoing the address (it holds the password).
func pgMessage(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, "): "); i >= 0 && strings.Contains(msg[:i], "user=") {
		msg = msg[i+3:]
	}
	return msg
}

func dbWhereText() string { w, _ := dbWhere.Load().(string); return w }

func dbVersionText() string { v, _ := dbVersion.Load().(string); return v }

func databaseView() map[string]any {
	_, env := os.LookupEnv("PRISM_DATABASE_URL")
	where, _ := dbWhere.Load().(string)
	out := map[string]any{"where": where, "from_env": env, "version": dbVersionText(), "secret_key": keySource(), "secret_warning": secretWarning()}
	var reviews, decisions, messages int64
	var size string
	if dbScan(`SELECT (SELECT count(*) FROM reviews), (SELECT count(*) FROM decisions), (SELECT count(*) FROM messages),
		pg_size_pretty(pg_database_size(current_database()))`, nil, &reviews, &decisions, &messages, &size) == nil {
		out["reviews"], out["decisions"], out["messages"], out["size"] = reviews, decisions, messages, size
	}
	return out
}

func tilde(p string) string {
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, h+string(filepath.Separator)) {
		return "~" + p[len(h):]
	}
	return p
}

// ---- chat messages ----

// threadMessages is the thread's newest limit messages, oldest first; setID, when given, gets each row's id.
func threadMessages[T any](thread string, limit int, setID func(*T, int64)) []T {
	out, _ := threadPage(thread, histPage{Limit: limit}, setID)
	return out
}

// threadPage is one page of the thread (pages.go): oldest first, with the cursor for the next page.
func threadPage[T any](thread string, p histPage, setID func(*T, int64)) ([]T, string) {
	q, args := `SELECT id, body FROM (SELECT id, body FROM messages WHERE thread = $1 AND ($2 = 0 OR id < $2) ORDER BY id DESC LIMIT $3) m ORDER BY id`,
		[]any{thread, p.Before, p.Limit + 1}
	if p.After > 0 {
		q, args = `SELECT id, body FROM messages WHERE thread = $1 AND id > $2 ORDER BY id LIMIT $3`, []any{thread, p.After, p.Limit + 1}
	}
	out, ids := []T{}, []int64{}
	err := dbRows(q, args, func(r pgx.Rows) error {
		var id int64
		var b []byte
		if err := r.Scan(&id, &b); err != nil {
			return err
		}
		var v T
		if json.Unmarshal(b, &v) == nil {
			if setID != nil {
				setID(&v, id)
			}
			out, ids = append(out, v), append(ids, id)
		}
		return nil
	})
	if err != nil {
		log.Printf("messages of %s: %v", thread, err)
	}
	return pageOfIDs(out, ids, p)
}

func addMessage(thread string, v any) (int64, error) {
	s, err := jsonText(v)
	if err != nil {
		return 0, err
	}
	var id int64
	err = dbScan(`INSERT INTO messages (thread, body) VALUES ($1, $2) RETURNING id`, []any{thread, s}, &id)
	return id, err
}

// getMessage decodes one message of the thread; false when there is no such message.
func getMessage(thread string, id int64, v any) bool {
	var b []byte
	return dbScan(`SELECT body FROM messages WHERE thread = $1 AND id = $2`, []any{thread, id}, &b) == nil && json.Unmarshal(b, v) == nil
}

func updateMessage(thread string, id int64, v any) error {
	s, err := jsonText(v)
	if err != nil {
		return err
	}
	return dbExec(`UPDATE messages SET body = $3 WHERE thread = $1 AND id = $2`, thread, id, s)
}
