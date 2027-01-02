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

# Scrub outer Spindle job/run tags before running Go tests so `spindle gate run`
# invoked inside a supervised builder session does not make inner job/session
# tests appear nested under the builder's SPINDLE_JOB / SPINDLE_RUN* env vars.
go_heavy_clean_test() {
  local unset_args=(-u SPINDLE_JOB -u SPINDLE_STEP -u SPINDLE_RUN -u SPINDLE_EXCLUSIVE -u SPINDLE_OWNER)
  local var
  while IFS= read -r var; do
    [ -n "$var" ] && unset_args+=(-u "$var")
  done < <(compgen -v SPINDLE_RUN_ || true)
  local gate_slots_tmp
  gate_slots_tmp="$(mktemp -d "${TMPDIR:-/tmp}/spindle-test-gateslots.XXXXXX")"
  trap 'rm -rf "$gate_slots_tmp"' RETURN
  env "${unset_args[@]}" SPINDLE_GATE_SLOTS_DIR="$gate_slots_tmp" bash -c '
    if [ "${CI:-}" = "true" ]; then
      exec go "${@:3}"
    fi
    exec env GOFLAGS="-p=$1" GOMAXPROCS="$2" flock "${GO_HEAVY_LOCK:-/tmp/go-heavy.lock}" go "${@:3}"
  ' _ $(local_go_limits) "$@"
}

unformatted=$(gofmt -l .)
if [ -n "$unformatted" ]; then
  echo "gofmt: these files need formatting:" >&2
  echo "$unformatted" >&2
  exit 1
fi

go_heavy vet ./...
go_heavy_clean_test test ./...
go_heavy run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./...
bash tests/install_test.sh
bash tests/scoped_check_test.sh
