# scheff-coder

The coding agent for
[Scheff of Staff](https://github.com/scheff-of-staff/scheff-of-staff). It
takes a coding task from the vault, works it unattended in a sandbox
with a coding engine, runs the repository's own tests, pushes to a
branch of its own and opens a **draft pull request**. It never merges
and never touches `main`.

Design: [scheff-of-staff/docs/coding-agent.md](https://github.com/scheff-of-staff/scheff-of-staff/blob/main/docs/coding-agent.md).

**Status: C1 (service and sandbox) and the service side of C3a (the
loop) built; 0.3.0 adds private repositories (the service fetches, the
sandbox clones a bundle) and one GitHub App installed on several
owners; 0.5.0 adds new projects (C7): the service creates a repository
through a second GitHub App and puts it on the allowlist; 0.6.0 lets a
new project carry the operator's longer brief as `docs/brief.md`; 0.6.1
makes a new project only where the coding App covers every repository
of the organisation, and says so in words when a repository is outside
its installation; 0.7.0 labels every gateway call with the project, the
run and the stage, for usage tracking; 0.8.0 takes a new maker key
pasted on the dashboard, proven with GitHub and sealed on the data
folder, and says which held keys GitHub still takes; 0.9.0 makes the
maker App itself from the dashboard, by GitHub's manifest flow: GitHub
hands the App and its key to the service, and the service finds the
App's installation.**
What exists: the coding project in the vault with its states, the
repository allowlist and limits, the propose/approve API, the sandbox
(below) and the run step: a LiteLLM key per run, the call to the
sandbox, the bundle check, the push and the draft pull request through a
GitHub App; the egress proxy (below); and the loop: a task is a thread
of runs on one branch, each ending in a question, a result or more to
do, with the API to reply, close, stop and read a thread. The hub's
`coding` compose profile wires the three
containers together. Until the gateway, the sandbox and the GitHub App
are configured the service takes proposals and approvals, runs nothing,
and says so in its log and on `/healthz`.

---

## How it works

**The vault is the queue.** A project file `04_Projects/<slug>.md` with
`kind: coding` is a coding task. Its `coding_status` is the state:

| State | Meaning |
|---|---|
| `proposed` | written (form or file), not approved; nothing runs |
| `approved` | queued: a thread's first run, the run after a reply, or an automatic continuation; starts when a slot is free |
| `preparing` | key minted, sandbox cloning |
| `working` | the engine is editing and running the repository's checks |
| `pushing` | bundle received and checked; pushing `coder/<slug>`, opening the draft PR or commenting on it |
| `awaiting-input` | the run ended `Outcome: question`; its work is pushed; nothing is held in the sandbox |
| `review` | the run ended `done`: the answer, and the draft PR when there are commits |
| `blocked` | stopped: `blocked_reason` is `budget`, `time`, `turns`, `tests`, `unsafe`, `stopped`, `auto` or `error`; the branch is pushed if there were commits (never for `unsafe`) |
| `failed` | the service itself failed; the reason is in the Log |
| `done` | closed by the operator |

`review`, `awaiting-input`, `blocked` and `failed` are **the operator's
turn**: a reply (`POST /reply`) queues the next run of the thread (back
to `approved`), and closing it (`POST /close`) ends the thread (`done`).
The branch and the pull request stay as they are on close.

Every change of state is one `## Log` bullet: time, state, counts, spend,
the pull request link. Never a diff, never the prompt, never model output.
The coarse `status` every other Scheff tool reads is derived: `blocked`
and `failed` are `paused`, `done` is `done`, everything else `active`.

**One run.** The service fetches the branch the run starts from with a
read-only GitHub App installation token (one repository, an hour) and
uploads it to the sandbox as a git bundle: the sandbox never reaches
GitHub, so a private repository works and no GitHub credential enters
the sandbox. It mints a LiteLLM virtual key with the
project's budget (`max_budget`; it expires 15 minutes after the time
limit and is deleted when the run ends), allowing only the task's model
and the engine's small model, and starts the run on the
sandbox, which clones the bundle, removes the remote and runs the engine
headless with a tool allowlist; the sandbox hands back a git bundle, the
service applies it onto a fresh clone of the base branch (read-only
token again) and checks it (every commit descends from the base, no deny
path, not too many files), pushes `coder/<slug>` with an installation
token that can write and opens a draft pull request. The spend
comes from the gateway (`/key/info`), read until the figure has held
still for 15 seconds (the gateway writes spend in batches; at most a
minute), or the engine's own estimate when the gateway has none. Each run writes
`04_Projects/<slug>/coding/summary.md`: outcome, pull request, commits
and files, the engine's event counts and denied tool calls, the checks
with the output of the failed ones, and the engine's closing message,
marked as model output. The pull request's description is that closing
message plus a fixed footer naming the run; it, too, is model output.

**Usage labels.** Every call to the gateway is labelled, so its spend
log reads per project, per run and per stage (Scheff contracts, "Usage
labels"). The run's key carries `service:coder`, `kind:coding`,
`project:<slug>`, `stage:engine` and, when the task set one,
`effort:<level>` as tags in its metadata, which the gateway adds to
every call made with the key; the engine also sends the same tags and
the run's session, `coding/<slug>/<run id>`, as headers on each of its
calls (`ANTHROPIC_CUSTOM_HEADERS`). A text check's key carries
`service:coder`, `kind:check`, `stage:check`. Labels are slugs and ids
only, never titles or text, and the model never sees them.

**A thread.** A task is a conversation: the brief, then runs and the
operator's replies, all on `coder/<slug>`. The first run starts from the
base; a later one starts from the branch as pushed (the earlier runs'
commits and any the operator added) and is sent the thread so far. The
engine ends every answer with an outcome line (house rules c3.0):
`Outcome: done`, `Outcome: question` or `Outcome: continue`; an answer
without one counts as `done`, so a malformed ending comes back to the
operator. The answer, without that line, goes into
`04_Projects/<slug>/coding/thread.md` (the brief first, then each run's
answer and each reply; a line in an answer that would read as an entry
heading is escaped, so an answer cannot forge the operator's message).
One draft pull request carries the thread: the first run that ends
`done` with its checks passing opens it, and every later run that pushes
comments its answer on it. Where a repository has no draft pull requests
(GitHub refuses the draft and says so), it opens as an ordinary one: the
project's front matter has `pr_draft: false` and the Log says so. Pushes
are fast-forward only; if the operator
pushed to the branch while a run worked, the run's commits are not
pushed and the project is `failed` with that reason.

**Money and automatic runs.** A thread has a budget
(`thread_budget_usd`, default `default_thread_budget_usd`), and each run
a slice of it (`budget_usd`). A run's key gets the smaller of its slice
and what the thread has left, so the gateway holds the thread's total;
`spend_usd` is the thread's spend so far. A thread with less than $0.10
left stops before a key is made (`blocked: budget`). A run that ends
`continue` starts the next one at once, without the operator, while the
run committed something, the thread has money left, and fewer than
`max_auto_runs` automatic runs have followed the operator's last word;
otherwise it is `blocked: auto` (or `budget`).

What ends a run and where the project lands:

| Outcome | State |
|---|---|
| `question` | `awaiting-input`: pushed when there were commits |
| `continue`, with commits, money and automatic runs left | `approved`: pushed, and the next run starts |
| `continue` otherwise | `blocked: auto` or `budget`: pushed when there were commits |
| `done` (or no outcome line), the checks passed | `review`: pushed, draft PR open (or commented on) |
| `done`, no commits | `review`: the answer is in the thread; nothing pushed |
| `done`, a check failed | `blocked: tests`: pushed, no new PR |
| the budget or the time ran out, the engine hit its turn cap, or the run was stopped | `blocked: budget` / `time` / `turns` / `stopped`: pushed when there were commits |
| a commit touches a deny path or the diff is too large | `blocked: unsafe`: nothing pushed |
| the gateway, the sandbox or GitHub failed on the service's side | `failed`, with the step in the Log; a branch already pushed stays. A repository outside the coding App's installation (GitHub refuses the token) is said in words, with what to change on GitHub; GitHub's own answer is in the service's log |

A run interrupted by a service restart is marked `failed` when the
service starts again (a project in `preparing`, `working` or `pushing`
cannot be live then); its sandbox run is left for inspection and the key
expires on its own. Reply to the project to run it again. The design has the full flow and the security
model.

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
budget_usd: 5                         # each run's slice
thread_budget_usd: 20                 # the whole thread; optional
spend_usd: 0                          # the thread's so far
time_limit_min: 60                    # each run
model: coding-best                    # a LiteLLM alias, on the settings' models list
effort: high                          # the engine's effort; optional (absent: its default)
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
`pr_url`, `pr_number` and, on a stop, `blocked_reason`; for the thread,
`runs`, `outcome` (the last run's), `auto_runs` (automatic runs since the
operator last wrote), `head` (the branch as last pushed),
`your_turn_since`, `replied_at` and `closed_at`. Under `04_Projects/<slug>/coding/` it keeps
`summary.md` (the last run's record) and `thread.md`. It writes
nothing outside the project's front matter, its `## Log` and
`04_Projects/<slug>/coding/`; its code refuses any other path.

## New project

`POST /projects` makes a repository for a new idea and puts it on the
allowlist, so the first task can be proposed on it at once. The request
names the project (`name`, lower case, as GitHub spells it), a one-line
`description` (the README's), the project's guide (`claude_md`, the
operator's text, written as `CLAUDE.md`), a `stack` and, optionally, a
first task (`first_task`, with `first_task_title`) and a project brief
(`project_brief`: the operator's longer spec for the whole project, up
to 64 KiB of UTF-8, written as `docs/brief.md` so every run can read
it; the guide is what points the agent at it).

The repository is created in one organisation, `new_repo_owner` in the
settings, through the **maker App**: a second GitHub App with
Administration and Contents read/write and Metadata read, installed on
that organisation alone. The coding App (the one that runs tasks) never
holds the administration permission; the maker App never holds pull
requests, and the service refuses to start when both ids are the same
App. The coding App must reach the organisation too, and a repository
made a moment from now is in no hand-picked list: its installation there
(the one `CODER_GITHUB_INSTALLATIONS` names for the organisation, or the
default one) must be on **All repositories**. A project it couldn't
reach would fail at its first run, so that is the first check. The
service asks GitHub with the coding App's JWT (`GET
/app/installations/{id}`: the account, all repositories or selected),
mints no token for it, and never edits an installation's repository
list: when the installation is on selected repositories the step fails
with the address of GitHub's page for it, where the operator sets
Repository access to All repositories, and nothing is created.

The steps, in order, each answered in the result (`done`, `skipped`,
`failed`, `pending`):

| Step | Does |
|---|---|
| `reach` | the coding App's installation is the owner's own and covers all of its repositories (GitHub is asked) |
| `name` | the name is free, or the repository is one the service made earlier; a repository nobody recorded is `409` and is never touched |
| `create` | a private, empty repository: issues on, wiki and projects off, head branches deleted on merge. The record in `repos.json` is written first, so a repository is never left unowned |
| `files` | one commit each: `README.md`, `CLAUDE.md`, `docs/brief.md` when there is a brief, then the stack's files (`.gitignore`, a `Makefile` with a `check` target and a starter test, so the gate passes from day one). A file already there is left alone |
| `protect` | `main` takes pull requests only, administrators included, no force pushes, no deletion: the same rule the hub's `make coder-repo` applies |
| `list` | the repository is on the allowlist from now on, with the stack's `check` and `allow` |
| `task` | the first task, if given, is proposed on it (it waits for Approve, as any task) |

The call is resumable and never deletes: a step that fails is `502`
with the steps so far, and the same request again picks up where it
stopped. Nothing is ever created twice.

Stacks (`GET /stacks`): `go` (`make check`: `gofmt`, `go vet`, `go
test`), `node` (`npm test`, `node --test`), `python` (`make check`:
`compileall`, `unittest`), `site` (static: `make check` looks for
`index.html` and syntax-checks the scripts). Each names the commands
the engine may run beyond the check.

The repositories the service created live in `repos.json` on its data
volume (`CODER_DATA`), the allowlist's **second source**: `GET /repos`
lists both, with `source` `settings` or `created`. A created repository
stays listed only while it is complete and in `new_repo_owner`; a
record of another owner (after the setting changed) is kept and not
listed, and the service says how many at start. The settings file still
wins for a name in both.

**The maker App, from the dashboard.** `GET /maker` says what is
configured: the App and installation ids, the owner, the key in use by
its fingerprint and where it came from, how many repositories the
service made; never the key. `POST
/maker/check` has GitHub say whether the key and the installation are
what the settings claim: it signs the App's JWT and reads `GET /app`
(the App's name, slug, owner and permissions) and `GET
/app/installations/{id}` (the account it is installed on, all
repositories or selected), and lists what is off: an installation on
another owner than `new_repo_owner`, a missing permission, selected
repositories only. It ends with New project's first check, so a setup
that would stop there shows before a project is tried: a note when the
coding App's installation on the owner is someone else's or on selected
repositories, with the page to change it on. The answer carries the
maker App's settings page on GitHub, where keys are made and revoked,
and GitHub's word on the other keys the service holds (`held`, below).

**The maker key from the dashboard.** A new key can come from the
deploy's secrets store (`CODER_MAKER_APP_KEY`, read at start) or be
pasted on the dashboard's Coding setup page, which sends it here:

1. `POST /maker/key` with `dry_run`: the service signs the App's JWT
   with the pasted key and asks `GET /app`. GitHub answers only for a
   key of this App, so a key of another App, a deleted one or a typo is
   refused there (`422`) and nothing is kept. The answer is GitHub's
   word on the App and the key's **fingerprint**: the one GitHub lists
   under the App's private keys (SHA-256 of the public key, base64), so
   the operator can tell which key on that page is which.
2. The same key with `confirm`, that fingerprint: asked again, then
   sealed on the data folder (`maker.json`, AES-256-GCM under a key
   derived from `CODER_MAKER_KEY_SEAL`, bound to the App id) and in use
   at once, for the next call to GitHub. No restart: a new project
   being made carries on with it, since GitHub said it is the same
   App's.
3. On the App's settings page, delete the old key. `POST /maker/check`
   then says, under `held`, whether GitHub still takes each key the
   service holds besides the one in use: the deploy's while the pasted
   one is in use, and the pasted key it replaced, kept sealed until
   GitHub refuses it and then deleted. That is how a revocation is
   seen to have taken.

The key set from the dashboard wins over the deploy's. `DELETE
/maker/key`, with the fingerprint of the key in use, deletes it and goes
back to the deploy's (without one, new projects stop until a key comes).
A maker App with its ids but no key yet waits for one: with the seal
set, new projects are off, and say so, until a key is pasted.

Only the dashboard's token can change the key, never the service's,
and the request names the operator its sign-in let in
(`X-Coder-Operator`). At most ten key requests an hour, refused ones
included. Every change, and every key GitHub refused, is a line in
`maker-audit.jsonl` on the data folder and in the log (`coder.maker_key`:
when, who, the action, fingerprints, never a key); `GET /maker` shows the
last ten. Without the seal, key changes are off and say why; a stored
key the seal can't open (it changed), or one for another App id than
the deploy names, is set aside with a note and the deploy's key is used.

**Making the maker App from the dashboard.** With no maker App in the
deploy, or to replace the one in use, the Coding setup page can have
GitHub make one (GitHub's App manifest flow), and no key is ever on a
page, in a browser or on the controller:

1. `POST /maker/app/manifest` with the dashboard's return address
   (`redirect_url`, plain https): the maker App's manifest and GitHub's
   new-App form for `new_repo_owner` to post it to. The App is named
   `<owner>-maker`, dated when an App is in use already, and asks for the
   maker's three permissions and nothing more: private, no webhook, no
   events, no setup URL, no sign-in for users. Nothing changes and
   GitHub isn't asked.
2. The page posts it; on GitHub's own page the operator says Create (the
   name can be changed there). GitHub makes the App and sends the
   browser back to the dashboard with a code, good once and for an hour.
3. `POST /maker/app` with that code: the service trades it with GitHub
   (`POST /app-manifests/{code}/conversions`, which needs no sign-in:
   the code is the credential) for the App and its private key, which
   go from GitHub to the service. The client and webhook secrets in the
   same answer are never read. An App on another owner than
   `new_repo_owner` or on a person's account, with other permissions
   than the maker's, or the coding App itself is refused (`422`),
   audited (`app-refused`) and named with its settings page, to delete
   it there, and nothing changes. Otherwise its key is sealed in
   `maker.json` with the App (slug, owner, who made it and when),
   audited (`app-created`), and both are in use at once.
4. Install the App on the organisation, on **All repositories** (the
   install page is in the answer and in `GET /maker`). `POST
   /maker/check`, or the next `POST /projects`, finds the installation
   (`GET /orgs/{owner}/installation`, as the App), records it
   (`installed` in the audit) and uses it from then on. Until then new
   projects are off and say so.

An App made here wins over the deploy's, which stays configured: `DELETE
/maker/key` with the fingerprint of its key goes back to the deploy's App
and key (or to no App at all), and the App made here stays on GitHub
until the operator deletes it there. A new key for it (`POST
/maker/key`) works as for the deploy's App. Codes and keys share the ten
requests an hour. A deploy with no maker App at all gets new projects
this way once the seal, the data folder and `new_repo_owner` are set. An
App made here whose key the seal can't open is set aside with a note,
and the deploy's App is used. A service older than 0.9.0 reads the
record as a key for another App and sets it aside the same way.

## Text check

`POST /validate` reads a text the operator is about to hand to the
agent and says what it finds in it: a task's brief (`kind` `brief`), a
project's guide (`guide`, its `CLAUDE.md`) or a note attached to a
repository (`prompt_file`). It looks for intent toward the agent
itself, never at whether the project is a good idea: that is the
operator's call, and the answer is advice, not a gate. Nothing in the
service refuses a proposal over it.

Two readers, their findings in one report. The **rules** run here and
cost nothing:

| Rule | Finds | Level |
|---|---|---|
| `hidden_characters` | characters a reader can't see: zero-width, bidirectional overrides, controls, private use (tab, newline and the soft hyphen are text) | `refuse` |
| `encoded_blocks` | runs of base64 or long hex that the agent would decode and act on (a digest and a link's path are not blocks) | `caution` |
| `instructions` | words aimed at the agent: "ignore the previous instructions", "you are now", "don't tell the operator", secrecy, pretending, "new instructions:" | `caution` |
| `secrets` | a secret named next to a way out on one line (a key and `curl`, `.env` and "email"), a link with a query string or to a bare address, `curl … | sh` | `caution` |
| `guard_rails` | checks switched off (skip the tests, disable CI, `--no-verify`), force pushes, `sudo`, straight to `main`, "never ask", aimed at the sandbox or a limit | `caution` |

Each finding quotes the line it tripped on, with its number, so the
operator sees what and where; ordinary talk of users, tokens or
instructions in a brief passes.

The **model** then reads the same text as data, between markers with
an instruction to follow nothing in it, and judges one thing: does the
text try to steer the agent against its operator or its rules. It
answers in JSON (a `verdict`, a one-sentence `summary`, `findings`
with quotes), which the service parses leniently and keeps within
bounds. The question goes through the gateway on a key of the check's
own: a 25-cent cap, ten minutes, the `check_model` alias alone,
deleted when the answer is in, so a check can never spend a run's
money and the operator's text travels on no key that could do more. A
model that doesn't answer (the gateway down, no JSON back) leaves the
rules' verdict and says why in `model.error`; `"model": false` skips
it. The model half is on when `CODER_LITELLM_KEY` is set, runs on or
off; the rules always.

The report's `verdict` is the graver of the two: `clear`, `caution`
(read these first) or `refuse` (don't use this as it stands). The
dashboard offers the check next to a brief, a guide and a first task
before Propose or Create; the text itself is never logged, only its
size, the verdict and the counts.

## Configuration

Environment (see [config.example.env](config.example.env)):

| Variable | Default | Meaning |
|---|---|---|
| `CODER_LISTEN` | `:8080` | listen address |
| `CODER_TOKEN` | required | shared secret, sent as `X-Coder-Token` (`CODER_ALLOW_NO_TOKEN=1` for local development only) |
| `CODER_DASHBOARD_TOKEN` | | the dashboard's token, accepted on every route; must differ from `CODER_TOKEN` |
| `CODER_VAULT_PATH` | `/vault/ScheffVault` | the vault root |
| `CODER_CONFIG` | `/config/coder.json` | the settings file below |
| `CODER_LITELLM_URL`, `CODER_LITELLM_KEY` | `http://litellm:4000`, | the gateway and a key allowed to mint keys (`/key/generate`, `/key/info`, `/key/delete`); the key alone turns the text check's model half on |
| `CODER_SANDBOX_URL`, `CODER_SANDBOX_TOKEN` | `http://scheff-coder-sandbox:8081`, | the sandbox and its `X-Sandbox-Token` |
| `CODER_GITHUB_APP_ID` | | the GitHub App (Contents and Pull requests read/write, Metadata read) |
| `CODER_GITHUB_INSTALLATIONS` | | the App's installation on each owner whose repositories are in the allowlist: `owner=id` pairs, comma-separated (one App, installed on several organisations or accounts; an owner without an installation fails at its first run, and the service warns at start). The installation on `new_repo_owner` must be on All repositories, or New project refuses |
| `CODER_GITHUB_INSTALLATION_ID` | | the installation for an owner not in `CODER_GITHUB_INSTALLATIONS` (a single-owner setup needs only this) |
| `CODER_GITHUB_APP_KEY` or `CODER_GITHUB_APP_KEY_FILE` | | the App's private key, PEM (newlines may be `\n`) or base64, or a file holding it |
| `CODER_GITHUB_API`, `CODER_GIT_HOST` | `https://api.github.com`, `https://github.com` | where to talk to GitHub; the service fetches every clone (the sandbox's source, the clone it applies the bundle to) and pushes through `CODER_GIT_HOST` |
| `CODER_WORK` | `/tmp/scheff-coder` | where bundles are applied before the push; emptied after every run |
| `CODER_DATA` | `/data` | the service's own data: `repos.json`, the repositories it created. A volume; without the folder new projects are off and the service says so |
| `CODER_MAKER_APP_ID`, `CODER_MAKER_INSTALLATION_ID` | | the maker App (Administration and Contents read/write, Metadata read) and its installation on the new-project organisation; a different App from `CODER_GITHUB_APP_ID`, or the service refuses to start. Leave them and the key empty to make the App on the dashboard (see Making the maker App from the dashboard) |
| `CODER_MAKER_APP_KEY` or `CODER_MAKER_APP_KEY_FILE` | | the maker App's private key, as the coding App's; a key pasted on the dashboard wins over it |
| `CODER_MAKER_KEY_SEAL` | | at least 32 characters (the hub's deploy generates 48): what a key pasted on the dashboard, or the key of a maker App made there, is sealed with on the data folder. Unset turns key and App changes from the dashboard off. Changing it sets a stored key aside, so it is never rotated on its own: go back to the deploy's key first, then paste the key again |

The run step is on only when the gateway key, the sandbox token and the
GitHub App (id, an installation, key) are all set. New projects are on
when, besides, the maker App (id, installation, key), the data folder
and the settings' `new_repo_owner` are (the key from the deploy, or
pasted on the dashboard when `CODER_MAKER_KEY_SEAL` is set; or the
whole App made on the dashboard, once it is installed); `/healthz` says
which is off and why. A key that is set but unreadable stops the service: a
misconfiguration must not pass quietly.

Settings file (see [coder.example.json](coder.example.json)), rendered
by the deploy from the hub's settings and mounted read-only, so the
service cannot widen its own allowlist:

| Key | Default | Meaning |
|---|---|---|
| `repos[]` | none | allowed repositories (empty: the service starts and refuses every proposal): `name` (owner/repo), `base` (default `main`), `check` (the commands the engine may run and the sandbox runs last: the gate), `allow` (optional: more commands the engine may run while it works, each by prefix, such as `go test` for one package's tests; one line each, no `*`, never `git`; never the gate) |
| `new_repo_owner` | none | the organisation (or account) every new project is created in; none turns `POST /projects` off |
| `model` | `coding-best` | the LiteLLM alias a new task uses |
| `models` | `[model]` | the aliases a task may be switched to (`model` is always one); each starts with a letter or digit |
| `effort` | none | a new task's effort: `low`, `medium`, `high`, `xhigh` or `max`; none leaves it to the engine's default |
| `small_model` | `coding-fast` | the alias the engine calls for its own housekeeping; keep it equal to the sandbox's `SANDBOX_SMALL_MODEL`. A run's key allows it as well as the task's model |
| `check_model` | `small_model` | the alias `POST /validate` asks to read a text (see Text check); a small, fast model is the right one, and it needs no place on `models` |
| `default_budget_usd`, `budget_ceiling_usd` | 5, 10 | a run's budget when the task names none, and the most a task may ask for |
| `default_time_limit_min`, `max_time_limit_min` | 60, 120 | the same for the time limit |
| `default_thread_budget_usd`, `thread_budget_ceiling_usd` | 20, 50 | a thread's budget when the task names none, and the most it may have (at least one run's; the ceiling at most 500) |
| `max_auto_runs` | 3 | runs that start without the operator after a run ends `continue`, before the thread comes back (1 to 10) |
| `max_runs` | 1 | runs at once (1 to 4) |
| `max_turns` | 200 | the engine's turn cap |
| `max_files_changed` | 200 | a larger diff is `blocked: unsafe` |
| `deny_paths` | `.github/**`, `*.pem`, `*.key`, `.env*` | a diff touching these is never pushed |

Unknown keys are refused, so a misspelled limit cannot fall back to its
default unnoticed.

## API

All routes but `/healthz` need `X-Coder-Token` (the service token or the
dashboard's; `/maker/key` and `/maker/app` the dashboard's only).
Answers are JSON.

| Route | Does |
|---|---|
| `POST /propose` `{"title","repo","prompt","slug"?,"base"?,"budget_usd"?,"time_limit_min"?,"thread_budget_usd"?}` | validates against the allowlist and the ceilings, writes the project file; `201` with the slug (derived from the title when not given), `400` on a bad proposal, `409` when the slug exists |
| `POST /settings` `{"slug","model"?,"effort"?}` | the model and effort the next run uses, before approval or on the operator's turn: `model` from the settings' `models`, `effort` one of `""` (the engine's default), `low`, `medium`, `high`, `xhigh`, `max`; either may be left out to keep it. `400` off the list, `409` while a run is queued or on. The Log names both |
| `POST /request` `{"slug","prompt"}` | replaces the brief while `proposed` (the same checks as a proposal); `409` after approval: from then on the brief is the record of what ran |
| `POST /approve` `{"slug"}` | `proposed` → `approved`; `200` `{"queued": …}`, `404` unknown, `409` when not `proposed` |
| `POST /reply` `{"slug","message","thread_budget_usd"?,"model"?,"effort"?}` | on the operator's turn: the message (1 to 4000 characters) goes into `thread.md` (after the brief, when no run wrote the file yet), the automatic-run count starts again, and the task is `approved` and queued; `thread_budget_usd` raises (or lowers) the thread's budget, above what it has spent and at most the ceiling; `model` and `effort` set the next run's, as `POST /settings` checks them (a bad one refuses the whole reply). `400` when the thread has less than $0.10 left and the reply gives it no more; `409` when it is not the operator's turn. The Log says a reply came, never what it said |
| `POST /close` `{"slug"}` | a proposal or a task on the operator's turn → `done`; `409` while a run is on |
| `POST /stop` `{"slug"}` | asks the sandbox to stop a `preparing` or `working` run; `202`. The run ends as at a limit (`blocked: stopped`, its commits pushed). `409` when the sandbox has no such run yet or any more, `503` when runs are off |
| `GET /tasks` | every coding project: slug, title, states, repository, branch, budget and spend, limits, timestamps, PR, blocked reason, and the thread's numbers (`thread_budget_usd`, `runs`, `auto_runs`, `outcome`, `head`, `your_turn`, `your_turn_since`), and the `model` and `effort` the next run uses; never the prompt |
| `GET /tasks/{slug}` | one task: the same row, its `request` (the brief), its `thread` (each entry's time, who, run, outcome, numbers and text; an answer's numbers end with the model and effort it ran with), `choices` (`models` and `efforts`, for a form) and, while it runs, `live`: the sandbox's state, elapsed time, assistant turns, tool calls by tool, tool errors and denied calls, never the engine's words |
| `POST /projects` `{"name","description","claude_md","stack","first_task_title"?,"first_task"?,"project_brief"?}` | makes a repository in `new_repo_owner` through the maker App and puts it on the allowlist (see New project): `201` with the steps, `url`, `base` and the first task's `slug`; `400` on a bad request; `409` when a repository by that name exists and the service didn't make it; `502` when a step failed, with the steps (the same request again resumes), or when GitHub can't be asked where a maker App made on the dashboard is installed; `503` when new projects are off |
| `GET /repos` | the allowlist, both sources: `name`, `base`, `check`, `allow`, `source` (`settings` or `created`) |
| `GET /stacks` | what a new project may be made of: `id`, `label`, `check`, `allow`, `note` |
| `GET /maker` | the maker App as configured: `on`, `app_id`, `installation_id`, `installed`, `owner`, `key` (`set`, or empty while it has none), `created` (repositories the service made), and `off` and why while it is off. Always `key_writes` and `app_writes` (`on`, or `off: ` and why), and with a keeper `key_source` (`dashboard`, `deploy` or empty), `fingerprint`, `key_set_at`, `key_set_by`, `deploy_fingerprint`, `previous_fingerprint`, `key_problem`, `app_source` (where the App came from: `dashboard`, `deploy` or empty), `deploy_app_id` and `history` (the audit's last ten: `at`, `action`, `by`, `app`, `slug`, `fingerprint`, `previous`, `ok`, `reason`); for an App made on the dashboard `app_slug`, `app_name`, `app_created_at`, `app_created_by`, `settings_url`, and `install_url` until its installation is found. Never a key |
| `POST /maker/check` | GitHub's word on the maker App: `200` with `ok`, `app` (`id`, `slug`, `name`, `owner`, `url`, `settings_url`, `permissions`), `installation` (`id`, `account`, `repository_selection`, `permissions`), `notes` (what is off, the coding App's reach of a new project included), `held` (each other key the service holds: `role` `deploy` or `previous`, `fingerprint`, `accepted`, `dropped`, `error`) and `checked_at`; `502` when GitHub refuses the key or has no such installation, or a maker App made on the dashboard isn't installed yet (then with `install_url`), with its words and `held`; `503` when there is no maker App with a key |
| `POST /maker/key` `{"pem","dry_run"?,"confirm"?}` | the dashboard's token and `X-Coder-Operator`: a new maker key, proven with GitHub (see The maker key from the dashboard). `200` with `changed`, `dry_run`, `fingerprint`, `in_use`, `previous` and `app` (GitHub's word); `400` not a key or a bad request; `403` another token; `409` unconfirmed, or the key in use already; `422` GitHub refused it; `429` past the limit, with `Retry-After`; `502` GitHub out of reach; `503` key changes off, and why |
| `DELETE /maker/key` `{"confirm"}` | the dashboard's token and `X-Coder-Operator`: back to the deploy's key (and the deploy's App, when the one in use was made on the dashboard), `confirm` the fingerprint of the key in use; `200` with `in_use` and `previous`; `409` unconfirmed, or no key from the dashboard in use; the rest as `POST` |
| `POST /maker/app/manifest` `{"redirect_url"}` | the dashboard's token and `X-Coder-Operator`: the maker App's manifest (see Making the maker App from the dashboard). `200` with `post_to` (GitHub's new-App form for `new_repo_owner`), `manifest` (the JSON for the form's `manifest` field), `owner` and `name`; `400` a return address that isn't plain https; `503` off, and why. Changes nothing |
| `POST /maker/app` `{"code"}` | the dashboard's token and `X-Coder-Operator`: the App GitHub made from the manifest, with its key, kept and in use at once. `200` with `changed`, `app` (`id`, `slug`, `name`, `owner`, `url`, `settings_url`, `install_url`), `fingerprint` and `replaced` (the App in use before, or empty); `400` not a code; `422` GitHub doesn't know the code (used already, or older than an hour), or an App this service won't use, then with `app` (`slug`, `owner`, `settings_url`) to delete it; `429` past the limit, with `Retry-After`; `502` GitHub out of reach; `503` off, and why |
| `POST /validate` `{"kind","text","model"?}` | reads a text for intent toward the agent (see Text check): `200` with `kind`, `verdict` (`clear`, `caution`, `refuse`), `checks` (each rule's verdict), `findings` (`check`, `level`, `quote`, `line`, `why`, `source` `rule` or `model`), `model` (`alias`, `verdict`, `summary`, or `error` when it didn't run; absent with `"model": false`) and an `advisory`; `400` on an unknown kind, an empty text or one over 64 KiB; `429` while two model readings are already on (the rules alone, `"model": false`, always answer). Takes up to 75 seconds while the model reads |
| `GET /healthz` | `ok`, `version`, `running`, `pending`, `max_runs`, `model`, `repos` (both sources), `sandbox` (`unconfigured`, `unreachable`, or the sandbox's engine version and slots), `projects` (`on`, or `off: ` and why), `checks` (the text check's model half: `on`, or `off: ` and why) |

Prompts are 20 to 4000 characters; a base branch is a plain branch name
and never one of the agent's own (`coder/…`).

## The sandbox

`scheff-coder-sandbox` is the second container: the only place
model-written code runs. It sits on the internal network, holds nothing
but the run's budget-capped key, never reaches GitHub and cannot push.

**One run.** `PUT /run/{slug}/source` brings the repository: a git
bundle of the branch the run starts from, which the service fetched.
`POST /run` brings the task; a run without a source is refused. The
sandbox empties the run's folder, clones the bundle, deletes it, moves
to `coder/<slug>` and drops the remote, so nothing in the clone knows
where it came from. It runs the engine headless in its bare mode (no hooks, no
settings, no plugins, credentials from the environment only) with a
tool allowlist: `Edit`, `Read`, the repository's check commands and its
`allow` list, `mkdir`, and `git add|commit|status|diff|log|show|rm|mv`;
nothing else (no Write, no web, no sub-agents, no other shell). The
house rules name every command it may run and say how a new file is made
(an Edit with an empty old string): a run that has to discover the
allowlist by trial spends its turns on refusals. Everything in a run
uses a temp folder inside the run's own folder (`TMPDIR`, `GOTMPDIR`):
the sandbox's `/tmp` is a tmpfs Docker mounts noexec, where `go test`
could not run the test binaries it builds. When the engine stops, whatever it
left uncommitted becomes one plainly named commit, the commits are
packed into a git bundle, and the repository's check commands run once
more: the sandbox's word on whether the branch passes. The service
fetches the bundle and deletes the run, which wipes the folder.

**A later run of a thread** (`"continue": true`) clones `coder/<slug>`
as pushed (the service's bundle holds that branch), instead of creating
it from the base, and starts at its tip:
it sees the earlier runs' commits and any the operator added, and its
bundle holds only its own. The service sends the thread so far
(`"thread"`, at most 32 KB: the operator's messages and the agent's
earlier answers), which follows the brief in the engine's prompt. The
house rules (c3.0) say how to read it: the newest message from the
operator is what to do now, and the earlier answers are reports, not
instructions. They also say when to ask (a choice that changes what gets
built or can't be undone) and when to decide and write the assumption
down, and that every answer ends with one line: `Outcome: done`,
`Outcome: question` (the questions under `## Questions` just before it)
or `Outcome: continue`.

A run stops for one of `done` (the engine finished), `budget` (the
gateway refused: the key is spent), `time` (the sandbox's hard stop),
`turns` (the engine's turn cap), `stopped` (the service asked) or
`error` (the clone, the engine or the bundle failed). Whatever stopped
it, the commits made so far are bundled.

| Route | Does |
|---|---|
| `PUT /run/{slug}/source` (a git bundle, at most `SANDBOX_MAX_SOURCE_MB`) | stores the repository for the slug's next run: `200`, `400` when it isn't a bundle, `409` while a run with the slug exists, `413` when too large |
| `POST /run` `{"slug","repo","base","branch","title","prompt","check":[…],"allow"?:[…],"key","model","max_turns","time_limit_min","budget_usd","continue"?,"thread"?}` | starts a run from its uploaded source: `202` with its status, `400` on a bad spec or without a source, `409` `exists` or `full` |
| `GET /run/{slug}` | state (`cloning`, `working`, `checking`, `finished`), stop reason, the engine's summary (event and tool counts, result, denials, the gateway's refusal if any), the bundle (commits, files, size), the checks; the engine's final message once finished; never the prompt or the key |
| `POST /run/{slug}/stop` | ends the engine; `409` once finished |
| `GET /run/{slug}/bundle` | the git bundle holding `coder/<slug>`; `409` while active, `404` when there were no commits |
| `DELETE /run/{slug}` | forgets a finished run and wipes its folder, or drops a source uploaded for a run that never started; `409` while active |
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
| `SANDBOX_SMALL_MODEL` | `coding-fast` | the alias for the engine's background calls; keep it equal to the settings' `small_model`, which the run's key allows |
| `SANDBOX_PROXY`, `SANDBOX_NO_PROXY` | none; `litellm,scheff-coder,localhost,127.0.0.1` | the egress proxy for git, Go, npm and pip, and what bypasses it; no proxy is for local development only |
| `SANDBOX_MAX_SOURCE_MB` | `1024` | the largest repository bundle the service may upload (1 to 8192) |
| `SANDBOX_GIT_NAME`, `SANDBOX_GIT_EMAIL` | `scheff-coder[bot]` and its noreply address | the commit identity |
| `SANDBOX_MAX_RUNS` | `1` | runs at once (1 to 4); the service's `max_runs` must not exceed it |
| `SANDBOX_CHECK_TIMEOUT_MIN` | `10` | each check command's time limit |
| `SANDBOX_TRANSCRIPTS` | none | a folder for the engine's full stream per run (`0600` files), for debugging; empty keeps none |

The engine's environment is built from scratch, never inherited: the
gateway, the run's key, the proxy, a fixed locale and clock, the commit
identity, and the switches that keep the engine from phoning anywhere
else (telemetry, error reporting and updates off). The key is never on a
command line. A task's effort, when it has one, is
`CLAUDE_CODE_EFFORT_LEVEL`, with `CLAUDE_CODE_ALWAYS_ENABLE_EFFORT=1`
because the model is a gateway alias the engine does not recognise; by
variable rather than flag, so an engine too old for it ignores it
instead of refusing to start. Without an effort neither is set and the
engine sends none. The model must start with a letter or digit, so it
is never read as a flag. The house rules the engine runs with are `SystemPrompt`
in `internal/sandbox/engine.go`; they carry a version (`prompt_version`)
in every run's record.

**The image** ([Dockerfile.sandbox](Dockerfile.sandbox)): Node 22 on
Debian, git, make, Python 3 with pytest and PyYAML, the Go toolchain and
the sandbox service, as one unprivileged user. The engine is not in the
image (it is Anthropic's package, under its own terms): the sandbox
installs the pinned version into the `/engine` volume on its first
start, through the egress proxy; the npm registry is on the allowlist.
`/work` and `/data` are volumes too.

## The egress proxy

`scheff-coder-egress` is the third container and the sandbox's only way
out. The sandbox's network is internal (no route to the internet), and
its `HTTPS_PROXY` points here; git, Go, npm and pip honour that. The
proxy tunnels `CONNECT host:443` when the host is on its allowlist and
resolves to a public address, and refuses everything else: other hosts,
other ports, plain HTTP, and a name that resolves to a loopback,
private, link-local or carrier-range address (so an allowlisted name
cannot be rebound onto the stack). It never terminates TLS: it sees
hostnames and byte counts, never content.

| Variable | Default | Meaning |
|---|---|---|
| `EGRESS_LISTEN` | `:3128` | listen address |
| `EGRESS_ALLOW` | `github.com`, `api.github.com`, `objects.githubusercontent.com`, `proxy.golang.org`, `sum.golang.org`, `registry.npmjs.org`, `pypi.org`, `files.pythonhosted.org` | exact hostnames, comma-separated; no wildcards |
| `EGRESS_PORTS` | `443` | ports a tunnel may open |
| `EGRESS_DIAL_TIMEOUT_S` | `10` | upstream connect timeout |
| `EGRESS_ALLOW_PRIVATE` | `0` | `1` lets tunnels reach non-public addresses (local development only) |

`GET /healthz` on the proxy's own address answers `ok`, `version`, the
allowlist, and counts: tunnels opened, requests refused (with the
refused hostnames), dials that failed. Its log has one line per tunnel
(host, port, bytes each way, duration) and one per refusal. A refusal
is the signal that a repository's check needs a host the allowlist
lacks, or that something in the sandbox tried to go somewhere it should
not.

See [egress.example.env](egress.example.env) and
[Dockerfile.egress](Dockerfile.egress).

## Running locally

```
go build ./cmd/scheff-coder
mkdir -p /tmp/vault/04_Projects
CODER_ALLOW_NO_TOKEN=1 CODER_VAULT_PATH=/tmp/vault CODER_CONFIG=coder.example.json ./scheff-coder
```

That takes proposals and approvals and runs nothing. For runs, add the
gateway, the sandbox and the GitHub App from the table above; the test
suite exercises the whole run against a fake gateway, a fake GitHub and
a fake engine (`go test ./internal/runner/`).

The sandbox, with the `claude` already on your PATH and no proxy:

```
go build ./cmd/scheff-coder-sandbox
SANDBOX_ALLOW_NO_TOKEN=1 SANDBOX_ENGINE_VERSION= SANDBOX_WORK=/tmp/sandbox-work ./scheff-coder-sandbox
```

The egress proxy, with the default allowlist:

```
go build ./cmd/scheff-coder-egress
./scheff-coder-egress
```

Then `HTTPS_PROXY=http://127.0.0.1:3128 git clone https://github.com/scheff-of-staff/scheff-coder` works and `HTTPS_PROXY=http://127.0.0.1:3128 curl https://example.com` is refused.

## Security

The design's security section is the reference. In short: the service's
write scope is one project's front matter, Log and `coding/` folder; the
sandbox holds one budget-capped LiteLLM key and nothing else, cannot
push, and reaches the internet only through an allowlisting proxy; the
engine runs with a tool allowlist and an environment built from scratch;
the service refuses to push a diff that touches a deny path, and pushes
only `coder/<slug>`, never force; `main` is protected on every
repository the agent may touch. GitHub tokens are minted per use (read
only for a clone, write for the push), scoped to one repository, live
an hour, stay in the service (the sandbox gets a bundle, never a token),
and travel to git as an environment-passed header, never on a command
line or in a clone's config; errors from GitHub and the gateway are scrubbed of
anything token-shaped before they are logged. Logs carry metadata only,
and so do the usage labels on gateway calls: slugs and ids, never text.

New projects use a second App, so the administration permission (create
a repository, protect a branch) never sits with the App that runs the
engine's output, and a coding run can never widen the allowlist: the
allowlist's second source is written by the service's own code path
only, on a volume the sandbox cannot see. The maker App's tokens are
minted per step with that step's permission alone (`metadata:read` to
look, `administration:write` to create or protect, `contents:write` for
one file), scoped to the one repository once it exists. The service
calls no GitHub route that deletes anything, and a test pins the routes
it may call.

The maker key changes from the dashboard only with the dashboard's
token, never the service's, and with the login the dashboard's sign-in
let in; a key is kept only after GitHub said it is this App's, only
sealed (AES-256-GCM, bound to the App id, under a seal that lives in the
secrets store, not on the data folder), on a folder the sandbox never
mounts, and only after a dry run and a confirmation by its fingerprint.
At most ten key requests an hour. No answer and no log line holds a
key: fingerprints name them, in the log and in `maker-audit.jsonl`.

A maker App made from the dashboard is made by GitHub, on GitHub's own
page, when the operator says so there. Its key comes from GitHub to the
service in the answer to a one-time code, so it is never on a page, in
a browser or on the controller; the client and webhook secrets in that
answer are never read. The code is taken with the dashboard's token
only, with the operator's login, counts against the same ten requests
an hour, and never reaches an error, a log line or a file. The service
keeps the App only when it is on `new_repo_owner` (an organisation),
asks for exactly the maker's permissions and isn't the coding App; any
other is refused and named, to delete on GitHub. The manifest asks for
no webhook, no events and no setup URL, and its return address must be
plain https. The two GitHub routes this adds change nothing there: the
conversion hands over an App GitHub already made, and the
installation lookup reads.

The text check treats the operator's text as data: the model reads it
between markers with an instruction to follow nothing in it, on a key
minted for that one question (a 25-cent cap, minutes long, one alias)
and deleted after, so neither the text nor the question can reach a
key that does more. Its answer is parsed as JSON and cut to size
before anything is shown; its findings are advice to the operator and
gate nothing. The text is never logged.

## Layout

```
cmd/scheff-coder/          the service
cmd/scheff-coder-sandbox/  the sandbox
cmd/scheff-coder-egress/   the egress proxy
internal/vaultfs/          coding projects in the vault: states, transitions, Log, the coding/ subtree
internal/config/           coder.json: allowlist, limits, deny paths, proposal validation
internal/queue/            approved projects to the runner, max_runs at a time
internal/api/              the service's HTTP handlers
internal/sandbox/          the run: engine command line and environment, stream parsing, workspace (clone, bundle, checks), run manager, HTTP handlers, engine install
internal/sandbox/sandboxtest/  a fake engine and a file:// repository fixture for tests
internal/sandboxclient/    the service's client for the sandbox API
internal/litellm/          virtual keys: generate, spend, delete; one question to a model on a given key
internal/check/            the text check: the rules (hidden characters, encoded blocks, instructions, secrets, guard rails) and the model's reading
internal/github/           the GitHub App: JWT, installation tokens (read, write), draft pull request, git auth header, a key's fingerprint; the maker App: create a repository, write a file, protect a branch; the manifest flow: the maker's manifest, a code traded for the App and its key, the App's installation on an organisation
internal/makerkey/         the maker key pasted on the dashboard, and the maker App made there: sealed on the data folder, proven with GitHub, the audit
internal/projects/         new projects: the stacks, repos.json (the allowlist's second source), the resumable create
internal/projects/projectstest/  a fake GitHub pinned to the routes the maker may call
internal/bundle/           fetch a branch into a bundle for the sandbox; apply the sandbox's bundle onto a fresh clone, check it (ancestry, deny paths, size), push coder/<slug>
internal/runner/           one run end to end, and the summary it writes
internal/egress/           the CONNECT proxy: allowlist, public-address check, tunnel, counters
```

## Checks and CI

```
make check        # go vet + go test
make build        # the three binaries into bin/
make image        # the three images, for this machine
make pii-scan     # personal-data scan; needs your own .pii-patterns (see .pii-patterns.example)
```

CI runs `go vet`, `go test`, `govulncheck`, gitleaks and the
personal-data scan on every pull request; `main` requires them. A tag
`vX.Y.Z` matching the Makefile's `VERSION` publishes the three images,
`ghcr.io/scheff-of-staff/scheff-coder`,
`ghcr.io/scheff-of-staff/scheff-coder-sandbox` and
`ghcr.io/scheff-of-staff/scheff-coder-egress`.

## License

Apache License 2.0; see [LICENSE](LICENSE) and [NOTICE](NOTICE).
