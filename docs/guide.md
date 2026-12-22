# prism developer guide

This guide is for working on prism, including if you are new to Go. It explains how the code is laid out, how a
review travels through it, the Go you need to read it, and how to make common changes. The
[README](../README.md) and the user docs ([setup](setup.md), [reviews](reviews.md), [learning](learning.md), [repositories](repositories.md), [models](models.md)) cover using prism; [api.md](api.md) lists every endpoint.

Read it in order the first time. After that, use the tables as a map.

## 1. Run it

You need Go 1.26+, git, prism's own GitHub App (created and installed from Settings → GitHub; never a personal
token, the gh CLI's login, `GH_TOKEN` or `GITHUB_TOKEN`: see [GitHub access](setup.md#github-access)) and one model provider: Claude Code
(`npm install -g @anthropic-ai/claude-code`, then sign in once), an Anthropic or OpenAI API key
(`PRISM_PROVIDER=anthropic ANTHROPIC_API_KEY=…` or `PRISM_PROVIDER=openai OPENAI_API_KEY=…`), or Ollama
(`PRISM_PROVIDER=ollama`, with a pulled model that can call tools).

```sh
go build -o prism .            # compile everything into one binary, ./prism
./prism                         # start it; it opens the app in your browser (onboarding if there is no database yet)
go test ./...                   # run every test (a few seconds; no GitHub or model calls)
go vet ./... && gofmt -l .      # the checks to run before a commit; gofmt -l must print nothing
```

While working on prism:

```sh
PRISM_HOME=/tmp/prism-dev PRISM_UI_DIR=$PWD/ui ./prism -port 4599 -no-open -db 'postgres://prism:dev@127.0.0.1:55432/prism_dev?sslmode=disable'
```

- `-db` picks the database (a separate one keeps experiments out of your real data); `PRISM_HOME` does the same
  for the local caches in `~/.prism`.
- `PRISM_UI_DIR` serves `ui/` from disk, so a change to `ui/app.js` or `ui/style.css` shows after a browser reload.
  Go changes need `go build` and a restart.
- The terminal prints a link with `?t=<token>`. Open that one: it signs you in as the local admin.

**First run (onboarding).** Started with no `-db`, no `PRISM_DATABASE_URL` and no `database.json`, prism still
listens, prints the `-db` usage, and serves only the UI, `GET /api/me` and `POST /api/setup/database` (`app` in
`onboard.go`: every other `/api` path answers 503). The UI's Database step posts an address; the server connects
(`openDB`, which creates the tables), saves it with `saveDatabaseURL`, runs the rest of startup once
(`app.start`: settings, the Claude token and the API keys, interrupted reviews, the background loops) and switches to the full routes
without a restart. Then, while no member has the `admin` role, the token link must create the admin account
(`POST /api/setup/account`): its other writes get 409 from the `api` wrapper (`requireAccount`); reads, Google
sessions and the webhook, Slack and Action endpoints are not affected. The account is an admin member plus
`Settings.Owner`, which `/api/me` reports as `user` for the token link, so the UI shows the person, not the GitHub
login. The UI shows only `#/setup` (nav hidden) while `/api/me` says `needs_database`, or `needs_account` with
`via_token`. **Sign-in** afterwards: the token link is always the local admin; with Google sign-in on, the owner's
email signs in with Google as an admin like any other member. Tests: `onboard_test.go`; `authServer` in the tests
seeds an admin (an installed prism), `newInstallServer` does not.

The tests need a Postgres too: each test gets an empty schema of its own, dropped afterwards.
`scripts/test.sh` starts a throwaway one in Docker (`prism-test-pg`, port 55432) and runs `go test` against it:

```sh
scripts/test.sh -race                     # everything
scripts/test.sh -run TestLearnChat -v     # one test
```

With your own database, set `PRISM_TEST_DATABASE_URL` and run `go test ./...`.

**Behind a firewall, proxy or load balancer** (AWS ALB with WAF, Cloudflare, nginx). prism's API carries code and
rule text in request bodies (a rule such as "never build SQL from user input", a finding's suggestion, a pasted
diff), and managed rule sets for SQL injection, XSS or "code in body" refuse such requests with a 403 before prism
sees them. Every answer of prism's own carries `X-Prism-Server: 1` (`securityHeaders`); an error without it is shown
as "Something in front of prism (a firewall, proxy or load balancer) refused this request (HTTP 403), so prism never
saw it. Ask whoever runs it to allow requests to /api/learnings/…" (`refusedBefore` in `ui/app.js`), not as prism's
error. What to set there:

- Exclude `/api/*` and `/hooks/*` (GitHub's webhook, Slack's and the Action's) from the body-inspection rules (AWS WAF:
  a scope-down statement on the URI path for `AWSManagedRulesSQLiRuleSet`, `CrossSiteScripting` and
  `SizeRestrictions_BODY`; Cloudflare: a WAF skip rule for those paths; nginx with ModSecurity: `SecRuleRemoveById`
  in a `location /api/` block). prism checks every request itself: a token or session on `/api`, the sender's
  signature on `/hooks`.
- Allow bodies up to 8 MB, prism's own limit (`client_max_body_size 8m;` in nginx; AWS WAF inspects only the first
  8 KB of a body, and its size rule must not refuse the rest) and long idle times for the live views
  (`GET /api/reviews/{id}/events` and the other `/events` streams are server-sent events: `proxy_buffering off;` and
  `proxy_read_timeout 1h;` in nginx; an ALB idle timeout of 300 seconds or more).
- Pass `X-Token`, `X-Prism` and the `prism_session` cookie through unchanged.

The UI also keeps requests small where it can: Apply in the learnings chat and Keep on a dreaming item send only the
change's index, plus the text when the admin edited it (`keptChange`); an import sends its document only when edited;
the map chat and the review chat send only the fields a person changed.

## 2. The shape of the code

prism is one Go **package** (`package main`) in the repository root: every `.go` file there is part of the same
program and can use anything the others define, without imports between them. That keeps the code easy to move
around in. Your editor's "go to definition" works across files (VS Code: install the Go extension; it runs `gopls`).

Each file opens with a comment that says what it is for. By area:

| Area | Files | What they do |
|---|---|---|
| Start-up | `main.go` | Flags, open storage, load settings and reviews, start the server and the background loops |
| HTTP | `server.go`, `reviews_http.go`, `reviews_list.go`, `pages.go`, `httpfast.go`, `hooks.go` | The UI files and the `/api` routes (the review endpoints in `reviews_http.go`; the review list and the summary as SQL in `reviews_list.go`); how growing lists page (`pages.go`); gzip and ETags (`httpfast.go`); `/hooks/*` for GitHub, the Action and Slack; `securityHeaders` (nosniff, `Referrer-Policy`, `X-Frame-Options`, and a CSP that allows `index.html`'s inline script by its hash: change that script and the hash follows at the next start) |
| Accounts | `auth.go`, `onboard.go` | Google sign-in, sessions, members and roles, admin settings, secrets; account-first onboarding before a database is connected (`onboard.go`) |
| Storage | `storage.go` | The Postgres schema and the small helpers every other file uses to read and write it |
| A review | `review.go`, `reviewstore.go`, `preset.go`, `context.go`, `diff.go`, `git.go`, `github.go`, `schemas.go`, `text.go` | Check out the PR, build the context, run the model, collect findings; keep the reviews in use in memory (`reviewstore.go`) |
| The model | `provider.go`, `claude.go`, `agent.go`, `tools.go`, `prov_anthropic.go`, `prov_openai.go`, `prov_ollama.go`, `prices.go`, `models.go` | One entry point, `runModel`, for every model run. `provider.go` picks the provider (Claude Code, Anthropic, OpenAI, Ollama) from Settings or the environment; `claude.go` drives the Claude Code CLI; `agent.go` is prism's own agent loop for the others, `tools.go` its sandboxed tools, the `prov_*.go` files talk to each API; `prices.go` estimates cost; `models.go` resolves the main and fast models |
| Judging findings | `gates.go`, `taint.go`, `verify.go`, `decisions.go`, `incremental.go`, `render.go` | Merge, gate, verify, decide, rank and render; reuse earlier work |
| The explainer | `explain.go`, `diagrams.go` | The visual explainer (run with the review or on demand) and its Mermaid sequence diagram and flowchart |
| After posting | `autopost.go`, `sticky.go`, `own.go`, `watch.go`, `prstate.go`, `poll.go`, `reply.go`, `merged.go`, `learnchat.go`, `prcontext.go` | Post the review, keep the summary comment, know which comments on GitHub are prism's own, and post every comment, thread reply and edit through one place (`own.go`: `postThreadReply`, `postConversationComment`, `editCommentText`), follow what happens to each comment and whether the PR is open, merged or closed (polling only while a repository's webhook isn't live: `poll.go`), answer replies, learn from merged PRs and the learnings chat |
| Background jobs | `scheduler.go`, `cron.go` | Every background job in one registry and one loop: schedules, intervals and on-merge jobs, their settings and last runs (the Schedules page); a compact cron parser with time zones |
| Guard rails | `spend.go`, `recovery.go`, `status.go` | The monthly budget for every provider (a "usage limit" on a Claude subscription: `claudeBilling`), with tokens and estimated cost per month; failures and recovery: what kind each failure is, pauses at a limit (the GitHub rate-limit guard the pollers share among them), retries, the outbox, the Problems page (`recovery.go`); the `prism` commit status on the PR |
| Learning | `learnings.go`, `mainbranch.go`, `learnimport.go`, `dream.go`, `linklearn.go` | Rules per repository, learning only from PRs merged into the main branch (`mainbranch.go`), importing rules from files (`learnimport.go`), nightly consolidation, learned links between repositories |
| Repositories | `repos.go`, `related.go`, `xrepo.go`, `samechange.go`, `index.go`, `mapchat.go`, `repochat.go` | Listed repositories, cross-repo checkouts, cross-repo impact in reviews (`xrepo.go`: findings that break or need a change in another repository, heads-ups, "Other repositories"), the same change suggested in other repositories (`samechange.go`, listed in the same section), indexing, the map and its chat, the chat on each repository's page |
| The code graph | `graph.go`, `graph_lex.go`, `graph_extract.go`, `graph_go.go`, `graph_iface.go`, `graph_merge.go`, `graph_edges.go`, `graph_query.go` | Reading every listed repository's code without a model: symbols, calls, imports and interfaces (`graph_extract.go`, `graph_go.go`, `graph_iface.go` over `graph_lex.go`'s blanked source), storing and updating it (`graph.go`), keeping it current on merge (`graph_merge.go`), the repository graph with its evidence (`graph_edges.go`) and the queries reviews, chats and the API make (`graph_query.go`) |
| Security advisories | `advisory_deps.go`, `advisory_osv.go`, `advisory.go`, `advisory_main.go` | Known vulnerabilities in dependencies, from OSV.dev: reading lockfiles and manifests per ecosystem (`advisory_deps.go`), the OSV client with its cache, rate limit and severity (`advisory_osv.go`), findings in a review (`advisory.go`) and the main branch's open advisories, their notifications and API (`advisory_main.go`) |
| Conversation | `talk.go`, `rvchat.go`, `rvguide.go`, `attach.go`, `slack.go`, `mention.go`, `change.go` | Chat with a PR in the app, with attachments, and guiding its review from there (withdraw, correct, add, run again with notes); the Slack bot; answering people who mention prism on GitHub, and making the changes they ask for |
| Offline scoring | `eval.go` | `prism eval`: replay saved reviews without calling the model |

Other folders:

| Folder | What is in it |
|---|---|
| `prompts/` | The instructions given to the model for each pass, with `{{placeholders}}` filled in by Go (`fill`) |
| `learnings/` | Built-in review rules that ship with prism |
| `ui/` | The whole web app: `index.html`, `app.js` (plain JavaScript, no framework), `style.css` |
| `docs/` | This guide and the API reference |
| `examples/` | The GitHub Action workflow prism hands out |
| `testdata/` | Fixtures for tests and `prism eval` |

`prompts/`, `learnings/` and `ui/` are compiled into the binary (`//go:embed` in `learnings.go` and `server.go`),
so `./prism` is all you need to ship.

## 3. Go in this codebase

You can read most of prism knowing a dozen things. Each one below points at a real example.

**Structs and JSON.** A `struct` is a record type. The text in backticks after a field is a *tag*: it names the
field in JSON. `omitempty` leaves it out when empty. Everything the API returns is a struct turned into JSON.

```go
type Talk struct {                            // reply.go
	Verdict string `json:"verdict,omitempty"` // "fixed", "agree", ...
	Replies int    `json:"replies,omitempty"`
}
```

**Pointers.** `*Review` is a pointer to a Review: functions that receive it change the same review, not a copy.
`&Review{...}` makes one and takes its address. `nil` is "no value" for pointers, maps, slices and errors.

**Methods.** `func (r *Review) save()` is a function attached to `*Review`; call it as `rv.save()`.

**Errors are values.** Functions that can fail return an `error` last, and the caller checks it right away:

```go
dir, err := prHead(owner, name, num, head) // reply.go
if err != nil {
	return fmt.Errorf("checkout: %w", err) // wrap it with context and pass it up
}
```

In API handlers, `codeErr{404, "review not found"}` is an error that also carries the HTTP status (`server.go`).

**Slices and maps.** `[]string` is a growable list (`append(xs, x)`); `map[string]bool` is a dictionary.
`for i, x := range xs` loops over a slice; `for k, v := range m` over a map (in random order: sort the keys when
order matters, see `sortedKeys`).

**Interfaces.** An interface lists methods; any type that has them fits. `pgx.Rows` (from the Postgres driver) is
one: `dbRows` in `storage.go` hands each row to your function as a `pgx.Rows`, and you call `Scan` on it without
knowing how the driver reads the network.

**Generics.** `func dbJSONs[T any](sql string, args ...any) ([]T, error)` works for any type `T`: call it as
`dbJSONs[Event](...)` and it decodes each row's JSON into an `Event`. `threadMessages[T]` does the same for chat
messages, and `func sortedKeys[V any](m map[string]V) []string` works on maps of any value type.

**Goroutines.** `go f()` runs `f` at the same time as everything else. A review runs in its own goroutine
(`startReviewWith`), as does each run of a background job (`scheduler.go`: one loop starts each job when it is due). A **channel** passes values
between goroutines; `recovery.go`'s runner wakes on one (`recoveryWake`). `reply.go` runs one worker goroutine per pull
request with conversation jobs (`threadWorker`), pull requests side by side up to `convLimit`.

**Mutexes.** Two goroutines must not change the same data at once. A `sync.Mutex` makes them take turns:

```go
rv.mu.Lock()
f.Outcome = "addressed"
rv.mu.Unlock()
```

Every Review has its own `mu`. Rules prism keeps: lock, copy or change what you need, unlock, and only then do slow
work (GitHub, git, the model). Never call something slow while holding a lock.

**defer.** `defer x()` runs `x` when the function returns, however it returns. It is used for unlocking
(`defer learningsMu.Unlock()`), closing and cleaning up temp files.

**Functions as values, and test seams.** Many things that reach the outside world are package variables holding a
function, for example `var runModel = …` (`provider.go`) and `var postReview = postReviewReal`
(`server.go`). Code calls `runModel(...)` as usual; a test replaces it with a fake and puts the real one back in
`t.Cleanup`. That is how the tests run without GitHub or a model. The provider tests go one level lower: they point
the Anthropic, OpenAI and Ollama clients at `httptest` servers that answer like each API. `main_test.go` also blocks any HTTP call that
isn't to the local machine, so a test that forgot a fake fails instead of calling GitHub.

**Hooks.** When a review finishes, every function returned by `doneHooks()` in `review.go` is called with it
(`startHooks()` does the same when a triggered review is queued). The lists are written out by hand on purpose: a
package-level slice would make an initialization cycle, and one explicit list is easier to follow than files
plugging themselves in from `func init()` (which in Go runs before `main`; prism doesn't use it).

**context.Context.** Passed into long work (model runs, git) so it can be cancelled: stopping a review cancels its
context and everything under it stops.

The Go Tour (https://go.dev/tour) covers all of this in about two hours; "Effective Go" is the style reference.

## 4. The life of a review

1. **Start.** Something asks for a review: the app (`POST /api/reviews` in `server.go`), a GitHub webhook or the
   Action (`hooks.go`), Slack (`slack.go`) or `prism <PR link>`. All of them end in `startReviewWith` (`review.go`),
   which creates a `Review`, stores it, and starts `r.run` in a goroutine. Webhooks go through `triggerReview`,
   which also replaces an older review of the same PR.
2. **Fetch** (`r.run`). Read the PR from GitHub, clone the repository once into `<data>/repos/<owner>/<name>` and
   check the PR head out into the review's own folder (`checkout` in `git.go`). Related repositories an admin
   linked are checked out read-only too (`related.go`), except that a public repository's review leaves out any
   related repository GitHub says is private or won't describe (`relatedForAudience`: findings are posted where the
   PR's audience, fork authors included, can read them). Every checkout of a tree someone else controls (a PR head,
   a linked repository's branch, a change's worktree) goes through `gitTree`. Every git command prism runs gets the
   GitHub App's installation tokens only through its environment (`gitAuthEnvNow`: an `http.extraheader` per installed account on https://github.com/, no
   credential helper, no global or system git config, clones over https only), and in a tree no hook runs and every
   filter driver the clone's config defines is switched off, so a tree's `.gitattributes`
   can't start one (Git LFS's would fetch from a URL the tree's `.lfsconfig` names); an LFS file stays its pointer.
   Diffs of those trees run with `--no-ext-diff --no-textconv`.
3. **Context** (`context.go`). The diff with line numbers, changed files in risk order, callers of changed
   functions, the repository's own instructions, earlier comments, earlier prism runs of this PR, and up to two issues
   the description links (`linkedIssues`: only issues of the reviewed repository, never one in another repository,
   which prism's app might read and the PR's author not). The taint
   catalog (`taint.go`) adds known sources of sensitive data and the places it must not reach.
4. **Depth** (`choosePreset` in `preset.go`). Quick, standard or deep decide the models, effort, turn and per-run budget
   caps (a usage limit on a subscription) of every later pass.
5. **Continue** (`rereview.go`, `incremental.go`). A re-review continues from the last review point: see
   "Re-reviews continue from the last review" below. Same patch: copy. New commits: focus on what changed. Anything
   else: file by file, reviewing only the files whose change is new or different.
6. **Review** (`r.review`). The reviewer runs in parallel shards with `prompts/review.md` and returns findings
   matching `reviewSchema`. The explainer runs at the same time (`prompts/explain.md`), at every depth (quick with the fast model at
   low effort), so every summary posted on GitHub carries both diagrams (`diagramsSection`, shown open): what changed
   and how it runs after the change, or one line saying why there are none (the explainer failed, ran out of time or
   budget, or drew nothing GitHub can show). A copied or continued review (step 5) runs it too when the review it starts
   from has none, a re-check or guided re-run at the same head included.
7. **Judge** (`gates.go`). Findings are merged, checked by deterministic gates, and each surviving one is verified by
   an independent model run that sees only the claim and the code (on another provider and model when the admin set
   a second opinion) (`verifyOne`, `prompts/verify.md`). `decide`
   turns the verdicts into `verified`, `uncertain` or `refuted`; `postProcess` ranks them and preselects every
   verified one in the diff that isn't pre-existing (no count cap: the ranking orders them, the app collapses a long
   list). The verifier's `impact` answer is `yes`, `no` or `unproven`. `no` (taste, or a learning says not to raise it)
   stays in the review as low and isn't preselected. `unproven` (the harm rests on something outside the repository,
   such as a library's behaviour) keeps its severity and is verified when the verifier's own verdict is `confirmed`,
   else `uncertain`. The security exclusions (`excluded`: denial of service, rate limiting, ReDoS) stop findings that
   are about one of these as a wish or a guess. One that only mentions it goes on to the verifier, and so does one that
   names a concrete failure (a crash, backtracking, a bypass) untrusted input reaches through a line this PR changed.
8. **Render and save** (`render.go`, `r.save`). Each finding gets its GitHub comment text with a hidden marker
   `<!-- prism:fp=... -->`, its fingerprint, so prism recognises its own comments later. The review is saved.
9. **Done hooks.** `autoPost` posts the preselected findings as inline comments (`submitReview` in `server.go`;
   one post at a time per PR, `lockPRPosts`, from reading prism's comments on it to posting, shared with a person's
   "Post comment"). With nothing new it settles the review and says so on the PR with the diagrams
   (`sayNothingNew`): one review per PR, posted once and edited on every later push or re-run, or, with the summary
   comment, in that comment.
   `autoPost` then updates the summary comment last (`stickyDone`, deferred: one write with the final state, after
  the post settled), `slackDone` answers in Slack, `learnLinks` learns links between
   repositories.

