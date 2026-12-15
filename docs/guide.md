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
| After posting | `autopost.go`, `sticky.go`, `own.go`, `watch.go`, `prstate.go`, `poll.go`, `reply.go`, `merged.go`, `learnchat.go`, `prcontext.go` | Post the review, keep the summary comment, know which comments on GitHub are prism's own (`own.go`), follow what happens to each comment and whether the PR is open, merged or closed (polling only while a repository's webhook isn't live: `poll.go`), answer replies, learn from merged PRs and the learnings chat |
| Background jobs | `scheduler.go`, `cron.go` | Every background job in one registry and one loop: schedules, intervals and on-merge jobs, their settings and last runs (the Schedules page); a compact cron parser with time zones |
| Guard rails | `spend.go`, `ratelimit.go`, `status.go` | The monthly budget for every provider (a "usage limit" on a Claude subscription: `claudeBilling`), with tokens and estimated cost per month; the GitHub rate-limit guard the pollers share (`ratelimit.go`); the `prism` commit status on the PR |
| Learning | `learnings.go`, `mainbranch.go`, `learnimport.go`, `dream.go`, `linklearn.go` | Rules per repository, learning only from PRs merged into the main branch (`mainbranch.go`), importing rules from files (`learnimport.go`), nightly consolidation, learned links between repositories |
| Repositories | `repos.go`, `related.go`, `index.go`, `mapchat.go`, `repochat.go` | Listed repositories, cross-repo checkouts, indexing, the map and its chat, the chat on each repository's page |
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
between goroutines; `reply.go` queues conversation jobs on one (`threadQ.ch`) and a single worker takes them off.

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
   matching `reviewSchema`. The explainer runs at the same time (`prompts/explain.md`). Quick skips it, except in a
   review the GitHub Action started (`actionReview`): that one always runs it, with standard's settings, because its
   PR comment shows the sequence diagram. A copied review (step 5) the Action started runs it too when the copy has none.
7. **Judge** (`gates.go`). Findings are merged, checked by deterministic gates, and each surviving one is verified by
   an independent model run that sees only the claim and the code (on another provider and model when the admin set
   a second opinion) (`verifyOne`, `prompts/verify.md`). `decide`
   turns the verdicts into `verified`, `uncertain` or `refuted`; `postProcess` ranks them and preselects the ones
   worth posting.
8. **Render and save** (`render.go`, `r.save`). Each finding gets its GitHub comment text with a hidden marker
   `<!-- prism:fp=... -->`, its fingerprint, so prism recognises its own comments later. The review is saved.
9. **Done hooks.** `autoPost` posts the preselected findings as inline comments (`submitReview` in `server.go`),
   `stickyDone` updates the summary comment, `slackDone` answers in Slack, `learnLinks` learns links between
   repositories.

The summary comment (`sticky.go`) is posted when a triggered review starts (`stickyStart`) and edited when it ends,
on repositories with the summary comment turned on. A review the GitHub Action started always posts it, whatever that
setting. Its start version gives the link to the review in prism (or, when no public URL is set, says it is under
Reviews in prism); its final version adds the sequence diagram as an open `mermaid` code block under "How it
runs after this change" (`stickySequence`), or one sentence when the explainer failed or drew nothing. The flowchart
stays in the review's own summary only. A newer review of the PR takes the comment over only if it posts one itself
(`stickySuperseded`), so a replaced Action review never leaves it at "Reviewing".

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
| Same head, Run again | nothing: 409 "no new commits since review X" | the person picks Re-check findings only or Review again from scratch (`fresh`) |
| Re-check findings only | only the verifier, over the base's findings | the base's overview, explainer and findings; every finding the verifier judged is judged again |
| Provider, model or prompts changed (the engine fingerprint) | the reviewer on what changed only (file by file), then the verifier on every carried finding it judged before | the reviewer's output for unchanged files; no verdict |
| Failed, stopped or interrupted base (Resume) | the shards it didn't finish (as they were planned, from `shards.json`), the verifier for findings without a good verdict | finished shards, verdicts, the explainer; if the head moved, file by file from what it finished |
| The chat's "Run again with guidance" (`guided`) | same patch: only the verifier, with the team's notes; new commits: the whole PR with the focus and the notes; a force-push: file by file with the notes | the base's findings and overview; no verdict (every finding the verifier judged is judged again with the notes); withdrawn and person-added findings stay as the person left them |

