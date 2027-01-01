#!/usr/bin/env bash
# Scoped gate: gofmt, go vet and the exhaustive linter over the given
# directories. A directory without Go files, or whose Go files are all excluded
# by build constraints on this system, is skipped because a task may change any
# file.
#
#   scripts/scoped-check.sh DIR...
set -euo pipefail
cd "$(dirname "$0")/.."

# Scoped checks are lightweight (vet + exhaustive over edited dirs only), so
# locally they use /tmp/go-fast.lock instead of queuing behind a multi-minute
# full test suite on /tmp/go-heavy.lock.
go_fast() {
  if [ "${CI:-}" = "true" ]; then
    go "$@"
  else
    local ncpu procs
    ncpu=$(nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 2)
    procs=$(( ncpu > 2 ? ncpu - 1 : 2 ))
    if [ "$procs" -gt 4 ]; then procs=4; fi
    GOFLAGS="-p=2" GOMAXPROCS="${procs}" flock "${GO_HEAVY_LOCK:-/tmp/go-fast.lock}" go "$@"
  fi
}

go_files=()
cand_dirs=()
shopt -s nullglob
for dir in "$@"; do
  files=("$dir"/*.go)
  if [ ${#files[@]} -gt 0 ]; then
    go_files+=("${files[@]}")
    case "$dir" in
      .|./*|/*) cand_dirs+=("$dir") ;;
      *) cand_dirs+=("./$dir") ;;
    esac
  fi
done
shopt -u nullglob
[ ${#cand_dirs[@]} -gt 0 ] || exit 0

unformatted=$(gofmt -l "${go_files[@]}")
if [ -n "$unformatted" ]; then
  echo "gofmt: these files need formatting:" >&2
  echo "$unformatted" >&2
  exit 1
fi

dirs=()
for dir in "${cand_dirs[@]}"; do
  err=$(go list -e -f '{{if .Error}}{{.Error.Err}}{{end}}' -- "$dir" 2>/dev/null || true)
  case "$err" in
    *"build constraints exclude all Go files"*) continue ;;
  esac
  dirs+=("$dir")
done
[ ${#dirs[@]} -gt 0 ] || exit 0

go_fast vet "${dirs[@]}"
go_fast run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 "${dirs[@]}"
