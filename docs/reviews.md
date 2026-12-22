# Reviews

What a prism review gives you, why its findings can be trusted, how to ask prism on GitHub, and how to measure a change to prism with `prism eval`. Back to the [README](../README.md). How it learns is in [learning.md](learning.md).


## Ask prism on GitHub

Mention prism's GitHub App in a comment on a pull request, in its conversation or in any review thread, and it
answers there. The call word is `@` and the app's name on GitHub (its slug), for an app named prismreview-app:
`@prismreview-app explain this comment better`, `@prismreview-app where is this used?`, `please fix this
@prismreview-app`. `@prismreview-app[bot]` works too, in any case. Settings → GitHub and the UI's hints show your
app's call word. It counts as its own word in the comment's text, not inside code, a `>` quote, an email address or a
longer name (`@prismreview-apps`). Before the app exists, nothing calls prism. prism reads the PR's code, the thread and its own review before
answering, and reacts with eyes when it starts. Only people with write access get an answer, one question at a time per
PR, in repositories with on-demand reviews on (within about 5 minutes when the repository has no webhook: see [Webhook or polling](setup.md#webhook-or-polling)); the monthly budget (a usage limit on a subscription) applies. `@<your app> review [quick|standard]` in the
conversation starts a review. Asked to change code ("please fix this", "work on this"), prism makes the change in a checkout of its own
and replies with it as a suggestion or a diff. An admin can turn on **Let prism push changes** for a repository
(Settings → Repositories, off by default; the app then needs Contents: Read and write): prism then commits the change as the app's bot and pushes it to the PR branch with a normal push, and replies with the
commit. On a merged or closed pull request prism still answers questions, but doesn't change its code, and
`@<your app> review` gets a reply that the PR is closed instead of a review. It never pushes to a fork or to a protected branch (branch protection or a ruleset), never changes anything
under `.github/`, CI and ownership files (`CODEOWNERS`, `action.yml`, `.circleci/`, `Jenkinsfile` and the like),
symbolic links or binary files, pushes at most 20 files and 400 changed lines, and doesn't push when the branch moved
while it worked. The run that edits sees only what people with write access wrote (the PR's title and description only when its
author has it), and none of prism's earlier replies unless prism knows that reply, and its latest review, were
written from such text alone (it notes this when it answers, in memory, so after a restart earlier replies are left
out). prism doesn't run the tests: CI does. Code changes need the Claude Code provider (it edits with `--restricted`);
with the API providers and Ollama prism still answers, and says the change is yours to apply: their runs get read,
search and list tools only.

## What you get

- **Overview**: summary, risk, a per-file walkthrough, findings by severity with their verification status, a "needs a human" list, the repo checklist and questions for the author.
- **Visual explainer**: before/after "projections" of the parts of the system the PR touches, inspired by
  [GitHub Next Projections](https://githubnext.com/projects/projections/).
  - Graphs for flow/architecture, data model and API surface.
  - Diff, Before, After and Animated step-by-step playback.
  - A summary bar where each count is a filter, a details panel, and a Mermaid sequence diagram of the changed flow.
- **Guide a review in chat** (**Chat** in a review's header opens it beside the review; "Ask about this" on a
  finding starts there): ask anything about the pull request, or tell prism where its review is wrong or what it
  assumed. It reads the code again and, when you're right, proposes to withdraw or correct the finding (on GitHub
  too, if it was posted: a reply saying it was wrong, or an edit of its comment), add one it missed, or run the
  review again with your notes; when the code shows otherwise it says so with the lines. Nothing changes until
  someone who can post the review applies it, each correction is a lesson held until the pull request merges into
  the main branch, and the whole team sees the same conversation.
- **One chat sidebar**: every chat (a review, a repository, the Map, the Learnings page) opens in the same
  right-hand sidebar, from **Chat** at the end of the page's header or with `C`. The page stays beside it on a wide
  screen; it is remembered open or closed, and as wide as you dragged it, on every page.
- **Review tab**: the findings **One by one** or as a **List** (a card each on one page; your choice is remembered).
  Switching keeps the finding you were on, and the page stays put when it is drawn again (a sync, a posted comment, a
  change from the chat). A review prism posts, or one of a closed pull request, opens on its outcome and is
  read-only: no Include boxes, each finding says Posted, Not posted or "In the review summary" (only findings the
  summary really carries). Keys: `←` `→` move, `P` post, `S` skip, `E` edit, `D` Bypass, `J` `K` from card to card;
  `?` lists them all.
- **Files**: a diff viewer with findings inline. A file over 1,500 diff lines, and every file once 5,000 lines are shown, starts collapsed and loads when opened.
- **Posted by itself**: nobody presses Submit. When a review finishes, prism posts its verified findings on the PR,
  as prism's GitHub App (`<app>[bot]`), or settles the review with the reason when there is
  nothing new to post (its comments are already there, or a newer review of the PR posts instead). A review with
  nothing new still says so on the PR, with both diagrams (or why there are none): prism posts that once per PR and
  edits the same post on every later push or re-run; with the summary comment on, that comment says it instead.
  The review page
  then shows each comment's conversation and what prism did in it. An admin can turn automatic posting off
  (Settings → Model provider) or hold one repository's comments; then, or when prism's own post fails, a person
  posts from the app, choosing and editing comments. That post goes out as prism's account too, so only an admin
  can make it an approval or a request for changes; members post comments.
- **Pull request state**: every review shows whether its pull request is **Open**, **Merged** or **Closed**, and the
  Reviews page has a **Closed** tab for reviews of merged and closed PRs (they leave Waiting to post, Running, Posted
  and Failed). A review of a merged or closed PR is never posted, by prism or by a person; one still running stops
  instead of spending more model usage. Nothing is deleted: a closed PR's unposted review comes back to Waiting to
  post when the PR is reopened. prism learns the state from the webhook, from a light 15-minute poll when there is no
  live webhook, and right before posting ([guide](guide.md#when-a-pull-request-closes-or-merges)).
- **Large histories**: the Reviews page loads 50 reviews at a time (**Load more**), and its tabs, counts, repository
  and risk filters and search (title, repository, PR number, author) are answered by the database, so it stays quick
  with tens of thousands of reviews. Long chats and a review's activity log open on their newest messages with
  **Show older**.
- **Models and budget**: an admin picks the provider, the main and fast models and can set a monthly budget; at the
  budget, automatic work stops until next month or until the budget is raised (Settings → Model provider); an automatic
review that arrives meanwhile waits, paused, and starts by itself then. Every run records its tokens and an
  estimated cost. For Claude Code the dollars are the CLI's list-price estimate: real spend with an Anthropic API key,
  but on a Claude subscription only a measure of usage (the app then calls it a "usage limit" and shows the 5-hour
  window), not a bill. For the Anthropic and OpenAI APIs prism estimates the cost from a price table (built in,
  overridable in `<data dir>/prices.json`); Ollama costs nothing. Settings shows this month's tokens and estimated
  cost.
- **A status on the PR**: listed repositories get a `prism` commit status with the verified counts and a link. It
  passes by default; a repository can fail it on verified high findings so branch protection can require it. A high
  found again on a later push still fails it until it is fixed, or someone with write access resolves its thread or
  convinces prism (the PR's author resolving it, without write access, doesn't count, and neither does prism agreeing
  in a thread where anyone without write access argued, even if a maintainer replied last).

## Why it's trustworthy

1. **Every finding is verified.** A second, independent model run is told to refute each finding against the code. It
   can use another provider and model than the reviewer (a second opinion from another model family).
   - Refuted findings are shown struck through and are never posted.
   - Findings it can't settle are marked uncertain and stay in the app.
   - When the harm depends on something outside the repository, such as a library's behaviour, the finding is posted
     only if the verifier still confirms it. Otherwise it is marked uncertain.
   - Only verified findings are posted, every one of them, and never the same one twice.
2. **Deterministic gates.** Code, not the model, checks that each inline comment lands on a line GitHub accepts. Low-confidence nits are skipped, and so are security findings that only wish for a rate limit or guess at a denial of
   service. Other medium/high findings on code the PR changes are always verified. The stats strip counts every drop.
3. **The PR can't attack your machine.** The agent only gets `Read`/`Grep`/`Glob` (and `LS` on the API providers), confined to a per-review worktree.
   - It gets no shell and no network. With the API providers and Ollama the tools are prism's own: paths are resolved
     through symlinks and anything outside the run's directories (`..`, absolute paths, links pointing out) is refused,
     reads and results are size-limited, and binary files are not read.
   - With Claude Code it gets no project `.claude/` settings, hooks or MCP, and every run uses `--restricted`, so your own `~/.claude` permission rules can't widen what it reads. With an older Claude Code that lacks it, prism logs a warning and won't edit files.
   - GitHub tokens and prism's database URL are stripped from its environment.
   - Repo rules are read from the base branch, so a PR can't rewrite the rules it's reviewed against.
4. **Auditable.** The database keeps each review's diff and raw model output (`review_files`); every run's transcript (`run-*.jsonl`) stays in `~/.prism/reviews/<id>/` on the machine that ran it, whatever the provider.

## Measuring changes: `prism eval`

```sh
./prism eval -cases testdata/eval/cases          # replay saved reviews offline and score them
./prism eval -out new.json -compare old.json      # exits 1 if high-severity recall dropped
./prism eval -from-decisions prism/api            # draft cases from your posted and dismissed findings
```

A case is `DIR/<name>/case.json`. It points at a saved review dir and lists the issues the review should find
(`must_find: true`) or should keep quiet about (`must_find: false`). Replay sends the saved review output and verdicts
back through prism's merge, gates and ranking. It never calls the model or GitHub, so you can measure a gate change for
free. It can only lose findings, never find new ones. Reviews made before verdicts.json existed fall back to their
final statuses, and the report marks them as lossy.

`-live -yes` is the exception: it **calls the model** you configured (on a Claude subscription it uses its usage; with an API key it is billed). It re-runs each
case's PR at its recorded head through the full pipeline. It prints a usage estimate first and does nothing without
`-yes`. Live runs are not
deterministic, so run each case at least twice before you trust a difference.

Each review also records its model runs (provider, model, turns, time, tokens, estimated cost) in `review.json` (`runs`, `timings`).
The footer of the review page shows the total.
