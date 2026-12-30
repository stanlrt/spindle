# spindle

A deterministic workflow engine and skill set for coding agents: plan review,
cheap implementers, strong reviewers, and a controller that alone commits.
Every mechanical choice is made by code (`spindle next`); models only plan,
implement, review and decide.

## Install

Spindle needs git 2.41 or newer.

Build from a checkout (needs Go; see `go.mod` for the version):

```sh
git clone https://github.com/stanlrt/spindle && cd spindle && ./install.sh
```

Or install the binary and wire it in yourself:

```sh
go install github.com/stanlrt/spindle/cmd/spindle@latest && spindle install
```

Install auto-allows the read-only and bookkeeping commands of spindle. These
commands still ask for permission: `spindle run` (it runs any command,
including tests and gates), `spindle install` and `spindle doctor --fix`. Your
own harness settings can allow them.

`spindle install` shows every change to the harness settings before it applies
it. Then check the setup with `spindle doctor`.

Disable the legacy plugin so the two do not both run:

```sh
claude plugin disable superpowers-custom@superpowers-custom
# or, for the official plugin:
claude plugin disable superpowers@<marketplace>
```

## Your own statusline

To show the spindle segment in your own statusline, run `spindle statusline`
inside it. Give it the harness stdin JSON on stdin and the window width in
`COLUMNS`. Empty output means no active or just-finished run; a finished run
prints its done or abandoned line. Then set
`[statusline] embedded = true` in `~/.config/spindle/config.toml`: install
leaves your statusline command alone and doctor accepts it.

## Task graph (in progress)

Spindle is getting a second way to work: a graph of large tasks that lives in
git. Each task is a folder under `docs/spindle/tasks/` on the default branch,
with a `task.toml` and a `spec.md`. `spindle serve` will start one agent session
for each task that is ready, open a pull request when the task is finished, and
start the next task when you merge it.

**It cannot run your tasks yet.** This version has no adapter for a real agent
harness, so `spindle serve` refuses to start. The whole way, from a ready task to
the merged pull request, runs only in the tests, with a fake harness and a fake
pull request server.

These commands work now, in a repository with a remote:

| Command | What it does |
|---|---|
| `spindle task add [--check] [--now] <dir>...` | checks task folders and commits them to the default branch on the remote; `--check` writes nothing |
| `spindle task cancel <id>` | closes an open task on the default branch |
| `spindle status [<id>]` | shows the graph, or one task, then the active run |

`task add` and `task cancel` push at once. If the server allows no direct push,
they push a branch and print how to open a pull request for it.

Write a new task under `.spindle/drafts/<id>/`, not under `docs/spindle/tasks/`.
Its checks and questions are only printed in the pull request for now: nothing
runs or answers them. The
[spec](docs/spindle/2026-12-27-feat-repo-graph-dispatcher/spec.md) describes the
files, the settings and what comes next.

A repository without tasks sees no change.

Built on ideas from [obra/superpowers](https://github.com/obra/superpowers)
(MIT, © Jesse Vincent and the superpowers authors).
