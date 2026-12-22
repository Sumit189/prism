# Deploy prism to production with an AI agent

The prompt below is for a coding agent such as Claude Code. Run the agent on the target server, or give it SSH access to that server, and paste the prompt in. The agent asks you for every secret (database password, tokens, OAuth client) and does not invent any. Some steps happen in GitHub, Google Cloud and the prism UI, and you do those yourself. The agent tells you when each one is due.

```text
You are deploying prism to a production Linux server. prism is a self-hosted code review harness: bring your own
model. It is one static Go binary with the web UI built in. It stores everything in Postgres, runs reviews through
the model provider the human picks (the headless `claude` CLI, the Anthropic API, OpenAI or an OpenAI-compatible
endpoint, or Ollama), and talks to GitHub only through a GitHub App of its own. It serves plain HTTP only. It has no TLS and no health endpoint,
and it does not shut down gracefully. Follow these steps in order. Run commands yourself where you can. When a
step needs a person (GitHub, Google Cloud, the prism UI, an interactive login, pasting a secret), stop, tell the
human exactly what to do, and wait.

RULES
- Run admin commands as root (sudo -i), or put sudo in front of each one. Commands below are written as root.
- Never invent a secret, password, token, domain, email or repo name. Ask for it.
- Never print a secret back. Never put one in a command-line argument, shell history, a log or this chat.
  Write secrets into files only, with umask 077, or have the human paste them into the file in an editor.
- Secret files are mode 0600. Mention a secret only by its file path.
- This prompt assumes Linux with systemd (the commands use Debian/Ubuntu names; adapt them for dnf). If the
  server is something else, stop and ask.

STEP 1. ASK THE HUMAN FIRST (one list, then wait for the answers)
 1. The public domain for prism (YOUR_DOMAIN). It must be a whole host. prism can't be served under a path like
    /prism. Is DNS for it pointed at this server?
 2. Server OS and CPU. You can check this yourself: cat /etc/os-release; uname -m
    (x86_64 = linux-amd64, aarch64 = linux-arm64).
 3. Where Postgres runs: on this server, or a managed service (RDS, Cloud SQL, Azure, Supabase...). It must be
    Postgres 13 or newer. For a managed database, ask for the host, the admin access and the CA certificate.
 4. The GitHub org and the repositories prism should review (OWNER/REPO list).
 5. Who signs in: the Google Workspace domain(s) to allow, the admin email(s) (ADMIN_EMAIL), and anyone else to
    invite.
 6. A Google Cloud project where they can create an OAuth client.
 7. Who will create and install prism's GitHub App: prism reaches GitHub only through an App of its own, which
    the human creates later in Settings > GitHub in a few clicks (no token to ask for: someone who can create apps
    on the org creates it, and an organization owner installs it), and its name (APP_NAME, e.g. prismreview-app;
    people will call prism on pull requests with @APP_NAME).
 8. The model provider (PROVIDER): claudecode (Claude Code, the default), anthropic, openai, ollama or litellm, and which
    main and fast models (each has defaults except Ollama). Then its credentials:
    - claudecode: a token made with `claude setup-token` (the human runs that on their own computer, with a
      browser), or whether they will log the CLI in on the server instead.
    - anthropic: an Anthropic API key. openai: an OpenAI API key, plus a base URL for an OpenAI-compatible
      endpoint (Azure OpenAI, OpenRouter, vLLM, LM Studio) and an organization id if they use one.
    - ollama: the Ollama host (OLLAMA_HOST) reachable from this server, and a model already pulled there that
      supports tool calling. Don't pull models yourself without asking: they are gigabytes.
    Optional: a second opinion, the verifier on another provider and model.
 9. The monthly budget in USD (0 = no limit). It counts every run's estimated cost. On a Claude subscription it is
    a usage limit measured at list price, not a bill; with an API key it is real spend; Ollama costs nothing.
10. How reviews are triggered: the GitHub App's webhook (recommended; it needs YOUR_DOMAIN public) or the GitHub
    Action. Is Slack wanted?
11. Pushing changes: tell the human this. Each repository has "Let prism push changes" (Settings >
    Repositories), off by default. When it is on, a person with write access can ask prism to change code in a PR
    comment ("@APP_NAME please fix this"), and prism commits the change as the app's bot and pushes it to the PR branch. It needs on-demand
    reviews on (mentions arrive through the app's webhook, or within minutes by polling without one), and the app
    needs Contents: Read and write. prism never pushes to a fork or to a protected branch (branch protection or a ruleset), never changes
    `.github/`, CI or ownership files (CODEOWNERS and the like), and never force-pushes. Ask whether they want it;
    the default here is off. The other question is when prism may post to GitHub on its own. The default here:
    post nothing automatically until a test review looks right.
12. The prism release to deploy (VERSION, for example v1.2.0). Its archive and SHA256SUMS are published at
    RELEASE_URL = https://github.com/Sumit189/prism/releases/download/VERSION/ (the list is on
    https://github.com/Sumit189/prism/releases). If they use their own build instead, ask for a machine with Go 1.26
    and the prism source, so one can be built.
13. The IP addresses SSH should be allowed from (ADMIN_IP), and where backups should be copied off the server.

STEP 2. PREREQUISITES, USER, DIRECTORIES
- Install packages: apt-get install -y git curl jq ca-certificates
  For backups and checks, install a Postgres client of the same major version as the database or newer:
  apt-get install -y postgresql-client (if the distro's version is older than the server's, use
  postgresql-client-NN from the PGDG apt repository). Check: pg_dump --version.
- `gh` is NOT needed and NOT used: prism talks to GitHub only through its own GitHub App (Settings > GitHub),
  never with a personal token, a gh login, GH_TOKEN or GITHUB_TOKEN. Don't install it for prism.
- Create the service user and directories:
    useradd --system --home-dir /var/lib/prism --create-home --shell /usr/sbin/nologin prism
    install -d -o prism -g prism -m 0750 /var/lib/prism
    install -d -o root -g prism -m 0750 /etc/prism
  /var/lib/prism is both HOME and PRISM_HOME (the data dir, default ~/.prism). It holds repos/ (cached git
  clones, never removed by prism), reviews/<id>/ (scratch folders and the model runs' raw logs, run-*.jsonl, removed after 14 days),
  and defaults/ and heads/ (per-commit checkouts; past the newest three of a repository, one unused for 3h is
  removed when a newer one is made next to it, and any unused for 24h is removed within ten minutes).
- Only when PROVIDER is claudecode: install the `claude` CLI (Claude Code) AS THE prism USER, so it lands in /var/lib/prism/.local/bin, following
  Anthropic's current install instructions, for example:
    sudo -u prism -H bash -c 'curl -fsSL https://claude.ai/install.sh | bash'
  Or install it system-wide (into /usr/local/bin or /usr/bin). Never rely on a copy under /root or /home: the
  service runs with ProtectHome=true and can't see those.
- Check with the same PATH the service will use:
    sudo -u prism -H env PATH=/var/lib/prism/.local/bin:/usr/local/bin:/usr/bin:/bin \
      sh -c 'command -v git && command -v claude && claude --version'
  prism only logs "warning: <bin> not found on PATH" at startup and keeps running, so this check matters.
  For ollama, check the host instead: curl -s OLLAMA_HOST/api/tags lists the pulled models. For anthropic and
  openai nothing is installed: prism calls the API over HTTPS with the key.

STEP 3. GET THE BINARY, VERIFY, INSTALL
- Archive name: prism-VERSION-linux-ARCH.tar.gz, where ARCH is amd64 or arm64.
- Download it and SHA256SUMS from https://github.com/Sumit189/prism/releases/download/VERSION/ (step 1.12) into an
  empty directory, for example /usr/local/src/prism-VERSION/. If they use their own build instead, on the build
  machine run
    scripts/release.sh VERSION
  and copy dist/prism-VERSION-linux-ARCH.tar.gz and dist/SHA256SUMS to the server.
  (release.sh builds CGO_ENABLED=0 binaries for darwin/arm64, darwin/amd64, linux/amd64 and linux/arm64.)
- Verify, then install:
    cd /usr/local/src/prism-VERSION
    sha256sum -c SHA256SUMS --ignore-missing     # must print "prism-VERSION-linux-ARCH.tar.gz: OK"
    tar -xzf prism-VERSION-linux-ARCH.tar.gz
    install -o root -g root -m 0755 prism-VERSION-linux-ARCH/prism /usr/local/bin/prism
    /usr/local/bin/prism -version                # prints "prism VERSION"
  If the checksum fails, stop and tell the human.

STEP 4. POSTGRES
- Use one empty database and one user that can create tables in it. prism creates its own tables at every start
  (CREATE TABLE IF NOT EXISTS). There are no migrations to run.
- Local Postgres: apt-get install -y postgresql (13 or newer), then as the postgres user in psql:
    CREATE ROLE prism LOGIN;
    CREATE DATABASE prism OWNER prism;
  Have the human set the password in psql with \password prism, so it never touches the shell.
- Managed Postgres: create the same role and database with the admin access the human gives you.
- Connection URL (any URL pgx accepts; URL-encode special characters in the password):
    local:   postgres://prism:DB_PASSWORD@127.0.0.1:5432/prism?sslmode=disable
    remote:  postgres://prism:DB_PASSWORD@DB_HOST:5432/prism?sslmode=verify-full&sslrootcert=/etc/prism/db-ca.pem
  Always use TLS when the database is not on this machine. prism runs as the prism user and opens the CA file
  itself, so install it readable by that user:
    install -o root -g prism -m 0640 DB_CA_FILE /etc/prism/db-ca.pem
  If the provider's CA is already in the system trust store and verify-full can't be set up, sslmode=require
  (encrypted, server not verified) is the fallback.
- ONE prism server per database. Running reviews live in that server's memory, and nothing in the database stops
  a second server. Don't point staging or a laptop at the production database.
- Everything lives in this database: settings, members, sessions, reviews, decisions, learnings and spend. The
  Google client secret, the GitHub App's private key and webhook secret, Slack credentials, Claude token and the
  model API keys saved in Settings are stored in it encrypted with prism's secret key (see "Secret key" below).
  Back it up and protect the backups:
    /usr/local/sbin/prism-backup (root:root 0700):
      #!/bin/sh
      set -eu
      set -a; . /etc/prism/prism.env; set +a
      umask 077
      mkdir -p /var/backups/prism
      pg_dump -Fc -d "$PRISM_DATABASE_URL" -f /var/backups/prism/prism-$(date +%F).dump
      find /var/backups/prism -name 'prism-*.dump' -mtime +14 -delete
    /etc/cron.d/prism-backup:
      30 2 * * * root /usr/local/sbin/prism-backup
  This sources prism.env as shell, so every value in that file must be in single quotes (step 5). Run the script
  once by hand and check that it made a non-empty .dump. Copy dumps off the server to where the human said. Test
  one restore with pg_restore into a scratch database.

- Secret key. The secrets above are encrypted (AES-256-GCM) with a key that is never in the database: from
  PRISM_SECRET_KEY in prism.env (32 random bytes in base64: `openssl rand -base64 32`), or, when that is unset,
  /var/lib/prism/secret.key (0600, created by prism on first start; prism logs which one it uses). Back the key up
  separately from the database dumps (a password manager or the team's secret store): a restored database without
  its key starts, but every saved secret reads as empty, admins see "stored secrets can't be decrypted", and they
  must be entered again. Never change or delete the key on a running install.

STEP 5. SYSTEMD SERVICE
- /etc/prism/prism.env (root:root 0600; systemd reads it as root, prism never needs to). Single-quote every
  value: systemd and sh both strip the quotes, and the URL contains & and ?. Have the human paste the values, or
  write them without printing:
    PRISM_DATABASE_URL='postgres://prism:DB_PASSWORD@DB_HOST:5432/prism?sslmode=verify-full&sslrootcert=/etc/prism/db-ca.pem'
    # The key the secrets saved in Settings are encrypted with (step 4, "Secret key"): 32 random bytes in base64.
    # Append it to this file without printing it:
    #   printf "PRISM_SECRET_KEY='%s'\n" "$(openssl rand -base64 32)" >> /etc/prism/prism.env
    # and have the human copy it from the file into the team's secret store. Or leave it out: prism then creates
    # /var/lib/prism/secret.key. Decide before the first start and never change it afterwards (secrets saved with
    # another key can't be read). prism removes it from its environment once read: no claude run or git inherits it.
    #PRISM_SECRET_KEY='GENERATED_KEY'
    PRISM_PROVIDER='PROVIDER'          # claudecode | anthropic | openai | ollama (Settings wins once saved)
    #PRISM_MODEL='...'                 # the main model, if not the provider's default (required for ollama)
    #PRISM_FAST_MODEL='...'            # the fast model, if not the provider's default
    # claudecode: choose ONE way to give it a token.
    # (a) Here. Uncomment the line and have the human paste the token. It wins over everything else at startup:
    #CLAUDE_CODE_OAUTH_TOKEN='CLAUDE_TOKEN'
    # (b) Leave it out and paste the token in Settings > Model provider later (stored in Postgres).
    # (c) Leave it out and have the human log the CLI in as the prism user (step 8).
    # anthropic / openai: the key here, or leave it out and paste it in Settings > Model provider (a saved key
    # wins over this file):
    #ANTHROPIC_API_KEY='ANTHROPIC_KEY'
    #OPENAI_API_KEY='OPENAI_KEY'
    #OPENAI_BASE_URL='https://...'     # only for an OpenAI-compatible endpoint
    #OPENAI_ORG_ID='org-...'           # optional
    # ollama:
    #OLLAMA_HOST='http://OLLAMA_HOST:11434'
    #PRISM_OLLAMA_NUM_CTX='65536'      # the context window prism asks Ollama for
    # GitHub: nothing here. prism's GitHub App is created in Settings > GitHub; GH_TOKEN and GITHUB_TOKEN are ignored.
  Don't pass -db in ExecStart. An explicit -db overrides PRISM_DATABASE_URL, and the password would show in ps.
- /etc/systemd/system/prism.service:
    [Unit]
    Description=prism pull request reviewer
    After=network-online.target
    Wants=network-online.target
    # local Postgres only: After=postgresql.service

    [Service]
    Type=simple
    User=prism
    Group=prism
    EnvironmentFile=/etc/prism/prism.env
    Environment=HOME=/var/lib/prism
    Environment=PRISM_HOME=/var/lib/prism
    Environment=PATH=/var/lib/prism/.local/bin:/usr/local/bin:/usr/bin:/bin
    Environment=PRISM_TRUSTED_PROXIES=127.0.0.1
    WorkingDirectory=/var/lib/prism
    ExecStart=/usr/local/bin/prism -host 127.0.0.1 -port 4517 -no-open
    Restart=always
    RestartSec=5
    UMask=0027
    NoNewPrivileges=true
    PrivateTmp=true
    ProtectSystem=strict
    ReadWritePaths=/var/lib/prism
    ProtectHome=true
    ProtectKernelTunables=true
    ProtectKernelModules=true
    ProtectControlGroups=true
    RestrictSUIDSGID=true
    LockPersonality=true
    # Don't add MemoryDenyWriteExecute or a SystemCallFilter: they can break the claude CLI.

    [Install]
    WantedBy=multi-user.target
  PATH must include the directory where `claude` was found in step 2 (claudecode only).
- Start it, and check the log without showing the admin token:
    systemctl daemon-reload
    systemctl enable --now prism
    journalctl -u prism -n 50 --no-pager | sed -E 's/([?&]t=)[A-Za-z0-9_-]+/\1REDACTED/g'
  Look for "prism VERSION running at http://127.0.0.1:4517/?t=REDACTED" and "data: postgres DB_HOST/prism".
  There should be no "not found on PATH" warnings. "can't use the database" means the URL, TLS, CA file
  permissions or database rights are wrong. Exit code 2 with database help means PRISM_DATABASE_URL is not set.
  "listen: ... (is prism already running? try -port)" means the port is taken.
- Keep -host at 127.0.0.1. Never use 0.0.0.0 in production: that serves the API, the hooks and the token link
  over plain HTTP to the network.

STEP 6. REVERSE PROXY WITH HTTPS
- prism has no TLS. Put a proxy on 443 in front of 127.0.0.1:4517, at the root of YOUR_DOMAIN. prism reads
  X-Forwarded-For only from the addresses in PRISM_TRUSTED_PROXIES (127.0.0.1 in the unit above: the proxy on this
  server), for the sign-in rate limit and the audit log's addresses. Caddy sets that header itself; with nginx add
  proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for. A load balancer in front: add its CIDR too.
- Before you start: dig +short YOUR_DOMAIN must print this server's public IP, and ports 80 and 443 must be open
  (step 12 firewall). The proxy needs both to get a certificate.
- GET /api/reviews/{id}/events is Server-Sent Events (text/event-stream, a ping every 20s, open while a review
  runs). The proxy must not buffer it and must allow long connections.
- prism sets no security headers; add them at the proxy. It bounds slow request headers (10s) and idle connections
  (2 min), and reads webhook bodies only when signed and of declared length, within a deadline set by that length
  (5s plus 1s per MB, at most 30s) and a budget of bytes held at once (16 MB for bodies of 1 MB or less, 64 MB for larger ones, and only a
  part of each per client address), but sets no write timeout (the event stream stays open):
  keep the proxy's own timeouts too.
- Caddy: install it (apt-get install -y caddy, or Caddy's official apt repository if the distro has none). Then
  /etc/caddy/Caddyfile:
    YOUR_DOMAIN {
        reverse_proxy 127.0.0.1:4517 {
            flush_interval -1
        }
        header {
            Strict-Transport-Security "max-age=31536000"
            X-Content-Type-Options "nosniff"
            X-Frame-Options "DENY"
            Referrer-Policy "no-referrer"
        }
    }
    systemctl reload caddy
    journalctl -u caddy -n 50 --no-pager      # confirm the certificate was obtained
- nginx instead: proxy_pass http://127.0.0.1:4517; proxy_http_version 1.1; proxy_set_header Host $host;
  proxy_buffering off; proxy_read_timeout 1h; client_max_body_size 25m (GitHub webhook bodies can be up to
  25 MiB); the same headers; HTTPS from certbot or similar.
- Access logs: the events stream carries the admin token in its query string (?t=). Don't keep query strings in
  proxy access logs, or turn those logs off.

STEP 7. FIRST SIGN-IN, HOLD POSTING, PUBLIC URL, GOOGLE, MEMBERS
- The admin link is printed at every start and changes on every restart. Anyone holding it is an admin. Do not
  read it yourself. Tell the human to run, in their own SSH session:
    sudo journalctl -u prism --no-pager | grep 'running at' | tail -1
    ssh -L 4517:127.0.0.1:4517 SERVER     # from their computer, then open http://127.0.0.1:4517/?t=TOKEN
  Anyone who can read the journal (the adm and systemd-journal groups) can see this token until the next restart.
  Once Google sign-in and an admin account exist (below), prism stops printing it to a log: the line says
  "admin token link not printed". To get it again, add -print-token to ExecStart and restart (then remove it). To
  turn the token link off altogether, add -no-token-link: everyone, admins included, signs in with Google.
- FIRST, before anything in the setup wizard: Settings > Posting and budget, uncheck "Post reviews
  automatically". It is on by default, and the wizard offers Model, GitHub and Repositories right away.
- The setup wizard opens for admins. Its steps are You, Database, Sign-in, Model, GitHub, Repositories, Done.
  Do only "You" now: enter ADMIN_EMAIL. That adds it as an admin member, so the human stays an admin after
  signing in with Google. Then Skip. "Run setup" in Settings reopens it.
- Public URL next: Settings > Google sign-in > Public URL = https://YOUR_DOMAIN (no path, no query, no trailing
  slash). It is used for the OAuth redirect, the webhook, trigger and Slack URLs, the review links in GitHub
  comments and statuses, and the cookies' Secure flag (set only when this starts with https://). Without it,
  prism shows http://127.0.0.1:4517 everywhere and leaves review links out.
- Google sign-in (the human, in Google Cloud Console):
  - OAuth consent screen: user type "Internal" keeps sign-in to the Workspace.
  - Create an OAuth client of type "Web application". Authorized redirect URI, exactly:
      https://YOUR_DOMAIN/auth/google/callback
    (Settings shows it with a Copy button. It must match exactly.)
  - Paste the client ID and client secret in Settings > Google sign-in, and set the allowed domain(s). Scopes are
    openid email profile.
- Accounts (Settings > Accounts): invite admins and members by email. An empty domain list means only invited
  people get in. It never means "any Google account". Domain sign-in needs a Google Workspace account on an
  allowed domain; a personal Google account with a company address is refused, so invite such people by email.
  A domain member you promote or unblock still needs their Workspace account.
  Blocking someone ends their sessions at once.
- Check: in a private window open https://YOUR_DOMAIN/, sign in with Google as ADMIN_EMAIL, and confirm the admin
  settings are visible.

STEP 8. MODEL PROVIDER, MODELS, BUDGET
- Settings > Model provider (or the wizard's Model step) shows the provider in use and runs a live check: for an
  API, the models the key can use; for Ollama, the host, the pulled models and whether the chosen one can call
  tools; for Claude Code, the CLI's version and login. The human can switch provider there, paste an API key
  (stored in Postgres, never shown again; a saved key wins over the env file) and pick the models.
- claudecode auth, in this order: CLAUDE_CODE_OAUTH_TOKEN in the service env at startup, then the token saved in
  Settings > Model provider, then the CLI's own login as the prism user. Use exactly one.
  - (a) env file: already done in step 5; restart prism after editing the file.
  - (b) Settings > Model provider: the human pastes it in the UI.
  - (c) CLI login: interactive, so the human runs it over SSH:
      sudo -u prism -H env PATH=/var/lib/prism/.local/bin:/usr/local/bin:/usr/bin:/bin claude
    then /login in the CLI. Afterwards check that /var/lib/prism/.claude exists and is owned by prism.
  Settings > Connections shows whether claude is found.
- Models: the main model comes from -model or PRISM_MODEL, the fast one from PRISM_FAST_MODEL; each provider has
  defaults (claudecode opus / sonnet, anthropic claude-opus-5-5 / claude-sonnet-5-5, openai gpt-6.2-sol /
  gpt-6.1-terra; ollama has none). Both can be changed in Settings > Model provider, from the provider's list or
  typed in.
- Budget: Settings > Model provider > monthly budget in USD (0 = no limit). It sums every run's estimated cost:
  for claudecode the CLI's estimate at list price, the only unit the CLI's caps accept (with ANTHROPIC_API_KEY or
  another API credential in prism's environment the CLI uses it ahead of any OAuth token and that is real spend;
  on a subscription it is a usage gauge, not a bill, and the app and its messages call it a "usage limit");
  for the Anthropic and OpenAI APIs prism's price table (an estimate; adjust it in /var/lib/prism/prices.json);
  for Ollama nothing. Once over it: triggered reviews are refused (the Action and Slack get 429; webhook deliveries get 200
  "not started: ..."), reviews started in the app ask for confirmation, mentions get a short "budget used up"
  (or "usage limit reached") reply, and thread replies, learning from merged PRs and nightly runs are skipped.

STEP 9. GITHUB
- Set YOUR_DOMAIN as prism's public URL first (Settings > Server), so the app's webhook can be turned on.
- GitHub App (the human does it, in the browser): Settings > GitHub. Type the org, keep or change the name
  (APP_NAME; app names are unique on GitHub; on a clash GitHub says so and the name can be changed there), click
  "Create on GitHub", then "Create GitHub App" on GitHub's page. GitHub returns to prism; click "Install on
  GitHub" and pick all repositories or only the listed ones (an org owner must approve if the human isn't one).
  prism then posts as APP_NAME[bot], mints its own one-hour installation tokens and asks only for:
      Metadata: read; Contents: read (clone/fetch)
      Pull requests: read and write (reviews, inline comments, replies, resolving threads)
      Issues: read and write (summary comment, eyes reaction, linked issues)
      Commit statuses: read and write, only if you tick the "prism" status when creating the app (optional:
        the "prism" status on every review, for branch protection; "Fail the status on high findings" needs it)
      Nothing else: no Administration, no Webhooks, no organization permissions. prism never needs admin rights.
  Contents: read is enough while "Let prism push changes" is off (the default); grant read and write on the app's
  page only if it will be turned on. Even then prism never pushes to a fork, a protected branch or ruleset, or CI
  and ownership files. prism uses only the app, never a personal token, a gh login or GH_TOKEN. Until the app is
  installed, prism says "GitHub not connected: create and install prism's GitHub App".
  People call prism on a pull request by mentioning the app: "@APP_NAME review", "@APP_NAME where is this used?"
  (also "@APP_NAME[bot]").
- Repositories (Settings > Repositories, or the wizard's Repositories step): add each OWNER/REPO. New repos get
  review automatically, on-demand, summary comment, follow-up (watch), skip drafts, learn links and learn merged
  ON, and hold and gate OFF. What a first test writes to GitHub:
  - Every review sets the "prism" commit status. It fails only when Gate is on.
  - Posting findings: held by the global switch from step 7 (and per repo by Hold).
  - With on-demand on, review commands and @APP_NAME requests from people with write access get an "eyes"
    reaction, and requests get a reply written by the model. Hold does not stop these.
  - A review started by the GitHub Action always posts and updates the summary comment, whatever the repo's
    summary-comment switch says.
  For a test that writes nothing but the status: use the webhook route, and turn off the summary comment,
  on-demand and follow-up for the test repo. Or run the first test on a test repo or test PR.
- Pick ONE trigger. A newer trigger for the same PR stops the older review, so two triggers fight each other.
  a) The GitHub App's webhook (it covers every repository the app is installed on; nothing to add per repo or
     org): Settings > GitHub > "Turn on the app’s webhook" points the app's webhook at
     https://YOUR_DOMAIN/hooks/github with a new secret; then the human ticks "Active" on the app's page on GitHub
     (GitHub's API can't switch it on). The Overview shows the app's webhook as on once a delivery arrives.
     Repos not listed in prism are ignored. A comment like "@APP_NAME review" or "@APP_NAME review quick" from
     someone with write access starts a review, and other comments mentioning @APP_NAME ("@APP_NAME where is this
     used?") are answered, when on-demand is on. Without a public URL prism polls instead (every 15 minutes, and
     for mentions every 5).
  b) GitHub Action:
     Settings > Integrations: generate a trigger token for each repo (prt_..., shown once). A repo's token
     reviews only that repo; avoid the all-repositories token, as any writer of one repo could read it.
     In each repo: secret PRISM_TRIGGER_TOKEN = its token; repository VARIABLE (not a secret) PRISM_URL =
     https://YOUR_DOMAIN. Copy the workflow shown in Integrations to .github/workflows/prism.yml. The runner
     must be able to reach YOUR_DOMAIN. Comment commands and mentions arrive through the app's webhook (or by
     polling), not through the Action.
- Slack (optional): Settings > Integrations. Create the Slack app from the manifest shown there. Request URL:
  https://YOUR_DOMAIN/hooks/slack. Paste the xoxb- bot token and the signing secret.

STEP 10. VERIFY
There is no health endpoint. Use these checks instead:
    curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:4517/            # 200: the UI
    curl -s -o /dev/null -w '%{http_code}\n' https://YOUR_DOMAIN/              # 200 through the proxy
    curl -s -o /dev/null -w '%{http_code}\n' https://YOUR_DOMAIN/api/settings  # 401 with Google sign-in on (403 without)
    curl -s -o /dev/null -w '%{http_code}\n' -X POST https://YOUR_DOMAIN/hooks/github   # 401 once the app's webhook secret is set (404 before)
    ss -ltnp | grep 4517                                                      # bound to 127.0.0.1 only
    systemctl is-active prism; journalctl -u prism -n 100 --no-pager | sed -E 's/([?&]t=)[A-Za-z0-9_-]+/\1REDACTED/g'
- End-to-end: open a small test PR in a listed repo. With the webhook, check the app's delivery log on GitHub (the
  app's settings > Advanced) (202 means
  started; "not started: ..." explains a refusal). With the Action, check the job summary. Then open the review in
  the app, read it, and post it by hand. Turn "Post reviews automatically" back on (and Hold off, and the test
  switches back) only after the human approves.
- Monitor:
  - disk: du -sh /var/lib/prism/repos /var/lib/prism/reviews /var/lib/prism/defaults /var/lib/prism/heads
    (repos/ only grows; defaults/ and heads/ hold at most a day of checkouts)
  - database size, as root:
      sh -c 'set -a; . /etc/prism/prism.env; set +a; psql "$PRISM_DATABASE_URL" -Atc "select pg_size_pretty(pg_database_size(current_database()))"'
  - spend: Settings shows this month's spend (or, on a subscription, estimated usage) against the budget
  - errors: journalctl -u prism
  - that the backups exist, are recent and are copied off the server

STEP 11. UPGRADES AND ROLLBACK
- prism doesn't shut down gracefully. A restart marks running and queued reviews as "interrupted", so upgrade
  when the app shows no review running.
- Upgrade: run /usr/local/sbin/prism-backup, then download and verify the new archive as in step 3, then:
    cp /usr/local/bin/prism /usr/local/bin/prism.prev
    install -o root -g root -m 0755 prism-NEWVERSION-linux-ARCH/prism /usr/local/bin/prism
    systemctl restart prism; journalctl -u prism -n 20 --no-pager | sed -E 's/([?&]t=)[A-Za-z0-9_-]+/\1REDACTED/g'
  The schema is created automatically. The admin link changes; Google sessions keep working.
- Rollback: install -m 0755 /usr/local/bin/prism.prev /usr/local/bin/prism; systemctl restart prism. If the old
  version misbehaves against the database, restore the dump taken before the upgrade.

STEP 12. SECURITY CHECKLIST
- Firewall, in this order so SSH is never locked out (ufw shown; use the same rules with firewalld):
    ufw allow from ADMIN_IP to any port 22 proto tcp     # or: ufw allow OpenSSH
    ufw allow 443/tcp
    ufw allow 80/tcp       # the proxy uses it for certificates and the HTTP-to-HTTPS redirect
    ufw enable
    ufw status
  Port 4517 is never opened. prism listens on 127.0.0.1 only.
- /etc/prism/prism.env is root:root 0600, /etc/prism/db-ca.pem is root:prism 0640, /etc/prism is root:prism
  0750, and the backup script is root:root 0700. The database is reachable only from this server, over TLS if
  remote. Backups are protected, and the secret key (PRISM_SECRET_KEY or /var/lib/prism/secret.key) is backed up
  separately from them: the saved secrets in a dump are encrypted with it.
- PRISM_UI_DIR is unset (development only).
- Rotation:
  - the app's webhook secret: "Turn on the app’s webhook" in Settings > GitHub again (it sets a new secret on GitHub too).
  - trigger tokens: regenerate in Settings > Integrations, then update the repository secrets at once.
  - the app's private key: prism keeps the key GitHub gave it at creation; nothing expires.
  - Claude token and API keys: rotate them where they live. In prism.env (option a): edit the file and restart, and don't also
    save it in Settings, because the env value wins again at the next start. In Settings (option b): paste the
    new one there. An API key saved in Settings wins over prism.env, so replace it in Settings.
  - Google client secret: replace it in Settings > Google sign-in.
  - database password: ALTER ROLE, then update prism.env and restart.
  - The admin link rotates on every restart.
- Posting stays held until the human has checked a test review.
- Finally, give the human a summary: what was installed where, which secret is in which file, how to get the
  admin link, how to upgrade, and anything you could not do.
```

