# suluctl

Which of your requirements are proven by passing tests.

```bash
npx suluctl verify
```

Reads the spec documents, the test reports and the `@spec` markers in a
repository and prints which specs and requirements are passing, failing or
unverified, and what changed since the last run. `--html report.html` writes the
same as one page. No server and no account.

This package is a launcher: on first use it downloads the `suluctl` binary for
your platform from the project's GitHub release, checks it against a SHA-256
pinned in the package, and keeps it in your cache directory. It runs no install
script.

Commands, flags and the marker format: https://github.com/ellyZz/suluctl#readme
