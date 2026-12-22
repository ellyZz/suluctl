# suluctl

**Which of your requirements are proven by passing tests?** `suluctl verify` answers from the repository alone: no server, no account, no network.

```bash
suluctl verify                      # what is passing, failing, unverified, and what changed since the last run
suluctl verify --html report.html   # the same as one page you can open or attach to a CI job
suluctl verify --gate               # exit 1 when a requirement is failing
```

It reads your spec documents (`openspec/specs`), your test reports (JUnit XML or
allure-results) and a comment that links a test file to a requirement:

```java
// @spec user-auth#Password reset
```

More in [`suluctl verify`](#suluctl-verify).

The same binary also streams allure-results and JUnit XML reports into [Sulu TMS](https://aisulu.dev). No per-framework adapter is needed — the server detects and parses every file format automatically. Drop it into any CI pipeline and results appear in Sulu in seconds.

## Install

**a) One-liner (Linux / macOS):**

```sh
curl -fsSL https://raw.githubusercontent.com/ellyZz/suluctl/main/install.sh | sh
```

**b) Download a binary** from [GitHub Releases](https://github.com/ellyZz/suluctl/releases) — choose the archive for your OS and architecture, extract, and place `suluctl` on your `PATH`.

**c) Docker:**

```sh
docker run --rm -v "$PWD:/work" -w /work \
  -e SULU_URL -e SULU_TOKEN -e SULU_PROJECT_ID \
  ghcr.io/ellyzz/suluctl:latest upload --results ./allure-results
```

## Quickstart: send results to Sulu

```bash
export SULU_URL=https://sulu.example.com
export SULU_TOKEN=<api token>      # Profile → API keys
export SULU_PROJECT_ID=1

# one-shot upload after a run
suluctl upload --results ./allure-results --launch-name "nightly $(date +%F)"

# near-live streaming around the test command
suluctl watch --results ./allure-results -- mvn test
```

## Logs in your Sulu launches

By default a test report carries **no log output** — console logs live in CI, not in the report
files suluctl uploads. So if your tests log plenty but the launch's Logs panel is empty, that's
expected until you turn one of these on. There are two ways; use either or both:

| You want | Use | Granularity | Setup |
|---|---|---|---|
| The **whole run's console** in the launch — any language | `suluctl watch` | launch-level | none — on by default |
| **Per-test** logs under each result | `suluctl init` | per test result | one-time scaffold (Java: log4j2 or logback) |

**1) Whole-run console — `watch` (zero setup, any stack).** Run your tests *through* `watch`
(not `upload` after the fact) so suluctl can tee the console:

```bash
suluctl watch --results ./allure-results -- mvn test   # or ./gradlew test, pytest, npx playwright test …
```

