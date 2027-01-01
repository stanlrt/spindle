#!/usr/bin/env bash
# Whole-project gate. The controller runs it before a push; CI runs it too.
set -euo pipefail
cd "$(dirname "$0")/.."

# Go load rule: on dedicated CI runners use full parallelism; on local machines
# serialize full suites under /tmp/go-heavy.lock while sizing procs/packages to
# the host's CPU count (instead of leaving cores idle at -p=1 GOMAXPROCS=2).
local_go_limits() {
  local ncpu
  ncpu=$(nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 2)
  local procs=$(( ncpu > 2 ? ncpu - 1 : 2 ))
  if [ "$procs" -gt 4 ]; then procs=4; fi
  local pkg_par=$(( procs > 2 ? 2 : 1 ))
  printf '%s %s\n' "$pkg_par" "$procs"
}

go_heavy() {
  if [ "${CI:-}" = "true" ]; then
    go "$@"
  else
    local pkg_par procs
    read -r pkg_par procs < <(local_go_limits)
    GOFLAGS="-p=${pkg_par}" GOMAXPROCS="${procs}" flock "${GO_HEAVY_LOCK:-/tmp/go-heavy.lock}" go "$@"
  fi
}

unformatted=$(gofmt -l .)
if [ -n "$unformatted" ]; then
  echo "gofmt: these files need formatting:" >&2
  echo "$unformatted" >&2
  exit 1
fi

go_heavy vet ./...
go_heavy test ./...
go_heavy run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./...
bash tests/install_test.sh
bash tests/scoped_check_test.sh
