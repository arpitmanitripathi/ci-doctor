# ci-doctor — Design

## What it is

`ci-doctor` is a command-line tool that tells you **when** your GitHub Actions CI got
slower, **where** the time went, and **why**.

It runs locally, reads your CI history through the GitHub API, and prints a report.
No server, no account, no data leaves your machine except calls to GitHub and
(optionally) a public container registry.

## The problem

CI tends to get slower over time, and the cause is often invisible in the code:

- a cache that silently stopped hitting,
- a base image that changed upstream under the same tag,
- jobs waiting longer for a runner,
- a runner image update.

Finding the cause by hand means scrolling through dozens of runs, comparing step
timings side by side, and reading thousands of log lines. `ci-doctor` automates
that investigation.

### Origin

A backend pipeline went from ~11 to ~27 minutes with no relevant code change. The
Dockerfile used a floating tag (`FROM rust:1-bookworm`). Upstream published a new
image under that tag, the base layer changed, and every layer after it lost the
Docker build cache — including a ~10 minute `cargo install` step. The fix was to
pin the base image by digest (`@sha256:...`) and let Dependabot update the pin.
`ci-doctor` exists so that investigation takes one command instead of an afternoon.

## Usage

```sh
cd my-project
ci-doctor
```

Everything is auto-detected where possible:

| Input    | Source                                                                 |
|----------|------------------------------------------------------------------------|
| Token    | `GITHUB_TOKEN`, then `GH_TOKEN`, then `gh auth token`                  |
| Repo     | `git remote get-url origin` of the current directory (github.com only; the URL is never printed, as it can contain a token) |
| Workflow | the one that took the most time on recent pushes to the branch (see below); ci-doctor says which it picked and lists others |

Flags override detection: `--repo owner/name`, `--workflow ci.yml`, `--branch`,
`--runs` (1–200, default 30; each run costs API requests, and the limit is
5,000 an hour), `--no-registry`, `--json`.

### Picking the workflow

Repositories have many workflows, and most of their runs are not CI: on real
repositories the most frequent ones are bots (issue triage, labelers) that run
for seconds. So ci-doctor reads the latest 100 successful **push** runs on the
branch (one request), skips GitHub's own workflows (`dynamic/...`), and picks
the workflow with the most total time: number of runs × median run time. The
run's `updated_at` is only a rough end time (GitHub sometimes touches runs
months later), and the median ignores those outliers; it is good enough to
choose, and exact durations are measured afterwards. On cli/cli, uv and
prettier this picks `go.yml`, `ci.yml` and `prod-test.yml`, not the triage
workflows that run most often.

### Output

The analysis builds one report, which is then printed as text or, with
`--json`, as JSON. Both show the same data, so they never disagree. The report
goes to stdout; progress, warnings and notes go to stderr, so
`ci-doctor --json | jq` always gets valid JSON.

`status` tells scripts how far the analysis got: `no_runs`,
`no_regression`, or `regression` (then `regression` holds the two runs, the
jobs and steps that slowed down, and `findings`). Durations are whole seconds
(`median_seconds`). When no detector recognizes the cause, `findings` is an
empty list and the text report says **"No known cause found"** with links to
the two runs. It never guesses. If the logs could not be read (for example
they expired), it says the log checks did not run, so "nothing found" is not
mistaken for "nothing there".

## How it works

Analysis is a chain of four questions. Each answer narrows the next.

```
WHEN   did it get slow?         → regression detection over run history
WHERE  did the time go?         → job and step duration diff (fast vs slow run)
WHAT   changed?                 → detectors inspect API data and logs
WHY    / how to fix?            → each detector explains its finding
```

### Layer 1 — universal analysis

Works for any workflow, any language, using only the GitHub API.

1. Fetch the last N (default 30) **successful** runs of the workflow on the
   default branch. Failed and cancelled runs stop early, so their durations are
   not comparable.
2. **Measure each run** from its jobs: first job start → last job finish,
   ignoring skipped jobs. The run's own `updated_at` is not used: GitHub can
   update old runs months later. Re-runs (`run_attempt` > 1) are left out of
   timing analysis, because "re-run failed jobs" keeps the jobs of the first
   attempt, so the span covers both attempts.
   **Partial runs** are left out too: runs that skipped a job most runs ran,
   typically because a path filter skipped the tests on a docs-only commit.
   They did less work, so their times are not comparable. A skipped matrix job
   appears once with its name not expanded (`test (${{ matrix.os }})`); each
   `${{ }}` matches any text, so it is recognized as the matrix that ran
   elsewhere. The report says how many runs were left out, and warns when it
   is more than a third.
