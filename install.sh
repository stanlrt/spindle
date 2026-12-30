#!/usr/bin/env bash
# Builds spindle and runs `spindle install`, which wires it into the harness.
# Usage: install.sh [--prefix DIR] [--dry-run] [--yes]
# --dry-run builds into a temp dir, shows the harness changes, and leaves the
# prefix untouched.
set -euo pipefail

here="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
prefix="${SPINDLE_PREFIX:-$HOME/.local/bin}"
dry_run=""
yes=""

while [ $# -gt 0 ]; do
  case "$1" in
    --prefix) prefix="${2:?--prefix needs a directory}"; shift 2 ;;
    --dry-run) dry_run="--dry-run"; shift ;;
    --yes) yes="--yes"; shift ;;
    *) echo "install.sh: unknown argument: $1" >&2; exit 2 ;;
  esac
done

if ! command -v go >/dev/null 2>&1; then
  echo "install.sh: go is required (see go.mod for the version)" >&2
  exit 1
fi

# Optional build lock for shared machines: set SPINDLE_GO_LOCK to a lock file.
# Unset or empty means no lock and no change to the caller's Go environment.
go_cmd() {
  if [ -n "${SPINDLE_GO_LOCK:-}" ] && command -v flock >/dev/null 2>&1; then
    flock "$SPINDLE_GO_LOCK" go "$@"
  else
    go "$@"
  fi
}

if [ -n "$dry_run" ]; then
  build_dir="$(mktemp -d)"
  trap 'rm -rf "$build_dir"' EXIT
  bin_dir="$build_dir"
else
  mkdir -p "$prefix"
  prefix="$(cd "$prefix" && pwd)"
  bin_dir="$prefix"
fi

plugin_args=()
if [ "$(head -1 "$here/go.mod" 2>/dev/null)" = "module github.com/stanlrt/spindle" ]; then
  (cd "$here" && go_cmd build -o "$bin_dir/spindle" ./cmd/spindle)
  plugin_args=(--plugin-dir "$here")
else
  GOBIN="$bin_dir" go_cmd install "github.com/stanlrt/spindle/cmd/spindle@${SPINDLE_VERSION:-latest}"
fi

# Expand empty optional flags safely under set -u.
opts=()
[ -n "$dry_run" ] && opts+=("$dry_run")
[ -n "$yes" ] && opts+=("$yes")

"$bin_dir/spindle" install ${opts[@]+"${opts[@]}"} ${plugin_args[@]+"${plugin_args[@]}"}

if [ -n "$dry_run" ]; then
  echo "note: paths above use a temp build; the real install uses $prefix/spindle"
else
  case ":$PATH:" in
    *":$prefix:"*) ;;
    *) echo "note: add $prefix to PATH" ;;
  esac
fi
