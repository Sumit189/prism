# Run prism locally with an AI agent

This file holds a prompt you paste into an AI coding agent (Claude Code or similar) to get prism running on your own machine: macOS, Linux, or Windows through WSL2. The agent checks what you already have and asks before it installs, downloads or deletes anything. It never needs a secret from you: it generates the database password and never shows it, you sign in to your model provider yourself in your own terminal (or paste API keys into prism's Settings), and you create prism's GitHub App from prism's setup yourself, in two clicks.

```text
You are setting up prism on this machine so I can try it locally. prism is a self-hosted code review harness:
one Go binary with the web UI built in. It stores everything in Postgres, runs reviews with the model provider I
choose (the `claude` CLI, the Anthropic API, OpenAI or an OpenAI-compatible endpoint, or Ollama), and talks to
GitHub only through a GitHub App of its own that I create from its setup: never a personal token, the gh CLI's
login, GH_TOKEN or GITHUB_TOKEN. Work step by step. Before each step, say in one line what you are
about to do.

Rules for the whole job:
- Never install, upgrade, download or delete anything without asking me first.
- Never run sudo yourself, and never use sudo with npm. If a command needs sudo (apt, snap, systemctl, usermod),
  give it to me to run in my own terminal and wait for me to say done. Sign-ins (`claude`) are interactive
  too: I run them myself.
- Never pipe a downloaded script into a shell.
- Never show the database password or the full database address. When you show an address, mask it like
  `postgres://prism:****@127.0.0.1:DB_PORT/prism`. Don't print GH_TOKEN,
  GITHUB_TOKEN, CLAUDE_CODE_OAUTH_TOKEN, ANTHROPIC_API_KEY or OPENAI_API_KEY either. Checking whether they are set is fine.
- PRISM_DATA below means "${PRISM_HOME:-$HOME/.prism}": prism's data folder. If PRISM_HOME is set, use the same
  value on every prism command from now on.

STEP 1. Check this machine.
- Detect the OS and CPU with `uname -s` and `uname -m`. arm64 or aarch64 means arm64. x86_64 means amd64.
- Native Windows: if `uname` is not found (PowerShell or cmd), or `uname -s` starts with MINGW, MSYS or CYGWIN,
  this is native Windows. prism ships no Windows build and native Windows is untested. Stop and give me these
  steps instead:
  1. In an admin PowerShell: `wsl --install -d Ubuntu`. Reboot and create the Linux user.
  2. Install Docker Desktop. In Settings > Resources > WSL integration, turn on Ubuntu. (Or install Docker
     Engine inside Ubuntu. If systemd is off in WSL, start it with `sudo service docker start`.)
  3. Inside Ubuntu, install git and (if I use it) Claude Code again and sign in again (`claude`). Tools and logins
     on the Windows side do not carry over. prism needs no ssh keys or git credentials: it clones over https with
     its GitHub App's installation token.
  4. Work in the Linux home folder (~/), not under /mnt/c, which is slow.
  5. Start the agent inside Ubuntu and paste this prompt again.
- WSL2: if `uname -s` is Linux and `grep -qi microsoft /proc/version` succeeds, this is WSL2. Treat it as Linux,
  but expect no `xdg-open` (use -no-open later) and Docker through Docker Desktop's WSL integration.
- Check each of these and report what is present or missing in one short list:
  - Docker: `docker info` must succeed.
    - "Cannot connect to the Docker daemon": Docker is not running. Ask me to start Docker Desktop (macOS,
      WSL2), or on Linux to run `sudo systemctl start docker` (`sudo systemctl enable --now docker` to keep it
      on; WSL2 without systemd: `sudo service docker start`).
    - "permission denied ... docker.sock": my user is not in the docker group. Tell me to run
      `sudo usermod -aG docker $USER`, then log out and back in (or run `newgrp docker`), then restart this
      agent session from the new shell. Say that the docker group is root-equivalent. The other choice is that
      I run the docker commands with sudo myself.
    - WSL2 "The command 'docker' could not be found in this WSL 2 distro": turn on WSL integration for this
      distro in Docker Desktop.
  - git: `git --version`. Required. prism uses it for every clone, fetch and worktree.
  - The model provider. Ask me which one I want, and check only that one:
    - Claude Code (the default; uses my Claude subscription or an API key): see the next item.
    - Anthropic API: is ANTHROPIC_API_KEY set (don't print it)? If not, I paste the key in prism's Settings >
      Model provider (or the setup wizard's Model step) later. prism then runs with PRISM_PROVIDER=anthropic, or I
      pick it in the app.
    - OpenAI, or an OpenAI-compatible endpoint (Azure OpenAI, OpenRouter, vLLM, LM Studio): is OPENAI_API_KEY set
      (don't print it)? OPENAI_BASE_URL for a compatible endpoint. Same as above, with PRISM_PROVIDER=openai.
    - Ollama: `curl -s ${OLLAMA_HOST:-http://127.0.0.1:11434}/api/tags` lists the pulled models. prism needs one
      that supports tool calling (`ollama show <model>` lists "tools" under Capabilities). Do not pull a model
      without asking me: they are gigabytes. PRISM_PROVIDER=ollama, PRISM_MODEL=<that model>.
    With any of these three, Claude Code is not needed and the next item can be skipped.
  - Claude Code CLI (only for the Claude Code provider): `command -v claude` and `claude --version`, in the same
    kind of shell that will run prism. If you are Claude Code yourself, it is already installed, but prism needs it on the PATH of the
    terminal where prism starts. If it is missing: npm with a user-owned Node (for example from nvm):
    `npm install -g @anthropic-ai/claude-code`, or Anthropic's native installer from the Claude Code docs. If
    npm fails with EACCES, tell me and stop. Do not retry with sudo.
    It must be signed in once: I run `claude` and log in. On a headless machine or WSL2 it prints a URL to open
    in any browser. Another way: I run `claude setup-token` and paste the token into prism's Settings > Model
    provider later, or export it as CLAUDE_CODE_OAUTH_TOKEN. If CLAUDE_CODE_OAUTH_TOKEN is set, prism uses it first.
  - GitHub: nothing to install or set. prism connects to GitHub only through a GitHub App of its own, which I
    create in its setup (GitHub step): "Create on GitHub" opens GitHub with prism's manifest filled in, I click
    Create, then "Install on GitHub" lets me pick all repositories or only the ones I want reviewed. prism doesn't
    use the gh CLI, GH_TOKEN, GITHUB_TOKEN or any personal token, and needs no gh. The app asks for Metadata: Read,
    Contents: Read, Pull requests and Issues: Read and write (Commit statuses only if I tick the "prism" status);
    never admin permissions. Reviews
    post as the app's bot, `<app name>[bot]`, and people call prism on a pull request by mentioning the app, e.g.
    `@prismreview-app review`. prism never pushes to a repository unless an admin turns on "Let prism push
    changes" for it (off by default), which also needs Contents: Read and write.
  - Go: `go version`. Only needed to build from source. It must be 1.26 or newer (go.mod says `go 1.26.0`), and
    releases are built with go1.26.12 (go.mod's `toolchain go1.26.12`, also the Docker image's). Ubuntu 24.04's
    `golang-go` is 1.22, too old. Options: Go from go.dev/dl, or `sudo snap install go --classic`. Go 1.21 or newer
    with GOTOOLCHAIN=auto (the default) downloads go1.26.12 by itself on the first build (ask me first, it is a
    download). Or skip Go and use a release file.
  - Existing prism settings: is PRISM_DATABASE_URL set? Does PRISM_DATA/database.json exist? For each, show me
    only the host, port and database name, for example with
    `sed -E 's#://[^@]*@#://****@#' "${PRISM_HOME:-$HOME/.prism}/database.json"`. PRISM_DATABASE_URL overrides
    database.json. If either points to a database that is not a local `prism-db` container (a team or shared
    one), don't touch it: use a separate data folder for this trial, `export PRISM_HOME=$HOME/.prism-local`,
    use it on every prism command, and `unset PRISM_DATABASE_URL` in prism's terminal. Ask me before changing
    or overwriting either.
- If anything required is missing, tell me what it is and how it installs on this OS (Ubuntu: `sudo apt install
  git docker.io`), and ASK before installing.
- Git access: nothing to set up. prism clones over https with its GitHub App's installation tokens only. It ignores this machine's
  ssh keys, git credential helpers and global git config, so it never clones with my own login by accident.

STEP 2. Get the prism binary.
- If the current folder (or a folder I point you to) is the prism repo (it has go.mod, main.go and ui/), build
  it: `go build -o prism .`
  The UI is embedded, so this single `prism` file is all that's needed.
- Otherwise, use a release. Ask me for the version (VERSION, for example v1.2.0; the list is on
  https://github.com/Sumit189/prism/releases). RELEASE_URL is https://github.com/Sumit189/prism/releases/download/VERSION
  and each file is RELEASE_URL/<file>. Download only from there, over https. Releases exist only for macOS and
  Linux. Pick the file from STEP 1:
  - `prism-VERSION-darwin-arm64.tar.gz` (Apple silicon Mac)
  - `prism-VERSION-darwin-amd64.tar.gz` (Intel Mac)
  - `prism-VERSION-linux-amd64.tar.gz` (Linux or WSL2 on x86_64)
  - `prism-VERSION-linux-arm64.tar.gz` (Linux on arm64)
  Download that file and `SHA256SUMS` into a new empty folder. Verify before extracting:
  - macOS: `shasum -a 256 -c SHA256SUMS --ignore-missing`
  - Linux: `sha256sum -c SHA256SUMS --ignore-missing`
  If the check fails, stop and tell me. Do not run the file. The check only proves the download is complete,
  not who made it. If it passes: `tar -xzf` the file. It unpacks into a folder, so the binary is at
  `prism-VERSION-OS-ARCH/prism`. cd into that folder before running it.
  On a Mac, clear the download quarantine: `xattr -d com.apple.quarantine prism 2>/dev/null || true`
  (a file downloaded with curl has no quarantine flag, so "No such xattr" is fine).
- Confirm it runs: `./prism -version` prints `prism <version>` (`prism dev` for a plain source build).

STEP 3. Start Postgres in Docker.
- Look for an existing container and volume, by exact name:
    docker container inspect prism-db >/dev/null 2>&1 && echo container exists
    docker volume inspect prism-db >/dev/null 2>&1 && echo volume exists
  - Container exists: ask me whether to reuse it. Do not create a second one. Start it with
    `docker start prism-db`. If PRISM_DATA/database.json already points at it (127.0.0.1 and the port from
    `docker port prism-db 5432/tcp`), go straight to STEP 4. If not, or the password is lost, reset the
    password (below). Don't read the old password out of any file.
  - Only the volume exists: it keeps the password it was first created with and ignores a new one. Ask me
    whether to reuse it (start a container on it with the command below, then reset the password) or to use a
    new volume name instead of `prism-db`.
- Pick the host port, DB_PORT. Try 5432, then 5433, 5434 and so on. Do not use 55432: prism's own test script
  uses it (container prism-test-pg). A port is free when there is no listener:
  - macOS: `lsof -nP -iTCP:5432 -sTCP:LISTEN` prints nothing.
  - Linux: `ss -ltnH 'sport = :5432'` prints nothing.
  - Either: `nc -z 127.0.0.1 5432` fails.
- Check the image: `docker image inspect postgres:17-alpine >/dev/null 2>&1`. If it is missing, tell me it will
  download roughly 100 MB, then pull it.
- Create the container, generate the password and save the address in ONE shell command, so the password only
  ever lives in a shell variable. Replace DB_PORT with the chosen number. Do not echo the password.
    ( set -e; umask 077
      home="${PRISM_HOME:-$HOME/.prism}"; mkdir -p "$home"
      pw=$(openssl rand -hex 16)
      POSTGRES_PASSWORD="$pw" docker run -d --name prism-db -p 127.0.0.1:DB_PORT:5432 \
        -e POSTGRES_USER=prism -e POSTGRES_PASSWORD -e POSTGRES_DB=prism \
        -v prism-db:/var/lib/postgresql/data postgres:17-alpine >/dev/null
      printf '{"url":"postgres://prism:%s@127.0.0.1:DB_PORT/prism?sslmode=disable"}' "$pw" > "$home/database.json"
      echo "prism-db is up; address saved to $home/database.json" )
  What this does: the container listens on 127.0.0.1 only. The data lives in the named volume `prism-db`, so it
  survives if the container is removed. The password is 32 random hex characters (never a default like
  "password", "dev" or "choose-one") and needs no escaping in a URL. database.json is the same file
  `prism -db ...` writes, with mode 0600, so prism finds the address on every start.
  If openssl is missing, use `pw=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')` instead.
  If `docker run` fails with "port is already allocated" or "address already in use", run
  `docker rm prism-db` and repeat the whole command with the next free port.
- Reset the password (reusing a container or volume whose password is unknown), also in one command, without
  printing it:
    ( set -e; umask 077
      home="${PRISM_HOME:-$HOME/.prism}"; mkdir -p "$home"
      port=$(docker port prism-db 5432/tcp | head -1 | sed 's/.*://')
      pw=$(openssl rand -hex 16)
      printf "ALTER USER prism PASSWORD '%s';\n" "$pw" | docker exec -i prism-db psql -q -U prism -d prism
      printf '{"url":"postgres://prism:%s@127.0.0.1:%s/prism?sslmode=disable"}' "$pw" "$port" > "$home/database.json"
      echo "password reset; address saved to $home/database.json (port $port)" )
- Wait until Postgres accepts connections over TCP. Retry about once a second, for up to 60 seconds:
    docker exec prism-db pg_isready -h 127.0.0.1 -U prism -d prism -q
  Check over TCP, not the default socket: on first start the image runs a short-lived setup server on the
  socket only, and a socket check can say ready too early. If it never gets ready, show me
  `docker logs prism-db` and stop.

STEP 4. Start prism.
- First make sure no prism is already running: `pgrep -x prism` must print nothing. If one runs, ask me. Never
  run two prism servers on one database. Even a second start that then fails on the port marks the first
  server's running reviews as interrupted.
- The address is already saved, so the start command is just:
    ./prism
  (plus PRISM_HOME=... if set, and -port / -no-open if needed). On first start prism creates its tables by
  itself. There is nothing to migrate.
- Explain the two other ways to give prism the database, and why we didn't use them:
  - `./prism -db 'postgres://prism:DB_PASSWORD@127.0.0.1:DB_PORT/prism?sslmode=disable'` saves the address to
    PRISM_DATA/database.json on the first start, the same as STEP 3. But the password then sits in shell history
    and in `ps` output while prism runs.
  - `PRISM_DATABASE_URL` set to the same address. It wins over database.json, is never saved, and must be set on
    every start, so the password ends up in the environment or a shell rc file. If both are given, -db is used
    for that run and nothing is saved.
  `sslmode=disable` is right here because the local container has no TLS.
- Useful flags: `-port` (default 4517), `-no-open` (don't open a browser), `-provider` (claudecode, anthropic,
  openai, ollama or litellm; or PRISM_PROVIDER), `-model` (the main model, or PRISM_MODEL; each provider has a default
  except Ollama). Keep the default `-host 127.0.0.1`. Do not use 0.0.0.0, not even on WSL2: the token link is the
  only way in, and it would be on the network.
- On headless Linux or WSL2 there may be no `xdg-open`: add `-no-open` and I open the link myself.
- Do not start it with a PR link (`./prism <PR link>`) on this first run. That starts a review before I can turn
  off automatic posting (see STEP 5).
- Keep it where I can see and stop it.
  - Preferred: give me the exact command to run in a separate terminal window, from the folder that holds the
    binary. It runs in the foreground there and Ctrl+C stops it.
  - If I ask you to run it: start it in the background with the log inside PRISM_DATA (never inside a git
    working tree, since the log holds the admin link):
      umask 077; nohup ./prism -no-open > "${PRISM_HOME:-$HOME/.prism}/prism.log" 2>&1 & echo $!
    Note the printed number as PID. Check the log once a second, for up to 30 seconds, until it contains
    "running at". If `kill -0 PID` fails first, prism exited: show me the log and go to STEP 7.
    Optional check: `curl -s -H "X-Token: TOKEN" http://127.0.0.1:PORT/api/me` returns JSON with
    "admin":true (without the token it returns 403). Tell me the PID and that `kill PID` stops it, and to delete
    prism.log after stopping. When you show process info, use `pgrep -x prism`, not `pgrep -fl` or `ps` with
    full command lines.

STEP 5. Hand me the link and the first steps in the app.
- prism prints a line like:
    prism <version> running at http://127.0.0.1:4517/?t=TOKEN
  Give me that full link. The token is new on every start, so old links and open tabs stop working after a
  restart ("bad or missing token: open the link printed in the terminal"). The link always signs me in as admin.
  Treat it like a password.
- WSL2: open the link in the Windows browser. If 127.0.0.1 doesn't load, try the same link with `localhost` in
  place of 127.0.0.1 (keep `?t=TOKEN`). If that fails too, set `networkingMode=mirrored` (or
  `localhostForwarding=true`) in %UserProfile%\.wslconfig and run `wsl --shutdown`.
- What to do first in the app:
  1. A setup wizard opens on "Create account": I enter my name (optional) and work email, which becomes prism's
     first admin. This step is required (prism refuses other changes until it is done). The Database step after
     it just confirms the database from STEP 3. The GitHub step creates prism's GitHub App
     on GitHub and then installs it on the repositories I pick; it waits until the app is installed, and warns if
     someone widened its permissions on GitHub. The rest (Sign-in (Google), Model, Repositories, Done) can be skipped:
     locally I can press "Skip setup", because prism keeps using this machine's Claude Code login (or the
     provider and keys from its environment); then I create and install the GitHub App in Settings > GitHub. With an API provider or Ollama, the Model step
     is where I pick the provider, paste the key or host and see the models it found. "Run setup" in Settings brings it back.
  2. BEFORE any review: open Settings, then "Posting and budget", and untick "Post reviews automatically".
     Automatic posting is ON by default. Without this, every finished review posts its findings to GitHub as
     the GitHub App's bot, including PRs I just paste in. With it off, each review stops at a Post step where I pick
     and edit comments. It does not stop follow-up replies on listed repositories (item 4).
  3. Optional, same page: set a "Monthly usage limit" ("Monthly budget" when runs are billed), in USD.
     Empty means no limit. Every model run counts at its estimated cost. On a Claude subscription that is only a
     measure of usage, not a bill; with an API key it is real spend (estimated from prism's price table for the
     Anthropic and OpenAI APIs); Ollama costs nothing.
  4. Adding a repository is optional for a trial: pasting PR links works without it. If I add one (Settings,
     Repositories): untick "Index it now" (it uses the model), leave "Hold comments for a person" on, and untick
     "Follow up on prism's comments" and "Learn from merged pull requests". Follow-up answers replies and
     resolves threads on GitHub by itself, every 15 minutes, even with posting off or Hold on.
  5. Paste a link to a pull request in a repo I own or a test fork, and start a review with the Quick depth.
     It is the lightest run, about a quarter of a standard review. Anything I post from the Post step is public
     on that PR under my GitHub account. Deep reviews use about 2-3 times the model usage of a standard one and ask to confirm.

STEP 6. Tell me how to stop, restart and clean up.
- Stop prism: Ctrl+C in its terminal (or `kill PID` if you started it in the background). A review that was
  running when it stopped is marked as ended on the next start.
- Restart: first check `pgrep -x prism` prints nothing. Then run `./prism` from the folder that holds the
  binary, with the same PRISM_HOME (and the same PRISM_DATABASE_URL, if I used that) and the same -port and
  -no-open flags as before. The address is remembered, so no -db is needed. Get the new link from the output;
  the old one no longer works.
- If a restart prints "prism ... has no database yet" with a `docker run` suggestion (container prism-db,
  password choose-one) and the link opens a Database step: do NOT create that container and do not paste a new
  address. The data is still in the prism-db volume. prism just didn't find the saved address, usually because
  PRISM_HOME differs. Stop prism, use the same PRISM_HOME, or run the password reset from STEP 3 to write
  database.json again.
- Stop and start the database: `docker stop prism-db` and `docker start prism-db`.
- Remove the database container: `docker rm -f prism-db`. The data stays in the `prism-db` volume. Ask me first.
- Delete all prism data for good: `docker volume rm prism-db`. This is permanent: every review, setting, rule
  and the spend history is gone. ASK me and wait for a clear yes before you run it.
- PRISM_DATA holds git clones, review scratch folders and the model runs' logs, which prism rebuilds, database.json,
  which holds the database address and password, and secret.key, the key the secrets saved in Settings (tokens, API
  keys, the GitHub App's private key) are encrypted with in the database (unless PRISM_SECRET_KEY is set). Ask
  before deleting anything there. Keep database.json unless the volume is deleted too. If it is lost, the password
  reset in STEP 3 writes a new one. secret.key can't be rebuilt: back it up, and never delete it while the volume
  is kept. Starting prism with a different PRISM_HOME silently creates a new secret.key there: prism starts, but every
  saved secret reads as empty and admins see "stored secrets can't be decrypted". Then stop prism and start it again
  with the original PRISM_HOME (or copy the original secret.key into the new one); don't enter the secrets again
  unless the original key is lost.

STEP 7. If something fails, check these first.
- "listen: ... (is prism already running? try -port)": find what owns the port:
  `lsof -nP -iTCP:4517 -sTCP:LISTEN` (Linux: `ss -ltnp 'sport = :4517'`). If it is prism, stop it (Ctrl+C or
  `kill PID`) and start again. Never run a second prism on the same database. Use `-port 4599` (or any free
  port) only when a different program holds 4517.
- Postgres port in use, or "port is already allocated": pick the next free port as in STEP 3 and use the same
  port in the saved address.
- "Cannot connect to the Docker daemon", "permission denied ... docker.sock", or docker missing in WSL2: see
  the Docker checks in STEP 1.
- prism prints "has no database yet" and a `docker run` suggestion, and the link opens onboarding at the
  Database step: it found no database address. See STEP 6. Do not create the suggested container.
- "can't use the database: ...": wrong password or port, or the container isn't ready yet. Check
  `docker ps`, run the pg_isready command from STEP 3 again, and compare the masked address with
  `docker port prism-db 5432/tcp`. If the password is wrong, run the password reset from STEP 3.
- The Overview page shows red Setup dots, or reviews fail to start: the model provider isn't ready. Settings >
  Model provider (or the wizard's Model step) runs a live check. Claude Code: `claude` is missing from PATH in
  prism's terminal or not signed in; I run `claude` once and log in, then restart prism. An API provider: the key
  is missing or wrong. Ollama: it isn't running, the model isn't pulled, or the model can't call tools.
- "GitHub not connected: create and install prism's GitHub App": no app yet, or it isn't installed anywhere. I
  create it and install it in Settings > GitHub. GH_TOKEN, a personal token and a gh login don't count.
- Reviews can't read the PR, clone, or post: the app isn't installed on that repository, or someone narrowed its
  permissions. Settings > GitHub shows the app's installations and warns about missing permissions; "Install on
  GitHub" adds repositories.
- No browser opened (headless Linux, WSL2): expected. Copy the printed link into a browser.

When you are done, give me a short summary: where the prism binary is, the container and volume names, the
Postgres port, the port prism runs on, PRISM_HOME if not the default, the command to start it again, and the
current link. Never include the database password.
```

## What you may need to change

- **Ports.** prism uses 4517 and Postgres uses 5432. If 5432 is taken, the agent picks 5433 or the next free port. It skips 55432, which prism's test script uses. If 4517 is taken by something other than prism, start with `-port 4599` or another free port.
- **Password placeholder.** `DB_PASSWORD` is generated by the agent and never shown. It lives only in `~/.prism/database.json` (mode 0600) and the container. If it is lost, or you reuse an old `prism-db` volume, the agent resets it with the password reset in STEP 3.
- **Data folder.** Set `PRISM_HOME` to keep caches and the saved database address somewhere other than `~/.prism`, for example `~/.prism-local` if `~/.prism` already points at a shared database. Use the same value on every start. The Docker volume `prism-db` holds the real data (reviews, settings, rules, spend).
- **Release location.** If you don't build from source, releases come from `https://github.com/Sumit189/prism/releases/download/VERSION/…`; replace `VERSION` with the release you want (or `RELEASE_URL` with your own mirror).
