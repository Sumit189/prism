# Repositories, the code graph and the Map

What prism knows about the repositories it reviews: how they connect, who depends on a change, security advisories, the background jobs on the Schedules page, and the chats about a repository or the Map. Back to the [README](../README.md).


**Repositories** (Settings → Repositories): the repos prism reviews, each with automatic reviews, on-demand reviews,
a summary comment, following up on its comments, skip drafts, holding comments for a person, a depth and
**related repositories** with a note on what must stay in sync. When a repository is added, prism can **index** it:
it reads the code and writes down what lives there, its modules, what it exposes and which services it calls. That
description is what other reviews read about it, and the **Map** (Repositories → Map) shows every repository, its
links and the links indexing suggests. A reviewer of one side reads the other's checkout,
and a change that drifts from its counterpart is a finding citing both repos, posted on the PR: linking two repos
shows the related repo's code to whoever can read the PR. So a public repository's reviews never read a private
related repository (or one GitHub won't say is public), and a cross-repo finding the verifier couldn't confirm stays
in the app. With **keep learning** on, two
pull requests whose verified findings cross into another listed repo link the two automatically (marked *learned*).

- **Code graph**: prism reads every listed repository's main branch without a model (Go with its own parser, the
  other languages with careful patterns: TypeScript/JavaScript, Python, Java, Kotlin, Ruby, Rust, C#, PHP, plus
  proto, GraphQL, SQL and Prisma) and keeps its functions and who calls them (matched by name), its imports and the
  interfaces it shares: HTTP routes and calls, gRPC, GraphQL, topics, tables, config keys and packages. Reviews get a
  **Who depends on this change** block: callers of each changed function and the code in other listed repositories
  that consumes a changed route, service, topic or package, with `path:line`.
- **Kept current on merge**: when something merges into the main branch (webhook, or the watcher's check without
  one), prism updates the graph from the files that changed and refreshes the model-written description only when
  the change is significant (new or removed modules or interfaces, many files, or a description over 30 days old),
  saying why it did or didn't. Per repository: *Keep the index up to date on merge* (on by default); one switch turns
  it off for everything.
- **Repositories linked by real interfaces**: when one repository calls a route, service, topic or package another
  serves, the Map suggests a link with the evidence (`web: src/api/signup.ts:18 POST /v1/signup → auth:
  routes/signup.go:42`); an admin accepts or dismisses it, or lets a repository accept them automatically.
- **Security advisories**: when a pull request adds or upgrades a dependency, prism checks the new versions against
  [OSV.dev](https://osv.dev) (GitHub advisories, Go, PyPA, RustSec and more; Go, npm, PyPI, Maven, Cargo, RubyGems,
  Composer and NuGet lockfiles, the Go version in go.mod, and GitHub Actions in workflows) and raises each known
  vulnerability (CVE first) as a security finding, with the fixed version,
  the advisory and whether your code imports or calls the vulnerable package; upgrades that fix one are noted. The
  main branch is checked on every merge into it and on a schedule (daily at 03:00 by default; both switchable in
  Settings → Repositories or on the Schedules page): open advisories on each repository's page, a Slack message for new
  critical and high ones, and optionally a GitHub issue. Only package names and versions are sent; private registries
  and patterns are skipped, and one switch turns it off for air-gapped installs. `@<your app> advisories` on a PR lists them.
  Not covered: container images and OS packages; your own code's security is the model's review.

- **Schedules** (sidebar, `G C`): every background job prism runs in one place: the advisory scan, nightly
  dreaming, the pull request watcher, the mentions poll, lesson questions, the code graph's safety check, cleanup, and
  what runs on merge into main. Each shows when it runs ("Daily at 03:00 (Asia/Kolkata)", "Every 15 minutes",
  "On merge into main"), its last run with the outcome and its next run, and keeps its last 20 runs. An admin turns
  jobs on or off, runs one now, and sets when it runs: every N minutes, hourly, daily or weekly at a time, or a
  custom 5-field cron expression, in any IANA time zone (the server's by default), with the next runs shown before
  saving. Jobs prism needs (cleanup) are locked on. A job that would spend model usage over the budget, or poll
  GitHub while the rate limit is low, is recorded as skipped instead.

- **Map chat** (**Chat** on the Map): an admin explains how services connect ("web calls api for sign-up")
  or asks ("which of these talk to each other?"). prism reads the code of the repositories named (or of up to six)
  and proposes links with the evidence; each one is applied, with its note reworded if needed, only when an admin
  says so.
- **Chat with a repository** (**Chat** on a repository's page): anyone signed in asks about a listed
  repository's code ("where is authentication handled?"). prism reads its main branch (the default branch unless
  one is set in Settings → Repositories) read-only, and linked
  repositories when the question is about them, and answers with links to the lines it read. It can't change
  anything; a review rule it suggests goes to the learnings chat for an admin to apply.
