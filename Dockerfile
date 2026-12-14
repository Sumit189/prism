# prism in a container: the Go binary plus the tools it runs at review time (git, the claude CLI).
# Used by docker-compose.yml; see "Run with Docker Compose" in docs/setup.md.
# The claude CLI is one model provider (Claude Code). The image runs the others without it:
#   docker run -e PRISM_PROVIDER=anthropic -e ANTHROPIC_API_KEY=... prism:local
#   docker run -e PRISM_PROVIDER=openai -e OPENAI_API_KEY=... [-e OPENAI_BASE_URL=...] prism:local
#   docker run -e PRISM_PROVIDER=ollama -e OLLAMA_HOST=http://host.docker.internal:11434 prism:local
# (plus PRISM_DATABASE_URL as in docker-compose.yml; GitHub is prism's own GitHub App, set up in the browser).

# The exact Go of go.mod's toolchain line: the golang image sets GOTOOLCHAIN=local, so it builds with its own Go and
# ignores that line. Bump both together.
FROM golang:1.26.12-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=docker
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /prism .

FROM node:26-bookworm-slim
# git for clones and worktrees, the claude CLI for the Claude Code provider. No gh and no ssh: prism talks to GitHub
# only through its own GitHub App (Settings > GitHub), and clones over https with the app's installation token
# passed to each git command in its environment, never in a git config or credential helper.
RUN apt-get update \
	&& apt-get install -y --no-install-recommends ca-certificates git \
	&& rm -rf /var/lib/apt/lists/* \
	&& npm install -g @anthropic-ai/claude-code \
	&& npm cache clean --force
COPY --from=build /prism /usr/local/bin/prism
USER node
ENV PRISM_HOME=/home/node/.prism
RUN mkdir -p /home/node/.prism
WORKDIR /home/node
EXPOSE 4517
# 0.0.0.0 inside the container only; docker-compose.yml publishes the port on 127.0.0.1 of the host.
ENTRYPOINT ["prism", "-host", "0.0.0.0", "-no-open"]
