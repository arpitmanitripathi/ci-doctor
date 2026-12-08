# ci-doctor

Your GitHub Actions CI got slower. `ci-doctor` tells you **when** it happened,
**where** the time went, and **why**, in one command.

```sh
cd my-project
ci-doctor
```

```
acme/app · build.yml · branch main · 30 successful runs

Durations: median 12m4s (fastest 10m41s, slowest 22m9s)

REGRESSION
  CI got slower at run #7 (2026-03-05): 11m2s → 21m30s (+10m28s)
  Last fast run:  #6      https://github.com/acme/app/actions/runs/6
  First slow run: #7      https://github.com/acme/app/actions/runs/7

WHERE the time went (run #6 → #7)
  Jobs can run in parallel, so these times do not add up to the run's increase.
  image             9m50s  → 20m12s  +10m22s
    Build and push  8m31s  → 18m47s  +10m16s

WHAT changed
  [docker-cache] Docker build cache lost in step "Build and push" (job "image"): 3 layers rebuilt, 10m16s of build time
    - base image docker.io/library/rust:1-bookworm changed: sha256:aaaaaaaaaaaa… → sha256:bbbbbbbbbbbb…
    - cache broke at: [base 2/4] RUN apt-get update && apt-get install -y libssl-dev
    - rebuilt: [base 3/4] RUN cargo install cargo-nextest (9m34s)
    - rebuilt: [base 2/4] RUN apt-get update && apt-get install -y libssl-dev (41s)
    - rebuilt: [base 4/4] WORKDIR /app (0s)
    Fix: The base image tag now points to a different image, so the layers after FROM could not be reused. Pin the base image by digest (FROM image:tag@sha256:...) so it only changes when you choose, and let Dependabot or Renovate open pull requests to update the pin.
  [docker-pin] Dockerfile line 5 uses a floating tag: FROM --platform=$BUILDPLATFORM rust:${RUST_VERSION}-bookworm AS base
    - the tag resolved to sha256:aaaaaaaaaaaa… in run #6 and sha256:bbbbbbbbbbbb… in run #7
    - Dockerfile read at commit 7777777
    - replace with: FROM --platform=$BUILDPLATFORM rust:${RUST_VERSION}-bookworm@sha256:dddd…dddd AS base
    - digest: what the tag points to now, from the registry
    Fix: Pin the image by digest so it only changes in a reviewed pull request. Dependabot (package-ecosystem: docker) or Renovate keeps the pin up to date.
```

This example is the incident that started the project, recreated with the
synthetic data in the test suite (`acme/app` is not a real repository). The
findings are what the detectors print for that data (only the last digest is
shortened here); the run times are made up to match.

## Why

CI rarely gets slow because of the code you just wrote. More often something
around it changed: a cache stopped hitting, a base image moved under the same
tag, jobs started waiting for runners, GitHub updated the runner image. None
of that shows up in the diff, so finding it means opening dozens of runs,
comparing step times side by side and reading thousands of log lines.

The incident behind this tool: a pipeline went from about 11 to about 27
minutes with no relevant code change. The Dockerfile used `FROM rust:1-bookworm`.
Upstream published a new image under that tag, every layer after `FROM` lost
the Docker cache, and a 10-minute `cargo install` ran again on every build. The
fix was one line: pin the image by digest. Finding it took an afternoon.

## Install