Files no longer in the PR drop their findings; `continued.dropped` lists them ("no longer in the PR"). A finding the
reviewer raises again in a carried file is the carried one. The rule for what is sound to reuse: the reviewer's output
is reused for a file whose change is the same, whatever the engine; a verdict is reused only from a review with the
same engine fingerprint, and only for a finding whose code didn't change (and whose cited lines still match after the
move: E1 runs again on carried findings). A finding the verifier never got to (stopped, failed, the usage limit) is
verified now. A depth asked for that is deeper than the base's starts from scratch.

Carried findings keep `outcome`, `thread` and `talk`, and get `carried_from`. One already on GitHub is never
preselected, the app shows it as "Posted earlier", `submitReview` drops it from what it posts, and `recordSubmit`
adds no second decision for it; `autoPost` also checks the PR's prism markers before posting (`postedOnPR`).

Every run a person starts goes through `startRun(reviewOpts{..., Run: RunOptions{Fresh, RecheckOnly, Base, Guidance}})`:
New review and Run again (`POST /api/reviews`), Resume (`POST /api/reviews/{id}/resume`, `resumeReview`) and the review
chat's "Run again with guidance" (`applyRerun` passes `Base: <the review>` and `Guidance`). Without `fresh`, `recheck` or guidance, a
head the last finished review already saw answers `noNewCommits` (409) instead of spending. Automatic triggers
(`triggerReview`: webhook, Action, Slack, `@<app> review`) never start a review of a head prism already reviewed
(`alreadyReviewed`): the webhook answers so, the Action gets the existing review to follow, and `@<app> review` replies
once on the PR with the link.