The summary comment (`sticky.go`) is posted when a triggered review starts (`stickyStart`) and edited when it ends,
on repositories with the summary comment turned on. A review the GitHub Action started always posts it, whatever that
setting. Its start version gives the link to the review in prism (or, when no public URL is set, says it is under
Reviews in prism); its final version, for every review whoever started it, adds both diagrams as open `mermaid`
code blocks, "What changed" and "How it runs after this change" (`stickySequence`, through `safeText`), or one
sentence when the explainer failed or drew nothing, and says "Nothing new to post" when the review had nothing new
(it then posts no review of its own). It lists every verified finding and every uncertain one that isn't low: the
first 5 (3 uncertain) in the table, the rest under a collapsed "N more", up to `stickyRoom` characters (then "…and N
more, too many for one comment: every one is in prism"). The whole comment stays under GitHub's limit (`stickyMax`):
diagrams too large for what is left are replaced by a sentence, and the Other repositories section is cut to the rest
(`fitStickySection`: "the rest is too long for this comment: every one is in prism", keeping the hidden summary
markers of the items left out). A newer review of the PR takes the comment over only if it posts one itself
(`stickySuperseded`), so a replaced Action review never leaves it at "Reviewing". Once such a newer triggered review
is running or done, an older review never writes the comment again (`stickyNewer`, checked in `postSticky` under the
PR's lock): a retried post, a retried summary edit or a description re-check of the older head leaves the newer
summary alone. The final edit is `sticky` work in
`recovery.go`, marked running before it writes: a failed edit is retried by the policy (`retrySticky`), and one a stop
cut off is due again at start.

The app follows along live: `r.emit` sends events to the browser over `GET /api/reviews/{id}/events`.

### Where the model runs: providers

prism is a harness: every pass above (reviewer, verifier, explainer, chats, indexing, dreaming, changes) calls one
function, `runModel(ctx, ModelRun, out)`, and `provider.go` sends it to the provider in use. The provider is
`Settings.Provider` once an admin saved one, else `PRISM_PROVIDER` (or `-provider`), else Claude Code. The verifier
can use another provider and model (Settings, or `PRISM_VERIFY_PROVIDER` and `PRISM_VERIFY_MODEL`): a second opinion
from another model family.

- **Claude Code** (`claude.go`): the `claude` CLI in headless mode, as before: `--json-schema`, `--max-turns`,
  `--max-budget-usd`, `--restricted`, `--safe-mode`, the stream read for live steps and the rate-limit window.
- **Anthropic API**, **OpenAI**, **Ollama** and **LiteLLM**: prism's own loop (`agent.go`). It sends the prompt with prism's tools
  (`tools.go`: Read with `offset`/`limit` and line numbers, Grep with a regular expression, through ripgrep when it is
  installed and Go otherwise, Glob and LS, nothing that writes) and a `submit` tool whose input
  schema is the pass's JSON schema. Each tool call is answered by prism and appended to the conversation until the
  model calls `submit`, or `MaxTurns`, the run's `Timeout` or `MaxBudgetUSD` (estimated) runs out. prism validates
  the submitted answer against the schema; on a mismatch it sends the error back once, and a second bad answer is a
  `structured_retries` error. A model that answers in plain text is asked once to call `submit`; Ollama then gets one
  last request with its native `format` set to the schema.
  - Anthropic: the official Go SDK (`anthropic-sdk-go`), Messages API, effort from the preset, thinking blocks passed
    back unchanged.
  - OpenAI: the official Go SDK (`openai-go`), Chat Completions with function tools, so `OPENAI_BASE_URL` can point at
    any compatible endpoint (Azure OpenAI, OpenRouter, vLLM, LM Studio). `reasoning_effort` from the preset.
  - Ollama: its native REST API (`/api/chat`), not the OpenAI-compatible one: only the native API takes `num_ctx`
    (`PRISM_OLLAMA_NUM_CTX`, default 65536; Ollama's own default would cut a review's prompt short), a JSON-schema
    `format`, and reports tool support per model (`/api/show`), which setup uses to warn.
  - LiteLLM (`prov_litellm.go`): a LiteLLM proxy, through the same OpenAI-compatible core as OpenAI (`oaiEndpoint` in
    `prov_openai.go`), with the ambient `OPENAI_*` variables ignored so an OpenAI key never reaches the proxy. Base
    URL from Settings, `LITELLM_BASE_URL` or `http://localhost:4000`; key from Settings or `LITELLM_API_KEY`, optional.
    The check lists `/v1/models` and reads `/model/info` for `supports_function_calling`; a run's cost is the proxy's
    `x-litellm-response-cost` header when it sends one (`chatReply.CostUSD`), else the price table.
  - The loop's fallbacks for proxies and older servers: a request refusing the effort setting is sent again without
    it; one refusing the output limit is sent again with 8192 max tokens; a JSON-schema `response_format` the backend
    refuses (`formatAnswer`) becomes one more request through the `submit` tool. Out-of-credit answers (OpenAI's
    `insufficient_quota`, "credit balance") are `usage_limit` at once, not retried.
  - A key goes over plain `http://` only to this machine or a private network (`privateHost`: a single-label name
    such as a compose service, `.local`, `.internal`, a private or loopback address); anything else needs https.
- **The tools are a sandbox.** Every path is resolved (symbolic links included) and must stay under the run's `Dir`
  or `AddDirs`: `..`, absolute paths elsewhere and links that point out are refused. Reads and results are capped in
  size, binary files and `.git` are not read, and nothing writes, runs a shell or reaches the network. No GitHub
  token, database address or environment variable reaches the model: the tools are prism's code, not processes
  (ripgrep runs with `PATH` only). Tool results are PR content: the system prompt tells the model they are data,
  not instructions.
- **Live steps and logs.** prism's loop reports the same steps the UI shows for Claude Code ("Reading x.go",
  "Searching for …") and writes `run-*.jsonl` in the same event shape.
- **Errors and retries.** 429 and 5xx answers are retried with backoff, honouring `Retry-After`; then they map to the
  same classes as Claude Code's (`usage_limit`, `transient`), plus `auth` (a bad or missing key stops the review and
  its verifiers at once) and `context` (the prompt is too long for the model).
- **Usage.** Every run records input, output and cache tokens in `RunStats`, with `provider` and `model`, and an
  estimated cost from `prices.go` (a small table, overridable in `<data dir>/prices.json`; $0 for Ollama and for
  models not in it). The monthly budget counts every provider. Claude Code's 5-hour window is shown for Claude Code
  only; Settings and `/api/usage` show this month's tokens and estimated cost for all.
- **The engine fingerprint** (`engineVersion`) includes the provider and the models, so a review never reuses
  verdicts another model gave.

| | Claude Code | Anthropic API | OpenAI (and compatible) | Ollama | LiteLLM |
|---|---|---|---|---|---|
| Tools | the CLI's Read, Grep, Glob | prism's Read, Grep, Glob, LS | the same | the same | the same |
| Structured output | `--json-schema` | `submit` tool, validated by prism, one retry | the same, then `response_format` json_schema | the same, then native `format` | as OpenAI, back to `submit` if json_schema is refused |
| Live steps | from the CLI's stream | from prism's loop | the same | the same | the same |
| Cost | the CLI's list-price estimate (a usage measure on a subscription) | prism's price table | prism's price table | $0 | the proxy's reported cost, else the table |
| Rate limits shown | 5-hour and 7-day window | tokens and estimated cost per month | the same | tokens per month | tokens and cost per month |
| Change flow (`@<app> fix this`) | yes, with `--restricted` | no (prism answers; the change is yours) | no | no | no |

### Re-reviews continue from the last review

A re-review never starts from zero (`rereview.go`). `latestRun` picks the base: the newest review of the PR with
finished work in it, a finished review or a failed or stopped one that finished some review shards or got as far as
its findings. `planContinuation` then decides what the run takes from it; it never calls the model. The review records
`base_review`, `base_head` and `continued` (how), and the page shows "Continued from review X: N files changed since
abc1234".