You need a GitHub token: `ci-doctor` reads it from `GITHUB_TOKEN` or `GH_TOKEN`,
or from the [GitHub CLI](https://cli.github.com) if you are logged in with
`gh auth login`.

With Go 1.27 or newer:

```sh
go install github.com/arpitmanitripathi/ci-doctor@latest
```

Or download a prebuilt binary for Linux, macOS or Windows (amd64 and arm64,
no dependencies) from the
[releases page](https://github.com/arpitmanitripathi/ci-doctor/releases).
Check the download against `checksums.txt` from the same release:

```sh
sha256sum --ignore-missing -c checksums.txt   # macOS: shasum -a 256 --ignore-missing -c checksums.txt
```

## Usage

Run it inside a clone of the repository. Everything is detected:

| Input    | Where it comes from |
|----------|---------------------|
| Token    | `GITHUB_TOKEN`, then `GH_TOKEN`, then `gh auth token` |
| Repo     | the `origin` remote of the current directory |
| Branch   | the repository's default branch |
| Workflow | the workflow that took the most time on recent pushes (it tells you which one it picked) |

Or say what you want:

```sh
ci-doctor --repo owner/name --workflow ci.yml --branch main --runs 100
ci-doctor --json | jq .status        # "no_runs", "no_regression" or "regression"
ci-doctor --no-registry              # never contact container registries
```

| Flag | Meaning |
|------|---------|
| `--repo` | repository as `owner/name` |
| `--workflow` | workflow file name, e.g. `ci.yml` |
| `--branch` | branch to analyze |
| `--runs` | how many recent successful runs to analyze (1–200, default 30) |
| `--json` | print the report as JSON (progress and warnings go to stderr) |
| `--no-registry` | do not look up current image digests |

A token with read-only access is enough: for a fine-grained token, `Actions:
read` and `Contents: read`. Each analyzed run costs one or two API requests
(the limit is 5,000 an hour).

### In scripts

The report goes to stdout; progress and warnings go to stderr. The exit code
is 0 when the analysis finished, whether or not CI got slower, and 1 on any
error, so check `status` in the JSON to know what was found:

```json
{
  "repo": "astral-sh/uv",
  "workflow": "ci.yml",
  "branch": "main",
  "runs": 30,
  "status": "no_regression",
  "median_seconds": 1206,
  "fastest_seconds": 1071,
  "slowest_seconds": 1815,
  "partial_runs": 0
}
```

With `"status": "regression"`, a `regression` object adds the two runs, the
jobs and steps that slowed down, and `findings` (an empty list when no known
cause was found). Durations are whole seconds.

## What it checks

**When.** Run times are measured from job timings (first job start to last
job finish), not from the run's `updated_at`, which GitHub sometimes changes
months later. A run is the start of a regression when it is more
than 1.3× and at least 2 minutes slower than the median of the 5 runs before
it, the next 2 runs stay slow, and CI is still slow now. Runs are only compared with runs that did the
same work, so a path filter that skips the tests on docs-only commits does
not look like a slowdown when the tests run again.

**Where.** The last fast run and the first slow run are compared job by job
and step by step, largest increase first.

**What and why.** Detectors look for known causes and explain each one:

| Detector | Finds | Reads |
|----------|-------|-------|
| `queue-time` | jobs waiting much longer for a runner | API |
| `reruns` | many more runs needing a re-run than before | API |
| `dependency-cache` | a dependency cache (actions/cache, setup-node, setup-go, …) that stopped hitting | job logs |
| `runner-image` | the runner image changed (new OS, or GitHub's weekly update), with a link to the release notes | job logs |
| `docker-cache` | Docker layers that lost the build cache, where the cache broke, and whether the base image moved | job logs |
| `docker-pin` | the `FROM` line with a floating tag, and the exact pinned line to replace it with | Dockerfile, registry |

When none of them matches, the report says **"No known cause found"** and
links the two runs to compare. It never guesses.

The full design, with the reasoning behind every rule, is in
[docs/DESIGN.md](docs/DESIGN.md).

## Tested on real projects

Before release, ci-doctor was run against about 70 public repositories,
including vitejs/vite, immich-app/immich and chatwoot/chatwoot, and every
verdict was checked by hand against the runs on GitHub. Path filters that
skip jobs, and monorepos that run different jobs on each push, do not cause
false alarms. When it cannot name a cause, it says "No known cause found"
instead of guessing. The cases are described in
[docs/DESIGN.md](docs/DESIGN.md#validation).

## Compared with other tools

| Tool | What it gives you |
|------|-------------------|
| GitHub's **Actions Performance Metrics** (repository Insights tab) | Average run time, queue time and failure rate per workflow and job, over up to a year. Shows *that* something is slow, not which run it started at or why. |
| [gh-workflow-stats](https://github.com/fchimpan/gh-workflow-stats) | Success rate and execution time statistics for workflows and jobs, from the command line. |
| Hosted CI analytics (e.g. Datadog CI Visibility, Depot) | Dashboards and trends over time. Need an account, and your CI data sent to them. |
| Run tracers (e.g. Meziantou.GitHubActionsTracing) | A detailed timeline of one run. |
| **ci-doctor** | Finds the run where it got slower, compares it with the run before, reads the logs for known causes and tells you what to change. Runs locally; no account. |

They answer different questions and work well together: metrics tell you CI
is slow, ci-doctor tells you why.

## Limitations

- GitHub Actions only.
- Only successful runs are analyzed; failed and cancelled runs stop early.
- It reports the most recent slowdown that is still going on. One that has
  already recovered, or only shows in the newest 1–2 runs, is not reported.
- Six known causes. Anything else gets "No known cause found" and links to the
  two runs. That includes dependency updates, slower tests and new code.
- Logs are read for the 3 jobs that slowed down most. GitHub deletes logs
  after the repository's retention period (90 days by default); without them,
  only the API-based checks run, and the report says so.
- Waiting for a runner before the *first* job is not part of the run time.
- In workflows where every run does different work, there are often too few
  comparable runs for a verdict. A missed regression is better than a false
  one.
- Docker checks read BuildKit's plain log output, which is what
  `docker/build-push-action` and `docker build` print in GitHub Actions.

## Security and privacy

- Read-only: it never writes to GitHub.
- The token is only sent to `api.github.com`, and is never printed, logged or
  stored. Log downloads follow GitHub's redirect without the token.
- Logs are processed in memory and never written to disk. Reports quote short
  lines only, with terminal control characters removed.
- Container registries are contacted only to suggest a pinned `FROM` line,
  only well-known public ones, anonymously. `--no-registry` turns this off.
- No telemetry. Nothing is sent anywhere else.

Details are in the [security section of the design](docs/DESIGN.md#security-and-privacy).

## Development

```sh
git clone https://github.com/arpitmanitripathi/ci-doctor
cd ci-doctor
go test -race ./...   # no token or network needed: tests use fake servers and synthetic logs
go build .
```

The code is organized by question: `analyze/` (when and where), `detectors/`
(what and why, one file per detector), `github/` and `registry/` (API
clients), `cmd/` (flags and the report). [docs/DESIGN.md](docs/DESIGN.md)
explains every rule and why it is there.

## License

MIT, see [LICENSE](LICENSE).
