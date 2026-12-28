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

Built on ideas from [obra/superpowers](https://github.com/obra/superpowers)
(MIT, © Jesse Vincent and the superpowers authors).
