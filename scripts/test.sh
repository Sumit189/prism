#!/bin/sh
# Runs the test suite against a throwaway Postgres in Docker (started once, reused after).
# Usage: scripts/test.sh [go test flags], e.g. scripts/test.sh -race -run TestLearnChat
set -e
if [ -n "$PRISM_TEST_DATABASE_URL" ]; then exec go test "$@" ./...; fi # your own database
name=prism-test-pg
port=55432
if ! docker inspect -f '{{.State.Running}}' $name 2>/dev/null | grep -q true; then
  docker rm -f $name >/dev/null 2>&1 || true
  docker run -d --name $name -e POSTGRES_USER=prism -e POSTGRES_PASSWORD=prism-test-only -e POSTGRES_DB=prism \
    -p 127.0.0.1:$port:5432 postgres:17-alpine >/dev/null
  until docker exec $name pg_isready -U prism -q; do sleep 1; done
fi
PRISM_TEST_DATABASE_URL="postgres://prism:prism-test-only@127.0.0.1:$port/prism?sslmode=disable" exec go test "$@" ./...