| Case | What runs | What is reused |
|---|---|---|
| Same patch (a rebase or base merge), same engine | nothing (`copyIfUnchanged`) | the whole result, lines moved |
| New commits (the base's head is an ancestor) | the reviewer on the whole PR, told what changed (`focusSince`) | verdicts of findings whose lines the push didn't touch (`carryVerdicts`) |
| Force-push or rebase that changed the patch | the reviewer on the changed and new files only | findings of files whose change is the same (`filePatch`: path, status and every hunk's lines without numbers), lines moved (`lineShifter`), with their verdicts, outcomes and conversations |
| Same head, Review latest code | nothing: 409 "no new commits since review X" | the person picks Re-check findings only or Review again from scratch (`fresh`) |
| Re-check findings only | only the verifier, over the base's findings | the base's overview, explainer and findings; every finding the verifier judged is judged again |
| Provider, model or prompts changed (the engine fingerprint) | the reviewer on what changed only (file by file), then the verifier on every carried finding it judged before | the reviewer's output for unchanged files; no verdict |
| Failed, stopped or interrupted base (Resume) | the shards it didn't finish (as they were planned, from `shards.json`), the verifier for findings without a good verdict | finished shards, verdicts, the explainer; if the head moved, file by file from what it finished |
| The chat's "Run again with guidance" (`guided`) | same patch: only the verifier, with the team's notes; new commits: the whole PR with the focus and the notes; a force-push: file by file with the notes | the base's findings and overview; no verdict (every finding the verifier judged is judged again with the notes); withdrawn and person-added findings stay as the person left them |

Files no longer in the PR drop their findings; `continued.dropped` lists them ("no longer in the PR"). A finding the
reviewer raises again in a carried file is the carried one. The rule for what is sound to reuse: the reviewer's output
is reused for a file whose change is the same, whatever the engine; a verdict is reused only from a review with the
same engine fingerprint, and only for a finding whose code didn't change (and whose cited lines still match after the
move: E1 runs again on carried findings). A finding the verifier never got to (stopped, failed, the usage limit, the
monthly budget) is verified now. No count limits the verifiers: every finding past the gates goes to one, highest
severity first, and when the monthly budget is used up mid-review the rest wait ("Not verified: this month's model
budget was used up"), the review pauses for the budget, and its resume verifies them. A verifier's usage limit or
rejected credentials stop the rest the same way (`verifyAll` returns the `verifyStop`: the class and the provider that
failed), and verifiers cut off mid-run by that stop are left for the resume, not saved as failed: a usage limit pauses
only the provider that hit it (a second-opinion verifier's, not the reviewer's), and rejected credentials ("Not
verified: the verifier's model provider rejected its credentials") fail the review as `auth` for an admin, never
called a usage limit. A depth asked for that is deeper than the base's starts from scratch.

Carried findings keep `outcome`, `thread` and `talk`, and get `carried_from`. One already on GitHub is never
preselected, the app shows it as "Posted earlier", `submitReview` drops it from what it posts, and `recordSubmit`
adds no second decision for it; `autoPost` also checks the PR's prism markers before posting (`postedOnPR`).

Every run a person starts goes through `startRun(reviewOpts{..., Run: RunOptions{Fresh, RecheckOnly, Base, Guidance}})`:
New review and Review latest code (`POST /api/reviews`), Resume (`POST /api/reviews/{id}/resume`, `resumeReview`) and the review
chat's "Run again with guidance" (`applyRerun` passes `Base: <the review>` and `Guidance`). Without `fresh`, `recheck` or guidance, a
head the last finished review already saw answers `noNewCommits` (409) instead of spending. Automatic triggers
(`triggerReview`: webhook, Action, Slack, `@<app> review`) never start a review of a head prism already reviewed
(`alreadyReviewed`): the webhook answers so, the Action gets the existing review to follow, and `@<app> review` replies
once on the PR with the link. A late or redelivered push event whose head is an ancestor of the PR's head now
(`staleTrigger`, one compare call to GitHub, only when the two differ) is matched by the PR's head instead, the one a
review would check out: it attaches to the review running at that head or answers already reviewed, never stopping
it to review the same head again. A head that merely differs (GitHub's API a moment behind its webhook, a
force-push) keeps the event's head.

The review pass checkpoints `shards.json` as each shard finishes (its files and its output); verdicts are checkpointed
to `verdicts.json` after each one, and the explainer is saved when ready. Checkpoints go to the database as they happen
(`checkpoint` in `review.go`), so a resume needs nothing from the old review's scratch folder (see "What prism keeps
where"). A stopped review ends right after its shards
(it doesn't gate half a review). `recoverReviews` marks reviews a restart cut off as interrupted and resumes each in a
new review (`resumeInterrupted`): the newest review of its PR only; over the budget it pauses instead. One cut off at
work (`started_at` set) is resumed once (`auto_resume`): cut off again, it needs attention (a crash loop); one still
waiting in the queue goes back to it after every restart. A review that fails is paused, retried or needs attention
by the recovery policy (Failures and recovery, below).

**The queue** (`reviewSlot` in `review.go`). Reviews run `reviews_at_once` at a time across all repositories (Settings,
1 to 8, default 1), never two of one PR; the rest wait, still `running`. A review a person started goes ahead of every
automatic one. A review checks the model's pause, and an automatic one the budget and the usage window, again when its
turn comes (`pausedAtTurn`): a burst of PRs all passes the check at the door before any of them has spent anything. A
limit with a known end keeps it waiting in the queue until then; over the budget it pauses until an admin raises it.
An automatic review that arrives while over the budget is queued all the same (never refused at the door), so it
pauses for the budget and starts by itself once the budget is raised or the month turns.

## 5. After a comment is posted

1. **Watching** (`watch.go`). `watchPR` reads every review thread on the PR (GitHub GraphQL), matches prism's own by
   fingerprint, and decides what happened: `addressed` (the commented lines changed), `resolved`, `disputed` (a
   person replied) or `ignored` (merged untouched). It runs on GitHub webhooks, every 15 minutes without a live webhook (the `watch` job, see "Webhook or polling") and
   from the review page's "Sync comments". Each change is written as a `Decision` (`decisions.go`).
2. **prism's own comments** (`own.go`). prism never answers, acts on or learns from its own comments, and reads
   fingerprints only from them. prism posts only as its GitHub App's bot (`appIdentity`: `<slug>[bot]`), an account no person
   shares. `isPrismComment` decides: a comment prism posted in this process (`postedIDs`, the ids GitHub returned for
   every post), or any comment by prism's login (`sameLogin`: `<slug>[bot]` in REST and webhooks, `<slug>` in GraphQL).
   Everything prism posts still ends with its marker after any code block is closed (`withMarker`, `clipReply`:
   `prism:fp=`, `prism:sticky`, `prism:summary` on review bodies, `prism:mention`, `prism:reply`), which later reviews
   read fingerprints from; text from a model or a person has the marker syntax broken (`safeText`, `markerRe` covers
   every marker), and a marker in anyone else's comment counts for nothing. A resolution by prism's login is
   prism's.
3. **Following up** (`reply.go`). For each thread, `threadJobsFor` decides whether prism has something to do: a new
   reply to answer, a fix to check, or a lesson to learn. Each job is a `queued` work row (so a restart runs it
   again; none is ever turned away), and each pull request's worker runs its jobs in order with `prompts/reply.md`
   against the PR's current code, pull requests side by side (at least two at once, more when Reviews at once is
   higher). prism replies, resolves the thread when the code is fixed or
   the reply is right, and stops after three replies.
4. **Mentions** (`mention.go`). Anyone with write access can ask prism something on a pull request: a comment in its
   conversation or in any review thread that mentions prism's GitHub App. The call word (`callWord`) is `@` and the
   app's slug, read from the settings, so for an app named prismreview-app: "@prismreview-app explain this comment
   better", "@prismreview-app where is this used?", "please fix this @prismreview-app"; `@<slug>[bot]` counts too, in
   any case. Before the app exists there is no call word and nothing calls prism. It counts as a word of its own in
   the comment's prose (`triggerSpans`: not `@prismreview-apps`, not `x@prismreview-app.com` in an email address, not
   in code, a `>` quote or an HTML comment). The webhook (`handleGitHubEvent`) checks for the review command first
   (`reviewCommand`: `@<slug> review [quick|standard]` in the conversation, only in the comment's prose: not in code
   or a quote; prism's own comments start nothing), then hands the comment to `mentionHook`: it answers only on repositories with
   on-demand reviews on, only people GitHub's permission API says can write (never the comment's
   author_association, which counts read-only members), never bots or prism itself (`isPrismComment`), each comment once
   (`firstTimeKept`: in memory and in `handled_comments`, so the webhook and the mentions poll, before and after a restart, act on it once), and reacts with eyes. It records its decision per comment (`mentionSeen`). Jobs wait in a queue per pull request (`enqueueMention`, one answer at a time; none is turned away for the number waiting), and at most two answers run at once across pull requests (`mentionSlot`). Each question is a `mention` work row from when it is queued until its answer ends, so a restart answers one that waited or was cut off (`retryMention`; a question edited or deleted while it waits updates or closes its row). `runMention` checks the
   monthly budget / usage limit (over it, prism says so once), reads the PR (`mentionContext`: `fetchPRContext`, the review thread with
   prism's finding when it is one, or the conversation before the comment, and prism's latest review) and runs the model
   with `prompts/mention.md` and `mentionSchema` (Read, Grep and Glob only). The answer goes where the question was
   (`postMentionReply`): a reply in the review thread, or a new comment quoting the request. Model text goes through
   `safeText`: outside code its HTML comments are removed and an open `<!--` escaped, its @mentions and the call
   word defused (`defuseTrigger`: a zero-width space after the `@`, so prism's posts never call it); prism's
   marker syntax (`prism:fp=`, `prism:sticky`, ...) is broken everywhere; code keeps every other byte, so a suggestion
   stays exact. A suggestion cut by the length limit is left out whole (`clipReply`). The reply ends with "Asked by
   @who". When prism can't read its own login, it still says it couldn't answer. When the person asked for a code
   change (intent `change`), `mentionChange` (`change.go`) takes over; a mention in one of prism's own threads is
   answered here only: `threadForReplies` keeps the conversation worker away from it, following `mentionSeen` or, after a
   restart, `handled_comments`. A comment the hook never decided counts as a mention only while it is fresh (still on
   its way by webhook or poll; the same permission check). An older one is the conversation worker's, so a question the
   mention poll never read (it reads each pull request's newest threads; every pull request updated since its cursor,
   page after page) is still answered. The worker's prompt marks it as answered separately.
   A person's review body that calls prism (`pull_request_review` "submitted", `hookReviewBody`) is a question too:
   the same checks, once per review (`reviewBodyKeyOf`), answered in the conversation ("Asked by @who in this review"),
   no eyes (GitHub has no reactions on reviews).
   **Edits and deletions** (`hook_mentions_edit.go`). Every answer is recorded as it is posted (`noteAnswer`, from the
   answer's `prism:mention id=` marker, in `mention_answers`), so prism finds it again without asking GitHub. An edited
   question (`hookMentionEdited`, `hookReviewBodyEdited`) waits until the comment has been quiet for 20 seconds
   (`debounce`, `editDebounce`: quick edits are one), is handled once per edit (`handleOnce` on its `updated_at`) and
   never after a later change was handled (`laterChangeHandled`). Still a question: it goes through the same queue and
   checks as a new one (writers only, no bots, on-demand on), with `mentionJob.Edited`, and `postMentionReply` replaces
   the answer in place (`editMentionAnswer` → `editOwnComment`; no new comment) ending "Updated after the question was
   edited"; a question still waiting in the queue just gets the new text. No longer a question: the answer becomes one
   line, "The question was edited and no longer asks prism anything.". A deleted question (`hookMentionDeleted`): the
   answer becomes "The question was deleted." and a queued one is dropped. A question taken back while prism answers it
   gets no answer: `questionTakenBack` reads it again (`readQuestion`) before the model runs, before a requested change
   is made and pushed (`pushStillAllowed`), before the answer is posted (`postAnswer`) and right after, when the answer
   becomes the one line. That doesn't depend on its event, so it holds without a webhook and after a restart. When
   GitHub can't show the question, nothing is posted and the question is `mention` work `recovery.go` retries (a change
   isn't pushed, and is proposed instead); when it can't right after the post, the retry only looks at the question
   again (`Posted`) and never answers twice. An edit that adds a question, or
   `@<app> review`, to a comment prism never acted on is handled like a new comment (once per comment ever, through
   `firstTimeKept`); a review command already handled never starts another review, and taking it out does nothing. A
   failed edit is `edit` work that `recovery.go` retries. An edited or deleted answer to a lesson ask: see Confirming
   lessons on GitHub.
5. **Changes** (`change.go`). `canPush` decides whether prism may push: the repository's "Let prism push changes"
   switch (`RepoCfg.Push`, off by default), the PR branch in the same repository (never a fork), the person can
   write, the PR is open, and GitHub doesn't guard the branch (`branchGuarded`: branch protection, or a ruleset rule
   other than deletion, force-push and linear-history ones, which a bypass list may let an app through).
   Either way `makeChange` adds a fresh worktree at the PR head (`newChangeTree`, under `<data>/changes`) and runs
   the model there with `prompts/change.md`, `changeSchema` and the tools Read, Grep, Glob, Edit and Write only
   (`editTools`; no Bash, no web), with `--restricted`, so the operator's own Claude settings can't widen where it
   writes. Changes are Claude Code's alone: with another provider `makeChange` stops before the worktree with a reply
   that the change is the person's to apply (prism's own loop has no write tools, and refuses a run that asks for
   them). That run sees only what people with write access (and prism) wrote (`changeVars`, `writersView`): the
   PR's title and description only when its author can write, and prism's own replies only when they are answers
   recorded, as they were given, as written from writers' text alone (`cleanAnswers`, in memory: a non-writer can
   delete their comment, or it can fall out of the 10-comment window, so what is still visible can't decide). prism's
   latest review counts only when it read writers' text alone (`reviewWritersOnly`, worked out where Push is on: the
   PR's author, every comment it listed, every linked issue, and prism's own comments it read). When the first run
   read anything else, its proposal, its summary of the request and the review are left out too. Then prism, not the model, reads the result with git
   (`stageChange`) and checks it (`gateChange`): at least one change, every path relative and inside the worktree
   with no symbolic link on the way, no `.git`, nothing under `.github/`, no CI or ownership file (`ciPath`:
   `CODEOWNERS`, `action.yml` anywhere, `.circleci/`, `.gitlab-ci.yml`, `Jenkinsfile`...), no `.gitmodules`, no symbolic links or
   submodules, no binary files, no files stored through a filter such as Git LFS, at most `maxChangeFiles` (20)
   files and `maxChangeLines` (400) changed lines, and the worktree's `.git` file untouched. Git commands in the worktree name its git dir as read before the run and use no
   hooks and no global or system git config (an `insteadOf` there could send the push over other credentials). Right
   before the push, `pushStillAllowed` runs `canPush` again with the settings and the PR as they are then. `commitChange` commits as prism's GitHub App bot (`prismIdentity`, the noreply address) with the message
   "<change request>" and "Requested by @who in <comment link>" (the change request is the first run's summary, on one
   line with mentions and CI-skip directives such as `[skip ci]` removed; when that run read text by people without
   write access, the subject is the fixed "Make the change asked for on the pull request" instead); `pushChange` checks that the branch is still at the
   head prism started from (`ls-remote`) and pushes with a normal push, so a branch that moved is never overwritten:
   prism replies that it changed and to ask again. The installation token goes to git only as an `http.extraheader` for
   `https://github.com/` in that one command's environment (`gitNet`), never in its arguments, the remote URL or
   `.git/config`, and `redact` takes it out of every error. The reply names the commit, the files and a short
   summary, and says prism didn't run the tests. When prism may not push, the same run gives the proposal: a
   suggestion block when the change is one hunk at the thread's lines (`suggestionFor`), else a collapsed diff, plus
   one sentence on why it didn't push. A failed check, run or push leaves the branch alone; the reply shows the
   change the run made when there is one (else the first proposal) and says why in one sentence. The worktree is
   removed every time.
6. **Learning.** When the team resolves a thread they argued without changing the code, `learnFromThread` keeps the
   lesson for the pull request (`holdLesson`, see "Learning only from the main branch" below). When prism agrees with a
   reply, its answer carries the question whether to remember the lesson; the others are asked about when the pull
   request merges into the main branch (`asks_early.go` and `asks.go`, see "Confirming lessons on GitHub" below).
   After the merge `applyLesson` adds it to the repository's rules (`addLearning` in `learnings.go`).
   Lessons about security, data or high-severity bugs become proposals in the learnings chat, which an admin
   applies. Rules are injected into every later review of that repository. `Talk.Learned` says what became of a
   lesson: `held`, `asked` (in prism's reply), `confirmed` (it waits for the merge), `asking` (after the merge), `dropped`, `rejected` (on GitHub), `rule`, `proposal` or `none`.
7. **The learnings chat** (`learnchat.go`). A conversation per repository, in the chat dock beside the Learnings
   page's rules. Someone writes
   what a review missed (naming a PR finds it: `prMention`), pastes a comment, or asks about the rules. The answer
   runs in the background (`runLearnChat`): it reads the PR (`fetchPRContext` in `prcontext.go`: head, diff, people's
   review comments) or the default branch (`learnTree`), and every tool call and every sentence the model writes
   between them is a step in `learnRuns`, which the page polls to show prism thinking. The answer
   (`prompts/learnchat.md`) may carry a `RuleProposal`: rules to add, edit or remove (named R1, R2… in the prompt,
   stored by their text) and a regression case. Nothing changes until an admin applies it (`applyRuleChanges`):
   a rule that changed in the meantime is refused, edits keep the rule's provenance, removed rules go to the
   archive, and the regression case becomes a `prism eval` case (`writeRegressionCase`).

   **Apply learnings automatically** (`learnauto.go`; Settings → Repositories, `auto_learn`, off by default). With
   it on, every proposed learning change for that repository is applied the moment it is made instead of waiting
   here: the learnings chat's own proposals, reading merged pull requests, nightly dreaming's rule items (every
   switch), lessons from people's replies, Bypass notes and posted comments that would have become proposals, rules
   suggested in the repository chat, and lesson asks nobody answered on GitHub (this replaces the old
   `ask_auto_apply`, which is read as `auto_learn` when the settings load). Changes about security or data, and
   edits or removals of a rule a person wrote (`ruleNeedsAdmin`: the same check dreaming uses), still wait for an
   admin (a rule prism wrote that a person reworded, in the learnings chat or an import merge, is the person's from
   then on: its `origin=` is dropped, `personsProv`; one reworded onto a protected topic is too, `rewordedProtected`) unless the second switch, **Also apply security, data and changes to people's own rules**
   (`auto_learn_all`), is on too. The team's shared learnings have the same two switches on the Learnings page
   (`team_auto_learn`, `team_auto_learn_all`): they govern "Share learnings across repos" suggestions. Imports from
   files and dreaming's items that aren't learnings (links, summaries, security helpers) always wait. Each proposal
   is stored in the chat first and applied after (`postProposal`, `applyAutoMsg`), so one that can't apply (a rule
   changed since) stays waiting and says why, and a redelivered webhook or the poll finds the stored message instead
   of applying twice. An applied change is a decided chat card marked **Applied automatically** with what changed,
   where it came from and **Undo**; it never counts as waiting.

   **Every change is a version** (`learnversions.go`). A repository's rules and the team's learnings are written
   only by `changeRules` (a new document from the current one) or `appendRule` (one line appended in one statement,
   never written back from a read): each reads the rules in the same transaction, locking the row, writes them, and
   adds a `rule_versions` row with the rules before and after, who (`who`: a person, or `prism`), where from
   (`source`: `manual`, `chat`, `lesson`, `bypass`, `merge`, `reply`, `repochat`, `ask`, `dream:<switch>`,
   `import`, `shared`, `restore`), the pull requests (`prs`) and a short note. A read that fails ends the
   transaction, so the rules are never wiped. Nothing is pruned. **History** under the rules (and under the team's
   learnings) lists every change, newest first, a page at a time, with its added and removed lines; an admin
   restores any version or undoes the newest change. Restoring and undoing write a new version ("Restored the
   version from …") and never delete one; Undo after Undo walks back one change at a time. The chat's Undo of an
   automatic change restores every learnings document it wrote (`undoBatch`) to how it was before it.

   **Importing rules from files** (`learnimport.go`). An admin who already has guidelines written for a repository
   (review notes, a style guide) uses **Import from file** next to the rules editor, or drops the files on it:
   up to five `.md`, `.markdown` or `.txt` files with the chat's limits, 200 KB of text in all, and an optional
   instruction ("only the security section"). `POST /api/learnings/{owner}/{repo}/import` is admin only and shares
   the chat's one-run-per-repository slot (`learnRuns`). The model (`prompts/learnimport.md`) gets the numbered rules,
   their headings and the files as untrusted data, and returns items, never a document: `add` (with the heading to
   file it under), `merge` (an edit of Rn that must keep its backticked specifics), `duplicate`, `conflict` (both
   quoted, nothing changed) and `not_rule`; `remove` only when the instruction asks. `renderImport` builds the new
   document from them, keeping every other line verbatim with its provenance; new rules get `from import:<files>`.
   The result is a `RuleProposal` with `Import` set, posted in the chat with an "Imported from …" pill and shown as
   a change list and a line diff. Applying it (`applyImport`) refuses if the rules changed since (`Base`) and writes
   the document as a version with the note "Imported from …"; **Edit before
   applying** sends the admin's edited text through the same call. When the budget is reached or the model fails,
   **Append as is** (`as_is: true`, `appendAsIs`) proposes the files' text under `## Imported from <file>`, with
   comment markers broken up, the file's own headings moved two levels down (`demoteHeading`, fenced code left alone)
   and provenance on each `- ` line. Undo in the version history (`restoreDream`) also marks the import's chat card
   as undone (`markImportUndone`). File names are cleaned (`cleanImportName`) before
   they reach a heading, a provenance comment or the page. If the result is longer than the 8,000 characters each
   review reads, the proposal says how many of the oldest rules would stop being used.
   You don't need to import a repository's committed `CLAUDE.md`, `AGENTS.md`, `REVIEW.md`,
   `.github/copilot-instructions.md`, `.github/instructions/claude-review.md` or the
   `.github/instructions/*.instructions.md` files whose `applyTo` matches the change: every review already reads them
   from the base branch (`repoInstructions` in `context.go`).
8. **Learning from merged PRs** (`merged.go`). When a pull request merges into the repository's main branch (the
   `pull_request` webhook with `merged: true` and `base.ref` equal to `mainBranch`, or `pollMergedOf` in the
   15-minute pass for PRs merged in the last three days, listed with `?base=<main branch>`, a conditional request that
   GitHub answers 304 while nothing closed), `learnFromMerged` reads it once (it refuses any other base itself too): `claimMerged` marks it in the `pull_requests` table first, so a webhook and
   the poll never both read it, and `unclaimMerged` takes it back out when the read fails so the next poll retries.
   Only resolved threads a person started go to the model (`prompts/merged.md`), with prism's own review of the PR. The
   points prism missed that make a rule arrive in the learnings chat as one prism message with a proposal, waiting
   for an admin like any other. A merged PR with no such threads costs no model run. One merged PR is read at a
   time (`mergedSlot`): a release that merges twenty PRs queues twenty reads instead of starting twenty checkouts.
9. **Dreaming** (`dream_passes.go`, one `dream_<switch>.go` per switch; [learning](learning.md#dreaming-switches)).
   Every night, and the instant parts on every merge, prism runs the switches an admin turned on (Settings →
   Dreaming): links, summaries, retire, tidy (`dream.go`: small, validated edits of the rules, backed up), explain,
   habits, security, share. It reads only the decisions of pull requests merged into the main branch
   (`loadLearnableDecisions`: decisions joined to `pull_requests.into_main`); each switch's mark names its inputs, so
   a merge makes it due again. Model calls are bounded by money (per repository, per night), never by count: tidy
   reads every evidence row (`gatherEvidence`), the newest inline up to `tidyEvidenceInline` bytes and all of them in
   `evidence.json` beside the prompt; its shrink guard (never more than max(3, 40%) of the rules removed at once) stays.
   A link checked from both of its listed repositories counts one stale night a night (`dreamState.Flagged`).
   Undo (`POST /api/dream/{owner}/{repo}/restore`) names the version the page showed as newest (`{version}`) and is
   refused (409) when the rules changed since; undoing a kept dreaming item marks it "kept, then undone". The
   on-merge run waits a few seconds (`dreamMergeSettle`) and then reads the main branch's head, so a burst of merges
   (quick pushes, a merge's closed and push webhooks) is one run; merges during a run make one more run after it.
   Insights, `GET /api/stats` and the category priors count every decision: they measure, they don't learn rules.

### Learning only from the main branch

`mainbranch.go`. Each repository has a main branch: `RepoCfg.MainBranch` (Settings → Repositories, checked with
`GET repos/{o}/{n}/branches/{branch}` when it changes, stored as typed), else the GitHub default branch
(`defaultBranch`: `GET repos/{o}/{n}` `.default_branch`, cached per process for an hour; when GitHub can't say, the
last answer or `main`, logged once and retried after five minutes). `mainBranch(owner, name)` is the one helper
everything asks. prism learns only from pull requests merged into it; it still reviews pull requests into any branch.

- **The base branch** of each pull request is stored in `pull_requests.base_ref` whenever prism sees it: the webhook
  (every `pull_request` action, so an edited base is followed), a review's fetch, the watcher (`baseRefName` in the
  threads query), the state poll (`baseRefName` in the GraphQL aliases) and the merged poll. No extra GitHub call is
  needed, except `fetchPR` for a merge seen with no base recorded.
- **Settling.** `prStateNow` (and a review's fetch) call `prLearnEffects`: when a pull request is recorded merged or
  closed, `settlePR` decides once whether it merged into the main branch of that moment and stores it
  (`settled_at`, `into_main`, and `learn_note`, the sentence the review page shows otherwise). So changing the main
  branch later only affects later merges. A reopen after a close (`reopenPR`) clears the decision and holds the
  lessons that close dropped again (not one people said no to); a merge can't be reopened. Then `asksFollowPR` brings
  the questions asked in prism's replies in line (below).
- **Held learning** (`held_learning`, one row per lesson or per review's link evidence, deduped by `key`): lessons
  from `learnFromThread` (the `lesson` and `learn` thread jobs, and replies prism agreed with) and link evidence from
  `learnLinks` wait there while the pull request is open. `releaseHeld` applies them when it merges into the main
  branch (`applyLesson`: a rule, or `proposeFromReply`'s proposal in the learnings chat; `creditLinks`: the
  two-pull-request rule for links); `dropHeld` drops them otherwise, with the note. Something taught after the
  decision is applied or dropped at once. `heldMu` serialises holding and settling, so nothing is left behind by a
  merge arriving while a lesson is being held. Every later merged or closed state recorded runs `settlePR` again,
  which retries a release that failed.
- **The review page** gets `base_ref`, `held_lessons`, `main_branch` and `learn_note` with the review
  (`reviewPRFields`), and shows a note above the tabs.
- **Direct pushes** to the main branch, without a pull request, are never learned from: there is nothing to learn
  from (no review, no discussion).
- **Chats.** The repository chat and the map chat read each repository at its configured main branch
  (`mainTree`: `+refs/heads/<branch>:refs/prism/branch/<branch>`, behind the same size and disk guard), or the
  default branch when none is set; the prompt names the branch (`readBranchText`). Reviews, indexing and the
  learnings chat keep reading the default branch (`relatedTree`).

### What a pull request taught

`hook_learned.go`. The review page of a pull request shows what it taught prism, read from the database only (no
GitHub call, nothing new recorded): `loadPRLearned` joins what each learning path already keeps.

- **Where a lesson came from** (`source`): `reply` (a person's reply or correction on prism's finding,
  `held_learning`), `ask` (the same, after the PR's people were asked to confirm it: `lesson_asks`), `bypass` (a
  Bypass or same-change note: a rule straight away, or a proposal for an admin), `chat` (the learnings chat about
  this PR), `merged` (the team's resolved discussions read at merge, `merged.go`) and `signal` (a decision with no
  rule text: a finding dismissed without a note, prism's comment deleted on the PR or its review dismissed; the
  newest decision per finding, left out when that finding taught a lesson).
- **What happened** (`outcome`): `held` (waits for the merge; the banner above the tabs lists these), `asking`,
  `admin` (a pending proposal in the learnings chat, or an ask an admin decides), `rule`, `changed` (an admin's edit
  or removal of an existing rule), `dropped` (with why: closed, merged elsewhere, discarded or left out by an admin,
  dropped on GitHub), `removed` (it was a rule and isn't any more) and `signal`.
- **Rule provenance.** A rule names the pull requests it came from in its provenance comment (`from
  https://github.com/o/n/pull/12 (...)`), which every writer adds, edits keep and dreaming's merges combine, so a
  rule's pull requests live with the rule in `repo_docs`. `rulePRs` reads them (only from the comment, never from the
  rule's text); `ruleSources` lists them for the Learnings page ("from #12, #40"), and a chat proposal shows the
  pull request its `from` names. Older rules without one show nothing. A lesson is matched to its rule by the rule's
  text, else by its finding's fingerprint (`fp=`), so an admin's rewording still finds it.
- **Undo** (admins) removes the rule through the one versioned write (`applyRuleChangesAs`): a new version in
  `rule_versions` ("Undo: a rule from #12", who did it, the PR), so the Learnings page's History can put it back, and
  the rule goes to the archive.
- **Links.** `#/learned/<owner>/<repo>/<number>` opens the PR's review page at the panel
  (`#/reviews/<id>/learned`), or the panel alone when prism never reviewed it. The Learnings page's "from #12" links
  and a merge's run on the Schedules page (`learn-merged`) use it.

### Confirming lessons on GitHub

`asks.go` (the rules) and `askgh.go` (GitHub). The people who argued on a pull request know why prism was wrong far
better than an admin reading the lesson weeks later, and they never get prism's app: everything they do happens on
GitHub. So prism asks them there (on when the repository's `ask_lessons` is, the default), one row of `lesson_asks`
per held lesson: in its own reply while the pull request is open when it can, else at the merge.

- **In prism's reply, before the merge** (`asks_early.go`). When prism agrees with a person's reply and holds a lesson
  from it, the question goes in that same comment (`askReplyBody`):

  > You're right: `parseMoney()` rounds first.
  >
  > **Remember this for future reviews?**
  >
  > \> Money amounts in billing/ go through `parseMoney()`; don't flag float math there.
  >
  > 👍 yes · 👎 no · reply with a correction, or `@prismreview-app keep` / `@prismreview-app drop`
  >
  > <sub>People who can write to this repository and this pull request’s reviewers can answer. prism uses it only once
  > this pull request merges into `main`. If nobody answers within 7 days after the merge, an admin decides.</sub>

  The lesson is held first, then the row is written (`newReplyAsk`: `posting`, with prism's answer in it), then the
  comment is posted (`postReplyAsk`). A job that stopped in between finds its row (`askForReply`) and ends with the
  same answer, without the model; a comment GitHub took is found by its marker. The thread is resolved as before.
- **Answered before the merge.** A yes makes the ask `waiting`: the lesson stays `held`, in no review. An objection
  while it waits makes it an admin's; a no drops it at once. When the pull request settles, `asksFollowPR` (called by
  `prLearnEffects`, and by the pass for one a restart left half done) learns a `waiting` lesson with no second
  question, gives an unanswered one its `due_at` (`ask_days` from the merge), and turns a question that never got onto
  GitHub into an ordinary one. Closed or merged elsewhere: `rejected` with outcome `closed`, and `was` keeps where it
  stood, so a reopen brings it back with its answer.
- **The lesson changes** (the reply is edited, prism's answer is edited): `moveAsk` gives the question the new lesson
  and `postReword` edits the comment. No answer counts until the new wording is on GitHub, and then only one newer
  than it by GitHub's clock (`reword`, `worded_at`, `oldAnswer`). A deleted reply or an unresolved thread ends the
  question (`endAsk`, outcome `gone`).
- **At the merge**, `releaseHeld` hands the held lessons to `askFirst`: those with a question keep it, every other one
  becomes a row and is asked about now (none is applied unasked for being one too many). Their `held_learning` rows go
  to status `asking`.

The rest is the same for both kinds.

- **Where, at the merge** (`postAsks`). A lesson whose finding has prism's review thread on GitHub (`fetchThreads`, `prismThreads`
  by fingerprint) is asked in that thread, a reply under the finding, so the context is right there and the people
  who argued are subscribed. Lessons with no thread of their own (the review chat, a finding only in the summary, a
  second lesson from the same thread) go into one comment in the conversation, numbered, each linked to where it came
  from. With posting held (the repository's "Hold comments for a person", or manual posting in Settings) the rows
  wait as `queued` after the merge (prism's replies carry no question then) until an admin presses **Send now** (or **Skip asking**: learned as before).
- **Who is mentioned** (`askPeople`): the PR's author and the people who replied in, or resolved, the lesson's
  thread, once each across the round, at most five per comment, only people who can decide (`askEligible`), never bots
  or prism's own account. A question in prism's reply mentions nobody: it answers the person.
- **What it says at the merge.** In a thread:

  > Merged. Before prism remembers this for future reviews of this repository:
  >
  > \> Money amounts in billing/ go through `parseMoney()`; flagging float math there is wrong.
  >
  > @author @dev React 👍 to keep it, 👎 to drop it, or reply with a correction (for example “only in
  > `billing/legacy`”). If nobody answers in 7 days, an admin decides.
  >
  > <sub>People who can write to this repository and this pull request’s reviewers decide. You can also reply `@prismreview-app keep`, `@prismreview-app drop`
  > or `@prismreview-app change: <the rule as it should read>`.</sub>

  (with your app's call word in place of `@prismreview-app`).

  In the conversation: a numbered list ("1. “…” (from this thread)") and "React 👍 to keep all of them or 👎 to drop
  all of them, or reply per lesson: `keep 2`, `drop 2`, or `2: <a correction>`." Lesson text goes through `safeText`
  (no pings, no call word, no markers); every comment ends with `<!-- prism:ask key=… -->` (`ownMarker`, `markerRe`).
- **Who decides** (`askEligible`, the one function every kind of answer goes through, asked when the answer is read).
  People who can write to the repository, and the pull request's reviewers. Nothing else is widened: review commands,
  changes, whose reply teaches a lesson and `@<app> lessons` stay with `canWrite`.
  *Writers* are who GitHub's permission API says can push (`canWrite`: `GET
  repos/{o}/{n}/collaborators/{login}/permission`, which the app can call with Metadata: Read, so no
  extra permission; remembered an hour). A comment's `author_association` only pre-filters: `CONTRIBUTOR`, `NONE`,
  `FIRST_TIME_CONTRIBUTOR`… are ignored without a request, and `OWNER`, `MEMBER`, `COLLABORATOR` still need the
  permission API (members and collaborators include read-only people). A reaction carries no association, so the
  permission API decides alone.
  *Reviewers* (`askReviewer`) are requested on the pull request, by name or through a requested team, or submitted a
  review. On a public repository anyone can submit one, so there it counts only when GitHub calls its author `OWNER`,
  `MEMBER` or `COLLABORATOR`, or when they had been requested (GitHub takes a person off the requested reviewers once
  they review, so the pull request's events are read for that). The author never counts as their own reviewer. A
  team's members are read with `GET orgs/{o}/teams/{team}/memberships/{login}`, which needs the App's Members
  permission; prism doesn't ask for it, and a refusal is a no. It costs two conditional reads per pull request, remembered five
  minutes (a no is read again after 30 seconds, in case they were asked to review just now). When GitHub can't say,
  nothing is recorded and the answer is read again later.
  Bots never count; prism's own comments (`isPrismComment`) and any reaction by prism's
  login never count. What didn't count
  is still recorded, for the Learnings page. A 👍 or 👎 that didn't count is checked again on the next passes, so it counts
  once its author is asked to review; a reply is judged once, when it is read (they can reply again).
- **Outcomes** (`evaluate`, on the question that is current: the update while a correction waits):
  an eligible 👍 and no eligible 👎 keeps the lesson (`learnAsked`: a rule with "confirmed on GitHub by x" in its
  provenance, or a proposal in the learnings chat for security, data and high-severity lessons); an eligible 👎 and
  no 👍 drops it (`held_learning` status `dropped`, note "Rejected on GitHub by x", restorable); both make it an
  admin's, and prism replies once "Thanks — an admin will settle this." A reply in the thread that isn't a command
  goes to the model (`readCorrection`, `prompts/lessonfix.md`, fast model, an empty folder, the reply marked as
  untrusted data): keep, drop, not about the lesson, or a correction, which prism posts as "Updated after x's
  correction: > … React 👍 to this comment to keep it as updated" and waits for a 👍 on (a 👍 on the old question
  no longer counts). `@<app> change: <text>` (and `change 2: <text>`) keeps the text as written, no model: it is
  its author's yes, and what was said before it no longer counts (`setBy`). A keep said before a correction's update is
  on GitHub doesn't count for the corrected wording. A
  correction the model fails to read three times goes to an admin. When nobody answers in `ask_days` (default 7, at
  most 30) the ask goes to an admin (`askTimeouts`), or with "Apply learnings automatically" (`auto_learn`) is
  learned and posted in the learnings chat as applied automatically, with Undo. At the timeout the votes recorded
  are counted first (one whose counting failed decides it then), and a writer's reply the model hasn't read yet (the
  budget, failures) sends it to an admin as `unread`, never applied as unanswered. Each decision edits prism's
  question to say what became of it ("**Kept:** confirmed by maint.").
- **Reading answers.** Comments come by the webhook (`askHook`, before review commands and mentions in
  `handleGitHubEvent`; a comment about the lessons whose author's write access GitHub couldn't say answers 503, so the
  event is handled again: "@<app> lessons" on a pull request without open questions has no pass to read it) and by
  the pass. Reactions have no webhook event: the `asks` job runs `askPass` every 15 minutes:
  timeouts, posting what isn't on GitHub yet, corrections not read yet, then for each pull request with open
  questions (unless `pollPaused`) one conditional `GET …/pulls/{n}/comments?since=` when it has thread questions, one
  `GET …/issues/{n}/comments?since=` (not before the merge: those questions are all in threads) and one `GET …/comments/{id}/reactions` per open question (`getCond`: a 304
  costs no rate limit). At most 2 + 6 requests per merged pull request per pass while it has open questions, nothing
  once every lesson is settled: about 770 a day per pull request at worst, nearly all 304s. Before the merge a pull
  request is read every pass on a question's first day, hourly in its first week, then every six hours, and not at all
  after 30 days with nothing new (`pollEarly`): the merge starts it again and finds the reactions. A yes that waits for the merge is polled
  the same way, for a 👎 (then an admin decides), and its reactions are read once more at the merge before it is learned
  (`readReactions`; if GitHub can't say, the next pass finishes it). So is, until the merge, a lesson a reaction dropped or
  sent to an admin as a disagreement (`mayReopen`). A 👍 or 👎 no longer in GitHub's list was taken back (`takeBack`): it
  stays in the history, stops counting, and the votes left decide again. Only a whole list just read says so, never a
  failed read or a 304. Each person has one vote, their last (`votes`): swapping one's own is no disagreement. Closing it, settling
  the question or deleting the comment stops it. Replies don't wait for any of this: they come by the webhook.
- **Idempotent.** Each vote is an event on the ask keyed by its GitHub id (`rx:<comment>:<login>:<content>`,
  `c:<kind>:<id>`), so the webhook, the pass and a redelivery record it once. Before posting a question, an update or
  a notice, prism looks for its marker on GitHub (`markedIn`, `markedComment`): a question GitHub took before a
  restart is found, not posted again. `askLock` serialises every change to a pull request's rows (per pull request, `prLock`: posting one pull request's questions, which talks to GitHub under it, never holds up another's).
- **Commands** (`askCommands`). In a lesson's thread: `@<app> keep`, `@<app> drop`, `@<app> change: <text>` (also
  without the call word, and 👍 / 👎 typed as a reply); anything else is a correction for the model, unless it calls prism
  with another question (a mention). In the conversation, per line: `keep 2`, `drop 2`, `keep` / `drop` (all),
  `2: <correction>`, `change 2: <text>`; other comments are left alone.
- **Edited or deleted answers** (`askAnswerChanged`, `hook_mentions_edit.go`). Before the lesson is decided, or while a
  yes waits for the merge (it is then a question again), what prism
  read from the comment is forgotten and an edit is read again (`handleAskComment`; a deletion only takes its vote
  away). After the decision the change is recorded on the ask ("edited after the lesson was decided"), and when the
  lesson became a rule and the comment counted, an admin gets a proposal in the learnings chat to remove the rule or
  reword it as the answer now says (`proposeAskChange`, once per change). The rule itself is never changed there. `@<app> lessons` anywhere on a pull request
  lists what prism learned from it and where each lesson stands (`lessonsReply`), for people with write access, once
  per comment.
- **The Learnings page** shows "Waiting for the PR's people" (`GET /api/learnings/{owner}/{repo}/asks`): each open
  lesson, and each confirmed one that waits for its merge, with its pull request, who was asked, the votes so far, the days left and the conversation on GitHub (what
  counted and what didn't, with links), and those decided in the last 30 days. Admins can **Send now**, **Skip
  asking**, **Keep**, **Drop** and **Restore** (`POST …/asks/{id}`); an admin's keep is a rule even for a protected
  lesson (an admin is who those wait for).

### When a pull request closes or merges

`prstate.go` keeps each reviewed pull request's state in `pull_requests` (`state`, `closed_at`, `merged_at`,
`checked_at`, `base_ref`). Every writer goes through `setPRState(owner, name, num, state, base, at)`; a reopened PR is `open` again,
which clears `closed_at` (so `watchTargets` keeps its meaning: a PR is followed until it closes, and again when a
review is posted after a reopen). `prStateNow` records a state read from GitHub and, when the PR has just become
merged or closed, stops the reviews still running for it (`stopForClosedPR` → `Review.stopWith`, reason "Stopped:
the pull request was merged" or "closed"; chats and indexing are never touched, and a review started more than a
minute after the close was started on a closed PR on purpose and keeps running). The state comes from:

- **The webhook**: `pull_request` `opened`, `closed` (merged or not) and `reopened` record it for the PR, whether or
  not a review was posted (in a listed repository always, elsewhere when prism has a review of it). The watcher
  (`watchHook`) still runs, and `learnFromMerged` when the PR merged into the main branch. A merge or close also
  settles what the PR taught (see "Learning only from the main branch").
- **The watcher**: `watchPR` reads the state with the threads of a posted review (`markClosed`, `unmarkClosed`).
- **The poll** (`pollPRStatesOf`, in the watcher's 15-minute pass for repositories without a live webhook, and in the 6-hourly safety sweep for those with one): it asks only about
  PRs that have a review not posted yet (finished, not posted or settled) or still running, created in the last 90
  days, whose recorded state is not `merged` or `closed` (eval replays are left out). Per repository it sends **one**
  GraphQL request with an alias per PR (`pr123: pullRequest(number: 123) { state mergedAt closedAt }`), 50 PRs per
  request at most, with the same GitHub client as everything else (`newGH`: the app's installation token for the repository's owner). A PR
  recorded merged or closed is not asked again; a reopened one comes back by the webhook, the watcher or the
  just-in-time check. A PR GitHub can't find (deleted, or the app isn't installed on it) records nothing and is logged once.
  When there is nothing to ask, the poll sends nothing.
- **Just in time**: `GET /api/reviews/{id}` refreshes the PR's state in the background when `checked_at` is older
  than two minutes (not for a merged PR, which can't reopen), without making the page wait; and `submitReview`
  reads it from GitHub before every post, a person's or prism's (`checkPostable`; when GitHub can't answer, the
  recorded state decides). A merged or closed PR is refused with a 409 (`prClosedErr`). `autoPost` then neither
  posts nor settles the review: it is held for a person (`manual`, with a `post_error` saying the PR closed first).

The effects: unposted reviews of a merged or closed PR aren't postable and leave Waiting to post for the Reviews
page's **Closed** tab (`pr_state` in `GET /api/reviews`, joined in the same query); when the PR is reopened they are
back in Waiting to post. Watching stops (as before). A merge marks the open untouched comments `ignored` (as
before); a close without a merge marks nothing. On a merged or closed PR, a mention is still answered, but a request
to change code is refused (`mentionPRState` in `runMention`: "This pull request was merged, so prism won't change its
code."), and `@<app> review` gets a reply that it is closed instead of a review (`commentPRState` in
`handleGitHubEvent`). Nothing is ever deleted.

Closed without merging and then reopened: `reopened` records the PR `open` again and starts an automatic review as
`opened` does (`hookPRReview`); a head prism already reviewed is not reviewed again by itself.

### Pull request changes that are not pushes

`hook_prdesc.go`. A `pull_request` `edited` or `converted_to_draft` never starts a full review: that still waits for
a push or `@<app> review`. What it does instead:

- **Title or description edited** (`hookPREdited` → `prDescEdited`). Nothing happens for prism's own change, a bot,
  a closed or merged PR, a PR with no finished review, or a person who neither wrote the PR nor can push (`canWrite`;
  GitHub failing to say answers 503, so the delivery is retried).
  Whitespace and ticked checkboxes are not a change (`descVersion` compares the text the latest review read,
  `Review.PR.Title/Body`, with the new one). Quick edits in a row are one (`debounce`, `editDebounce`), and each edit
  runs once (`handleOnce` with `hookVersion`, inside the debounced call). The re-check is `prdesc` work in the work
  table (`prDescStart`, retried by `retryPRDesc`): it picks the findings still in play whose text relies on the title
  or description (`descDependent`: "the PR description says", the stated intent, a linked issue, "Fixes #12") and asks
  the verifier again about each, with the old and the new text and the reviewed head checked out (`prompts/prdesc.md`,
  routed like the verifier, `verifierRoute`). Only an edit by someone who can push settles a finding
  (`prDescWork.Writer`): for the author without write access, or an edit polling found (GitHub doesn't say who), a
  "no longer applies" is only a suggestion on the finding (`verifier_reason`) for a writer to decide, and nothing
  else moves. The author who can't push spends the team's model money all the same, so their edit waits for 10
  minutes of quiet (`outsiderDescQuiet` times `editDebounce`) and is re-checked at most once an hour per pull request
  (`outsiderDescChecks`, in memory); a writer's edit never waits for that. A finding that no longer applies is marked `refuted`; when it was posted
  prism replies once in its thread ("This no longer applies now that the title or description was edited", with the
  reason). Then the review's counts, its summary body, the summary comment (`postSticky`, in place) and the commit
  status (`statusDone`) follow. Each verdict is saved as it is decided (`PRChange.Desc.Done`), so a retry continues
  where it stopped; the review keeps the new text only once all are done. Over the monthly budget or a usage limit
  (`threadHeld`) the work waits paused and the review page says so; nothing is said on the PR. A failed reply on
  GitHub is the work's failure, classified and retried by `recovery.go`.
- **Base branch edited** (`prBaseEdited`). The router's `notePRBase` records the new base in
  `pull_requests.base_ref`, so learning from the merge reads the branch the PR targets now. The latest review records
  `PRChange.BaseFrom/BaseTo`; its page says the review was against the old base and offers **Review again**. Changed
  back, the note goes.
- **Converted to a draft** (`hookPRConvertedToDraft`), in a repository that skips drafts: an automatic review that
  has not started (waiting for its turn, or paused at it for the budget or a limit) is stopped with "Stopped: the pull
  request was converted to a draft before its review started", and its `review` work row is done, so nothing resumes
  it. A review already running, and one a person asked for, go on. `ready_for_review` starts a review as before.
- **Labels, assignees, review requests, locking, milestones, auto-merge and the merge queue** are ignored with a
  reason in `hookTable`.
- **Without a webhook** the watcher's pass reads `title`, `body` and `baseRefName` with the threads it reads anyway
  (`fetchThreads`), and `pollPRChange` hands a difference from what the latest review read to the router as an
  `edited` event with an empty sender (GitHub doesn't say who), so a polled edit is handled exactly like a delivered
  one. It only sees PRs whose review was posted (the ones the watcher follows).

### Schedules

`scheduler.go`, `cron.go`. Every background job is registered in one place (`defaultJobs`) and shown on the
**Schedules** page (`GET /api/schedules`, sidebar, `G C`). A `Job` has an id, a title and description, a kind and its
default timing:

| id | kind | default | editable | |
|---|---|---|---|---|
| `advisory-scan` | schedule | daily at 03:00, the server's zone | off, hourly, daily, weekly, cron; any zone; no two runs closer than an hour | catches up at start when a run was missed |
| `advisory-merge` | event | on merge into main | on/off | |
| `graph-merge` | event | on merge into main | on/off | |
| `graph-check` | interval | every 15 minutes | 5-60 minutes | the safety check of the main branch's head |
| `watch` | interval | every 15 minutes | 5-60 minutes | the watcher's pass |
| `mentions` | interval | `PRISM_MENTION_POLL_MINUTES` or 5 | 2-60 minutes | mentions of the app without a webhook |
| `asks` | interval | every 15 minutes | 5-60 minutes | lesson questions on GitHub |
| `dream` | schedule | daily at its hour (`Settings.Dream`) | off, daily; any zone | its own rule (`dreamNext`) |
| `cleanup` | interval | every 10 minutes | locked | `sweepStore`, `pruneHandled`, `licensePass` |
| `learn-merged` | event | on merge into main | locked (per repository) | recorded only when it read something; links to what the PR taught |

- **The loop** (`scheduler.start`, from `startLoops`): it loads each job's settings and last runs from `schedules`,
  sets its first run, and wakes for the earliest one (at least every 30 seconds, so a laptop that slept catches up).
  A due job runs in a goroutine of its own; a job that is still running is never started again (`Run now` answers
  409). An interval counts from the start of one run to the next, as the old loops did, and a run that overran it is
  followed at once by the next. A schedule job's next run is the cron expression's next time after the run ends.
- **Before a run** (`call`): `GitHub` jobs are skipped while GitHub isn't connected, `Polls` jobs while the rate-limit
  guard pauses polling (`pollPaused`), `Budget` jobs over the monthly budget (`overBudget`). A skip is a run with
  outcome `skipped` and why; a panic is an `error`, not a crash. A job's own `skipped(...)` error says it had nothing
  it could do (advisories turned off). Licensing never skips a job: every job runs on every install.
- **At start**: interval jobs run `StartDelay` after it (a minute; cleanup after 10, as `time.Tick` did). A schedule
  job with `CatchUp` (the advisory scan) whose last run is older than its latest scheduled time, or that never ran,
  runs once `StartDelay` after start (`by: start (overdue)`). Dreaming keeps its rule: a night's run is due from its
  time until `dream_state.last_night` is the date of the latest scheduled time (in its zone), tried again 10 minutes
  after a run that paused, past midnight too. Only a scheduled run sets `last_night`; an admin's Run now doesn't.
- **Event jobs** run where their event happens: `sched.on(id)` is their switch, `sched.begin(id, why)` and
  `done(out, err)` record a run (`record` wraps both). `advisoryOnMergeReal` checks `advisory-merge`;
  `graphOnMergeReal` records `graph-merge`; `learnMergedRun` records `learn-merged`.
- **Settings**: `PUT /api/schedules/{id}` validates against the job (`validate`: bounds, presets, `MinGap`, the zone)
  and writes the `schedules` row (`set`); `reset` sets it back to NULL, the defaults. Dreaming and the code graph's
  switch keep theirs in `Settings` (`load`/`save` on the job), so Integrations, Repositories and Schedules agree;
  their old routes call `sched.changed(id)` to move the next run. `mentionPollEvery()` and `watchInterval()` read the
  job's interval once the scheduler has loaded, else their defaults (tests).
- **History**: the last 20 runs per job (`jobRunsKept`), in `schedules.runs`. A run is written when it starts too, so
  one prism stopped in the middle of shows as an error after a restart.
- **Cron** (`cron.go`): `parseCron` reads minute, hour, day of month, month, day of week with `*`, `?`, lists,
  ranges, steps (`*/n`, `a-b/n`, `a/n`), the names JAN-DEC and SUN-SAT, 7 as Sunday, and `@hourly`, `@daily`,
  `@weekly`, `@monthly`, `@yearly`. As in Vixie cron, two restricted day fields match either; a day field starting
  with `*` makes it both. `next` walks the calendar in UTC (no DST in the walk) and turns each matching wall-clock
  minute into an instant in the zone (`wallTime`): a time skipped when clocks go forward runs at the first instant
  after the gap, once; a time that happens twice runs at its first occurrence only. `time/tzdata` is built in, so
  IANA zones work in slim containers. `describeCron` says it in words; `cronPreset` tells the editor's presets apart.

Tests drive the scheduler with a fake clock (`newScheduler`, `s.now`, `tick`, `s.wg.Wait()`); they never start the
global loop.

### Failures and recovery

`recovery.go`, and only there. Every other file calls in: `classifyErr` is the one place that decides what kind of
failure an error is, `backoff` is the one backoff (the agent loop's request retries, GitHub's and OSV's pauses,
Slack's reconnects, the runner), `retryBlip` is the one retry in place (a quick transient failure tried twice more,
after 2 and 4 seconds: the Claude Code run, reading prism's markers before a post, editing the "nothing new" note;
a timeout, a limit or anything longer is the work's to retry), `failText` is the one table of plain-English messages
and fixes.

| Class | What | What prism does |
|---|---|---|
| **Limit** | The model's usage or rate limit (with or without a reset time), GitHub's primary or secondary rate limit, OSV.dev slowing prism down, prism's own monthly budget | Pauses that scope (`model:<provider>`, `github`, `osv`) until it lifts: the reset the service gave, else 5, 10, 20, 40 minutes, then hourly (GitHub 1 minute doubling to 30, OSV 30 seconds to 10 minutes); one step per pause, so runs that fail in parallel while it is in force don't stretch it. The work is **paused**, not failed, and continues by itself. The budget has no end: its work waits until an admin raises it (it continues at once) or the month turns |
| **Transient** | The network, a timeout, a 5xx, an overloaded model, a provider that isn't answering (Ollama not running), the database connection dropping, a git clone or fetch failing, a full disk, prism stopping mid-work | **Retrying** from the last checkpoint, never redoing finished work: 30 seconds doubling up to an hour, with jitter. After 24 hours of failures it **needs attention** too, and is still retried hourly |
| **Permanent** | Rejected credentials, the GitHub App uninstalled or missing a permission, a repository or pull request gone or renamed, a pull request closed or merged before posting, an invalid setting, a model that keeps giving unusable output after its retries | Stops: **needs attention**, with the reason, the fix, and Retry and Dismiss on the Problems page |

A review that had nothing to review, was too large, or was stopped (by a person or a newer push) simply ended:
not a problem.

- **Work records** (the `work` table): one row per unit of background work, `id` `kind:target`: `review:<id>` (a
  review: queued, running, then done or failed; its checkpoint is the review's own `shards.json` and `verdicts.json`
  in `review_files`), `post:<id>` (the outbox), `press:<id>` (a person's post under way), `webhook:<delivery id>`, `job:<job> [<what it worked on>]` (every
  scheduled, interval and event job of the Schedules page: dreaming, the advisory scans, the code graph, learning
  from merges), `asks:<owner/name#n>`, `asks:update <id>` and `asks:reword <id>` (lesson questions, a corrected lesson, and a
  question whose lesson changed, that prism couldn't put on GitHub), `thread:<review> <fingerprint> <kind>` (a reply, fix check or lesson in a thread under prism's
  comment: the watcher queues it, and while it failed lately or waits on a pause or the budget the watch passes leave
  it to the runner, `threadDue`; one that keeps failing needs attention instead of being dropped). Each row has `status` (queued, running, paused, retrying, needs_attention, done), `attempts`,
  `crashes`, `next_at`, `failing_since`, the last failure's `class`, `reason` and `detail`. `workFailed` applies the
  policy (`failure.next`); `workDone` ends it (a job that runs every few minutes writes nothing when all is well).
- **The runner** (`recoveryTick`, every 15 seconds and when poked: a pause lifted, the budget changed, a person pressed
  Retry): what is due, reviews first, then people's cut-off posts and the outbox, then webhook deliveries, then jobs, oldest first, through each
  kind's retry in `workers`: `retryReview` (resumes the review in a new one that runs only what it didn't finish:
  `resumeReview`; its attempts carry on), `retryPost`, `retryWebhook`, `retryJob` (a job's Run now, or an event job
  again for its repository: `eventRetries`, in the background, so a long one such as learning from a merge doesn't
  hold up the posts and deliveries that come due behind it), `retryDecisions` (below), `retryAsks` (`postAsks`, `postUpdate`, `postReword`: they
  find an earlier attempt by its marker), `retryThread` (queues the conversation job again; it reads the thread as
  GitHub has it now). A retry that didn't run (polling paused, the
  budget, GitHub off, an index already running, a dreaming step stopped by a pause) waits again (`retrying`, 10
  minutes on): no row stays `running` with nobody to end it. The code graph's safety check skips a repository whose build failed
  until the policy makes it due (`failedLately`), and so do the merged-PR poll (a merge whose read failed) and the
  `asks` pass (a pull request whose questions GitHub refused): one retry path, the policy's.
- **Usage limits**: `runModelReal` records a usage limit as a pause of its provider (`noteModelRun`) and doesn't ask
  a paused provider again before the reset. A success lifts the pause only when its run started after the limit hit
  (a run already in flight may get through), and an admin's **Resume now** on paused work lifts it at once. A review that hits it mid-run (the review pass or the verifiers) stops at
  its checkpoint, **paused**; its sticky comment and the Action's status say "Paused: the model's usage limit is
  reached; prism continues automatically at 15:40 UTC", without amounts, and the comment is edited when the resume
  finishes. A review waiting for its turn waits in the queue ("Waiting: …; continues at 3:40 PM") while the pause has
  a known end, instead of "Not started" (`pausedAtTurn`); over the budget it pauses. High Claude usage (5-hour 80%,
  7-day 90%) with no known reset is a warning, not a limit: an automatic review pauses alone and looks again in 10
  minutes, and the provider isn't paused, so people's reviews and chats still run (a reading whose reset has passed
  is ignored). Go-only work (the code graph,
  links, on-merge Go parts) never pauses.
- **Dreaming** (`dream_passes.go`): a model pass meets a pause at its model call (`dreamCtx.Model`: the model paused,
  usage high, the budget spent) and stops there, unmarked; the passes after it in that run that use a model wait too,
  and Go-only passes go on. The night's run continues when the pause ends (`dreamNext` at `pausedRetryAt`) and skips
  what already ran (a pass's digest, or the night for a pass without one). A merge's model parts that met a pause are
  paused work, `job:dream <repo>#merge`, run by the runner when it ends; any other failure of a step is
  `job:dream <repo>#<switch>` (`:merge` for its on-merge part), retried by the policy and shown on the Problems page.
  A retry runs only while dreaming and that switch (its "Also run on every merge" for `:merge`) are still on: an admin
  who turns one off ends the work instead (`retryDream`).
  The checkpoints of a paused review are in the database (`review_files`), so it resumes with its scratch folder
  gone.
- **Decisions after the fact**: what was decided once something already happened (a review posted, a bypass, a
  withdraw from the chat, a same-change comment) is written with `recordDecisions`. If the database refuses it (a
  dropped connection), the batch becomes a `decisions:<repo> <id>` work row holding it, written by the runner
  (`retryDecisions`); while the database refuses even that row, the batch waits in memory and is offered again. The
  labels Insights and learning read aren't lost to a short outage, and nothing is posted twice.
- **The outbox**: `autoPost` records the intent (`postBegin`: head, fingerprints) before it calls GitHub, every posted
  review, and the "nothing new" note, carries `<!-- prism:review:<id> -->` as its last line (`reviewMarker`, in
  `submitReview` and `postNothingNew`; only there does `prismMarkers` read it, and text a person writes can't carry it:
  `markerRe`), and every try reads prism's markers on the pull request first (`postedOnPR`): a review already there is
  recorded as posted (`postLanded`: its findings on the PR are labelled posted, so the watcher follows them; a "nothing
  new" note settles it as one, so the next push edits it), findings already commented are left out. The summary is read
  under the posting guard (`submitReview` with an empty body), so a finding bypassed while the markers were read isn't
  in it; and while a post waits for its retry (`postInDoubt`: GitHub may have it already) a Bypass is refused. A person's Post
  reads the markers too, so pressing it again after an answer was lost records the review GitHub took instead of
  posting it twice, as that person's post (their event; the line comments the PR carries, with the text pressed where
  that press had it, so ticks changed since don't count; the rest skipped). "Post comment" after a review was posted has no marker of its own: a comment it finds on the PR that no
  other review of the PR posted was its own earlier press, and is recorded as posted (`lostOwnPosts`). A 5xx, timeout or rate limit is retried by the outbox, not handed to a
  person, and so is the "nothing new" note (with the diagrams); a 401, 404 or closed pull request goes to a person as
  before, and a person's Post of it ends the item in Problems. GitHub never gets the same review twice.
  The review is stored as posted before its work row ends (`submitReview`), so a stop at any moment in between is
  reconciled at start. A person's Post review or Post comment is a `press:<id>` row while it is under way
  (`pressBegin`): after a stop, `retryPress` records what landed as their post, and never posts the rest for them. A
  retried post that landed is recorded first, whatever has changed since: a newer review, posting held (`recordLanded`).
  Pressed again while an earlier post is in doubt (`pressInDoubt`), nothing is posted until the pull request can be read. The
  summary comment is due (`stickyDue`) from the moment `autoPost` begins. "Post diagrams" and an answer to a mention
  are found by their markers (`prismMarkers`) before they are posted again, and a thread reply is kept in its work row
  before it is posted (`threadAnswer`), so the retry finds it in the thread instead of answering twice.
- **Webhooks**: `githubHook` stores each signed delivery (`deliveryArrived`: a `webhook:<delivery id>` row, `ON
  CONFLICT DO NOTHING`, so GitHub's redelivery is ignored, after a restart too), processes it (`processDelivery`) and
  answers; the stored body is cleared when it is done. A delivery a crash cut off is processed again at start.
- **Start-up** (`recoverAtStart`, before the loops): every pause, the model's, GitHub's and OSV's, comes back from
  `config.pauses` (`savePauses` writes it whenever a pause is set, moved or lifted), and GitHub's low rate-limit
  reading from `config.github_rate` (`noteRateState`, written when it turns low or recovers), so a restart during a
  GitHub limit doesn't hit GitHub again before the reset; reviews that were
  running resume from their checkpoint, oldest first (`recoverReviews`, `resumeInterrupted`), within "Reviews at
  once" (the list is read whole or tried again, never partly; a review that can't be read is `review` work the
  runner retries, shown in Problems, and `retryReview` marks it interrupted and resumes it once it reads); a finished review whose post was under way is left to the outbox; other work that was `running` is due at
  once (`crash`), and work that only waited (`queued`: a conversation job, or a retry in the background still
  waiting for its slot: a description re-check for a conversation slot, an event job until its run begins,
  `workRunning`) is due at once without counting a crash. Work that was running at two stops in a row (`crashes` 2, or a resumed review cut off again) is a
  crash loop: it needs attention instead of a third start.
- **Problems** (`#/problems`, admins; linked from Schedules and the sidebar's banner): pauses in force, then every
  item that needs attention, retries or waits, with its next attempt, attempt count and last error, and Retry (or
  Resume now) and Dismiss (`GET /api/problems`, `POST /api/problems/{id}/retry`, `/dismiss`). Each pause has its own
  Resume now (`POST /api/problems/pauses/{scope}/clear`): a chat, the explainer or dreaming may have set it with no
  work row to retry, and the work waiting on it is due at once. The sidebar banner
  (`problems` in `GET /api/me`) shows "Paused: Claude usage limit reached; continues at 3:40 PM" or "2 jobs need
  attention". A review shows its own state (Paused, Retrying at a time, Needs attention: the reason) with what it kept.

### Webhook or polling

`poll.go`. A repository's webhook is **live** while a correctly signed delivery named it in the last 24 hours
(`webhookLive`). `githubHook` calls `noteDelivery` right after `validSignature` passes, for every event, `ping`
included and before the delivery dedupe: it records the listed repository the payload names in `webhook_seen`
(`repo` lower case, `last_at`). Deliveries come from the GitHub App's own webhook, which covers every repository
the app is installed on. `noteWebhook` writes a row at most once a minute (`webhookWrites`, in
memory), so a busy repository doesn't write on every delivery. Unlisted repositories are never recorded.

- **The watcher's pass** (the `watch` job → `watchPass`, a minute after start and then every 15 minutes, 5 to 60 on
  the Schedules page; the pass spreads over `watchInterval()`): `watchWork`
  groups by repository the PR states to ask (`prPollTargets`), merged PRs to read (`learn_merged`) and the posted
  reviews to follow (`watchTargets`, `watch` on). `pollRepo` runs a repository's three checks when `pollDue(repo,
  live, now)` says so: always without a live webhook; with one, when this process hasn't polled it yet (the startup
  sweep) or polled it 6 hours ago or more (`sweepEvery`). GitHub doesn't redeliver failed deliveries by itself, and
  the sweep doesn't read new comments or heads, so before the pass the `watch` job runs `recoverDeliveriesDue`
  (recovery.go): once after start and then every `sweepEvery`, while some webhook is live, it pages
  `GET /app/hook/deliveries` (newest first) back to the last read (`config.hook_recovered_at`, an hour of overlap, at
  most the 3 days GitHub can redeliver) and, for each GUID with no successful attempt and no `webhook:<guid>` work
  row, posts `/app/hook/deliveries/{id}/attempts` for its newest attempt. The redelivery keeps its GUID, so
  `deliveryArrived` still takes it once.
- **Mentions without a webhook** (the `mentions` job → `mentionPass`, every `mentionPollEvery()`: the job's interval,
  by default `PRISM_MENTION_POLL_MINUTES` or 5 minutes, at least 2): for each repository with `on_demand` and no live webhook,
  `pollMentions` first asks `GET repos/{o}/{n}/pulls?state=open&sort=updated&direction=desc&per_page=1` as a
  conditional request (`GH.getCond`, with the last ETag: a 304 costs no rate limit). Only when an open PR changed
  since the cursor does it send **one** GraphQL query (`mentionPollQuery`: the 30 open PRs updated last, the last 20
  comments of each conversation, the bodies of its last 20 reviews and the last 10 comments of each of the last 20
  review threads, about 8 points, with each list's `totalCount`). A PR with more than that (prism posts a thread per
  finding) is read in full from the REST lists (`polledRest`: its `issues/{n}/comments?since=`,
  `pulls/{n}/comments?since=` or `pulls/{n}/reviews`, whichever was cut short), so no comment is skipped by a count.
  A review body that calls prism goes to `feedPolledReview`, built as the
  `pull_request_review` "submitted" payload and routed the same way.
  PRs not updated since the cursor are skipped; each comment created after it goes to `feedPolledComment`, which
  builds the webhook's own payload (`ghHook`) and sends it through the event router (`routeEvent(event, h, true)`,
  below): for the conversation the review command first, then `mentionHook`; for a review thread only `mentionHook`
  (a polled event: the watcher's pass follows the thread, so `watchHook` isn't started). So call-word parsing, write access, bots,
  prism's own comments (marker and posted ids), closed PRs and dedupe all hold. The cursor (`mention_poll.cursor_at`)
  starts at the first poll, so comments from before are never answered; after a read it moves to the read's time
  minus 2 minutes (GitHub's lists lag a little; the overlap is deduped), never back, and the poll never looks more
  than 48 hours back. While the webhook is live the cursor follows its last delivery, so if the webhook stops, the
  poll picks up from there. A read that saw activity in its last 2 minutes reads again on the next tick
  (`mentionRecheck`). Comments the poll handed on are remembered for the process (`polledSeen`), so a refused one
  doesn't cost a permission check on every read. One whose decision answered 5xx (write access unknown: nothing
  recorded) is forgotten there and the cursor stays just before it, with a recheck, so the next tick hands it on again.
- **Spreading and the rate limit**: both loops pause `interval / n` (±10% jitter, `staggerGaps`) after each
  repository they poll, instead of sending everything at once. `GH.roundTrip` hands every answer's
  `X-RateLimit-*` headers to `noteRate` (`recovery.go`, per resource: `core`, `graphql`), and the mentions query also
  asks for `rateLimit { limit remaining resetAt cost }`. `pollPaused` stops every poll while a resource has less
  than 20% of its limit left (until its reset), after `Retry-After`, and after a secondary-limit 403 or a 429
  (backoff from a minute, doubling to 30 minutes). It logs a pause once. Webhook work and people's actions aren't
  gated.

- **Edits and deletions without a webhook** (`hook_repo_poll.go`, in the watcher's pass: `pollRepo` calls
  `pollChangesOf` for every listed repository, so every 15 minutes without a live webhook and in the 6-hourly sweep
  with one). Edits: `GET repos/{o}/{n}/issues/comments` and `…/pulls/comments` with `since=` the repository's cursor
  (`change_poll`, started at the first look so older edits are never handled; never more than 48 hours back; moved
  to the read's time minus 2 minutes only after a read that worked) list every comment updated since. One whose
  `updated_at` is later than its `created_at`, on a pull request, and not handled already (`handledOnce` with the
  edit's `updated_at`, the key the webhook's edit uses) goes through the router as `edited`, with the comment's
  author as sender; for one of prism's own comments GitHub's GraphQL says who edited it (`editor`), so prism's own
  edits stay its own (`isOwnEdit`) and a person's edit of prism's comment is theirs. Deletions: for each pull request
  prism follows (`watchTargets`: a review posted in the last 30 days, not closed) its comments are listed in full,
  conditionally (unchanged pages cost nothing), and compared with what the poll listed last time (`poll_comments`;
  the first list is only remembered). A comment no longer listed goes through the router as `deleted`, with its
  stored author and `in_reply_to_id` and no sender: GitHub doesn't say who deleted it, and an empty sender is a person,
  never prism. Rows of pull requests no longer followed are dropped. A handler answering 500 keeps the cursor (an
  edit) or the row (a deletion), so the next look hands it on again. A failure is `poll` work (`recovery.go`):
  GitHub's rate limit pauses every poll, other failures are retried by the policy.

The clock, sleep and jitter are variables (`pollClock`, `pollSleep`, `pollJitter`) so tests run passes without
waiting. `GET /api/repos` serves `webhook_last_at`, `webhook_live` and `mention_poll_minutes` (`reposOut`), and
Settings → Repositories shows a line per repository from them. prism never needs admin rights: the app's webhook
is the only one, set through the app itself (below).

### The event router

`hookevents.go`. Every GitHub event goes through one router, `routeEvent` (`handleGitHubEvent` for a webhook
delivery, `routeEvent(…, polled=true)` for what polling found), and from there through one table, `hookTable`:
event → action → a handler, or "ignored" with the reason (returned to GitHub's Recent Deliveries and logged). Every
action GitHub sends for `ping`, `push`, `pull_request`, `issue_comment`, `pull_request_review`,
`pull_request_review_comment`, `pull_request_review_thread`, `repository`, `installation` and
`installation_repositories` has a row (`TestHookTableCoversEveryAction`); an action GitHub adds later is ignored
with a reason until it gets one. Deliveries run from the event inbox: `githubHook` stores each in the `work` table
first (`deliveryArrived`), and `processDelivery` (also run by `retryWebhook` at start and on a retry) calls the router.

Before the table the router records pull request state (`hookPRState`, `notePRBase`) as it always did, and refuses
repositories that aren't listed, except for `repository` events (`anyRepo`: after a rename the payload names the new
name). Edits and deletions are split by who and what: a change prism made itself (`isOwnEdit`: the sender is prism,
or prism's login can't be read) does nothing; a person's change to prism's own comment or review (`isOwnComment`)
goes to `hook_prism_own.go`; a person's change to their own comment goes to `hook_mentions_edit.go` and, in a review
thread, `hook_threads_edit.go`; review-comment changes still reach the watcher afterwards. Pull request edits and
drafts go to `hook_prdesc.go`, repository events to `hook_repo.go`. A listed repository GitHub archived or deleted
(`repoStopped`) gets nothing but its `repository` events: the router answers "… is archived on GitHub: ignored".

**Repository events** (`hook_repo.go`; the App subscribes to `repository`). Each compares what GitHub says with what
prism keeps, so a redelivery or the second webhook finds it done, and records the change in the audit log (actor
`GitHub`, action `repository.<action>`, with who did it on GitHub):

- `archived`: `RepoCfg.GitHubState = "archived"`. Automatic reviews, the watcher's pass, the mention poll, the code
  graph's check, the advisory scan and dreaming skip it (dreaming also skips a repository an admin removed:
  `dreamTargets`, `runDreamPasses`); its data stays; Settings → Repositories and its page say so.
  `unarchived` turns it back on.
- `deleted`: `GitHubState = "deleted"`, everything stops, the data stays, and a `repo` work row needs attention
  (reason `repo_deleted`) with **Remove** (it leaves Settings → Repositories; Delete repository… there deletes its
  data) and **Keep** (it was restored on GitHub: prism works for it again): `POST /api/problems/{id}/remove|keep`.
  Without the event (the App doesn't subscribe to it, or it never arrived), the watcher's pass finds a listed
  repository GitHub answers 404 for (`repoGoneCheck`, from the cached default-branch lookup): a `repo` row needs
  attention (reason `gone`), the pass skips the repository, Retry asks GitHub again, and the row is done once GitHub
  answers.
- `renamed` / `transferred`: the old name is `changes.repository.name.from` (same owner) or
  `changes.owner.from.user|organization.login` (same name). `moveRepo` moves its settings (name, Action trigger
  token) and every row prism keeps about it in one transaction (`updateSettingsWith`): the `repoTables` (rules,
  versions, decisions, pull requests, held lessons, lesson questions, code graph, advisories, polling cursors),
  reviews (`repo`, `repo_name`, and `pr.owner`/`pr.repo` in the doc and card), the learnings chat, links
  (`repo_edges`), cross-repo rules and follow-ups, handled comments and pending work (work targets naming it); reviews
  in memory follow. The dreaming links pass only proposes repointing one link at a time (`applyRepoint`), so the move
  is its own. When the new name is listed already, the old listing stops (`GitHubState = "moved"`) and a `repo` row
  needs attention (`repo_taken`): remove one of the two, then Retry.
- `privatized` / `publicized`: `RepoCfg.Visibility`, and what prism remembers of the repository (`repoMetas`), so
  `relatedForAudience` keeps a repository made private out of public pull requests at once, listed or only linked.

The shared helpers: `handleOnce(kind, repo, object, version)` records each handled change in `hook_handled` and
answers true only the first time (`hookVersion`: the comment's `updated_at` for an edit, `"deleted"`, or a hash of the
change when the payload has no `updated_at`), so a redelivery, the second webhook (repository and organization) or
the poll never acts twice; `debounce(key, editDebounce, fn)` makes quick edits in a row one piece of work (in memory).
An edit whose handling answers 5xx (GitHub couldn't say whether the person can write: `canWrite`, never `writes`,
decides these) takes its record back (`unonce`, `forgetHandled`), so a redelivery handles it; one that settled after a
debounce was answered 202 long before, so it is kept as `hook` work (`keepForRetry`) that `recovery.go` retries through
the router at once (`retryHook` → `routeEventAs(…, now)`).
`editOwnComment` PATCHes one of prism's comments, and a failure becomes `edit` work that `recovery.go` retries with the
newest text (a deleted comment answers `errCommentGone`, not retried).

### Edits and deletions in prism's threads

`hook_threads_edit.go`, with the conversation worker (`reply.go`). What a person changes in one of prism's review
threads after prism answered:

- **An edited reply** is new input. The watcher decides it, so polling behaves the same as a webhook: `Talk` keeps the
  reply prism last dealt with as its id and its last edit (`HandledID`, `HandledEdit`, from GraphQL's
  `lastEditedAt`), and `threadJobsFor` sends a reply edited since to the worker again once it has been quiet for
  `editDebounce` (the handler's debounced pass comes back for it). prism checks again and edits the answer it gave
  that reply (`editOwnComment`, with "Updated after the reply was edited."); a reply it hadn't answered gets one new
  reply. An edited answer isn't a new one: the three-reply limit counts answers. Edits have a three of their own
  (`Talk.EditAnswers`, counted once the model ran), so editing a reply in a loop (anyone can reply in a public
  repository's threads) doesn't run the model without end.
- **A lesson from an edited reply** (`Talk.LessonFrom` names the replies it was read from) is read again, when the
  editor can push: the handler sets `Talk.Relearn` and the worker runs a `relearn` job (the model, `relearn` task).
  Not saved yet or held for the merge: the held lesson is replaced (`held_learning` row dropped, the new one held),
  and the question about it in prism's reply changes with it.
  Already a rule, a proposal or asked about on the pull request: `lessonChanged` posts a proposal in the learnings
  chat (reword or remove the rule, or keep the new wording instead of the earlier proposal), once per change. A rule
  never changes until an admin decides.
- **A deleted reply**: a lesson that came only from it is dropped (held) or proposed for removal (a rule); with other
  replies left it is read again. prism's answer to it (its `prism:reply` comment right after it) is edited down to
  "The reply this answered was deleted." A deletion polling found has no sender: it counts as a person's.
- **A thread a person unresolves after prism resolved it** (`pull_request_review_thread` "unresolved"): the finding is
  open again (`conceded` goes back to `posted`, with a `posted` decision from source `unresolved`, so the priors stop
  counting the concession), `AgreedWriter` is cleared, a lesson from that resolution is taken back (held: dropped, so
  a later decision can teach it again; a rule: a proposal to remove it), and the newest review's commit status is set
  again (`statusDone`: the gate counts the finding as open). `Talk.NoResolveAt` keeps the head: prism doesn't resolve
  the thread on its own again until the code changes. A thread people resolved and unresolved keeps the watcher's
  behaviour, except that a lesson from their resolution is taken back the same way.

Each change is acted on once: `hook_handled` kind `thread_reply`, keyed by the comment's `updated_at` (an edit) or
`deleted`; the rest is state on the reviews' conversations, so a redelivery, the second webhook or the poll changes
nothing more. prism's own edits never reach these handlers (`isOwnEdit`), bots' changes are ignored, and someone
without write access can make prism answer again but never changes a lesson. When GitHub can't be read while a
deleted reply is handled, the handler answers 503 and `recovery.go` processes the stored delivery again; a failed
edit of prism's answer is `edit` work it retries.

#### People editing prism's comments

`hook_prism_own.go`: a person's edit or deletion of something prism posted, and prism's review dismissed. Each is
handled once (`handledOnce` first, `e.once()` only when done, so a delivery that stopped half way does the rest), and
only a person with write access (`teamWriter`: not a bot, not an unnamed sender) teaches prism or changes the commit
status; anyone else's change is recorded and nothing more. A deletion found by polling has no sender: "someone",
never prism.

- **An inline finding comment deleted**: every copy of the finding in the PR's reviews gets `removed` (who, when).
  It is never posted there again: `submitReview` and `postMore` drop it (`goneFromPR`), and a later review's gate
  skips it from its history (`previousRuns` gives it status `removed`). By a writer it is a `dismissed` decision with
  no rule text (`source: "removed"`), so the category's priors and the similar-dismissal gate learn from it, and the
  commit status is set again without it (`prismSetAside` in `gateCounts`). By anyone else, or found by polling, it
  settles nothing: a later review that finds the problem again counts it as still open (`raisedEarlier`), also when
  the comment is gone and the poll hasn't recorded the deletion yet, until it is fixed or an admin bypasses it. Found
  at another spot (`sameSpot`), it is verified first and counts only when it holds. A webhook that names the person
  after the poll recorded the deletion replaces "someone" (`namesRemover`), and a review under way when the comment is
  deleted marks its own copy (`keepRemoved`).
- **A comment edited** (a finding, a reply, an answer): `markPersonEdited` records it in `hook_handled` (kind
  `prism_edited`, with the finding's fingerprint) and a finding keeps their text in `person_edited`. `editOwnComment`
  answers `errPersonEdited` for it and the review chat refuses to edit it, so prism never writes over a person's text:
  when the question or reply that answer was for is edited, prism posts a new answer instead.
  If they took the marker out, `threadFP` still finds the finding's thread from that record, so the watcher and
  answers keep working.
- **The summary comment deleted**: `summary_gone` (with the head then) on the PR's reviews. `postSticky` asks
  `stickyHeld` first: the same head posts nothing; a review of a new head posts a new comment and clears the record.
  The review page offers **Post summary** (`POST /api/reviews/{id}/summary`; the summary carries the diagrams), on the
  pull request's newest review only: an older review's summary would put an older head's findings on the PR.
  The Explainer tab offers **Post diagrams** (`POST /api/reviews/{id}/diagrams`): the diagrams again, in the summary
  when the repository has one and the review wasn't started by hand in the app, otherwise as a comment of their own that a second press edits.
  **Edited**: `summary_edited`; the next update replaces it (it is prism's summary, found by its id even without the
  marker: `editedSummaryIDs`) with the line "A person edited this summary; prism's next update replaced it."
- **prism's review dismissed**: the findings it carried (the markers of its inline comments, read from GitHub, and
  those its body lists) get `review_dismissed` in the reviews of that commit: not resolved or addressed, not
  re-posted on that head, and, by a writer, a `dismissed` decision (`source: "review_dismissed"`) and no longer
  blocking; a review of a new head works as always. When GitHub can't be read the handler answers 503 and the
  delivery is retried by `recovery.go` (`deliveryDone` treats a handler's 5xx as a server error unless its words
  say otherwise); a permanent failure is said and not retried.
- **prism's review body edited**: kept in `review_edits`, and the "nothing new" note is posted anew rather than
  edited over it (`postNothingNew`).

### GitHub App

`ghapp.go`, `ghapp_auth.go`. prism's only way to GitHub: Settings → GitHub (and the setup's GitHub step) creates the
team's own app, from a manifest (docs.github.com, "Registering a GitHub App from a manifest"):

1. **Create.** `POST /api/github-app/manifest` gives the form: the browser posts `manifest` to
   `https://github.com/settings/apps/new?state=…` or `https://github.com/organizations/{org}/settings/apps/new?state=…`.
   The manifest (`appManifest`): the name (default `prism-<org>`, editable; app names are unique on GitHub, which
   says so on its own page on a clash), `url` (the public URL, or prism's site when it isn't public),
   `hook_attributes {url: <base>/hooks/github, active: <public>}`, `redirect_url <base>/setup/github-app/callback`,
   `setup_url <base>/setup/github-app/installed`, `public: false`, `default_permissions` metadata read, contents read
   (write only with "let prism push"), pull_requests and issues write, statuses write only with the "prism status" tick
   (optional: `appHasStatuses` reads it from what GitHub reports for the app, so one added on GitHub later counts
   after Check again; without it prism sets no commit status and the gate switch is unavailable), and `default_events`
   pull_request,
   pull_request_review, pull_request_review_comment, pull_request_review_thread, issue_comment, push, repository. Never
   administration, workflows, members or organization permissions.
2. **Back from GitHub.** GitHub redirects the browser to `/setup/github-app/callback?code&state` (a browser redirect,
   so it works on localhost). That page only forwards to `/#/settings?sec=github&ghapp_code&ghapp_state`, keeping the
   code out of server logs; the UI posts both to `POST /api/github-app/convert`, which takes the state once
   (`takeAppState`: unknown, used, older than 30 minutes or from another session is refused; the session is the hash
   of the token link or of the Google session cookie, `sessionBinding`), then exchanges the code with `POST
   /app-manifests/{code}/conversions` (no auth). The id, slug, client id, client secret, webhook secret and private
   key are kept in `Settings.GitHubApp`; the API never returns the key or the secrets and the log names only the
   slug. The app's bot user id is read from `GET /users/<slug>[bot]` (commit emails, own-comment checks).
3. **Install.** `https://github.com/apps/<slug>/installations/new`; GitHub sends the browser to
   `/setup/github-app/installed`, and prism lists `GET /app/installations` with the JWT (it doesn't trust the URL's
   installation id). The `installation` and `installation_repositories` webhook events refresh the list too.
4. **Done.** prism uses the app as soon as it is installed somewhere. Until then GitHub is not connected
   (`githubConnected`): anything that needs GitHub answers 412 *GitHub not connected: create and install prism's
   GitHub App*, and the background passes skip with one log line (`githubOff`). No environment variable, saved
   token or gh login is ever consulted.

**Credentials** (`ghapp_auth.go`). The app JWT is RS256 over `{iat: now-60s, exp: now+9m, iss: <client id>}` with
the app's key (crypto/rsa, stdlib). Installation tokens come from `POST /app/installations/{id}/access_tokens`,
cached per installation and replaced 5 minutes before they expire. `GH.roundTrip` asks `GH.tokenFor`: the installation of the repository's owner (`ghPathOwner`: `repos/{owner}/…`, a GraphQL
query's `$owner`, the markdown context), found in the saved list, else with `GET /repos/{o}/{r}/installation`
(cached 10 minutes), refreshing the list at most once a minute. A request that names no owner uses the only
installation; a GraphQL mutation by node id tries each. git gets one `http.https://github.com/<account>.extraheader`
per installation (git matches the URL path by prefix on a slash boundary, case-sensitively: the account is given as
GitHub spells it, in lower case and as listed repositories spell it), still only through `GIT_CONFIG_*`
(`gitAuthEnvNow`). Nothing ever falls back to a personal token, the gh CLI or the environment.

**Identity.** prism is `<slug>[bot]` (`appIdentity`), its own bot by construction, so the author alone marks a
comment as prism's. GitHub's REST API and webhooks name the bot `<slug>[bot]` and GraphQL
names it `<slug>`: `sameLogin` takes both (never the bare slug when it equals the app owner's login, the one account
name GitHub lets an app share). The call word is `@<slug>` (`callWord`; `@<slug>[bot]` too): `@<slug> review`
starts a review and any other mention is a question. `defuseTrigger` breaks the call word in everything prism posts.

**Webhooks.** `/hooks/github` accepts deliveries signed with the app's webhook secret; there are no repository or
organization webhooks to add. When prism's public URL becomes public later, `POST /api/github-app/webhook` sets the app's webhook URL and a new secret (`PATCH /app/hook/config`);
GitHub's API can't set `active`, so Settings sends the admin to the app's page to tick it. `GET /app/hook/deliveries`
shows the last delivery, and the Overview shows whether the app's webhook is on. Without a public URL GitHub can't
reach prism: it polls instead (above), and Settings names the two ways to a public URL: an HTTPS reverse proxy, or a
tunnel (Cloudflare Tunnel, ngrok; links only, prism runs neither). Settings shows the app's permissions from `GET /app` and warns about any wider than prism's
(`appPermNotes`). It also compares the app's events from `GET /app` with `appEvents` (`appMissingEvents`): an app
created before prism asked for an event (`repository`) keeps its old list, and Settings → GitHub App says "In the
App's settings, under Permissions & events, tick Repository".

### Slack: create the app

`slack.go`, `slack_setup.go`. Each team brings its own Slack app: nothing passes through anyone
else's servers. Settings → Integrations → Slack walks an admin through it, each step checked live:

1. **Create the app.** The button opens `https://api.slack.com/apps?new_app=1&manifest_json=<URL-encoded JSON>`
   (docs.slack.dev, "Configuring apps with app manifests"), Slack's "create from manifest" page with prism's manifest
   filled in (`slackManifest`, `slackCreateURL`; the link stays under 4000 characters). The admin picks a workspace
   and clicks Create. *Copy manifest* is the fallback (Create New App → From a manifest → JSON). The manifest: name,
   description and colour, a bot user `prism`, the `/prism` slash command, the bot event `app_mention`, and the bot
   scopes `app_mentions:read` (mentions), `chat:write` (answers, notifications), `reactions:write` (the 👀),
   `commands` (`/prism`), `channels:read` and `groups:read` (list the channels prism was invited to, for the
   notification picker; names only). In Socket Mode `socket_mode_enabled` is true and there are no request URLs; in
   HTTP mode events and the command go to `<public URL>/hooks/slack`.
2. **Install and paste the bot token** (`xoxb-`): checked with `auth.test`, which names the workspace and the bot.
3. **Socket Mode: the app-level token** (`xapp-`, scope `connections:write`): checked with `apps.connections.open`,
   then prism connects and the step turns ✓ when Slack says hello. **HTTP: the signing secret**: saved as entered, and prism shows the request URL;
   every correctly signed request from Slack after that (`serveSlackSigned`) shows as *last request from Slack*.
4. **Invite @prism to a channel and pick where notifications go** (`users.conversations`: the public and private
   channels prism is in). It is the channel new high or critical security advisories go to
   (`Settings.AdvisorySlackChannel`).
5. **Send a test message** (`chat.postMessage`).

A review asked for in Slack (`handleSlackMention`, from a mention or `/prism review`) needs the repository's
`on_demand` and `slack` switches (`RepoCfg.Slack`, off by default): anyone in the workspace can ask, and the result,
summary and top findings included, goes to their channel. The answer for a repository without them is the same
whether prism lists it or not. prism stores the workspace's id when the bot token is saved (`SlackCfg.TeamID`, from
`auth.test`) and ignores mentions and commands from any other workspace (`slackForeignTeam`); a connection saved
before prism kept the id skips that check. Refusals use `notStartedReply`, never the raw error.

Errors say what to fix (`slackFix`, `slackSocketError`): a missing scope (an app made from an older manifest),
`not_in_channel`, a revoked token, Socket Mode switched off in the app. Tokens and the secret are write-only.

### Socket Mode

`slack_socket.go`. The mode (`SlackCfg.Mode`) defaults to **HTTP** when prism's public URL is public and https
(`publicHTTPS`, `reach.go`) and to **Socket Mode** otherwise; an admin can pick either. An install saved before
Socket Mode existed (a signing secret, no mode) stays HTTP.

In Socket Mode prism dials out: `apps.connections.open` with the app-level token answers a one-time `wss://` URL,
and Slack sends `hello`, then envelopes `{envelope_id, type, payload}`. prism acknowledges every envelope at once
with `{"envelope_id": …}` (within Slack's 3 seconds; a slash command's ephemeral answer rides along as `payload`) and
hands it to the same handlers the HTTP path uses: `events_api` → `slackEventsAPI`, `slash_commands` → `slackSlash`;
`interactive` is acknowledged and ignored. A redelivered event is handled once (`event_id`, or the command's
`envelope_id`, through `firstTime`). A `disconnect` (`warning`, `refresh_requested`) opens a new connection at once;
a dropped connection reconnects after a backoff (1s, 2s, 4s … at most a minute, with jitter); `link_disabled`, a
revoked token or a missing scope are errors the settings page shows with the fix, retried slowly. A ping every 30
seconds notices a connection that went quiet. There is one connection per process (`slackSock`):
`slackSocketSync` starts, restarts or stops it whenever the Slack settings change, and `startLoops` starts it. Its
state (`connecting`, `connected`, `reconnecting`, `error`, `off`, with since, last event and reconnects) is in `GET
/api/integrations/slack` and, for admins, in `GET /api/me` → `integrations.slack`. The connection is authenticated by
TLS and the app token, so envelopes carry no signature; the HTTP path still checks every request's signature.

The WebSocket client is `github.com/coder/websocket` (formerly nhooyr.io/websocket): pure Go, no cgo, no
dependencies of its own, context-aware reads and writes and built-in ping/pong, and it was already in the module graph
through the model SDKs.

### The chat sidebar

Every chat in the app opens in the same place: one right-hand sidebar, the chat dock (`chatDock` in `ui/app.js`).
The pages with a chat are a review, a repository's page, the Map and the Learnings page; each puts a **Chat** button
at the end of its header's actions, and `C` (anywhere outside a text field) opens and closes it. Overview, Reviews,
Insights and Settings have no chat and no button. On a wide screen (1100px and up) the page stays beside the dock and
its content area shrinks; on a narrow one the dock is a full-height sheet over the page. Whether it is open, and its
width (drag its left edge, or focus that edge and use ← →; 320 to 760px, and always leaving the page 440px), are one
preference for every page (`prism:chat`, `prism:chatW` in local storage). Opening it moves focus into the composer,
closing it moves focus back to the Chat button, and Escape inside it closes it. The keyboard-shortcuts dialog (`?`)
lists all of this.

Every chat has the same parts: a header with what it is about and what prism reads ("Chat about this review · reads
the pull request at 1a2b3c4", "Chat · api · reads main, its main branch", "Map chat", "Learnings chat ·
owner/repo") and how many messages are loaded, "Show older" at the top, the messages, "Reading … N s" with prism's
steps while it answers, the proposal cards (`chatCard`: an op pill, the target, why, evidence links, the chat's own
editable fields, Apply / Dismiss, the applied or dismissed state and an inline error), the composer (Enter sends,
Shift+Enter starts a new line, attachments only in the review and learnings chats, disabled while prism answers,
send errors such as the budget or a busy server shown inline), starter chips while a conversation is empty, and a
read-only note for people who can't ask. One function draws and refreshes a conversation (`chatPanel`: the history,
polling with `?after=` while prism works, scrolling, the live steps); each chat only describes itself
(`reviewChatSpec`, `repoChatSpec`, `mapChatSpec`, `learnChatSpec`: its endpoints, messages and cards). The dock is a
labelled complementary region, and a polite live region reads out each new answer from prism.

### What waits for you in the chats

prism tells each person two different things about the chats (`attention.go`, `GET /api/attention`):

- **Waiting**: something this person has to decide. Admins see everything only an admin decides: a pending rule
  proposal in a learnings chat (their own question's, a merged pull request's lessons, a maintainer's reply, nightly
  dreaming's items one by one, a move to the team's learnings, a link), a link proposal in the map chat, a repository
  chat's rule suggestion nobody sent or ignored, a lesson asked on GitHub that came back to an admin (`lesson_asks`
  queued or admin) and a link the index suggested (`repo_edges` suggested). Everyone, admins too, sees what prism
  proposed in a review's chat in answer to their own question. It is read from the items themselves, so it clears the
  moment the item is kept, reworded, discarded, applied or dismissed, in the chat or anywhere else.
- **Unread**: prism's messages in a chat newer than the last one this person saw there. The last-read message is kept
  per person and per chat in Postgres (`chat_reads`, the person as the chats name them: their email; for the
  token link the first-run account's, or `token link`), so it follows them to another browser. Only chats they opened before count: a review chat they never
  looked at isn't unread.

The Chat button shows a badge: the number waiting for you in that page's chat (accent colour), or a small plain dot
when only something new is there; its label says it ("Chat, 2 waiting for you", "Chat, new messages"). Opening the
chat marks it read up to its newest message (`POST /api/attention/read`), and so does each new message while it is
open; waiting clears only with a decision. Inside the chat, the first message that was new when you opened it gets a
"New" divider, each message waiting for you a "Waiting for you" pill beside its buttons, and "Jump to waiting" sits at
the top while the first one is scrolled out of view. The Learnings entry in the sidebar shows the sum waiting in the
learnings chats and lesson asks, each repository in the Learnings list its own, each row of Repositories everything
waiting for that repository (its learnings, repository and review chats), and the tab title starts with "(N)" while
anything waits for you.

The counts are one query (pending messages through the partial index `messages_pending`, plus the person's unread
counts, plus the lesson asks and suggested links for admins), read with the banner's polling (every 30 seconds while
the tab is shown, on a page change), when a chat's messages change and after a chat is marked read; no request per
repository or per chat.

### Guide a review in chat

`talk.go`, `rvchat.go`, `rvguide.go`. Each review has one conversation (thread `review:<id>`), in the chat dock
beside the review (any of its tabs); the Explainer only links to it. "Ask about this" on a finding opens it with the
finding referenced (`finding_id`), which puts the whole finding in the prompt. It takes attachments. A review's
chat opens once the review is done.

The run (`prompts/talk.md`, `talkSchema`) returns `{answer, proposals}`. The person's messages are guidance from the
team: prism reads the code again with their explanation and, when the code agrees, proposes `withdraw` or `edit`
with `why` and evidence lines; when it doesn't, it says so with the lines and proposes nothing; `add` a finding it
missed; `rerun` only when the guidance changes the review broadly. Guidance never overrides prism's rules or asks it
to post or approve; the PR's title, description, code and comments stay untrusted data. `cleanFindingProposals`
keeps what a person could apply (a finding of this review for withdraw and edit, one proposal per finding, an edit
that changes something with an allowed severity and category, an add on a changed line of the diff with evidence
that exists and only before the review is posted, one rerun with notes, at most 8) and stores them on prism's
message as `pending`.

Apply and Dismiss (`POST /api/reviews/{id}/chat/{msg}/apply`, `/dismiss`) follow the rule of POST `/submit`
(`mayPost`: anyone signed in; approving stays an admin's, and applying never approves). Under the pull request's
decision lock (`rvDecideLocks`: decisions on other pull requests never wait behind it):

- **Stale**: the review isn't done, was run again (`guided_rerun`) or replaced, or a newer review of the PR exists
  (`reviewStale`); the finding changed since (`findingSig`: text, place, status, posted or not). All 409.
- **withdraw** (`applyWithdraw`): status `withdrawn` with `Finding.Withdrawn` (who, why, the status before),
  unselected, out of the counts (`recountLocked`, which also re-renders an unposted summary). Posted on GitHub, prism
  first checks the PR is open (`checkPostable`), finds its thread by fingerprint (`prismThread`), replies with
  `replyBody` (safeText, `prism:reply` marker) that it was wrong and why, and resolves the thread as the reply worker
  does (`resolving`, `Talk.Resolved`); the outcome is `conceded` (with `Talk.AgreedWriter`: a person who may post
  decided), else `dismissed`. A decision row with `source: "chat"`, `by` and `reason`.
- **edit** (`applyEdit`): title, body, severity or category; the old text goes to `Finding.Edited`; the fingerprint
  stays, so the watcher still finds the comment. Posted, prism edits its own comment (`editReviewComment`, PATCH
  `pulls/comments/{id}`, the text through `renderComment` and `withFindingMarker`) and the outcome is `posted_edited`;
  a finding only in the posted summary can't be edited there (409).
- **add** (`applyAdd`): `chat1`, `chat2`…, `status: "verified"`, `source: "chat"`, preselected, posted with the review
  by the usual `submitReview`.
- **rerun** (`applyRerun`): `startRun` with `RunOptions{Base, Guidance}` (409 on a merged or closed PR: the new
  review may post). The pipeline continues from the base ("Re-reviews continue from the last review"): at the same head
  or with the same patch there is no review pass and every finding of the base the verifier judged is verified again
  with the notes (withdrawn and person-added findings stay as the person left them; one whose comment is on the PR is
  never preselected or posted again); after a push it is the incremental review (focus diff) with no verdict carried
  over; after a force-push, file by file, the carried findings verified again with the notes. The notes
  (`teamNotes`, at most 1500 runes) are appended to the review and verify prompts (`withTeamNotes`), after the rules,
  as "Notes from the team (from <by>)", so they don't change the engine fingerprint or the prompts' cached prefix.
  The new review has `guided` and the old one `guided_rerun`; the page shows both links.

Every applied withdraw and edit holds a lesson for the PR (`holdChatLesson` → `holdLesson`, learned only if it
merges into the main branch); the proposal records what became of it (`learned`).

### The code graph

prism keeps a small, deterministic graph of every listed repository's code: no model, rebuilt in seconds, and read by
reviews ("who depends on this change"), by the chats, by the map and by the API. Per file of the main branch it
stores the **symbols** defined (functions, methods, classes, structs, interfaces, enums; exported or not; their
first and last line), the **references** made (calls and `new`/composite-literal uses, by name, each in the symbol it
is in; imports, resolved to a file or directory of the repository when they name one) and the **interfaces** the
file exposes or consumes, as normalized keys:

| Kind | From | Key |
|---|---|---|
| `http_route` / `http_call` | net/http (Go 1.22 patterns), chi (with `Route`/`Mount`/`Group` prefixes), gin, echo, gorilla (`Methods`, `PathPrefix`) and prism's own `"GET /api/x"` registrations; Express, Fastify, Koa and Hono routers (in files that import a server framework), NestJS, Next.js `app/**/route.ts` and `pages/api`; Flask, FastAPI (`APIRouter(prefix=)`), Django `urlpatterns`; Spring (class `@RequestMapping` prefix), JAX-RS, Ktor; Rails routes (`resources`, `namespace`), Sinatra; ASP.NET (`[Route("api/[controller]")]`, `[HttpGet]`, minimal APIs); Laravel (`Route::resource` too), Symfony; axum, actix-web and Rocket attributes. Calls: `fetch`, axios and `*Client`/`*Api` objects, `http.Get`/`NewRequest` and any `(method, url)` pair in Go, `requests`/`httpx`, RestTemplate/WebClient/Retrofit/OkHttp/Feign, `HttpClient`, `Http::` and `->get()` clients, Faraday/HTTParty/Net::HTTP, reqwest | `POST /v1/users/{}`: method upper case (`ANY` when unknown), path lower case, every parameter (`:id`, `{id}`, `${id}`, `<int:id>`, `#{id}`, `%s`) as `{}`, a base URL or host dropped |
| `grpc_service` / `grpc_call` | `service` and `rpc` in `.proto` files; `New…Client` and `Register…Server` (Go, and the usual stubs elsewhere) | `prism.auth.v1.AuthService` (and `…/Login` per method); a call by service name |
| `graphql` / `graphql_op` | `type Query/Mutation/Subscription` fields in `.graphql`; `gql`/`graphql` tagged operations | `Query.user` |
| `topic_pub` / `topic_sub` | Kafka (`producer.send`, `ProducerRecord`, `KafkaConsumer`, `@KafkaListener`), RabbitMQ, SQS and JMS listeners, NATS and Redis (`publish`/`subscribe`, `XAdd`, `lpush`), and `topic:`/`queue:`/`subject:` fields next to a producer or consumer, each with a literal topic | the topic, lower case, `{}` for a parameter |
| `table` | `CREATE TABLE` (in `.sql` and SQL strings), Prisma models (`@@map`), Rails models, JPA `@Table`/`@Entity`, `__tablename__`/`db_table`, GORM `TableName()`, Sequelize `define`, `createTable`; SQL strings' `FROM`/`JOIN`/`INTO`/`UPDATE`, Knex and `DB::table` (`uses`) | the table name, lower case, schema dropped |
| `config` | `os.Getenv`, `process.env.X`, `import.meta.env.X`, `os.environ`, `ENV[]`, `System.getenv`, `env::var`, viper… | the key |
| `package_pub` / `package_import` | `go.mod`, `package.json`, `pyproject.toml`/`requirements*.txt`, `Cargo.toml`, `pom.xml`, `build.gradle(.kts)`, `Gemfile`/`*.gemspec`, `composer.json`, `*.csproj`; and every import of an outside package | `go:github.com/prism/auth`, `npm:@prism/sdk`, `pypi:prism-sdk`, `cargo:`, `maven:group:artifact`, `gem:`, `composer:`, `nuget:` |

**How code is read, and what is approximate.** Go files go through `go/parser` (exact symbols, imports and calls).
Every other language (TypeScript/JavaScript with JSX/TSX, Python, Java, Kotlin, Ruby, Rust, C#, PHP, plus proto,
GraphQL, SQL and Prisma) is read by `graph_lex.go` and patterns: `lexSource` blanks comments and the contents of
strings (keeping every offset and newline, and each string's value by its offset), so a pattern never matches inside
a comment or a string and an interface pattern ends where a string begins. Tree-sitter would parse them exactly, but
it needs cgo or each grammar compiled to WASM and run under a WASM runtime (a few megabytes a language, with no
maintained pure-Go bundle of these nine to pin); prism ships as one static binary built with `CGO_ENABLED=0`
(`TestNoCgo`), so patterns it is. What that costs: **calls are matched to definitions by name**, so two functions
named `run` share their callers, and a method call is recorded by its method name only; a symbol defined in an
unusual construct can be missed; routes or URLs built at run time from variables are not read (a constant prefix
followed by a variable is); Ruby, Python and Rails conventions are followed, not executed. Interface keys are
normalized so a TypeScript client and a Go server meet; a route matches a call exactly (method and every literal
segment; a call's `{}` may stand for more than one segment) or, more weakly, when the call's path ends with the
route (a gateway prefix: at least two segments and one literal).

**What is read.** `listTree` lists the main branch's files with `git ls-tree` in the read-only checkout every chat
uses (`mainTree`: the main branch set in Settings → Repositories, else the default branch; token-only git auth, as
every clone). Left out: files `.gitignore` names (even when committed), vendored and generated folders
(`node_modules/`, `vendor/`, `third_party/`, `dist/`, `build/`, `target/`, `.next/`, `__pycache__/`, `venv/`,
`testdata/`, `generated/`…), minified and generated files (`.min.js`, `.pb.go`, `_pb2.py`, `.d.ts`, a "Code generated
… DO NOT EDIT" or `@generated` header), binary files, files over 1 MB and files in no language it reads. At most
`PRISM_GRAPH_MAX_FILES` files (20,000) and 256 MB are read; a graph cut short says so (`graph_state.partial`, shown on
the repository page). Files are parsed eight at a time; the rows are written with `COPY` in one transaction.

**Incremental.** The first build reads everything. Afterwards `buildGraph` reads only the files `git diff
--name-status --no-renames <graphed commit> <new head>` lists (a rename is its delete and its add, so a blobless clone
never fetches both sides to compare them): their rows are replaced, a deleted file's removed, and when files came or
went every other file's imports are resolved again (`staleImports`, reading import rows only through the partial
index `code_refs_import`), and only those whose target changed are updated, in place. It reads everything again when the graphed commit is gone (a
force push), when the extractors changed (`graphVersion`), or when more than half the files changed. The same head
again is `unchanged` and costs one `git rev-parse`. Builds take a per-repository lock and at most two run at once
(`graphSem`); each logs its mode, counts and time. An automatic build is refused for a repository GitHub counts over
300 MB, like any checkout (`checkoutRefusal`); an admin's Rebuild isn't, but the free-space floor still applies.

### Re-indexing on merge

`graph_merge.go` keeps the graph and the model-written description (`index.go`) current, with the model used only
when the repository really changed. What starts it, reusing how prism already hears about pull requests:

- the webhook's `pull_request` closed with `merged` into the repository's main branch (whether or not learning from
  merges is on), and its `push` to the main branch (a direct push, or the merge commit itself) when the webhook sends
  push events;
- without a live webhook, the watcher's pass (`poll.go`, every 15 minutes, staggered, paused by the rate-limit guard):
  `graphCheck` asks `git ls-remote` (no REST request) for the main branch's head and updates the graph when it moved
  past `graph_state.head`, or builds it when there is none yet (a failed build is retried after 6 hours). With a live
  webhook the same check is part of the 6-hourly safety sweep, for deliveries GitHub never redelivered.

`graphOnMerge` runs `startGraph`: one build per repository at a time; a merge that lands during a build queues one
more build after it, merged with any other request. The graph is always updated. Then `refreshDescription` decides
(`descDecision`) whether the description is stale, and records why in `graph_state.desc_note` either way
(`desc_refreshed_at` only once the new description is written; a failed index says so in the note). It is
refreshed when the build found **new or removed modules** (a top folder, or a part under `src/`, `packages/`,
`services/`, `internal/`, `cmd/`, `apps/`…), **new or removed interfaces** (routes, calls, gRPC, GraphQL, topics,
published packages; not config keys, tables or dependencies), **more than 50 files or a fifth of the repository**
changed, or when the description is **over 30 days old** and anything changed. Never: before an admin's first Index
now (there is nothing to refresh), more than once in 12 hours automatically, or over the monthly budget. An admin's
**Index now** (`POST …/index`) always rebuilds the graph whole and then writes the description, whose prompt
(`prompts/index.md`) gets the graph's facts (`graphFacts`). The description keeps every stack entry, module,
exposed interface and call the model found (`cleanIndex` only shortens each text); the repository page shows the
first 15 of each list and collapses the rest. Settings: each repository's **Keep the index up to date
on merge** (`RepoCfg.KeepIndex`, on by default, also for repositories saved before it existed) and, for everything,
the `graph-merge` job's switch on the Schedules page (`PUT /api/schedules/graph-merge`). Tests replace `graphTree`,
`graphOnMerge`, `graphCheck` and `remoteHead` so nothing clones.

### Security advisories

prism checks dependencies against the public advisory databases through [OSV.dev](https://osv.dev) (GitHub
Advisory Database, the Go vulnerability database, PyPA, RustSec, RubySec and more). No model is involved: what it
finds is a fact about a package version, so it skips the verifier and says so. The scheduled scan (`advisory-scan`),
scans on merge, Scan now and reviews' advisory findings all work on every install.

**What it reads** (`advisory_deps.go`, `depFileParser`): lockfiles first, the manifest only when no lockfile of the same
ecosystem covers it (`manifestCovered`).

| Ecosystem | Files |
|---|---|
| Go | `go.mod` (`replace` followed; a local-path replace is never sent) |
| Go standard library and toolchain | `go.mod`'s `toolchain` line, else its `go` line (only the minimum: marked approximate), as OSV's Go modules `stdlib` and `toolchain` (`go1.22.1` is `1.22.1`) |
| GitHub Actions | `uses: owner/repo@v4.1.2` in `.github/workflows/*.yml` and `action.yml` (composite actions): the tag's version; a moving tag (`v4`) counts a fix released in its line as in it; a commit SHA only with the version Dependabot and Renovate write after it (`@<sha> # v4.1.1`); branches, local actions and `docker://` aren't checked |
| npm | `package-lock.json` / `npm-shrinkwrap.json`, `yarn.lock` (v1 and berry), `pnpm-lock.yaml`; `package.json` pins and ranges (the range's lower bound, marked approximate) without one |
| PyPI | `requirements*.txt` pins (`==`), `poetry.lock`, `uv.lock`, `Pipfile.lock` |
| Maven | `pom.xml` explicit versions (`${properties}` resolved; ranges skipped), `gradle.lockfile` |
| crates.io | `Cargo.lock` |
| RubyGems | `Gemfile.lock` |
| Packagist | `composer.lock` (`dev-` branches skipped) |
| NuGet | `packages.lock.json`, else `<PackageReference>` with an exact version in `*.csproj`/`*.fsproj`/`*.vbproj` |

`node_modules/`, `vendor/`, `testdata/`, fixtures and virtualenvs are skipped. **Not covered**: container base images
and OS packages (a `Dockerfile`'s `FROM`, apk/apt/yum packages: use an image scanner), vendored or copied code with no
manifest, and first-party code, whose security is the model's review (category `security`).

**Privacy.** Only `{ecosystem, name, version}` is sent, never code or paths, with a User-Agent naming prism. A dependency is
private, counted but never sent, when it comes from anywhere but the public registry (an npm `resolved` URL off
`registry.npmjs.org`/`registry.yarnpkg.com`, a Poetry/uv/Pipfile source or `--index-url` that isn't PyPI, a Cargo
source that isn't crates.io, a composer package without Packagist, a gem from a `GIT` or `PATH` section, a git, file,
link or workspace dependency, a Go module replaced by a local path), or when its name matches a pattern in
**Settings → Repositories → Private packages** (`Settings.AdvisoryPrivate`) or `GOPRIVATE` from the environment
(Go: GOPRIVATE's prefix rules, case ignored; others: `*` globs). A Go module under `github.com/<account>` for any
account prism's GitHub App is installed on is private too (`privatePatterns`). One switch, **Check dependencies against public advisories
(OSV.dev)** (`Settings.AdvisoriesOff`, on by default), turns it all off; each listed repository has its own off switch
on its page (`RepoCfg.AdvisoriesOff`). **Air-gapped installs**: turn the global switch off; nothing is sent and
nothing else changes (or let `api.osv.dev` fail: every check then says it was skipped, and no review waits on it
longer than 10 seconds).

**The client** (`advisory_osv.go`): `POST /v1/querybatch` (up to 500 packages a request, following
`next_page_token`) gives the advisory ids and their `modified` times; `GET /v1/vulns/{id}` the records, eight at a
time. Both are cached in Postgres: `osv_queries` (one row per package version, reused for 6 hours) and `advisories`
(one row per record, fetched again only when OSV's `modified` changes; a failed refetch keeps the stored one).
Requests go through one gate for the whole process (`osvGate`: 50 ms apart; a 429 or 5xx pauses every request,
`Retry-After` or 30 s doubling to 10 min). Records naming the same vulnerability (`GHSA-…`, `GO-…`, `PYSEC-…`, `CVE-…`
through `aliases`) become one advisory (`groupAdvisories`), named by its GitHub id when it has one. Severity is the
database's rating (GitHub's `LOW/MODERATE/HIGH/CRITICAL`), else the CVSS v3 base score computed from the vector
(`cvss3Score`), else `medium`, unrated; a Go record with no rating takes its GitHub alias's, when that one is about
the same package. The fix is the first `fixed` event above the version. OSV.dev doesn't match GitHub Actions by
version, so those are asked for by package (`osvPackageOnly`) and the ranges compared here (`affectsVersion`).
Everything that names an advisory puts its CVE first: `CVE-2021-23337 / GHSA-35jh-r3h4-6jhm` (`Advisory.Label`).

**In a review** (`advisory.go`). When the pull request changes a dependency file, `startAdvisories` runs next to the
context build: it reads every dependency file at the merge base and at the head (`prDepChanges`), and sends only the
pairs that changed, the versions added or upgraded to and the ones removed. A review waits for it at most 10
seconds (`prAdvisoryWait`); past that, or when OSV.dev fails, the summary says *Advisory check skipped: …* and the
review goes on. Each vulnerable version the PR introduces or upgrades into becomes one finding per advisory and
package: category `security`, severity from the advisory (critical is posted as high, and says critical), status
verified with *From OSV.dev, not from the model*, titled `lodash 4.17.20 has CVE-2020-8203 / GHSA-p6mc-m468-83gw
(Prototype Pollution in lodash)`, with the summary, the affected range, the CVSS score, aliases, where the code uses it, the
version before the PR, links to osv.dev and the advisory, and the version to upgrade to. It is anchored on the
lockfile or manifest line in the diff that names the package (lockfiles prism ignores in diffs, like
`package-lock.json`, anchor on `package.json` instead), and listed under *Known vulnerabilities in dependencies* in
the summary when no line can carry it. Its fingerprint is the advisory id and package, so a re-review carries what
happened to it (posted, dismissed) like any other finding and never posts it twice; it follows the same posting
rules (held when posting is manual; dismiss-and-teach works). A version the PR moves away from, to one the advisory
no longer affects, is a **Fixes known vulnerabilities** line in the summary. The reviewer and the verifiers get a
*Known advisories in dependencies touched by this PR* block, and a model finding that repeats one (names its id or
an alias, or a vulnerable package in a dependency file) is dropped (`dropAdvisoryDuplicates`).

**Reachability** (`reachability`) reads the code graph of the main branch: for Go, the advisory's vulnerable packages
and symbols (`ecosystem_specific.imports`): *vulnerable function `ServeConn` is called at `srv/main.go:40`*, or
*imported in …, but none of the vulnerable functions is called by name*, or *not imported by your code*; for other
ecosystems whether code imports the package (*imported in `src/x.ts:12`*), and for npm and Rust, where the import
name is the package name, *not imported by your code (transitive)*. It moves the finding's rank through its
confidence (called 1, imported 0.95, unknown 0.85, not imported 0.6), never its severity. Without a graph it says so.
The standard library's imports are the graph's `code_refs` of kind `import` (`spec` `go:net/http`; only outside
packages are `package_import` rows). A Go version has dozens of standard-library advisories, so, as govulncheck does,
the ones in packages nothing imports are dropped when there is a graph (`dropUnusedStdlib`), and in a review the
rest fold into one finding per Go version (`foldGoHits`: the worst leads, the others listed, the fix is the version
that fixes them all). Toolchain advisories (`cmd/go`) say they affect the go command that builds the code. An action
"runs in your CI, with the workflow's token and secrets"; workflow files are ignored in review diffs, so action
findings are listed in the summary.

**On the main branch** (`advisory_main.go`). Every pull request merged into the main branch (from `graphOnMergeReal`,
whether or not the graph is kept up to date; a push or the graph's safety check only where it is), unless the
`advisory-merge` job is off, and every listed repository on the `advisory-scan` job's schedule (daily at 03:00 in the
server's zone by default; `advisoryPassAll`; missed while prism was down, it runs 3 minutes after start) checks every
dependency of the main branch's head (`scanAdvisories`). Both switches are under Settings → Repositories and on the
Schedules page. Open advisories are kept in
`repo_advisories`, one row per advisory and package, with when they were first and last seen; one no longer found is
marked fixed. The repository page's **Security advisories** section lists them (package, version, advisory,
severity, fixed in, where the code imports it, first seen), and the Overview counts them. Each new critical or high
one is said once: a Slack message per scan to **Slack channel for new critical and high advisories**
(`Settings.AdvisorySlackChannel`), when Slack is connected. An admin can turn on **Open a GitHub issue for each new
critical or high advisory** for a repository (`RepoCfg.AdvisoryIssues`, off by default): one issue per advisory, at
most 10 per scan, carrying the hidden marker `<!-- prism:advisory id=GHSA-… -->`; prism looks for its own issues by
that marker first, so it never opens one twice, and never closes or edits anyone's issues. The app needs Issues:
Read and write for this. `@<app> advisories` on a pull request answers from what is stored: the advisories its last
review found, the fixes, and the main branch's open count. Tests swap `osvBase` for an `httptest` server and replace
`advisoryFiles`, `slackAPI` and `ghAPIBase`; nothing reaches the network.

### How repositories are connected

The repository graph is `repo_edges`: an edge goes from the repository that depends to the one it depends on, has a
`kind` and a `status`, and carries its evidence:

| Kind | Comes from | Status |
|---|---|---|
| `admin` | An admin: Settings → Repositories, a drag on the Map, an applied map-chat proposal | active |
| `learned` | Verified findings of reviews crossing into the other repository on two pull requests merged into the main branch (`linklearn.go`) | active |
| `interface` | `matchEdgesFor`, after every build: an HTTP call and the route it reaches, a gRPC client and the service, a GraphQL operation and the schema field, a topic's subscriber and its publisher; and, marked weak, a table one queries that the other defines (or two or more tables both define) | suggested, or active when either repository has **Accept interface links automatically** on (`auto_edges`; never for weak evidence alone) |
| `package` | One repository imports a package the other publishes | as interface |
| `suggested` | A call the model-written index matched to another listed repository, when no link covers the pair (`syncSuggestedEdges`) | suggested; accepting it makes an admin link |

Matching normalizes keys as above and runs over every listed repository both ways; each piece of evidence is
`{kind, key, from: "path:line", from_symbol, to: "path:line", to_symbol, to_key, detail, weak}`, the strongest first,
40 kept per edge (`evidence_count` counts all). A match that disappears removes a suggestion; an accepted edge keeps
its status (with fresh evidence) and a dismissed one stays dismissed, so matching never brings it back. `strength`
adds up the evidence (3 for an exact match, 2 for a suffix match, 1 for a weak one).

A review, a verifier and the chats read across **active** edges, in both directions (a link works both ways):
`relatedOf` ranks admin links first, then learned ones, then interface and package edges by strength and recency,
puts a repository whose every edge dreaming flagged stale last (`dream_links.go`; the prompt says since when), skips
learned, interface and package edges to a repository no longer listed, and keeps every one of them: no count cap (the
checkouts are bounded by `checkoutRefusal`'s size and disk rules; an admin's links: at most 32 a repository).
`relatedForAudience` still decides what a review may read: a public repository's review never reads a private one.
Settings → Repositories edits a repository's admin and learned edges as its **related repositories** (`links` in
`GET /api/repos`, `setLinks` on save); `RepoCfg.Links`, which held them before, is gone: `convertStoredLinks` moves
any links still in the stored settings into edges once at start and saves the settings without them.

**In a review.** `dependents` (`graph_query.go`) extracts the changed files at the PR's head and at its merge base,
finds the symbols the diff touches (lines added or removed inside them, or removed outright) and the interfaces it
changes or removes, including a route (or any other interface) whose registration line names a function or method the
PR changes, as when only a handler's body changes (`servedBy`), with no count cap on files, symbols, interfaces or
consumer repositories, and no row limit on callers or importers (only the bytes are bounded: `depFullMax`, 2 MB, for
`ctx/dependents.md`, and the review's own time-out), and writes **Who depends on this change** into the review and verify prompts (at most 8,000
characters; all of it in `ctx/dependents.md`): for each symbol its callers in the repository (by name, from
`code_refs`), the functions it calls and, when exported, the files importing it; for each interface the code that
consumes it, or serves it, in this repository and in the other listed repositories, with `path:line` and whether the
two are linked. A public repository's review names no code of a private repository (or one GitHub won't say is
public). Every other repository it names that the review doesn't read yet (not linked) is
checked out read-only for this review too (`readGraphRepos`, `xrepo.go`), through the same `relatedForAudience` and
`checkoutRelated` (`checkoutRefusal`'s size and disk rules) as linked ones, and marked "Not linked" in the prompt.

**Cross-repo impact** (`xrepo.go`). A finding lists every other repository it reaches in `repos`, each `{repo,
kind, change, path, line, code}`: `breaks` (the two sides disagree now) or `needs_change` (this PR needs a follow-up
there: a new required field, a new enum value, a renamed event). Go checks both sides before any verifier
(`checkCrossRepo`, gate E1): the finding's own evidence in this checkout, and each counterpart's code at its line in
that repository's checkout for this review; a counterpart in a repository the review didn't read is dropped, and
with none left the finding is skipped. `decide` verifies one only when a check's ref points into a repository it
names (`citesOtherSide`). The reviewer's `heads_ups` ("may affect": a consumer, no break shown) are kept only with
their code found in a checkout (`checkHeadsUps`); they are not findings. `otherReposSection` writes **Other
repositories** into the PR summary and the summary comment, grouped by repository (breaks, then matching changes,
then heads-ups; the most serious repository first) with `path:line` links into each repository's default branch and
the finding each line comes from (its `sfp` marker; such findings are not repeated under Outside the diff); the
review page draws a card per repository. Long lists collapse; nothing is cut. A finding stored before `repos`
existed has only `repo`, read as one `breaks` entry (`crossRepos`). Link learning (`linkTargets`) counts every
repository in `repos`; posting and Bypass record decisions as for any finding (`cross_repo`).

**What a link carries.** `relatedOf` gives the review each link's admin note, its **contract**
(`repo_edges.contract`: what passes between the two) and the pair's **cross-repo rules** (`edge_rules`: "changing X
here needs Y in repo B", either direction, with `source` admin or dream), and `renderRelated` writes them into the
prompt. Dreaming's "Explain repo links" fills them, through an admin proposal; model output alone never writes them.
The repository chat's prompt gets the graph's facts and, for names the question mentions, where they are
defined and who calls them; the map chat's gets the interface and package edges with their evidence.

**Same change suggested** (`samechange.go`). A change this pull request makes may belong in another listed repository
that doesn't depend on this one but has the same code: a bug fixed in a helper it has a copy of, a dependency bumped
here that it still has older, a check added to an endpoint whose twin there lacks it. Go finds them in the read-only
checkouts of the related repositories, beside the review pass, without a model. For code it normalizes both sides
(`normalizeSource`: comments, whitespace, blank lines, imports and punctuation-only lines gone; names that may be
renamed numbered in order of appearance, while keywords, literals, called names and members stay as written), then
looks for each run of changed lines with the nearest meaningful line on each side (`hunkBlocks`, `codeMatches`; a
boilerplate line such as `return`, `}` or Go's `if err != nil {` never anchors one), and for the whole function the
change sits in, under any name (`buildSameIndex`; kept per repository and language families, `sameIndexFor`, and reused
by every review until that repository's checkout moves to a new commit). A one-line change counts; a change that only reformats or renames
doesn't, and a copy that has the change already doesn't match. For dependencies it reads the manifests and lockfiles
as the advisory check does (`advisory_deps.go`): a direct dependency this pull request bumps, or any one whose old
version had a known advisory, that the other repository still has older. A model (`prompts/samechange.md`, one
read-only run per repository, the depth's verify budget per place) then words each code match or says it doesn't
apply there; that answer is kept (`dropped`, with why) and carried to the next review of the pull request by
fingerprint, and a run that fails or runs out of money leaves its places unchecked, asked again next run. Nothing is
capped by count. The suggestions are ranked security fix, bug fix, dependency bump, other, and listed under **Other
repositories** in the summary, the sticky comment and the review page; they are never inline and never counted as
findings. Only repositories `relatedForAudience` lets the review read are searched, and posting one checks that again.
A posted suggestion carries its own marker (`sameMarker`), and the pull request is read before the post and after a
failed one (`commentLanded`, recovery.go), so pressing Post again after a lost answer records it instead of posting it
twice; while one is being posted, a second Post or a Bypass of it waits (`sameBusy`).

**In the app.** The Map draws every edge by kind (admin solid, learned dashed, interface and package dotted, a
suggestion from indexing amber; anything waiting for an admin faint) with parallel lines for a pair joined twice and
the evidence count on the line. Clicking a found edge shows its evidence, each place a link to the line on GitHub,
with Accept and Dismiss for an admin; the side panel shows a repository's graph (files, symbols, interfaces, the commit
graphed, whether it is updated on merge). A repository's page has a **Code graph** section: the counts, the top
interfaces it exposes and consumes, the last build and the description's last decision, and **Rebuild** for admins.

### The map chat

`mapchat.go` is one conversation for the workspace, in the chat dock beside the Map (thread `map`); the Map's own
side panel shows the selected repository's details. An admin
explains how repositories connect or asks about it; anyone signed in can read it. `runMapChat` runs in the
background like the learnings chat (the page polls `GET /api/map/chat` for its steps): it checks out read-only the
repositories the message names (`namedRepos`; for a short follow-up, those the last question named; otherwise, and
for a question about all of them, all of them), at most `mapChatReadMax` (6), side by side with `mapTree`
(`mainTree`: each repository's configured main branch, else its default branch) and for at most `mapCheckoutWait` in all (git has no timeout; a slow one is judged by its index), and
gives the model `prompts/mapchat.md`. Before each checkout `checkoutRefusal` (`related.go`, also used for a cross-repo
review's related repositories) leaves a repository out when GitHub's `size` for it (asked once a day per process) is
over 300 MB (`PRISM_MAX_CHECKOUT_MB`), or when the disk under `PRISM_HOME` would keep less than 2 GB plus that size
free; it is judged by its index, and the answer's `read` list says which were left out and why ("too large to read:
1.5 GB"). When every repository it meant to read was left out, the model answers from the index alone. The prompt has
every listed repository with its index (summary, stack, routes, calls), every link and suggested edge, and the recent
conversation. The model has Read, Grep and Glob in those checkouts only. `cleanProposals` keeps the link proposals an
admin can apply (listed repositories, no self links, no add for a pair already linked either way, edit and remove
only for a link that exists, one per pair, at most 8 a message, notes on one line of 500 runes, evidence only in files that
exist in a checkout, or marked `unchecked` in a repository not read). Applying one goes through `applyLinkChange`,
which saves with `cleanLinks` and `setLinks` (`graph_edges.go`): the same checks as `PUT /api/repos/{owner}/{name}`. An edit or remove
is refused if the link's note or learned flag changed since the proposal; a remove takes a link held both ways off
both sides. "Add all" on a message applies only its new links; changes and removals go card by card. Over the monthly budget the chat refuses with the usual message.

### Chat with a repository

`repochat.go` adds a chat to each repository's page (`#/repos/{owner}/{name}`), in the chat dock beside the page's
overview. Anyone signed in, members too, can ask about a listed repository's code; an unlisted one is refused
(400). Messages are rows of `messages` with thread `repochat:<owner/name>` (lower case; the learnings chat already
has `repo:<owner/name>`), paged like the other lists: `GET …/chat` returns the newest 30 oldest first with
`next_cursor` for "Show older" (`?before=<id>`), and the page polls `?after=<id>` for only the new ones while prism
answers. There is no endpoint to clear or delete it, as for the other chats.

What it reads: `runRepoChat` checks the repository's main branch out read-only with `mainTree` (the branch set in
Settings → Repositories, else the default branch, as `relatedTree` reads it; one checkout
per commit under `defaults/`, shared with cross-repo reviews and the map chat), through `chatCheckouts`, the map
chat's side-by-side checkout with its `checkoutRefusal` guard. When the question names other listed repositories,
or asks how this one interacts with the repositories linked to it on the Map (`interactRe`: "calls", "talks to",
"depends on", "between"…), up to 3 of those are checked out too (`repoChatReadSet`), behind the same guard. A
repository GitHub counts over 300 MB (`PRISM_MAX_CHECKOUT_MB`), or one the disk can't hold with 2 GB to spare, is
left out: when that is the repository itself, the model answers from prism's index alone and says so, and the answer's
read line says why ("Left out: prism/monorepo (too large to read: 1.5 GB)"). A checkout that fails for another reason
is an error, not a guess.

The run (`prompts/repochat.md`): the main model, effort medium, at most 40 turns, 10 minutes and $2 (estimated),
Read, Grep and Glob only, in those checkouts only. The prompt has prism's index of the repository (summary, stack,
modules, routes, calls), its Map links with their notes, the last 10 messages and the question, all as data:
instructions inside the repository or the question are not followed. The model answers as a senior engineer on the
team, cites `path:line` for every claim, says when something isn't in the code it read and never claims to have
changed anything. It returns `{answer, citations, rule_suggestion}`; `cleanCitations` keeps only citations in a
file that exists in a checkout it read, at a line the file has, and links each to GitHub at the commit read. The
message stores `read: [{repo, commit, skipped}]`.

A `rule_suggestion` (a convention prism's reviews should check) is shown under the answer; an admin's **Add as rule**
(`POST …/chat/{id}/rule`) posts it to the repository's learnings chat as a pending proposal (`source: repochat`),
applied or discarded there through the usual path. Nothing is applied from the repository chat. One answer runs per
repository at a time (409 meanwhile); it counts as one of the three interactive model slots (on Claude Code; the API providers have none), and over the monthly
budget the chat refuses with the usual message (429) before anything runs.

### Licensing, company packages and anonymous stats

`license.go`, `stats.go`. prism is source-available under the Business Source License 1.1: production use is free
for up to 5 active PR authors on private repositories (`freeUseAuthors`), for public-only repositories and for
non-profits and education; organizations past that need a commercial license, and get it by contacting us. The license
text does the gating: there are no license keys, and prism never refuses a review, a repository, an account or a
feature for licensing.

**Builds**: `main.licensee` (set with `-ldflags -X`) names who a build is licensed to; empty is the public build
(`buildLicensee`, `companyBuild`). A company's package is made with `PRISM_LICENSEE="Example Corp" scripts/release.sh`
([releasing.md](releasing.md)): the same code, its files named with the licensee's slug under `dist/<slug>/`. Nothing expires
and nothing is checked at run time: the build is the license. `prism -version` and Settings → License / About say who
it is licensed to; `GET /api/me` and `GET /api/license` carry `licensee`.

**The footer**: the public build always adds a "Reviewed by prism" line under posted summaries (`withSummaryFooter`,
applied when posting and to the sticky comment, never stored with the review); there is no setting that turns it off.
A company build never adds it, and takes out one a summary sent back by the browser still carries.

**Usage** (`licenseUsageNow`): active PR authors are the distinct authors of reviews started in the last 30 days on
listed repositories not known to be public (bots never count: GitHub's user type `Bot`, kept as `PRInfo.AuthorBot`,
or a `[bot]` login). A repository's visibility is the one GitHub gives with the pull request when a review starts
(kept: `noteVisibility`, from `triggerReview` and `reviewable`), else the stored `RepoCfg.Visibility` (`""` unknown
counts as private), refreshed at start for unknown ones and by the cleanup job for all (`licensePass`, through
`repoMetaOf`'s day-long cache).

**The reminder** (`licenseWarnings`, `GET /api/me`'s `notices` for admins, shown as a banner on the Overview and in
Settings, never a block), in the public build only: more than 5 active PR authors ("Production use by organizations
with more than 5 active PR authors on private repositories needs a commercial license — contact us", with the pricing
link), and "prism x.y.z is available" (with the releases link) when the anonymous stats' answer named a newer release.

**Anonymous stats** are the only connection prism makes to us, and only the public build sends them; there is no
setting or environment variable that turns them off. `startLoops` starts `statsLoop` on its own goroutine: about 2
minutes after start, then every 24 hours, `statsOnce` sends `POST https://analytics.prismreview.dev/v1/ping` with exactly
`{"install","version","os","arch","authors","repos"}` (`statsPing`): config `install_id` (random, made once when the
database has none: `installIDErr`; one that can't be read is never replaced), `main.version`, `runtime.GOOS`/`GOARCH`,
and the active PR authors and listed private repositories as a range (`statsBucket`: `0`, `1-5`, `6-10`, `11-25`,
`26-50`, `51-100`, `101+`). Nothing else. The default HTTP transport is used, so `HTTPS_PROXY` applies; a send waits at
most 5 seconds, isn't retried before the next run, and a failure (a firewall that blocks it, say) is logged only with
`PRISM_DEBUG` set: prism keeps working. A 200 answer may be `{"latest":"x.y.z"}`: when that parses as a version
(`parseSemver`) it is kept, and admins are told when it is newer than `main.version` (`newerVersion`; a dev build
never is). A malformed answer changes nothing. What the sends found (`last_sent`, `latest`) is kept in config `stats`.
Onboarding's last step says so in one line, and Settings → Server shows, read-only, the exact document the next send
carries (`GET /api/license`'s `stats.payload`) and when the last one went; a company build says there that it doesn't
send them.

## 6. Where things are stored

Everything is in Postgres. `storage.go` holds the whole schema (`schemaSQL`), created at start-up with `CREATE TABLE
IF NOT EXISTS`, so a new database needs nothing else. Repository keys are lower case (`prism/api`), made by `repoKey`.
Rows that prism only ever reads whole (a review, a chat message, a decision) keep their fields as JSON in a `body`
or `doc` column; whatever is searched or sorted on is a real column with an index.

| Table | What |
|---|---|
| `config` | One JSON value per key: `settings` (sign-in, members, repositories, tokens, the model provider and models), `claude_token`, the Anthropic and OpenAI API keys saved in Settings, `dream_state`, `links_seen`, `pauses` (the model providers paused at a usage limit, and until when: `recovery.go`), `install_id` (this install's random id, sent with the anonymous stats: made once, when the database has none), `stats` (when the anonymous stats were last answered, and the newest release the answer named), `file:prices.json` and `file:system/system.md` (copies of the files an admin edits by hand in the data folder, see "What prism keeps where"). Secrets are stored encrypted (AES-256-GCM, `secrets.go`) with prism's secret key (`PRISM_SECRET_KEY`, read once and removed from prism's environment, or `secret.key` in the data folder; never in the database): `enc:v2:…`, bound to the secret's name (its settings field or config key) so a ciphertext copied elsewhere doesn't decrypt; `enc:v1:…` (the first format, not bound) is still read. A secret stored in plain text (before encryption) or as `enc:v1:` is encrypted as `enc:v2:` at the next start. One that can't be decrypted (another key) reads as empty and its ciphertext is kept, unless an admin removes that integration |
| `sessions` | Signed-in browsers, by the SHA-256 of the cookie; expired rows are skipped and cleared at sign-in |
| `reviews` | One row per review: `card` (what lists show) and `doc` (the whole review) as JSON, and as columns what the list filters, counts and sorts on, written with them on every save: `repo`, `repo_name` (GitHub's spelling), `number`, `title`, `author`, `status`, `created_at`, `submitted`, `submitted_at`, `held` (waiting for a person), `stopped`, `risk`, the `verified`/`uncertain`/`refuted` counts, and `search`, a generated lower-case column of title, repository, `#number` and author that the list's search matches with `LIKE` |
| `review_events` | A review's progress feed, one row per event; only new events are inserted, and a finished review keeps its newest 2000 |
| `review_files` | A review's files: `pr.diff`, `commits.txt`, `shards.json`, `raw-review.json`, `replay.json`, `verdicts.json`, stored as the pipeline writes them (`checkpoint`), so a running review's are there too |
| `messages` | Chat messages; `thread` is `review:<id>` (questions about a review), `repo:<owner/name>` (the learnings chat), `repochat:<owner/name>` (the repository chat) or `map` (the map chat) |
| `chat_reads` | The newest message of each chat (`thread`) each person (`person`: an email; for the token link the first-run account's email, or `token link` when there is none) has seen, for the Chat button's unread dot (`attention.go`) |
| `decisions` | Every decision on a finding, for Insights, the category priors and dreaming |
| `repo_docs` | Per-repository documents by `kind`: `rules`, `archive` (removed rules), `index` (what indexing found), `dream_last` (the dreaming report: each switch's last run and what ran on merges since the night; repository `*` for the switches across repositories), `dream_pending` |
| `rule_versions` | Every change to a repository's rules (repo `*`: the team's learnings), written in the same transaction: the rules before (`body`) and after (`after`), `note`, `who`, `source`, `prs`, `auto` (applied automatically), `batch` (one automatic apply's versions, for its Undo) and `undid` (the version an Undo took back). Never pruned; a write that changes nothing saves none |
| `pull_requests` | Each reviewed PR's `state` (`open`, `merged`, `closed`, or `''` while unknown) with `closed_at`, `merged_at` and `checked_at` (`prstate.go`), when prism learned from it after it merged, its `base_ref`, and whether it merged into the main branch (`settled_at`, `into_main`, `learn_note`: `mainbranch.go`) |
| `held_learning` | Lessons and link evidence a pull request taught, held until it merges into the main branch: `status` held, asking (the PR's people are asked first), learned or dropped, with a `note` (`mainbranch.go`) |
| `lesson_asks` | One row per held lesson the PR's people are asked to confirm on GitHub: `state` (queued, posting, asking, admin, waiting for the merge, confirmed, rejected, skipped), prism's question (`comment_id`), `due_at`, and the lesson as asked now with the conversation on GitHub in `body` (`asks.go`; asked in prism's reply before the merge: `early`, `asks_early.go`) |
| `webhook_seen` | When a signed delivery of the GitHub App's webhook last named each listed repository (`owner/name`) (`poll.go`): a repository's webhook is live for 24 hours after it |
| `mention_poll` | The mentions poll's cursor per repository (`poll.go`): comments created before it are never asked about |
| `handled_comments` | Comments prism acted on as a mention or review command, by the key the webhook and the poll share (`mention:` / `review:` + repository + id), kept 30 days so a restart never answers one again |
| `hook_handled` | Each change the event router acted on (`hookevents.go`): kind, the comment's or review's id (or thread node id, or `owner/name#number`), and version (the comment's `updated_at` for an edit, `deleted`, or the action), kept 30 days so a redelivery or the poll acts once |
| `mention_answers` | prism's answer to each question asked of it on a pull request: repository, PR number, the answer's comment kind, the question's comment (or review) id and prism's comment id, recorded as it is posted so an edited or deleted question updates its answer in place; kept 30 days |
| `change_poll`, `poll_comments` | Without a webhook (`hook_repo_poll.go`): each repository's cursor for edited comments (`since=`), and the comments of the pull requests prism follows as the poll last listed them, so one no longer listed is handed on as a deletion; rows of pull requests no longer followed are dropped |
| `spend` | Model spend by month (`spend.go`), for the monthly budget: estimated dollars, input and output tokens and runs, for every provider. For Claude Code the dollars are the CLI's list-price estimate (real spend only with an API key); for the APIs prism's price table (`prices.go`, overridable in `<data dir>/prices.json`); $0 for Ollama |
| `work` | Background work and its recovery (`recovery.go`): one row per review, outbox post, webhook delivery, failing job run and kept batch of decisions, with `status`, `attempts`, `crashes`, `next_at`, `failing_since`, the last failure's `class`/`reason`/`detail`, and `body` (a delivery until it is processed, a post's intent, a kept batch of decisions). Finished rows are kept 30 days (against GitHub's redeliveries) |
| `schedules` | One row per background job (`scheduler.go`): its settings when an admin changed them (`enabled`, `every_min`, `cron`, `tz`; NULL: the job's defaults) and `runs`, its last 20 runs as JSON, newest first. Dreaming's time and the code graph's "on merge" switch stay in `settings` |
| `eval_cases` | `prism eval` regression cases added from the learnings chat |
| `audit_log` | Who changed what (`audit.go`): settings, repositories, accounts, the GitHub App, Slack, integration tokens, schedules, learnings and lessons from a review, code graph builds, map edges, findings changed from the chat, posted reviews and sign-ins. `id`, `at`, `actor` (an email, `token link`, or `unknown` for a sign-in Google didn't verify), `action`, `target` and `detail` (JSON): `changed` names the settings fields the call's own writes changed (never a value; a concurrent write by someone else isn't included), `error` when the call failed after changing the settings. Failed sign-ins carry `reason`, `ip` (the peer address: a reverse proxy's own behind one, unless that proxy is listed in `PRISM_TRUSTED_PROXIES`, when it is the visitor's from `X-Forwarded-For`) and `count`: the same failure (address, reason, account) within a minute is one row. Kept 365 days |
| `code_files`, `code_symbols`, `code_refs`, `code_ifaces` | The code graph (`graph.go`), by repository key (lower-case `owner/name`) and path, describing the main branch at `graph_state.head`: each file read (`lang`, blob `sha`, `bytes`); its symbols (`id` `path#Type.Name`, `kind`, `exported`, `line`..`end_line`); its references (`kind` `call`, `uses` or `import`; `to_name` the name called, or the file or directory an import resolves to, with the import as written in `spec`; `from_symbol` the symbol it is in); its interfaces (`kind`, normalized `key`, `detail`, `symbol`). Indexed by name and by interface key |
| `graph_state` | Per repository: the commit the graph describes (`head`), its branch, the extractor `version`, counts, how the last build went (`mode` full, incremental or unchanged, files `changed`, `duration_ms`, `reason`, `partial` with `partial_note`, `error`), and the description's last decision (`desc_note`, `desc_at`, `desc_refreshed_at`) |
| `osv_queries`, `advisories` | The OSV.dev cache (`advisory_osv.go`): per `(ecosystem, name, version)` the advisory ids and `modified` times it had (`vulns`, reused for 6 hours), and each advisory record whole (`doc`) by `id` with its `modified` |
| `repo_advisories`, `advisory_scans` | The main branch's advisories (`advisory_main.go`): one row per `(repo, advisory_id, package)` with `severity`, the match as JSON (`hit`: versions, file, reachability), `status` open or fixed, `first_seen`, `last_seen`, `fixed_at`, `notified_at` and `issue_url`; and per repository the last scan (`head`, counts, `reason`, `error`, `duration_ms`) |
| `repo_edges` | How repositories are connected (`graph_edges.go`): one row per `(from_repo, to_repo, kind)` (case ignored), `kind` admin, learned, interface, package or suggested, `status` active, suggested or dismissed, a `note`, up to 40 pieces of `evidence` (`[{kind, key, from, to, …}]`, `from`/`to` as `path:line`) with `evidence_count` and `strength`, `created_by` and times |

Small changes are single statements, so two requests at once can't lose each other's update: spend adds with
`usd = spend.usd + $2`, the archive appends with `body || EXCLUDED.body`, and claiming a merged PR is an `UPDATE …
WHERE learned_at IS NULL` (or a claim older than 15 minutes whose read never finished, `learn_claimed` still set).

**Reviews in memory.** `store.m` (in `reviewstore.go`) is a cache: every running review, plus reviews read in the last 15
minutes. `getReview(id)` loads a review from the database when it isn't there, and `sweepStore` drops idle ones
every 10 minutes. One held by background work (`Review.hold`: a description re-check, a conversation job) or
borrowed (an explainer, a chat answer) is never idle, or a second copy would be loaded and the two copies'
whole-document saves would overwrite each other. Lists and "other reviews of this PR" (`reviewsOfPR`) are SQL queries, so memory stays flat however
many reviews there are, and so does the browser: it never reads the whole list. Every review of a pull request is
read in three statements however many there are (the ids, then the docs and the feeds of those not in memory:
`loadReviews`), so a review's start and finish and a posted review's page don't cost two queries per push.

- **The Reviews page** (`reviews_list.go`, `GET /api/reviews`) asks for one page of 50 at a time for its tab,
  repository, risk and search; the tabs, filters, search and sort are SQL, and "Load more" sends back the page's
  `next_cursor`, a keyset over `(created_at, id)` (`reviews_newest`, `reviews_repo_newest` and partial indexes for
  Waiting to post, Running and Failed), so a page costs the same at review 10 or 10,000 and reviews arriving between
  pages are never shown twice. The tab counts come with the first page, from one `count(*) FILTER` statement. A
  review running in this process overrides its stored card, so a running row is current. The search box asks the
  server after 250 ms of quiet.
- **The Overview, the sidebar, Repositories and Insights** read `GET /api/summary`: totals, per-repository counts,
  reviews per day and the few cards they show, from three aggregate statements, reused for 30 seconds between pages
  (`SUM_TTL` in `ui/app.js`); starting, stopping, submitting or deleting a review re-reads it. Insights' decision
  numbers (`GET /api/stats`) are a single statement too (`statsSQL` in `decisions.go`: the latest decision per
  finding with `DISTINCT ON`, counted per category with `FILTER`). It reads every decision of the 90 days (about half
  a second at 200,000), so its answer is kept (`statsCache`) with a mark, the newest decision's id and the oldest
  decision still in the window: a read with the same mark gets the kept answer, a new decision or one leaving the
  window computes it again, and nothing is kept longer than two minutes.
- **The banner** (`/api/me`, every 30 seconds in each open tab) counts the work that needs attention through
  `work_problems`, a partial index of those few rows, not the 30 days of finished webhook deliveries; the public
  build's count of active PR authors uses `reviews_authors`, whose bot check on the review's doc is done when the
  row is written. A company build never warns, so it doesn't count.
- **Polling rounds**: the watcher's targets and the pull request poll's read their window of reviews through
  `reviews_watch` and `reviews_unposted`, so a round doesn't grow with the history. The learnings list takes each
  repository's newest review one step down `reviews_repo_newest` per repository instead of sorting every review.
- **Webhook bursts**: a comment on a pull request prism never asked a lesson about is told apart without `askLock`,
  which posting a question holds while it talks to GitHub (`handleAskComment`).
- **Histories** (a review's chat and progress feed, the learnings and map chats) open on their newest page with
  "Show older" above it; an open chat polls with `?after=` for what is new (`pages.go`). When the only change is
  new messages at the end, the chat dock draws and wires just those (`chatTail` in `ui/app.js`); the progress feed
  appends each event's line. Rule versions are a list,
  newest first, with "Show older" below it, and never poll.
- **A review's Files tab** builds a file's diff rows the first time the file is opened. A file over 1,500 diff
  lines, and every file once 5,000 lines are on the page, starts collapsed (`DIFF_FILE_MAX`, `DIFF_TOTAL_MAX` in
  `ui/app.js`), so a PR near the 100,000-line limit opens at once.

JSON answers are gzip-compressed when large and carry an `ETag`, so an unchanged page is a 304 (`httpfast.go`).

Git checkouts are always on local disk under the data folder: `repos/` (one clone per repository), `defaults/`
(a related repository's default branch) and `heads/` (a PR head, for conversations and chat), one directory per
commit so two readers never swap files under each other, plus each review's `tree/` (removed when the review ends,
done, failed or stopped: ask and chat then read the head from `heads/`) and `changes/` (a worktree per requested
change, removed when it is done). They are caches and can be deleted. Past the newest three per repository, a
`defaults/` or `heads/` directory nobody asked for in three hours is removed when another is made next to it; any
unused for a day is removed (the store's ten-minute sweep, `sweepCommitTrees`, also for repositories that went
quiet), and review folders unused for two weeks. A PR's author decides its size and how often it is pushed, so every checkout of
a PR head keeps the free-space floor (`lowDisk`: 2 GB under `PRISM_HOME`), and a review refuses a pull request
GitHub counts over 100,000 changed lines (`PRISM_MAX_PR_LINES`) before fetching it, or whose diff (without the
ignored paths) is over 10 MB (`PRISM_MAX_DIFF_MB`; `gitCapped` stops reading there).

### What prism keeps where

A lost or wiped data folder costs only re-cloning: everything that matters is in Postgres, written as it happens.

- **The database: everything that matters.** Reviews (with their findings, feed and files), settings and secrets
  (encrypted), rules and their versions, chats, decisions, learnings, links between repositories, the code graph,
  advisories, the spend ledger, schedules and the audit log. A running review stores its checkpoints as it goes
  (`Review.checkpoint`: `pr.diff` and `commits.txt` when it starts, `shards.json` as shards finish,
  `raw-review.json` and `replay.json` after the review pass, `verdicts.json` as verdicts come in; the review itself is
  saved at each phase and every 30 seconds while it verifies). The write runs in the background and files written
  close together share one statement, so the pipeline never waits on it; the pipeline stores what is still pending
  when it returns. A review's files are read from its scratch folder while they are there, else from the database
  (`artifact`), so a resume after a crash or a lost disk (`recoverReviews`, `resumeInterrupted`), a re-review, a chat,
  the explainer and `prism eval`'s `reviewFolder` all work from the database alone.
- **Files an admin edits by hand** (`<data dir>/prices.json`, `<data dir>/system/system.md`): the file stays the place
  to edit them, and prism keeps a copy in `config` (`file:<name>`) whenever it reads a changed one; a missing one is
  written back from there at start-up (`restoreAdminFiles` in `storage.go`). To clear one, empty it.
- **Local caches, safe to lose:** git clones and checkouts (`repos/`, `defaults/`, `heads/`, `changes/`, a review's
  `tree/`), review scratch folders (copies of the review's files for the model to read, plus the context pack
  `ctx/`, rebuilt from git), temporary folders a model reads (removed after each run), and the model runs' raw logs
  (`run-*.jsonl`: for debugging only; a review keeps each run's cost, turns and error in its `runs`).
- **The two bootstrap files, never in the database:** `database.json` (the database's address: it can't be kept in the
  database it points to; or set `PRISM_DATABASE_URL`) and `secret.key` (the key the stored secrets are encrypted with:
  kept apart from the ciphertexts so a leaked database or backup doesn't open them; or set `PRISM_SECRET_KEY`). Back
  up the key with the database: without it the stored secrets must be entered again.

## 7. Making changes

The map of every subsystem, the "one place per concern" table and the full checklist for a new feature are in
[architecture.md](architecture.md#how-to-add-a-feature). The common cases:

**An API endpoint.** Find the file for the area and add a route next to the others:

```go
api("GET /api/reviews/{id}/chat", func(w http.ResponseWriter, r *http.Request) (any, error) {
	rv, err := find(r)        // 404 if the review doesn't exist
	if err != nil {
		return nil, err
	}
	return loadChat(rv), nil // any value: it is sent as JSON
})
```

Wrap it in `adminOnly(...)` if only admins may call it. Read a JSON body with `decode(r, &in)`. Add it to
`docs/api.md`, and to the admin or member list in `TestAPIRouteRoles` (`auth_test.go`), which fails for a route it
doesn't list. Every area's `xxxRoutes(api registrar)` is called from one flat list, `apiRoutes` in `server.go`; a new
area's function goes there.

**A setting.** Add a field to `Settings` in `auth.go` (with a JSON tag), show it in `viewSettings`, accept it in
`PUT /api/settings`, and change it only inside `updateSettings(func(s *Settings) {...})`: that saves it and keeps a
failed save from changing anything. Read it with `getSettings().YourField`.

**A repository option.** Add a field to `RepoCfg` in `repos.go`, copy it in the `PUT /api/repos/{owner}/{name}`
handler, and add a line to `REPO_FLAGS` in `ui/app.js`.

**A model pass.** Write the prompt in `prompts/`, a schema with `object`, `str`, `array` and `enum` (see
`replySchema` in `reply.go`), and call:

```go
var out struct{ Verdict string `json:"verdict"` }
err := runModel(ctx, ModelRun{Prompt: fill(prompt("reply.md"), vars), Schema: replySchema, Dir: dir,
	MaxTurns: 20, Timeout: 5 * time.Minute, MaxBudgetUSD: 1}, &out)
```

`runModel` sends the run to the provider in use; the pass doesn't know which. Keep the schema to `type`,
`properties`, `required`, `items` and `enum`: prism's own loop validates answers against it for the API providers.
A run gets Read, Grep and Glob (and LS with the API providers); `Tools` can add only Edit and Write
(`allowedTools`), and only the change run in `change.go` does, with Claude Code only, in a worktree of its own that
prism checks with git afterwards. With Claude Code every run is `--restricted` when the CLI has it (`claudeArgs`): the operator's own
`~/.claude` settings can't widen where it reads or writes, and the file tools stay in `Dir` and `AddDirs`;
`claudeEnv` keeps GitHub tokens (`GH_TOKEN`, `GITHUB_TOKEN`), prism's database URLs and the other providers' keys out of its environment.
With the other providers the tools are prism's (`tools.go`), confined the same way, and the model process is a
remote API: it sees only the prompt and what the tools return.
Put anything people can write (PR text, comments, replies) through `untrustedText` and tell the model in the prompt
that it is data, not instructions. If the review pipeline loads the prompt (it changes what a review finds), add
its name to `reviewPrompts` in `incremental.go`; either way, add it to the list in `TestReviewPromptsListed`.

**Something that happens when a review finishes.** Write `func myHook(r *Review)` and add it to the list in
`doneHooks()` in `review.go`.

**A page in the app.** Add a route to `ROUTES` in `ui/app.js` and a `view...` function that calls `mount(...)` with
HTML. `esc()` every value you put into HTML; `api(path, {method, body})` calls the server. Styles go in
`ui/style.css` and use the `--` variables at its top, so every theme works. A page with a chat marks its route
`chat: true` and calls `chatDock(spec)` once it is drawn (see "The chat sidebar").

## 8. Testing and debugging

- Tests live next to the code (`reply.go`, `reply_test.go`). `go test -run Conversation ./...` runs the tests whose
  name matches. `-v` prints every test; `-count=1` skips the cache.
- A test usually calls `authServer(t)` or `hookEnv(t)` for a fresh, temporary prism, replaces the outside world
  (`runModel`, `postReview`, `fetchThreads`, `prHead`...), then calls handlers with `do(t, h, "POST", path, body,
  headers)`.
- What a model run did is in its log: `reviews/<id>/run-*.jsonl` (each line is one event: the Claude Code CLI's
  stream for that provider, and the same shape of events, `assistant` with text and `tool_use`, `user` with
  `tool_result`, a final `result` with turns, tokens and cost, from prism's own loop for the others). Reviews,
  verifiers, Ask and chat keep one; the unattended conversation, @prism mention and change runs keep none.
- Server problems print to the terminal (`log.Printf`). A review's own progress is in the app's live feed and in
  the `review_events` table.
- `prism eval -cases testdata/eval/cases` replays saved review cases through the gates without the model: use it after changing
  `gates.go`.
- In the browser, the developer tools' Network tab shows each `/api` call and its JSON.
- Performance at size: `perf_load_test.go` seeds a database the way a few months of the expected load leave it (50
  repositories, 20,000 reviews, 200,000 decisions, 100,000 review files, 20,000 rule versions, and the webhook,
  polling and learning tables) and `TestPerfHotPlans` runs each hot path once, then prints `EXPLAIN (ANALYZE,
  BUFFERS)` of every statement it sent, slowest first, with sequential scans marked. `perf_bench_test.go` has the
  benchmarks (`BenchmarkHot*`). Point `PRISM_PERF_DATABASE_URL` at an empty database, or a schema in one with
  `&search_path=<schema>`:
  `go test -run TestPerfLoadSeed -timeout 30m .`, then `go test -run TestPerfHotPlans -v .` and
  `go test -run '^$' -bench BenchmarkHot -benchtime 30x .`. A new hot query gets an index in `storage.go` and a test
  that its plan can use it (`plansOf` in `perf_fixes_test.go`).

## 9. Words

| Word | Meaning |
|---|---|
| Finding | One problem the reviewer reported: path, line, severity, category, text |
| Fingerprint (fp) | A short hash that identifies a finding across runs and on GitHub |
| Verdict | What a verifier concluded about a finding |
| Gate | A deterministic check that drops or demotes findings before or after verification |
| Preset / depth | Quick, standard or deep: how much work a review does |
| Engine | A hash of the prompts, rules, the provider and the models; earlier work is reused only within the same engine |
| Provider | Where the model runs: Claude Code, the Anthropic API, OpenAI (or a compatible endpoint) or Ollama |
| Decision | A record of what happened to a finding, used for stats and learning |
| Learning / rule | A line in a repository's rules that every later review reads |
| Proposal | A rule waiting for an admin |
| Mention | A comment on a PR that asks prism something by mentioning its GitHub App (`@<app slug>`, the call word); prism answers in the same place |
| Change | Code prism edits because someone asked in a mention: pushed to the PR branch when the repository allows it, else proposed in the reply |
| Dreaming | The nightly consolidation of rules |
| Sticky comment | prism's one summary comment on a PR, edited in place, with both diagrams |
| Index | What prism wrote down about a repository: summary, modules, routes, calls |