The review pass checkpoints `shards.json` as each shard finishes (its files and its output); verdicts are checkpointed
to `verdicts.json` after each one, and the explainer is saved when ready. A stopped review ends right after its shards
(it doesn't gate half a review). `recoverReviews` marks reviews a restart cut off as interrupted and resumes each in a
new review (`resumeInterrupted`): the newest review of its PR only, never over the usage limit. One cut off at work
(`started_at` set) is resumed once (`auto_resume`); one still waiting in the queue goes back to it after every restart.

**The queue** (`reviewSlot` in `review.go`). Reviews run `reviews_at_once` at a time across all repositories (Settings,
1 to 8, default 1), never two of one PR; the rest wait, still `running`. A review a person started goes ahead of every
automatic one. An automatic review checks the budget and the usage window again when its turn comes (`pausedAtTurn`):
a burst of PRs all passes the check at the door before any of them has spent anything.

## 5. After a comment is posted

1. **Watching** (`watch.go`). `watchPR` reads every review thread on the PR (GitHub GraphQL), matches prism's own by
   fingerprint, and decides what happened: `addressed` (the commented lines changed), `resolved`, `disputed` (a
   person replied) or `ignored` (merged untouched). It runs on GitHub webhooks, every 15 minutes without a live webhook (the `watch` job, see "Webhook or polling") and
   from the review page's "Refresh from GitHub". Each change is written as a `Decision` (`decisions.go`).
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
   reply to answer, a fix to check, or a lesson to learn. Jobs go on a queue, and one worker runs them with
   `prompts/reply.md` against the PR's current code. prism replies, resolves the thread when the code is fixed or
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
   (`firstTimeKept`: in memory and in `handled_comments`, so the webhook and the mentions poll, before and after a restart, act on it once), and reacts with eyes. It records its decision per comment (`mentionSeen`). Jobs wait in a queue per pull request (`enqueueMention`, one answer at a time), and at most two answers run at once across pull requests (`mentionSlot`). `runMention` checks the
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
   answered here only: `threadForReplies` keeps the conversation worker away from it, following `mentionSeen` (the
   same permission check when the hook never saw it), and the worker's prompt marks it as answered separately.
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
   lesson for the pull request (`holdLesson`, see "Learning only from the main branch" below); when the pull request
   merges into the main branch, the PR's people are asked to confirm it on GitHub (`asks.go`, see "Confirming
   lessons on GitHub" below), then `applyLesson` adds it to the repository's rules (`addLearning` in `learnings.go`).
   Lessons about security, data or high-severity bugs become proposals in the learnings chat, which an admin
   applies. Rules are injected into every later review of that repository. `Talk.Learned` says what became of a
   lesson: `held`, `asking`, `dropped`, `rejected` (on GitHub), `rule`, `proposal` or `none`.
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
   a change list and a line diff. Applying it (`applyImport`) refuses if the rules changed since (`Base`), saves the
   current rules in `rule_versions` with the note "Imported from …", then writes the document; **Edit before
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
9. **Dreaming** (`dream.go`). Every night, prism consolidates each repository's rules: it proposes small, validated
   edits (merge duplicates, retire rules the evidence goes against) and backs up what it changes. It reads only the
   decisions of pull requests merged into the main branch (`loadLearnableDecisions`: decisions joined to
   `pull_requests.into_main`); the nightly mark counts those, so a merge makes a repository due again. Insights,
   `GET /api/stats` and the category priors count every decision: they measure, they don't learn rules.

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
  dropped lessons again; a merge can't be reopened.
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

### Confirming lessons on GitHub

`asks.go` (the rules) and `askgh.go` (GitHub). The people who argued on a pull request know why prism was wrong far
better than an admin reading the lesson weeks later, and they never get prism's app: everything they do happens on
GitHub. So when a pull request merges into the main branch, `releaseHeld` first hands its held lessons to `askFirst`
(on when the repository's `ask_lessons` is, the default): up to `maxAsksPerPR` (5) lessons become rows of
`lesson_asks` and their `held_learning` rows go to status `asking`; the rest are applied as before. One round per
pull request: once it has asks, no more are made.

- **Where** (`postAsks`). A lesson whose finding has prism's review thread on GitHub (`fetchThreads`, `prismThreads`
  by fingerprint) is asked in that thread, a reply under the finding, so the context is right there and the people
  who argued are subscribed. Lessons with no thread of their own (the review chat, a finding only in the summary, a
  second lesson from the same thread) go into one comment in the conversation, numbered, each linked to where it came
  from. With posting held (the repository's "Hold comments for a person", or manual posting in Settings) the rows
  wait as `queued` until an admin presses **Send now** (or **Skip asking**: learned as before).
- **Who is mentioned** (`askPeople`): the PR's author and the people who replied in, or resolved, the lesson's
  thread, once each across the round, at most five per comment, only people who can decide (`askWriter`), never bots
  or prism's own account.
- **What it says.** In a thread:

  > Merged. Before prism remembers this for future reviews of this repository:
  >
  > \> Money amounts in billing/ go through `parseMoney()`; flagging float math there is wrong.
  >
  > @author @dev React 👍 to keep it, 👎 to drop it, or reply with a correction (for example “only in
  > `billing/legacy`”). If nobody answers in 7 days, an admin decides.
  >
  > <sub>Only people with write access decide. You can also reply `@prismreview-app keep`, `@prismreview-app drop`
  > or `@prismreview-app change: <the rule as it should read>`.</sub>

  (with your app's call word in place of `@prismreview-app`).

  In the conversation: a numbered list ("1. “…” (from this thread)") and "React 👍 to keep all of them or 👎 to drop
  all of them, or reply per lesson: `keep 2`, `drop 2`, or `2: <a correction>`." Lesson text goes through `safeText`
  (no pings, no call word, no markers); every comment ends with `<!-- prism:ask key=… -->` (`ownMarker`, `markerRe`).
- **Who decides** (`askEligible`). Only people GitHub's permission API says can push (`canWrite`: `GET
  repos/{o}/{n}/collaborators/{login}/permission`, which the app can call with Metadata: Read, so no
  extra permission; remembered an hour). A comment's `author_association` only pre-filters: `CONTRIBUTOR`, `NONE`,
  `FIRST_TIME_CONTRIBUTOR`… are ignored without a request, and `OWNER`, `MEMBER`, `COLLABORATOR` still need the
  permission API (members and collaborators include read-only people). A reaction carries no association, so the
  permission API decides alone. Bots never count; prism's own comments (`isPrismComment`) and any reaction by prism's
  login never count. What didn't count
  is still recorded, for the Learnings page.
- **Outcomes** (`evaluate`, on the question that is current: the update while a correction waits):
  an eligible 👍 and no eligible 👎 keeps the lesson (`learnAsked`: a rule with "confirmed on GitHub by x" in its
  provenance, or a proposal in the learnings chat for security, data and high-severity lessons); an eligible 👎 and
  no 👍 drops it (`held_learning` status `dropped`, note "Rejected on GitHub by x", restorable); both make it an
  admin's, and prism replies once "Thanks — an admin will settle this." A reply in the thread that isn't a command
  goes to the model (`readCorrection`, `prompts/lessonfix.md`, fast model, an empty folder, the reply marked as
  untrusted data): keep, drop, not about the lesson, or a correction, which prism posts as "Updated after x's
  correction: > … React 👍 to this comment to keep it as updated" and waits for a 👍 on (a 👍 on the old question
  no longer counts). `@<app> change: <text>` (and `change 2: <text>`) keeps the text as written, no model. A
  correction the model fails to read three times goes to an admin. When nobody answers in `ask_days` (default 7, at
  most 30) the ask goes to an admin (`askTimeouts`), or with `ask_auto_apply` is learned. Each decision edits prism's
  question to say what became of it ("**Kept:** confirmed by maint.").
- **Reading answers.** Comments come by the webhook (`askHook`, before review commands and mentions in
  `handleGitHubEvent`) and by the pass. Reactions have no webhook event: the `asks` job runs `askPass` every 15 minutes:
  timeouts, posting what isn't on GitHub yet, corrections not read yet, then for each pull request with open
  questions (unless `pollPaused`) one conditional `GET …/pulls/{n}/comments?since=` when it has thread questions, one
  `GET …/issues/{n}/comments?since=` and one `GET …/comments/{id}/reactions` per open question (`getCond`: a 304
  costs no rate limit). At most 2 + 6 requests per merged pull request per pass while it has open questions, nothing
  once every lesson is settled: about 770 a day per pull request at worst, nearly all 304s.
- **Idempotent.** Each vote is an event on the ask keyed by its GitHub id (`rx:<comment>:<login>:<content>`,
  `c:<kind>:<id>`), so the webhook, the pass and a redelivery record it once. Before posting a question, an update or
  a notice, prism looks for its marker on GitHub (`markedIn`, `markedComment`): a question GitHub took before a
  restart is found, not posted again. `askMu` serialises every change to the rows.
- **Commands** (`askCommands`). In a lesson's thread: `@<app> keep`, `@<app> drop`, `@<app> change: <text>` (also
  without the call word, and 👍 / 👎 typed as a reply); anything else is a correction for the model, unless it calls prism
  with another question (a mention). In the conversation, per line: `keep 2`, `drop 2`, `keep` / `drop` (all),
  `2: <correction>`, `change 2: <text>`; other comments are left alone. `@<app> lessons` anywhere on a pull request
  lists what prism learned from it and where each lesson stands (`lessonsReply`), for people with write access, once
  per comment.
- **The Learnings page** shows "Waiting for the PR's people" (`GET /api/learnings/{owner}/{repo}/asks`): each open
  lesson with its pull request, who was asked, the votes so far, the days left and the conversation on GitHub (what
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
| `learn-merged` | event | on merge into main | locked (per repository) | recorded only when it read something |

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
  sweep) or polled it 6 hours ago or more (`sweepEvery`). GitHub doesn't redeliver failed deliveries by itself, so
  the sweep catches what was missed while prism was down.
- **Mentions without a webhook** (the `mentions` job → `mentionPass`, every `mentionPollEvery()`: the job's interval,
  by default `PRISM_MENTION_POLL_MINUTES` or 5 minutes, at least 2): for each repository with `on_demand` and no live webhook,
  `pollMentions` first asks `GET repos/{o}/{n}/pulls?state=open&sort=updated&direction=desc&per_page=1` as a
  conditional request (`GH.getCond`, with the last ETag: a 304 costs no rate limit). Only when an open PR changed
  since the cursor does it send **one** GraphQL query (`mentionPollQuery`: the 30 open PRs updated last, the last 20
  comments of each conversation and the last 10 comments of each of the last 20 review threads, about 7 points).
  PRs not updated since the cursor are skipped; each comment created after it goes to `feedPolledComment`, which
  builds the webhook's own payload (`ghHook`) and calls the webhook's own code: `handleGitHubEvent("issue_comment")`
  for the conversation (the review command first, then `mentionHook`), `mentionHook` for a review thread (the
  watcher's pass follows the thread, so `watchHook` isn't started). So call-word parsing, write access, bots,
  prism's own comments (marker and posted ids), closed PRs and dedupe all hold. The cursor (`mention_poll.cursor_at`)
  starts at the first poll, so comments from before are never answered; after a read it moves to the read's time
  minus 2 minutes (GitHub's lists lag a little; the overlap is deduped), never back, and the poll never looks more
  than 48 hours back. While the webhook is live the cursor follows its last delivery, so if the webhook stops, the
  poll picks up from there. A read that saw activity in its last 2 minutes reads again on the next tick
  (`mentionRecheck`). Comments the poll handed on are remembered for the process (`polledSeen`), so a refused one
  doesn't cost a permission check on every read.
- **Spreading and the rate limit**: both loops pause `interval / n` (±10% jitter, `staggerGaps`) after each
  repository they poll, instead of sending everything at once. `GH.roundTrip` hands every answer's
  `X-RateLimit-*` headers to `noteRate` (`ratelimit.go`, per resource: `core`, `graphql`), and the mentions query also
  asks for `rateLimit { limit remaining resetAt cost }`. `pollPaused` stops every poll while a resource has less
  than 20% of its limit left (until its reset), after `Retry-After`, and after a secondary-limit 403 or a 429
  (backoff from a minute, doubling to 30 minutes). It logs a pause once. Webhook work and people's actions aren't
  gated.

The clock, sleep and jitter are variables (`pollClock`, `pollSleep`, `pollJitter`) so tests run passes without
waiting. `GET /api/repos` serves `webhook_last_at`, `webhook_live` and `mention_poll_minutes` (`reposOut`), and
Settings → Repositories shows a line per repository from them. prism never needs admin rights: the app's webhook
is the only one, set through the app itself (below).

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
   pull_request_review, pull_request_review_comment, pull_request_review_thread, issue_comment, push. Never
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
(`appPermNotes`).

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
(`mayPost`: anyone signed in; approving stays an admin's, and applying never approves). Under `rvDecideMu`:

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
went every other file's imports are resolved again. It reads everything again when the graphed commit is gone (a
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
(`prompts/index.md`) gets the graph's facts (`graphFacts`). Settings: each repository's **Keep the index up to date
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
and keeps the top `maxLinks` (8); the graph itself may hold more (an admin's links: at most 32 a repository).
`relatedForAudience` still decides what a review may read: a public repository's review never reads a private one.
Settings → Repositories edits a repository's admin and learned edges as its **related repositories** (`links` in
`GET /api/repos`, `setLinks` on save); `RepoCfg.Links`, which held them before, is gone: `convertStoredLinks` moves
any links still in the stored settings into edges once at start and saves the settings without them.

**In a review.** `dependents` (`graph_query.go`) extracts the changed files at the PR's head and at its merge base,
finds the symbols the diff touches (lines added or removed inside them, or removed outright) and the interfaces it
changes or removes, and writes **Who depends on this change** into the review and verify prompts (at most 8,000
characters; all of it in `ctx/dependents.md`): for each symbol its callers in the repository (by name, from
`code_refs`), the functions it calls and, when exported, the files importing it; for each interface the code that
consumes it, or serves it, in this repository and in the other listed repositories, with `path:line` and whether the
two are linked. A public repository's review names no code of a private repository (or one GitHub won't say is
public). The repository chat's prompt gets the graph's facts and, for names the question mentions, where they are
defined and who calls them; the map chat's gets the interface and package edges with their evidence.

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
repository at a time (409 meanwhile); it counts as one of the three interactive model slots, and over the monthly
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
| `config` | One JSON value per key: `settings` (sign-in, members, repositories, tokens, the model provider and models), `claude_token`, the Anthropic and OpenAI API keys saved in Settings, `dream_state`, `links_seen`, `install_id` (this install's random id, sent with the anonymous stats: made once, when the database has none), `stats` (when the anonymous stats were last answered, and the newest release the answer named). Secrets are stored encrypted (AES-256-GCM, `secrets.go`) with prism's secret key (`PRISM_SECRET_KEY`, read once and removed from prism's environment, or `secret.key` in the data folder; never in the database): `enc:v2:…`, bound to the secret's name (its settings field or config key) so a ciphertext copied elsewhere doesn't decrypt; `enc:v1:…` (the first format, not bound) is still read. A secret stored in plain text (before encryption) or as `enc:v1:` is encrypted as `enc:v2:` at the next start. One that can't be decrypted (another key) reads as empty and its ciphertext is kept, unless an admin removes that integration |
| `sessions` | Signed-in browsers, by the SHA-256 of the cookie; expired rows are skipped and cleared at sign-in |
| `reviews` | One row per review: `card` (what lists show) and `doc` (the whole review) as JSON, and as columns what the list filters, counts and sorts on, written with them on every save: `repo`, `repo_name` (GitHub's spelling), `number`, `title`, `author`, `status`, `created_at`, `submitted`, `submitted_at`, `held` (waiting for a person), `stopped`, `risk`, the `verified`/`uncertain`/`refuted` counts, and `search`, a generated lower-case column of title, repository, `#number` and author that the list's search matches with `LIKE` |
| `review_events` | A review's progress feed, one row per event; only new events are inserted, and a finished review keeps its newest 2000 |
| `review_files` | Files a finished review keeps: `pr.diff`, `raw-review.json`, `verdicts.json`… |
| `messages` | Chat messages; `thread` is `review:<id>` (questions about a review), `repo:<owner/name>` (the learnings chat), `repochat:<owner/name>` (the repository chat) or `map` (the map chat) |
| `decisions` | Every decision on a finding, for Insights, the category priors and dreaming |
| `repo_docs` | Per-repository documents by `kind`: `rules`, `archive` (removed rules), `index` (what indexing found), `dream_last`, `dream_pending` |
| `rule_versions` | The rules before a dream or an import replaced them, with a `note` saying which ("Dreaming", "Imported from a.md"), so it can be undone. The newest 50 per repository are kept; a dream that keeps every rule saves none |
| `pull_requests` | Each reviewed PR's `state` (`open`, `merged`, `closed`, or `''` while unknown) with `closed_at`, `merged_at` and `checked_at` (`prstate.go`), when prism learned from it after it merged, its `base_ref`, and whether it merged into the main branch (`settled_at`, `into_main`, `learn_note`: `mainbranch.go`) |
| `held_learning` | Lessons and link evidence a pull request taught, held until it merges into the main branch: `status` held, asking (the PR's people are asked first), learned or dropped, with a `note` (`mainbranch.go`) |
| `lesson_asks` | One row per held lesson the PR's people are asked to confirm on GitHub: `state` (queued, posting, asking, admin, confirmed, rejected, skipped), prism's question (`comment_id`), `due_at`, and the lesson as asked now with the conversation on GitHub in `body` (`asks.go`) |
| `webhook_seen` | When a signed delivery of the GitHub App's webhook last named each listed repository (`owner/name`) (`poll.go`): a repository's webhook is live for 24 hours after it |
| `mention_poll` | The mentions poll's cursor per repository (`poll.go`): comments created before it are never asked about |
| `handled_comments` | Comments prism acted on as a mention or review command, by the key the webhook and the poll share (`mention:` / `review:` + repository + id), kept 30 days so a restart never answers one again |
| `spend` | Model spend by month (`spend.go`), for the monthly budget: estimated dollars, input and output tokens and runs, for every provider. For Claude Code the dollars are the CLI's list-price estimate (real spend only with an API key); for the APIs prism's price table (`prices.go`, overridable in `<data dir>/prices.json`); $0 for Ollama |
| `schedules` | One row per background job (`scheduler.go`): its settings when an admin changed them (`enabled`, `every_min`, `cron`, `tz`; NULL: the job's defaults) and `runs`, its last 20 runs as JSON, newest first. Dreaming's time and the code graph's "on merge" switch stay in `settings` |
| `eval_cases` | `prism eval` regression cases added from the learnings chat |
| `audit_log` | Who changed what (`audit.go`): settings, repositories, accounts, the GitHub App, Slack, integration tokens, schedules, learnings and lessons from a review, code graph builds, map edges, findings changed from the chat, posted reviews and sign-ins. `id`, `at`, `actor` (an email, `token link`, or `unknown` for a sign-in Google didn't verify), `action`, `target` and `detail` (JSON): `changed` names the settings fields the call's own writes changed (never a value; a concurrent write by someone else isn't included), `error` when the call failed after changing the settings. Failed sign-ins carry `reason`, `ip` (the peer address: a reverse proxy's own behind one) and `count`: failures from one address within a minute are one row. Kept 365 days |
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
every 10 minutes. Lists and "other reviews of this PR" (`reviewsOfPR`) are SQL queries, so memory stays flat however
many reviews there are, and so does the browser: it never reads the whole list.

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
  finding with `DISTINCT ON`, counted per category with `FILTER`).
- **Histories** (a review's chat and progress feed, the learnings and map chats) open on their newest page with
  "Show older" above it; an open chat polls with `?after=` for what is new (`pages.go`). Rule versions are a list,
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

## 7. Making changes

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
| Sticky comment | prism's one summary comment on a PR, edited in place; for the Action, it also shows the sequence diagram |
| Index | What prism wrote down about a repository: summary, modules, routes, calls |
