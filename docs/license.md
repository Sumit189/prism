# License and privacy

The license in plain words, and the one connection prism makes to us. The legal text is [LICENSE](../LICENSE). Back to the [README](../README.md).


## License

prism is source-available under the [Business Source License 1.1](../LICENSE). You can read, build, modify and try it
freely. Production use is free for:

- individuals, and organizations where at most **5 people** authored pull requests to repositories that are not
  publicly available that prism reviewed in any 30 days (bots and automation accounts don't count);
- reviewing **public repositories** only;
- **non-profits**, and schools and universities for teaching or research.

Anyone else running it in production needs a commercial license: https://prismreview.dev/contact. You may not offer
prism to others as a hosted code-review service. Each version becomes Apache 2.0 four years after it's published.

There are no license keys, and prism never blocks anything for licensing: the free build has full review quality and
every feature. Its review summaries always end with a "Reviewed by prism" line, and Settings → License shows the
active PR authors free use is measured by (last 30 days, private repositories, bots excluded). When there are more than
5, admins see a reminder: production use by organizations with more than 5 active PR authors on private repositories
needs a commercial license — contact us.

Companies with a commercial license get their own package, built for them: the same prism, with no "Reviewed by
prism" footer, no reminder and no anonymous stats, and Settings shows who it is licensed to.

## Privacy: anonymous stats

The free build sends anonymous stats once a day, and that is the only connection prism makes to us. About two minutes
after it starts and then every 24 hours it sends a single `POST https://analytics.prismreview.dev/v1/ping` with exactly
this JSON:

```json
{"install":"inst_3f9c…","version":"1.2.0","os":"linux","arch":"amd64","authors":"6-10","repos":"1-5"}
```

`install` is a random ID made by your prism (kept in its database); `authors` is the active PR authors (last 30 days,
private repositories, bots excluded) and `repos` the listed private repositories, both as a range: `0`, `1-5`, `6-10`,
`11-25`, `26-50`, `51-100` or `101+`. Nothing else: no names, repositories, code, emails or settings. If the answer
names a newer release, admins see "prism x.y.z is available".

In the free build anonymous stats are always on: there is no setting or environment variable that turns them off.
They never block anything: each send waits at most 5 seconds, is not retried before the next day, and goes through
`HTTPS_PROXY` when that is set. If a firewall blocks them, prism keeps working; the failure is logged only with
`PRISM_DEBUG=1`. Settings → Server shows the exact document the next send carries and when the last one went.
Company packages never send anonymous stats.
