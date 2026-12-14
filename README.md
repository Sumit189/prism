<h1 align="center">
  <a href="https://prismreview.dev"><img src="docs/assets/prism-icon.png" alt="prism" width="64" valign="middle" /></a> prism
</h1>

<p align="center">
  <a href="https://github.com/Sumit189/prism"><img src="https://img.shields.io/github/stars/Sumit189/prism?style=flat&amp;label=%E2%98%85&amp;color=08C" alt="GitHub stars" /></a>
  <a href="https://github.com/Sumit189/prism/releases/latest"><img src="https://img.shields.io/github/v/release/Sumit189/prism?style=flat&amp;color=08C&amp;label=release" alt="Latest release" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-BUSL--1.1-08C?style=flat" alt="License: BUSL-1.1" /></a>
  <img src="https://img.shields.io/badge/macOS%20%7C%20Linux-4493F8?style=flat-square" alt="Supported platforms: macOS and Linux" />
  <a href="#docker"><img src="https://img.shields.io/badge/Docker-2496ED?logo=docker&amp;logoColor=white" alt="Run with Docker" /></a>
  <a href="https://prismreview.dev"><img src="https://img.shields.io/badge/prismreview.dev-111111?style=flat" alt="Website: prismreview.dev" /></a>
</p>

<p align="center">
  <sub><a href="docs/readme/README.zh-CN.md">中文</a> · <a href="docs/readme/README.ja.md">日本語</a> · <a href="docs/readme/README.ko.md">한국어</a> · <a href="docs/readme/README.es.md">Español</a> · <a href="docs/readme/README.fr.md">Français</a> · <a href="docs/readme/README.de.md">Deutsch</a> · <a href="docs/readme/README.pt.md">Português</a> · <a href="docs/readme/README.ru.md">Русский</a> · <a href="docs/readme/README.hi.md">हिन्दी</a></sub>
</p>

<h2 align="center">Code review that learns how your team builds.</h2>

<p align="center">
  A self-hosted AI code review server for GitHub. A second model tries to prove every finding wrong before it reaches your pull request, and prism learns your team's rules from every merge. Your servers, any model.
</p>

<h3 align="center"><a href="https://github.com/Sumit189/prism/releases/latest"><ins>Download</ins></a> &nbsp;·&nbsp; <a href="docs/setup.md"><ins>Docs</ins></a> &nbsp;·&nbsp; <a href="https://prismreview.dev"><ins>Website →</ins></a></h3>

<p align="center">
  <img src="docs/assets/readme-hero.jpg" alt="A prism comment on a GitHub pull request: a verified high-severity finding on retry.ts line 88 with a suggested change" width="960" />
</p>

## Features

<table>
<tr>
<td width="50%" valign="middle">

### Review Every Pull Request