3. **Regression detection.** Runs are only compared with runs that did the
   same work: the baseline of a run is the last 5 earlier runs that skipped
   none of the jobs it ran (a run that did *more* is fine). Without 5 such runs
   there is no verdict. This matters in monorepos, where every push runs only
   the jobs of the parts it changed and no job runs in most runs. Jobs added to
   the workflow are not "skipped" in older runs, so a slowdown caused by added
   jobs is still found. A run is the regression point when:
   - its duration is more than **1.3×** the median of that baseline, **and**
   - it is at least **2 minutes** slower than that median, **and**
   - the **next 2 runs stay slow** (to ignore one-off spikes), **and**
   - CI is **still slow**: the median of the 3 newest runs is slow by the same
     rules. A slowdown that has already recovered is not reported, and on noisy
     CI a few slow runs in a row by chance do not count.

   If CI got slower more than once, the most recent jump is reported.
4. **Step diff.** Compare every job and step between the last comparable
   fast run and the first slow run, sorted by time added. Jobs and steps are matched by name;
   repeated names (two steps called `Run npm ci`) are matched by position (1st
   with 1st, 2nd with 2nd). Skipped jobs and steps count as not run, so a job
   that starts running shows up as new. Jobs can run in parallel, so per-job
   increases do not add up to the run's increase.

Known limitations:

- A slowdown in the newest 1–2 runs cannot be confirmed yet, so it is not
  reported until more runs exist.
- Run duration starts when the first job starts, so waiting for a runner
  *before* the first job is not counted. Waits of later jobs (`needs:` chains,
  large matrices) are. A slowdown made only of a longer first wait is not
  detected.
- In workflows where every run does different work (monorepos with path
  filters), there are often too few comparable runs to reach a verdict. That
  is deliberate: a missed regression is better than a false one.

### Splitting logs into steps

A job log is one text file. Every line starts with a timestamp, and the API
gives each step's start and end to the second. Lines are assigned to steps by
time. Several steps often run within one second (post steps, "Complete job"),
so inside a step's last second the next step starts at its first line:
`##[group]Run ...`, `Post job cleanup.` or `Cleaning up orphan processes`.
Composite actions wrap each inner action in `##[start-action]` /
`##[end-action]`; opening lines inside those belong to the same step. Lines
right at a boundary can still land in a neighboring step, so detectors look
for signals well inside a step.

### Layer 2 — detectors

Each detector looks for one known cause and reports a finding or stays silent.
All detectors implement one interface, so adding a cause means adding a file.

| # | Detector         | Signal                                                       | Source      |
|---|------------------|--------------------------------------------------------------|-------------|
| 1 | Queue time       | job `created_at` → `started_at` grew                         | API         |
| 2 | Reruns           | share of runs with `run_attempt` > 1 grew since the slowdown | API         |
| 3 | Dependency cache | `actions/cache` / `setup-*` cache got worse (exact → fallback → miss) | Logs |
| 4 | Runner image     | runner image version differs between fast and slow run       | Logs        |
| 5 | Docker cache     | build layers lost `CACHED`; base image digest changed; `FROM` not pinned → suggest `@sha256` digest | Logs, Dockerfile, registry |

If no detector explains a slowdown, the report says so and links both runs.
It never guesses.

Queue time compares the **longest** wait in each run, not the sum: jobs wait in
parallel, so ten jobs each waiting one minute at once cost one minute. It
reports when the longest wait grew by at least 1 minute and at least doubled.
On GitHub-hosted runners normal waits are a few seconds.

Log-based detectors read the logs of the 3 jobs that slowed down most, in both
runs (6 downloads). Logs older than the repository's retention period (90 days
by default) are gone; those checks are then skipped, and the report says so.

Dependency cache compares, step by step, what each cache restore did: exact hit,
fallback (`restore-keys`) hit, or miss. It uses the messages printed by
`actions/cache`, the `actions/setup-*` actions and the `@actions/cache` library
they share. It does not require the cache step itself to get slower: restoring
nothing is fast, and the cost shows up in later steps that redo the work.

