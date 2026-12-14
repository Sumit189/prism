# Releasing

For maintainers: building the release binaries and a company's package. Back to the [README](../README.md).


```sh
scripts/release.sh            # version from `git describe --tags --always --dirty`
scripts/release.sh v1.2.0     # or name it
```

This cross-compiles pure-Go (`CGO_ENABLED=0`) binaries into `dist/`: for each target a folder
`dist/prism-<version>-<os>-<arch>/prism`, a `.tar.gz` of it and a CycloneDX SBOM (`.sbom.json`, the modules built
in, from `go version -m`; the release stops if one lists none), and `dist/SHA256SUMS` over the archives and the
SBOMs. The UI and prompts are embedded, so the single `prism` file is all you need. `prism -version` prints the
version.

Before building, `govulncheck` (pinned in the script) checks every target (`GOOS`/`GOARCH` of each) and writes
`dist/govulncheck.txt`; the release stops if a known vulnerability is reachable from prism's code on any of them.
With `PRISM_RELEASE_SIGNING_KEY` set to an SSH ed25519 private key (a relative path is fine), `SHA256SUMS` is signed
into `dist/SHA256SUMS.sig`; an old signature is always removed first, so a stale one never ships. The script needs
Go, `python3` (the SBOMs) and the network (govulncheck and its vulnerability database).

**A company's package.** For an organization with a commercial license, run the same script with its name:
`PRISM_LICENSEE="Example Corp" scripts/release.sh v1.2.0`. The binaries are built with `-X main.licensee=Example Corp`
(no "Reviewed by prism" footer, no free-use reminder, no anonymous stats; Settings and `prism -version` say who it is
licensed to), and everything goes to `dist/example-corp/` with the slug in every name
(`prism-v1.2.0-example-corp-darwin-arm64.tar.gz`, its SBOM, and that package's own `SHA256SUMS`, signature and
`govulncheck.txt`). The name may use letters, digits, spaces and `. , & ( ) + _ -`. Send the company that folder.

The archives are the ones listed under [Download](setup.md#install). Releases are signed when a signing key is configured;
the public key will be published here.

```sh
# with SHA256SUMS.sig and the published key in allowed_signers: check the sums are the release's
ssh-keygen -Y verify -f allowed_signers -I release@prismreview.dev -n prism-release -s SHA256SUMS.sig < SHA256SUMS
shasum -a 256 -c SHA256SUMS --ignore-missing     # Ubuntu: sha256sum -c SHA256SUMS --ignore-missing
tar -xzf prism-<version>-darwin-arm64.tar.gz
./prism-<version>-darwin-arm64/prism -db postgres://user:password@host:5432/prism
```

On a Mac, a binary downloaded with a browser is quarantined; clear that once with
`xattr -d com.apple.quarantine prism`. The binary still needs `git` and a model provider (the `claude` CLI on `PATH`, an API key or an Ollama host; see
[Install](setup.md#install)), prism's GitHub App (created and installed in Settings → GitHub) and a Postgres database (`-db`, see
[The database](setup.md#the-database)).
