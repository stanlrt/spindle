#!/usr/bin/env bash
# Whole-project gate. The controller runs it before a push; CI runs it too.
set -euo pipefail
cd "$(dirname "$0")/.."

# Go load rule: on dedicated CI runners use full parallelism; on shared local
# machines keep one heavy Go command at a time, two procs max.
go_heavy() {
  if [ "${CI:-}" = "true" ]; then
    go "$@"
  else
    GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go "$@"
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
