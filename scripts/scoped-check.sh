#!/usr/bin/env bash
# Scoped gate: gofmt, go vet and the exhaustive linter over the given
# directories. A directory without Go files, or whose Go files are all excluded
# by build constraints on this system, is skipped because a task may change any
# file.
#
#   scripts/scoped-check.sh DIR...
set -euo pipefail
cd "$(dirname "$0")/.."

# Go load rule and linter version as in check.sh.
go_heavy() { GOFLAGS=-p=1 GOMAXPROCS=2 flock "${GO_HEAVY_LOCK:-/tmp/go-heavy.lock}" go "$@"; }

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

go_heavy vet "${dirs[@]}"
go_heavy run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 "${dirs[@]}"