## What you'll need to change

- [ ] `YOUR_DOMAIN`: the public host for prism, with DNS pointed at the server. It must be a whole host, not a path.
- [ ] `VERSION` and `ARCH`: the release you deploy (from https://github.com/Sumit189/prism/releases) and `amd64` or `arm64`.
- [ ] `PRISM_DATABASE_URL`: `DB_HOST`, `DB_PASSWORD`, the database name, `sslmode`, and `DB_CA_FILE` for a remote database.
- [ ] The secret key: `PRISM_SECRET_KEY` in prism.env (generated, `openssl rand -base64 32`) or `/var/lib/prism/secret.key`, and where its backup is kept.
- [ ] `ADMIN_EMAIL`, the allowed Google domain(s) and the people to invite.
- [ ] The Google OAuth client ID and secret, with redirect URI `https://YOUR_DOMAIN/auth/google/callback`.
- [ ] `APP_NAME`: the name of prism's GitHub App (people call prism with `@APP_NAME`), and who creates and installs it on the org.
- [ ] `PROVIDER` and its credentials: `CLAUDE_TOKEN` from `claude setup-token` or a CLI login as the `prism` user (claudecode), an API key (anthropic, openai, plus a base URL for a compatible endpoint), or `OLLAMA_HOST` and a pulled, tool-capable model (ollama).
- [ ] `OWNER/REPO`: the repositories to review, and which trigger to use (the app's webhook or Action).
- [ ] The monthly budget, and `PRISM_MODEL` / `PRISM_FAST_MODEL` if not the provider's defaults.
- [ ] `ADMIN_IP` for SSH, `SERVER` in the SSH tunnel command, and where backups are copied off the server.
- [ ] The `PATH` line in the unit, if `claude` is installed (claudecode only) somewhere other than `/var/lib/prism/.local/bin` or `/usr/local/bin`.