Comment `@prismreview-app review` (your GitHub App's name) on a pull request, or let prism review every pull request when it opens and on each push. A GitHub Action can start it too and wait for the result.

[Triggers](docs/setup.md#triggers) · [GitHub Action](examples/prism-action.yml) · [Docs →](docs/setup.md)

</td>
<td width="50%">
  <a href="docs/setup.md#triggers"><picture><source srcset="docs/assets/readme-features/trigger.webp" type="image/webp"><img src="docs/assets/readme-features/trigger.poster.jpg" alt="Typing @prismreview-app review in a GitHub comment, then turning on automatic reviews in prism's settings" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### A Summary Up Front

One comment on the pull request, edited in place while the review runs: the risk, what changed, the counts and the top verified findings, with a link to the full review in prism's app.

[Docs →](docs/reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="docs/reviews.md#what-you-get"><picture><source srcset="docs/assets/readme-features/summary.webp" type="image/webp"><img src="docs/assets/readme-features/summary.poster.jpg" alt="prism's summary comment: risk high, 2 verified, 1 refuted by the verifier, and a table of verified findings" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Verified Findings

One model run reviews the change. A second, independent run tries to refute each finding against the code, on another model if you like. Refuted findings are never posted; the ones it can't settle wait in the app for a person.

[Why it's trustworthy](docs/reviews.md#why-its-trustworthy) · [Docs →](docs/reviews.md)

</td>
<td width="50%">
  <a href="docs/reviews.md#why-its-trustworthy"><picture><source srcset="docs/assets/readme-features/verified.webp" type="image/webp"><img src="docs/assets/readme-features/verified.poster.jpg" alt="The verifier checks three findings: two verified, one refuted and never posted" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Fixes You Can Commit

Verified findings land inline on the lines they are about, with a GitHub suggested change when there is a fix, so the author can commit it in one click.

[Docs →](docs/reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="docs/reviews.md#what-you-get"><picture><source srcset="docs/assets/readme-features/suggested-fix.webp" type="image/webp"><img src="docs/assets/readme-features/suggested-fix.poster.jpg" alt="An inline prism comment on retry.ts:88 with a suggested change, committed from GitHub" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Chat That Checks the Code

Reply on GitHub, mention the app, or open Chat in prism's app. prism reads the code again before it answers: it keeps a finding with the lines that prove it, or agrees and resolves the thread when you are right. Ask for a fix and it replies with the change.

[Ask prism on GitHub](docs/reviews.md#ask-prism-on-github) · [Docs →](docs/reviews.md)

</td>
<td width="50%">
  <a href="docs/reviews.md#ask-prism-on-github"><picture><source srcset="docs/assets/readme-features/chat.webp" type="image/webp"><img src="docs/assets/readme-features/chat.poster.jpg" alt="A developer pushes back on a finding and prism answers with the line in send.ts that proves it" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Learns From Every Merge

When a pull request merges, prism asks in the thread whether to keep each lesson: 👍 keeps it, 👎 drops it, a reply corrects it. Each night, dreaming tidies every repository's rules from what your team did with its findings, with preview and undo.

[Docs →](docs/learning.md)

</td>
<td width="50%">
  <a href="docs/learning.md"><picture><source srcset="docs/assets/readme-features/learn.webp" type="image/webp"><img src="docs/assets/readme-features/learn.poster.jpg" alt="After the merge, prism asks Keep this lesson? and a thumbs-up adds the rule to the repository's learnings" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Knows How Your Repos Connect

prism builds a code graph of every listed repository, without a model, and links repositories through the routes, services, topics and packages they share. Reviews say who depends on a change, with `file:line` in each repository, and the Map shows it all.

[Docs →](docs/repositories.md)

</td>
<td width="50%">
  <a href="docs/repositories.md"><picture><source srcset="docs/assets/readme-features/map.webp" type="image/webp"><img src="docs/assets/readme-features/map.poster.jpg" alt="Who depends on this change: a route in prism/billing called from prism/web and prism/android, with file and line" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Security and Advisories

The reviewer follows sensitive data (`SENSITIVE`, `PII`, `SECRET`) to logs, third parties and prompts. New and upgraded dependencies are checked against OSV.dev, with the fixed version and whether your code calls the vulnerable package. New critical and high advisories on the main branch go to Slack and, if you like, a GitHub issue.

[Advisories](docs/guide.md#security-advisories) · [Docs →](docs/repositories.md)

</td>
<td width="50%">
  <a href="docs/guide.md#security-advisories"><picture><source srcset="docs/assets/readme-features/security.webp" type="image/webp"><img src="docs/assets/readme-features/security.poster.jpg" alt="A verified high security finding in prism: axios 1.6.0 has a known vulnerability, fixed in 1.7.4, with the code that calls it" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Slack

Mention `@prism review <PR link>` or type `/prism review <PR link>`, and prism answers in the thread when the review is done. It is your team's own Slack app, made in a few clicks, and Socket Mode works behind a firewall. Reviews from Slack stay off for each repository until an admin turns them on.

[Docs →](docs/setup.md#triggers)

</td>
<td width="50%">
  <a href="docs/setup.md#triggers"><picture><source srcset="docs/assets/readme-features/slack.webp" type="image/webp"><img src="docs/assets/readme-features/slack.poster.jpg" alt="Asking @prism to review a pull request in a Slack channel, and prism's answer in the thread" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Any Model, Your Servers

prism runs on your machine, with your Postgres and your own GitHub App. Pick the model: a Claude Code subscription, the Anthropic or OpenAI API, a free local model in Ollama, or 100+ providers through LiteLLM. Your code is sent only to the model you pick.

[Models](docs/models.md) · [Free with a local model](https://prismreview.dev/docs/free-local-model) · [Setup →](docs/setup.md)

</td>
<td width="50%">
  <a href="docs/models.md"><picture><source srcset="docs/assets/readme-features/any-model.webp" type="image/webp"><img src="docs/assets/readme-features/any-model.poster.jpg" alt="Your servers. Any model. Claude Code, Anthropic, OpenAI, Ollama, LiteLLM" width="100%" /></picture></a>
</td>
</tr>
</table>

**Also in the box:**

- **[Merge gate](docs/reviews.md#what-you-get)**: a `prism` status on every reviewed commit. Set it to fail on verified high findings and require it in branch protection.
- **[Insights](https://prismreview.dev/features/insights)**: what prism posted over the last 90 days and what happened to it: verified, refuted, posted and dismissed, per category and repository.
- **[Budgets](docs/reviews.md#what-you-get)**: a monthly limit on model usage, with tokens and an estimated cost for every run. At the limit, automatic work waits for next month.
- **[Schedules](docs/repositories.md)**: every background job in one place, from the advisory scan to nightly dreaming, with cron, time zones and run history.
- **[Visual explainer](docs/reviews.md#what-you-get)**: before and after graphs of what a pull request changes, a sequence diagram of the changed flow, and a diff viewer with findings inline.
- **[Incremental re-reviews](docs/learning.md#your-decisions)**: a new push reviews only what changed, a rebase reuses the earlier review, and verdicts carry over.
- **[Chat with a repository](docs/repositories.md)**: ask where something is handled and get links to the lines prism read. On the Map, describe how services connect and prism proposes the links.
- **[Bring your guidelines](docs/learning.md)**: import review rules from a markdown file. Committed `CLAUDE.md`, `AGENTS.md` and `REVIEW.md` files are read by every review already.
- **[Fixes on request](docs/reviews.md#ask-prism-on-github)**: `@prismreview-app please fix this` gets the change as a suggestion. With Claude Code, an admin can let prism push it to the PR branch.
- **[Team sign-in](docs/setup.md#team-sign-in-and-shared-tokens-admins)**: Google sign-in, admin and member roles, secrets encrypted with AES-256-GCM, and an audit log of who changed what.
- **[A sandboxed reviewer](docs/reviews.md#why-its-trustworthy)**: read-only tools in a worktree per review, with no shell, no network and no GitHub tokens.
- **[`prism eval`](docs/reviews.md#measuring-changes-prism-eval)**: replay saved reviews offline to measure a change before you ship it.

---

## Supported Models

prism is the harness; the model is a setting. The verifier can run on a different model, for a second opinion from another model family.

<p>
  <a href="https://docs.claude.com/claude-code"><kbd><img src="https://www.google.com/s2/favicons?domain=claude.ai&sz=64" alt="Claude Code logo" width="16" valign="middle" /> Claude Code</kbd></a> &nbsp;
  <a href="https://docs.anthropic.com"><kbd><img src="https://www.google.com/s2/favicons?domain=anthropic.com&sz=64" alt="Anthropic logo" width="16" valign="middle" /> Anthropic API</kbd></a> &nbsp;
  <a href="https://platform.openai.com/docs"><kbd><img src="https://www.google.com/s2/favicons?domain=openai.com&sz=64" alt="OpenAI logo" width="16" valign="middle" /> OpenAI</kbd></a> &nbsp;
  <a href="https://ollama.com"><kbd><img src="https://www.google.com/s2/favicons?domain=ollama.com&sz=64" alt="Ollama logo" width="16" valign="middle" /> Ollama</kbd></a> &nbsp;
  <a href="https://docs.litellm.ai"><kbd><img src="https://www.google.com/s2/favicons?domain=litellm.ai&sz=64" alt="LiteLLM logo" width="16" valign="middle" /> LiteLLM</kbd></a> &nbsp;
  <kbd>+ any OpenAI-compatible endpoint</kbd>
</p>

OpenAI-compatible means Azure OpenAI, OpenRouter, vLLM, LM Studio and the like; LiteLLM adds Gemini, Bedrock, Vertex, Mistral, Groq, DeepSeek and more. See [models.md](docs/models.md).

---

## Install

You need `git`, a Postgres database (13 or newer) and one model provider. prism creates its own GitHub App during setup.

### macOS and Linux

Download the archive for your machine from the **[latest release](https://github.com/Sumit189/prism/releases/latest)**:

| Machine | File |
| --- | --- |
| Mac, Apple silicon | `prism-<version>-darwin-arm64.tar.gz` |
| Mac, Intel | `prism-<version>-darwin-amd64.tar.gz` |
| Linux, x86_64 | `prism-<version>-linux-amd64.tar.gz` |
| Linux, arm64 | `prism-<version>-linux-arm64.tar.gz` |

```sh
shasum -a 256 -c SHA256SUMS --ignore-missing    # Linux: sha256sum -c SHA256SUMS --ignore-missing
tar -xzf prism-<version>-darwin-arm64.tar.gz && cd prism-<version>-darwin-arm64
xattr -d com.apple.quarantine prism             # macOS: clear the browser's quarantine flag once

# a local Postgres to try it with
docker run -d --name prism-pg -e POSTGRES_USER=prism -e POSTGRES_PASSWORD=dev -e POSTGRES_DB=prism \
  -p 127.0.0.1:5432:5432 postgres:17-alpine
./prism -db 'postgres://prism:dev@127.0.0.1:5432/prism?sslmode=disable'
```

Or build it with Go: `go build -o prism .`

### Docker

`docker-compose.yml` runs prism and its Postgres together:

```sh
git clone https://github.com/Sumit189/prism && cd prism
cp .env.example .env          # set POSTGRES_PASSWORD; optionally your model's key
docker compose up -d --build
docker compose logs prism     # the sign-in link: http://127.0.0.1:4517/?t=...
```

### First run

prism prints a sign-in link (`http://127.0.0.1:4517/?t=…`) and opens it. Onboarding asks for the database (if you didn't pass `-db`) and your work email, which becomes the first admin. Then it walks you through who signs in, the model (with a live check), prism's GitHub App (create it on GitHub in two clicks and install it on the repositories you choose) and the repositories to review. Every step can be changed later in Settings.

The full guide, with flags, environment variables, the secret key, Google sign-in and webhooks, is in **[docs/setup.md](docs/setup.md)**. To have an AI coding agent do the setup for you, see [deploy/local.md](deploy/local.md) or, for a team server on Ubuntu, [deploy/production.md](deploy/production.md).

---

## Pricing & License

prism is free to use in production for:

- individuals, and teams where at most **5 people** authored pull requests to private repositories that prism reviewed in any 30 days (bots don't count);
- reviewing **public repositories**;
- **non-profits**, and schools and universities for teaching or research.

**Teams and companies** beyond that need a commercial license: [contact us](https://prismreview.dev/contact). They get a package built for them, with the "Reviewed by prism" footer, the free-use reminder and the anonymous stats removed.

There are no license keys, and the free build has every feature. It sends **anonymous stats** once a day (a random install ID, the version, the OS, and ranges of active PR authors and private repositories; no code, names or repositories), always on in the public build: [what is sent](docs/license.md#privacy-anonymous-stats) · [privacy](https://prismreview.dev/legal/privacy#anonymous-stats).

---

## Community & Support

- **Bugs & feature requests:** [GitHub Issues](https://github.com/Sumit189/prism/issues).
- **Questions & ideas:** [GitHub Discussions](https://github.com/Sumit189/prism/discussions).
- **Security:** please report vulnerabilities privately, as described in [SECURITY.md](SECURITY.md).
- **Commercial license & setup help:** [prismreview.dev/contact](https://prismreview.dev/contact).
- **Website:** [prismreview.dev](https://prismreview.dev).
- **Show support:** [star](https://github.com/Sumit189/prism) this repo to follow along.

---

## Developing

Want to contribute or run it from source? See [CONTRIBUTING.md](CONTRIBUTING.md): how to build and test, and the Contributor License Agreement every pull request agrees to. The [developer guide](docs/guide.md) explains how the code is laid out and how a review travels through it; the HTTP API is in [docs/api.md](docs/api.md), and releases in [docs/releasing.md](docs/releasing.md).

```sh
go build -o prism .    # one binary; the UI and prompts are embedded
scripts/test.sh        # every test, against a throwaway Postgres in Docker
```

<a href="https://github.com/Sumit189/prism/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=Sumit189/prism&max=500&columns=30" alt="prism contributors" />
</a>

## License

prism is source-available under the [Business Source License 1.1](LICENSE). Each version becomes Apache 2.0 four years after it is published. You may not offer prism to others as a hosted code-review service. A plain-words summary is in [docs/license.md](docs/license.md).
