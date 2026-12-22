# Set up prism

How to install prism, connect it to a database, GitHub and a model, and run it for yourself or for a team. Back to the [README](../README.md). The model providers are in [models.md](models.md); what a review does is in [reviews.md](reviews.md).


## Install

You need `git`, a GitHub account that can create a GitHub App (see [GitHub access](#github-access); the setup does it), and one
model provider:

| Provider | What it needs |
| --- | --- |
| Claude Code (the default) | [Claude Code](https://docs.claude.com/claude-code) installed and signed in (`claude`), or a token from `claude setup-token` |
| Anthropic API | an API key: `ANTHROPIC_API_KEY`, or paste it in Settings |
| OpenAI | an API key: `OPENAI_API_KEY`; `OPENAI_BASE_URL` points it at any OpenAI-compatible endpoint |
| Ollama | a running Ollama (`OLLAMA_HOST`, default `http://127.0.0.1:11434`) with a pulled model that supports tool calling |
| LiteLLM | a running [LiteLLM proxy](https://docs.litellm.ai) (`LITELLM_BASE_URL`, default `http://localhost:4000`; key `LITELLM_API_KEY` if it has auth) with models that support function calling |

Pick it in onboarding (the **Model** step) or in Settings → Model provider, or start prism with `-provider` /
`PRISM_PROVIDER`.

**Free, with a local model.** No model bill is needed: run an open model in Ollama on your own
machine. Pick one that supports tool calling and fits your memory (`gpt-oss:20b` on 16 GB, `qwen3-coder:30b` or
`devstral:24b` with 32 GB or more), use it for both the main and the fast model so only one stays loaded, and keep
posting on hold for the first few reviews:

```sh
ollama pull gpt-oss:20b
PRISM_PROVIDER=ollama PRISM_MODEL=gpt-oss:20b PRISM_FAST_MODEL=gpt-oss:20b ./prism
```

Ollama models whose names end in `cloud` run on Ollama's servers, not yours. Expect a local model to be slower and to
find less than a large hosted one. Step by step, with Docker: https://prismreview.dev/docs/free-local-model

**Download.** Prebuilt binaries are on https://github.com/Sumit189/prism/releases: a `.tar.gz` for macOS (darwin)
and Linux, each for amd64 and arm64, plus `SHA256SUMS`.

| Machine | File |
| --- | --- |
| Mac, Apple silicon (M1 and later) | `prism-<version>-darwin-arm64.tar.gz` |
| Mac, Intel | `prism-<version>-darwin-amd64.tar.gz` |
| Ubuntu / Linux, x86_64 | `prism-<version>-linux-amd64.tar.gz` |
| Ubuntu / Linux, arm64 (aarch64) | `prism-<version>-linux-arm64.tar.gz` |

Not sure which? `uname -m` prints `arm64`/`aarch64` or `x86_64`.

```sh
shasum -a 256 -c SHA256SUMS --ignore-missing     # Ubuntu: sha256sum -c SHA256SUMS --ignore-missing
tar -xzf prism-<version>-darwin-arm64.tar.gz && cd prism-<version>-darwin-arm64
xattr -d com.apple.quarantine prism              # macOS: clear the browser's quarantine flag once
```

Or build it yourself with Go: `go build -o prism .`

```sh
./prism                    # opens http://127.0.0.1:4517: onboarding asks for the database, then your account
./prism -db postgres://prism:secret@db.example.com:5432/prism   # or give the database here
./prism https://github.com/prism/api/pull/42   # open and start reviewing
```

Flags: `-db <postgres URL>` (remembered after the first run), `-port 4517`, `-host 127.0.0.1` (`0.0.0.0` lets
teammates reach it), `-provider claudecode|anthropic|openai|ollama|litellm` (or `PRISM_PROVIDER`), `-model <id>` (the main
model, or `PRISM_MODEL`; `PRISM_FAST_MODEL` sets the fast one), `-no-open`. Local caches live in `~/.prism` (or
`PRISM_HOME`).

Environment, all optional: `PRISM_PROVIDER`, `PRISM_MODEL`, `PRISM_FAST_MODEL`, `PRISM_VERIFY_PROVIDER` and
`PRISM_VERIFY_MODEL` (a second opinion: see below), `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `OPENAI_BASE_URL`, `LITELLM_BASE_URL`, `LITELLM_API_KEY`,
`OPENAI_ORG_ID`, `OLLAMA_HOST`, `PRISM_OLLAMA_NUM_CTX` (the context window prism asks Ollama for, default 65536),
and `PRISM_DEBUG=1` (logs what is otherwise quiet, such as anonymous stats that couldn't be sent). What an admin saves
in Settings wins over the environment.

## First run

prism prints a link with a token (`http://127.0.0.1:4517/?t=…`) and opens it. That token link is the local admin:
whoever holds it can do anything, so it is only shown in the terminal. Until prism has a database and an admin
account, the link opens onboarding and nothing else:

1. **Database** (only when prism started without one): paste a Postgres address. prism connects, creates its
   tables, remembers the address in `~/.prism/database.json` (0600) and carries on without a restart. Started with
   `-db` or `PRISM_DATABASE_URL`, this step is a read-only "connected to …" after the account.
2. **Create account**: your name (optional) and work email. That email becomes prism's first admin, and from then on
   the token link is shown as you (the account menu says *Signed in as you@example.com · admin*, and separately
   *Posts to GitHub as <login>*, the GitHub account prism uses). Once Google sign-in is on, the same email signs in
   with Google as an admin from any browser.

Both are required: the server refuses the token link's other changes (409, *create the admin account first*) until
the account exists. Then the wizard goes on to who signs in (just this machine, or the team with Google), a live
check of the model (pick a provider: Claude Code, Anthropic API, OpenAI or Ollama; then its key or host, and a live
check: for Claude Code installed, version and signed in, with the Claude token as an option; for an API, the models
the key can use; for Ollama, the host, the pulled models and whether the chosen one can call tools), prism's GitHub App (create it on GitHub,
then install it on all or selected repositories; the step waits until the app is installed), and a searchable
checklist of the repositories the app can read, added with their reviews held for you to post unless you choose otherwise. Those steps can be skipped and
changed later in Settings, and **Run setup** reopens the wizard. The last step sums up the setup, with a one-line
notice that the free build sends anonymous stats once a day (see [anonymous stats](license.md#privacy-anonymous-stats)). A first run
opens on a short welcome; the step you are on survives a reload. An install that already has an admin sees none of
this.

## The database

prism keeps everything in Postgres (13 or newer: Amazon RDS or Aurora, Cloud SQL, Azure, Supabase, or your own).
Give it an empty database and a user that can create tables in it, then paste its address in onboarding, or start
prism with `-db <URL>` once; either way the address is remembered in `~/.prism/database.json` (0600).
`PRISM_DATABASE_URL` on the server wins over both. Started without any, prism still runs: it serves only onboarding
(every other API answers 503) until a database is connected, and prints the `-db` usage in the terminal. On
first start prism creates its tables (`CREATE TABLE IF NOT EXISTS`), and on each start it adds the columns a newer
version needs to tables an older one made (`ADD COLUMN IF NOT EXISTS`); there is no separate migration step.

To try it locally:

```sh
docker run -d --name prism-pg -e POSTGRES_USER=prism -e POSTGRES_PASSWORD=dev -e POSTGRES_DB=prism \
  -p 127.0.0.1:5432:5432 postgres:17-alpine
./prism -db 'postgres://prism:dev@127.0.0.1:5432/prism?sslmode=disable'
```

## Secret key

The secrets saved in Settings (the GitHub App's private key and secrets, Slack tokens, the Google client secret, the
Claude token and model API keys) are stored in the database encrypted (AES-256-GCM) with prism's secret key. The key
is never in the database: it comes from `PRISM_SECRET_KEY` (32 random bytes in base64, e.g. `openssl rand -base64
32`) or, without it, from `~/.prism/secret.key` (0600), which prism creates on first run. **Back it up** next to
your database backups (or set `PRISM_SECRET_KEY` from your secret store): a database restored without its key
starts fine, but its secrets read as empty and must be entered again. Admins see a warning when that happens. The
key file lives in the data folder, so starting prism with another `PRISM_HOME` against the same database creates a
new key there and has the same effect: start it with the original `PRISM_HOME` again. prism reads
`PRISM_SECRET_KEY` once and removes it from its environment, so no model run or git command inherits it.

## Run with Docker Compose

`docker-compose.yml` runs prism and its Postgres together; nothing else is needed on the machine but Docker.

```sh
cp .env.example .env        # set POSTGRES_PASSWORD; optionally the model's key (below)
docker compose up -d --build
docker compose logs prism   # the sign-in link: http://127.0.0.1:4517/?t=...
```

- **The model:** the image includes the `claude` CLI, so Claude Code works: run `claude setup-token` on your machine
  and put the token in `.env` (`CLAUDE_CODE_OAUTH_TOKEN`), or paste it into Settings later. Your Mac's own `claude`
  login doesn't reach into the container. Or skip Claude Code: set `PRISM_PROVIDER=anthropic` with
  `ANTHROPIC_API_KEY`, `PRISM_PROVIDER=openai` with `OPENAI_API_KEY` (and `OPENAI_BASE_URL` for a compatible
  endpoint), or `PRISM_PROVIDER=ollama` with `OLLAMA_HOST=http://host.docker.internal:11434` for an Ollama on the
  host. The keys can also be saved in Settings → Model provider.
- **GitHub:** create and install prism's GitHub App in the setup or Settings → GitHub (see
  [GitHub access](#github-access)). Clones go over https with the app's installation tokens; the image has no `gh`
  and no ssh keys.
- **Ports:** prism on `127.0.0.1:4517`, Postgres on `127.0.0.1:${DB_PORT:-5432}`, both on this machine only. The
  sign-in link is printed again on every start (`docker compose logs prism`).
- **Data:** kept in the `prism-db` and `prism-data` volumes. `docker compose down` keeps them; `down -v` deletes
  everything. `prism-data` holds the [secret key](#secret-key) (`secret.key`) the saved secrets are encrypted with:
  back it up with the database, or set `PRISM_SECRET_KEY` in `.env` (`openssl rand -base64 32`; docker-compose.yml
  passes it to prism) before the first start. Never change it afterwards: secrets saved with the old key can't be read.
- **Version:** an image built this way reports the version `docker`, so it is never told that a newer prism is
  out. Build it with the release's version to get those notices: `PRISM_VERSION=1.2.0 docker compose up -d --build`
  (the Dockerfile's `VERSION` build argument).
- **Only the database:** `docker compose up -d db`, then run the prism binary with
  `-db 'postgres://prism:<POSTGRES_PASSWORD>@127.0.0.1:5432/prism?sslmode=disable'`.

Reviews and findings, review events and files, decisions, rules and their history, conversations, settings,
accounts and sessions, the spend ledger and eval cases are rows there (see `docs/guide.md`, "Where things are
stored", and "What prism keeps where" for the full list). The machine keeps only what it can rebuild: git clones,
review scratch folders (removed after two weeks unused) and the model runs' raw logs; a running review's checkpoints
are in the database too, so a lost disk costs only re-cloning. Run one prism server per database: running reviews are held in that server's memory.

## Team sign-in and shared tokens (admins)

Open **Settings** with the token link from the terminal (it is always an admin), then:

- **Google sign-in**: create an OAuth client of type *Web application* in Google Cloud Console, add the redirect URI
  shown in Settings, and paste the client ID and secret. Set the allowed email domains and the admin emails. Once it's
  on, everyone else signs in with Google; the token link keeps working for the person who started prism. Its changes
  are then recorded as "token link" (the startup output may be read by others), and when prism's output isn't a
  terminal (systemd, Docker) the link is no longer printed at start: `-print-token` (or `PRISM_PRINT_TOKEN=1`) prints
  it anyway, and `-no-token-link` (or `PRISM_NO_TOKEN_LINK=1`) turns it off while Google sign-in and an admin
  account exist, so a link copied from a log is worth nothing. Behind a
  reverse proxy or load balancer, set `PRISM_TRUSTED_PROXIES` to its addresses or CIDRs (comma-separated, e.g.
  `10.0.0.0/8`): prism then takes each visitor's address from `X-Forwarded-For` for the sign-in rate limit and the
  audit log, instead of counting everyone as the proxy. Only list proxies that set that header themselves.
- **Model provider**: choose Claude Code, the Anthropic API, OpenAI or Ollama, its credentials (an API key, an
  OpenAI base URL and organization, an Ollama host) and the main and fast models, picked from the list the provider
  reports or typed in. For Claude Code, paste a token from `claude setup-token` to review with that Claude account
  instead of the CLI's own login. Optionally the verifier can use another provider and model (a second opinion from
  another model family).
- **GitHub**: prism's GitHub App, its installations and its webhook (see [GitHub access](#github-access)).

Secrets (the Claude token, the Anthropic and OpenAI API keys, the GitHub App's private key and secrets, the Google
client secret and the Slack secrets) are stored in the database's `config` table encrypted with prism's
[secret key](#secret-key), which is kept outside the database. They are never sent back to the browser. Only the
database address and the secret key are files (`~/.prism/database.json` and `~/.prism/secret.key`, 0600). The data
folder (`~/.prism`, or `PRISM_HOME`), with its clones, diffs and run logs, is made readable by prism's OS user
only.

## GitHub access

prism talks to GitHub only through a GitHub App of its own, and nothing else. Settings → GitHub (and the setup's
GitHub step) take two clicks and you're done:

1. **Create prism's GitHub App.** *Create on GitHub* opens GitHub's new-app page with prism's manifest filled in, on
   your organization or personal account; you check the name and click Create, and GitHub sends you back. The app is
   yours and private to your account; prism keeps its private key (never shown again) and mints one-hour
   installation tokens itself, per account. App names are unique across GitHub: on a clash GitHub says so on its page.
2. **Install it on repositories.** *Install on GitHub* opens GitHub's install page, where you pick all repositories or
   only the ones prism should review. Installing on an organization's repositories needs an organization owner
   (GitHub asks one if you aren't).

The app posts as `<app>[bot]`, prism's own bot, so its comments are always prism's. It asks only for these repository
permissions, never for Administration, Workflows or any organization permission (Settings warns if someone widens
them on GitHub):

| Permission | Access | Why |
| --- | --- | --- |
| Metadata | Read | repositories, branch rules, who may ask prism |
| Contents | Read (Read and write only if you let prism push changes) | clone and fetch the code under review |
| Pull requests | Read and write | read pull requests, post reviews and replies, resolve threads |
| Issues | Read and write | the summary comment and answers on the PR conversation, reactions, linked issues |
| Commit statuses | Read and write, **optional** | the `prism` status on reviewed commits, for branch protection (the "Fail the status on high findings" switch). Off by default: tick "Set a “prism” status on pull requests" when creating the app, or add the permission on GitHub later and click Check again. Without it prism sets no status |

prism never needs admin rights: not on your repositories, not on your organization. The app's own webhook covers
every repository it is installed on; without a public URL prism polls instead (see [Webhook or polling](#webhook-or-polling)).

prism never uses a personal token, the GitHub CLI's login (`gh auth token`), `GH_TOKEN` or `GITHUB_TOKEN`, so it
can't silently pick up the login of whoever runs it and post as them. Until the app is created and installed, prism
runs but says *GitHub not connected: create and install prism's GitHub App*: anything that needs GitHub answers 412
with that message, and the background checks skip with one log line.

**git.** Clones and fetches go over https only, never ssh. Each installation's token reaches a git command only as an
`http.extraheader` for that account's repositories on `https://github.com/` in that command's environment
(`GIT_CONFIG_COUNT`/`KEY`/`VALUE`): never in its arguments (the process list), a remote URL or `.git/config`. prism's
git reads neither the machine's global nor its system git config and uses no credential helper, so a keychain, a
`gh auth git-credential` helper or an `insteadOf` to ssh can't bring in anyone's login. Proxies and CAs still apply
from the environment (`HTTPS_PROXY`, `GIT_SSL_CAINFO`). Tokens are never in an API answer or a log line, and model
runs get none of `GH_TOKEN` or `GITHUB_TOKEN`.

**Accounts** (Settings → Sign-in and accounts): invite people by email as admin or member, or let a whole Google Workspace domain
in. Blocking someone ends their sessions at once. With no domains set, only invited people get in. Domain sign-in
needs a Google Workspace account on that domain (Google's `hd` claim): a personal Google account that uses a company
address, or a domain that isn't on Google Workspace, is refused, so invite those people by email. Promoting or
unblocking someone who came in through the domain keeps them in if the domain is later removed, but they still sign
in with their Workspace account; to let such a person use a personal account, remove them and invite them by email.

The repositories prism reviews, the code graph, security advisories, Schedules and the repository chats are described in [repositories.md](repositories.md).

## Triggers

Slack and the Action are under Settings → Integrations, the GitHub App and its webhook under Settings → GitHub, the public URL under Settings → Server. The app's webhook needs prism on a public URL (without one prism polls); Slack
works either way.

- **GitHub App webhook** (`/hooks/github`, HMAC-verified with the app's webhook secret): reviews PRs when they open,
  are marked ready, or get pushes, in repos with automatic reviews on. A comment `@<your app> review` (or
  `@<your app> review quick`, e.g. `@prismreview-app review quick`) from someone with write access starts one on demand.
- **GitHub Action**: copy the workflow from Integrations and add `PRISM_URL` and `PRISM_TRIGGER_TOKEN` secrets. Generate
  a token per repository: it reviews only that repository (anyone who can push a workflow can read a repo's secrets);
  an all-repositories token is there too, for one secret that covers every listed repository. It
  triggers a review, waits, writes the result to the job summary, and can fail on verified high findings (a high
  still open from an earlier push counts; a review a newer push replaced is followed to the new one, and one that
  doesn't finish fails the gate). Workflows copied before this change pass when a review is replaced: copy it again.
- **Summary comment**: one comment on the PR, edited in place as the review runs, like SonarQube's: risk, counts,
  top verified findings and a link. The verified findings are posted as inline comments when the review finishes.
- **Slack**: your team's own Slack app, made in a few clicks: **Create Slack app** opens Slack with prism's manifest
  filled in; install it, paste the bot token, and either an app-level token (**Socket Mode**: prism connects out to
  Slack, so it works on a laptop or behind a firewall) or the signing secret (HTTP, with a public https URL). Each step
  is checked live, then pick a channel and send a test message. Mention `@prism review <PR link> [quick|standard]` or
  type `/prism review <PR link>`; it answers in the thread when the review is done. Reviews from Slack are off for
  each repository until an admin turns on **Allow reviews from Slack** for it (with on-demand reviews), and prism
  only answers the workspace its app was connected in.

## Webhook or polling

prism hears from GitHub in one of two ways and picks by itself:

- **With the app's webhook** (recommended): GitHub tells prism about pull requests and comments on every repository
  the app is installed on as they happen, so prism doesn't poll them. Settings → Repositories shows *Webhook:
  receiving · last event 3 min ago* while a correctly signed delivery named the repository in the last 24 hours. A safety sweep
  still checks GitHub for it once a minute after prism starts and every 6 hours after that (pull request states,
  merges, the threads prism follows, edited and deleted comments). GitHub doesn't redeliver a failed delivery on its
  own, so at the same times prism reads the app's delivery log (the last 3 days at most) and asks GitHub to redeliver
  each delivery that never succeeded and never reached it: new pull requests, pushes and mentions from while prism
  was down or unreachable arrive then.
- **Without one**: *No webhook: checking GitHub every 15 min, mentions every 5 min*. Every 15 minutes prism asks
  about pull request states, merged pull requests and the threads it follows; every 5 minutes
  (`PRISM_MENTION_POLL_MINUTES`, at least 2; both intervals can be changed on the Schedules page) it looks for mentions of the app on open pull requests in repositories with
  on-demand on, so an answer takes up to about 5 minutes instead of seconds. The same rules hold as for the webhook
  (write access, never prism's own comments, each comment answered once, also across a restart), and prism starts
  looking from the moment it first polls: older comments are never answered. Automatic reviews on push need the
  webhook or the Action.

The polls stay light: repositories are spread across each interval, a repository whose open pull requests didn't
change costs one conditional request (GitHub's 304, which doesn't count against the rate limit), and all polling
pauses when the app has less than 20% of its GitHub rate limit left, or when GitHub asks prism to slow down, until
it resets. Webhooks and what people do in prism are never held back. The app's own webhook covers every repository
it is installed on: there is no webhook to add per repository or organization, and no admin rights are needed.
Once prism's URL is public, Settings → GitHub points the app's webhook at `<public URL>/hooks/github` with a new
secret in one click; you tick *Active* on the app's page on GitHub (GitHub's API can't switch it on). The Overview
shows whether the app's webhook is on and when its last delivery came. If prism's URL isn't public, GitHub can't
reach it: prism polls, and Settings says how to get a public URL (a reverse proxy, or a tunnel such as Cloudflare
Tunnel or ngrok).

## Deploy

The `deploy/` folder holds prompts you paste into an AI coding agent (Claude Code or similar). The agent does the
setup step by step and asks you for anything secret instead of inventing it.

- [`deploy/local.md`](../deploy/local.md): run prism on your own machine (macOS or Linux), with Postgres in Docker.
- [`deploy/production.md`](../deploy/production.md): a team server on Ubuntu, with systemd, HTTPS, Google sign-in,
  backups and GitHub set up.