Runner image reads the `Runner Image` block of the "Set up job" step (not the
`Runner Image Provisioner` block, which has its own `Version:` line). A changed
`Image:` means a new OS (e.g. `ubuntu-latest` moved); a changed `Version:` is
the weekly image update. Weekly updates are common, so the finding states the
change and links GitHub's release notes; it does not claim the update caused
the slowdown. Self-hosted runners print no image block and are skipped. Only
release-notes links under `github.com/actions/runner-images/` are quoted.

Docker cache (part 1, build logs) reads BuildKit's plain-text progress output,
which `docker/build-push-action` and `docker buildx build` print in CI:

```
#14 [base 1/3] FROM docker.io/library/rust:1-bookworm@sha256:70bd…
#17 [base 2/3] RUN apt-get install -y libssl-dev
#17 CACHED
#18 [base 3/3] RUN cargo install cargo-nextest
#18 DONE 574.2s
```

A layer's identity is its prefix (stage and/or platform) plus the instruction,
without the `2/3` position, which shifts when a line is added. Layers that were
`CACHED` in the fast run and rebuilt in the slow run are reported, with the
first one in log order as the point where the cache broke. The `FROM` line
shows the digest the tag resolved to, so a floating tag that moved to a new
image is visible from the logs alone. The legacy builder (`DOCKER_BUILDKIT=0`,
"Step 3/6 : ...", "Using cache") is not supported.

Docker cache (part 2, the Dockerfile) runs when a base image's tag resolved
to a different digest. It finds which Dockerfile the build step used (the
`file:` input of `docker/build-push-action`, a `-f` flag, or `context:` plus
the file name BuildKit prints), reads it at the slow run's commit through the
contents API, and reports the `FROM` line that uses the moved tag without an
`@sha256:` digest. It handles multi-stage builds, flags such as `--platform`,
`scratch`, line continuations, and variables from `ARG` lines before the first
`FROM`, using their default values (build arguments passed by the workflow are
not known). The path comes from a log, which is untrusted, so it is validated
before it is used in a request: relative, no `..`, no URL characters.

Docker cache (part 3, the fix) prints the `FROM` line to paste, with the
image pinned to the digest its tag points to now:

```
replace with: FROM rust:1-bookworm@sha256:… AS base
```

The current digest is looked up with a `HEAD` request for the image manifest
(multi-platform index first, the same digest BuildKit resolves; a `HEAD` does
not count against Docker Hub's pull limit). If the lookup is off or fails, the
digest the tag had in the slow run is suggested instead, and the report says
which one it is.

Reruns compares the share of runs that needed a re-run before and after the
slowdown: at least 2 re-runs after it, at least 20% of those runs, and at least
twice the share before. Some projects are flaky all the time, so a re-run alone
is not a finding. Re-runs do not make measured durations longer (they are left
out), but each one means a developer waited for CI twice. Only successful runs
are fetched, so runs that failed and were never re-run are not counted.

## Validation

Before release, ci-doctor was run against about 70 public repositories (in
December 2026), and every verdict was checked by hand against the runs, jobs
and commits on GitHub. It found two bugs in itself, both false regressions,
which led to the partial-run and like-with-like rules in Layer 1:

- **vitejs/vite.** A path filter skips the test matrix when only docs change.
  Five such runs in a row looked like a fast baseline, and the next normal
  run looked like a 3m50s regression. Fix: runs that skipped jobs most runs
  ran are left out (10 of 60 here), and the report says so.
- **immich-app/immich.** A monorepo: each push runs only the jobs of the parts
  it changed, so no job runs in most runs and the first fix did not apply.
  Fix: each run is only compared with earlier runs that skipped none of its
  jobs.

Cases where the verdict was right:

- **chatwoot/chatwoot.** A Docker build went from 17 to 34 minutes. Same base
  image, no build cache in either run, so no detector fired and the report
  said "No known cause". The only change between the two commits was
  `Gemfile.lock`, a dependency update that made `bundle install` twice as
  slow. No detector looks at that yet.
- **pola-rs/polars.** Run times jumped, but the extra time was spent waiting
  for runners before the first job; job timings were flat, so there was no
  regression to report.
- **biomejs/biome, getsentry/sentry, hashicorp/vault.** Many runs do
  different work; the report shows the "compare durations with care" note.

No public repository was losing its Docker build cache at the time of
testing, so the Docker detectors are tested on synthetic logs that recreate
the origin incident.

## Non-goals (v1)

- CI systems other than GitHub Actions
- Automatic fixes or opening pull requests
- AI/LLM inside the tool — analysis is deterministic and rule-based
- A web UI, server, or stored history
- Detectors beyond the ones above

## Security and privacy

- **Read-only.** The tool never writes to GitHub.
- **Polite.** At most 5 requests run at once, following GitHub's guidance
  against bursts of concurrent requests. If GitHub fails with a server error
  while listing a run's jobs (large runs can time out), the request is retried
  once with smaller pages.
- **Token handling.** Read from the environment only. Sent only to
  `api.github.com`. Never printed, logged, or written to disk. A fine-grained
  token with read-only `Actions` and `Contents` permissions is sufficient.
- **Logs.** Processed in memory. Reports quote only short, specific lines,
  never whole logs, since CI logs can contain unmasked secrets.
- **Log downloads.** Logs are fetched per job, only for the jobs being compared.
  GitHub answers a log request with a redirect to a short-lived signed URL on
  its storage service. ci-doctor does not follow redirects automatically: it
  checks the URL is HTTPS and downloads it **without** the token, so the token
  only ever goes to the GitHub API. The signed URL is never printed, not even
  in error messages.
- **Container registries.** Only to suggest a pinned `FROM` line, ci-doctor
  asks a registry for an image's current digest. Image names come from the
  repository's Dockerfile, which is untrusted, so only these public registries
  are contacted: docker.io, ghcr.io, gcr.io, quay.io, mcr.microsoft.com and
  public.ecr.aws; over HTTPS, without following redirects, using anonymous
  tokens only, and never with the GitHub token. A token address sent by a
  registry must be on that registry's own host (or auth.docker.io for Docker
  Hub). `--no-registry` turns lookups off.
