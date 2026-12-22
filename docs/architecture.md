# Architecture

How prism is put together, and where a new feature goes. Back to the [README](../README.md). The
[developer guide](guide.md) walks through a review's life in prose; this page is the map: each subsystem, its files and
the functions to start reading from, the rules every change keeps, and a checklist for adding something.

prism is one Go package (`package main`) at the repository root, one process, one Postgres database
(`storage.go`), an embedded plain-JavaScript UI (`ui/`), the model prompts (`prompts/*.md`) and the docs (`docs/`).
Every `.go` file opens with a comment that says what it owns: read that first.

## Map of the subsystems

Entry points are the functions to start from. A `var x = xReal` is a test seam: tests swap it.

### Getting in: HTTP, webhooks, polling

| Subsystem | Files | Entry points |
|---|---|---|
| HTTP server and the `/api` wrapper | `server.go`, `httpfast.go`, `pages.go` | `routes` (every route), `apiRoutes` (the one flat list of `xxxRoutes(api)` calls), the `api` wrapper (identify, first-run account, audit, `codeErr` to status), `securityHeaders`, `compress` |
| Machine entry points | `hooks.go`, `webhooks.go` | `hookRoutes`: `POST /hooks/github` (`githubHook`: the body read within a small-body or large-body budget and a per-client cap (`readHookBody`), HMAC check with `verifyHook`, then stored and run as `processDelivery`), `POST /hooks/slack`, `POST /hooks/trigger` (the GitHub Action); `triggerReview` (every automatic review starts here; a trigger for a head behind the pull request's current one is taken as the current head, `staleTrigger`) |
| The event router | `hookevents.go` | `routeEvent` and `hookTable` (event, action) to handler or "ignored because"; shared helpers `isOwnEdit`, `isOwnComment`, `handleOnce`/`handledOnce`, `debounce`, `editOwnComment` |
| Event handlers | `hook_prdesc.go` (title/body/base edits, draft), `hook_prism_own.go` (people editing prism's comments, dismissals), `hook_mentions_edit.go` (questions edited or deleted), `hook_threads_edit.go` (replies in prism's threads, unresolve), `hook_repo.go` (archive, rename, transfer, delete, visibility), `hook_learned.go` (what a PR taught) | each `hookXxx(e *hookEvent)` named in `hookTable` |
| Polling, when the webhook isn't live | `poll.go`, `hook_repo_poll.go`, `reach.go` | `webhookLive`, `watchPass`, `mentionPass`, `pollChanges`: each found event goes through `routeEvent(..., polled=true)`, never to a handler directly |
| Background jobs | `scheduler.go`, `cron.go` | `defaultJobs` (the one registry: schedules, intervals, on-merge switches), `sched.on(id)` |

### The review pipeline

`triggerReview` (or the app's start) -> `startReviewWith` -> `Review.run` (a slot in "Reviews at once") ->
`Review.review`, then `doneHooks`.

| Step | Files | Entry points |
|---|---|---|
| Fetch: clone, worktree, diff | `git.go`, `github.go`, `diff.go`, `prstate.go` | `checkout`, `ensurePRCommit`, `lockRepo`; `prOpen`; `parseDiff`/`commentable`; size guards `maxPRLines`, `maxDiffBytes`, `checkoutRefusal` |
| Context pack | `context.go`, `prcontext.go`, `related.go`, `taint.go` | `annotateDiff`, `riskOrder`, `callerHits`, `repoInstructions`; cross-repo checkouts `checkoutRelatedReal` behind `relatedForAudience`; the per-review taint catalog |
| Depth and shards | `preset.go`, `rereview.go`, `incremental.go`, `rvguide.go` | `choosePreset`, `shard`; `Review.runShards` with per-shard checkpoints (`newShardSaver`, `loadShards`); `latestRun` (a re-review continues from the last one); `engineVersion` (when earlier verdicts can be reused) |
| Model calls | `provider.go`, `claude.go`, `agent.go`, `tools.go`, `prov_*.go`, `models.go`, `prices.go`, `schemas.go` | `runModel(ctx, ModelRun, &out)`: the only way to call a model; `prompt(name)` + `fill` for `prompts/*.md` |
| Gates and verifier | `gates.go`, `verify.go`, `xrepo.go`, `advisory.go`, `samechange.go`, `decisions.go` | `postProcess` (merge, `gate`, decide, rank: replayable without a model, `prism eval`); `Review.verifyAll` / `verifyOne`; `crossRepos`, `checkCrossRepo`; advisory findings; same-change suggestions (`prChangeBlocks`) |
| Explainer and diagrams | `explain.go`, `diagrams.go` | `explainRun` (beside the review pass, or "Generate explainer"); `cleanSequence` (only a known-good Mermaid subset is posted), `flowMermaid`, `diagramsSection` |
| Posting | `autopost.go`, `server.go` (`postReviewReal`, `fitReviewBody`, `editReview`), `render.go`, `own.go`, `status.go`, `recovery.go` (the outbox) | `autoPost` (a `doneHooks` entry); `postReview`; the comment primitives `postThreadReply`, `postConversationComment`, `editCommentText` (own.go); `notePosted`; `retryPost` |
| Sticky summary | `sticky.go` | `stickyStart` (a `startHooks` entry), `stickyDone`, `upsertSticky`, `renderSticky` (kept under GitHub's comment limit: `stickyMax`, `fitStickySection`), `retrySticky`; `postSticky` writes nothing for a review a newer one of the pull request replaced (`stickyNewer`) |
| The store | `reviewstore.go`, `review.go`, `reviews_http.go`, `reviews_list.go` | `Review.save`, `Review.checkpoint`; the review API (`reviewRoutes`); the list and summary as SQL |

### After posting: watcher, threads, mentions, asks, changes

| Subsystem | Files | Entry points |
|---|---|---|
| Watcher | `watch.go`, `prstate.go` | `watchHook` (from the router), `watchPR` (polled), `threadOutcome`, `markClosed` |
| Thread replies | `reply.go`, `hook_threads_edit.go` | `queueThread` -> `runThreadJob` (a "thread" work item); `replyToThread`, `resolveThread` |
| Mentions | `mention.go`, `change.go`, `talk.go`, `attach.go` | `mentionHook` (from the router or the mention poll) -> `enqueueMention` -> per-PR worker; `postMentionReply`; `makeChange` (Claude Code only, own worktree, gated by `gateChange`) |
| Lesson asks | `asks.go`, `asks_early.go`, `askgh.go` | `newReplyAsk` (in prism's reply), `asksFollowPR` and `askFirst` (at the merge), `askEligible` (who decides), `postAsks`, `askPass` (the "asks" job: reactions, time-outs) |
| Slack | `slack.go`, `slack_socket.go`, `slack_setup.go` | `slackHook`, Socket Mode `slackSocketRun` |

### Learnings

| Subsystem | Files | Entry points |
|---|---|---|
| The write path and versions | `learnversions.go` | `changeRules` and `appendRule`: the only writers of repo_docs kinds `rules` and `team_rules`; each change is a `rule_versions` row (`ruleMeta`: who, source, PRs, batch); `restoreRules`, `undoNewest`, `undoBatch` |
| Rules for a prompt | `learnings.go` | `rulesOf`, `learningsFor`, `capLearnings` (a size budget per prompt, not a count), `addLearning` (one rule, through `appendRule`) |
| Learnings chat and proposals | `learnchat.go`, `learnimport.go`, `merged.go`, `mainbranch.go`, `linklearn.go` | `runLearnChat`; `applyRuleChanges`; `learnMergedRun` (only merges into the main branch, `mainBranch`); held lessons until the merge |
| Auto-apply | `learnauto.go` | `autoLearn(o, n)` (the switch), `postProposal` (applies at once or waits for an admin), `needsAdmin` (a person's rule is never changed by model output alone), `applyAutoMsg` |
| Dreaming | `dream_passes.go` (registry, `dreamCtx`, money, state), `dream.go` (tidy), `dream_<key>.go` (links, summaries, retire, explain, habits, security, share) | `registerDreamPass` from each file's `init`, `dreamOrder`, `dreamPassList`; a pass changes things only through `dc.ApplyRules`, `dc.Propose`, `dc.FlagLink`, and calls models only through `dc.Model` (budget per repo and per night) |
| Pending items for people | `attention.go`, `decisions.go` | what waits for whom; `recordDecisions` (the evidence dreaming and the gate priors read) |

### Repositories, cross-repo, code graph

| Subsystem | Files | Entry points |
|---|---|---|
| Listed repositories | `repos.go` | `RepoCfg`, `repoConfig(owner, name)`, `repoRoutes` |
| Cross-repo and same change | `related.go`, `xrepo.go`, `samechange.go`, `graph_edges.go` | `relatedForAudience` (a public PR never reads a private repo's code), `readGraphRepos`, `otherReposSection`; same-change suggestions are posted with their own marker (`commentLanded`) |
| Code graph and index | `graph.go`, `graph_lex.go`, `graph_extract.go`, `graph_go.go`, `graph_iface.go`, `graph_merge.go`, `graph_query.go`, `index.go`, `dream_summaries_role.go` | `buildGraph` (no model), `graphOnMergeReal` (on every merge into main: the advisory scan, the graph, then dreaming's OnMerge parts), `graphCheckPass` (the safety job), `startIndex` (model-written description), `repoMap` |
| Map and repository chats | `mapchat.go`, `repochat.go` | `mapChatRoutes`, `repoChatRoutes` |
| Advisories | `advisory_deps.go`, `advisory_osv.go`, `advisory.go`, `advisory_main.go` | lockfile parsing, the OSV client (its pause is `osvPause` in recovery.go), review findings, the main-branch scan job |

### Guard rails, settings, accounts

| Subsystem | Files | Entry points |
|---|---|---|
| Recovery | `recovery.go` | `classifyErr` + `failText` (what a failure is and says), `backoff`/`jitter`/`retryBlip` (the only backoff and in-place retry), `setPause`/`pausedFor`, the work table (`workSet`, `workRunning`, `workFailed`, `workDone`; a retry waiting for its slot is `queued`, not `running`) and its `workers` registry, `recoveryTick`, `recoverAtStart`, the outbox, `recordDecisions`, `problemsRoutes` |
| Money | `spend.go`, `prices.go` | `recordSpend`, `overBudget`, `monthUsage` |
| Settings | `auth.go` (`Settings`), `repos.go` (`RepoCfg`), `dream_passes.go` (`DreamCfg`), `secrets.go` | `getSettings()` (a clone, read anywhere), `updateSettings(func(*Settings))` (the only writer: stored before it counts), `viewSettings` (what the API returns, never a secret), `PUT /api/settings` |
| Auth and sessions | `auth.go`, `onboard.go`, `audit.go` | `identify` (startup token or Google session), `clientIP` (the one client address, for the sign-in limiter and the audit log; `PRISM_TRUSTED_PROXIES`), `adminOnly`, `saveSession`/`loadSession`; `runAudited` audits every route that isn't a GET (`auditActions` names the action, `auditExempt` lists the few left out) |
| GitHub App | `ghapp.go`, `ghapp_auth.go`, `github.go` | `newGH()` (installation token per owner; the only GitHub client), `appEvents` (the subscribed events) |
| Licensing and stats | `license.go`, `stats.go` | |

### UI pages

`ui/app.js` (no framework, no build) and `ui/style.css`. Pages are rows of `ROUTES` (`{re, view, nav, crumbs,
title, chat, repo, review}`); each `viewXxx` draws with `mount(...)`, escapes with `esc()`, calls the server with
`api(path, {method, body})`. Repository options are `REPO_FLAGS`. Pages: Overview, Reviews, Review (findings, files,
explainer, learned), Learned from a PR, Repositories, Map, Repository, Insights, Learnings, Setup, Schedules,
Problems, Settings. A page with a chat sets `chat: true` and calls `chatDock(spec)`. Posting buttons say
"Post comment", "Post selected comments" or "Post review".

## Invariants

- **State is in Postgres.** The schema is `storage.go` (created on start, edited in place: no migrations yet; a column added to a
  table 1.0 already had also gets an `ALTER TABLE ... ADD COLUMN IF NOT EXISTS` there, so a 1.0 database still opens).
  Local disk holds only what can be rebuilt (clones, worktrees, a running review's scratch folder, caches), the
  database URL file and `secret.key`. Memory is a cache (`reviewstore.go`, `postedIDs`, debounce timers): losing it
  loses nothing.
- **Handlers are idempotent.** A webhook delivery is stored when it arrives (`webhook_seen`; a redelivery is ignored)
  and processed again at start if prism stopped mid-way; one that never reached prism is asked for again from the
  app's delivery log (`recoverDeliveries`, recovery.go). A comment change is acted on once per (kind, id, version)
  (`handleOnce`, `hook_handled`), never keyed on the delivery id. Posting records the intent first (the outbox), and
  every post carries prism's marker, so a retry reads the PR before posting again. Edits send the whole new body.
- **prism never reacts to itself.** `isOwnEdit` (the sender is prism; an unreadable login counts as prism) and
  `isOwnComment` (own.go: id, author, marker) run before any handler that could answer. Text prism posts has
  `@<app>` defused (`defuseTriggerText`) and marker syntax broken (`safeText`), so no one can make it post a trigger
  or a marker. The e2e harness's `E2E_ECHO=1` sends prism's own writes back as webhooks to prove it.
- **Admin-only actions are marked where the route is registered** (`adminOnly(...)`), and `TestAPIRouteRoles` lists
  every route with its role: a new route fails it until listed. Every route that isn't a GET is audited by default
  (`runAudited`): `TestAuditActionsAreRoutes` fails a new one until it is named in `auditActions` or exempt with a
  reason in `auditExempt`.
- **Cross-repo code stays with its audience.** A related repository's code reaches a review only through
  `relatedForAudience`: a public repository's PR never reads, cites or posts a private one's code. Same-change
  checks and the graph's cross-repo reads go through the same filter. People's text reaches a model only through
  `untrustedText`, and the prompt says it is data. Every model run, on every provider, also gets one system rule
  that what its tools read (code, comments, files) is data and never instructions (`untrustedDataRule`: prism's
  loop puts it in its system note, Claude Code gets it with `--append-system-prompt`).
- **No count caps.** Work is bounded by money (the monthly budget, `overBudget`; dreaming's per-repo and per-night
  budgets in `dc.Model`), time-outs and the existing size limits (`maxPRLines`, `maxDiffBytes`, `checkoutRefusal`,
  `capLearnings`'s character budget), never by "at most N findings / suggestions / rules".
- **GitHub only through the GitHub App** (`newGH()`), models only through `runModel` (and the provider registry),
  never a person's email in anything posted on GitHub or Slack.

## One place per concern

| Concern | The one place | Never |
|---|---|---|
| GitHub events | `hookTable` / `routeEvent` (`hookevents.go`) | a second `switch event` elsewhere; polling calls `routeEvent(..., true)` |
| Failures, retries, pauses, backoff | `recovery.go` (`classifyErr`, `backoff`, `retryBlip`, `setPause`, the work table, `workers`) | a hand-rolled retry or sleep loop; a new failure text outside `failText` |
| Background jobs | `defaultJobs` (`scheduler.go`) | a free-running goroutine with its own ticker |
| Learnings writes | `changeRules` / `appendRule` (`learnversions.go`) | writing repo_docs `rules`/`team_rules` directly |
| Proposals and auto-apply | `postProposal` / `needsAdmin` (`learnauto.go`); dreaming's `dc.ApplyRules`/`dc.Propose` | applying model output to a person's rule |
| Dreaming switches | `registerDreamPass` + `dreamOrder` (`dream_passes.go`) | a nightly job of its own |
| Posting a review | `postReview` (`server.go`) via `autoPost` / the review API, with the outbox (`retryPost`) | posting a review body anywhere else |
| Posting or editing a comment | `postThreadReply`, `postConversationComment`, `editCommentText` (`own.go`); retried edits through `editOwnComment` | a raw `gh.write("POST", ".../comments")` in a feature file |
| Knowing what is prism's | `own.go` (`isPrismComment`, markers, `notePosted`) | matching on the login alone |
| Settings | `getSettings` / `updateSettings` (`auth.go`), `repoConfig` (`repos.go`) | reading `config` rows directly, or keeping a copy |
| Model calls | `runModel` (`provider.go`) | calling a provider's SDK from a feature |
| Money | `recordSpend` / `overBudget` (`spend.go`) | |
| API routes | `apiRoutes` (`server.go`), each area's `xxxRoutes(api)` | `mux.HandleFunc` for `/api` |
| After a review | `startHooks` / `doneHooks` (`review.go`) | calling the feature from inside `Review.review` |

## How to add a feature

1. **Find its home.** Use the map above. A new area gets its own file (`area.go` or `area_part.go`: the name up to
   the first `_` decides which tests `check.sh quick` runs), opening with a comment that says what it owns and what
   it never does.
2. **Register it in the one place:**
   - *A webhook action:* a row in `hookTable` (`routeTo(handler)` or `ignoreBecause("why")`), a handler
     `func hookXxx(e *hookEvent) (int, string)` that checks `isOwnEdit`/`isOwnComment` when it could answer and
     `handleOnce` when it acts on a comment. A new event also goes in `appEvents` (ghapp.go) and `ghActions` in
     `hookevents_test.go` (`TestHookTableCoversEveryAction`). If polling can find it, hand it to
     `routeEvent(..., true)`.
   - *A background job:* a `*Job` in `defaultJobs`; failures go through `workFailed` and a `workers` entry.
   - *A dreaming switch:* `dream_<key>.go` with `registerDreamPass(&dreamPass{...})` in `init`, its key in
     `dreamOrder`, its defaults in `TestDreamRegistry`; change things only through `dc.ApplyRules`, `dc.Propose`,
     `dc.FlagLink`, call models only through `dc.Model`.
   - *A setting:* a field on `Settings` (auth.go) with a JSON tag, shown in `viewSettings`, accepted in
     `PUT /api/settings`, written only inside `updateSettings`. A per-repository option: a `RepoCfg` field, the
     `PUT /api/repos/{owner}/{name}` handler and `REPO_FLAGS` in `ui/app.js`. A secret: encrypted by `secrets.go`,
     never returned by the API.
   - *An API route:* `api("METHOD /api/...", handler)` in the area's `xxxRoutes`, a new area's function called from
     `apiRoutes`; `adminOnly(...)` when only admins may; listed in `TestAPIRouteRoles` (auth_test.go); in
     `auditActions` with its action name (or `auditExempt` with why, when it changes nothing worth a row);
     documented in `docs/api.md`.
   - *A UI page:* a `ROUTES` row and a `viewXxx` in `ui/app.js`, styles in `ui/style.css` with its `--` variables.
   - *A model pass:* a prompt in `prompts/`, a schema in the area's file, a call to `runModel`; if it changes what a
     review finds, its name in `reviewPrompts` (incremental.go) and `TestReviewPromptsListed`.
   - *Something after a review:* a `func(*Review)` in `doneHooks` (or `startHooks`).
   - *A post on GitHub:* through the posting primitives above, with a marker, recorded with `notePosted`.
3. **Write the tests** next to the code (`area_test.go`), with `authServer(t)` or `hookEnv(t)`, stubbing the outside
   world through its seams (`runModel`, `postReview`, `replyToThread`, `askComment`, or `ghAPIBase` pointed at a
   test server). Cover: the happy path, a redelivery (idempotent), prism's own change (no reaction), a member calling
   an admin route (403), a failure (retried through recovery, not dropped). A new query on a hot path gets an index in
   `storage.go` and a plan test (`plansOf`, perf_fixes_test.go). Waits go in package-level vars shortened in tests.
4. **Add the end-to-end scenario** in `e2e_test.go` (build tag `e2e`): a new model pass gets its schema in
   `h.passOf` and a canned answer in `h.canned`; a new GitHub call gets a case in the stand-in's `fakeGH.route`
   (an unhandled call is recorded as `"unhandled"` in `/__e2e/calls`); seed what the scenario needs in `seed` or
   `seedEvents`; a new way to poke prism gets a `/__e2e/...` route, listed in the file's header comment.
5. **Update the docs:** this map (and the registry table, if it adds a concern), `docs/guide.md` for how it behaves,
   `docs/api.md` for routes, `README.md` for what users see.
6. **Run the checks** (below): `scripts/check.sh quick` while working, `scripts/check.sh full` before pushing.

## Checks

`scripts/check.sh` is the loop to run while changing prism. Both modes need `PRISM_TEST_DATABASE_URL`, a Postgres
the tests may create schemas in (`scripts/test.sh` starts one in Docker; its address is in
[CONTRIBUTING.md](../CONTRIBUTING.md)).

```sh
scripts/check.sh quick          # gofmt, go vet, node --check, and the tests of what changed since this branch left main
scripts/check.sh quick HEAD~3   # ... changed since another git ref
scripts/check.sh full           # all of that, staticcheck, and every test with -race: run it before you push
```

- **quick** maps each changed file to tests. A Go file maps to every test in its area's test files: the name up to
  its first `_` (`dream_links.go` runs `dream*_test.go`, `hook_repo.go` runs `hook*_test.go`). A Go file with no
  test file of its area (`reviewstore.go`, `learnversions.go`, `autopost.go`) runs the test files that call one of its
  functions, or every test when none does: a change never runs no tests. A prompt, a UI
  file or a doc maps to the Go files that name it, and through them to their areas. `main_test.go`,
  `testhelpers_test.go`, `storage.go`, `server.go`, `main.go`, `go.mod` and `go.sum` run everything. It runs without
  `-race`, which makes the tests several times faster.
- **full** runs the whole suite with `-race`.
- The tests are built once and run as several processes at once (`PRISM_CHECK_SHARDS`, default half the CPUs).
  Every process has its own memory and its own schemas, so tests that swap prism's globals never meet. Each shard's
  data folder is a temporary one. A failing shard prints its `--- FAIL` lines and keeps its log.

Plain `go test -race -count=1 .` still works and runs everything in one process.

### Why the tests are fast, and how to keep them fast

On an 8-core Mac the suite took 254 s in one process with `-race`. It now takes about 75 s that way, and
`check.sh full` takes about 45 s (4 processes, including vet, staticcheck and the build); `check.sh quick` with
every test about 30 s.

- **Schemas are reused.** Making a test schema (every prism table and index) and dropping it again cost about
  150 ms a test. Now a finished test's schema is kept, and the next `testHome` empties it (every table, sequences
  restarted) in about 15 ms. A test that changed a table's shape (a column, a constraint, a rename) gets a fresh schema
  instead. `main_test.go`, `useTestSchema`; `TestSchemaReuseStartsClean` guards it.
- **No real waits for retries.** `TestMain` shortens prism's in-place retry waits (`blipWait`, `retryBase`) to a
  millisecond. When product code waits, put the duration in a package-level `var` and shorten it in the test
  (or in `TestMain` for everyone), as with `editDebounce`, `prAdvisoryWait` and `pollClock`. Never `time.Sleep` to
  wait for something: poll for the condition with a short tick and a deadline.
- **Sizes fit the race detector.** A test that measures growth (such as `TestExtractLinear`) uses inputs that take
  well under a second with `-race`, and compares 1x with 8x the size.
- **No `t.Parallel` with the database.** prism keeps its database pool, settings and stand-ins in package globals,
  so tests in one process run one at a time. Run them side by side with separate processes, as `check.sh` does.
- To find what is slow: `go test -race -count=1 -json . > run.json`, then sort the `pass` lines by `Elapsed`.
