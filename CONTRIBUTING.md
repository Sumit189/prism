# Contributing to prism

Thanks for helping. Bug reports, fixes and small focused improvements are welcome. For a larger change, open an issue
first so we can agree on the shape before you write it.

## Build and test

You need Go (the version in `go.mod`), `git`, and Docker for the test database.

```sh
go build -o prism .     # one binary; the UI and prompts are embedded
go vet .
scripts/test.sh         # every test, against a throwaway Postgres in Docker (started once, reused after)
scripts/test.sh -race -run TestLearnChat   # extra flags go to `go test`
node --check ui/*.js    # the UI is plain JavaScript with no build step
scripts/check.sh quick  # while you work: gofmt, vet, node --check and the tests of what you changed
scripts/check.sh full   # before you push: also staticcheck and every test with -race
```

`scripts/test.sh` starts a `postgres:17-alpine` container called `prism-test-pg` on `127.0.0.1:55432`. To use your
own database instead, set `PRISM_TEST_DATABASE_URL` and the script runs `go test` against it. The model providers and
GitHub are stubbed in tests, so no API key or network is needed.

The [developer guide](docs/guide.md) explains how the code is laid out, how a review travels through it, and how to
make common changes (section 7) and test them (section 8). The HTTP API is in [docs/api.md](docs/api.md). The map of
every subsystem, the rules every change keeps, the "one place per concern" table, the checklist for adding a feature,
and the check loop are in [docs/architecture.md](docs/architecture.md).

## Pull requests

- Keep a pull request to one change, with a regression test for a bug fix.
- Run `gofmt`, `go vet` and the tests before you push. CI runs the same.
- Update `README.md`, `docs/guide.md` or `docs/api.md` when you change what they describe.
- The database schema is edited in place; there are no migrations yet.
- Include this line in the pull request description: **I agree to the CLA in CONTRIBUTING.md**. A pull request
  without it can't be merged.

## Contributor License Agreement

prism is published under the Business Source License 1.1 and is also sold under commercial licenses. To keep both
possible, every contribution needs the following agreement. By including the line above in your pull request, you
agree to it for that contribution and any later changes you make to it.

1. "You" are the person submitting the contribution, or the organization you submit it for. "Licensor" is Sumit Paul,
   the licensor named in [LICENSE](LICENSE), and any successor to prism's copyright. A "contribution" is any code,
   documentation or other material you submit to this repository.
2. You grant the Licensor and recipients of software distributed by the Licensor a perpetual, worldwide,
   non-exclusive, no-charge, royalty-free, irrevocable license to reproduce, prepare derivative works of, publicly
   display, publicly perform, sublicense and distribute your contribution and such derivative works, under any
   license terms, including the Business Source License, its Change License, and proprietary commercial licenses.
   In particular, the Licensor may relicense your contribution.
3. You grant the Licensor and those recipients a perpetual, worldwide, non-exclusive, no-charge, royalty-free,
   irrevocable patent license to make, use, sell, offer to sell, import and otherwise transfer your contribution,
   for patent claims you can license that your contribution, alone or combined with prism, would infringe.
4. You keep the copyright in your contribution. Nothing here stops you from using it elsewhere.
5. You confirm that the contribution is your original work, or that you have the right to submit it under these
   terms (for example, your employer allows it), and that you will say so in the pull request if any part of it
   comes from someone else or is under another license.
6. The contribution is provided "as is", without warranties or conditions of any kind.