- **Terminal output.** Text from logs and Dockerfiles has control characters
  removed before it is printed, so escape sequences hidden in it cannot change
  what the terminal shows.
- **Untrusted input.** `--repo` and `--workflow` are checked against the
  characters GitHub allows before they become part of a request URL. Logs are read in memory, at most 25 MB per job, and never
  written to disk. A log over the limit is skipped rather than cut off, because
  a partial log could lead to wrong conclusions. Go's `regexp` (RE2) runs in
  linear time, so log parsing is not vulnerable to regex backtracking attacks.

## Releases

Pushing a `v*` tag runs `.github/workflows/release.yml`: vet and race-enabled
tests, then goreleaser builds static binaries (`CGO_ENABLED=0`) for Linux,
macOS and Windows on amd64 and arm64, with `checksums.txt` (SHA-256), as a
draft release that is published by hand after a look.

- **Version.** Release builds set it with
  `-ldflags "-X …/cmd.version=1.0.0"`. `go install …@v1.0.0` does not go
  through the release, so `--version` falls back to the module version Go
  records in every binary (`runtime/debug.ReadBuildInfo`).
- **No local paths.** `-trimpath` keeps the build machine's paths out of the
  binary.
- **Same commit, same files.** File times come from the commit, not the clock.
- **Supply chain.** Actions and the goreleaser version are pinned by commit
  SHA / exact version, the same advice ci-doctor gives for base images. The
  workflow has no permissions by default; the release job gets only
  `contents: write`. Checkout does not keep git credentials, and the Go build
  cache is off, so a cache written by another workflow cannot end up in a
  release.
- The release fails if `LICENSE` is missing.

## Architecture

```
main.go               entry point
cmd/                  CLI (cobra): flags, auto-detection, wiring, text and JSON report
github/               GitHub API client: runs, jobs, steps, logs, files
analyze/              regression detection, step diff
detectors/            Detector interface + one file per detector
registry/             container image digest lookup
testdata/             synthetic fixtures (no real CI data)
```

Flow:

```
cmd → github client → analyze (regression, step diff) → detectors → report (text or JSON)
```

Dependencies are kept minimal: the Go standard library plus `cobra` for the CLI.

## Later (after v1)

- A GitHub Action that posts the report as a pull request comment.
- An MCP server so AI coding assistants can call `ci-doctor` as a tool.