The run's stdout/stderr appear in the launch's **Logs** panel (stdout→`INFO`, stderr→`ERROR`),
**streamed live** while the tests run. On by default — disable with `SULU_SHIP_CONSOLE=false`. ⚠️ It ships **all** console output, so don't
print secrets. (Details: [Console logs](#console-logs-launch-scoped).)

**2) Per-test logs — `init` (Java: log4j2 or logback).** For logs under *each individual test
result*, the framework has to attach them in-process. `suluctl init` wires that for you from
whichever logging framework your build declares:

```bash
suluctl init                                 # detects log4j2 / logback → scaffolds a SuluLogAppender
                                             # + per-test flush, then prints the XML snippet to register it
suluctl watch --results <dir> -- <test cmd>  # run → per-test logs now attach to each result
```

Paste the printed snippet into your logging config — `log4j2.xml` (a `<SuluLog>` appender **and**
`<Configuration packages="…">`) or `logback-test.xml` (an `<appender class="…SuluLogAppender">`;
logback resolves by class name, so no `packages=` equivalent is needed). suluctl can't safely merge
your XML, so it prints the exact snippet to paste.
**pytest / Playwright** already attach per-test logs via `allure-pytest` / `allure-playwright` — no
extra work. **xUnit** is planned. (Details: [Per-test logs](#per-test-logs-init).)

> **Logs still not showing?** ① You ran via `watch`, not a bare `upload` (only `watch` can tee the
> console). ② For per-test, the appender is registered: log4j2 needs `<SuluLog>` **plus**
> `packages="<your glue package>"`; logback needs the `<appender class="…">` **and** an
> `<appender-ref ref="SuluLog"/>` inside `<root>`. ③ `init` skipped the appender because neither
> framework appeared in your build file — logback often arrives transitively (e.g. via
> `spring-boot-starter-test`); declare it explicitly and re-run `suluctl init --force`. ④ The Allure
> attachment must be named `log` with MIME exactly `text/plain` — the scaffolded glue does this; a
> hand-rolled one must match.

## Configuration

| Env var | Flag | Required | Meaning |
|---|---|---|---|
| `SULU_URL` | `--url` | yes | Base URL of your Sulu instance, e.g. `https://sulu.example.com` |
| `SULU_TOKEN` | `--token` | yes | User API token (Profile → API keys in Sulu) |
| `SULU_PROJECT_ID` | `--project` | yes | Numeric project ID to upload results into |
| `SULU_LAUNCH_NAME` | `--launch-name` | no | Launch name; server assigns a default when omitted |
| `SULU_LAUNCH_UUID` | `--launch-uuid` | no | Upload into an existing launch by its `clientUuid` (a plain UUID). **Set automatically by Sulu Jobs** (the dispatched workflow receives `SULU_LAUNCH_UUID`); leave unset for normal runs to create a fresh launch. See [Sulu Jobs](#sulu-jobs). |
| `SULU_RUN_KEY` | `--run-key` | no | Key of the CI run, see [CI runs](#ci-runs) |
| `SULU_SUITE` | `--suite` | no | Suite name: every suite of a CI run gets its own launch |
| `SULU_VARIANT` | `--variant` | no | What sets this job's tests apart from the same tests in another job, e.g. a browser |
| — | `--env` | no | Environment label attached to the launch |
| — | `--tag` | no | Tag name (repeatable, e.g. `--tag smoke --tag nightly`) |
| — | `--env-var K=V` | no | Custom environment variable recorded on the launch (repeatable) |
| — | `--insecure` | no | Skip TLS certificate verification — for on-prem self-signed certs only; prefer adding your CA to the trust store |
| — | `--clean` | no | `watch` only — empty the results directory before starting the test command |

## Exit codes

| Command | Code | Meaning |
|---|---|---|
| `upload` | `0` | Every file was accepted, and at least one of them is a test report. Ignored and duplicate files are fine. |
| `upload` | `1` | A file failed, no test report was found, or the upload broke off: auth failure (401/403), quota exceeded (402), conflict (409), or exhausted retries. The other files are still imported, and the summary names each failed file with the reason. |
| `upload` | `2` | Usage error (bad flags / missing required config) |
| `watch` | the wrapped command's exit code | Always relays the test command's exit code: `127` if the command cannot be started, `130` if killed by a signal. Import problems are printed but do not change it. If Sulu is unreachable, `watch` degrades to a transparent wrapper and still returns the test command's exit code. |

## CI runs

All jobs of one CI run upload into **one launch**, and a re-run continues it. In
GitHub Actions and GitLab CI this needs no settings: `suluctl` takes the run,
branch, commit and pull request from the variables of the CI system.

- **Parallel jobs** each run `suluctl`; the launch ends when the last one is done.
- **Several suites** in one run, such as API and UI tests: `--suite api` and
  `--suite ui` give each its own launch.
- **The same tests in several jobs**, such as two browsers: `--variant chrome`
  and `--variant firefox` keep their results apart.
- **Outside CI**, without a run key, every upload gets its own launch.

Sharing a launch between jobs needs a Sulu server that supports it. With an older
one, every upload creates its own launch, as before.

### GitHub Actions

```yaml
jobs:
  test:
    runs-on: ubuntu-latest
    strategy:
      fail-fast: false
      matrix:
        shard: [1, 2, 3]
    env:
      SULU_URL: ${{ secrets.SULU_URL }}
      SULU_TOKEN: ${{ secrets.SULU_TOKEN }}
      SULU_PROJECT_ID: ${{ secrets.SULU_PROJECT_ID }}
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-node@v4
      - run: npm ci && npx playwright install --with-deps
      - run: npx playwright test --shard=${{ matrix.shard }}/3 --reporter=junit
        env:
          PLAYWRIGHT_JUNIT_OUTPUT_NAME: test-results/junit.xml
      - name: Send results to Sulu
        if: ${{ !cancelled() }}   # also when tests failed
        run: |
          curl -fsSL https://raw.githubusercontent.com/ellyZz/suluctl/main/install.sh | sh
          suluctl upload --results test-results
```

### GitLab CI

Set `SULU_URL`, `SULU_TOKEN` and `SULU_PROJECT_ID` under *Settings → CI/CD →
Variables*; jobs get them by themselves.

```yaml
test:
  image: maven:3-eclipse-temurin-21
  script:
    - curl -fsSL https://raw.githubusercontent.com/ellyZz/suluctl/main/install.sh | sh
    - suluctl watch --results target/surefire-reports -- mvn test
```

### Another CI system

Pass a run key that is the same in all jobs and re-runs of one run, and whatever
else you want to see on the launch. For example in Jenkins:

```groovy
withEnv(["SULU_RUN_KEY=jenkins:${env.JOB_NAME}:${env.BUILD_NUMBER}",
         "SULU_BRANCH=${env.BRANCH_NAME}", "SULU_COMMIT=${env.GIT_COMMIT}",
         "SULU_WORKFLOW=${env.JOB_NAME}", "SULU_RUN_URL=${env.BUILD_URL}"]) {
    sh 'suluctl upload --results build/test-results'
}
```

These values can be set in any CI system, and win over the detected ones:

| Env var | Flag | Meaning |
|---|---|---|
| `SULU_CI_PROVIDER` | `--ci-provider` | CI system |
| `SULU_REPOSITORY` | `--repository` | Repository, e.g. `acme/shop` |
| `SULU_BRANCH` | `--branch` | Branch |
| `SULU_TARGET_BRANCH` | `--target-branch` | Target branch of the pull request |
| `SULU_DEFAULT_BRANCH` | `--default-branch` | Default branch of the repository |
| `SULU_COMMIT` | `--commit` | Commit SHA |
| `SULU_TITLE` | `--title` | Title of the pull request or commit |
| `SULU_ACTOR` | `--actor` | Who started the run |
| `SULU_PR_NUMBER` | `--pr-number` | Pull request number |
| `SULU_PR_URL` | `--pr-url` | Pull request link |
| `SULU_WORKFLOW` | `--workflow` | Workflow or pipeline name |
| `SULU_RUN_URL` | `--run-url` | Link to the CI run |
| `SULU_RUN_ATTEMPT` | `--run-attempt` | Attempt of the run, from 1. GitLab reports it since version 19.3. |

Only these values are sent, never the rest of the environment.

## How it works

- **`upload`** creates an import session on the Sulu server, then uploads files in batches (up to 100 files / 190 MB per request; files larger than 50 MB ride alone). After all batches are sent, it finishes the session and prints a summary with a direct link to the new launch.
- **`watch`** polls the results directory every 2 seconds and uploads files once their size and modification time are stable across two consecutive scans. Changed files are re-uploaded — the server deduplicates identical files by checksum and collapses rewritten results by test identity (historyId). Every 5 minutes it tells the server that the session is alive, so a long silent test does not end the launch. Captured console output ships on the same 2-second cadence, so it appears in the launch's Logs panel while the tests are still running. If Sulu is unreachable, `watch` runs the test command transparently and exits with its exit code.
- **The server handles format detection** — allure-results JSON, allure container JSON, JUnit XML, and ZIP archives are all parsed server-side. Other files are ignored and listed in the summary.

### Sulu Jobs

When a run is triggered by a **Sulu Job** (`/app/jobs`), Sulu pre-creates the launch and forwards
its UUID to the workflow as `SULU_LAUNCH_UUID`. `suluctl` reads that env var automatically and sends
it as the import `clientUuid`, so results land **in the Job's launch** instead of a separate one —
no extra configuration needed. `finish` then finalizes that same launch.

- Works for both `upload` and `watch`.
- The value must be a **plain UUID** (Jobs always supply one). On reuse, the server keeps the Job's
  launch name, so `--launch-name` is a no-op.
- **Same-project rule:** the Job must live in the same project as `SULU_PROJECT_ID` — otherwise the
  server rejects the upload with **403** (`clientUuid belongs to a launch in another project`).
- **Avoid pre-seeding:** dispatch the Job **without** a test-case / test-plan selection. A selection
  pre-seeds `PENDING` rows that the import won't claim, leaving duplicate/orphan rows in the launch.

### Console logs (launch-scoped)

`suluctl watch` ships the wrapped command's stdout/stderr to Sulu as
**launch-scoped logs** — they appear in the launch's Logs panel. This is
**on by default** and works for any language/framework, since suluctl just
tees the console of whatever you run.

- **Streams live**: captured lines are shipped every ~2 seconds during the run
  (a trailing line without a newline ships right after the command exits), so
  the Logs panel fills in near-real-time instead of at the end of the run.
- Disable with `--ship-console=false` or `SULU_SHIP_CONSOLE=false`.
- stdout lines are recorded at `INFO`, stderr at `ERROR`.
- Capture is best-effort: if Sulu is unreachable, your test command's exit
  code is never affected. A transient outage delays shipping — pending lines
  are retried on later ticks. Rare edge: if a POST lands but its response is
  lost, the retry can duplicate that chunk (retrying is favoured over losing
  lines).
- The un-shipped backlog is capped at ~50 MB / 200k lines. Past the cap
  (reachable only while Sulu stays unreachable long enough for the backlog to
  grow that large), capture stops for the rest of the run and the logs carry a
  truncation warning.
- **JUnit XML uploaders:** if the uploaded XML contains `<system-out>`/`<system-err>`,
  the server ships those suite-level lines a second time (as `junit-import-suite` source)
  — console output can appear twice in the Logs panel for JUnit XML runs.

> ⚠️ **Security:** console output is sent to Sulu as-is. Do not print secrets,
> tokens, or PII in tests — or set `SULU_SHIP_CONSOLE=false`.

> ℹ️ This is **launch-scoped** (the whole run's console). For **per-test** logs
> in each result's Logs panel, use your framework's Allure log integration
> (see `suluctl init`).

### `suluctl init`

Scaffold the Sulu allure-glue into an existing test project, then print the exact
`suluctl watch` command to run.

```
suluctl init [--framework testng|junit5|playwright|pytest|xunit] [--package P] [--dry-run] [--force]
```

- Autodetects the framework from your build files; `--framework` overrides.
- Drops the glue (idempotent — re-run is safe; `--force` overwrites managed files).
- Auto-patches `package.json` / `*.csproj`; prints the snippet for Gradle / Maven / `pyproject.toml` / `playwright.config.ts`.
- `--package` (Java only) sets the glue package; defaults to your tests' base package, else `sulu`.

Caveats: **Playwright** specs must import `test` from `./support/sulu`; **xUnit** has no
auto-binding — apply `[SuluTest("<id>")]` to tests or no results are produced.

### Per-test logs (init)

`suluctl init` can also wire **per-test** log capture so each test's log output
shows in that result's Logs panel in Sulu.

- **Java (log4j2):** `init` scaffolds a `SuluLogAppender` and a per-test flush, and
  prints the `log4j2.xml` registration to add (a `<SuluLog>` appender +
  `<Configuration packages="…">`). Requires `log4j-core`.
- **Java (logback):** same glue, logback flavor — an `AppenderBase<ILoggingEvent>`
  with the identical per-thread buffer. `init` prints the `logback-test.xml`
  registration to add (`<appender name="SuluLog" class="<pkg>.SuluLogAppender">` with
  an `<encoder><pattern>`, plus `<appender-ref ref="SuluLog"/>` inside `<root>`).
  Requires `logback-classic`. There is no `packages=` equivalent — logback resolves
  appenders by class name.
- **Neither detected:** the appender is skipped and `init` says so, naming both
  options. The check greps your build file, so a logging framework that arrives only
  transitively (e.g. logback via `spring-boot-starter-test`) is invisible to it —
  declare it as a test dependency and re-run `suluctl init --force`.
- **If both are present:** log4j2 wins; `init` prints a note. Drop `log4j-core` to use
  logback instead.
- **pytest / Playwright:** logs are already captured by `allure-pytest` /
  `allure-playwright` — `init` just reminds you to enable capture.
- **xUnit / JUL:** per-test log capture is planned for a later release.

> ℹ️ This is **per-test** (each result's Logs panel). For the **whole-run console**
> regardless of framework, use `suluctl watch` (see *Console logs* above).

> Capture is per **test thread** — logs emitted on other threads (executors, async
> callbacks) are not attached in this version. The buffer is drained when a test
> finishes, so anything logged on the same thread *between* tests (e.g. a class-level
> `@AfterAll`/`@AfterClass`) lands at the head of the next test's log.

### `suluctl up` — Sulu on your machine

Runs Sulu for one user, in one process, with its data in one SQLite file. No
account, no license key, and nothing is sent anywhere.

```bash
suluctl up
```

A binary built from this repository alone carries no web interface — the Sulu
frontend lives elsewhere and has its own license — so pass one with
`--frontend <dir of a built Sulu frontend>`, or build a binary that has it inside:

```bash
scripts/build-with-frontend.sh <dir of a built Sulu frontend> ./suluctl
```

The script copies the build to `internal/server/webdist` (git-ignored, never
committed) and compiles with the `frontend` build tag.

It prints a sign-in link; open it once and the browser stays signed in. The
server listens on `127.0.0.1` only.

| Flag | Default | |
|---|---|---|
| `--port` | `8484` | |
| `--data` | `~/.sulu` | the database (`sulu.db`) and the access token (`token`, owner-only) |
| `--frontend` | built in | a built interface to serve instead of the one inside the binary |
| `--new-link` | | issue a new sign-in link; the previous one stops working |
| `--host` | `127.0.0.1` | anything else exposes the instance to the network |

Back up by copying the data directory while the server is stopped; remove
everything by deleting it. What the Local edition serves today: projects, report
import, launches and results, test cases, the dashboard, specifications with
their links, and the project overview. It has no users, roles, billing or
integrations, and no realtime channel.

### `suluctl sync` — send the repository, read the verdict

One command for a repository: uploads the test reports as a launch, mirrors the
spec documents, sends the links its `@spec` markers establish, then prints which
specs and requirements the instance now considers verified.

```bash
suluctl up            # once, in another terminal
suluctl sync          # in the repository
suluctl sync --gate   # for CI: exit 1 on a failing requirement or a wrong marker
```

With no configuration it talks to the local instance and uses the project named
after the repository directory, creating it on the first run. `--url`,
`--token` and `--project` (or `SULU_URL`, `SULU_TOKEN`, `SULU_PROJECT_ID`)
point it elsewhere. Reports and specs are found exactly as by `verify`, and
`--results`, `--specs`, `--json`, `--gate` and `--strict` mean the same.

Exit codes: `0` synced, `1` a gate failed or the instance rejected a request,
`2` bad usage or nothing to sync, `3` the instance is unreachable or refuses
the credential.

`sync` and `verify` apply one rule and print the same summary. `verify` needs no
instance and also compares with its previous run; `sync` keeps results on the server. At most 100 spec
documents are sent per sync.

### `suluctl verify`

Answers one question from the repository alone, with no Sulu instance and no
network: **which specs and requirements are proven by passing tests?**

```bash
suluctl verify                 # specs in openspec/specs, reports in the usual places
suluctl verify --gate          # exit 1 if anything is failing or a marker is wrong
suluctl verify --strict        # ...and also if anything is unverified
suluctl verify --json          # one JSON document on stdout, for an agent or CI
suluctl verify --html report.html   # also write the summary as one HTML page
```

Link a test file to a spec with a comment anywhere in the file:

```java
// @spec user-auth                   every test in this file verifies the user-auth spec
// @spec user-auth#Password reset    ...or one requirement of it
```

The spec id is the spec's directory under the spec root (`openspec/specs/user-auth/spec.md`
→ `user-auth`); a requirement is a `### Requirement: <name>` heading, matched
ignoring case and extra spaces.

- **passing** — at least one linked test, every linked test passed, and every marked file has tests in the reports
- **failing** — a linked test failed (or is broken)
- **unverified** — no linked test, a linked test was skipped, or a marked file has no test in the reports

A marker that names only a spec gives a status to the spec, not to its
requirements. A marker naming an unknown spec or requirement is reported with
its file and line. A marked file whose tests are not in any report is listed
too, and keeps what it covers from passing: a partial test run proves only part
of it, and an unsupported report format is not mistaken for a missing test.

| Flag | Default | |
|---|---|---|
| `--dir` | `.` | repository root; test files under it are scanned for markers |
| `--specs` | `<dir>/openspec/specs` | spec directory |
| `--results` | see below | report directory, file, or glob; repeatable |
| `--html` | | also write the summary to this file; works with every other flag |

**HTML report.** One file with no scripts and nothing to load, so it opens from
disk and from a CI artifact. It shows the same counts, names and statuses as the
text output, plus the recent runs.

**What changed.** Each run is added to `.suluctl/history.jsonl` under `--dir`, and
the output lists what is now failing, now passing, or no longer verified (its
evidence is gone: the test was skipped, not run, or its marker was removed).
With `--json` this is the `history` field.

- Running the command again on the same reports is not a new run: you get the same answer again.
- The last 50 runs are kept. The directory ignores itself in git, so nothing is committed.
- If the file is damaged it is moved to `.suluctl/history.damaged.jsonl` and a new history starts.
  A history that cannot be read or written is reported on stderr and never changes the exit code.
- A CI job starts from a clean checkout, so it has no earlier run unless you cache `.suluctl`.

Without `--results`, these locations under `--dir` are read if they exist:
`allure-results`, `build/allure-results`, `target/allure-results`,
`build/test-results`, `target/surefire-reports`, `test-results`, `junit.xml`.
Reports are JUnit XML (`*.xml`) and allure-results (`*-result.json`).

Exit codes: `0` computed, `1` a gate failed, `2` bad usage, nothing to verify, or the `--html` file could not be written.

A test is tied to a marked file by name: the file's path is compared with the
class, module or file name the report gives for the test. Checked on real
projects:

| Framework | Report | Works |
|---|---|---|
| JUnit 5 (Gradle) | JUnit XML, allure-results | yes |
| TestNG (Gradle) | JUnit XML | yes |
| pytest | allure-results | yes |
| Playwright | allure-results | yes |
| xUnit (.NET) | allure-results | yes |

Limits: two marked files with the same name in different directories can both
claim a test when the report carries no directory; a class whose name differs
from its file (common in Kotlin) is not matched.

### Coding agents

An agent can write code and tests and still leave a requirement failing. These
two pieces keep it honest; both only call `suluctl verify`, with no server,
account or network.

**Claude Code.** Install `suluctl` first, then the plugin:

```bash
claude plugin marketplace add ellyZz/suluctl
claude plugin install suluctl@suluctl
```

The plugin brings a skill (how to mark tests, how to read the statuses, what not
to do to make one pass) and a check that runs when the agent is about to finish:

- A failing linked requirement or a wrong marker sends the agent back with the names.
- Each problem does so once. If it is still there, the agent finishes and you see what is open.
- Unverified requirements do not hold the agent.
- It is silent in a repository without specs, and while the agent is only planning.

To adjust it for a repository, commit this to `.claude/settings.json`. `--strict`
also sends the agent back for unverified requirements; `--specs` and `--results`
mean the same as for `verify`, relative to the repository root, without spaces in paths:

```json
{ "env": { "SULUCTL_VERIFY_ARGS": "--strict --results backend/build/test-results" } }
```

The check does not run tests. It reads the last report, so it is as current as
that report. On Windows it needs Git Bash.

**Other agents.** Copy this into the repository's `AGENTS.md`, and add your own test
command if the file does not name it yet:

```markdown
## Requirements and tests

Requirements live in `openspec/specs/<spec-id>/spec.md` under `### Requirement: <name>`.

- When you write a test for a requirement, add a comment `@spec <spec-id>#<name>` on its own line
  in the test file, for example `@spec user-auth#Password reset` (spaces are fine, no quotes).
  It covers every test in that file, so put tests for another requirement in their own file.
  Mark only what the tests really check.
- Before you finish, run the tests so that they write a report, then run `suluctl verify --gate`.
  Exit code 0 means nothing linked is failing. Exit code 1 means a linked requirement is failing or a marker is wrong: fix the cause and repeat.
  Exit code 2 means there was nothing to verify or the command was misused.
- Never remove a marker, skip or weaken a test, or edit a report to change a status.
  If you cannot fix a failure, leave it and name it in your answer.
- If `suluctl` is not installed, say so instead of guessing the result.
```

### `suluctl sync-ids`

After a first real run, auto-created test cases get an ugly id equal to the test's structural
fullName (e.g. `petstore.PetTests.create`). `sync-ids` pulls the pretty, stable per-project id
(`<KEY>-<N>`, e.g. `PET-37`) from Sulu and writes it back into your source as the framework's
`sulu_id` token, so it round-trips cleanly and survives renames.

```
suluctl sync-ids [--framework testng|junit5|pytest|playwright|xunit] [--package P] [--dir D] [--dry-run] [--force]
```

The flow composes with `init` + `watch`:

```
suluctl init                                            # wire the glue (once)
suluctl watch --results <dir> -- <test cmd>             # run → cases auto-created
suluctl sync-ids                                        # write @SuluTest(id="PET-37") into source
suluctl watch --results <dir> -- <test cmd>             # subsequent runs link to the same cases
```

- Needs `SULU_URL` / `SULU_TOKEN` / `SULU_PROJECT_ID` (a `MEMBER+` API token). Read-only on the
  server (it only resolves ids); it edits your local source. `--dry-run` previews, `--force`
  overwrites an existing id, and re-running is a no-op (idempotent).
- A test that doesn't resolve (404 — never run, or its method/class was renamed so its fullName
  changed) is reported as **not found** and left unannotated; it is never guessed. No fuzzy matcher
  in v1.

| Framework | token written | resolve key (fullName) |
|---|---|---|
| testng / junit5 | `@SuluTest(id="PET-37")` (+ import) | `<FQCN>.<method>` |
| pytest | `@sulu_test(id="PET-37")` (+ import) | `tests.<module>#<func>` |
| playwright | `{ annotation: { type: 'sulu', description: 'PET-37' } }` in the `test(...)` 2nd arg | `<fileRelToTestDir>:<line>:<col>` |
| xunit | fills an empty `[Fact, SuluTest("")]` → `[Fact, SuluTest("PET-37")]` | `<Namespace>.<Class>.<Method>` |

Per-framework caveats:

- **playwright** — the resolve key is `file:line:col`, so it shifts if a test's line moves. Run
  `sync-ids` right after `watch`, before further edits; the written `sulu_id` is stable thereafter.
- **xunit** — a `[Fact]` without `[SuluTest]` emits no result at all, so there's nothing to resolve.
  Write `[Fact, SuluTest("")]` (empty) to opt a test into auto-creation; `sync-ids` then fills the
  empty id. Non-empty (your own) ids are never touched.

Requires the Sulu backend resolve endpoint (`GET /api/projects/{id}/test-cases/resolve`), shipped in
the `sulu` repo Layer-2 backend PR.

## License

Apache-2.0 — see [LICENSE](LICENSE).
