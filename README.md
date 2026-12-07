# scheff-coder

The coding agent for
[Scheff of Staff](https://github.com/scheff-of-staff/scheff-of-staff). It
takes a coding task from the vault, works it unattended in a sandbox
with a coding engine, runs the repository's own tests, pushes to a
branch of its own and opens a **draft pull request**. It never merges
and never touches `main`.

Design: [scheff-of-staff/docs/coding-agent.md](https://github.com/scheff-of-staff/scheff-of-staff/blob/main/docs/coding-agent.md).

**Status: phase C1 (service and sandbox) in progress.** What exists:
the coding project in the vault with its states, the repository
allowlist and limits, the propose/approve API, and the sandbox (below):
clone, engine, bundle and checks behind an API of its own. Approving a
task records the approval; the service's run step (the LiteLLM key, the
call to the sandbox, GitHub) is not built yet, and `/healthz` says so.

---

## How it works

**The vault is the queue.** A project file `04_Projects/<slug>.md` with
`kind: coding` is a coding task. Its `coding_status` is the state:

| State | Meaning |
|---|---|
| `proposed` | written (form or file), not approved; nothing runs |
| `approved` | queued; starts when a slot is free |
| `preparing` | key minted, sandbox cloning |
| `working` | the engine is editing and running the repository's checks |
| `awaiting-input` | the engine asked a question (C3); the slot is released, the workspace kept |
| `pushing` | bundle received and checked; pushing `coder/<slug>` and opening the draft PR |
| `review` | the draft pull request is open; the operator's turn |
| `blocked` | stopped: `blocked_reason` is `budget`, `time`, `tests`, `unsafe`, `nothing` or `error`; the branch is pushed if there were commits |
| `failed` | the service itself failed; the reason is in the Log |
| `done` | closed by the operator (C3: when the PR is merged or closed) |

Every change of state is one `## Log` bullet: time, state, counts, spend,
the pull request link. Never a diff, never the prompt, never model output.
The coarse `status` every other Scheff tool reads is derived: `blocked`
and `failed` are `paused`, `done` is `done`, everything else `active`.

**One run** (when the run step lands): the service mints a LiteLLM
virtual key with the project's budget, starts the run on the sandbox,
which clones the public repository through an egress proxy, removes the
remote and runs the engine headless with a tool allowlist; the sandbox
hands back a git bundle, the service checks it (deny paths, size, the
final check command), pushes `coder/<slug>` with a GitHub App token and
opens a draft pull request. The design has the full flow and the
security model.

## The project file

```yaml
---
type: project
kind: coding
coding_status: proposed
status: active
created: 2026-12-07T09:00:00Z
repo: scheff-of-staff/scheff-reader   # must be in the allowlist
base: main
budget_usd: 5
spend_usd: 0
time_limit_min: 60
model: coding-best                    # a LiteLLM alias
tags:
  - project
  - coding
---

# Reader: Undo on a collapsed card

## Request

(the prompt, as the operator wrote it; headings are fine, only a line
reading "## Log" ends it)

## Log

- **2026-12-07T09:00:00Z** — coder: proposed · file
```

A file dropped in `04_Projects/` with these fields is picked up like one
created through `POST /propose`. The service adds `approved_at`,
`branch`, `started`, `finished`, `run_id`, `commits`, `files_changed`,
`pr_url`, `pr_number` and, on a stop, `blocked_reason`. It writes
nothing outside the project's front matter, its `## Log` and
`04_Projects/<slug>/coding/`; its code refuses any other path.

## Configuration

Environment (see [config.example.env](config.example.env)):

| Variable | Default | Meaning |
|---|---|---|
| `CODER_LISTEN` | `:8080` | listen address |
| `CODER_TOKEN` | required | shared secret, sent as `X-Coder-Token` (`CODER_ALLOW_NO_TOKEN=1` for local development only) |
| `CODER_DASHBOARD_TOKEN` | | the dashboard's token: propose, approve, tasks; must differ from `CODER_TOKEN` |
| `CODER_VAULT_PATH` | `/vault/ScheffVault` | the vault root |
| `CODER_CONFIG` | `/config/coder.json` | the settings file below |

Settings file (see [coder.example.json](coder.example.json)), rendered
by the deploy from the hub's settings and mounted read-only, so the
service cannot widen its own allowlist:

| Key | Default | Meaning |
|---|---|---|
| `repos[]` | required | allowed repositories: `name` (owner/repo), `base` (default `main`), `check` (the commands the engine may run and the sandbox runs last) |
| `model` | `coding-best` | the LiteLLM alias the engine uses |
| `default_budget_usd`, `budget_ceiling_usd` | 5, 10 | a run's budget when the task names none, and the most a task may ask for |
| `default_time_limit_min`, `max_time_limit_min` | 60, 120 | the same for the time limit |
| `max_runs` | 1 | runs at once (1 to 4) |
| `max_turns` | 200 | the engine's turn cap |
| `max_files_changed` | 200 | a larger diff is `blocked: unsafe` |
| `deny_paths` | `.github/**`, `*.pem`, `*.key`, `.env*` | a diff touching these is never pushed |

Unknown keys are refused, so a misspelled limit cannot fall back to its
default unnoticed.

## API

All routes but `/healthz` need `X-Coder-Token` (the service token or the
dashboard's). Answers are JSON.

| Route | Does |
|---|---|
| `POST /propose` `{"title","repo","prompt","slug"?,"base"?,"budget_usd"?,"time_limit_min"?}` | validates against the allowlist and the ceilings, writes the project file; `201` with the slug (derived from the title when not given), `400` on a bad proposal, `409` when the slug exists |
| `POST /approve` `{"slug"}` | `proposed` → `approved`; `200` `{"queued": …}`, `404` unknown, `409` when not `proposed` |
| `GET /tasks` | every coding project: slug, title, states, repository, branch, budget and spend, limits, timestamps, PR, blocked reason; never the prompt |
| `GET /healthz` | `ok`, `version`, `running`, `pending`, `max_runs`, `model`, `repos`, `sandbox` |

Prompts are 20 to 4000 characters; a base branch is a plain branch name
and never one of the agent's own (`coder/…`).

## The sandbox

`scheff-coder-sandbox` is the second container: the only place
model-written code runs. It sits on the internal network, holds nothing
but the run's budget-capped key, and cannot push.

**One run.** `POST /run` brings the task. The sandbox empties the run's
folder, clones the base branch (through the egress proxy), moves to
`coder/<slug>` and drops the remote, so nothing in the clone knows where
it came from. It runs the engine headless in its bare mode (no hooks, no
settings, no plugins, credentials from the environment only) with a
tool allowlist: `Edit`, `Read`, the repository's check commands, and
`git add|commit|status|diff|log|show|rm|mv`; nothing else (no Write, no
web, no sub-agents, no other shell). When the engine stops, whatever it
left uncommitted becomes one plainly named commit, the commits are
packed into a git bundle, and the repository's check commands run once
more: the sandbox's word on whether the branch passes. The service
fetches the bundle and deletes the run, which wipes the folder.

A run stops for one of `done` (the engine finished), `budget` (the
gateway refused: the key is spent), `time` (the sandbox's hard stop),
`turns` (the engine's turn cap), `stopped` (the service asked) or
`error` (the clone, the engine or the bundle failed). Whatever stopped
it, the commits made so far are bundled.

| Route | Does |
|---|---|
| `POST /run` `{"slug","repo","base","branch","title","prompt","check":[…],"key","model","max_turns","time_limit_min","budget_usd"}` | starts a run: `202` with its status, `400` on a bad spec, `409` `exists` or `full` |
| `GET /run/{slug}` | state (`cloning`, `working`, `checking`, `finished`), stop reason, the engine's summary (event and tool counts, result, denials, the gateway's refusal if any), the bundle (commits, files, size), the checks; the engine's final message once finished; never the prompt or the key |
| `POST /run/{slug}/stop` | ends the engine; `409` once finished |
| `GET /run/{slug}/bundle` | the git bundle holding `coder/<slug>`; `409` while active, `404` when there were no commits |
| `DELETE /run/{slug}` | forgets a finished run and wipes its folder; `409` while active |
| `GET /healthz` | `ok`, `version`, `engine_version`, `running`, `max_runs`, `prompt_version` |

All routes but `/healthz` need `X-Sandbox-Token`.

Environment (see [sandbox.example.env](sandbox.example.env)):

| Variable | Default | Meaning |
|---|---|---|
| `SANDBOX_LISTEN` | `:8081` | listen address |
| `SANDBOX_TOKEN` | required | the service's shared secret (`SANDBOX_ALLOW_NO_TOKEN=1` for local development only) |
| `SANDBOX_WORK` | `/work` | one folder per run: the clone, the engine's home, the bundle |
| `SANDBOX_ENGINE_VERSION`, `SANDBOX_ENGINE_DIR` | `2.1.337`, `/engine` | the pinned engine (`@anthropic-ai/claude-code`), installed under the folder on the first start and whenever the pin changes; an empty pin uses `SANDBOX_ENGINE` (`claude`) from the PATH |
| `SANDBOX_BASE_URL` | `http://litellm:4000` | the gateway |
| `SANDBOX_SMALL_MODEL` | `coding-fast` | the alias for the engine's background calls |
| `SANDBOX_PROXY`, `SANDBOX_NO_PROXY` | none; `litellm,scheff-coder,localhost,127.0.0.1` | the egress proxy for git, Go, npm and pip, and what bypasses it; no proxy is for local development only |
| `SANDBOX_GIT_HOST` | `https://github.com` | where repositories are cloned from |
| `SANDBOX_GIT_NAME`, `SANDBOX_GIT_EMAIL` | `scheff-coder[bot]` and its noreply address | the commit identity |
| `SANDBOX_MAX_RUNS` | `1` | runs at once (1 to 4); the service's `max_runs` must not exceed it |
| `SANDBOX_CHECK_TIMEOUT_MIN` | `10` | each check command's time limit |
| `SANDBOX_TRANSCRIPTS` | none | a folder for the engine's full stream per run (`0600` files), for debugging; empty keeps none |

The engine's environment is built from scratch, never inherited: the
gateway, the run's key, the proxy, a fixed locale and clock, the commit
identity, and the switches that keep the engine from phoning anywhere
else (telemetry, error reporting and updates off). The key is never on a
command line. The house rules the engine runs with are `SystemPrompt`
in `internal/sandbox/engine.go`; they carry a version (`prompt_version`)
in every run's record.

**The image** ([Dockerfile.sandbox](Dockerfile.sandbox)): Node 22 on
Debian, git, make, Python 3 with pytest and PyYAML, the Go toolchain and
the sandbox service, as one unprivileged user. The engine is not in the
image (it is Anthropic's package, under its own terms): the sandbox
installs the pinned version into the `/engine` volume on its first
start, through the egress proxy; the npm registry is on the allowlist.
`/work` and `/data` are volumes too.

## Running locally

```
go build ./cmd/scheff-coder
mkdir -p /tmp/vault/04_Projects
CODER_ALLOW_NO_TOKEN=1 CODER_VAULT_PATH=/tmp/vault CODER_CONFIG=coder.example.json ./scheff-coder
```

The sandbox, with the `claude` already on your PATH and no proxy:

```
go build ./cmd/scheff-coder-sandbox
SANDBOX_ALLOW_NO_TOKEN=1 SANDBOX_ENGINE_VERSION= SANDBOX_WORK=/tmp/sandbox-work ./scheff-coder-sandbox
```

## Security

The design's security section is the reference. In short: the service's
write scope is one project's front matter, Log and `coding/` folder; the
sandbox holds one budget-capped LiteLLM key and nothing else, cannot
push, and reaches the internet only through an allowlisting proxy; the
engine runs with a tool allowlist and an environment built from scratch;
the service refuses to push a diff that touches a deny path, and pushes
only `coder/<slug>`, never force; `main` is protected on every
repository the agent may touch. Logs carry metadata only.

## Layout

```
cmd/scheff-coder/          the service
cmd/scheff-coder-sandbox/  the sandbox
internal/vaultfs/          coding projects in the vault: states, transitions, Log, the coding/ subtree
internal/config/           coder.json: allowlist, limits, deny paths, proposal validation
internal/queue/            approved projects to the runner, max_runs at a time
internal/api/              the service's HTTP handlers
internal/sandbox/          the run: engine command line and environment, stream parsing, workspace (clone, bundle, checks), run manager, HTTP handlers, engine install
```

## Checks and CI

```
make check        # go vet + go test
make build        # both binaries into bin/
make image        # both images, for this machine
make pii-scan     # personal-data scan; needs your own .pii-patterns (see .pii-patterns.example)
```

CI runs `go vet`, `go test`, `govulncheck`, gitleaks and the
personal-data scan on every pull request; `main` requires them. A tag
`vX.Y.Z` matching the Makefile's `VERSION` publishes both images,
`ghcr.io/scheff-of-staff/scheff-coder` and
`ghcr.io/scheff-of-staff/scheff-coder-sandbox`.

## License

Apache License 2.0; see [LICENSE](LICENSE) and [NOTICE](NOTICE).
